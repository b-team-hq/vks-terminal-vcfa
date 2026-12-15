// Tests of the timers around the portal session in the toolbox pod, in a real browser with a
// made-up portal, VCF Automation and toolbox pod (portal.mjs): a renewed session reaches the pod,
// and a terminal left alone has the pod forget it. The page runs on Playwright's clock, which the
// tests move on instead of waiting; and leaving the terminal for the list forgets the session too.
import assert from 'node:assert/strict';
import { button, connected, jwt, portal, says, setUp, signedIn, test, until } from './portal.mjs';

setUp('test-session-timers');

const MINUTE = 60_000;

/** Types into PAGE's terminal. */
async function type(page, text) {
  await page.locator('.xterm-helper-textarea').focus();
  await page.keyboard.type(text);
}

test('a session the portal renewed reaches the pod within 30 seconds, once', async (t) => {
  const s = await portal(t, { clock: true });
  const page = await s.open();
  assert.equal(s.tokens.length, 1);
  await page.clock.fastForward(30_000);
  await page.waitForTimeout(200);
  assert.equal(s.tokens.length, 1, 'the same session is not passed on again');
  const renewed = jwt('sample', Math.floor(Date.now() / 1000) + 3600);
  await page.evaluate((j) => (window.vksTestSession.jwt = j), renewed);
  await page.clock.fastForward(30_000);
  await until(() => s.tokens.length === 2, 'the renewed session');
  assert.equal(s.tokens[1], renewed);
  await page.clock.fastForward(30_000);
  await page.waitForTimeout(200);
  assert.equal(s.tokens.length, 2);
  assert.ok(
    s.ran.every((c) => c === 'token'),
    String(s.ran),
  );
});

test('30 minutes without typing disconnects and has the pod forget the session', async (t) => {
  const s = await portal(t, { clock: true });
  const page = await s.open();
  await page.clock.fastForward(29 * MINUTE);
  await type(page, 'ls');
  await until(() => s.shells[0].typed === 'ls', 'typed');
  // Typing started the 30 minutes again.
  await page.clock.fastForward(29 * MINUTE);
  await page.waitForTimeout(200);
  assert.ok(!s.ran.includes('forget'), String(s.ran));
  assert.ok(await connected(page));
  await page.clock.fastForward(2 * MINUTE);
  await says(page, 'Disconnected after 30 minutes without typing: your portal session was removed');
  assert.equal(s.session, undefined);
  assert.ok(s.pod, 'the pod stays');
  // The shell stays too: Reconnect goes back to it and signs it in again.
  await button(page, 'Reconnect').click();
  await signedIn(s, page);
  assert.equal(s.shellNumber, 1);
});

test('an idle disconnect whose forget fails says what is left, and offers Remove toolbox', async (t) => {
  const s = await portal(t, { clock: true });
  const page = await s.open();
  s.instead.forget = () => 'refused';
  await page.clock.fastForward(31 * MINUTE);
  await says(page, 'but your portal session could not be removed from your toolbox pod: ');
  await says(page, 'Remove toolbox ends it now');
  assert.ok(s.session);
  delete s.instead.forget;
  await button(page, 'Remove toolbox').click();
  await says(page, 'Toolbox removed');
  assert.equal(s.session, undefined);
  assert.equal(s.pod, undefined);
});

test('going back to the list has the pod forget the session; the shell and pod stay', async (t) => {
  const s = await portal(t);
  const page = await s.open();
  await button(page, '← All clusters').click();
  await page.getByRole('button', { name: 'Open terminal' }).waitFor();
  await until(() => s.ran.includes('forget'), 'the forget');
  assert.equal(s.session, undefined);
  assert.ok(s.pod);
  assert.ok(s.shellRuns);
  // Opening it again signs the same shell in again.
  await button(page, 'Open terminal').click();
  await signedIn(s, page);
  assert.equal(s.shellNumber, 1);
});
