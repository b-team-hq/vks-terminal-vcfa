// Tests of the plugin's page in a real browser, with a made-up portal, VCF Automation and toolbox
// pod (portal.mjs): the portal session in the pod, what ends it, and Upload files. Nothing leaves
// the browser.
import assert from 'node:assert/strict';
import { setTimeout as sleep } from 'node:timers/promises';
import { button, connected, portal, says, setUp, shown, signedIn, test, until } from './portal.mjs';

setUp('test');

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
