# The toolbox

What a toolbox image holds, and why. To build or change the images, see
[image/README.md](../image/README.md).

## The tools

| Tools | Versions |
| --- | --- |
| antctl, calicoctl, kubectl | Those of the cluster's Kubernetes version ([below](#which-versions)) |
| argocd, imgpkg, kctrl | Latest release; [in place of the vcf CLI](#in-place-of-the-vcf-cli) |
| cilium, cmctl, hubble, istioctl, velero | The CLIs for VKS's add-ons, for the newest version the VKS catalog offers |
| helm, k9s, kubectx, kubens, yq | Latest release |
| bash, coreutils, dtach, findutils, gawk, git, grep, jq, less, procps, sed, ssh, tar, vim-tiny, … | Ubuntu 24.04's, with every rebuild |

Each CLI comes with its bash completion, where it can write one; kubectx and kubens cannot, so the
image carries their project's. [`toolbox info`](#toolbox-info)
lists every CLI and its version. git and ssh are for
[getting work in and out](#getting-work-in-and-out).

## When the toolbox ends

A toolbox made by the VKS Terminal page for VCF Automation ends by itself, with its files, after 8
hours with no terminal or `kubectl exec` connected and nothing running in it, or 24 hours after
anyone was last connected if something still runs (the add-on's `toolbox.idleHours` and
`toolbox.busyHours`; 0 is never). The login shell says so. Opening the terminal again makes a new
one. Keep what matters outside the pod.

## toolbox info

`toolbox info` (or `toolbox-info`, the same command) describes the toolbox as one document: YAML by default, coloured on a terminal
(unless `NO_COLOR` is set), and JSON with `-o json`, for scripts:

```bash
toolbox info -o json | jq -r .clis.kubernetes.kubectl
```

For example, in a VKS Terminal pod for a cluster `my-cluster` (VKS Terminal 0.7.0, Kubernetes
1.36):

```yaml
vksTerminal: 0.7.0
kubernetes: "1.36"
cluster:
  name: my-cluster
  vSphereNamespace: my-namespace
  organization: my-org
  project: default-project
kubectl:
  currentContext: portal:my-cluster
  contexts:
    - name: portal:my-cluster
      reaches: cluster
      server: https://192.0.2.10:6443
    - name: portal:my-namespace
      reaches: vSphereNamespace
      server: https://vcfa.example.com/proxy/k8s/namespaces/my-namespace
clis:
  kubernetes:
    antctl: 2.6.3
    calicoctl: 3.31.7
    kubectl: 1.36.8
  addOns:
    cilium: 0.20.3
    cmctl: 2.6.2
    hubble: 1.19.4
    istioctl: 1.30.9
    velero: 1.18.5
  tools:
    argocd: 3.6.6
    git: 2.43.0
    helm: 4.3.3
    imgpkg: 0.49.2
    jq: 1.7.1
    k9s: 0.60.0
    kctrl: 0.61.2
    kubectx: 0.11.0
    kubens: 0.11.0
    ssh: 9.6p1
    vi: 9.1.0016
    vks-terminal-auth: 0.7.0
    yq: 4.54.3
# kubectl acts as you while VKS Terminal is connected and in use, until you leave it
# (vks-terminal-auth status). For another context: kubectl --context <name> ...
```

| Field | Value |
| --- | --- |
| `vksTerminal` | VKS Terminal's version |
| `kubernetes` | The Kubernetes minor version the image is for |
| `cluster` | In a VKS Terminal pod, the VKS cluster: its `name`, `vSphereNamespace`, `organization` and `project`. Elsewhere `null`. |
| `kubectl.currentContext` | kubectl's current context |
| `kubectl.contexts` | Each of kubectl's contexts: its `name`, its API `server`, and what it `reaches`: `cluster` (the VKS cluster), `vSphereNamespace` (its vSphere Namespace, through VCF Automation) or `other` |
| `clis.kubernetes` | The CLIs that follow the cluster's Kubernetes version, each with its version |
| `clis.addOns` | The CLIs for VKS's add-ons |
| `clis.tools` | Every other tool, vks-terminal-auth, git, jq, ssh and vi included |

Every value is a string, or `null` where toolbox info cannot tell; versions have no leading `v`.
YAML quotes a version such as `"1.36"`, so that it stays a string. In a VKS Terminal pod, two
comment lines follow the YAML: how long kubectl acts as you, and how to use another context.
`toolbox info --brief` prints what a login shell shows first: the cluster and its Kubernetes
version, where to find more, and when the toolbox ends by itself, if it does.

`toolbox` is a Go program with no dependencies (`image/toolbox/`). `toolbox info` reads the pod's
settings and the versions the image build recorded, and asks kubectl for its contexts
(`kubectl config view`). `toolbox start` is the image's command, the pod's first process
([how a pod starts](architecture.md)); it refuses to run as any other process, so it is not for a
shell.

## vks-terminal-kubeconfig

[VKS Terminal for vCenter](https://github.com/b-team-hq/vks-terminal-vcenter) runs the same toolbox
images, and replaces the kubeconfig in its pods whenever the user's clusters or tokens change. It
writes the new kubeconfig (`NEW`, in JSON) beside the user's (`OLD`), then runs
`vks-terminal-kubeconfig replace OLD NEW`, which renames `NEW` over `OLD` once:

- `NEW` has the current context of `OLD`, also when `NEW` has no such context: kubectl then refuses
  to run, rather than use a cluster the user did not choose.
- Each context of `NEW` that `OLD` has too has the namespace it has there, if it has one.

It reads `OLD` with kubectl, without the user's kuberc (whose defaults could hide contexts). If
kubectl cannot read it, it tries once more after a pause, as kubectx may have been writing it; if it
still cannot, `NEW` gets no current context.

Meanwhile it holds kubectl's lock on `OLD` (`OLD.lock`, which `kubectl config` commands make), and
keeps it for a quarter of a second after the rename: a `kubectl config` command that read `OLD` before
the rename then fails (`file exists`) rather than write `OLD`'s contexts back over `NEW`'s. It waits
up to two seconds for the lock, and then goes on without it, as a `kubectl config` command that is
killed leaves the lock behind. kubectx and kubens take no lock, so if `OLD` changed while it was read,
it reads it again, up to three times.

It exits 0 once `NEW` is in place. It exits 1 if it is not, saying why: `OLD` is then as it was, and
`NEW` is not to be used. It exits 2 for a usage error only, so that VKS Terminal for vCenter can tell
an image whose `vks-terminal-kubeconfig` has no `replace`, and do the job itself.

This is a contract with another repository, whose release names a toolbox image of its own choice: a
change that breaks it needs a new command name, beside this one. VKS Terminal for vCenter's CI runs
its setup with this program, built from a tag of this repository. Nothing in VKS Terminal for VCF
Automation uses it.

## In place of the vcf CLI

The toolbox has no `vcf` CLI: the portal session gives kubectl the user's identity, which was the
`vcf` CLI's main job there. Of the `vcf` CLI's 13 public plugins (VCF CLI 9.1.2), three are
upstream CLIs packaged for it, and the image carries those upstream CLIs instead:

| Upstream CLI | In place of | Notes |
| --- | --- | --- |
| `argocd` | `vcf argocd` | Argo CD's own CLI, which the plugin embeds; the plugin's own `instance` command has no counterpart. Logs in to an Argo CD server, or works through kubectl's context with `--core`. |
| `imgpkg` | `vcf imgpkg` | Carvel imgpkg. |
| `kctrl` | `vcf package` (deprecated in favor of `vcf addon`) | Carvel kapp-controller's CLI, whose `package` commands the plugin offers. Uses kubectl's context, so it acts as the user. |

The other ten (addon, cluster, kubernetes-release, mirror, namespaces, pais, registry-secret,
secret, telemetry, vm) are VMware's own, with no upstream CLI behind them, and have no replacement
in the pod: use the portal, or kubectl on the objects in `portal:<vSphere Namespace>`. None of the
plugins downloads another CLI when it runs; the download addresses in them belong to libraries
they embed.

## Getting work in and out

A toolbox is disposable: Remove toolbox, Recreate and an upgrade delete it, and `/home/toolbox` with
it. Keep work in a Git repository, and clone it into the toolbox when you start:

```bash
git clone https://git.example.com/me/cluster-config.git
```

**HTTPS.** Use a personal access token with a short expiry, not your password. When git asks for
it, git's credential cache keeps it in memory for 15 minutes (`/etc/gitconfig` sets
`credential.helper` to `cache --timeout=900`); `git credential-cache exit` forgets it at once. Do
not set `credential.helper store`: it writes the token in plain text to `/home/toolbox`, which is on
the node's disk until the toolbox is deleted. git trusts the same CAs as the other CLIs (`SSL_CERT_FILE`,
set as `http.sslCAInfo`), so a Git server whose certificate the toolbox CA signed works too.

**SSH.** Load a key into an agent rather than leaving it in the home folder:

```bash
eval "$(ssh-agent -s)"
ssh-add -   # paste the private key, then Ctrl-D: it stays in the agent's memory only
```

or `ssh-keygen` a key in the toolbox and register its public half as a deploy key, then delete it
with the toolbox. `~/.ssh/known_hosts` starts empty in every new toolbox.

**Not in the image.** `git submodule` and git's other shell-script commands, `git send-email`, and
git's GUIs; and no Git LFS. To move files without Git, `kubectl cp` from a machine that can reach
the vSphere Namespace, or `imgpkg push -f <folder>` to an OCI registry the cluster can reach.

## Which versions

The sets in `image/clis/` decide: `all/aqua.yaml` for every image, and `1.34/aqua.yaml` to
`1.37/aqua.yaml` for the image of that Kubernetes version. The comment next to each CLI says which
version line it follows. The lines were read on 2026-12-10 from a VCF 9.1.2 Supervisor: Kubernetes
releases v1.34.1 to v1.37.2, and add-on repository `vks-addons` 3.7.0-20260723.

**Tied to the Kubernetes version.** Each Kubernetes release carries one Antrea and one Calico
version (its bootstrap packages; each antrea and calico add-on release is constrained to one
Kubernetes release). All releases of one Kubernetes minor version carry the same Antrea and Calico
minor version:

| Image | kubectl | antctl (Antrea) | calicoctl (Calico) |
| --- | --- | --- | --- |
| 1.34 | 1.34 | 2.4 | 3.30 |
| 1.35 | 1.35 | 2.5 | 3.30 |
| 1.36 | 1.36 | 2.6 | 3.31 |
| 1.37 | 1.37 | 2.7 | 3.32 |

**Not tied to it.** The cert-manager, cilium, istio and velero add-ons have no Kubernetes
constraint, so every image gets the CLI for the newest version the catalog offers: istioctl 1.30,
velero 1.18, hubble 1.19, and the latest cilium-cli and cmctl (each supports a range of versions).
A cluster running the catalog's Istio 1.28 gets istioctl 1.30 too, two minor versions newer; Istio's
documentation says which istioctl versions a mesh supports.

**The rest** (argocd, helm, imgpkg, k9s, kctrl, kubectx, kubens, yq): the latest release.

## The image's layers

| Layer | Contents | Same in every image |
| --- | --- | --- |
| Operating system | Chiselled Ubuntu 24.04 ([below](#chiselled-ubuntu)), about 70 MB | Yes |
| Toolbox files | The login shell's setup, `/usr/share/doc/vks-terminal/THIRD-PARTY`, and in `/usr/local/share/vks-terminal` the CLI sets the image was built from | Yes |
| Shared CLIs | argocd, cilium, cmctl, helm, hubble, imgpkg, istioctl, k9s, kctrl, kubectx, kubens, velero, yq, each with its licence in `/usr/share/doc/<cli>` | Yes |
| vks-terminal-auth | `/usr/local/bin/vks-terminal-auth`, and VKS Terminal's licence and notice and Go's licence in `/usr/share/doc/vks-terminal` (two layers) | Yes |
| toolbox | `/usr/local/bin/toolbox` (`info`, and `start`, the image's command), and `/usr/local/bin/toolbox-info`, a link to it | Yes |
| vks-terminal-kubeconfig | `/usr/local/bin/vks-terminal-kubeconfig` | Yes |
| vks-terminal-shell | `/usr/local/bin/vks-terminal-shell`, the command of every terminal connection | Yes |
| vks-terminal-files | `/usr/local/bin/vks-terminal-files`, which writes the files a user uploads from the page | Yes |
| CLIs for one Kubernetes version | antctl, calicoctl, kubectl, each with its licence | No |

An image is about 1.4 GB unpacked; all but about 200 MB of it is in the shared layers, so a
registry or a node that has one image stores the others' shared part only once. (The build dates
every file 1970, so that builds of the same sources give the same layers.) The build copies
vks-terminal-auth and the licence files from the vks-terminal-auth image of the same version:
built from `auth/` first (a release does the same: the build is reproducible, so it is the binary the
release publishes).
It builds toolbox and vks-terminal-kubeconfig itself, from their folders in `image/`, with the
Go image `auth/` builds with, once their tests pass, and vks-terminal-shell and vks-terminal-files
the same way, from `auth/` (vks-terminal-shell shares vks-terminal-auth's code for the shell; neither
links its credentials code).

## Chiselled Ubuntu

The image is `FROM scratch`, with a root filesystem cut from Ubuntu packages by Canonical's
[Chisel](https://github.com/canonical/chisel): only the files of the slices the `Containerfile`
lists. That is 87 packages, with no apt, no dpkg and no package manager of any kind. git and ssh
bring 35 of them: git's HTTPS support is libcurl (with GnuTLS, Kerberos, LDAP and SASL), and ssh
adds OpenSSH's client and libfido2. There is no curl command: vks-terminal-auth makes the HTTP
requests the toolbox needs. VKS Terminal defines two slices itself (`image/os/slices/`), for bash-completion and
dtach, which Canonical's [chisel-releases](https://github.com/canonical/chisel-releases) do not
define.

## The environment

| Variable | Value | For |
| --- | --- | --- |
| `DATASTORE_TYPE` | `kubernetes` | calicoctl, which reads Calico through the Kubernetes API |
| `EDITOR`, `VISUAL` | `vi` (vim-tiny) | `kubectl edit` and the like |
| `KUBECONFIG` | `/home/toolbox/.kube/config` | The CLIs; `vks-terminal-auth setup` writes it |
| `PAGER`, `LESS` | `less`, `-R` (colours shown) | The CLIs that page their output |
| `SSL_CERT_FILE` | `/var/lib/vks-terminal/ca-certificates.crt` | Every Go CLI; `toolbox start` writes it |
| `VKS_TERMINAL_ENV` | `/opt/vks-terminal/vks-terminal.env` | The pod's settings, which `toolbox` and vks-terminal-auth read |
| `VKS_TERMINAL_KUBERNETES` | The image's Kubernetes version, such as `1.36` | `toolbox info` |

The image runs as user `toolbox` (1000), from `/home/toolbox`. The `Containerfile` labels each
image with its VKS Terminal version (`org.opencontainers.image.version`), its Kubernetes version
(`vks-terminal.kubernetes`), the add-on repository its CLI versions follow (`vks-terminal.catalog`)
and the vks-terminal-auth image its binary came from (`vks-terminal.auth`).
