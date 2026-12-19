// VKS Terminal's version (../VERSION, which package.json carries), set by webpack.config.js when the
// plugin is built.
declare const VKS_TERMINAL_VERSION: string;
// The digests of the toolbox images this version starts, by Kubernetes minor version, set by
// webpack.config.js from ../toolbox-images.json. vks-terminal-toolbox builds the images, under a
// version of its own.
declare const VKS_TERMINAL_TOOLBOX_DIGESTS: Record<string, string>;

export const VERSION: string = VKS_TERMINAL_VERSION;
export const TOOLBOX_DIGESTS: Readonly<Record<string, string>> = VKS_TERMINAL_TOOLBOX_DIGESTS;
