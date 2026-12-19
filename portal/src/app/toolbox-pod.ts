// The signed-in user's toolbox pod for a cluster, as the terminal view manages it: create it when
// it is missing or has ended, wait until it is ready, replace it and remove it. Every call acts as
// the user (Vcfa), and only on the user's own pod.
import type { PodObject } from './kubernetes-objects';
import {
  FAILED_LINE,
  IDLE_KEY,
  READY_LINE,
  STUCK,
  contractMismatch,
  podState,
  toolboxContract,
  toolboxMismatch,
  toolboxName,
  toolboxObjects,
  toolboxOutdated,
  toolboxEndedUnused,
  toolboxUser,
} from './toolbox-objects';
import { FILES_CHECK_COMMAND, SHELL_CHECK_COMMAND } from './pod-commands';
import { runExec } from './pod-exec';
import { type Vcfa, type VsphereNamespace, message } from './vcfa';

const sleep = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));

/**
 * Throws unless a ready toolbox, whose log has LINES, keeps a toolbox contract this page knows
 * (see contractMismatch).
 */
function agreed(lines: string[]): void {
  const why = contractMismatch(toolboxContract(lines));
  if (why) {
    throw new Error(why);
  }
}

/** Whether each pod, by UID, has vks-terminal-shell, as ToolboxPod.hasShell found out. */
const shells = new Map<string, Promise<boolean>>();
/** Whether each pod, by UID, has vks-terminal-files, as ToolboxPod.canUpload found out. */
const uploaders = new Map<string, Promise<boolean>>();

/** Where a long step reports its progress, and how it learns that it should stop. */
export interface Progress {
  /** Throws if the step was replaced by a newer one (or the page was left). */
  alive(): void;
  /** Shows a line of progress in the terminal. */
  note(text: string): void;
}

export class ToolboxPod {
  /** The image this plugin runs the user's toolbox from, and the settings it gives it, once known. */
  private image = '';
  /** Whether that image is the provider's own (the installer's --toolbox-image). */
  private ownImage = false;
  private settingsData: Record<string, string> = {};
  /** The UID of the pod waitReady checked, which alone gets the user's session token. */
  private uid = '';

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
   * The toolbox this plugin makes for the user on this cluster, as toolboxObjects describes it:
   * once the cluster is ready and has the vks-terminal add-on.
   */
  private async expected(): Promise<ReturnType<typeof toolboxObjects>> {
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
    const objects = toolboxObjects({
      ns,
      cluster,
      access,
      org: this.vcfa.org,
      settings,
      addon,
      name,
      user,
    });
    this.image = objects.image;
    this.ownImage = !!settings.toolboxImage;
    this.settingsData = objects.configMap.data;
    return objects;
  }

  /**
   * Refuses POD unless it is the toolbox this plugin makes for the user (toolboxMismatch), with the
   * settings this plugin gives it: a pod that someone else made under the user's name, or that an
   * older version of VKS Terminal made, never gets the user's session token, and neither does one
   * whose settings someone changed to send it elsewhere.
   */
  private async check(pod: PodObject): Promise<void> {
    if (!this.image) {
      await this.expected();
    }
    let why = toolboxMismatch(pod, this.user, this.image);
    if (!why) {
      // The idle settings are left out: they only say when the pod ends itself, which its user can
      // bring about anyway, and a toolbox keeps the ones it was made with when the add-on's change.
      const data = await this.vcfa.configMap(this.ns, this.name);
      const want = Object.entries(this.settingsData).filter(([k]) => k !== IDLE_KEY);
      const same =
        data !== undefined &&
        Object.keys(data).filter((k) => k !== IDLE_KEY).length === want.length &&
        want.every(([k, v]) => data[k] === v);
      if (!same) {
        why = `its settings, ConfigMap ${this.name}, are not what VKS Terminal gave it`;
      }
    }
    if (why) {
      throw new Error(
        `Your toolbox pod ${this.name} is not the toolbox VKS Terminal makes (${why}), ` +
          'so it does not get your session. Recreate toolbox to replace it ' +
          '(its shell and files are lost), or ask your administrator to remove it.',
      );
    }
  }

  /**
   * Checks, just before the user's session token is passed on, that the pod is still the one
   * waitReady checked (the same UID) and still the toolbox VKS Terminal makes: a pod deleted and
   * made again under the same name in the meantime gets nothing.
   */
  async verify(): Promise<void> {
    const pod = await this.vcfa.pod(this.ns, this.name);
    if (!pod) {
      throw new Error(`Toolbox pod ${this.name} was deleted.`);
    }
    if (!this.uid || pod.metadata.uid !== this.uid) {
      throw new Error(`Toolbox pod ${this.name} was replaced since it was checked; connect again.`);
    }
    await this.check(pod);
  }

  /**
   * Whether the pod waitReady checked has vks-terminal-shell, for shellCommand. Asked once per pod
   * (by UID); if the question fails for any reason, the answer is no, and the shell starts with the
   * script, which works in every toolbox.
   */
  hasShell(): Promise<boolean> {
    const uid = this.uid;
    if (!uid) {
      return Promise.resolve(false);
    }
    let answer = shells.get(uid);
    if (!answer) {
      const url = this.vcfa.execUrl(this.ns, this.name, SHELL_CHECK_COMMAND, { tty: false });
      answer = runExec(url, '', 15_000).then(
        (out) => out.startsWith('vks-terminal-shell '),
        () => false,
      );
      shells.set(uid, answer);
    }
    return answer;
  }

  /**
   * Whether the pod waitReady checked has vks-terminal-files, so it can take uploads. Asked once per
   * pod (by UID), as hasShell is; a failed question is asked again next time.
   */
  canUpload(): Promise<boolean> {
    const uid = this.uid;
    if (!uid) {
      return Promise.resolve(false);
    }
    let answer = uploaders.get(uid);
    if (!answer) {
      const url = this.vcfa.execUrl(this.ns, this.name, FILES_CHECK_COMMAND, { tty: false });
      answer = runExec(url, '', 15_000).then(
        (out) => out.startsWith('vks-terminal-files '),
        (e: unknown) => {
          // A toolbox without the program fails the exec; anything else is worth saying.
          if (/no such file|not found|executable file/i.test(message(e))) {
            return false;
          }
          uploaders.delete(uid);
          throw e;
        },
      );
      uploaders.set(uid, answer);
    }
    return answer;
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
      await this.check(existing);
      return;
    }
    progress.alive();
    if (existing) {
      progress.note(
        toolboxEndedUnused(existing)
          ? `Your toolbox pod ${this.name} ended by itself after it went unused, ` +
              'and its files went with it; making a new one.'
          : `Your toolbox pod ${this.name} has stopped (${podState(existing)}) ` +
              'and cannot run again; replacing it.',
      );
      await this.vcfa.delete(this.ns, 'pods', this.name);
      await this.waitGone(progress);
    }
    await this.create(progress);
  }

  /**
   * Creates the pod and its ConfigMap, once the cluster is ready and has the vks-terminal add-on.
   * A pod of the same name that appeared meanwhile is checked by waitReady like any other.
   */
  private async create(progress: Progress): Promise<void> {
    const { ns, name } = this;
    const { configMap, pod, image } = await this.expected();
    progress.alive();
    progress.note(
      `Creating your toolbox pod ${name} in vSphere Namespace ${ns.name} (image ${image}).`,
    );
    await this.vcfa.putConfigMap(ns, configMap);
    try {
      await this.vcfa.createPod(ns, pod);
    } catch (e) {
      // A pod of that name appeared a moment ago: waitReady checks it like any other.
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
      return pod && addon ? toolboxOutdated(pod, addon, cluster, settings) : '';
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
   * Waits for the toolbox's install to finish, showing the pod's state and install log meanwhile,
   * then checks the pod is the toolbox VKS Terminal makes and remembers its UID (see verify).
   */
  async waitReady(progress: Progress): Promise<void> {
    this.uid = '';
    await this.untilReady(progress);
    const pod = await this.vcfa.pod(this.ns, this.name);
    progress.alive();
    if (!pod?.metadata.uid) {
      throw new Error(`Toolbox pod ${this.name} was deleted.`);
    }
    await this.check(pod);
    this.uid = pod.metadata.uid;
  }

  private async untilReady(progress: Progress): Promise<void> {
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
        const pull = !/ErrImagePull|ImagePullBackOff/.test(state)
          ? ' Recreate it to try again.'
          : this.ownImage
            ? ` The toolbox image cannot be pulled: ${this.image} is your provider's own, and the ` +
              'Supervisor must be able to pull it without a pull secret; ask whoever manages ' +
              'VKS Terminal.'
            : ' The toolbox image cannot be pulled: there may be none for this Kubernetes ' +
              'version yet, or the registry is out of reach; ask whoever manages the cluster.';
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
          agreed(lines);
          return;
        }
        const failed = lines.includes(FAILED_LINE);
        const from = failed && shown === 0 ? Math.max(0, lines.length - 30) : shown;
        for (const l of lines.slice(from)) {
          progress.note(l);
        }
        shown = Math.max(shown, lines.length);
        if (lines.includes(READY_LINE)) {
          agreed(lines);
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
