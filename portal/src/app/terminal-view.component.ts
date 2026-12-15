import {
  AfterViewInit,
  Component,
  ElementRef,
  OnDestroy,
  ViewChild,
  ViewEncapsulation,
  inject,
  input,
  output,
  signal,
} from '@angular/core';
import { FitAddon } from '@xterm/addon-fit';
import { Unicode11Addon } from '@xterm/addon-unicode11';
import { WebglAddon } from '@xterm/addon-webgl';
import { Terminal } from '@xterm/xterm';
import type { Target } from './cluster-list.component';
import { UPLOAD_COMMAND, shellCommand, shellName } from './pod-commands';
import { CloseInfo, ExecSession, UploadError, uploadExec } from './pod-exec';
import { SessionTokenRelay, TOKEN_CHECK_MS, TOKEN_RENEW_MS } from './session-token';
import { Progress, ToolboxPod } from './toolbox-pod';
import { Vcfa, VsphereNamespace, message } from './vcfa';

/**
 * preparing: making the toolbox ready, or connecting; connected; stopped: waiting for Reconnect
 * (the connection closed, or the toolbox was removed); failed: as stopped, after an error.
 */
type State = 'preparing' | 'connected' | 'stopped' | 'failed';

/**
 * Disconnect after this long without a keystroke, and have the toolbox pod forget the user's
 * session token: an open terminal left alone would otherwise keep a live token in the pod for as
 * long as the portal session lasts. The shell keeps running; Reconnect returns to it.
 */
export const IDLE_MS = 30 * 60_000;

/** Reconnect by itself this many times in a row after a dropped connection. */
const AUTO_RECONNECTS = 3;

/**
 * After the terminal changes size, wait this long for it to settle before reconnecting at the new
 * size.
 */
const RESIZE_SETTLE_MS = 500;

/** A name no other tab has: 16 random bytes in hexadecimal. */
function randomName(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) =>
    b.toString(16).padStart(2, '0'),
  ).join('');
}

/** Thrown to end a run that a newer run (or leaving the page) replaced. */
class Superseded extends Error {}

/** A size in bytes for people: 12 bytes, 3.4 KB, 5.6 MB, 1.2 GB. */
export function sizeText(n: number): string {
  const units = ['bytes', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  let v = n;
  while (v >= 1000 && i < units.length - 1) {
    v /= 1000;
    i++;
  }
  return i === 0 ? `${n} bytes` : `${v.toFixed(1)} ${units[i]}`;
}

/**
 * The upload bar: files chosen or dropped, waiting for Upload (staged); on their way (sending);
 * or what happened to the last upload (result).
 */
type UploadState =
  | { kind: 'staged'; files: File[]; skipped: string }
  | { kind: 'sending'; files: File[]; dir: string; sent: number; total: number }
  | { kind: 'result'; ok: boolean; text: string };

@Component({
  selector: 'vks-terminal-view',
  // xterm.js styles its own elements by class, so its stylesheet must not be scoped.
  encapsulation: ViewEncapsulation.None,
  styleUrls: ['../../node_modules/@xterm/xterm/css/xterm.css', './terminal-view.component.css'],
  template: `
    <div class="vks-term-bar">
      <button type="button" class="btn btn-sm btn-link"
        (click)="back.emit()">&larr; All clusters</button>
      <h3>{{ target().cluster.name }}
        <small>vSphere Namespace {{ target().ns.name }}, project {{ target().ns.project }}</small>
      </h3>
      <span class="vks-term-actions">
        <input #picker type="file" multiple hidden (change)="picked(picker)" />
        <button type="button" class="btn btn-sm btn-outline"
          [disabled]="state() !== 'connected' || upload()?.kind === 'sending'"
          [title]="uploadTitle" (click)="picker.click()">Upload files</button>
        <button type="button" class="btn btn-sm btn-outline"
          [disabled]="state() !== 'stopped' && state() !== 'failed'"
          (click)="start('open')">Reconnect</button>
        <button type="button" class="btn btn-sm btn-outline" [disabled]="state() === 'preparing'"
          [title]="recreateTitle" (click)="start('recreate')">Recreate toolbox</button>
        <button type="button" class="btn btn-sm btn-danger-outline"
          [disabled]="state() === 'preparing'" [title]="removeTitle"
          (click)="remove()">Remove toolbox</button>
      </span>
    </div>
    @if (status()) {
      <div class="alert alert-sm" [class.alert-danger]="state() === 'failed'"
        [class.alert-info]="state() !== 'failed'" role="alert">
        <div class="alert-items">
          <div class="alert-item static"><span class="alert-text">{{ status() }}</span>
            @if (cleanupFailed()) {
              <div class="alert-actions">
                <button type="button" class="btn alert-action" (click)="cleanUp()">Try again</button>
              </div>
            }
          </div>
        </div>
      </div>
    }
    @if (outdatedNote()) {
      <div class="alert alert-sm alert-warning" role="alert">
        <div class="alert-items">
          <div class="alert-item static"><span class="alert-text">{{ outdatedNote() }}</span></div>
        </div>
      </div>
    }
    @if (upload(); as u) {
      <div class="alert alert-sm vks-term-upload" role="status"
        [class.alert-info]="u.kind !== 'result' || u.ok" [class.alert-danger]="u.kind === 'result' && !u.ok">
        <div class="alert-items">
          <div class="alert-item static">
            @switch (u.kind) {
              @case ('staged') {
                <span class="alert-text">
                  Upload {{ filesText(u.files) }} to ~/
                  <input #dir type="text" class="vks-term-upload-dir" placeholder="(your home folder)"
                    aria-label="Folder in your home folder" [value]="uploadDir"
                    (input)="uploadDir = dir.value" (keydown.enter)="send()" />
                  @if (u.skipped) { <br />{{ u.skipped }} }
                </span>
                <div class="alert-actions">
                  <button type="button" class="btn alert-action" (click)="send()">Upload</button>
                  <button type="button" class="btn alert-action" (click)="dismissUpload()">Cancel</button>
                </div>
              }
              @case ('sending') {
                <span class="alert-text">
                  Uploading {{ filesText(u.files) }} to ~/{{ u.dir }}:
                  {{ percent(u.sent, u.total) }}% ({{ size(u.sent) }} of {{ size(u.total) }})
                  <progress [value]="u.sent" [max]="u.total || 1"></progress>
                </span>
                <div class="alert-actions">
                  <button type="button" class="btn alert-action" (click)="cancelUpload()">Cancel</button>
                </div>
              }
              @case ('result') {
                <span class="alert-text">{{ u.text }}</span>
                <div class="alert-actions">
                  <button type="button" class="btn alert-action" (click)="dismissUpload()">Dismiss</button>
                </div>
              }
            }
          </div>
        </div>
      </div>
    }
    @if (tokenNote()) {
      <div class="alert alert-sm alert-warning" role="alert">
        <div class="alert-items">
          <div class="alert-item static"><span class="alert-text">{{ tokenNote() }}</span></div>
        </div>
      </div>
    }
    <div #screen class="vks-term-screen" [class.vks-term-drop]="dragging()"
      (dragenter)="dragOver($event)" (dragover)="dragOver($event)"
      (dragleave)="dragging.set(false)" (drop)="dropped($event)"></div>
  `,
})
export class TerminalViewComponent implements AfterViewInit, OnDestroy {
  readonly target = input.required<Target>();
  readonly back = output<void>();
  private readonly vcfa = inject(Vcfa);
  readonly state = signal<State>('preparing');
  readonly status = signal('');
  readonly removeTitle =
    'Delete your toolbox pod and its ConfigMap, with its files, shell and your portal session, ' +
    'in every tab. To sign out of VCF Automation itself, sign out of the portal';
  readonly recreateTitle =
    'Delete your toolbox pod and create it again with the current settings (files in it are lost)';
  readonly uploadTitle =
    'Put files from this computer into your toolbox (or drop them on the terminal). They stay ' +
    'until the toolbox is removed or recreated';
  /** The upload bar, if it shows. */
  readonly upload = signal<UploadState | undefined>(undefined);
  /** Files are being dragged over the terminal. */
  readonly dragging = signal(false);
  /** The folder for the next upload, relative to the home folder. */
  uploadDir = '';
  private uploadAbort?: AbortController;
  readonly size = sizeText;
  /**
   * Why kubectl context portal:<vSphere Namespace> in the toolbox pod is not current, if it is not.
   */
  readonly tokenNote = signal('');
  /** Why the toolbox pod is out of date, if it is: it keeps running until the user recreates it. */
  readonly outdatedNote = signal('');
  /** Whether the toolbox pod may hold the portal session this page gave it. */
  private readonly held = signal(false);
  /** The shell ended, and the pod could not be made to forget the portal session. */
  readonly cleanupFailed = signal(false);
  @ViewChild('screen', { static: true }) private screen!: ElementRef<HTMLElement>;
  private term!: Terminal;
  private fit = new FitAddon();
  private observer?: ResizeObserver;
  private pixelRatio?: MediaQueryList;
  private session?: ExecSession;
  private run = 0;
  private reconnects = 0;
  private openedAt = 0;
  /** When the user last typed (or opened the terminal), for IDLE_MS. */
  private lastInput = Date.now();
  /** Names this tab to the toolbox pod, which keeps it with the token it is given. */
  private readonly tab = randomName();
  /** Why the shell ended, if it has: what is left to do is cleanUp. */
  private ended = '';
  /** What the current connection was made for, to make it again at another size. */
  private link?: {
    run: number;
    ns: VsphereNamespace;
    name: string;
    shell: string;
    /** The pod has vks-terminal-shell (shellCommand). */
    helper: boolean;
    size: string;
  };
  /** The toolbox pod of the current run, checked before each session token it gets. */
  private toolbox?: ToolboxPod;
  private resizeTimer?: ReturnType<typeof setTimeout>;
  private tokenTimer?: ReturnType<typeof setInterval>;
  private readonly sessionToken = new SessionTokenRelay(this.vcfa, (note) =>
    this.tokenNote.set(note),
  );

  ngAfterViewInit(): void {
    this.term = new Terminal({
      // For term.unicode below, which xterm.js marks as experimental.
      allowProposedApi: true,
      cursorBlink: true,
      // The emoji fonts come last: the browser uses them only for characters the others lack.
      fontFamily:
        'Menlo, Monaco, Consolas, "DejaVu Sans Mono", "Liberation Mono", ' +
        '"Apple Color Emoji", "Segoe UI Emoji", "Noto Color Emoji", monospace',
      fontSize: 14,
      scrollback: 5000,
    });
    this.term.loadAddon(this.fit);
    // Unicode 11 character widths, so emoji (k9s draws some) take two cells as programs in the
    // pod expect; xterm.js's default Unicode 6 tables give most of them one, which cuts them off.
    this.term.loadAddon(new Unicode11Addon());
    this.term.unicode.activeVersion = '11';
    this.term.open(this.screen.nativeElement);
    this.useWebgl();
    this.refit();
    this.observer = new ResizeObserver(() => this.refit());
    this.observer.observe(this.screen.nativeElement);
    this.watchPixelRatio();
    this.term.onData((d) => {
      this.lastInput = Date.now();
      this.session?.send(d);
    });
    this.term.onBinary((d) => {
      this.lastInput = Date.now();
      this.session?.sendBinary(d);
    });
    window.addEventListener('pagehide', this.pageHidden);
    this.term.onResize(() => this.resized());
    this.tokenTimer = setInterval(() => this.renewToken(), TOKEN_CHECK_MS);
    void this.start('open');
  }

  ngOnDestroy(): void {
    this.uploadAbort?.abort();
    this.forgetOnLeave();
    window.removeEventListener('pagehide', this.pageHidden);
    this.run++;
    clearTimeout(this.resizeTimer);
    clearInterval(this.tokenTimer);
    this.session?.close();
    this.observer?.disconnect();
    this.pixelRatio?.removeEventListener('change', this.pixelRatioChanged);
    this.term?.dispose();
  }

  /** The tab is closing or being put away: have the pod forget the token, if there is time. */
  private readonly pageHidden = (): void => this.forgetOnLeave();

  /**
   * Leaving the page: has the pod forget the user's session token, best effort (a tab that is
   * closing may not get the request out; the token then lasts until it expires, an hour at most).
   * The shell keeps running; opening the terminal again passes a token again.
   */
  private forgetOnLeave(): void {
    const l = this.link;
    if (!l || !this.held()) {
      return;
    }
    // After the shell ended, another tab may have the toolbox: leave it its session.
    const done = this.ended
      ? this.sessionToken.release(l.ns, l.name, this.attachment(), l.shell)
      : this.sessionToken.forget(l.ns, l.name);
    done.catch(() => undefined);
  }

  /** Names the current run's connection to the toolbox pod. */
  private attachment(): string {
    return `${this.tab}.${this.run}`;
  }

  /**
   * IDLE_MS without a keystroke: disconnects and has the pod forget the user's session token. The
   * shell keeps running, with the user's files; Reconnect passes a token again. There is no button
   * for this: Remove toolbox is the one way to end a toolbox by hand.
   */
  private async idleSignOut(why: string): Promise<void> {
    const l = this.link;
    if (!l || !this.held() || this.state() === 'preparing') {
      return;
    }
    const run = this.newRun();
    this.note(`\r\n[${why}]`);
    // Until the pod answers, say only that it is under way, and offer nothing that would race it.
    this.state.set('preparing');
    this.tokenNote.set('');
    this.status.set(`${why}: removing your portal session from your toolbox pod…`);
    try {
      await this.sessionToken.forget(l.ns, l.name);
    } catch (e) {
      if (run === this.run) {
        this.state.set('failed');
        this.status.set(
          `${why}, but your portal session could not be removed from your toolbox pod: ${message(e)}. ` +
            'kubectl in the pod can act as you until that session expires (an hour at most). ' +
            'Remove toolbox ends it now, with the pod (files in it are lost).',
        );
      }
      return;
    }
    if (run === this.run) {
      this.held.set(false);
      this.state.set('stopped');
      this.status.set(
        `${why}: your portal session was removed from your toolbox pod. ` +
          'Your shell keeps running; Reconnect returns to it and signs it in again.',
      );
    }
  }

  /**
   * The shell ended: has the pod forget the portal session, unless the user went on in another tab
   * (connecting there ends the shell's connection here). Reconnect need not wait for it: the new
   * connection's token is not the one this removes. The user's files stay.
   */
  async cleanUp(): Promise<void> {
    const l = this.link;
    const { run, ended } = this;
    if (!l || !ended || (this.state() !== 'stopped' && !this.cleanupFailed())) {
      return;
    }
    this.cleanupFailed.set(false);
    this.state.set('stopped');
    this.tokenNote.set('');
    this.status.set(`${ended}. Removing your portal session from your toolbox pod…`);
    try {
      const kept = await this.sessionToken.release(l.ns, l.name, this.attachment(), l.shell);
      if (run !== this.run) {
        return;
      }
      this.held.set(kept);
      this.status.set(
        kept
          ? 'Your toolbox was opened in another tab or window, and stays signed in there. ' +
              'Reconnect moves the terminal back here; Remove toolbox ends it in every tab ' +
              '(files in it are lost).'
          : `${ended}. Your portal session was removed from your toolbox pod, which keeps running ` +
              'with your files. Reconnect starts a new shell and signs it in.',
      );
    } catch (e) {
      if (run === this.run) {
        this.cleanupFailed.set(true);
        this.state.set('failed');
        this.status.set(
          `${ended}, but your portal session could not be removed from your toolbox pod: ` +
            `${message(e)}. kubectl in the pod can act as you until that session expires (an hour at ` +
            'most). Try again, or Remove toolbox, which ends it with the pod in every tab (files in ' +
            'it are lost). A toolbox from an earlier VKS Terminal version cannot remove it: Remove toolbox.',
        );
      }
    }
  }

  /**
   * Draws the terminal with WebGL, which puts every character exactly in its cell. xterm.js's
   * default DOM renderer lays each row out as text, and a browser that draws characters slightly
   * wider than the cell (Chrome on macOS did) pushes the last columns past the row's end, where
   * they are cut off: k9s lost its right border. Without WebGL, or when the browser takes its
   * context away, the terminal stays with (or goes back to) the DOM renderer.
   */
  private useWebgl(): void {
    try {
      const webgl = new WebglAddon();
      webgl.onContextLoss(() => {
        webgl.dispose();
        // The DOM renderer's cells may differ in width.
        this.refit();
      });
      this.term.loadAddon(webgl);
    } catch {
      // no WebGL2 here: the DOM renderer draws
    }
  }

  /**
   * Fits the terminal again when the device pixel ratio changes (the window moved to a screen with
   * another ratio): its cells change size while its box does not, so the ResizeObserver stays
   * quiet. WebGL cells are whole device pixels wide, so a terminal moved from one screen to another
   * could otherwise be drawn wider than its box.
   */
  private watchPixelRatio(): void {
    this.pixelRatio?.removeEventListener('change', this.pixelRatioChanged);
    this.pixelRatio = window.matchMedia(`(resolution: ${window.devicePixelRatio}dppx)`);
    this.pixelRatio.addEventListener('change', this.pixelRatioChanged);
  }

  private readonly pixelRatioChanged = (): void => {
    this.watchPixelRatio();
    // After xterm.js has measured its cells at the new ratio.
    setTimeout(() => this.refit());
  };

  private refit(): void {
    try {
      this.fit.fit();
    } catch {
      // not laid out yet
    }
  }

  /** Clears what the terminal shows, and its scrollback, from the page. */
  private clear(): void {
    this.term.write('', () => this.term.reset()); // after what is still being written
  }

  private note(text: string): void {
    this.term.write(`\x1b[2m${text.replace(/\n/g, '\r\n')}\x1b[0m\r\n`);
  }

  /**
   * Starts a run (opening the terminal, or removing the toolbox): ends the connection and any
   * earlier run, which alive() then stops at its next step.
   */
  private newRun(): number {
    const run = ++this.run;
    this.cleanupFailed.set(false);
    this.session?.close();
    this.session = undefined;
    this.state.set('preparing');
    return run;
  }

  private alive(run: number): void {
    if (run !== this.run) {
      throw new Superseded();
    }
  }

  /** Where the toolbox pod's steps for this run report, and learn that a newer run replaced it. */
  private progress(run: number): Progress {
    return { alive: () => this.alive(run), note: (text) => this.note(text) };
  }

  /**
   * open: create the toolbox if needed, wait for it and connect; reconnect: the same after a
   * dropped connection, without resetting the count of automatic reconnects; recreate: replace
   * the pod first.
   */
  async start(mode: 'open' | 'reconnect' | 'recreate'): Promise<void> {
    const { ns, cluster } = this.target();
    if (
      mode === 'recreate' &&
      !confirm(
        `Delete your toolbox pod for ${cluster.name} and create it again? ` +
          'Its shell and files are lost.',
      )
    ) {
      return;
    }
    if (mode !== 'reconnect') {
      this.reconnects = 0;
      this.lastInput = Date.now();
    }
    if (mode === 'recreate') {
      this.uploadAbort?.abort();
    }
    const run = this.newRun();
    this.status.set('');
    this.sessionToken.reset();
    this.tokenNote.set('');
    this.outdatedNote.set('');
    this.toolbox = undefined;
    try {
      const pod = await ToolboxPod.of(this.vcfa, ns, cluster.name);
      const progress = this.progress(run);
      progress.alive();
      if (mode === 'recreate') {
        await pod.delete(progress);
        this.held.set(false);
        this.clear();
      }
      await pod.ensure(progress);
      await pod.waitReady(progress);
      this.toolbox = pod;
      this.ended = '';
      this.held.set(true);
      const helper = await pod.hasShell();
      progress.alive();
      this.connect(run, ns, pod.name, shellName(pod.user), helper);
      void this.sessionToken.send(
        ns,
        pod.name,
        this.attachment(),
        0,
        () => run === this.run,
        () => pod.verify(),
      );
      void pod.outdated().then((why) => {
        if (why && run === this.run) {
          this.outdatedNote.set(
            `Your toolbox is out of date: ${why}. It keeps working as it is; ` +
              'Recreate toolbox to update it (its files and shell are lost).',
          );
        }
      });
    } catch (e) {
      if (e instanceof Superseded) {
        return;
      }
      this.state.set('failed');
      this.status.set(message(e));
      this.term.write(`\x1b[31m${message(e)}\x1b[0m\r\n`);
    }
  }

  private connect(
    run: number,
    ns: VsphereNamespace,
    name: string,
    shell: string,
    helper: boolean,
  ): void {
    this.refit();
    const { rows, cols } = this.term;
    this.link = { run, ns, name, shell, helper, size: `${rows}x${cols}` };
    const url = this.vcfa.execUrl(ns, name, shellCommand(shell, rows, cols, helper), {
      tty: true,
    });
    this.session = new ExecSession(url, this.term, {
      open: () => {
        if (run === this.run) {
          this.openedAt = Date.now();
          this.state.set('connected');
          this.status.set('');
          this.term.focus();
          // The terminal may have changed size while this connection opened, which resized()
          // does not pass on before a connection is open: check its size now.
          this.resized();
        }
      },
      close: (info) => {
        if (run === this.run) {
          this.closed(run, info);
        }
      },
    });
  }

  /**
   * Called every TOKEN_CHECK_MS: passes a renewed session token on while the terminal is connected,
   * or, after IDLE_MS without a keystroke, signs the toolbox out.
   */
  private renewToken(): void {
    const l = this.link;
    const pod = this.toolbox;
    if (l && pod && l.run === this.run && this.state() === 'connected') {
      if (Date.now() - this.lastInput >= IDLE_MS) {
        void this.idleSignOut(`Disconnected after ${IDLE_MS / 60_000} minutes without typing`);
        return;
      }
      void this.sessionToken.send(
        l.ns,
        l.name,
        this.attachment(),
        TOKEN_RENEW_MS,
        () => l.run === this.run,
        () => pod.verify(),
      );
    }
  }

  /**
   * The terminal changed size. The size of a connected shell cannot be changed in a vSphere Pod
   * (see ExecSession), so once the size settles the page connects again at the new size, back to
   * the same shell, which redraws. A connection still opening is left alone; its open checks the
   * size again.
   */
  private resized(): void {
    clearTimeout(this.resizeTimer);
    this.resizeTimer = setTimeout(() => {
      const l = this.link;
      if (
        !l ||
        l.run !== this.run ||
        this.state() !== 'connected' ||
        l.size === `${this.term.rows}x${this.term.cols}`
      ) {
        return;
      }
      this.session?.close();
      this.connect(l.run, l.ns, l.name, l.shell, l.helper);
    }, RESIZE_SETTLE_MS);
  }

  /**
   * A dropped connection (VCF Automation closes idle ones; a sleeping laptop or a paused
   * background tab lets that happen) reconnects by itself, back to the same shell. A shell that
   * ended, or a connection that keeps failing, waits for the Reconnect button. Only a shell that
   * ended is signed out: after a drop it may still be at work.
   */
  private closed(run: number, info: CloseInfo): void {
    this.session = undefined;
    // A connection that worked for a while starts a fresh count; one that closes straight
    // after opening counts against it, so a broken shell does not reconnect forever.
    if (info.opened && Date.now() - this.openedAt > 60_000) {
      this.reconnects = 0;
    }
    const retry =
      !info.exited && (info.opened || this.reconnects > 0) && this.reconnects < AUTO_RECONNECTS;
    if (retry) {
      this.reconnects++;
      this.state.set('preparing');
      this.note(`\r\n[${info.reason}; reconnecting]`);
      setTimeout(() => {
        if (run === this.run) {
          void this.start('reconnect');
        }
      }, 1000 * this.reconnects);
      return;
    }
    this.state.set('stopped');
    this.note(`\r\n[${info.reason}]`);
    if (info.exited) {
      this.ended = info.reason;
      void this.cleanUp();
      return;
    }
    this.status.set(
      `${info.reason}. Reconnect to return to your shell, which keeps running in the toolbox pod. ` +
        'The pod may hold your portal session until it expires (an hour at most); ' +
        'Remove toolbox ends it now and deletes the pod and its files.',
    );
  }

  filesText(files: File[]): string {
    const total = files.reduce((n, f) => n + f.size, 0);
    return files.length === 1
      ? `${files[0].name} (${sizeText(total)})`
      : `${files.length} files (${sizeText(total)})`;
  }

  percent(sent: number, total: number): number {
    return total ? Math.floor((100 * sent) / total) : 100;
  }

  /** Files chosen with Upload files. */
  picked(input: HTMLInputElement): void {
    const files = Array.from(input.files ?? []);
    input.value = ''; // the same file can be chosen again
    this.stage(files, '');
  }

  dragOver(ev: DragEvent): void {
    if (!ev.dataTransfer?.types.includes('Files')) {
      return;
    }
    ev.preventDefault();
    const ok = this.state() === 'connected' && this.upload()?.kind !== 'sending';
    ev.dataTransfer.dropEffect = ok ? 'copy' : 'none';
    this.dragging.set(ok);
  }

  /** Files dropped on the terminal: files only, as folders are not uploaded yet. */
  dropped(ev: DragEvent): void {
    ev.preventDefault();
    this.dragging.set(false);
    if (this.state() !== 'connected' || this.upload()?.kind === 'sending' || !ev.dataTransfer) {
      return;
    }
    const files: File[] = [];
    const folders: string[] = [];
    const items = Array.from(ev.dataTransfer.items ?? []);
    if (items.length) {
      for (const item of items) {
        if (item.kind !== 'file') {
          continue;
        }
        const entry = item.webkitGetAsEntry?.();
        const file = item.getAsFile();
        if (entry?.isDirectory) {
          folders.push(entry.name);
        } else if (file) {
          files.push(file);
        }
      }
    } else {
      files.push(...Array.from(ev.dataTransfer.files));
    }
    this.stage(
      files,
      folders.length
        ? `Folders cannot be uploaded yet, so ${folders.join(', ')} was left out.`
        : '',
    );
  }

  private stage(files: File[], skipped: string): void {
    if (!files.length) {
      if (skipped) {
        this.upload.set({ kind: 'result', ok: false, text: skipped });
      }
      return;
    }
    this.upload.set({ kind: 'staged', files, skipped });
  }

  dismissUpload(): void {
    if (this.upload()?.kind !== 'sending') {
      this.upload.set(undefined);
    }
  }

  cancelUpload(): void {
    this.uploadAbort?.abort();
  }

  /**
   * Upload: sends the staged files to the toolbox pod's vks-terminal-files put, as the user, once
   * the pod has passed the same check as before it gets the user's session token (so a pod someone
   * else made gets no file). If a file of the same name is there, asks before replacing it.
   */
  async send(replace = false): Promise<void> {
    const u = this.upload();
    const pod = this.toolbox;
    const l = this.link;
    if (u?.kind !== 'staged' || !pod || !l || l.run !== this.run) {
      return;
    }
    const { files } = u;
    // vks-terminal-files takes ~/ and trailing slashes too; the bar shows the folder without them.
    const dir = this.uploadDir.trim().replace(/^~\/?/, '').replace(/\/+$/, '');
    const abort = new AbortController();
    this.uploadAbort = abort;
    const total = files.reduce((n, f) => n + f.size, 0);
    this.upload.set({ kind: 'sending', files, dir, sent: 0, total });
    const result = (ok: boolean, text: string) => this.upload.set({ kind: 'result', ok, text });
    try {
      await pod.verify();
      if (!(await pod.canUpload())) {
        result(
          false,
          'Your toolbox is from an earlier VKS Terminal version, which cannot take uploads. ' +
            'Recreate toolbox to update it (its files and shell are lost).',
        );
        return;
      }
      const url = this.vcfa.execUrl(l.ns, l.name, UPLOAD_COMMAND, { tty: false });
      const header = { dir, replace, files: files.map((f) => ({ name: f.name, size: f.size })) };
      const answer = await uploadExec(
        url,
        header,
        files,
        (sent, all) => {
          // An upload is use: the terminal does not count as idle while one runs.
          this.lastInput = Date.now();
          this.upload.set({ kind: 'sending', files, dir, sent: Math.max(0, sent), total: all });
        },
        abort.signal,
      );
      const saved = answer.saved ?? [];
      result(true, `Uploaded to your toolbox: ${saved.map((s) => '~/' + s).join(', ')}.`);
    } catch (e) {
      const a = e instanceof UploadError ? e.answer : { error: message(e) };
      if (a.code === 'exists' && !replace) {
        const names = (a.exists ?? []).map((s) => '~/' + s).join(', ');
        if (
          confirm(
            `${names} already ${a.exists?.length === 1 ? 'exists' : 'exist'} in your toolbox. Replace?`,
          )
        ) {
          this.upload.set({ kind: 'staged', files, skipped: '' });
          return this.send(true);
        }
        result(
          false,
          `Nothing uploaded: ${names} already ${a.exists?.length === 1 ? 'exists' : 'exist'}.`,
        );
        return;
      }
      const saved = a.saved?.length
        ? ` ${a.saved.map((s) => '~/' + s).join(', ')} ${a.saved.length === 1 ? 'was' : 'were'} uploaded before it stopped.`
        : '';
      result(false, `Upload failed: ${a.error || 'unknown error'}.${saved}`);
    } finally {
      if (this.uploadAbort === abort) {
        this.uploadAbort = undefined;
      }
    }
  }

  /**
   * Remove toolbox, the one way to end a toolbox by hand: has the pod forget the portal session
   * (best effort, so that a pod slow to go holds none), then deletes the pod and its ConfigMap, with
   * the user's files and shell, for every tab. It does not sign the user out of VCF Automation, which
   * gives a new toolbox a session again: signing out of the portal does that.
   */
  async remove(): Promise<void> {
    const { ns, cluster } = this.target();
    let pod: ToolboxPod;
    try {
      pod = await ToolboxPod.of(this.vcfa, ns, cluster.name);
    } catch (e) {
      this.status.set(message(e));
      return;
    }
    if (
      !confirm(
        `Remove your toolbox? This deletes pod ${pod.name} and its ConfigMap, with your files, ` +
          'your shell and your portal session in it, in every tab that uses it. ' +
          'Reconnect creates a new one.',
      )
    ) {
      return;
    }
    const l = this.link;
    this.uploadAbort?.abort();
    const run = this.newRun();
    try {
      if (l && this.held()) {
        this.status.set('Removing your portal session from your toolbox pod, then deleting it…');
        await this.sessionToken.forget(l.ns, l.name).catch(() => undefined);
      }
      await pod.remove();
      this.alive(run);
      this.held.set(false);
      this.clear();
      this.note(`\r\nDeleted toolbox pod ${pod.name} and its ConfigMap.`);
      this.state.set('stopped');
      this.status.set(
        'Toolbox removed, with its files, shell and your portal session. Reconnect creates a new one. ' +
          'You are still signed in to VCF Automation.',
      );
    } catch (e) {
      if (!(e instanceof Superseded)) {
        this.state.set('failed');
        this.status.set(message(e));
      }
    }
  }
}
