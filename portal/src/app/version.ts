// VKS Terminal's version (../VERSION, which package.json carries), set by webpack.config.js when the
// plugin is built. The toolbox images this plugin asks for carry the same version in their tag.
declare const VKS_TERMINAL_VERSION: string;
// The digests of those toolbox images, by Kubernetes minor version, set by webpack.config.js from
// TOOLBOX_DIGESTS when a release is built; empty in a development build.
declare const VKS_TERMINAL_TOOLBOX_DIGESTS: Record<string, string>;

export const VERSION: string = VKS_TERMINAL_VERSION;
export const TOOLBOX_DIGESTS: Readonly<Record<string, string>> = VKS_TERMINAL_TOOLBOX_DIGESTS;
