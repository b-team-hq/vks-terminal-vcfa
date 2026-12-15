// Tests of the cluster list in a real browser, with a made-up portal and VCF Automation (portal.mjs):
// what each row says when a vSphere Namespace, its clusters or its pods cannot be read or are not
// ready, and when Open terminal is off and why.
import assert from 'node:assert/strict';
import { EP, button, portal, setUp, test, until } from './portal.mjs';

setUp('test-cluster-states');

const SNS = '/cci/kubernetes/apis/infrastructure.cci.vmware.com/v1alpha2';
const PROJECTS = '/cci/kubernetes/apis/project.cci.vmware.com/v1alpha2/projects';
const row = (page, text) => page.locator('tbody tr').filter({ hasText: text });

test('a vSphere Namespace that is not ready says so, with its phase', async (t) => {
  const s = await portal(t);
  s.answer = (path) =>
    path.endsWith('/supervisornamespaces')
      ? [
          {
            items: [
              { metadata: { name: 'ns0', namespace: 'project' }, status: { phase: 'Configuring' } },
              {
                metadata: { name: 'ns1', namespace: 'project' },
                status: { namespaceEndpointURL: EP },
              },
            ],
          },
        ]
      : undefined;
  const page = await s.tab();
  await row(page, 'ns0').getByText('Not ready (Configuring)').waitFor();
  assert.ok(await button(page, 'Open terminal').isEnabled());
});

test('a vSphere Namespace with no clusters, or whose clusters cannot be listed, says so', async (t) => {
  for (const [answer, text] of [
    [[{ items: [] }], 'No VKS clusters'],
    [[{ message: 'etcd is away' }, 500], 'etcd is away'],
  ]) {
    const s = await portal(t);
    s.answer = (path) => (path.endsWith('/clusters') ? answer : undefined);
    const page = await s.tab({ wait: false });
    await row(page, 'ns1').getByText(text).waitFor();
    assert.equal(await button(page, 'Open terminal').count(), 0);
  }
});

test('without the right to list across projects, it lists each project, and says which failed', async (t) => {
  const s = await portal(t);
  s.answer = (path) => {
    if (path === `${SNS}/supervisornamespaces`) {
      return [{ message: 'forbidden' }, 403];
    }
    if (path === PROJECTS) {
      const names = ['good', 'broken', 'hidden'];
      return [{ items: names.map((name) => ({ metadata: { name } })) }];
    }
    if (path === `${SNS}/namespaces/broken/supervisornamespaces`) {
      return [{ message: 'the CCI service is down' }, 503];
    }
    if (path === `${SNS}/namespaces/hidden/supervisornamespaces`) {
      return [{ message: 'forbidden' }, 403];
    }
    if (path === `${SNS}/namespaces/good/supervisornamespaces`) {
      const ns = { name: 'ns1', namespace: 'good' };
      return [{ items: [{ metadata: ns, status: { namespaceEndpointURL: EP } }] }];
    }
    return undefined;
  };
  const page = await s.tab();
  await row(page, 'broken').getByText('Could not list its vSphere Namespaces').waitFor();
  assert.match(await row(page, 'broken').innerText(), /the CCI service is down/);
  // A project the user may not list has nothing to show them.
  assert.equal(await row(page, 'hidden').count(), 0);
  assert.equal(await page.locator('tbody tr').count(), 2);
  assert.match(await row(page, 'c1').innerText(), /^good\s+ns1\s+c1/);
});

test('when nothing can be listed it says why, and Refresh tries again', async (t) => {
  const s = await portal(t);
  let down = true;
  s.answer = (path) =>
    down && path.endsWith('/supervisornamespaces') ? [{ message: 'bad gateway' }, 502] : undefined;
  const page = await s.tab({ wait: false });
  await page.getByRole('alert').filter({ hasText: 'bad gateway' }).waitFor();
  down = false;
  await button(page, 'Refresh').click();
  await page.getByRole('cell', { name: 'c1', exact: true }).waitFor();
  assert.equal(await page.getByRole('alert').count(), 0);
});

test('toolbox pods that cannot be listed show as unknown, with why', async (t) => {
  const s = await portal(t);
  s.answer = (path, method) =>
    path.endsWith('/pods') && method === 'GET' ? [{ message: 'no pods for you' }, 500] : undefined;
  const page = await s.tab();
  const cell = row(page, 'c1').locator('td').nth(6);
  assert.equal((await cell.innerText()).trim(), 'unknown');
  assert.match(
    await cell.getAttribute('title'),
    /Could not list the toolbox pods: .*no pods for you/,
  );
  // Opening is still possible: the pods are listed again then.
  assert.ok(await button(page, 'Open terminal').isEnabled());
});

test('Open terminal is off, and says why, for a cluster without a control plane or the add-on', async (t) => {
  const open = (page) => button(page, 'Open terminal');
  const s = await portal(t);
  s.cluster.status = { phase: 'Provisioning', controlPlaneReady: false };
  let page = await s.tab();
  assert.ok(await open(page).isDisabled());
  assert.equal(await open(page).getAttribute('title'), 'The cluster has no control plane yet');
  assert.match(await row(page, 'c1').innerText(), /Provisioning/);

  const without = await portal(t);
  without.answer = (path) => (path.endsWith('/c1-vks-terminal') ? [{}, 404] : undefined);
  page = await without.tab();
  assert.ok(await open(page).isDisabled());
  assert.equal(
    await open(page).getAttribute('title'),
    'Ask whoever manages the cluster to install the vks-terminal add-on',
  );
  assert.equal((await row(page, 'c1').locator('td').nth(5).innerText()).trim(), 'not installed');
});

test('a toolbox made by another VKS Terminal version shows as out of date, and why', async (t) => {
  const s = await portal(t);
  await s.open();
  s.pod.metadata.labels['app.kubernetes.io/version'] = '9.9.8';
  const page = await s.tab();
  const cell = row(page, 'c1').locator('td').nth(6);
  await until(async () => (await cell.innerText()).includes('(out of date)'), 'out of date');
  assert.match(
    await cell.getAttribute('title'),
    /^Out of date: it was made by VKS Terminal 9\.9\.8, and this is 9\.9\.9\. Open the terminal and Recreate toolbox/,
  );
});
