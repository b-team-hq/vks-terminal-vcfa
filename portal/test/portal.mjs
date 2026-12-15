// What the browser tests of the plugin's page share: the page, built for a test; Chrome, kept off
// the network; and a made-up portal, VCF Automation and toolbox pod around the page. The pod
// answers token, forget and release as vks-terminal-auth does (auth/internal/state tests the real
// ones), and two tabs share it. Nothing leaves the browser: every request the page makes is
// answered here, and Chrome resolves no host and uses no proxy, so a request this file forgot fails
// at once.
//
// With TRACE_DIR set (CI sets it), a test that fails leaves a Playwright trace and a screenshot of
// each of its pages there; `npx playwright show-trace FILE` replays the trace.
import { build } from 'esbuild';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdirSync } from 'node:fs';
import { join } from 'node:path';
import { after, before, test as nodeTest } from 'node:test';
import { setTimeout as sleep } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { chromium } from 'playwright-core';

export const ORIGIN = 'https://vcfa.test';
export const EP = '/proxy/k8s/namespaces/ns1';
export const DIGEST = `sha256:${'a'.repeat(64)}`;
const here = (p) => fileURLToPath(new URL(p, import.meta.url));
const PEM = '-----BEGIN CERTIFICATE-----\nsample\n-----END CERTIFICATE-----';
const TRACE_DIR = process.env.TRACE_DIR;
let browser;
const bundles = {};

/**
 * Chrome as the tests start it: without WebGL, so that the terminal's text is in the page where the
 * tests can read it, and without any way out to the network.
 */
export function launch() {
  const executablePath = process.env.CHROME;
  const args = ['--disable-3d-apis', '--no-proxy-server', '--host-resolver-rules=MAP * ~NOTFOUND'];
  return chromium.launch(executablePath ? { executablePath, args } : { channel: 'chrome', args });
}

/** The page, for a development build (tags) or a release (DIGESTS), from what ngc wrote to OUT. */
async function bundle(out, digests) {
  const result = await build({
    entryPoints: [join(out, 'test/page.js')],
    bundle: true,
    write: false,
    format: 'iife',
    logLevel: 'error',
    alias: { '@vcfa/container-hooks': join(out, 'test/hooks.js') },
    define: {
      VKS_TERMINAL_VERSION: '"9.9.9"',
      VKS_TERMINAL_TOOLBOX_DIGESTS: JSON.stringify(digests),
      __webpack_public_path__: '"/"',
    },
  });
  return result.outputFiles[0].text;
}

/**
 * Builds the page and starts Chrome, before the tests of the file that calls it. NAME is that
 * file's own output folder under dist/, so that test files can build at the same time.
 */
export function setUp(name) {
  before(async () => {
    const out = here(`../dist/${name}`);
    execFileSync(
      process.execPath,
      [
        here('../node_modules/@angular/compiler-cli/bundles/src/bin/ngc.js'),
        '-p',
        here('tsconfig.json'),
        '--outDir',
        out,
      ],
      { stdio: 'inherit' },
    );
    bundles.dev = await bundle(out, {});
    bundles.release = await bundle(out, { 1.36: DIGEST });
    browser = await launch();
  });
  after(() => browser?.close());
}

/** The browser contexts of the test running now, for the trace of a test that fails. */
const contexts = new Set();

/**
 * node:test's test(), bounded to a minute, which on failure saves a trace and screenshots to
 * TRACE_DIR. The tests in a file run one at a time, so the contexts made since the test started
 * are its own.
 */
export function test(name, fn) {
  return nodeTest(name, { timeout: 60_000 }, async (t) => {
    contexts.clear();
    try {
      await fn(t);
    } catch (e) {
      await keep(name);
      throw e;
    }
  });
}

async function keep(name) {
  if (!TRACE_DIR) {
    return;
  }
  mkdirSync(TRACE_DIR, { recursive: true });
  const base = name.replace(/[^A-Za-z0-9]+/g, '-').slice(0, 80);
  let n = 0;
  for (const context of contexts) {
    n++;
    for (const [i, page] of context.pages().entries()) {
      await page.screenshot({ path: join(TRACE_DIR, `${base}-${n}-${i}.png`) }).catch(() => {});
    }
    await context.tracing.stop({ path: join(TRACE_DIR, `${base}-${n}.zip`) }).catch(() => {});
  }
}

const b64 = (s) => Buffer.from(s).toString('base64');

/** A JWT whose claims the page can read, for USER, expiring at EXP (seconds since 1970). */
export const jwt = (user = 'sample', exp) =>
  `x.${b64(JSON.stringify({ preferred_username: user, ...(exp && { exp }) }))}.x`;

/**
 * A made-up VCF Automation with one cluster, and a browser signed in to it: tab() opens the page.
 *
 * Besides what it answers by itself, `s.answer(path, method)` may answer a request first, with
 * [json, status], or undefined to leave it to the defaults; `s.log` is the toolbox's log;
 * `s.created(pod)` may change a pod the page creates; `s.confirm` is how a confirm() is answered
 * (true unless set), and `s.dialogs` their messages. clock: true installs Playwright's clock in each
 * tab before the page loads, so that a test can move time on with page.clock.fastForward().
 */
export async function portal(
  t,
  {
    config = {},
    version = 'v1.36.1',
    app = 'dev',
    old = false,
    shellHelper = true,
    filesHelper = true,
    addon = {},
    clock = false,
  } = {},
) {
  const context = await browser.newContext({ viewport: { width: 1200, height: 800 } });
  contexts.add(context);
  if (TRACE_DIR) {
    await context.tracing.start({ screenshots: true, snapshots: true });
  }
  t.after(() => context.close(), { timeout: 10_000 });
  const s = {
    /** The toolbox pod, and the attachment its portal session is for (undefined: it has none). */
    pod: undefined,
    configMap: undefined,
    session: undefined,
    /** The session tokens the pod was given, in order. */
    tokens: [],
    /** Commands run in the pod besides the shell, and pod deletions, in order. */
    ran: [],
    /** The open shell connections, newest last. */
    shells: [],
    /** The command of each shell connection, in order, and how often the page asked for
     * vks-terminal-shell. */
    shellCommands: [],
    shellChecks: 0,
    /** The running shell: connecting returns to it. */
    shellNumber: 0,
    shellRuns: false,
    /** What to answer COMMAND with instead: a function of nothing that may wait. */
    instead: {},
    /** The files in the pod's home folder, by path: what uploads wrote. */
    files: {},
    /** The header of each upload, in order. */
    uploads: [],
    /** The free room the pod's vks-terminal-files put says it has. */
    free: 1 << 30,
    answer: () => undefined,
    log: 'vks-terminal: ready\n',
    created: () => {},
    confirm: true,
    dialogs: [],
  };
  const cluster = {
    metadata: { name: 'c1', uid: 'u1' },
    spec: { topology: { version } },
    status: { phase: 'Provisioned', controlPlaneReady: true },
  };
  s.cluster = cluster;
  await context.route('**/*', async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.origin !== ORIGIN) {
      return route.abort();
    }
    const path = url.pathname;
    const method = request.method();
    const reply = (json, status = 200) => route.fulfill({ json, status });
    const answer = await s.answer(path, method);
    if (answer) {
      return reply(...answer);
    }
    if (path === '/') {
      const body =
        '<!doctype html><vks-terminal-home></vks-terminal-home><script src="/app.js"></script>';
      return route.fulfill({ contentType: 'text/html', body });
    }
    if (path === '/app.js') {
      return route.fulfill({ contentType: 'text/javascript', body: bundles[app] });
    }
    if (path.endsWith('config.json')) {
      return config ? reply(config) : reply({}, 503);
    }
    if (path.endsWith('/supervisornamespaces')) {
      return reply({
        items: [
          { metadata: { name: 'ns1', namespace: 'project' }, status: { namespaceEndpointURL: EP } },
        ],
      });
    }
    if (path.endsWith('/clusters')) {
      return reply({ items: [cluster] });
    }
    if (path.endsWith('/clusters/c1')) {
      return reply(cluster);
    }
    if (path.endsWith('/c1-vks-terminal')) {
      return reply({
        data: {
          imageRepository: 'ghcr.io/example/vks-terminal/vks-terminal',
          addonVersion: '9.9.9',
          ...addon,
        },
      });
    }
    if (path.includes('/secrets/')) {
      return reply({
        data: {
          value: b64(`server: https://c1.test:6443\ncertificate-authority-data: ${b64(PEM)}`),
        },
      });
    }
    if (path.includes('/configmaps')) {
      if (method === 'DELETE') {
        s.configMap = undefined;
        return reply({});
      }
      if (method !== 'GET') {
        s.configMap = request.postDataJSON();
      }
      return s.configMap ? reply(s.configMap) : reply({}, 404);
    }
    if (path.endsWith('/log')) {
      return route.fulfill({ body: s.log });
    }
    if (path.endsWith('/pods')) {
      if (method === 'POST') {
        s.pod = request.postDataJSON();
        s.pod.metadata.uid = `pod-${Math.random()}`;
        s.pod.status = {
          phase: 'Running',
          containerStatuses: [{ ready: true, state: { running: {} } }],
        };
        s.created(s.pod);
        return reply(s.pod);
      }
      return reply({ items: s.pod ? [s.pod] : [] });
    }
    if (path.includes('/pods/')) {
      if (method === 'DELETE') {
        s.ran.push('delete pod');
        s.pod = s.session = undefined;
        s.shellRuns = false;
        return reply({});
      }
      return s.pod ? reply(s.pod) : reply({}, 404);
    }
    return reply({}, 404);
  });

  const frame = (channel, text) => Buffer.concat([Buffer.from([channel]), Buffer.from(text)]);
  await context.routeWebSocket(/\/exec\?/, (ws) => {
    const command = new URL(ws.url()).searchParams.getAll('command');
    const end = (status) => {
      ws.send(frame(3, JSON.stringify(status)));
      ws.close();
    };
    const success = { status: 'Success' };
    const failure = (message) => ({ status: 'Failure', message });
    if (command[0] === '/usr/local/bin/vks-terminal-shell' && command[1] === '--version') {
      // An older toolbox (shellHelper false) has no vks-terminal-shell, and the exec fails.
      s.shellChecks++;
      if (!shellHelper) {
        return end(failure('exec: "/usr/local/bin/vks-terminal-shell": no such file or directory'));
      }
      ws.send(frame(1, 'vks-terminal-shell 9.9.9\n'));
      return end(success);
    }
    if (command[0] === '/usr/local/bin/vks-terminal-files') {
      // vks-terminal-files as auth/internal/upload has it: a header line, then the bytes.
      if (command[1] === '--version') {
        if (!filesHelper) {
          return end(
            failure('exec: "/usr/local/bin/vks-terminal-files": no such file or directory'),
          );
        }
        ws.send(frame(1, 'vks-terminal-files 9.9.9\n'));
        return end(success);
      }
      let input = Buffer.alloc(0);
      let header;
      const answer = (a) => ws.send(frame(1, JSON.stringify(a) + '\n'));
      ws.onMessage((m) => {
        input = Buffer.concat([input, m.subarray(1)]);
        if (!header) {
          const nl = input.indexOf(10);
          if (nl < 0) {
            return;
          }
          header = JSON.parse(input.subarray(0, nl).toString());
          input = input.subarray(nl + 1);
          s.uploads.push(header);
          const paths = header.files.map((f) => (header.dir ? `${header.dir}/` : '') + f.name);
          const exists = paths.filter((p) => p in s.files);
          const need = header.files.reduce((n, f) => n + f.size, 0);
          if (exists.length && !header.replace) {
            answer({ error: `${exists.join(', ')} already exists`, code: 'exists', exists });
            return end(failure('command terminated with non-zero exit code'));
          }
          if (need > s.free) {
            answer({
              error: 'the upload needs more room than your home folder has',
              code: 'space',
            });
            return end(failure('command terminated with non-zero exit code'));
          }
          answer({ ready: true });
        }
        const need = header.files.reduce((n, f) => n + f.size, 0);
        if (input.length >= need) {
          let at = 0;
          const saved = [];
          for (const f of header.files) {
            const p = (header.dir ? `${header.dir}/` : '') + f.name;
            s.files[p] = input.subarray(at, at + f.size);
            at += f.size;
            saved.push(p);
          }
          answer({ done: true, saved });
          end(success);
        }
      });
      return;
    }
    if (command[0] === 'sh' || command[0] === '/usr/local/bin/vks-terminal-shell') {
      // The shell, as shellCommand has it: connecting ends the earlier connection to it.
      s.shellCommands.push(command);
      for (const other of s.shells.splice(0)) {
        other.end(failure('command terminated with exit code 143'));
      }
      if (!s.shellRuns) {
        s.shellRuns = true;
        s.shellNumber++;
      }
      const shell = {
        typed: '',
        print: (text) => ws.send(frame(1, text)),
        end,
        drop: () => {
          s.shells = s.shells.filter((x) => x !== shell);
          ws.close({ code: 1011 });
        },
        /** The user's "exit". */
        exit: () => {
          s.shells = s.shells.filter((x) => x !== shell);
          s.shellRuns = false;
          end(success);
        },
      };
      ws.onMessage((m) => (shell.typed += m.subarray(1).toString()));
      s.shells.push(shell);
      shell.print(`shell ${s.shellNumber}$ `);
      return;
    }
    const name = command.at(-1);
    const attachment =
      command.find((c) => c.startsWith('VKS_TERMINAL_ATTACHMENT='))?.split('=')[1] ?? '';
    ws.onMessage(async (input) => {
      s.ran.push(name);
      const other = await s.instead[name]?.();
      if (other) {
        return end(failure(other));
      }
      const [tab, n] = attachment.split('.');
      if (name === 'token') {
        s.session = attachment || 'unnamed';
        s.tokens.push(input.subarray(1).toString().trim());
      } else if (name === 'forget') {
        s.session = undefined;
      } else if (name === 'release' && !old) {
        const [owner, m] = (s.session ?? attachment).split('.');
        const kept = s.shellRuns || owner !== tab || Number(m) > Number(n);
        if (!kept) {
          s.session = undefined;
        }
        ws.send(frame(1, kept ? 'kept\n' : 'removed\n'));
      } else {
        return end(failure('usage: vks-terminal-auth COMMAND'));
      }
      end(success);
    });
  });

  /** A new tab with the page, once it lists cluster c1 (wait: false, at once). */
  s.tab = async ({ wait = true } = {}) => {
    const page = await context.newPage();
    page.setDefaultTimeout(8000);
    const errors = [];
    page.on('pageerror', (e) => errors.push(e));
    t.after(() => assert.deepEqual(errors, []));
    page.on('dialog', (d) => {
      s.dialogs.push(d.message());
      void (d.type() === 'confirm' && !s.confirm ? d.dismiss() : d.accept());
    });
    if (clock) {
      await page.clock.install();
    }
    await page.goto(`${ORIGIN}/`, { timeout: 30_000 });
    if (wait) {
      await page.getByRole('cell', { name: 'c1', exact: true }).waitFor();
    }
    return page;
  };
  /** A tab with its terminal open, signed in. */
  s.open = async () => {
    const page = await s.tab();
    s.session = undefined;
    await button(page, 'Open terminal').click();
    await signedIn(s, page);
    return page;
  };
  return s;
}

export const button = (page, name) => page.getByRole('button', { name, exact: true });
export const says = (page, text) =>
  page.getByRole('alert').filter({ hasText: text }).first().waitFor();
export const shown = (page) => page.locator('.xterm-rows').innerText();
export async function until(ok, what) {
  for (let i = 0; i < 160; i++) {
    if (await ok()) {
      return;
    }
    await sleep(50);
  }
  assert.fail(`timed out: ${what}`);
}
/** Whether PAGE's terminal is connected: Reconnect is off and Remove toolbox on. */
export const connected = async (page) =>
  (await button(page, 'Reconnect').isDisabled()) &&
  (await button(page, 'Remove toolbox').isEnabled());
/** Waits until PAGE's terminal is connected, and the pod has a portal session. */
export async function signedIn(s, page) {
  await until(() => s.session && s.shells.length === 1, 'the terminal');
  await until(() => connected(page), 'connected');
}
