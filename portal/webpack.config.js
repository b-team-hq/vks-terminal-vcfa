// Module federation: the portal loads ./Navigation from remoteEntry.js. Angular and rxjs are
// shared with the portal, which supplies its own copies (as Broadcom's plugins do: any version,
// singleton). @vcfa/container-hooks (Broadcom's plugin API, under a Broadcom licence) is always the
// portal's copy: import: false keeps it out of the plugin's files altogether, so the zip carries no
// Broadcom code. Everything else, such as xterm.js, is bundled. The plugin's version, from
// package.json, is VKS_TERMINAL_VERSION in the code (src/app/version.ts). A release build also gets
// the digest of each toolbox image of its version, from TOOLBOX_DIGESTS: JSON such as
// {"1.36":"sha256:..."}, a Kubernetes minor version to a digest. The page then starts the image by
// that digest, never by its tag; without it (a development build) it uses the tag.
const {
  withModuleFederationPlugin,
  shareAll,
} = require('@angular-architects/module-federation/webpack');
const { DefinePlugin } = require('webpack');
const { version } = require('./package.json');

const fromPortal = ['@angular/', 'rxjs', '@vcfa/'];
const portalOnly = ['@vcfa/'];
const startsWithAny = (name, prefixes) => prefixes.some((prefix) => name.startsWith(prefix));

const shared = {};
for (const [name, config] of Object.entries(
  shareAll({ singleton: true, strictVersion: false, requiredVersion: '*' }),
)) {
  if (startsWithAny(name, fromPortal)) {
    shared[name] = startsWithAny(name, portalOnly) ? { ...config, import: false } : config;
  }
}

const config = withModuleFederationPlugin({
  name: 'vks-terminal',
  exposes: { './Navigation': './src/plugin.ts' },
  shared,
});
const toolboxDigests = JSON.parse(process.env.TOOLBOX_DIGESTS || '{}');
for (const [minor, digest] of Object.entries(toolboxDigests)) {
  if (!/^1\.[0-9]+$/.test(minor) || !/^sha256:[0-9a-f]{64}$/.test(String(digest))) {
    throw new Error(`TOOLBOX_DIGESTS: unexpected entry ${minor}: ${digest}`);
  }
}
config.plugins.push(
  new DefinePlugin({
    VKS_TERMINAL_VERSION: JSON.stringify(version),
    VKS_TERMINAL_TOOLBOX_DIGESTS: JSON.stringify(toolboxDigests),
  }),
);
module.exports = config;
