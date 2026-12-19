// The environment settings the provider adds when installing the plugin: the installer puts them
// in the plugin's own files, as assets/config.json.

// The address the plugin's files are served from (webpack sets it from remoteEntry.js).
declare const __webpack_public_path__: string;

/** Environment settings the provider adds when installing the plugin (assets/config.json). */
export interface PluginSettings {
  vcfaUrl: string;
  ca: string;
  /**
   * A private registry that holds a copy of the release (the installer's --registry), such as
   * registry.example.com or registry.example.com/mirror; empty to pull from where the add-on says.
   */
  registry: string;
  /**
   * The image every toolbox pod runs in place of this version's own (the installer's
   * --toolbox-image), named by its digest, such as registry.example.com/tools/toolbox@sha256:...;
   * empty for this version's images.
   */
  toolboxImage: string;
}

/** What of the settings says which image a toolbox pod runs. */
export type ImageSettings = Pick<PluginSettings, 'registry' | 'toolboxImage'>;

/** A registry host, an optional port, and an optional path, as the installer checks it. */
const REGISTRY = /^[a-z0-9]([-a-z0-9.]*[a-z0-9])?(:[0-9]+)?(\/[a-z0-9]+([._-][a-z0-9]+)*)*$/;
/**
 * An image named by its digest and by no tag, as the installer checks it: the page gives a pod of
 * this image the user's session, so what names it must not be something a push can move.
 */
const IMAGE =
  /^[a-z0-9]([-a-z0-9.]*[a-z0-9])?(:[0-9]+)?(\/[a-z0-9]+([._-][a-z0-9]+)*)+@sha256:[0-9a-f]{64}$/;

/**
 * The plugin's settings. Without assets/config.json, or without a VCF Automation address for pods
 * in it, pods use the address of the portal the page was opened from.
 */
export async function readSettings(): Promise<PluginSettings> {
  const base =
    typeof __webpack_public_path__ === 'string' && __webpack_public_path__
      ? __webpack_public_path__
      : './';
  const res = await fetch(`${base}assets/config.json`, {
    credentials: 'same-origin',
    cache: 'no-cache',
  });
  if (res.status !== 404 && !res.ok) {
    throw new Error(`Could not read the plugin's config.json (HTTP ${res.status}).`);
  }
  const c: Partial<PluginSettings> = res.status === 404 ? {} : await res.json();
  const registry = c.registry || '';
  if (registry && !REGISTRY.test(registry)) {
    throw new Error(`The plugin's config.json names an unexpected registry (${registry}).`);
  }
  const toolboxImage = c.toolboxImage || '';
  if (toolboxImage && (typeof toolboxImage !== 'string' || !IMAGE.test(toolboxImage))) {
    throw new Error(
      `The plugin's config.json names a toolbox image that is not named by its digest (${toolboxImage}).`,
    );
  }
  return {
    vcfaUrl: (c.vcfaUrl || location.origin).replace(/\/+$/, ''),
    ca: c.ca || '',
    registry,
    toolboxImage,
  };
}
