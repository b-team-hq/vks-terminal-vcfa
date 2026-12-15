# vks-terminal-auth

The one program in a toolbox pod that handles the user's credentials. It lets kubectl, helm and k9s
act as the signed-in portal user, without an API token or an administrator kubeconfig. Go, standard
library only.

This module also holds [`vks-terminal-shell`](#vks-terminal-shell) and
[`vks-terminal-files`](#vks-terminal-files), which handle no credentials: the command that starts
the user's shell, and the one that writes the files the user uploads. It is here because `release` shares its code for the
shell ([`internal/dtach`](internal/dtach/)). It has VKS Terminal's version ([`../VERSION`](../VERSION)), and the toolbox images
build it from this folder. [../docs/architecture.md](../docs/architecture.md#the-session-token) explains how it works.

## Before you start

podman and make, on Linux or macOS. Go itself is not needed: make runs Go in a container
(`golang:1.27.5`, pinned by digest), without network access.

## Check a change

```bash
make check                         # gofmt, go vet and the tests, with the race detector
make check-shell DTACH=/usr/bin/dtach  # vks-terminal-shell's tests that start real shells
```

The tests run each command against fake VCF Automation and Pinniped servers. `make check` skips
the tests that need dtach, which the Go image does not have; `check-shell` runs them with the dtach
given (CI's, from Ubuntu 24.04 as in the toolbox image), bash and a pseudo-terminal.

## Build a release

```bash
make         # make check, then vks-terminal-auth for ../VERSION
```

| Output | What it is |
| --- | --- |
| `dist/SHA256SUMS` | The archive's SHA-256 |
| `dist/vks-terminal-auth_<version>_linux_amd64.tar.gz` | The static binary, `../LICENSE`, `../NOTICE` and Go's licence |
| Image `vks-terminal-auth:<version>` | `FROM scratch`: the archive unpacked, labelled with its SHA-256 |

The build is reproducible: the same source and Go image give the same binary, archive and image.
`make` in [../image](../image/README.md) builds it before the toolbox images, which carry it.

## Release it

A [VKS Terminal release](../README.md#release-a-version) checks, builds and publishes it, with every
other part.

## Commands

| Command | Run by | What it does |
| --- | --- | --- |
| `credential` | kubectl, for context `portal:<cluster>` | Prints a client certificate for the cluster, in the user's name and groups, from VCF Automation and the cluster's Pinniped Concierge; cached while more than a minute of it is left |
| `forget` | The page, over exec | Removes the portal session token and the cached cluster certificate |
| `release` | The page, over exec, when the terminal's shell ended | As `forget`, unless the shell (`$VKS_TERMINAL_SHELL`, its socket) still runs or another tab (`$VKS_TERMINAL_ATTACHMENT`) has saved a token since; prints `removed` or `kept` |
| `setup` | The pod's start | Writes the kubectl contexts `portal:<cluster>` and `portal:<vSphere Namespace>`, unless a kubeconfig exists |
| `status` | The user | Says how long the session and the cached certificate are valid, printing neither |
| `token` | The page, over exec | Saves the portal session token, one line of at most 64 KiB on standard input |
| `version` | Anyone | Prints the version |

## vks-terminal-shell

`vks-terminal-shell USER ROWS COLS` is the command of every terminal connection, in both flavors
of VKS Terminal: it starts USER's `bash -l` under dtach (socket `/tmp/vks-terminal/USER`), or
returns to it, ending the shell's other clients and making it redraw at ROWS by COLS
([how](../docs/architecture.md#the-shell)). USER is `[a-z0-9._-]`, not starting with `.` or `-`,
at most 64 characters; the size is kept between 2 by 10 and 1000 by 1000. It exits 2 for a usage
error and 1 if it could not start the shell; otherwise it becomes dtach. `--version` prints its
version, which the page asks to tell whether a toolbox has it. The toolbox image builds it
(`image/Containerfile`, stage `shell`); it is not in the vks-terminal-auth archive or image.

## vks-terminal-files

`vks-terminal-files put` writes the files a user uploads from the page (either flavor) into their
home folder: a JSON header line, then the files' bytes, on standard input; a JSON line on standard
output for each step ([the protocol](../docs/architecture.md#uploads)). It writes only through an
`os.Root` on `$HOME`, checks that the upload fits (free space and the home folder's 2 GiB limit)
before the first byte, and replaces a file only when the header says so. It exits 1 when it
refuses or fails, 2 for a usage error. `--version` prints its version, which the page asks to tell
whether a toolbox has it. The toolbox image builds it (`image/Containerfile`, stage `files`).

## Files it reads and writes

| File | Default | Changed with |
| --- | --- | --- |
| The pod's settings, written by the page ([the keys](../docs/architecture.md#what-the-page-and-the-image-expect-of-each-other)) | `/opt/vks-terminal/vks-terminal.env` | `$VKS_TERMINAL_ENV` |
| The cluster's CA | `cluster-ca.crt` next to the settings | |
| The state: `portal-token`, `portal-attachment`, `cluster-credential.json` (mode 600) | `/var/lib/vks-terminal` | `$VKS_TERMINAL_STATE` |
| The kubeconfig `setup` writes (mode 600) | The file `kubectl config` would write | `$KUBECONFIG` |

## Code

| Path | What it holds |
| --- | --- |
| [`build/`](build/) | What `make` runs: `package`, which builds the archive in the Go container, and the image's `Containerfile` |
| [`cmd/vks-terminal-auth/`](cmd/vks-terminal-auth/main.go) | The command: `main` |
| [`cmd/vks-terminal-shell/`](cmd/vks-terminal-shell/main.go) | vks-terminal-shell's `main` |
| [`cmd/vks-terminal-files/`](cmd/vks-terminal-files/main.go) | vks-terminal-files's `main` |
| [`internal/upload/`](internal/upload/) | `vks-terminal-files put`, and its tests |
| [`internal/dtach/`](internal/dtach/) | The user's shell under dtach: vks-terminal-shell, and whether the shell still runs, for `release`; its tests start real shells when dtach is there |
| [`internal/cli/`](internal/cli/) | The commands, and their tests against fake servers |
| [`internal/kubectl/`](internal/kubectl/) | What kubectl reads: the kubeconfig `setup` writes, and the ExecCredential `credential` prints |
| [`internal/login/`](internal/login/) | The cluster certificate: VCF Automation's VksCredentialRequest, then Pinniped's TokenCredentialRequest |
| [`internal/safefile/`](internal/safefile/) | Writes a file in one step, so no reader sees half of it |
| [`internal/settings/`](internal/settings/) | Reads and checks the pod's settings |
| [`internal/state/`](internal/state/) | The saved token and the cached certificate |
| [`Makefile`](Makefile) | `make`, `make check`, `make check-shell`, `make clean` |

## Status

Tested before the first release, with VCF 9.1.2 and VKS 3.8.1, in a vSphere Pod as the page runs
it, with an organization administrator's portal session taken by `token`: in `portal:<cluster>`,
`kubectl auth whoami` answered as that user, with the user's VCF Automation groups.

Not tested on a live VCF yet: how `setup` chooses among several `$KUBECONFIG` files, the errors for
answers that are not JSON, refusing a token line over 64 KiB, a user with fewer rights, and a
session the page keeps current for more than an hour.
