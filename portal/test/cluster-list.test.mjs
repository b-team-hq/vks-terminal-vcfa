// Tests of the cluster list's vks-terminal add-on cell in a real browser, with a made-up portal and
// VCF Automation: what it says when the user may read the cluster's ClusterAddon, may not (403),
// or the read fails. Nothing leaves the browser.
import { build } from 'esbuild';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { after, before, test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { DIGEST, launch } from './portal.mjs';

const ORIGIN = 'https://vcfa.test';
const EP = '/proxy/k8s/namespaces/ns1';
const CLUSTER_ADDON = `${EP}/apis/addons.kubernetes.vmware.com/v1alpha1/namespaces/ns1/clusteraddons/c1-vks-terminal`;
const here = (p) => fileURLToPath(new URL(p, import.meta.url));
// Its own output folder, so that it can compile while page.test.mjs does.
const out = '../dist/test-cluster-list/test';
let browser;
let app;

before(async () => {
  execFileSync(
    process.execPath,
    [
      here('../node_modules/@angular/compiler-cli/bundles/src/bin/ngc.js'),
      '-p',
      here('tsconfig.cluster-list.json'),
    ],
    { stdio: 'inherit' },
  );
  const bundle = await build({
    entryPoints: [here(`${out}/page.js`)],
    bundle: true,
    write: false,
    format: 'iife',
    logLevel: 'error',
    alias: { '@vcfa/container-hooks': here(`${out}/hooks.js`) },
    define: {
      VKS_TERMINAL_VERSION: '"9.9.9"',
      VKS_TERMINAL_TOOLBOX_DIGESTS: JSON.stringify({ 1.36: DIGEST }),
      __webpack_public_path__: '"/"',
    },
  });
  app = bundle.outputFiles[0].text;
  browser = await launch();
});
after(() => browser?.close());

/**
 * The page, with one cluster, c1. CLUSTER_ADDON answers the ClusterAddon's read: an object, or
 * {status, body}. Without SETTINGS the add-on's ConfigMap is not there; CONFIG is the plugin's
 * config.json (null: it cannot be read). Returns the add-on cell and the requests made.
 */
async function addonCell(
  t,
  { clusterAddon, settings = true, config = { registry: 'registry.example.com/mirror' } } = {},
) {
  const context = await browser.newContext();
  t.after(() => context.close());
  const requests = [];
  const cluster = {
    metadata: { name: 'c1', uid: 'u1' },
    spec: { topology: { version: 'v1.36.1' } },
    status: { phase: 'Provisioned', controlPlaneReady: true },
  };
  await context.route('**/*', async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    requests.push({ path, authorization: request.headers()['authorization'] });
    const reply = (json, status = 200) => route.fulfill({ json, status });
    if (path === '/') {
      const body =
        '<!doctype html><vks-terminal-home></vks-terminal-home><script src="/app.js"></script>';
      return route.fulfill({ contentType: 'text/html', body });
    }
    if (path === '/app.js') {
      return route.fulfill({ contentType: 'text/javascript', body: app });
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
    if (path === CLUSTER_ADDON) {
      if (clusterAddon === undefined) {
        return reply({ message: 'clusteraddons "c1-vks-terminal" not found' }, 404);
      }
      return clusterAddon.status && clusterAddon.body
        ? reply(clusterAddon.body, clusterAddon.status)
        : reply(clusterAddon);
    }
    if (path.endsWith('/configmaps/c1-vks-terminal')) {
      return settings
        ? reply({
            data: {
              imageRepository: 'ghcr.io/example/vks-terminal/vks-terminal',
              addonVersion: '9.9.9',
            },
          })
        : reply({}, 404);
    }
    if (path.endsWith('/pods')) {
      return reply({ items: [] });
    }
    return reply({}, 404);
  });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on('pageerror', (e) => errors.push(e));
  t.after(() => assert.deepEqual(errors, []));
  await page.goto(`${ORIGIN}/`, { timeout: 30_000 });
  await page.getByRole('cell', { name: 'c1', exact: true }).waitFor();
  const cell = page.locator('tbody tr').filter({ hasText: 'c1' }).locator('td').nth(5);
  return {
    text: (await cell.innerText()).trim(),
    title: (await cell.getAttribute('title')) ?? '',
    requests,
  };
}

const IMAGE = `Toolbox image: registry.example.com/mirror/vks-terminal/vks-terminal@${DIGEST}`;
const RELEASE = { name: 'vks-terminal.example.com.9.9.9', namespace: 'vmware-system-vks-public' };
const withReady = (ready, ...others) => ({
  metadata: { name: 'c1-vks-terminal' },
  status: { conditions: [{ type: 'Ready', ...ready }, ...others], releaseRef: RELEASE },
});

test('allowed, Ready: installed, with the version, the image and the release', async (t) => {
  const c = await addonCell(t, { clusterAddon: withReady({ status: 'True', reason: 'Ready' }) });
  assert.equal(c.text, 'installed (9.9.9)');
  assert.equal(c.title, `${IMAGE}\nRelease vks-terminal.example.com.9.9.9`);
  // Read as the user, through the vSphere Namespace's Kubernetes API.
  const read = c.requests.find((r) => r.path === CLUSTER_ADDON);
  assert.match(read?.authorization ?? '', /^Bearer x\./);
});

test('allowed, not Ready yet: installing, with what the condition says', async (t) => {
  const c = await addonCell(t, {
    clusterAddon: withReady({
      status: 'False',
      reason: 'Reconciling',
      message: 'Waiting for the package to reconcile',
    }),
  });
  assert.equal(c.text, 'installing');
  assert.equal(
    c.title,
    `Waiting for the package to reconcile\nRelease vks-terminal.example.com.9.9.9\n${IMAGE}`,
  );
});

test('allowed, Ready not reported yet: installing', async (t) => {
  const c = await addonCell(t, { clusterAddon: { metadata: { name: 'c1-vks-terminal' } } });
  assert.equal(c.text, 'installing');
  assert.match(c.title, /^VKS is installing the add-on on the cluster\./);
});

test('allowed, Ready False with a failure: failed, with the message', async (t) => {
  const c = await addonCell(t, {
    clusterAddon: withReady({
      status: 'False',
      reason: 'ReconcileFailed',
      message: 'image pull failed: not found',
    }),
  });
  assert.equal(c.text, 'failed');
  assert.match(c.title, /^image pull failed: not found\n/);
});

test('allowed, two AddonInstalls conflict: failed', async (t) => {
  const c = await addonCell(t, {
    clusterAddon: withReady(
      { status: 'False', reason: 'NotReady', message: 'two managers' },
      { type: 'AddonInstallConflict', status: 'True' },
    ),
  });
  assert.equal(c.text, 'failed');
});

test('allowed, still installing before the settings are made: installing', async (t) => {
  const c = await addonCell(t, {
    settings: false,
    clusterAddon: withReady({ status: 'False', reason: 'Reconciling' }),
  });
  assert.equal(c.text, 'installing');
  assert.equal(c.title, 'Reconciling\nRelease vks-terminal.example.com.9.9.9');
});

test('403: falls back to configured, without an error', async (t) => {
  const c = await addonCell(t, {
    clusterAddon: { status: 403, body: { message: 'clusteraddons is forbidden' } },
  });
  assert.equal(c.text, 'configured (9.9.9)');
  assert.ok(c.title.startsWith(`${IMAGE}\n`), c.title);
  assert.doesNotMatch(c.title, /forbidden|403/);
});

test('403 and no settings: not installed', async (t) => {
  const c = await addonCell(t, {
    settings: false,
    clusterAddon: { status: 403, body: { message: 'clusteraddons is forbidden' } },
  });
  assert.equal(c.text, 'not installed');
});

test('no ClusterAddon (404): configured if the settings are there', async (t) => {
  const c = await addonCell(t, {});
  assert.equal(c.text, 'configured (9.9.9)');
});

test('another error: unknown, with the reason', async (t) => {
  const c = await addonCell(t, {
    clusterAddon: { status: 500, body: { message: 'etcdserver: request timed out' } },
  });
  assert.equal(c.text, 'unknown');
  assert.match(
    c.title,
    /^Could not read ClusterAddon c1-vks-terminal: GET .*clusteraddons\/c1-vks-terminal: HTTP 500 etcdserver: request timed out\n/,
  );
});

test("the plugin's settings cannot be read: the image is unknown", async (t) => {
  const c = await addonCell(t, {
    config: null,
    clusterAddon: withReady({ status: 'True' }),
  });
  assert.equal(c.text, 'installed (9.9.9)');
  assert.match(c.title, /^Toolbox image unknown: the plugin's settings could not be read\./);
});

test("a toolbox image of the provider's own is shown as that", async (t) => {
  const own = `registry.example.com/tools/toolbox@sha256:${'b'.repeat(64)}`;
  const c = await addonCell(t, {
    config: { toolboxImage: own, registry: 'registry.example.com/mirror' },
    clusterAddon: withReady({ status: 'True' }),
  });
  assert.ok(
    c.title.startsWith(`Toolbox image: ${own} (your provider's own, not VKS Terminal's)\n`),
    c.title,
  );
});

test('without a private registry, the image is where the add-on says', async (t) => {
  const c = await addonCell(t, { config: {}, clusterAddon: withReady({ status: 'True' }) });
  assert.ok(
    c.title.startsWith(`Toolbox image: ghcr.io/example/vks-terminal/vks-terminal@${DIGEST}\n`),
    c.title,
  );
});
