# VKS Terminal portal plugin

The **VKS Terminal** page in the VCF Automation tenant portal. It lists the user's VKS clusters,
creates the user's toolbox pod as that user, and opens a shell in the browser. A provider
administrator installs it; [../docs/architecture.md](../docs/architecture.md) explains how it
works.

## Before you start

| You need | For |
| --- | --- |
| VCF Automation 9.1.1 or later (tested on 9.1.2, in an All Apps organization) | The plugin: Angular 21, manifest version 7.0.0 |
| VKS clusters with the vks-terminal add-on ([../addon](../addon/README.md)), in vSphere Namespaces with a default pod network | A terminal: a cluster without the add-on gets none |
| Users who may create pods and ConfigMaps, exec into pods and read Secrets in their vSphere Namespace | The toolbox pod. These rights are the user's own; the plugin adds none |
| A provider administrator's API token; curl, jq, openssl, unzip and zip | Installing |
| Node.js 22.14 or later and npm | Building |

## Install the plugin

Use `install-plugin` from a [GitHub release](https://github.com/b-team-hq/vks-terminal-vcfa/releases):
it downloads that release's zip and checks it against the release's `SHA256SUMS`. Or give it a
zip, such as [one you built](#build-the-plugin).

1. As a provider administrator:

   ```bash
   curl -fsSL https://github.com/b-team-hq/vks-terminal-vcfa/releases/latest/download/install-plugin | bash
   ```

   or from Windows, in PowerShell 5.1 or 7:

   ```powershell
   irm https://github.com/b-team-hq/vks-terminal-vcfa/releases/latest/download/install-plugin.ps1 | iex
   ```

   Or download `install-plugin` first, read it, and run `bash install-plugin`. It asks for VCF
   Automation's address, your provider API token and the organizations to publish to (Enter for
   every one), and before it changes anything. Options answer in advance, after `bash -s --` when
   piped:
   - `--vcfa https://vcfa.example.com` for the address, and `VCFA_PROVIDER_TOKEN` for the token.
   - `--org my-org` (repeatable) or `--all-orgs` for the organizations.
   - `--ca my-ca.pem` to give the CA that VCF Automation's certificate is signed by. Without it,
     the script shows the root CA that VCF Automation sends, with its SHA-256 fingerprint, and
     asks: check the fingerprint against the CA your browser shows for VCF Automation. The script
     trusts the CA, and toolbox pods install it.
   - `--yes` to answer yes to the other questions. A run outside a terminal needs `--ca` and
     `--yes`.
   - `--pod-vcfa URL` if toolbox pods reach VCF Automation at another address than browsers do.
   - A zip, as the last argument, to install that instead of the release's.
2. Reload the tenant portal. **VKS Terminal** is at the top of Build & Deploy > Services.

The script adds these settings to the plugin (`assets/config.json`), uploads it through VCF
Automation's provider API (`/cloudapi/extensions/ui`), and replaces an installed VKS Terminal.
`bash install-plugin --help` lists every option. The copy in this folder installs the version in
[`../VERSION`](../VERSION) from its GitHub release, or the zip you give it.
[`install-plugin.ps1`](install-plugin.ps1) is the same in PowerShell, with the options spelled
`-Vcfa`, `-Org`, `-AllOrgs`, `-Ca`, `-Yes`, `-PodVcfa`, `-Remove` and `-Help`. Downloaded with
`irm`, it takes them this way:

```powershell
& ([scriptblock]::Create((irm https://github.com/b-team-hq/vks-terminal-vcfa/releases/latest/download/install-plugin.ps1))) -Org my-org
```

## Change its settings

1. Run `install-plugin` again with the new settings.
2. Users click **Recreate toolbox**: a pod reads the settings only when it is created.

The toolbox image is not a plugin setting: it comes from each cluster's add-on.

## Remove the plugin

```bash
bash install-plugin --remove
```

or, in PowerShell, `install-plugin.ps1 -Remove`.

## Build the plugin

```bash
npm ci          # once, and whenever package-lock.json changes
npm run build   # makes dist/vks-terminal-<version>.zip
```

`npm ci` installs the versions pinned in `package-lock.json`, without running their install
scripts. The build zips the plugin with the repository's `LICENSE` and `NOTICE`, and stops if
`package.json`, `package-lock.json` or `public/manifest.json` do not say VKS Terminal's version
([../VERSION](../VERSION)). The zip holds no environment settings, so one build serves every VCF
environment.

## Change the code

1. Change the code in `src/` ([Files](#files) says what is where).
2. Format it, then build:

   ```bash
   npm run format   # Prettier, 100 characters a line; inline templates stay as written
   npm run build
   npm test         # the page in Google Chrome ($CHROME for another Chromium), against a made-up pod
   TRACE_DIR=/tmp/traces npm test   # also keeps a Playwright trace and screenshots of each test that fails
   ```

3. [Install](#install-the-plugin) the zip on a test VCF Automation and try it.
4. Open a pull request. CI checks the formatting, builds the zip and runs the tests.

## Troubleshooting

| What you see | Why | What to do |
| --- | --- | --- |
| The terminal fails with HTTP 404 after you signed in to the provider portal or another organization | The terminal is authenticated by the `vcloud_jwt` cookie, and every sign-in on the same VCF Automation address replaces it | Sign in to this organization again. Use a separate browser profile for the provider portal. |
| After a reload on this page, Build & Deploy > Services shows only the vSphere Namespace selector and Overview | The portal lists a vSphere Namespace's services only after one of its own pages has loaded them (VCF Automation 9.1.2); a plugin cannot | Open Overview, or choose a vSphere Namespace in the selector |
| The toolbox image cannot be pulled | The add-on's repository has no image for the cluster's Kubernetes minor version and this plugin's version | Publish that release's images to the repository the add-on names, or install the plugin of the version the images have |
| A warning under the bar that the pod refused the session token | The toolbox could not save it; a toolbox from an earlier VKS Terminal version may not take it | **Recreate toolbox** |

## Files

| File | What it does |
| --- | --- |
| `.npmrc` | Refuses a Node.js older than 22.14, and install scripts |
| `.prettierrc.json` | The formatting `npm run format` applies |
| `install-plugin`, `install-plugin.ps1` | Installs, publishes or removes the plugin, from bash or from PowerShell |
| `public/assets/terminal.svg` | The menu icon, Clarity's `terminal` |
| `public/manifest.json` | The plugin's manifest (extension point `navigation:primary`) |
| `src/app/cluster-list.component.ts` | The cluster list |
| `src/app/home.component.ts`, `shell.component.ts` | The page's frame, holding the cluster list or the terminal |
| `src/app/kubernetes-objects.ts` | The parts of the Kubernetes objects the page reads |
| `src/app/plugin-settings.ts` | The settings `install-plugin` adds (`assets/config.json`) |
| `src/app/pod-commands.ts` | The commands the page runs in the pod: the user's shell (`vks-terminal-shell`, or the script for toolboxes without it), and `vks-terminal-auth`'s `token`, `forget` and `release` |
| `src/app/pod-exec.ts` | The exec websocket protocol: a shell in a terminal, a command without one, or an upload to `vks-terminal-files put` |
| `src/app/session-token.ts` | Passes the user's session token to the pod, and has the pod forget it |
| `src/app/terminal-view.component.ts`, `.css` | The terminal (xterm.js), its buttons, reconnecting and resizing |
| `src/app/toolbox-objects.ts` | What a toolbox pod is: its name, image, labels, pod and ConfigMap objects, and its state |
| `src/app/toolbox-pod.ts` | The user's toolbox pod: created, waited for, replaced, removed |
| `src/app/vcfa.ts` | The API calls, as the signed-in user |
| `src/app/version.ts` | The plugin's version, which the image tag carries |
| `src/main.ts`, `src/index.html` | Unused, but Angular's builder needs them |
| `src/plugin.ts` | What the portal loads (`"exposes": "Navigation"`): the page's component and its route |
| `test/` | Tests of the page in Chrome: a made-up portal, VCF Automation and toolbox pod |
| `webpack.config.js` | Module federation: what the plugin shares with the portal |
| `zip.mjs` | Makes the zip after `ng build`, and checks the versions |
