// Calls to VCF Automation as the signed-in portal user: the CCI API for vSphere Namespaces and
// each vSphere Namespace's Kubernetes API (through VCF Automation's proxy) for clusters,
// ClusterAddons, pods and ConfigMaps. Every request carries the user's own portal token, so the
// user's own rights apply; the plugin holds no other credential.
import { Injectable, inject } from '@angular/core';
// Supplied by the portal at run time (shared, not bundled: see webpack.config.js).
import { AuthTokenHolderService, SESSION_ORGANIZATION } from '@vcfa/container-hooks';
import { filter, firstValueFrom, of, timeout } from 'rxjs';
import type {
  ClusterAddonObject,
  ClusterObject,
  DataObject,
  List,
  PodObject,
  ProjectObject,
  SupervisorNamespaceObject,
} from './kubernetes-objects';
import { type PluginSettings, readSettings } from './plugin-settings';

export class ApiError extends Error {
  constructor(
    readonly status: number,
    message: string,
  ) {
    super(message);
  }
}

export interface VsphereNamespace {
  name: string;
  project: string;
  phase: string;
  /**
   * Path of the vSphere Namespace's Kubernetes API on this VCF Automation, e.g.
   * /proxy/k8s/namespaces/urn:…
   */
  endpoint: string;
}

/** A project whose vSphere Namespaces could not be listed, and why. */
export interface ProjectFailure {
  project: string;
  error: string;
}

export interface VksCluster {
  name: string;
  uid: string;
  version: string;
  phase: string;
  /** The control plane is up, so the cluster's kubeconfig Secret exists. */
  ready: boolean;
}

/** A VKS cluster's API server address and the CA (PEM) that signs its certificate. */
export interface ClusterAccess {
  server: string;
  ca: string;
}

/**
 * The vks-terminal add-on on a cluster (addon/ in this repository): VKS makes ConfigMap
 * <cluster>-vks-terminal in the cluster's vSphere Namespace from the cluster's AddonConfig. VKS
 * Terminal offers a terminal only for clusters that have it.
 */
export interface AddonSettings {
  /** The toolbox images, one tag per Kubernetes minor version. */
  imageRepository: string;
  addonVersion: string;
  /**
   * Hours after which a toolbox pod ends by itself when unused, and when still at work but nobody
   * has been connected (0: never). An add-on from before these settings has neither: 8 and 24.
   */
  idleHours: number;
  busyHours: number;
}

/** The add-on's idle hours when its ConfigMap has none. */
export const DEFAULT_IDLE_HOURS = 8;
export const DEFAULT_BUSY_HOURS = 24;

const CCI = '/cci/kubernetes/apis';
const SNS = `${CCI}/infrastructure.cci.vmware.com/v1alpha2`;
const PROJECTS = `${CCI}/project.cci.vmware.com/v1alpha2/projects`;
const enc = encodeURIComponent;

/** A kubeconfig's server line (an https address) and certificate-authority-data line. */
const SERVER_LINE = /^\s*server:\s*["']?(https:\/\/[A-Za-z0-9.-]+(:[0-9]+)?)\/?["']?\s*$/m;
const CA_LINE = /^\s*certificate-authority-data:\s*["']?([A-Za-z0-9+/=]+)["']?\s*$/m;
const PEM = /^-----BEGIN CERTIFICATE-----[\s\S]*-----END CERTIFICATE-----$/;

/** The claims of a JWT (its middle part, base64url JSON), or undefined if they cannot be read. */
function jwtClaims(jwt: string): Record<string, unknown> | undefined {
  try {
    const base64 = (jwt.split('.')[1] ?? '').replace(/-/g, '+').replace(/_/g, '/');
    const bytes = Uint8Array.from(atob(base64), (c) => c.charCodeAt(0));
    const claims: unknown = JSON.parse(new TextDecoder().decode(bytes));
    return claims !== null && typeof claims === 'object'
      ? (claims as Record<string, unknown>)
      : undefined;
  } catch {
    return undefined;
  }
}

/** Does this JWT expire within this many milliseconds? */
function expiresSoon(jwt: string, ms: number): boolean {
  const exp = jwtClaims(jwt)?.['exp'];
  return typeof exp === 'number' && exp * 1000 < Date.now() + ms;
}

function endpointPath(url?: string): string {
  return url ? new URL(url, location.origin).pathname.replace(/\/+$/, '') : '';
}

async function reason(res: Response): Promise<string> {
  const text = await res.text().catch(() => '');
  let detail = text;
  try {
    const body = JSON.parse(text);
    detail = body.message || body.error_description || body.error || text;
  } catch {
    // not JSON
  }
  return `HTTP ${res.status}${detail ? ` ${String(detail).slice(0, 300)}` : ''}`;
}

function clusterInfo(c: ClusterObject): VksCluster {
  return {
    name: c.metadata.name,
    uid: c.metadata.uid ?? '',
    version: c.spec?.topology?.version ?? '',
    phase: c.status?.phase ?? '',
    ready:
      c.status?.controlPlaneReady === true ||
      c.status?.initialization?.controlPlaneInitialized === true,
  };
}

function base64Decode(b64: string): string {
  try {
    return atob(b64);
  } catch {
    return '';
  }
}

export function message(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}

@Injectable()
export class Vcfa {
  private readonly tokens = inject(AuthTokenHolderService, { optional: true });
  /** The organization's name (what users sign in to). */
  readonly org = inject(SESSION_ORGANIZATION, { optional: true }) ?? '';
  private settings$?: Promise<PluginSettings>;

  /**
   * The user's portal session token. One that expires within VALID_MS (half a minute unless
   * given) is first renewed through the portal, as the SDK's own requests do: the page waits up
   * to 20 seconds for the portal to hand out a newer one, then makes do with what it has.
   */
  async token(validMs = 30_000): Promise<string> {
    const holder = this.tokens;
    if (!holder) {
      throw new Error('The portal gave this page no session token.');
    }
    let jwt = holder.jwt;
    if ((!jwt || expiresSoon(jwt, validMs)) && holder.jwtAsync) {
      jwt = await firstValueFrom(
        holder.jwtAsync.pipe(
          filter((t) => !!t && !expiresSoon(t, validMs)),
          timeout({ first: 20_000, with: () => of(holder.jwt) }),
        ),
      );
    }
    if (!jwt) {
      throw new Error('Your portal session has no token; sign in again.');
    }
    return jwt;
  }

  private async call(
    method: string,
    path: string,
    body?: unknown,
    accept = 'application/json',
  ): Promise<Response> {
    const headers: Record<string, string> = {
      Accept: accept,
      Authorization: `Bearer ${await this.token()}`,
    };
    if (body !== undefined) {
      headers['Content-Type'] = 'application/json';
    }
    const res = await fetch(path, {
      method,
      headers,
      credentials: 'same-origin',
      cache: 'no-store',
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    if (!res.ok) {
      const short = path
        .replace(/^\/proxy\/k8s\/namespaces\/[^/]+/, '')
        .replace(/^\/cci\/kubernetes/, '');
      throw new ApiError(res.status, `${method} ${short}: ${await reason(res)}`);
    }
    return res;
  }

  private async json<T>(method: string, path: string, body?: unknown): Promise<T> {
    const text = await (await this.call(method, path, body)).text();
    return (text ? JSON.parse(text) : {}) as T;
  }

  private get<T>(path: string): Promise<T> {
    return this.json<T>('GET', path);
  }

  /** The items of a Kubernetes list. */
  private async list<T>(path: string): Promise<T[]> {
    return (await this.get<List<T>>(path)).items ?? [];
  }

  /**
   * The vSphere Namespaces the user can see, in all projects, and the projects whose vSphere
   * Namespaces could not be listed, with why (a project the user may not list, 403, has none to
   * show them and is left out).
   */
  async namespaces(): Promise<{ namespaces: VsphereNamespace[]; failed: ProjectFailure[] }> {
    let items: SupervisorNamespaceObject[];
    const failed: ProjectFailure[] = [];
    try {
      items = await this.list<SupervisorNamespaceObject>(`${SNS}/supervisornamespaces`);
    } catch (e) {
      if (!(e instanceof ApiError) || (e.status !== 403 && e.status !== 404)) {
        throw e;
      }
      // No right to list across projects: list each project the user can see.
      const projects = await this.list<ProjectObject>(PROJECTS);
      const lists = await Promise.all(
        projects.map((p) =>
          this.list<SupervisorNamespaceObject>(
            `${SNS}/namespaces/${enc(p.metadata.name)}/supervisornamespaces`,
          ).catch((e: unknown): SupervisorNamespaceObject[] => {
            if (!(e instanceof ApiError && e.status === 403)) {
              failed.push({ project: p.metadata.name, error: message(e) });
            }
            return [];
          }),
        ),
      );
      items = lists.flat();
    }
    const namespaces = items
      .map((i) => ({
        name: i.metadata.name,
        project: i.metadata.namespace ?? '',
        phase: i.status?.phase ?? '',
        endpoint: endpointPath(i.status?.namespaceEndpointURL),
      }))
      .sort((a, b) => a.project.localeCompare(b.project) || a.name.localeCompare(b.name));
    return { namespaces, failed: failed.sort((a, b) => a.project.localeCompare(b.project)) };
  }

  private clusterApi(ns: VsphereNamespace): string {
    return `${ns.endpoint}/apis/cluster.x-k8s.io/v1beta1/namespaces/${enc(ns.name)}/clusters`;
  }

  private core(ns: VsphereNamespace): string {
    return `${ns.endpoint}/api/v1/namespaces/${enc(ns.name)}`;
  }

  /** The VKS clusters in a vSphere Namespace (none where Cluster API is not served). */
  async clusters(ns: VsphereNamespace): Promise<VksCluster[]> {
    try {
      const clusters = await this.list<ClusterObject>(this.clusterApi(ns));
      return clusters.map(clusterInfo).sort((a, b) => a.name.localeCompare(b.name));
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) {
        return [];
      }
      throw e;
    }
  }

  async cluster(ns: VsphereNamespace, name: string): Promise<VksCluster> {
    return clusterInfo(await this.get<ClusterObject>(`${this.clusterApi(ns)}/${enc(name)}`));
  }

  /**
   * A cluster's API server address and CA, from its kubeconfig Secret (CLUSTER-kubeconfig): a
   * vSphere Namespace keeps them nowhere else. The Secret also holds the cluster's administrator
   * credential; only the address and the CA are taken from it, and nothing else of it is kept or
   * passed on.
   */
  async clusterAccess(ns: VsphereNamespace, cluster: string): Promise<ClusterAccess> {
    const secret = `${cluster}-kubeconfig`;
    let value = '';
    try {
      const kubeconfigSecret = await this.get<DataObject>(
        `${this.core(ns)}/secrets/${enc(secret)}`,
      );
      value = kubeconfigSecret.data?.['value'] ?? '';
    } catch (e) {
      if (e instanceof ApiError && (e.status === 403 || e.status === 404)) {
        throw new Error(
          `Cannot read Secret ${secret}, where cluster ${cluster}'s API server address and CA ` +
            `are (HTTP ${e.status}), so your toolbox could not reach the cluster.`,
        );
      }
      throw e;
    }
    const kubeconfig = base64Decode(value);
    const server = SERVER_LINE.exec(kubeconfig)?.[1] ?? '';
    const ca = base64Decode(CA_LINE.exec(kubeconfig)?.[1] ?? '').trim();
    if (!server || !PEM.test(ca)) {
      throw new Error(`Secret ${secret} names no API server or CA for cluster ${cluster}.`);
    }
    return { server, ca: `${ca}\n` };
  }

  /**
   * The vks-terminal add-on's settings for a cluster, or undefined if the cluster does not have
   * it.
   */
  async addon(ns: VsphereNamespace, cluster: string): Promise<AddonSettings | undefined> {
    const configMap = `${cluster}-vks-terminal`;
    let data: Record<string, string> | undefined;
    try {
      data = (await this.get<DataObject>(`${this.core(ns)}/configmaps/${enc(configMap)}`)).data;
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) {
        return undefined;
      }
      throw e;
    }
    const imageRepository = data?.['imageRepository'] ?? '';
    if (!imageRepository) {
      throw new Error(
        `ConfigMap ${configMap} names no toolbox image repository (imageRepository).`,
      );
    }
    const hours = (key: string, fallback: number): number => {
      const value = data?.[key];
      if (value === undefined || value === '') {
        return fallback;
      }
      if (!/^[0-9]{1,4}$/.test(value)) {
        throw new Error(
          `ConfigMap ${configMap} has an invalid ${key} (${value}): ` +
            'it must be a whole number of hours, 0 for never.',
        );
      }
      return Number(value);
    };
    return {
      imageRepository,
      addonVersion: data?.['addonVersion'] ?? '',
      idleHours: hours('idleHours', DEFAULT_IDLE_HOURS),
      busyHours: hours('busyHours', DEFAULT_BUSY_HOURS),
    };
  }

  /**
   * The cluster's vks-terminal ClusterAddon (CLUSTER-vks-terminal), which VKS keeps on the
   * Supervisor for each cluster an AddonInstall selects, or undefined if there is none. Users may
   * not be allowed to read it (an ApiError with status 403).
   */
  async clusterAddon(
    ns: VsphereNamespace,
    cluster: string,
  ): Promise<ClusterAddonObject | undefined> {
    const path =
      `${ns.endpoint}/apis/addons.kubernetes.vmware.com/v1alpha1/namespaces/${enc(ns.name)}` +
      `/clusteraddons/${enc(`${cluster}-vks-terminal`)}`;
    try {
      return await this.get<ClusterAddonObject>(path);
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) {
        return undefined;
      }
      throw e;
    }
  }

  /** The pods in a vSphere Namespace that match a label selector. */
  pods(ns: VsphereNamespace, labelSelector: string): Promise<PodObject[]> {
    return this.list<PodObject>(`${this.core(ns)}/pods?labelSelector=${enc(labelSelector)}`);
  }

  /** A pod, or undefined if there is none. */
  async pod(ns: VsphereNamespace, name: string): Promise<PodObject | undefined> {
    try {
      return await this.get<PodObject>(`${this.core(ns)}/pods/${enc(name)}`);
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) {
        return undefined;
      }
      throw e;
    }
  }

  async createPod(ns: VsphereNamespace, pod: object): Promise<void> {
    await this.json('POST', `${this.core(ns)}/pods`, pod);
  }

  /** Deletes a pod or ConfigMap; one that is already gone is fine. */
  async delete(ns: VsphereNamespace, kind: 'pods' | 'configmaps', name: string): Promise<void> {
    try {
      await this.json('DELETE', `${this.core(ns)}/${kind}/${enc(name)}`);
    } catch (e) {
      if (!(e instanceof ApiError && e.status === 404)) {
        throw e;
      }
    }
  }

  /** A ConfigMap's data, or undefined if there is no such ConfigMap. */
  async configMap(ns: VsphereNamespace, name: string): Promise<Record<string, string> | undefined> {
    try {
      return (await this.get<DataObject>(`${this.core(ns)}/configmaps/${enc(name)}`)).data ?? {};
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) {
        return undefined;
      }
      throw e;
    }
  }

  /** Creates or replaces a ConfigMap. */
  async putConfigMap(ns: VsphereNamespace, cm: { metadata: { name: string } }): Promise<void> {
    try {
      await this.json('PUT', `${this.core(ns)}/configmaps/${enc(cm.metadata.name)}`, cm);
    } catch (e) {
      if (!(e instanceof ApiError && e.status === 404)) {
        throw e;
      }
      await this.json('POST', `${this.core(ns)}/configmaps`, cm);
    }
  }

  /** The log of a pod's toolbox container. */
  async podLog(ns: VsphereNamespace, name: string): Promise<string> {
    const path = `${this.core(ns)}/pods/${enc(name)}/log?container=toolbox`;
    return (await this.call('GET', path, undefined, 'text/plain, */*')).text();
  }

  /**
   * The signed-in user's name (the token's preferred_username): it names the user's toolbox pods.
   */
  async userName(): Promise<string> {
    const name = jwtClaims(await this.token().catch(() => ''))?.['preferred_username'];
    if (typeof name !== 'string' || !name) {
      throw new Error(
        'The portal did not say who you are (no user name in its token), ' +
          'so there is no toolbox for you.',
      );
    }
    return name;
  }

  /**
   * The exec websocket address that runs COMMAND (see pod-commands.ts) in a pod's toolbox
   * container, with standard input; with TTY a terminal (which carries stderr too), without it
   * separate stdout and stderr. The browser's portal session cookie authenticates it. The proxy
   * decodes the query once more (see pod-commands.ts), so no argument may hold &, + or %.
   */
  execUrl(ns: VsphereNamespace, pod: string, command: string[], { tty }: { tty: boolean }): string {
    const q = new URLSearchParams();
    for (const c of command) {
      if (/[&+%]/.test(c)) {
        throw new Error(`Exec argument ${JSON.stringify(c)} would be cut or changed by the proxy.`);
      }
      q.append('command', c);
    }
    q.set('container', 'toolbox');
    q.set('stdin', 'true');
    q.set('stdout', 'true');
    q.set(tty ? 'tty' : 'stderr', 'true');
    const scheme = location.protocol === 'https:' ? 'wss' : 'ws';
    return `${scheme}://${location.host}${this.core(ns)}/pods/${enc(pod)}/exec?${q}`;
  }

  /**
   * The plugin's environment settings (assets/config.json), read once. A read that fails is not
   * kept: the next call (Refresh, Reconnect) reads them again.
   */
  settings(): Promise<PluginSettings> {
    if (!this.settings$) {
      const read = readSettings();
      this.settings$ = read;
      read.catch(() => {
        if (this.settings$ === read) {
          this.settings$ = undefined;
        }
      });
    }
    return this.settings$;
  }
}
