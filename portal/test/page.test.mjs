// Tests of the plugin's page in a real browser, with a made-up portal, VCF Automation and toolbox
// pod. The pod answers token, forget and release as vks-terminal-auth does (auth/internal/state
// tests the real ones), and two tabs share it. Nothing leaves the browser.
import { build } from 'esbuild';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { after, before, test } from 'node:test';
import { setTimeout as sleep } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { chromium } from 'playwright-core';

const ORIGIN = 'https://vcfa.test';
const EP = '/proxy/k8s/namespaces/ns1';
const here = (p) => fileURLToPath(new URL(p, import.meta.url));
const PEM = '-----BEGIN CERTIFICATE-----\nsample\n-----END CERTIFICATE-----';
let browser;
const bundles = {};

/** The page, for a development build (tags) or a release (DIGESTS). */
async function bundle(digests) {
  const out = await build({
    entryPoints: [here('../dist/test/test/page.js')],
    bundle: true,
    write: false,
    format: 'iife',
    logLevel: 'error',
    alias: { '@vcfa/container-hooks': here('../dist/test/test/hooks.js') },
    define: {
      VKS_TERMINAL_VERSION: '"9.9.9"',
      VKS_TERMINAL_TOOLBOX_DIGESTS: JSON.stringify(digests),
      __webpack_public_path__: '"/"',
    },
  });
  return out.outputFiles[0].text;
}

before(async () => {
  execFileSync(
    process.execPath,
    [
      here('../node_modules/@angular/compiler-cli/bundles/src/bin/ngc.js'),
      '-p',
      here('tsconfig.json'),
    ],
    { stdio: 'inherit' },
  );
  bundles.dev = await bundle({});
  bundles.release = await bundle({ 1.36: `sha256:${'a'.repeat(64)}` });
  const executablePath = process.env.CHROME;
  // Without WebGL the terminal's text is in the page, where the tests can read it.
  const args = ['--disable-3d-apis'];
  browser = await chromium.launch(
    executablePath ? { executablePath, args } : { channel: 'chrome', args },
  );
});
after(() => browser?.close());

const b64 = (s) => Buffer.from(s).toString('base64');

/** A made-up VCF Automation with one cluster, and a browser signed in to it: tab() opens the page. */
async function portal(
  t,
  {
    config = {},
    version = 'v1.36.1',
    app = 'dev',
    old = false,
    shellHelper = true,
    filesHelper = true,
    addon = {},
  } = {},
) {
  const context = await browser.newContext({ viewport: { width: 1200, height: 800 } });
  t.after(() => context.close());
  const s = {
    /** The toolbox pod, and the attachment its portal session is for (undefined: it has none). */
    pod: undefined,
    configMap: undefined,
    session: undefined,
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
  };
  const cluster = {
    metadata: { name: 'c1', uid: 'u1' },
    spec: { topology: { version } },
    status: { phase: 'Provisioned', controlPlaneReady: true },
  };
  await context.route('**/*', async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    const method = request.method();
    const reply = (json, status = 200) => route.fulfill({ json, status });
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
      return route.fulfill({ body: 'vks-terminal: ready\n' });
    }
    if (path.endsWith('/pods')) {
      if (method === 'POST') {
        s.pod = request.postDataJSON();
        s.pod.metadata.uid = `pod-${Math.random()}`;
        s.pod.status = {
          phase: 'Running',
          containerStatuses: [{ ready: true, state: { running: {} } }],
        };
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
    ws.onMessage(async () => {
      s.ran.push(name);
      const other = await s.instead[name]?.();
      if (other) {
        return end(failure(other));
      }
      const [tab, n] = attachment.split('.');
      if (name === 'token') {
        s.session = attachment || 'unnamed';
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

  s.tab = async () => {
    const page = await context.newPage();
    page.setDefaultTimeout(8000);
    const errors = [];
    page.on('pageerror', (e) => errors.push(e));
    t.after(() => assert.deepEqual(errors, []));
    page.on('dialog', (d) => void d.accept());
    await page.goto(`${ORIGIN}/`, { timeout: 30_000 });
    await page.getByRole('cell', { name: 'c1', exact: true }).waitFor();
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

const button = (page, name) => page.getByRole('button', { name, exact: true });
const says = (page, text) => page.getByRole('alert').filter({ hasText: text }).first().waitFor();
const shown = (page) => page.locator('.xterm-rows').innerText();
async function until(ok, what) {
  for (let i = 0; i < 160; i++) {
    if (await ok()) {
      return;
    }
    await sleep(50);
  }
  assert.fail(`timed out: ${what}`);
}
/** Whether PAGE's terminal is connected: Reconnect is off and Remove toolbox on. */
const connected = async (page) =>
  (await button(page, 'Reconnect').isDisabled()) &&
  (await button(page, 'Remove toolbox').isEnabled());
/** Waits until PAGE's terminal is connected, and the pod has a portal session. */
async function signedIn(s, page) {
  await until(() => s.session && s.shells.length === 1, 'the terminal');
  await until(() => connected(page), 'connected');
}

test('when the shell ends, the pod forgets the portal session by itself', async (t) => {
  const s = await portal(t);
  const page = await s.open();
  const pod = s.pod;
  s.shells[0].exit();
  await says(page, 'Your portal session was removed from your toolbox pod');
  assert.equal(s.session, undefined);
  assert.deepEqual(s.ran, ['token', 'release']);
  // The pod, with its files, stays.
  assert.equal(s.pod, pod);
  await button(page, 'Reconnect').click();
  await signedIn(s, page);
  assert.equal(s.shellNumber, 2);
  assert.equal(s.pod, pod);
});

test('a failed cleanup says so, and can be tried again', async (t) => {
  const s = await portal(t);
  const page = await s.open();
  s.instead.release = () => 'the disk is full';
  s.shells[0].exit();
  await says(page, 'could not be removed from your toolbox pod: the disk is full');
  await says(page, 'Session ended');
  assert.ok(s.session);
  delete s.instead.release;
  await button(page, 'Try again').click();
  await says(page, 'Your portal session was removed from your toolbox pod');
  assert.equal(s.session, undefined);
  assert.equal(await button(page, 'Try again').count(), 0);
});

test('an earlier toolbox, without release, is pointed to Remove toolbox', async (t) => {
  const s = await portal(t, { old: true });
  const page = await s.open();
  s.shells[0].exit();
  await says(page, 'cannot remove it: Remove toolbox');
  assert.ok(s.session);
  await button(page, 'Remove toolbox').click();
  await says(page, 'Toolbox removed');
  assert.equal(s.session, undefined);
  assert.equal(s.pod, undefined);
});

test('a tab that another one took the toolbox from leaves it signed in', async (t) => {
  const s = await portal(t);
  const first = await s.open();
  const second = await s.tab();
  await button(second, 'Open terminal').click();
  await says(first, 'opened in another tab or window');
  await until(
    () => s.shells.length === 1 && s.ran.filter((c) => c === 'token').length === 2,
    'the second tab',
  );
  await sleep(300);
  assert.ok(s.session);
  assert.equal(s.shellNumber, 1);
  // Nor does leaving the page in the first tab.
  await button(first, '← All clusters').click();
  await until(() => s.ran.filter((c) => c === 'release').length === 2, 'the release');
  await sleep(100);
  assert.ok(s.session);
  // The second tab's own exit does sign it out.
  s.shells[0].exit();
  await says(second, 'Your portal session was removed from your toolbox pod');
  assert.equal(s.session, undefined);
});

test('a cleanup that arrives late leaves a newer tab, and a reconnection, signed in', async (t) => {
  for (const newer of ['tab', 'reconnection']) {
    const s = await portal(t);
    const page = await s.open();
    let go;
    s.instead.release = () => new Promise((resolve) => (go = () => resolve('')));
    s.shells[0].exit();
    await until(() => go, 'the release');
    const other = newer === 'tab' ? await s.tab() : page;
    const was = s.session;
    await button(other, newer === 'tab' ? 'Open terminal' : 'Reconnect').click();
    await until(() => s.session !== was, 'the new session');
    go();
    await sleep(300);
    assert.ok(s.session, newer);
    assert.equal(s.shellNumber, 2);
  }
});

test('a dropped connection goes back to the same shell, and signs nothing out', async (t) => {
  const s = await portal(t);
  const page = await s.open();
  s.shells[0].drop();
  await until(() => s.shells.length === 1, 'the reconnection');
  await until(() => connected(page), 'connected');
  assert.equal(s.shellNumber, 1);
  assert.ok(
    s.ran.every((c) => c === 'token'),
    String(s.ran),
  );
  assert.ok(s.session);
});

test('a connection that keeps dropping says what is left, and offers Remove toolbox', async (t) => {
  const s = await portal(t);
  const page = await s.open();
  for (let i = 0; i < 4; i++) {
    await until(() => s.shells.length === 1, `connection ${i + 1}`);
    await until(() => connected(page), 'connected');
    s.shells[0].drop();
  }
  await says(page, 'The pod may hold your portal session until it expires');
  await says(page, 'Remove toolbox ends it now');
  assert.ok(
    s.ran.every((c) => c === 'token'),
    String(s.ran),
  );
  await button(page, 'Remove toolbox').click();
  await says(page, 'Toolbox removed');
  assert.equal(s.session, undefined);
  assert.equal(s.pod, undefined);
});

test('there is no sign-out button: Remove toolbox forgets the session, then deletes the pod', async (t) => {
  const s = await portal(t);
  const page = await s.open();
  assert.equal(await button(page, 'Sign out toolbox').count(), 0);
  await button(page, 'Remove toolbox').click();
  await says(page, 'You are still signed in to VCF Automation');
  assert.deepEqual(s.ran, ['token', 'forget', 'delete pod']);
  assert.equal(s.pod, undefined);
  // A pod that will not forget is deleted all the same.
  await button(page, 'Reconnect').click();
  await signedIn(s, page);
  s.instead.forget = () => 'refused';
  await button(page, 'Remove toolbox').click();
  await says(page, 'Toolbox removed');
  assert.equal(s.pod, undefined);
  assert.equal(s.session, undefined);
});

test('recreating and removing clear the terminal; reconnecting does not', async (t) => {
  const s = await portal(t);
  const page = await s.open();
  const mark = async () => {
    s.shells[0].print('MARKER\r\n');
    await until(async () => (await shown(page)).includes('MARKER'), 'the marker');
  };
  await mark();
  s.shells[0].drop();
  await until(() => s.shells.length === 1, 'the reconnection');
  assert.match(await shown(page), /MARKER/);
  for (const action of ['Recreate toolbox', 'Remove toolbox']) {
    await until(() => button(page, action).isEnabled(), action);
    await button(page, action).click();
    await until(async () => !(await shown(page)).includes('MARKER'), `${action} clears`);
    if (action === 'Remove toolbox') {
      await until(() => button(page, 'Reconnect').isEnabled(), 'Reconnect');
      await button(page, 'Reconnect').click();
    }
    await signedIn(s, page);
    assert.doesNotMatch(await shown(page), /MARKER/);
    await mark();
  }
});

test("the terminal runs the toolbox's vks-terminal-shell, and asks only once per pod", async (t) => {
  const s = await portal(t);
  const page = await s.open();
  const [command] = s.shellCommands;
  assert.equal(command.length, 4);
  assert.deepEqual(command.slice(0, 2), ['/usr/local/bin/vks-terminal-shell', 'sample']);
  assert.match(command[2], /^[0-9]+$/);
  assert.match(command[3], /^[0-9]+$/);
  // A dropped connection reconnects to the same pod: the answer is kept.
  s.shells[0].drop();
  await until(() => s.shellCommands.length === 2 && s.shells.length === 1, 'the reconnection');
  await until(() => connected(page), 'connected');
  assert.equal(s.shellCommands[1][0], '/usr/local/bin/vks-terminal-shell');
  assert.equal(s.shellChecks, 1);
});

test('a toolbox without vks-terminal-shell gets the shell script', async (t) => {
  const s = await portal(t, { shellHelper: false });
  await s.open();
  assert.equal(s.shellChecks, 1);
  const [command] = s.shellCommands;
  assert.deepEqual(command.slice(0, 2), ['sh', '-c']);
  assert.equal(command[4], 'sample');
});

test('a toolbox gets the add-on idle hours, or 8 and 24, and ends for good only on exit 0', async (t) => {
  for (const [addon, want] of [
    [{}, "IDLE_HOURS='8'\nBUSY_HOURS='24'\n"],
    [{ idleHours: '2', busyHours: '0' }, "IDLE_HOURS='2'\nBUSY_HOURS='0'\n"],
  ]) {
    const s = await portal(t, { addon });
    await s.open();
    assert.equal(s.configMap.data['toolbox-idle.env'], want);
    assert.equal(s.pod.spec.restartPolicy, 'OnFailure');
  }
});

test('an invalid idle setting in the add-on says so, and makes no pod', async (t) => {
  const s = await portal(t, { addon: { idleHours: '8h' } });
  const page = await s.tab();
  await button(page, 'Open terminal').click();
  await says(page, 'invalid idleHours (8h)');
  assert.equal(s.pod, undefined);
});

test('changed idle settings keep the session; other changed settings do not', async (t) => {
  const s = await portal(t);
  const page = await s.open();
  s.configMap.data['toolbox-idle.env'] = "IDLE_HOURS='0'\nBUSY_HOURS='0'\n";
  s.shells[0].drop();
  await until(() => s.shells.length === 1, 'the reconnection');
  await until(() => connected(page), 'connected');
  s.configMap.data['vks-terminal.env'] += "VCFA_URL='https://elsewhere.test'\n";
  s.shells[0].drop();
  await says(page, 'are not what VKS Terminal gave it');
});

test('a toolbox that ended unused shows so in the list, and opening makes a new one', async (t) => {
  const s = await portal(t);
  await s.open();
  const ended = s.pod;
  ended.status = {
    phase: 'Succeeded',
    containerStatuses: [{ state: { terminated: { exitCode: 0, reason: 'Completed' } } }],
  };
  s.shells.splice(0);
  s.shellRuns = false;
  s.session = undefined;
  const page = await s.tab();
  await page.getByRole('cell', { name: 'Ended (unused)', exact: true }).waitFor();
  await button(page, 'Open terminal').click();
  await signedIn(s, page);
  assert.notEqual(s.pod, ended);
  assert.ok(s.ran.includes('delete pod'));
  assert.match(await shown(page), /ended by itself after it went unused/);
});

/** Chooses FILES ({name, buffer}) with Upload files, into folder DIR. */
async function choose(page, files, dir = '') {
  await page
    .locator('input[type=file]')
    .setInputFiles(
      files.map((f) => ({ name: f.name, mimeType: 'application/octet-stream', buffer: f.buffer })),
    );
  if (dir) {
    await page.getByLabel('Folder in your home folder').fill(dir);
  }
  await button(page, 'Upload').click();
}
const status = (page, text) => page.getByRole('status').filter({ hasText: text }).first().waitFor();

test('Upload files puts files in the home folder, a large one in pieces', async (t) => {
  const s = await portal(t);
  const page = await s.open();
  const big = Buffer.alloc(3 * 1024 * 1024 + 7, 'x');
  big.write('end', big.length - 3);
  await choose(
    page,
    [
      { name: 'a.txt', buffer: Buffer.from('hello') },
      { name: 'big.bin', buffer: big },
    ],
    '~/notes/',
  );
  await status(page, 'Uploaded to your toolbox: ~/notes/a.txt, ~/notes/big.bin.');
  assert.deepEqual(s.uploads, [
    {
      dir: 'notes',
      replace: false,
      files: [
        { name: 'a.txt', size: 5 },
        { name: 'big.bin', size: big.length },
      ],
    },
  ]);
  assert.equal(s.files['notes/a.txt'].toString(), 'hello');
  assert.ok(s.files['notes/big.bin'].equals(big));
  // Nothing went over the terminal's connection.
  assert.equal(s.shells[0].typed, '');
});

test('an upload that would replace a file asks first', async (t) => {
  const s = await portal(t);
  const page = await s.open();
  s.files['a.txt'] = Buffer.from('old');
  await choose(page, [{ name: 'a.txt', buffer: Buffer.from('new') }]);
  // The test's dialogs are accepted: Replace.
  await status(page, 'Uploaded to your toolbox: ~/a.txt.');
  assert.deepEqual(
    s.uploads.map((u) => u.replace),
    [false, true],
  );
  assert.equal(s.files['a.txt'].toString(), 'new');
});

test('an upload that does not fit, or a toolbox without uploads, says so', async (t) => {
  const s = await portal(t);
  const page = await s.open();
  s.free = 2;
  await choose(page, [{ name: 'a.txt', buffer: Buffer.from('hello') }]);
  await status(page, 'Upload failed: the upload needs more room than your home folder has.');
  assert.deepEqual(s.files, {});

  const old = await portal(t, { filesHelper: false });
  const page2 = await old.open();
  await choose(page2, [{ name: 'a.txt', buffer: Buffer.from('hello') }]);
  await status(page2, 'cannot take uploads. Recreate toolbox to update it');
  assert.deepEqual(old.uploads, []);
});

test('files dropped on the terminal are staged for upload', async (t) => {
  const s = await portal(t);
  const page = await s.open();
  const dt = await page.evaluateHandle(() => {
    const d = new DataTransfer();
    d.items.add(new File(['dropped'], 'd.txt'));
    return d;
  });
  const screen = page.locator('.vks-term-screen');
  await screen.dispatchEvent('dragover', { dataTransfer: dt });
  await screen.dispatchEvent('drop', { dataTransfer: dt });
  await status(page, 'Upload d.txt (7 bytes) to ~/');
  await button(page, 'Upload').click();
  await status(page, 'Uploaded to your toolbox: ~/d.txt.');
  assert.equal(s.files['d.txt'].toString(), 'dropped');
});
