// Keeps kubectl in the user's toolbox pod acting as the user: passes the user's portal session
// token to the pod's `vks-terminal-auth token` (on its standard input, never in the address), when
// the terminal connects and whenever the portal has renewed the token since. When the user leaves
// the page, signs the toolbox out or stops typing, the page has the pod forget it
// (`vks-terminal-auth forget`); when the user's shell ends, unless another tab has taken over
// (`vks-terminal-auth release`). If that cannot run (the tab was closed, the connection is gone), the
// pod keeps the last token it was given until that expires (an hour at most).
import { FORGET_COMMAND, releaseCommand, tokenCommand } from './pod-commands';
import { runExec } from './pod-exec';
import { type Vcfa, type VsphereNamespace, message } from './vcfa';

/** While connected, check this often whether the toolbox pod needs a newer session token. */
export const TOKEN_CHECK_MS = 30_000;

/**
 * A session token that expires within this time is renewed through the portal before it is passed
 * on.
 */
export const TOKEN_RENEW_MS = 5 * 60_000;

/** After the toolbox pod refused a token, wait this long before giving it the same one again. */
const TOKEN_RETRY_MS = 5 * 60_000;

export class SessionTokenRelay {
  /** The session token the toolbox pod has, and one it refused, with when. */
  private tokenSent = '';
  private tokenRefused = { token: '', at: 0 };
  private tokenBusy = false;
  /** The token on its way to the pod, if one is: forget() waits for it, so it cannot land after. */
  private inflight: Promise<void> = Promise.resolve();

  /** REPORT gets why the pod's kubectl is not acting as the user, or '' once it is. */
  constructor(
    private readonly vcfa: Vcfa,
    private readonly report: (note: string) => void,
  ) {}

  /**
   * Has toolbox pod NAME remove the session token and the cluster certificate it holds. Resolves
   * once the pod has, and rejects if it could not (a toolbox from an earlier version has no
   * `forget`).
   */
  async forget(ns: VsphereNamespace, name: string): Promise<void> {
    this.reset();
    await this.inflight;
    await runExec(this.vcfa.execUrl(ns, name, FORGET_COMMAND, { tty: false }), '', 15_000);
  }

  /**
   * As forget(), for a terminal whose shell ended: only what connection ATTACHMENT, or an earlier
   * one of this tab, gave the pod. Resolves to whether the pod kept it, because SHELL still runs or
   * another tab has given the pod a token since.
   */
  async release(
    ns: VsphereNamespace,
    name: string,
    attachment: string,
    shell: string,
  ): Promise<boolean> {
    this.reset();
    await this.inflight;
    const url = this.vcfa.execUrl(ns, name, releaseCommand(attachment, shell), { tty: false });
    return (await runExec(url, '', 15_000)).trim() === 'kept';
  }

  /** Forgets which token the pod has and which it refused, for a new connection. */
  reset(): void {
    this.tokenSent = '';
    this.tokenRefused = { token: '', at: 0 };
  }

  /**
   * Gives toolbox pod NAME the user's current session token, unless it has it already. A token
   * that expires within renewMs is renewed through the portal first. CURRENT says whether the
   * connection this is for is still the page's current one; VERIFY throws unless the pod is still
   * the toolbox that was checked. ATTACHMENT names that connection to the pod (see release).
   */
  send(
    ns: VsphereNamespace,
    name: string,
    attachment: string,
    renewMs: number,
    current: () => boolean,
    verify: () => Promise<void>,
  ): Promise<void> {
    if (this.tokenBusy) {
      return this.inflight;
    }
    this.tokenBusy = true;
    this.inflight = this.sendNow(ns, name, attachment, renewMs, current, verify);
    return this.inflight;
  }

  /** send(), once no other is under way. Never rejects. */
  private async sendNow(
    ns: VsphereNamespace,
    name: string,
    attachment: string,
    renewMs: number,
    current: () => boolean,
    verify: () => Promise<void>,
  ): Promise<void> {
    let token = '';
    try {
      token = await this.vcfa.token(renewMs || undefined);
      const refused = this.tokenRefused;
      if (
        !current() ||
        token === this.tokenSent ||
        (token === refused.token && Date.now() - refused.at < TOKEN_RETRY_MS)
      ) {
        return;
      }
      // The pod must still be the toolbox that was checked (ToolboxPod.verify), every time.
      await verify();
      const url = this.vcfa.execUrl(ns, name, tokenCommand(attachment), { tty: false });
      await runExec(url, `${token}\n`);
      if (current()) {
        this.tokenSent = token;
        this.report('');
      }
    } catch (e) {
      if (current()) {
        this.tokenRefused = { token, at: Date.now() };
        this.report(
          `Could not pass your portal session to kubectl in your toolbox: ` +
            `${message(e)}. ` +
            '(A toolbox from an earlier VKS Terminal version may not take it: Recreate toolbox.)',
        );
      }
    } finally {
      this.tokenBusy = false;
    }
  }
}
