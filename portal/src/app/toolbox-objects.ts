// What a user's toolbox pod for a VKS cluster is: its name, image, labels, the pod and ConfigMap
// objects, and how its state reads. The pod runs the toolbox image for the cluster's Kubernetes
// version (vks-terminal-toolbox builds it; ../../../toolbox-images.json names the ones this version
// starts), from the repository the cluster's vks-terminal add-on names (addon/), or the one image
// the provider installed the plugin with (the installer's --toolbox-image), and holds no
// administrator credential: kubectl acts as the user, with the portal session the page passes in
// (vks-terminal-auth, in the image). toolbox-pod.ts creates and manages it.
import type { PodObject } from './kubernetes-objects';
import type { ImageSettings, PluginSettings } from './plugin-settings';
import type { AddonSettings, ClusterAccess, VksCluster, VsphereNamespace } from './vcfa';
import { TOOLBOX_DIGESTS, VERSION } from './version';

/** The label that marks toolbox pods (and their ConfigMaps), and its value. */
const NAME_LABEL = 'app.kubernetes.io/name';
const NAME = 'vks-terminal';
/** The label naming the cluster a toolbox is for. */
const CLUSTER_LABEL = 'vks-terminal/cluster';
/** The annotation naming the user a toolbox belongs to. */
const USER_ANNOTATION = 'vks-terminal/user';

/** Selects every user's toolbox pods (see usersToolboxes). */
export const TOOLBOX_SELECTOR = `${NAME_LABEL}=${NAME}`;

const SAFE = /^[A-Za-z0-9._:/@+-]*$/;
const DNS_LABEL = /^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$/;
const REPOSITORY = /^[a-z0-9]([-a-z0-9.]*[a-z0-9])?(:[0-9]+)?(\/[a-z0-9]+([._-][a-z0-9]+)*)+$/;

/**
 * The ConfigMap key of the toolbox's idle settings (toolbox-idle.env, read by toolbox start): the
 * one part of the pod's settings that its user may change without the pod losing their session
 * (see ToolboxPod), since it only says when the pod ends itself.
 */
export const IDLE_KEY = 'toolbox-idle.env';

/** What the image's start (toolbox start) prints when the pod is ready, or cannot be. */
export const READY_LINE = 'vks-terminal: ready';
export const FAILED_LINE = 'vks-terminal: install failed';

/**
 * The toolbox contracts this page knows how to run a toolbox of (vks-terminal-toolbox's
 * docs/contract.md): from OLDEST_CONTRACT to NEWEST_CONTRACT. An image from before the contract had
 * a number (the toolbox images up to 0.13.1) names none, and counts as contract 0.
 */
export const OLDEST_CONTRACT = 0;
export const NEWEST_CONTRACT = 1;
/** What toolbox start prints first on standard output: the contract its image keeps. */
const CONTRACT_LINE = /^vks-terminal: contract ([1-9][0-9]{0,8})$/;

/**
 * The toolbox contract a pod's log names, or 0 if it names none. toolbox start prints the line
 * first on standard output, but a pod's log mixes standard error in, so the line is looked for, and
 * the first one counts.
 */
export function toolboxContract(lines: string[]): number {
  for (const line of lines) {
    const found = CONTRACT_LINE.exec(line);
    if (found) {
      return Number(found[1]);
    }
  }
  return 0;
}

/**
 * Why this page cannot run a toolbox whose image keeps CONTRACT, or '' if it can. The page and the
 * image must agree on what the page runs in the pod, so a toolbox of a contract the page does not
 * know gets no terminal: recreating the pod would not change its image, so the message is for
 * whoever installed VKS Terminal.
 */
export function contractMismatch(
  contract: number,
  oldest = OLDEST_CONTRACT,
  newest = NEWEST_CONTRACT,
): string {
  const range =
    oldest === newest
      ? `contract ${newest}`
      : `contracts ${oldest === 0 ? 'up to' : `${oldest} to`} ${newest}`;
  if (contract > newest) {
    return (
      `The toolbox image keeps toolbox contract ${contract}, which is newer than this version of ` +
      `VKS Terminal (${VERSION}) knows: it runs toolboxes of ${range}. Ask whoever manages VKS ` +
      'Terminal to upgrade it, or to use a toolbox image made for this version.'
    );
  }
  if (contract < oldest) {
    const theirs =
      contract === 0 ? 'is from before toolbox contracts' : `keeps toolbox contract ${contract}`;
    return (
      `The toolbox image ${theirs}, which is too old for this version of VKS Terminal ` +
      `(${VERSION}): it runs toolboxes of ${range}. Ask whoever manages VKS Terminal to use a ` +
      'toolbox image made for this version.'
    );
  }
  return '';
}

/**
 * The size limit of a toolbox's home folder: vks-terminal-files (vks-terminal-toolbox's
 * auth/internal/upload, HomeLimit) counts uploads against it, and VKS Terminal for vCenter's pods
 * have the same.
 */
export const HOME_LIMIT = '2Gi';

async function sha256Prefix(text: string): Promise<string> {
  const digest = new Uint8Array(
    await crypto.subtle.digest('SHA-256', new TextEncoder().encode(text)),
  );
  return Array.from(digest.slice(0, 4), (b) => b.toString(16).padStart(2, '0')).join('');
}

/**
 * The name of a user's toolbox pod (and ConfigMap) for a cluster: <cluster>-toolbox-<user>. The
 * user part is the user name in lower case (A-Z only) with every run of other characters than a-z
 * and 0-9 as one '-'. If that changed the name, or the pod name would be longer than 63
 * characters, the part is cut to fit and ends in the first 8 hex digits of the user name's
 * SHA-256, so different users never share a pod.
 */
export async function toolboxName(cluster: string, user: string): Promise<string> {
  const prefix = `${cluster}-toolbox-`;
  const lower = user.replace(/[A-Z]/g, (c) => c.toLowerCase());
  const slug = lower
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+/, '')
    .replace(/-+$/, '');
  const room = 63 - prefix.length;
  let part = slug;
  if (!slug || slug !== lower || slug.length > room) {
    const keep = slug.slice(0, Math.max(0, room - 9)).replace(/-+$/, '');
    const hash = await sha256Prefix(user);
    part = keep ? `${keep}-${hash}` : hash;
  }
  const name = prefix + part;
  if (!DNS_LABEL.test(name)) {
    throw new Error(
      `Cluster ${cluster} has no toolbox: its name is not a DNS label of at most 46 characters.`,
    );
  }
  return name;
}

/** The user a toolbox pod belongs to (empty for a pod made before toolboxes were per user). */
export function toolboxUser(pod: PodObject): string {
  return pod.metadata.annotations?.[USER_ANNOTATION] ?? '';
}

/** USER's own toolbox pods among PODS (as TOOLBOX_SELECTOR selects them), by cluster name. */
export function usersToolboxes(pods: PodObject[], user: string): Map<string, PodObject> {
  const toolboxes = new Map<string, PodObject>();
  for (const p of pods) {
    const cluster = p.metadata.labels?.[CLUSTER_LABEL];
    if (cluster && toolboxUser(p) === user) {
      toolboxes.set(cluster, p);
    }
  }
  return toolboxes;
}

/** The Kubernetes minor version of a cluster version such as v1.36.6+vmware.2 (1.36), or ''. */
export function kubernetesMinor(version: string): string {
  return /^v?(1\.[0-9]+)\./.exec(version)?.[1] ?? '';
}

/**
 * The repository an image is pulled from: as given, or, with a private registry that holds a copy
 * of the release (the installer's --registry), the same path on that registry instead of ghcr.io and
 * its owner: ghcr.io/b-team-hq/vks-terminal/vks-terminal becomes
 * registry.example.com/vks-terminal/vks-terminal. A digest is the same on either.
 */
export function relocated(repository: string, registry: string): string {
  return registry
    ? repository.replace(/^ghcr\.io\/[a-z0-9]([-a-z0-9]*[a-z0-9])?\//, `${registry}/`)
    : repository;
}

/**
 * The toolbox image for a cluster: the image of the cluster's Kubernetes minor version that this
 * version of the plugin was built with (toolbox-images.json), from the repository the add-on names
 * (on the private registry, if the plugin has one). The plugin knows each image's digest and
 * starts the image by it, as <repository>@sha256:..., so a tag moved since cannot change what
 * users run. Only those images are known to match what this plugin expects of a pod.
 *
 * With a toolbox image of the provider's own (the installer's --toolbox-image), every cluster's
 * toolbox runs that image, as it is named: whatever the cluster's Kubernetes version, the add-on's
 * repository and the private registry. It is named by its digest too. Which toolbox contract it
 * keeps is read from the pod's log when it starts (toolboxContract).
 */
export function toolboxImage(
  addon: AddonSettings,
  cluster: VksCluster,
  settings: ImageSettings,
): string {
  if (settings.toolboxImage) {
    return settings.toolboxImage;
  }
  const registry = settings.registry;
  const minor = kubernetesMinor(cluster.version);
  if (!minor) {
    throw new Error(
      `Cluster ${cluster.name} has no Kubernetes version the toolbox knows ` +
        `(${cluster.version || 'none'}).`,
    );
  }
  const repository = relocated(addon.imageRepository, registry);
  if (!REPOSITORY.test(repository)) {
    throw new Error(
      `The vks-terminal add-on of cluster ${cluster.name} names no valid image repository ` +
        `(${repository}).`,
    );
  }
  const digest = TOOLBOX_DIGESTS[minor];
  if (!digest) {
    throw new Error(
      `VKS Terminal ${VERSION} has no toolbox image for Kubernetes ${minor} ` +
        `(cluster ${cluster.name}).`,
    );
  }
  return `${repository}@${digest}`;
}

/**
 * The pod's settings file, vks-terminal.env, for the image's toolbox start and vks-terminal-auth:
 * KEY='value' lines, the values restricted to safe characters.
 */
function settingsFile(values: [string, string][]): string {
  return values
    .map(([key, value]) => {
      if (!SAFE.test(value)) {
        throw new Error(`Unexpected characters in the ${key} setting: ${value}`);
      }
      return `${key}='${value}'\n`;
    })
    .join('');
}

/**
 * Why a user's existing toolbox pod is not what this plugin would make now, or '' if it is: it was
 * made by another VKS Terminal version (an upgrade), or runs another image (the cluster moved to
 * another Kubernetes minor version, or the plugin to another registry or another toolbox image of
 * the provider's own). Such a pod keeps running,
 * with the user's files and shell, until the user recreates it: the page only says so.
 */
export function toolboxOutdated(
  pod: PodObject,
  addon: AddonSettings,
  cluster: VksCluster,
  settings: ImageSettings,
): string {
  const version = pod.metadata.labels?.['app.kubernetes.io/version'] ?? '';
  if (version !== VERSION) {
    return `it was made by ${version ? `VKS Terminal ${version}` : 'an earlier VKS Terminal'}, and this is ${VERSION}`;
  }
  let image: string;
  try {
    image = toolboxImage(addon, cluster, settings);
  } catch {
    return '';
  }
  const running = pod.spec?.containers?.find((c) => c.name === 'toolbox')?.image ?? '';
  if (running && running !== image) {
    const minor = settings.toolboxImage ? '' : kubernetesMinor(cluster.version);
    return (
      `it runs image ${running}, and the current one is ${image}` +
      (minor ? ` (for Kubernetes ${minor})` : '')
    );
  }
  return '';
}

/** The ConfigMap and pod of a user's toolbox for a cluster, and the image the pod runs. */
export function toolboxObjects(o: {
  ns: VsphereNamespace;
  cluster: VksCluster;
  access: ClusterAccess;
  org: string;
  settings: PluginSettings;
  addon: AddonSettings;
  name: string;
  user: string;
}): {
  configMap: { metadata: { name: string }; data: Record<string, string> };
  pod: object;
  image: string;
} {
  const name = o.name;
  const image = toolboxImage(o.addon, o.cluster, o.settings);
  const env = settingsFile([
    ['VCFA_URL', o.settings.vcfaUrl],
    ['ORG', o.org],
    ['PROJECT', o.ns.project],
    ['NAMESPACE', o.ns.name],
    ['NAMESPACE_ENDPOINT', o.ns.endpoint],
    ['CLUSTER', o.cluster.name],
    ['CLUSTER_UID', o.cluster.uid],
    ['CLUSTER_SERVER', o.access.server],
  ]);
  const metadata = {
    name,
    namespace: o.ns.name,
    labels: {
      [NAME_LABEL]: NAME,
      'app.kubernetes.io/instance': name,
      // The version of the plugin that made it, and of its image.
      'app.kubernetes.io/version': VERSION,
      [CLUSTER_LABEL]: o.cluster.name,
    },
    annotations: { [USER_ANNOTATION]: o.user },
    // Deleting the cluster deletes its toolbox.
    ownerReferences: [
      {
        apiVersion: 'cluster.x-k8s.io/v1beta1',
        kind: 'Cluster',
        name: o.cluster.name,
        uid: o.cluster.uid,
      },
    ],
  };
  // The pod's settings and CAs only: everything else is in the image.
  const data: Record<string, string> = {
    'vks-terminal.env': env,
    'cluster-ca.crt': o.access.ca,
    [IDLE_KEY]: idleSettings(o.addon),
  };
  if (o.settings.ca) {
    data['ca.crt'] = o.settings.ca;
  }
  const configMap = { apiVersion: 'v1', kind: 'ConfigMap', metadata, data };
  // The state volume (the session token and the cluster certificate) is in memory, never on the
  // pod's disk. The others have the size limits of VKS Terminal for vCenter's pods: uploads
  // (vks-terminal-files) check what is left of the home folder's before they write.
  const writable = (n: string, memory?: boolean, sizeLimit?: string) => ({
    name: n,
    emptyDir: memory ? { medium: 'Memory', sizeLimit: '16Mi' } : sizeLimit ? { sizeLimit } : {},
  });
  // A vSphere Pod's size is its limits; CPU and memory requests would become vSphere reservations.
  // The image's user (toolbox, 1000) without privileges, on a read-only root filesystem: the
  // image's start needs only the settings (/opt/vks-terminal) and three writable directories.
  const pod = {
    apiVersion: 'v1',
    kind: 'Pod',
    metadata,
    spec: {
      // No service account token and no service environment variables: kubectl in the pod acts
      // only as the user, and has nothing to fall back on if the user's kubeconfig is missing.
      automountServiceAccountToken: false,
      enableServiceLinks: false,
      // toolbox start exits 0 only when it ends an unused toolbox (idleSettings), which ends the
      // pod for good; a crash restarts the container, with the user's files.
      restartPolicy: 'OnFailure',
      securityContext: {
        runAsNonRoot: true,
        runAsUser: 1000,
        runAsGroup: 1000,
        seccompProfile: { type: 'RuntimeDefault' },
      },
      containers: [
        {
          name: 'toolbox',
          image,
          imagePullPolicy: 'Always',
          resources: {
            limits: { cpu: '2', memory: '2Gi', 'ephemeral-storage': '4Gi' },
            requests: { cpu: '0', memory: '0' },
          },
          securityContext: {
            allowPrivilegeEscalation: false,
            readOnlyRootFilesystem: true,
            capabilities: { drop: ['ALL'] },
          },
          volumeMounts: toolboxVolumes(name).map((v) => ({
            name: v.name,
            mountPath: v.mountPath,
            ...(v.configMap ? { readOnly: true } : {}),
          })),
        },
      ],
      volumes: toolboxVolumes(name).map((v) =>
        v.configMap
          ? { name: v.name, configMap: { name: v.configMap, defaultMode: 0o444 } }
          : writable(v.name, v.memory, v.sizeLimit),
      ),
    },
  };
  return { configMap, pod, image };
}

/**
 * The toolbox's idle settings, toolbox-idle.env, from the add-on's: toolbox start ends the pod after
 * IDLE_HOURS with nobody connected and nothing running in it, or BUSY_HOURS after anyone was last
 * connected even if something still runs (0: never).
 */
export function idleSettings(addon: AddonSettings): string {
  const hours = (n: number) => String(Number.isInteger(n) && n >= 0 && n <= 8760 ? n : 0);
  return `IDLE_HOURS='${hours(addon.idleHours)}'\nBUSY_HOURS='${hours(addon.busyHours)}'\n`;
}

/**
 * Whether POD ended by itself because it went unused (toolbox start's idle end): it succeeded,
 * which nothing else makes a toolbox do.
 */
export function toolboxEndedUnused(pod: PodObject): boolean {
  return pod.status?.phase === 'Succeeded';
}

/** The volumes of a toolbox pod named NAME, and where its container mounts them. */
function toolboxVolumes(
  name: string,
): { name: string; mountPath: string; configMap?: string; memory?: boolean; sizeLimit?: string }[] {
  return [
    { name: 'settings', mountPath: '/opt/vks-terminal', configMap: name },
    { name: 'state', mountPath: '/var/lib/vks-terminal', memory: true },
    // HOME_LIMIT is vks-terminal-files's HomeLimit.
    { name: 'home', mountPath: '/home/toolbox', sizeLimit: HOME_LIMIT },
    { name: 'tmp', mountPath: '/tmp', sizeLimit: '1Gi' },
  ];
}

/**
 * Why POD is not a toolbox this plugin would give USER's session token to, or '' if it is: it must
 * belong to USER and be the pod toolboxObjects makes, running IMAGE. The annotation alone proves
 * nothing, since whoever creates a pod sets it; so the pod must also run the plugin's own image
 * (by digest, in a release), with the image's own command, no service account token, and no
 * other containers, environment, hooks or volumes that could read what the page passes in.
 */
export function toolboxMismatch(pod: PodObject, user: string, image: string): string {
  if (toolboxUser(pod) !== user) {
    return `it belongs to ${toolboxUser(pod) || 'nobody in particular'}`;
  }
  const spec = pod.spec ?? {};
  const containers = spec.containers ?? [];
  if (containers.length !== 1 || containers[0].name !== 'toolbox') {
    return 'it does not have exactly one container, toolbox';
  }
  if (spec.initContainers?.length || spec.ephemeralContainers?.length) {
    return 'it has other containers';
  }
  const c = containers[0] as Record<string, unknown> & { image?: string };
  if (c.image !== image) {
    return `it runs image ${c.image || 'none'}, not ${image}`;
  }
  // The digest the node actually ran, where it reports one. A vSphere Pod reports none (its imageID
  // reads like vks-terminal-5345aed...-v28253, on VCF 9.1), so there only the spec's image counts.
  const at = image.indexOf('@sha256:');
  const ran = /@(sha256:[0-9a-f]{64})/.exec(pod.status?.containerStatuses?.[0]?.imageID ?? '')?.[1];
  if (at >= 0 && ran && ran !== image.slice(at + 1)) {
    return `it ran image ${ran}, not ${image.slice(at + 1)}`;
  }
  for (const field of ['command', 'args', 'env', 'envFrom', 'lifecycle']) {
    const v = c[field];
    if (v !== undefined && !(Array.isArray(v) && v.length === 0)) {
      return `its container sets ${field}`;
    }
  }
  if (spec.automountServiceAccountToken !== false) {
    return 'it is given a service account token';
  }
  const expected = toolboxVolumes(pod.metadata.name);
  const volumes = spec.volumes ?? [];
  const mounts = (c['volumeMounts'] ?? []) as { name?: string; mountPath?: string }[];
  const same = (a: string[], b: string[]) => a.length === b.length && a.every((x, i) => x === b[i]);
  if (
    !same(volumes.map((v) => v.name ?? '').sort(), expected.map((v) => v.name).sort()) ||
    !same(
      mounts.map((m) => `${m.name}:${m.mountPath}`).sort(),
      expected.map((v) => `${v.name}:${v.mountPath}`).sort(),
    )
  ) {
    return 'it has other volumes than a toolbox has';
  }
  for (const v of volumes) {
    const want = expected.find((e) => e.name === v.name);
    const keys = Object.keys(v).filter((k) => k !== 'name');
    const ok = want?.configMap
      ? keys.length === 1 && v.configMap?.name === want.configMap
      : keys.length === 1 &&
        v.emptyDir !== undefined &&
        // The session token goes only into memory (an earlier version kept it on disk).
        (!want?.memory || (v.emptyDir as { medium?: string }).medium === 'Memory');
    if (!ok) {
      return `its volume ${v.name} is not what a toolbox has`;
    }
  }
  return '';
}

/** A short state of a pod for the progress display, e.g. "Pending: ContainerCreating". */
export function podState(pod: PodObject): string {
  const st = pod.status ?? {};
  const c = st.containerStatuses?.[0]?.state;
  const why =
    c?.waiting?.reason ??
    c?.terminated?.reason ??
    st.reason ??
    st.conditions?.find((x) => x.status !== 'True' && x.reason)?.reason ??
    '';
  const detail = c?.waiting?.message ?? st.message ?? '';
  return (
    [st.phase ?? 'Pending', why].filter(Boolean).join(': ') +
    (detail ? ` (${detail.slice(0, 200)})` : '')
  );
}

/** Waiting reasons that do not fix themselves. */
export const STUCK = new RegExp(
  [
    'ErrImagePull',
    'ImagePullBackOff',
    'InvalidImageName',
    'CreateContainerConfigError',
    'CreateContainerError',
    'CrashLoopBackOff',
  ].join('|'),
);
