// A command in a pod over Kubernetes' exec websocket (subprotocol v4.channel.k8s.io): every binary
// frame starts with a channel byte, 0 stdin, 1 stdout, 2 stderr and 3 the final status (JSON).
// The browser authenticates the upgrade with the portal's session cookie. ExecSession is a shell in
// a terminal; runExec runs a command without one.
//
// Channel 4 (terminal size) is not used. In a vSphere Pod, through VCF Automation's proxy, the
// first size message is ignored (the shell stays 80x25) and the second stops all further input
// while the connection stays open (measured on VCF Automation 9.1.2). So the command that starts
// the shell sets its size (shellCommand), and a new size means a new connection.
import type { Terminal } from '@xterm/xterm';

const STDIN = 0;
const STDOUT = 1;
const STDERR = 2;
const STATUS = 3;

const encoder = new TextEncoder();

/** A frame for CHANNEL: the channel byte, then PAYLOAD. */
function frame(channel: number, payload: Uint8Array): Uint8Array {
  const f = new Uint8Array(payload.length + 1);
  f[0] = channel;
  f.set(payload, 1);
  return f;
}

/** A received frame as bytes (a text frame is taken as UTF-8). */
function bytesOf(data: ArrayBuffer | string): Uint8Array {
  return typeof data === 'string' ? encoder.encode(data) : new Uint8Array(data);
}

export interface CloseInfo {
  reason: string;
  /** The connection had opened (so it dropped, rather than being refused). */
  opened: boolean;
  /** The shell ended (the final status arrived), so there is nothing to reconnect to. */
  exited: boolean;
}

export interface ExecEvents {
  open(): void;
  close(info: CloseInfo): void;
}

function statusText(payload: Uint8Array): string {
  try {
    const s = JSON.parse(new TextDecoder().decode(payload));
    return s.status === 'Success'
      ? 'Session ended'
      : `Session ended: ${s.message || s.reason || 'error'}`;
  } catch {
    return 'Session ended';
  }
}

/**
 * Runs a command over an exec websocket without a terminal (see SessionTokenRelay): sends INPUT on
 * its standard input once the connection opens, and resolves, to what the command printed, when it
 * reports success,
 * or rejects with the last line it printed (or the reason it gave). Standard input is never
 * closed (v4.channel.k8s.io has no way to), so the command must read only what it needs.
 */
export function runExec(url: string, input: string, timeoutMs = 30_000): Promise<string> {
  return new Promise((resolve, reject) => {
    const ws = new WebSocket(url, ['v4.channel.k8s.io']);
    ws.binaryType = 'arraybuffer';
    let output = '';
    let status: { status?: string; message?: string } | undefined;
    let opened = false;
    let done = false;
    const finish = (error?: Error) => {
      if (!done) {
        done = true;
        clearTimeout(timer);
        if (error) {
          reject(error);
        } else {
          resolve(output);
        }
      }
    };
    const timer = setTimeout(() => {
      ws.onclose = null;
      ws.close();
      finish(new Error(`no answer from the toolbox pod in ${timeoutMs / 1000} seconds`));
    }, timeoutMs);
    ws.onopen = () => {
      opened = true;
      ws.send(frame(STDIN, encoder.encode(input)));
    };
    ws.onmessage = (ev: MessageEvent<ArrayBuffer | string>) => {
      const bytes = bytesOf(ev.data);
      const text = new TextDecoder().decode(bytes.subarray(1));
      if ((bytes[0] === STDOUT || bytes[0] === STDERR) && output.length < 4000) {
        output += text;
      } else if (bytes[0] === STATUS) {
        try {
          status = JSON.parse(text);
        } catch {
          status = { status: 'Failure' };
        }
      }
    };
    ws.onclose = (ev: CloseEvent) => {
      if (status?.status === 'Success') {
        finish();
        return;
      }
      const said =
        output.trim().split('\n').pop() ||
        status?.message ||
        (opened ? `the connection closed (${ev.code})` : 'the connection was refused');
      finish(new Error(said));
    };
  });
}

/** A shell in a terminal: what the pod prints goes to TERM, and what the user types to the pod. */
export class ExecSession {
  private readonly ws: WebSocket;
  private keepalive?: ReturnType<typeof setInterval>;
  /** Input typed while the connection opens, sent once it is open. */
  private pending: Uint8Array[] = [];
  private opened = false;
  private ended = '';

  constructor(
    url: string,
    private readonly term: Terminal,
    events: ExecEvents,
  ) {
    this.ws = new WebSocket(url, ['v4.channel.k8s.io']);
    this.ws.binaryType = 'arraybuffer';
    this.ws.onopen = () => {
      this.opened = true;
      for (const f of this.pending) {
        this.ws.send(f);
      }
      this.pending = [];
      // VCF Automation closes an exec connection after about 150 s without traffic. An empty
      // stdin frame counts as traffic and types nothing (kept a connection for 247 s in tests).
      this.keepalive = setInterval(() => this.sendFrame(STDIN, new Uint8Array(0)), 30_000);
      events.open();
    };
    this.ws.onmessage = (ev: MessageEvent<ArrayBuffer | string>) => this.receive(ev.data);
    this.ws.onclose = (ev: CloseEvent) => {
      clearInterval(this.keepalive);
      const why = ev.reason ? `: ${ev.reason}` : '';
      events.close({
        reason:
          this.ended ||
          (this.opened
            ? `Connection closed (${ev.code}${why})`
            : 'The terminal connection was refused. Your portal session may have expired: ' +
              'sign out, sign in and reconnect.'),
        opened: this.opened,
        exited: !!this.ended,
      });
    };
  }

  private receive(data: ArrayBuffer | string): void {
    const bytes = bytesOf(data);
    if (bytes.length === 0) {
      return;
    }
    const payload = bytes.subarray(1);
    switch (bytes[0]) {
      case STDOUT:
      case STDERR:
        if (payload.length) {
          this.term.write(payload);
        }
        break;
      case STATUS:
        this.ended = statusText(payload);
        break;
    }
  }

  private sendFrame(channel: number, payload: Uint8Array): void {
    const f = frame(channel, payload);
    if (this.ws.readyState === WebSocket.CONNECTING) {
      this.pending.push(f);
    } else if (this.ws.readyState === WebSocket.OPEN) {
      this.ws.send(f);
    }
  }

  /** Keyboard input (xterm's onData). */
  send(data: string): void {
    this.sendFrame(STDIN, encoder.encode(data));
  }

  /** Raw bytes as a binary string (xterm's onBinary, e.g. some mouse reports). */
  sendBinary(data: string): void {
    const b = new Uint8Array(data.length);
    for (let i = 0; i < data.length; i++) {
      b[i] = data.charCodeAt(i) & 0xff;
    }
    this.sendFrame(STDIN, b);
  }

  close(): void {
    clearInterval(this.keepalive);
    this.ws.onclose = null;
    this.ws.close();
  }
}

/**
 * An upload's header, the first line vks-terminal-files put reads (vks-terminal-toolbox's
 * auth/internal/upload).
 */
export interface UploadHeader {
  /** The folder, relative to the home folder ('' for the home folder itself). */
  dir: string;
  /** Replace existing files of the same names. */
  replace: boolean;
  files: { name: string; size: number }[];
}

/** A line vks-terminal-files put answers with. */
export interface UploadAnswer {
  ready?: boolean;
  done?: boolean;
  error?: string;
  /** bad, name, exists, space, stopped or write; the page adds cancelled and connection. */
  code?: string;
  exists?: string[];
  free?: number;
  need?: number;
  saved?: string[];
}

export class UploadError extends Error {
  constructor(readonly answer: UploadAnswer) {
    super(answer.error || 'the upload failed');
  }
}

/** Each stdin frame of an upload carries at most this much. */
const UPLOAD_FRAME = 64 * 1024;
/** Wait for the browser to send what it holds before giving it more than this. */
const UPLOAD_BUFFER = 1024 * 1024;
/** After the last byte, wait this long for the pod to say the files are in place. */
const UPLOAD_FINISH_MS = 120_000;

/**
 * Uploads FILES (in the order of HEADER's files) with `vks-terminal-files put` over the exec
 * websocket URL: the header line, then, once the pod answers that it is ready, every file's bytes,
 * read from disk a piece at a time, so a file of any size never sits whole in memory. PROGRESS gets
 * the bytes the browser has sent so far and the total. Resolves to the pod's last answer (done,
 * with the files saved), or rejects with an UploadError: the pod's refusal (exists, space, name…),
 * or code cancelled (SIGNAL) or connection. Standard input is never closed (see runExec): the
 * header says how many bytes to read.
 */
export function uploadExec(
  url: string,
  header: UploadHeader,
  files: Blob[],
  progress: (sent: number, total: number) => void,
  signal?: AbortSignal,
): Promise<UploadAnswer> {
  const total = header.files.reduce((n, f) => n + f.size, 0);
  return new Promise((resolve, reject) => {
    const ws = new WebSocket(url, ['v4.channel.k8s.io']);
    ws.binaryType = 'arraybuffer';
    const decoder = new TextDecoder();
    let line = '';
    let stderr = '';
    let last: UploadAnswer | undefined;
    let pumping = false;
    let settled = false;
    let finishTimer: ReturnType<typeof setTimeout> | undefined;
    const settle = (error?: UploadError) => {
      if (settled) {
        return;
      }
      settled = true;
      clearTimeout(finishTimer);
      signal?.removeEventListener('abort', aborted);
      ws.onclose = null;
      ws.close();
      if (error) {
        reject(error);
      } else {
        resolve(last ?? {});
      }
    };
    const aborted = () =>
      settle(new UploadError({ code: 'cancelled', error: 'Upload cancelled', saved: last?.saved }));
    if (signal?.aborted) {
      aborted();
      return;
    }
    signal?.addEventListener('abort', aborted);

    const answer = (a: UploadAnswer) => {
      last = a;
      if (a.error) {
        settle(new UploadError(a));
      } else if (a.done) {
        progress(total, total);
        settle();
      } else if (a.ready && !pumping) {
        pumping = true;
        void pump();
      }
    };

    const pump = async () => {
      let sent = 0;
      try {
        for (const file of files) {
          const reader = file.stream().getReader();
          for (;;) {
            const { done, value } = await reader.read();
            if (done) {
              break;
            }
            for (let at = 0; at < value.length; at += UPLOAD_FRAME) {
              while (ws.bufferedAmount > UPLOAD_BUFFER && !settled) {
                progress(sent - ws.bufferedAmount, total);
                await new Promise((r) => setTimeout(r, 20));
              }
              if (settled) {
                await reader.cancel();
                return;
              }
              const piece = value.subarray(at, at + UPLOAD_FRAME);
              ws.send(frame(STDIN, piece));
              sent += piece.length;
            }
            progress(sent - ws.bufferedAmount, total);
          }
        }
        // Everything is with the browser: report until it has gone out, then wait for the pod.
        while (ws.bufferedAmount > 0 && !settled) {
          progress(sent - ws.bufferedAmount, total);
          await new Promise((r) => setTimeout(r, 100));
        }
        finishTimer = setTimeout(
          () =>
            settle(
              new UploadError({
                code: 'connection',
                error: `the toolbox pod did not confirm the upload in ${UPLOAD_FINISH_MS / 1000} seconds`,
              }),
            ),
          UPLOAD_FINISH_MS,
        );
      } catch (e) {
        settle(
          new UploadError({
            code: 'read',
            error: `cannot read the file: ${e instanceof Error ? e.message : String(e)}`,
          }),
        );
      }
    };

    ws.onopen = () => ws.send(frame(STDIN, encoder.encode(JSON.stringify(header) + '\n')));
    ws.onmessage = (ev: MessageEvent<ArrayBuffer | string>) => {
      const bytes = bytesOf(ev.data);
      const payload = bytes.subarray(1);
      if (bytes[0] === STDOUT) {
        line += decoder.decode(payload, { stream: true });
        let nl: number;
        while ((nl = line.indexOf('\n')) >= 0) {
          const text = line.slice(0, nl).trim();
          line = line.slice(nl + 1);
          if (text) {
            try {
              answer(JSON.parse(text) as UploadAnswer);
            } catch {
              stderr += text + '\n';
            }
          }
        }
      } else if (bytes[0] === STDERR && stderr.length < 4000) {
        stderr += decoder.decode(payload);
      } else if (bytes[0] === STATUS && !last) {
        // It ended without an answer: the program is missing, or failed to start.
        const said =
          stderr.trim().split('\n').pop() || statusText(payload).replace(/^Session ended:? ?/, '');
        settle(
          new UploadError({ code: 'connection', error: said || 'the toolbox pod did not answer' }),
        );
      }
    };
    ws.onclose = (ev: CloseEvent) => {
      ws.onclose = null;
      settle(
        new UploadError({
          code: 'connection',
          error: `the connection to the toolbox pod closed (${ev.code})`,
          saved: last?.saved,
        }),
      );
    };
  });
}
