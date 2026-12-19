# VKS Terminal

A terminal for VKS clusters in the VCF Automation tenant portal. A user opens **VKS Terminal**,
picks a cluster, and gets a shell with kubectl, helm, k9s and the cluster's other CLIs. The tools
act as the signed-in user, through the portal session: no API token and no administrator
kubeconfig. © Broadcom, under the Apache License 2.0 ([LICENSE](LICENSE), [NOTICE](NOTICE)).

![Opening VKS Terminal from the tenant portal, then kubectl auth whoami showing the signed-in
user, k9s, and kubectl get nodes](docs/images/vks-terminal.gif)

> **main and the releases differ.** This README describes `main`, which may be ahead of the latest
> release. The quickstart commands download the latest *release*: for its instructions, read the
> README at that release's tag ([releases](https://github.com/b-team-hq/vks-terminal-vcfa/releases)).

## Before you roll it out

- **Users who share a vSphere Namespace must trust each other.** Anyone who may exec into pods in a
  vSphere Namespace can reach every toolbox pod there, and while a user's terminal is in use, their
  pod holds their portal session token, which works anywhere in VCF Automation, not only in that
  vSphere Namespace ([why](docs/security.md#a-pod-per-user-is-not-a-boundary)). Where users must
  not be able to act as each other, give each a vSphere Namespace of their own, or do not publish
  the plugin to that organization.
- **Users need namespace rights, not only the add-on.** Opening a terminal lists the vSphere
  Namespace's clusters, reads the cluster's kubeconfig Secret (for its address and CA), and creates
  and execs into a pod and a ConfigMap there. A user without those rights sees the cluster but
  cannot open it ([the toolbox pod](docs/architecture.md#the-toolbox-pod)). Check what your
  users' roles allow before you publish the plugin; do not widen them just for this.
- **Each toolbox is a pod per user per cluster, sized 2 CPUs and 2 GiB.** It runs in the cluster's
  vSphere Namespace, so it counts against that namespace's limits while it runs. It ends by itself
  after 8 hours unused (nobody connected and nothing running in it), or 24 hours after anyone was
  last connected if something still runs; set `toolbox.idleHours` and `toolbox.busyHours` in the
  add-on to change that ([values](addon/README.md#values)). Its files go with it. Users can stretch
  it in their own namespace (they can make pods there anyway), so this is housekeeping, not a quota.

## Quickstart

Needs VCF 9.1.2 or later with VKS 3.7 or later, and a Supervisor and clusters that can pull from
`ghcr.io`. Read [Before you roll it out](#before-you-roll-it-out) first.

1. A vSphere administrator turns the add-on on for every VKS cluster, from macOS or Linux:

   ```bash
   curl -fsSLo install-vks-terminal-vcfa "https://github.com/b-team-hq/vks-terminal-vcfa/releases/latest/download/install-vks-terminal-vcfa_$(uname -s)_$(uname -m)"
   chmod +x install-vks-terminal-vcfa
   ./install-vks-terminal-vcfa addon
   ```

   or from Windows, in PowerShell:

   ```powershell
   curl.exe -fsSLo install-vks-terminal-vcfa.exe https://github.com/b-team-hq/vks-terminal-vcfa/releases/latest/download/install-vks-terminal-vcfa_Windows_x86_64.exe
   .\install-vks-terminal-vcfa.exe addon
   ```

2. A provider administrator installs the portal plugin, with the same installer, downloaded the
   same way:

   ```bash
   ./install-vks-terminal-vcfa plugin
   ```

   or from Windows, in PowerShell:

   ```powershell
   .\install-vks-terminal-vcfa.exe plugin
   ```

3. Users reload the tenant portal and [open a terminal](#open-a-terminal).

Each command asks for what it needs, and asks before it changes anything. To leave a cluster out,
label it `vks-terminal=disabled`. The installer is one file, with nothing to install first: for
macOS 13 or later, Linux, and Windows 10 or Windows Server 2019 or later, with one for x86-64 and
one for Arm on macOS and on Linux, and one for x86-64 on Windows. Its source is in
[installer](installer/README.md).

> **One way per Supervisor.** Use the quickstart or the
> [per-vSphere-Namespace way](#other-ways-to-set-it-up) on a Supervisor, never both.
> `install-vks-terminal-vcfa addon` refuses to add one where the other is.

The installer is not signed with an Apple or a Microsoft certificate. Downloaded with `curl`, as
above, it runs. A browser marks what it downloads, and macOS and Windows may then refuse to run
it: download it with `curl` instead. Windows with Smart App Control on is reported to refuse a
program that is not signed however it arrived: there, run the Linux one in WSL. To check that a
file is the one this repository's release workflow built, see
[the security notes](docs/security.md#building-and-releasing).

## Other ways to set it up

The per-vSphere-Namespace way turns the add-on on only for chosen clusters, and installs no
unsigned Supervisor Service:

| Step | Who | How |
| --- | --- | --- |
| 1 | A vSphere administrator, once per Supervisor | `install-vks-terminal-vcfa addon --per-namespace` |
| 2 | A provider administrator | [Install the plugin](portal/README.md#install-the-plugin) |
| 3 | Whoever manages a cluster | [Turn it on for the cluster](addon/README.md#turn-it-on-for-a-cluster) |

To switch ways, remove the current one first with `install-vks-terminal-vcfa addon --remove`.
A remove takes the add-on off the Supervisor's clusters, with each cluster's settings for it, and
deletes every user's toolbox with the files in it: [what it removes, what it leaves, and what
`--status` shows](addon/README.md#status-and-remove).
Options go after the command, and are the same on every system; `addon --help` and `plugin --help`
list them, and `--version` says which release the installer installs.

[addon/README.md](addon/README.md) has the details, including using your own registry. To install
without ghcr.io, from a copy of a release on a private registry, see [docs/air-gap.md](docs/air-gap.md).

## Open a terminal

1. In the tenant portal, open **VKS Terminal**, at the top of Build & Deploy > Services.
2. Find the cluster. Its **vks-terminal add-on** column must say *installed* or *configured*
   (*configured* when you may not read the cluster's ClusterAddon, which says whether the add-on
   has finished installing). *installing* means give it a few minutes; *failed* has VKS's reason in
   its tooltip. *not installed* means the cluster is labelled `vks-terminal=disabled` or needs
   [turning on](addon/README.md#turn-it-on-for-a-cluster).
3. Click **Open terminal**. The first time, the page creates your toolbox pod, which takes a few
   seconds.
4. Check that you are yourself in the cluster:

   ```bash
   kubectl auth whoami
   ```

kubectl's current context, `portal:<cluster>`, is the cluster; `portal:<vSphere Namespace>` is its
vSphere Namespace. Both work while the terminal is connected and in use: leaving the page, ending
the shell (`exit`), or 30 minutes without typing removes your session from the pod; the pod and
your files stay, until the pod ends by itself after 8 unused hours (by default; a job still
running keeps it up to 24 hours after you were last connected), and its files with it: opening
the terminal then makes a new one. **Remove toolbox** ends it all now: it deletes your pod, with its files, its shell and
the session in it, in every tab. If the page cannot reach the pod to remove the session, it says
so, and the session lasts in the pod until it expires (an hour at most) or you remove the toolbox
([how sign-out works](docs/architecture.md#the-session-token)).

There is no sign-out button, because VKS Terminal keeps no sign-in of its own: the page hands the
pod the session you are signed in to VCF Automation with, while you use the terminal. To sign out,
sign out of the VCF Automation portal; a toolbox opened again after that needs you to sign in
first. (VKS Terminal for vCenter differs: its server keeps a sign-in of its own, so it has **Sign
out and delete toolbox**.)
`toolbox info` lists every tool and its version (`toolbox info -o json` for scripts). Leaving the
page keeps your shell running: open the terminal again to return to it.

To put files from your computer into the toolbox, click **Upload files**, or drop files on the
terminal, then choose a folder in your home folder (or leave it empty for the home folder itself)
and click **Upload**. Files only, not folders; a file of the same name is replaced only if you
say so. The home folder holds 2 GiB: an upload that does not fit is refused before anything is
written. Uploaded files last as long as the toolbox, like everything in it; to keep work, push it
with git. There is no download yet.

## Versions

VKS Terminal has one version, in [VERSION](VERSION). Every part in this repository carries it: the
portal plugin, the add-on and the installer.

The toolbox images, and the vks-terminal-auth inside them, have a version of their own:
[vks-terminal-toolbox](https://github.com/b-team-hq/vks-terminal-toolbox) builds, tests and publishes them.
[toolbox-images.json](toolbox-images.json) pins the ones this version of VKS Terminal starts: the
toolbox's version, and the digest of the image for each Kubernetes minor version. The plugin is
built with those digests and starts an image only by its digest, from the repository the cluster's
add-on names: `vks-terminal@sha256:...`, never a tag. What the plugin and an image expect of each
other can change between versions ([the contract](docs/architecture.md#what-the-page-and-the-image-expect-of-each-other)),
so a version of VKS Terminal runs only the images it pins.

A provider can run a toolbox image of their own in place of those: `plugin --toolbox-image
registry.example.com/path@sha256:...` installs the plugin so that every toolbox pod runs that one
image, named by its digest. The image has to keep the toolbox contract, which
[Build your own toolbox image](https://github.com/b-team-hq/vks-terminal-toolbox/blob/main/docs/build-your-own.md) covers: how to build one, how to
check it before anyone uses it, and what the Supervisor needs to pull it. The page reads the
contract number the image prints when a pod starts, and gives no session to one it does not know.
Pass `--toolbox-image` on every install of the plugin: an install without it goes back to the
images of that release.

To move to a newer toolbox, change `toolbox-images.json` in a pull request, to the version and the
digests that toolbox's release names. CI checks that the registry has each image under its digest,
and the page's tests run against the plugin built with them. Users get the new images with the next
release of VKS Terminal.

`portal/package.json`, `portal/package-lock.json` and `portal/public/manifest.json` repeat the
version, and the portal's build refuses to run if they differ from `VERSION`.

This repository was `b-team-hq/vks-terminal` until 0.9.0, and is now `vks-terminal-vcfa`, beside
[vks-terminal-vcenter](https://github.com/b-team-hq/vks-terminal-vcenter). GitHub redirects the
old name, so earlier links keep working. The images and the catalog keep their
`ghcr.io/b-team-hq/vks-terminal/` paths. Up to 0.12.0 the installers were scripts (`install-addon`,
`install-plugin` and their PowerShell versions): those releases' `curl ... | bash` and
`irm ... | iex` commands find no installer in later ones.

## Upgrade

Run the new release's installer, `addon` and then `plugin`, as in the quickstart. Toolbox pods made
by an earlier version keep running, with their files and shell, but the page gives them no session
until they are recreated: the cluster list marks them "out of date", and **Recreate toolbox**
deletes the pod, with the files in it, and makes a new one. So before an upgrade:

1. Tell your users when it happens, and that their toolbox will need **Recreate toolbox** after it.
2. Each user copies what they need from `/home/toolbox` to their own machine, and checks the copy.
   On a machine whose kubectl reaches the vSphere Namespace, with the toolbox pod's name from
   `kubectl get pods -n my-namespace -l app.kubernetes.io/name=vks-terminal`:

   ```bash
   kubectl cp -n my-namespace my-toolbox-pod:/home/toolbox/notes.txt notes.txt
   kubectl exec -n my-namespace my-toolbox-pod -- sha256sum /home/toolbox/notes.txt
   sha256sum notes.txt   # the same digest (macOS: shasum -a 256)
   ```

   Only they can say what matters in it. Copy the files, not the whole folder: `.kube` and caches
   are made again. The toolbox has no Git and no SSH, so pushing from it to a Git repository works
   only for someone who has put a Git client there.
3. Upgrade. Users then open the terminal, read the "out of date" note, and choose when to recreate.

Nothing recreates a toolbox without its user's click.

## Release a version

A release is one tag, `v<version>`, on a commit in `main`. GitHub Actions builds, tests and
publishes every part in this repository to `ghcr.io/<owner>/vks-terminal/`, and makes the GitHub
release last. A version is released once.

The toolbox images are not part of it. A version that needs newer ones takes two releases: first
the toolbox's, from vks-terminal-toolbox
([its releases](https://github.com/b-team-hq/vks-terminal-toolbox#releases)), then, once a pull
request here has moved `toolbox-images.json` to that release's digests ([Versions](#versions)),
this one.

1. In a pull request, raise the version, with `version` set to it (such as `version=1.2.3`):

   ```bash
   echo "$version" > VERSION
   (cd portal && npm version --no-git-tag-version "$version")   # package.json and package-lock.json
   ```

   and set `"version"` in `portal/public/manifest.json` to the same.
2. Merge it once **CI result** is green.
3. Tag `main` and push the tag:

   ```bash
   git fetch origin
   git tag "v$version" origin/main
   git push origin "v$version"
   ```

4. Watch the **Release** workflow. It first checks that the registry has every toolbox image
   `toolbox-images.json` pins, under the digest the file names. Then, in order, it publishes:

   | Step | What |
   | --- | --- |
   | 1 | The add-on, into the catalog, once the plugin has built |
   | 2 | The release bundle for a private registry, which lists the pinned toolbox images, vks-terminal-auth and the catalog by digest |
   | 3 | The GitHub release: the plugin zip, the installer `install-vks-terminal-vcfa` for each system (each of that version, so that it downloads that release's files), `supervisor-service.yaml`, `addonrepository.yaml` and `SHA256SUMS` |

   If a run fails for a reason outside the code, such as a registry outage, run it again with
   **Re-run failed jobs**. A fault in the code needs a new version: fix it, and release the next.

## Change a part

Each part builds and tests on its own; its README says how. CI builds and tests the parts a pull
request changes; merge once **CI result** is green.

| Part | What it is | Build | Test |
| --- | --- | --- | --- |
| [addon/](addon/README.md) | The vks-terminal VKS add-on, which turns VKS Terminal on for a cluster | `make render DOMAIN=… PULL=…` | CI releases it into a throwaway registry |
| [installer/](installer/README.md) | `install-vks-terminal-vcfa`, in Go: one file for each system, with `addon` for a vSphere administrator and `plugin` for a provider administrator | `make build` | `make check test-build` (the unit tests, and this machine's build; a whole install needs a lab) |
| [portal/](portal/README.md) | The VKS Terminal page, a VCF Automation portal plugin | `npm ci && npm run build` | Install it on a test VCF |

The toolbox images, one per Kubernetes minor version, and vks-terminal-auth, which gives kubectl the
user's identity, are in [vks-terminal-toolbox](https://github.com/b-team-hq/vks-terminal-toolbox).

## Learn more

| Page | What it explains |
| --- | --- |
| [docs/architecture.md](docs/architecture.md) | How a terminal works, from the click to a shell that acts as the user |
| [docs/security.md](docs/security.md) | What VKS Terminal trusts and holds, and what it does not protect against |
| [toolbox.md](https://github.com/b-team-hq/vks-terminal-toolbox/blob/main/docs/toolbox.md), in vks-terminal-toolbox | The tools in a toolbox, their versions, and why there is no vcf CLI |
| [docs/air-gap.md](docs/air-gap.md) | Copying a release to a private registry with imgpkg, and installing from it |
