// The environment settings the provider adds when installing the plugin: install-plugin puts them
// in the plugin's own files, as assets/config.json.

// The address the plugin's files are served from (webpack sets it from remoteEntry.js).
declare const __webpack_public_path__: string;

/** Environment settings the provider adds when installing the plugin (assets/config.json). */
export interface PluginSettings {
  vcfaUrl: string;
  ca: string;
  /**
   * A private registry that holds a copy of the release (install-plugin --registry), such as
   * registry.example.com or registry.example.com/mirror; empty to pull from where the add-on says.
   */
  registry: string;
}

/** A registry host, an optional port, and an optional path, as install-plugin checks it. */
const REGISTRY = /^[a-z0-9]([-a-z0-9.]*[a-z0-9])?(:[0-9]+)?(\/[a-z0-9]+([._-][a-z0-9]+)*)*$/;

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
  return {
    vcfaUrl: (c.vcfaUrl || location.origin).replace(/\/+$/, ''),
    ca: c.ca || '',
    registry,
  };
}
