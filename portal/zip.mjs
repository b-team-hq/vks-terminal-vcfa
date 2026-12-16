// zip.mjs: after `ng build` (npm run build), makes dist/vks-terminal-<version>.zip, the plugin as
// VCF Automation takes it: what the build wrote to dist/vks-terminal except the unused index page,
// and the repository's LICENSE and NOTICE. The zip holds no environment settings: the installer adds them
// (assets/config.json), and the toolbox image comes from each cluster's vks-terminal add-on.
import { existsSync, readFileSync, rmSync, statSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import AdmZip from 'adm-zip';

const here = (p) => fileURLToPath(new URL(p, import.meta.url));
const json = (p) => JSON.parse(readFileSync(here(p), 'utf8'));
const fail = (message) => {
  console.error(`zip.mjs: ${message}`);
  process.exit(1);
};

// VKS Terminal's version (../VERSION): the plugin's, and the tag of the toolbox images it asks for.
const version = readFileSync(here('../VERSION'), 'utf8').trim();
for (const p of ['package.json', 'package-lock.json', 'public/manifest.json']) {
  if (json(p).version !== version) {
    fail(`${p} does not have VKS Terminal's version, ${version} (../VERSION)`);
  }
}
const out = here('dist/vks-terminal/');
if (!existsSync(`${out}remoteEntry.js`) || !existsSync(`${out}manifest.json`)) {
  fail('the build made no remoteEntry.js or manifest.json');
}

const file = here(`dist/vks-terminal-${version}.zip`);
const zip = new AdmZip();
zip.addLocalFolder(out, '', (name) => name !== 'index.html');
zip.addLocalFile(here('../LICENSE'));
zip.addLocalFile(here('../NOTICE'));
rmSync(file, { force: true });
zip.writeZip(file);
console.log(`Built ${file} (${statSync(file).size} bytes)`);
