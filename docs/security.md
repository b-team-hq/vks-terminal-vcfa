# Security

What VKS Terminal trusts, what it holds, and what it does not protect against. How the parts work
together is in [architecture.md](architecture.md).

## The user's identity, and nothing more

- **No credential of its own.** Every API call the page makes carries the signed-in user's own
  portal token, and the terminal uses the user's portal session cookie. The plugin can do only
  what the user's role allows, and adds no rights: users need their own rights to create pods and
  ConfigMaps, exec into pods and read Secrets in their vSphere Namespace. In the cluster, users get
  what its RBAC gives their VCF Automation groups.
- **The session token goes to the user's own pod.** The page gives the user's session token to the
  user's own toolbox pod, so that kubectl can act as the user ([the session
  token](architecture.md#the-session-token)).
- **No administrator kubeconfig.** A pod holds no administrator kubeconfig, so commands in the
  cluster run as the pod's user and the cluster's audit log names them.
- **Each endpoint checked against its own CA.** vks-terminal-auth trusts VCF Automation through the
  system CAs (plus `ca.crt`), and the cluster only through the cluster's own CA. Its state files
  and the kubeconfig have mode 600. Errors say what to do, such as connecting in VKS Terminal again
  when the session has expired.

## A pod per user is not a boundary

Each user gets their own toolbox pod per cluster, so files and shell history are not shared by
accident. But VCF has no per-pod permission to run commands in pods: anyone who may exec into pods
in the vSphere Namespace can reach another user's pod with kubectl, and what it holds:

| What | For how long | What it can do |
| --- | --- | --- |
| The user's portal session token | While the user's terminal is connected and in use: the page has the pod forget it when they end the shell, leave, remove the toolbox (which deletes the pod), or type nothing for 30 minutes. If the page cannot (a tab closed at once, a lost connection), until it expires, an hour at most | Whatever the user can, anywhere in VCF Automation, not only in this vSphere Namespace |
| A cluster certificate in the user's name | Ten minutes at most | Whatever the user can in that cluster |

What the page does check is that the pod it gives the session token to is the user's toolbox, and
not one someone else made under the user's name: the annotation that names the user proves
nothing, since whoever creates a pod sets it. Before each token, the page checks the pod's UID,
image (by digest), container, volumes and ConfigMap ([the toolbox
pod](architecture.md#the-toolbox-pod)), so a pod made to collect the token, or a ConfigMap changed
to send it elsewhere, gets nothing. That stops a pod put in a user's way; it cannot stop someone
who may exec into pods from reading what a genuine toolbox holds. Where that matters, give each
user a vSphere Namespace of their own.

## Nothing secret in the plugin

`assets/config.json` holds the CA certificate and, if given, VCF Automation's address for pods, a
private registry, and a toolbox image of the provider's own. The plugin's files are served only to
signed-in users of the organizations it is published to, who thereby see that registry and image
by name.

That CA is what toolbox pods trust VCF Automation by. [The installer](#the-installer) says where
it comes from.

## The installer

`install-vks-terminal-vcfa` signs in as an administrator: `addon` with a vSphere password, and
`plugin` with a VCF Automation provider API token. It reads the secret on the terminal, without
showing it, or from `VSPHERE_PASSWORD` or `VCFA_PROVIDER_TOKEN`, which it removes from its
environment at once. It makes its requests itself and starts no other program, so secrets and
session tokens stay in its memory: never on a command line or in a file. `addon` ends its vCenter
session when it ends, and `plugin` the VCF Automation session it exchanged the provider API token
for (an access token given in `VCFA_ACCESS_TOKEN` is the caller's, and left as it is), however it
ends, Ctrl-C included (a `kill -9` or a crash leaves them to expire). The Supervisor has no
documented way to end the session `addon` signs in to it with: that session expires on its own,
after hours, so run the installer only on a machine you trust.

It asks its questions on the terminal, never on its standard input, and changes nothing until you
answer yes to what it is about to do; `--yes` answers that for unattended runs. Where there is no
terminal it asks nothing, and says what to pass instead. A secret you set in the environment is in
your shell's session, which is yours: set it only in a session you close, or let the installer ask.

It is one program for each system, built from [installer](../installer/README.md) with Go's
standard library and nothing else. It is the same on macOS, Linux and Windows: the same options,
questions and checks. It is not signed with an Apple or a Microsoft certificate; what says that a
file is the release's is [below](#building-and-releasing).

It verifies every TLS connection, and downloads only over HTTPS, redirects included. It connects
through the proxy that `HTTPS_PROXY` names, if one is set and `NO_PROXY` does not except the host;
what it verifies is the same. With `--ca`, it trusts that CA only, and not the machine's CAs; for
the Supervisor, `addon` then takes that CA or, if it does not sign the Supervisor's certificate,
the CA in vCenter's own CA list that does, and names it before it signs in there. Without `--ca`:

- `plugin` takes the root CA VCF Automation sends, which toolbox pods then trust too. If VCF
  Automation sends none and the machine trusts its certificate, that is taken for a public CA, and
  pods get none. Of a `--ca` file, only the certificates go into the plugin, which every user of
  the portal can read: a file with a private key in it is refused.
- `addon` trusts vCenter by the machine's CAs, or else by the root CA in vCenter's own CA list
  (`/certs/download.zip`). It trusts the Supervisor by the CA in that list that signs it, read once
  vCenter is trusted.

A CA that a server offers for itself is used only after the administrator has seen its name and
SHA-256 fingerprint and answered yes, which `--yes` does not answer. A machine between them and the
server at that moment could offer its own CA, so that check is the administrator's: pass `--ca`
where that matters.

The Supervisor Service `addon` installs is not signed, so vCenter installs it only as unverified.
What it applies on the Supervisor is the release's `supervisor-service.yaml`: the catalog's
registration and one AddonInstall, and no container images. The installer downloads it, like
`addonrepository.yaml` and the plugin's zip, from its own release and checks it against that
release's `SHA256SUMS`: both come from GitHub, so the check catches a damaged download, not a
changed release. Trusting a release is trusting GitHub and whoever can publish to this repository.

## What runs in the pod

- **Built once, checked, never downloaded at start.** The toolbox image's CLIs are pinned by
  checksum when it is built; nothing is downloaded or installed when the pod starts. The page
  passes the pod only its settings and CAs.
- **A provider's own toolbox image is the provider's to vouch for.** With `plugin --toolbox-image`
  every toolbox pod runs that image, and gets what a default one gets: the user's portal session
  token and the cluster certificate made from it. The installer and the page take it only by its
  digest, without a tag, so a later push cannot change what runs; nothing here checks what is in
  it, who built it, or that it has an attestation. The setting is in the plugin's own files
  (`assets/config.json`), which only a provider administrator can change, and who can change those
  can change the page itself. The page reads the toolbox contract the image says it keeps and
  gives no session to one it does not know, which catches an image made for another version, not a
  hostile one. The pod is locked down as any other (below).
- **The vSphere Pod's security context** (checked on VCF 9.1.2):

  | | |
  | --- | --- |
  | Applied | `runAsNonRoot` with `runAsUser: 1000`, `readOnlyRootFilesystem`, all capabilities dropped, `allowPrivilegeEscalation: false` |
  | Not applied | The RuntimeDefault seccomp profile: the pod accepted it, but nothing enforced it |
  | Not prevented | A program copied into the writable volumes still runs |

- **Uploads add no access.** Upload files runs `vks-terminal-files put` as the user, through the
  same exec the terminal uses, in a pod that passes the same check as before a session token; a
  user who can type in the terminal could already paste a file in. It makes bringing in a program
  easier, which the pod's lack of privileges bounds (above). It writes only in the home folder
  (`os.Root`: no `..` or symlink escapes), as the pod's user, with mode 644, and never replaces a
  file unless the user agrees. Nothing scans uploaded files. VCF Automation's audit of the exec
  names the user and the command; the file names travel on standard input, not in it.

## What the image build checks

The toolbox images are built in [vks-terminal-toolbox](https://github.com/b-team-hq/vks-terminal-toolbox), by its workflows. This repository
builds none: [toolbox-images.json](../toolbox-images.json) pins, by digest, the ones a version of
VKS Terminal starts, and CI and each release check that the registry has them under those digests.
That build checks what it downloads:

| Download | Checked by |
| --- | --- |
| aqua | Its SHA-256 |
| Chisel, and the chisel-releases commit | Chisel's SHA-384, the commit archive's SHA-256 |
| Each CLI | Its checksum in its set's `aqua-checksums.json` (SHA-256; SHA-512 for yq), and where a project signs its releases, the signature too: Cosign for cmctl, imgpkg, kubectl and yq, SLSA provenance for argocd. Antrea publishes no checksum file; antctl's SHA-256 is the digest GitHub recorded for the uploaded file. |
| Ubuntu 24.04, the build stages' base | Its digest in the `Containerfile` |
| vks-terminal-auth | Not downloaded: built from the same commit of vks-terminal-toolbox, in the Go image pinned by its digest in its `auth/Makefile`. The build is reproducible. |

The Ubuntu packages are not pinned: Chisel takes each from Ubuntu's noble, noble-updates and
noble-security pockets, so every rebuild picks up Ubuntu's security fixes.

## Building and releasing

- **Nothing that builds can publish.** A release (`.github/workflows/release.yml`) builds and tests
  the portal plugin and the installer in jobs with a read-only token that log in to no registry: Go
  and npm's packages run only there. One publish job pushes what those jobs saved, and runs only
  jq, gh and the Carvel tools, each checked by its SHA-256: it does not run the installer. The
  workflow grants nothing by default; each job names what it may do.
- **A release builds no toolbox image.** It publishes the plugin with the digests in
  `toolbox-images.json`, after checking that the registry has each image under its digest. Whoever
  can change that file in `main` chooses the images every user's toolbox runs: review a change to
  it as a change to code.
- **A build job can still change what it builds.** Its read-only token keeps a compromised
  dependency from publishing anything itself, not from altering the zip or installer that the
  publish job then pushes: pinned and checksummed downloads are what guard that.
- **npm runs no install scripts** (`portal/.npmrc`), and a release installs from
  `package-lock.json` without a cache.
- **The installer builds offline** (`--network none`), in a Go image pinned by digest, from Go's
  standard library alone, and to the same bytes each time: CI builds it twice and compares.
- **A release can wait for a person.** Its first job runs in the GitHub environment `release`: with
  a required reviewer set there, nothing builds until they approve the run.
- **GitHub Actions are pinned by commit**, and the Carvel tools by checksum.
- **Provenance.** The publish job attests the GitHub release's files with GitHub's build
  provenance: `gh attestation verify FILE --repo b-team-hq/vks-terminal-vcfa` shows that this
  repository's release workflow published it. The toolbox images up to toolbox 0.13.1 were built
  and attested here (`gh attestation verify oci://IMAGE@DIGEST --repo
  b-team-hq/vks-terminal-vcfa`); later ones are attested by vks-terminal-toolbox's releases.
- **The installers are not signed** with an Apple or a Microsoft certificate, so macOS and Windows
  do not vouch for them: the attestation above is what does, for example
  `gh attestation verify install-vks-terminal-vcfa_Linux_x86_64 --repo b-team-hq/vks-terminal-vcfa`
  on the file as downloaded.
- **The add-on catalog is fetched by its tag `stable`.** VKS refuses changes to an
  AddonRepository in use, so a Supervisor's registration names the tag, not a digest. Whoever can
  push to the catalog's repository on ghcr.io can change what every Supervisor that uses it deploys
  on its clusters, through kapp-controller. That is the publish job and the repository's owners:
  keep both few.

## Scanning the image

Scanners see the Ubuntu packages because vks-terminal-toolbox's `image/os/dpkg-status` writes, from Chisel's manifest, one
dpkg record per package in `/var/lib/dpkg/status.d/` (with the package's `Source`, which Ubuntu's
security data is keyed on), plus a `PACKAGE.md5sums` listing its files, as distroless images do.
Without the file lists, Grype matched binaries such as `/usr/bin/jq` and `gzip` against upstream
vulnerabilities that Ubuntu has patched.

## Licences and third-party code

- **VKS Terminal** is Broadcom's, under the Apache License 2.0 ([LICENSE](../LICENSE),
  [NOTICE](../NOTICE)). The plugin zip, the vks-terminal-auth archive and the toolbox images carry
  both.
- **vks-terminal-auth** uses Go's standard library only; its archive carries Go's licence, for the
  statically linked standard library.
- **The installer** uses Go's standard library only, and carries this project's licence and Go's:
  `install-vks-terminal-vcfa --licenses` prints them.
- **The plugin** bundles xterm.js and its fit, Unicode 11 and WebGL add-ons (MIT);
  `3rdpartylicenses.txt` in the zip lists every bundled package. Its menu icon,
  `assets/terminal.svg`, is Clarity's `terminal` icon (MIT; the notice is in the file). Angular and
  rxjs come from the portal at run time; the zip carries copies only as a fallback.
- **No VCF Automation SDK code.** The plugin API, `@vcfa/container-hooks`, always comes from the
  portal, so the zip holds none of the SDK, which has its own licence.
- **The toolbox images** hold third-party software. `/usr/share/doc/vks-terminal/THIRD-PARTY` in
  each image says where every part's licence is:

  | Part | Licences | Where the image carries them |
  | --- | --- | --- |
  | The CLIs | Apache 2.0, except yq (MIT) | Each project's licence and notice files, in `/usr/share/doc/<cli>/`. [`image/licenses/update`](https://github.com/b-team-hq/vks-terminal-toolbox/blob/main/image/licenses/update), in vks-terminal-toolbox, takes them from each project's source at the version the image carries; CI checks them, and the build stops at a CLI without them. |
  | The Ubuntu packages | GPL, LGPL, BSD, MIT and others | Each package's `copyright` file, in `/usr/share/doc/<package>/`, which Canonical's slice definitions always include. The source of each is in Ubuntu's archive, by the source package and version in its dpkg record. |

  The CLIs are their projects' release binaries. Like those releases, the image carries each
  project's licence and notices, not those of the Go modules each binary is built from.
