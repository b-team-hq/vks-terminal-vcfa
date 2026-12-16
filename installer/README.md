# Installer

`install-vks-terminal-vcfa`, the program that installs VKS Terminal for VCF Automation, from Linux,
macOS or Windows. It is one file for each system, with nothing to install beside it, and it is two
installers, for the two administrators who each run a part:

- `install-vks-terminal-vcfa addon` puts the add-on on a Supervisor, one of two ways, as a vSphere
  administrator, and shows or removes it (`--status`, `--remove`).
- `install-vks-terminal-vcfa plugin` installs the portal plugin in VCF Automation and publishes it
  to organizations, as a provider administrator, and shows or removes it (`--status`, `--remove`).

Each keeps an inventory of its half. `--status` shows everything of VKS Terminal that it finds,
an install ends with that list held against what an install makes, and a `--remove` ends by
reading it again: each fails if what is there is not what it should be, or cannot be read.
[The add-on's README](../addon/README.md#status-and-remove) says what the inventory holds.

The [README](../README.md#quickstart) says how to run them, and
[security](../docs/security.md) what they trust and what they ask.

| Package | What it does |
| --- | --- |
| `cmd/install-vks-terminal-vcfa` | The run: `addon` (its options, trusting vCenter and the Supervisor, each way with what it refuses, and the inventory of what the add-on has on a Supervisor) and `plugin` (its options, trusting VCF Automation, the settings it adds to the plugin, registering, uploading and publishing it, and what VCF Automation has of it) |
| `internal/console` | What it says and asks. Answers come from the terminal, never from standard input, and a password or a token is not shown as it is typed |
| `internal/trust` | TLS: this machine's CAs, a CA file, the certificates a server sends, and `--resolve` |
| `internal/release` | A file of a GitHub release, checked against the release's `SHA256SUMS` |
| `internal/doc` | Reads the JSON that vCenter, a Supervisor and VCF Automation answer with |

It uses Go's standard library only: there are no modules to fetch, and none are vendored. The
`internal` packages are the same as those of
[vks-terminal-vcenter](https://github.com/b-team-hq/vks-terminal-vcenter)'s installer.

## Build it

With podman, on macOS or Linux. Go runs in a container pinned by digest, without network access.

```bash
make check        # gofmt, go vet for Linux, macOS and Windows, and the unit tests
make build        # dist/install-vks-terminal-vcfa_<system>_<machine>, for every system a release has it for
make test-build   # this machine's build: its version, and the licences in it
make test         # this machine's build, whole, against a fake vCenter and a fake VCF Automation (needs python3 and openssl)
```

A build is named for what `uname -s` and `uname -m` say on the system it runs on, such as
`install-vks-terminal-vcfa_Linux_x86_64` or `install-vks-terminal-vcfa_Darwin_arm64`, so that one
command downloads the right one; the one for Windows is
`install-vks-terminal-vcfa_Windows_x86_64.exe`. The same source gives the same bytes: CI builds
twice and compares.

Each build has its version (`--version`, the project's, from `../VERSION`) and the licences of what
is in it (`--licenses`: this project's and Go's). An installer of a release installs that release:
it downloads the release's `supervisor-service.yaml`, `addonrepository.yaml` or plugin zip and
checks it against the release's `SHA256SUMS`. One built without the Makefile knows no release, and
installs only what it is given (`addon --files DIR`, `plugin PLUGIN_ZIP`).

The builds are not signed with an Apple or a Microsoft certificate. A release's `SHA256SUMS` and
GitHub's build provenance (`gh attestation verify`) say that a file is the one the release
workflow built. A browser marks what it downloads, and macOS and Windows then refuse to run it
until the user allows it; `curl` leaves no such mark, which is why the README downloads with it.
Windows with Smart App Control on is reported to refuse a program that is not signed however it
arrived: there, run the Linux build in WSL.

## Test it

`make check` runs the unit tests of each package. They need no vCenter and no VCF Automation: the
packages' servers are made in the tests.

`make test` runs the built installer, whole, in the scenarios of
[`../test/installer`](../test/installer). For `addon`: each way on a Supervisor that has nothing,
that way, the other way or both; upgrades; the wait for each cluster's add-on, and an install
whose check finds something missing or unreadable; `--status` with clusters and users' toolboxes;
`--remove` of either way and of both, with what it deletes, what it leaves to VKS and vCenter, and
each thing that can be left behind; a private registry; several Supervisors. For `plugin`: a first
install, replacing an installed plugin, publishing to some organizations or to all, the check of
what was published, `--status`, `--remove`, and a caller's own access token.
For both: the questions asked on a terminal and what is said without one, trusting a CA by its
fingerprint, Ctrl-C, and what the server refuses. `fakes.py` there is the vCenter with its
Supervisors, and the VCF Automation: the Supervisor there does what VKS does with the add-on's
registration, as far as the installer reads it. The builds in `dist/test` are for these tests: they differ
from a release's in one thing, that their waits between tries take no time. CI runs the scenarios
with the build of each system, on that system.
