import { Component, OnInit, inject, output, signal } from '@angular/core';
import type { ClusterAddonObject, PodObject } from './kubernetes-objects';
import type { ImageSettings, PluginSettings } from './plugin-settings';
import {
  TOOLBOX_SELECTOR,
  podState,
  toolboxEndedUnused,
  toolboxImage,
  toolboxOutdated,
  usersToolboxes,
} from './toolbox-objects';
import { AddonSettings, ApiError, Vcfa, VksCluster, VsphereNamespace, message } from './vcfa';

export interface Target {
  ns: VsphereNamespace;
  cluster: VksCluster;
}

/**
 * What the page could read of a cluster's ClusterAddon: the object (undefined: there is none), that
 * the user may not read it, or why it could not be read.
 */
type ClusterAddonRead =
  { found: ClusterAddonObject | undefined } | { forbidden: true } | { error: string };

/** The add-on cell: its text and its tooltip. */
interface AddonCell {
  text: string;
  title: string;
}

interface Row {
  ns: VsphereNamespace;
  cluster?: VksCluster;
  /**
   * The cluster's vks-terminal add-on's settings (null: none; undefined: unknown, with addonError).
   */
  addon?: AddonSettings | null;
  addonError?: string;
  /** The add-on cell. */
  addonCell?: AddonCell;
  /** The user's toolbox pod's state; 'unknown' if the pods could not be listed. */
  toolbox?: string;
  /** The toolbox cell's tooltip: why it is unknown, or out of date. */
  toolboxTitle?: string;
  note?: string;
}

/**
 * The VKS clusters in the user's vSphere Namespaces, each with its vks-terminal add-on, the user's
 * toolbox pod for it and a button that opens its terminal.
 */
@Component({
  selector: 'vks-terminal-cluster-list',
  template: `
    <h2>VKS Terminal</h2>
    <p>
      A shell for your VKS clusters, with kubectl, helm, k9s and more acting as you. Clusters need
      the vks-terminal add-on.
    </p>
    <p class="vks-note">
      Your toolbox pod runs in the cluster's vSphere Namespace: anyone who can run commands in its
      pods can use it, and your portal session while you are connected and using it (after you
      leave, for up to an hour if the page could not remove it).
    </p>
    @if (error()) {
      <div class="alert alert-danger" role="alert">
        <div class="alert-items">
          <div class="alert-item static"><span class="alert-text">{{ error() }}</span></div>
        </div>
      </div>
    }
    <button type="button" class="btn btn-sm btn-outline"
      (click)="load()" [disabled]="loading()">Refresh</button>
    @if (loading()) {
      <span class="spinner spinner-inline">Loading…</span> Loading your VKS clusters…
    }
    @if (!loading() && rows().length === 0 && !error()) {
      <p>You have no vSphere Namespaces in this organization.</p>
    }
    @if (rows().length) {
      <table class="table table-compact">
        <thead>
          <tr>
            <th>Project</th>
            <th>vSphere Namespace</th>
            <th>VKS cluster</th>
            <th>Kubernetes</th>
            <th>Cluster status</th>
            <th>vks-terminal add-on</th>
            <th>Your toolbox pod</th>
            <th></th>
          </tr>
        </thead>
        <tbody>
          @for (r of rows(); track r.ns.name + '/' + (r.cluster?.name ?? '')) {
            <tr>
              <td>{{ r.ns.project }}</td>
              <td>{{ r.ns.name }}</td>
              @if (r.cluster; as c) {
                <td>{{ c.name }}</td>
                <td>{{ c.version }}</td>
                <td>{{ c.phase || '?' }}</td>
                <td [title]="r.addonCell?.title ?? ''">{{ r.addonCell?.text }}</td>
                <td [title]="r.toolboxTitle ?? ''">{{ r.toolbox || 'not created yet' }}</td>
                <td>
                  <button type="button" class="btn btn-sm btn-primary"
                    [disabled]="!c.ready || r.addon === null" [title]="openTitle(r, c)"
                    (click)="openTerminal.emit({ ns: r.ns, cluster: c })">Open terminal</button>
                </td>
              } @else {
                <td colspan="6"><em>{{ r.note }}</em></td>
              }
            </tr>
          }
        </tbody>
      </table>
    }
  `,
  styles: `
    p { max-width: 60rem; }
    .vks-note { margin-top: 0.25rem; font-size: 0.85em; opacity: 0.75; }
    table { margin-top: 0.5rem; }
    /* Every cell centred both ways (Clarity tables align cells to the top). */
    .table th, .table td { text-align: center; vertical-align: middle; }
  `,
})
export class ClusterListComponent implements OnInit {
  readonly openTerminal = output<Target>();
  private readonly vcfa = inject(Vcfa);
  readonly rows = signal<Row[]>([]);
  readonly loading = signal(false);
  readonly error = signal('');

  ngOnInit(): void {
    void this.load();
  }

  /** Lists the VKS clusters in every vSphere Namespace the user can see. */
  async load(): Promise<void> {
    this.loading.set(true);
    this.error.set('');
    try {
      const [{ namespaces, failed }, user, settings] = await Promise.all([
        this.vcfa.namespaces(),
        this.vcfa.userName(),
        // Only to tell which image a toolbox pulls, and whether one is out of date.
        this.vcfa.settings().catch(() => undefined),
      ]);
      const perNamespace = await Promise.all(
        namespaces.map((ns) => this.namespaceRows(ns, user, settings)),
      );
      // A project whose vSphere Namespaces could not be listed gets a row that says so, rather
      // than seeming to have none.
      const unread: Row[] = failed.map((f) => ({
        ns: { name: '', project: f.project, phase: '', endpoint: '' },
        note: `Could not list its vSphere Namespaces: ${f.error}`,
      }));
      this.rows.set(
        [...unread, ...perNamespace.flat()].sort((a, b) =>
          a.ns.project.localeCompare(b.ns.project),
        ),
      );
    } catch (e) {
      this.error.set(message(e));
    } finally {
      this.loading.set(false);
    }
  }

  /** A vSphere Namespace's rows: one per cluster, or one saying why there are none. */
  private async namespaceRows(
    ns: VsphereNamespace,
    user: string,
    settings?: PluginSettings,
  ): Promise<Row[]> {
    if (!ns.endpoint) {
      return [{ ns, note: `Not ready (${ns.phase || 'no endpoint'})` }];
    }
    try {
      const [clusters, toolboxes] = await Promise.all([
        this.vcfa.clusters(ns),
        this.vcfa.pods(ns, TOOLBOX_SELECTOR).then(
          (p) => usersToolboxes(p, user),
          (e: unknown) => `Could not list the toolbox pods: ${message(e)}`,
        ),
      ]);
      if (clusters.length === 0) {
        return [{ ns, note: 'No VKS clusters' }];
      }
      return Promise.all(
        clusters.map((cluster) =>
          this.clusterRow(
            ns,
            cluster,
            typeof toolboxes === 'string' ? toolboxes : toolboxes.get(cluster.name),
            settings,
          ),
        ),
      );
    } catch (e) {
      return [{ ns, note: message(e) }];
    }
  }

  /**
   * A cluster's row: its add-on, read now (its settings, and its ClusterAddon where the user may
   * read it), and the state of the user's toolbox pod, if any (TOOLBOX
   * is why the pods could not be listed, if they could not), and whether it is out of date.
   */
  private async clusterRow(
    ns: VsphereNamespace,
    cluster: VksCluster,
    toolbox?: PodObject | string,
    settings?: PluginSettings,
  ): Promise<Row> {
    const row: Row = { ns, cluster };
    if (typeof toolbox === 'string') {
      row.toolbox = 'unknown';
      row.toolboxTitle = toolbox;
    } else if (toolbox && toolboxEndedUnused(toolbox)) {
      row.toolbox = 'Ended (unused)';
      row.toolboxTitle =
        'This toolbox ended by itself after it went unused, and its files went with it. ' +
        'Open terminal makes a new one.';
    } else if (toolbox) {
      row.toolbox = podState(toolbox);
    }
    const [settingsRead, clusterAddon] = await Promise.all([
      this.vcfa.addon(ns, cluster.name).then(
        (a) => ({ addon: a ?? null }),
        (e: unknown) => ({ error: message(e) }),
      ),
      this.vcfa.clusterAddon(ns, cluster.name).then(
        (found): ClusterAddonRead => ({ found }),
        (e: unknown): ClusterAddonRead =>
          e instanceof ApiError && e.status === 403 ? { forbidden: true } : { error: message(e) },
      ),
    ]);
    if ('error' in settingsRead) {
      row.addonError = settingsRead.error;
    } else {
      row.addon = settingsRead.addon;
    }
    const image = row.addon
      ? settings
        ? imageText(row.addon, cluster, settings)
        : "Toolbox image unknown: the plugin's settings could not be read."
      : '';
    row.addonCell = addonCell(cluster.name, row, clusterAddon, image);
    if (
      toolbox &&
      typeof toolbox !== 'string' &&
      !toolboxEndedUnused(toolbox) &&
      row.addon &&
      settings
    ) {
      const why = toolboxOutdated(toolbox, row.addon, cluster, settings);
      if (why) {
        row.toolbox += ' (out of date)';
        row.toolboxTitle =
          `Out of date: ${why}. ` +
          'Open the terminal and Recreate toolbox to update it (its files and shell are lost).';
      }
    }
    return row;
  }

  /** The Open terminal button's tooltip: why it is disabled, or what it does. */
  openTitle(r: Row, c: VksCluster): string {
    if (!c.ready) {
      return 'The cluster has no control plane yet';
    }
    if (r.addon === null) {
      return 'Ask whoever manages the cluster to install the vks-terminal add-on';
    }
    return `Open a terminal for ${c.name}`;
  }
}

/** The image a new toolbox pod for the cluster would pull, as ToolboxPod asks for it. */
function imageText(addon: AddonSettings, cluster: VksCluster, settings: ImageSettings): string {
  try {
    const image = toolboxImage(addon, cluster, settings);
    return settings.toolboxImage
      ? `Toolbox image: ${image} (your provider's own, not VKS Terminal's)`
      : `Toolbox image: ${image}`;
  } catch (e) {
    return message(e);
  }
}

/**
 * Whether a ClusterAddon's Ready condition, False, reports a failure rather than an install still
 * under way: its reason or message says so, or two AddonInstalls conflict over the cluster. VKS
 * documents the condition types, not their reasons, so this goes by their words.
 */
function failed(
  ready: { reason?: string; message?: string },
  conditions: { type: string; status: string }[],
): boolean {
  return (
    /fail|error|invalid|conflict/i.test(`${ready.reason ?? ''} ${ready.message ?? ''}`) ||
    conditions.some((c) => c.type === 'AddonInstallConflict' && c.status === 'True')
  );
}

/**
 * The add-on cell. With the ClusterAddon the user may read: installed (with its version),
 * installing or failed, from its Ready condition, whose message the tooltip gives. Without it
 * (403, or none): configured (with its version) if the add-on's settings are there, as they are
 * before the add-on has finished installing, or not installed. Unknown, with why, if either could
 * not be read. IMAGE is the toolbox image's line, for a cluster with the add-on's settings.
 */
function addonCell(cluster: string, row: Row, read: ClusterAddonRead, image: string): AddonCell {
  const lines = (...l: (string | undefined)[]) => l.filter((x) => x).join('\n');
  if (row.addonError) {
    return { text: 'unknown', title: row.addonError };
  }
  if ('error' in read) {
    return {
      text: 'unknown',
      title: lines(`Could not read ClusterAddon ${cluster}-vks-terminal: ${read.error}`, image),
    };
  }
  const version = row.addon?.addonVersion ? ` (${row.addon.addonVersion})` : '';
  const clusterAddon = 'found' in read ? read.found : undefined;
  if (!clusterAddon) {
    if (!row.addon) {
      return { text: 'not installed', title: '' };
    }
    return {
      text: `configured${version}`,
      title: lines(
        image,
        "The add-on has its settings for this cluster; its ClusterAddon's Ready condition on " +
          'the Supervisor says whether it has finished installing.',
      ),
    };
  }
  const conditions = clusterAddon.status?.conditions ?? [];
  const ready = conditions.find((c) => c.type === 'Ready');
  const said = ready?.message || ready?.reason;
  const release = clusterAddon.status?.releaseRef?.name;
  if (ready?.status === 'True') {
    if (!row.addon) {
      return {
        text: 'unknown',
        title:
          `ClusterAddon ${cluster}-vks-terminal is Ready, ` +
          `but ConfigMap ${cluster}-vks-terminal, with the add-on's settings, is not there.`,
      };
    }
    return { text: `installed${version}`, title: lines(image, release && `Release ${release}`) };
  }
  if (ready?.status === 'False' && failed(ready, conditions)) {
    return {
      text: 'failed',
      title: lines(
        said ?? 'The ClusterAddon is not Ready.',
        release && `Release ${release}`,
        image,
      ),
    };
  }
  return {
    text: 'installing',
    title: lines(
      said ?? 'VKS is installing the add-on on the cluster.',
      release && `Release ${release}`,
      image,
    ),
  };
}
