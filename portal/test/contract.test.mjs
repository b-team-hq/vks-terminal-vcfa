// Tests of how the page reads the toolbox contract a pod's log names, and what it says of one it
// does not know (src/app/toolbox-objects.ts), without a browser: the functions alone, built as the
// page is. open.test.mjs has what the page then does.
import { build } from 'esbuild';
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

const built = await build({
  entryPoints: [fileURLToPath(new URL('../src/app/toolbox-objects.ts', import.meta.url))],
  bundle: true,
  write: false,
  format: 'esm',
  logLevel: 'error',
  define: { VKS_TERMINAL_VERSION: '"9.9.9"', VKS_TERMINAL_TOOLBOX_DIGESTS: '{}' },
});
const source = Buffer.from(built.outputFiles[0].text).toString('base64');
const { NEWEST_CONTRACT, OLDEST_CONTRACT, contractMismatch, toolboxContract } = await import(
  `data:text/javascript;base64,${source}`
);

test('the contract is the number of the first contract line, wherever it is in the log', () => {
  assert.equal(toolboxContract(['vks-terminal: contract 1', 'vks-terminal: ready']), 1);
  assert.equal(
    toolboxContract(['a warning', 'vks-terminal: contract 12', 'vks-terminal: ready']),
    12,
  );
  assert.equal(toolboxContract(['vks-terminal: contract 2', 'vks-terminal: contract 1']), 2);
});

test('a log without a contract line is of an image from before the contract had a number', () => {
  assert.equal(toolboxContract(['vks-terminal: ready']), 0);
  assert.equal(toolboxContract([]), 0);
  for (const line of [
    'vks-terminal: contract',
    'vks-terminal: contract 0',
    'vks-terminal: contract 01',
    'vks-terminal: contract 1 ',
    ' vks-terminal: contract 1',
    'vks-terminal: contract 1.5',
    'vks-terminal: contract one',
    'echo vks-terminal: contract 1',
  ]) {
    assert.equal(toolboxContract([line, 'vks-terminal: ready']), 0, line);
  }
});

test('this page runs the images from before the contract had a number, and contract 1', () => {
  assert.equal(OLDEST_CONTRACT, 0);
  assert.equal(NEWEST_CONTRACT, 1);
  assert.equal(contractMismatch(0), '');
  assert.equal(contractMismatch(1), '');
});

test('a newer contract than the page knows is said, with what the page runs', () => {
  assert.equal(
    contractMismatch(2),
    'The toolbox image keeps toolbox contract 2, which is newer than this version of VKS Terminal ' +
      '(9.9.9) knows: it runs toolboxes of contracts up to 1. Ask whoever manages VKS Terminal to ' +
      'upgrade it, or to use a toolbox image made for this version.',
  );
  assert.match(contractMismatch(4, 2, 3), /it runs toolboxes of contracts 2 to 3\./);
  assert.match(contractMismatch(3, 2, 2), /it runs toolboxes of contract 2\./);
});

test('an older contract than the page still runs is said, once the page drops one', () => {
  assert.equal(
    contractMismatch(0, 1, 2),
    'The toolbox image is from before toolbox contracts, which is too old for this version of VKS ' +
      'Terminal (9.9.9): it runs toolboxes of contracts 1 to 2. Ask whoever manages VKS Terminal ' +
      'to use a toolbox image made for this version.',
  );
  assert.match(
    contractMismatch(1, 2, 3),
    /^The toolbox image keeps toolbox contract 1, which is too old/,
  );
  assert.equal(contractMismatch(2, 2, 3), '');
  assert.equal(contractMismatch(3, 2, 3), '');
});
