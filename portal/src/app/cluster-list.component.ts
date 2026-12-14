import { Component, OnInit, inject, output, signal } from '@angular/core';
import type { PodObject } from './kubernetes-objects';
import type { PluginSettings } from './plugin-settings';
import {
  TOOLBOX_SELECTOR,
  kubernetesMinor,
  podState,
  toolboxOutdated,
  usersToolboxes,
} from './toolbox-objects';
import { AddonSettings, Vcfa, VksCluster, VsphereNamespace, message } from './vcfa';
import { VERSION } from './version';

export interface Target {
  ns: VsphereNamespace;
  cluster: VksCluster;
}

interface Row {
  ns: VsphereNamespace;
  cluster?: VksCluster;
  /**
   * The cluster's vks-terminal add-on (null: not installed; undefined: unknown, with addonError).
   */
  addon?: AddonSettings | null;
  addonError?: string;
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
                <td [title]="addonTitle(r, c)">{{ addonText(r) }}</td>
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
        // Only to tell whether a toolbox is out of date.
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
   * A cluster's row: its add-on, read now, and the state of the user's toolbox pod, if any (TOOLBOX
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
    } else if (toolbox) {
      row.toolbox = podState(toolbox);
    }
    try {
      row.addon = (await this.vcfa.addon(ns, cluster.name)) ?? null;
    } catch (e) {
      row.addonError = message(e);
    }
    if (toolbox && typeof toolbox !== 'string' && row.addon && settings) {
      const why = toolboxOutdated(toolbox, row.addon, cluster, settings.registry);
      if (why) {
        row.toolbox += ' (out of date)';
        row.toolboxTitle =
          `Out of date: ${why}. ` +
          'Open the terminal and Recreate toolbox to update it (its files and shell are lost).';
      }
    }
    return row;
  }

  /** The add-on cell: installed (with its version), not installed, or unknown. */
  addonText(r: Row): string {
    if (r.addon) {
      return r.addon.addonVersion ? `installed (${r.addon.addonVersion})` : 'installed';
    }
    return r.addon === null ? 'not installed' : 'unknown';
  }

  /** The add-on cell's tooltip: why the add-on is unknown, or the cluster's toolbox image. */
  addonTitle(r: Row, c: VksCluster): string {
    if (r.addonError) {
      return r.addonError;
    }
    return r.addon
      ? `Toolbox image ${r.addon.imageRepository}:${kubernetesMinor(c.version) || '?'}-${VERSION}`
      : '';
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
