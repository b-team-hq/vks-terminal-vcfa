// The signed-in user's toolbox pod for a cluster, as the terminal view manages it: create it when
// it is missing or has ended, wait until it is ready, replace it and remove it. Every call acts as
// the user (Vcfa), and only on the user's own pod.
import type { PodObject } from './kubernetes-objects';
import {
  FAILED_LINE,
  READY_LINE,
  STUCK,
  podState,
  toolboxName,
  toolboxObjects,
  toolboxOutdated,
  toolboxUser,
} from './toolbox-objects';
import { type Vcfa, type VsphereNamespace, message } from './vcfa';

const sleep = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));

/** Where a long step reports its progress, and how it learns that it should stop. */
export interface Progress {
  /** Throws if the step was replaced by a newer one (or the page was left). */
  alive(): void;
  /** Shows a line of progress in the terminal. */
  note(text: string): void;
}

export class ToolboxPod {
  private constructor(
    private readonly vcfa: Vcfa,
    readonly ns: VsphereNamespace,
    readonly cluster: string,
    readonly user: string,
    readonly name: string,
  ) {}

  /** The signed-in user's toolbox pod for a cluster (whether or not it exists yet). */
  static async of(vcfa: Vcfa, ns: VsphereNamespace, cluster: string): Promise<ToolboxPod> {
    const user = await vcfa.userName();
    return new ToolboxPod(vcfa, ns, cluster, user, await toolboxName(cluster, user));
  }

  /**
   * Refuses a pod of that name that belongs to someone else (or was made before toolboxes were per
   * user); returns the user's pod, if it exists.
   */
  async owned(): Promise<PodObject | undefined> {
    const { ns, name, user } = this;
    const pod = await this.vcfa.pod(ns, name);
    if (pod && toolboxUser(pod) !== user) {
      throw new Error(
        `Pod ${name} is not your toolbox ` +
          `(it belongs to ${toolboxUser(pod) || 'nobody in particular'}); ` +
          'ask whoever made it, or your administrator, to remove it.',
      );
    }
    return pod;
  }

  /**
   * Deletes the user's pod (not its ConfigMap) and waits until it is gone, for Recreate toolbox.
   */
  async delete(progress: Progress): Promise<void> {
    await this.owned();
    progress.note(`\r\nDeleting toolbox pod ${this.name}…`);
    await this.vcfa.delete(this.ns, 'pods', this.name);
    await this.waitGone(progress);
  }

  /**
   * Creates the user's toolbox pod and its ConfigMap if the pod does not exist. A pod that has
   * ended (Failed, for example evicted for lack of memory, or Succeeded) never runs again and keeps
   * nothing usable, so it is replaced.
   */
  async ensure(progress: Progress): Promise<void> {
    const existing = await this.owned();
    const phase = existing?.status?.phase;
    if (existing && phase !== 'Failed' && phase !== 'Succeeded') {
      return;
    }
    progress.alive();
    if (existing) {
      progress.note(
        `Your toolbox pod ${this.name} has stopped (${podState(existing)}) ` +
          'and cannot run again; replacing it.',
      );
      await this.vcfa.delete(this.ns, 'pods', this.name);
      await this.waitGone(progress);
    }
    await this.create(progress);
  }

  /**
   * Creates the pod and its ConfigMap, once the cluster is ready and has the vks-terminal add-on.
   * A pod of the same name that appeared meanwhile is taken as it is.
   */
  private async create(progress: Progress): Promise<void> {
    const { ns, name, user } = this;
    const cluster = await this.vcfa.cluster(ns, this.cluster);
    if (!cluster.ready) {
      throw new Error(
        `Cluster ${cluster.name} has no control plane yet, so no kubeconfig; ` +
          'try again when it is ready.',
      );
    }
    if (!this.vcfa.org) {
      throw new Error('The portal did not say which organization this is.');
    }
    const addon = await this.vcfa.addon(ns, cluster.name);
    if (!addon) {
      throw new Error(
        `Cluster ${cluster.name} does not have the vks-terminal add-on, ` +
          'which VKS Terminal needs: ' +
          'ask whoever manages the cluster to install it.',
      );
    }
    const [settings, access] = await Promise.all([
      this.vcfa.settings(),
      this.vcfa.clusterAccess(ns, cluster.name),
    ]);
    progress.alive();
    const { configMap, pod, image } = toolboxObjects({
      ns,
      cluster,
      access,
      org: this.vcfa.org,
      settings,
      addon,
      name,
      user,
    });
    progress.note(
      `Creating your toolbox pod ${name} in vSphere Namespace ${ns.name} (image ${image}).`,
    );
    await this.vcfa.putConfigMap(ns, configMap);
    try {
      await this.vcfa.createPod(ns, pod);
    } catch (e) {
      // Someone else created it a moment ago.
      if (!(e instanceof Error && /HTTP 409/.test(e.message))) {
        throw e;
      }
    }
  }

  /**
   * Why the user's pod is out of date (toolboxOutdated), or '' if it is not, or if that cannot be
   * told now: it is only advice.
   */
  async outdated(): Promise<string> {
    try {
      const pod = await this.owned();
      const [cluster, addon, settings] = await Promise.all([
        this.vcfa.cluster(this.ns, this.cluster),
        this.vcfa.addon(this.ns, this.cluster),
        this.vcfa.settings(),
      ]);
      return pod && addon ? toolboxOutdated(pod, addon, cluster, settings.registry) : '';
    } catch {
      return '';
    }
  }

  private async waitGone(progress: Progress): Promise<void> {
    const { ns, name } = this;
    for (let i = 0; i < 120; i++) {
      progress.alive();
      if (!(await this.vcfa.pod(ns, name))) {
        return;
      }
      await sleep(2500);
    }
    throw new Error(`Pod ${name} is still being deleted after 5 minutes.`);
  }

  /**
   * Waits for the toolbox's install to finish, showing the pod's state and install log meanwhile.
   */
  async waitReady(progress: Progress): Promise<void> {
    const { ns, name } = this;
    let lastState = '';
    let shown = 0;
    let first = true;
    let logError = '';
    for (const end = Date.now() + 20 * 60_000; Date.now() < end; first = false) {
      progress.alive();
      const pod = await this.vcfa.pod(ns, name);
      progress.alive();
      if (!pod) {
        throw new Error(`Toolbox pod ${name} was deleted.`);
      }
      const state = podState(pod);
      if (state !== lastState && !(first && pod.status?.phase === 'Running')) {
        progress.note(`Pod ${name}: ${state}`);
      }
      lastState = state;
      if (
        pod.status?.phase === 'Failed' ||
        pod.status?.phase === 'Succeeded' ||
        STUCK.test(state)
      ) {
        const pull = /ErrImagePull|ImagePullBackOff/.test(state)
          ? ' The toolbox image cannot be pulled: there may be none for this Kubernetes version ' +
            'yet, or the registry is out of reach; ask whoever manages the cluster.'
          : ' Recreate it to try again.';
        throw new Error(`Toolbox pod ${name} cannot start: ${state}.${pull}`);
      }
      if (pod.status?.phase === 'Running') {
        const log = await this.vcfa.podLog(ns, name).catch((e: unknown) => {
          // Shown once: without the log the page cannot tell when the toolbox is ready.
          const why = `Cannot read the log of pod ${name}: ${message(e)}`;
          if (why !== logError) {
            progress.note(why);
            logError = why;
          }
          return '';
        });
        const lines = log.split('\n').filter((l, i, a) => l || i < a.length - 1);
        progress.alive();
        if (first && lines.includes(READY_LINE)) {
          return;
        }
        const failed = lines.includes(FAILED_LINE);
        const from = failed && shown === 0 ? Math.max(0, lines.length - 30) : shown;
        for (const l of lines.slice(from)) {
          progress.note(l);
        }
        shown = Math.max(shown, lines.length);
        if (lines.includes(READY_LINE)) {
          return;
        }
        if (failed) {
          throw new Error(
            'The toolbox did not start (see the log above). Recreate the toolbox to try again.',
          );
        }
      }
      await sleep(4000);
    }
    throw new Error(`Toolbox pod ${name} is not ready after 20 minutes (${lastState}).`);
  }

  /** Deletes the user's pod and its ConfigMap, without waiting for the pod to go. */
  async remove(): Promise<void> {
    await this.owned();
    await this.vcfa.delete(this.ns, 'pods', this.name);
    await this.vcfa.delete(this.ns, 'configmaps', this.name);
  }
}
