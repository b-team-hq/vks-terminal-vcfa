// Tests of opening a terminal in a real browser, with a made-up portal, VCF Automation and toolbox
// pod (portal.mjs): the settings, add-ons, clusters and pods that keep a toolbox from starting, what
// the page says about each, and that no such pod ever gets the user's session; the out-of-date
// warning; and the image the page asks for.
import assert from 'node:assert/strict';
import { DIGEST, button, portal, says, setUp, shown, signedIn, test, until } from './portal.mjs';

setUp('test-open');

/** Opens the terminal in a new tab of S, and waits until the page says TEXT. */
async function openFails(s, text) {
  const page = await s.tab();
  await button(page, 'Open terminal').click();
  await says(page, text);
  await until(() => button(page, 'Reconnect').isEnabled(), 'Reconnect offered');
  assert.equal(s.session, undefined, 'no session given');
  assert.equal(s.shells.length, 0, 'no shell');
  return page;
}

test('a config.json that cannot be read, or names an odd registry, says so and makes no pod', async (t) => {
  let s = await portal(t, { config: null });
  await openFails(s, "Could not read the plugin's config.json (HTTP 503).");
  assert.equal(s.pod, undefined);
  s = await portal(t, { config: { registry: 'https://registry.example.com' } });
  await openFails(
    s,
    "The plugin's config.json names an unexpected registry (https://registry.example.com).",
  );
  assert.equal(s.pod, undefined);
});

test('an add-on that names no valid image repository says so and makes no pod', async (t) => {
  const s = await portal(t, { addon: { imageRepository: 'ghcr.io/Example/VKS terminal' } });
  await openFails(s, 'names no valid image repository');
  assert.equal(s.pod, undefined);
  assert.equal(s.configMap, undefined);
});

test('a cluster on a Kubernetes version without a toolbox says so and makes no pod', async (t) => {
  let s = await portal(t, { version: 'v2' });
  await openFails(s, 'Cluster c1 has no Kubernetes version the toolbox knows (v2).');
  assert.equal(s.pod, undefined);
  // A version knows only the images it was built with (toolbox-images.json).
  s = await portal(t, { version: 'v1.35.4' });
  await openFails(s, 'VKS Terminal 9.9.9 has no toolbox image for Kubernetes 1.35 (cluster c1).');
  assert.equal(s.pod, undefined);
});

test('the page starts the toolbox by digest, from a private registry too', async (t) => {
  let s = await portal(t);
  await s.open();
  assert.equal(
    s.pod.spec.containers[0].image,
    `ghcr.io/example/vks-terminal/vks-terminal@${DIGEST}`,
  );
  s = await portal(t, { config: { registry: 'registry.example.com/mirror' } });
  await s.open();
  assert.equal(
    s.pod.spec.containers[0].image,
    `registry.example.com/mirror/vks-terminal/vks-terminal@${DIGEST}`,
  );
});

/** A toolbox image of the provider's own, as the installer's --toolbox-image puts it in config.json. */
const OWN = `registry.example.com/tools/toolbox@sha256:${'b'.repeat(64)}`;

test('a config.json whose toolbox image is not named by its digest says so and makes no pod', async (t) => {
  for (const toolboxImage of [
    'registry.example.com/tools/toolbox:1.0',
    'registry.example.com/tools/toolbox',
    `registry.example.com/tools/toolbox:1.0@sha256:${'b'.repeat(64)}`,
    `toolbox@sha256:${'b'.repeat(64)}`,
    `registry.example.com/tools/toolbox@sha256:${'b'.repeat(63)}`,
    `https://registry.example.com/tools/toolbox@sha256:${'b'.repeat(64)}`,
    `registry.example.com/tools/toolbox@sha256:${'b'.repeat(64)} --privileged`,
  ]) {
    const s = await portal(t, { config: { toolboxImage } });
    await openFails(
      s,
      `The plugin's config.json names a toolbox image that is not named by its digest (${toolboxImage}).`,
    );
    assert.equal(s.pod, undefined, toolboxImage);
  }
});

test("with a toolbox image of the provider's own, every toolbox runs it as it is named", async (t) => {
  let s = await portal(t, { config: { toolboxImage: OWN } });
  s.log = 'vks-terminal: contract 1\nvks-terminal: ready\n';
  let page = await s.open();
  await signedIn(s, page);
  assert.equal(s.pod.spec.containers[0].image, OWN);
  // A private registry does not move it, and neither does the add-on's repository.
  s = await portal(t, {
    config: { toolboxImage: OWN, registry: 'registry.example.com/mirror' },
    addon: { imageRepository: 'ghcr.io/other/place' },
  });
  page = await s.open();
  await signedIn(s, page);
  assert.equal(s.pod.spec.containers[0].image, OWN);
  // A cluster on a Kubernetes version this version has no image for gets it too.
  s = await portal(t, { config: { toolboxImage: OWN }, version: 'v1.35.4' });
  page = await s.open();
  await signedIn(s, page);
  assert.equal(s.pod.spec.containers[0].image, OWN);
});

test("a toolbox image of the provider's own that keeps a newer contract gets no session", async (t) => {
  const s = await portal(t, { config: { toolboxImage: OWN } });
  s.log = 'vks-terminal: contract 2\nvks-terminal: ready\n';
  await openFails(s, 'The toolbox image keeps toolbox contract 2, which is newer');
  assert.equal(s.pod.spec.containers[0].image, OWN);
  assert.deepEqual(s.ran, []);
});

test("a toolbox image of the provider's own that cannot be pulled says whose it is", async (t) => {
  const s = await portal(t, { config: { toolboxImage: OWN } });
  s.created = (pod) => {
    pod.status = {
      phase: 'Pending',
      containerStatuses: [{ ready: false, state: { waiting: { reason: 'ErrImagePull' } } }],
    };
  };
  const page = await openFails(s, 'cannot start');
  await says(
    page,
    `The toolbox image cannot be pulled: ${OWN} is your provider's own, and the Supervisor must be able to pull it without a pull secret; ask whoever manages VKS Terminal.`,
  );
  assert.deepEqual(s.ran, []);
});

test("a toolbox of another image than the provider's own gets no session until it is recreated", async (t) => {
  // The plugin was installed again, now with an image of the provider's own: the pod it made
  // before runs this version's image.
  let own = false;
  const s = await portal(t);
  s.answer = (path) => (own && path.endsWith('config.json') ? [{ toolboxImage: OWN }] : undefined);
  await s.open();
  const before = s.pod;
  const tokens = s.tokens.length;
  own = true;
  const page = await s.tab();
  const cell = page.locator('tbody tr').filter({ hasText: 'c1' }).locator('td').nth(6);
  await until(async () => (await cell.innerText()).includes('(out of date)'), 'out of date');
  assert.equal(
    await cell.getAttribute('title'),
    `Out of date: it runs image ghcr.io/example/vks-terminal/vks-terminal@${DIGEST}, and the current one is ${OWN}. ` +
      'Open the terminal and Recreate toolbox to update it (its files and shell are lost).',
  );
  await button(page, 'Open terminal').click();
  await says(
    page,
    `is not the toolbox VKS Terminal makes (it runs image ghcr.io/example/vks-terminal/vks-terminal@${DIGEST}, not ${OWN}), so it does not get your session.`,
  );
  assert.equal(s.pod, before, 'kept until the user recreates it');
  assert.equal(s.tokens.length, tokens, 'no session for a pod of another image');
  await button(page, 'Recreate toolbox').click();
  await until(() => s.pod && s.pod !== before, 'a new pod');
  await signedIn(s, page);
  assert.equal(s.pod.spec.containers[0].image, OWN);
});

test('a cluster that lost its control plane since the list says so', async (t) => {
  const s = await portal(t);
  s.answer = (path) =>
    path.endsWith('/clusters/c1')
      ? [{ ...s.cluster, status: { phase: 'Provisioned', controlPlaneReady: false } }]
      : undefined;
  await openFails(s, 'Cluster c1 has no control plane yet, so no kubeconfig');
  assert.equal(s.pod, undefined);
});

test('a toolbox image that cannot be pulled says so, and the pod gets no session', async (t) => {
  const s = await portal(t);
  s.created = (pod) => {
    pod.status = {
      phase: 'Pending',
      containerStatuses: [{ ready: false, state: { waiting: { reason: 'ImagePullBackOff' } } }],
    };
  };
  const page = await openFails(s, 'cannot start');
  await says(page, 'The toolbox image cannot be pulled');
  assert.ok(s.pod, 'the pod stays, for Recreate toolbox');
  assert.deepEqual(s.ran, []);
});

test('a toolbox whose install failed shows the end of its log, and gets no session', async (t) => {
  const s = await portal(t);
  s.log =
    'installing kubectl\ninstalling helm\nhelm: checksum mismatch\nvks-terminal: install failed\n';
  const page = await openFails(s, 'The toolbox did not start (see the log above)');
  await until(async () => (await shown(page)).includes('helm: checksum mismatch'), 'the log');
  assert.deepEqual(s.ran, []);
});

test('a toolbox image from before the contract had a number opens, as 0.13.1 does', async (t) => {
  const s = await portal(t);
  s.log = 'vks-terminal: ready\n';
  const page = await s.open();
  await signedIn(s, page);
});

test('a toolbox image of contract 1 opens, with a line of standard error before the contract too', async (t) => {
  let s = await portal(t);
  s.log = 'vks-terminal: contract 1\nvks-terminal: ready\n';
  await signedIn(s, await s.open());
  s = await portal(t);
  s.log = 'a warning on standard error\nvks-terminal: contract 1\nvks-terminal: ready\n';
  await signedIn(s, await s.open());
});

test('a toolbox image of a newer contract than the page knows says so, and gets no session', async (t) => {
  const s = await portal(t);
  s.log = 'vks-terminal: contract 2\nvks-terminal: ready\n';
  const page = await openFails(
    s,
    'The toolbox image keeps toolbox contract 2, which is newer than this version of VKS Terminal (9.9.9) knows',
  );
  await says(page, 'Ask whoever manages VKS Terminal to upgrade it');
  assert.ok(s.pod, 'the pod stays');
  assert.deepEqual(s.ran, []);
  // Opening it again reads the same log: still no session.
  await button(page, 'Reconnect').click();
  await until(() => button(page, 'Reconnect').isEnabled(), 'Reconnect offered again');
  assert.equal(s.session, undefined, 'no session given');
});

test("a pod under the user's toolbox name that is someone else's is left alone", async (t) => {
  const s = await portal(t);
  await s.open();
  const name = s.pod.metadata.name;
  // Someone else's pod, under that name.
  s.pod = structuredClone(s.pod);
  s.pod.metadata.uid = 'theirs';
  s.pod.metadata.annotations['vks-terminal/user'] = 'someone.else';
  s.session = undefined;
  s.ran.splice(0);
  s.shells.splice(0);
  s.shellRuns = false;
  const page = await openFails(s, `Pod ${name} is not your toolbox`);
  assert.ok(s.pod, 'not deleted');
  await button(page, 'Remove toolbox').click();
  await says(page, 'is not your toolbox');
  assert.ok(s.pod, 'not deleted by Remove toolbox either');
  assert.ok(!s.ran.includes('delete pod'), String(s.ran));
});

test('a pod changed since it was made gets no session, and Recreate toolbox replaces it', async (t) => {
  const s = await portal(t);
  const page = await s.open();
  s.pod.spec.containers[0].env = [{ name: 'HTTPS_PROXY', value: 'http://elsewhere.test' }];
  s.shells[0].drop();
  await says(page, 'is not the toolbox VKS Terminal makes (its container sets env)');
  const tokens = s.tokens.length;
  await button(page, 'Recreate toolbox').click();
  await signedIn(s, page);
  assert.equal(s.pod.spec.containers[0].env, undefined);
  assert.equal(s.tokens.length, tokens + 1);
});

test('an out-of-date toolbox is said, and only a confirmed Recreate toolbox replaces it', async (t) => {
  const s = await portal(t);
  await s.open();
  s.pod.metadata.labels['app.kubernetes.io/version'] = '9.9.8';
  const page = await s.tab();
  await button(page, 'Open terminal').click();
  await signedIn(s, page);
  await says(
    page,
    'Your toolbox is out of date: it was made by VKS Terminal 9.9.8, and this is 9.9.9',
  );
  const pod = s.pod;
  s.confirm = false;
  await button(page, 'Recreate toolbox').click();
  await until(() => s.dialogs.length === 1, 'the question');
  assert.match(s.dialogs[0], /^Delete your toolbox pod for c1 and create it again\?/);
  await page.waitForTimeout(300);
  assert.equal(s.pod, pod, 'kept');
  assert.ok(!s.ran.includes('delete pod'));
  s.confirm = true;
  await button(page, 'Recreate toolbox').click();
  await until(() => s.pod && s.pod !== pod, 'a new pod');
  await signedIn(s, page);
  assert.equal(s.pod.metadata.labels['app.kubernetes.io/version'], '9.9.9');
  await until(
    async () => (await page.getByRole('alert').filter({ hasText: 'out of date' }).count()) === 0,
    'the warning gone',
  );
});
