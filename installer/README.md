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

What a run was asked for goes to standard output: the report of `--status`, and the line an
install or a remove ends with. What it does on the way goes to standard error: each step, each
wait, its questions, and what went wrong. A call that vCenter, the Supervisor or VCF Automation
refuses is one line: what the run could not do, the HTTP status, and the message in the reply. A
run that stops after its first change says what it leaves, and to run it again.

An install waits where vCenter needs time: up to 15 minutes for the Supervisor to configure the
service; while vCenter still checks a new version's signature; for up to 5 minutes while vCenter's
service account for the service is not ready; for up to 10 minutes while it still deletes the
vSphere Namespace the service had before, as it does straight after a `--remove`; and for a minute
if it reports a service just installed in ERROR, which can pass. The check an install ends with
waits up to 10 minutes for VKS to have the add-on ready. A remove waits up to 5 minutes at a time
for what it deletes to be gone, a minute for the Supervisor to start deleting the service's vSphere
Namespace, and 10 for that to end. Each limit is time, not tries: a slow answer counts against it,
and only what is being read when the time is up is still read to its end. While an install waits
for the service, a vCenter that refuses to say how the service is ends the wait at once, and one
that does not answer, after a minute.

What cannot be read is not taken for nothing. A list that vCenter, the Supervisor or VCF Automation
answers in another form than a list ends an install or a remove before it changes anything, and
`--status` says what it could not read. A remove deletes only what it read, asked about and can
show is VKS Terminal's, each object by its ID:
[the add-on's README](../addon/README.md#status-and-remove) has the rules.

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
installs only what it is given, with `--files DIR`: the folder that holds `supervisor-service.yaml`
or `addonrepository.yaml` for `addon`, and the plugin zip, `vks-terminal-VERSION.zip`, for `plugin`.

The builds are not signed with an Apple or a Microsoft certificate. A release's `SHA256SUMS` and
GitHub's build provenance (`gh attestation verify`) say that a file is the one the release
workflow built. A browser marks what it downloads, and macOS and Windows then refuse to run it
until the user allows it; `curl` leaves no such mark, which is why the README downloads with it.
Windows with Smart App Control on is reported to refuse a program that is not signed however it
arrived: there, run the Linux build in WSL.

## Test it

`make check` runs the unit tests of each package. They need no vCenter and no VCF Automation: the
packages' servers are made in the tests, and the tests of what a remove may delete, of what counts
as the add-on's, and of the plugin's checks (`review_test.go`) write each reply themselves.

`make test-build` runs this machine's build as far as it goes without a vCenter: its version and
the licences in it. CI does the same with the build of each system, on that system, and asks each
for its help, except the build for macOS on Apple silicon (`Darwin_arm64`). That one is untested: CI
builds it but does not run it, because GitHub has too few of those runners.

A whole install, status or remove needs a vCenter with a Supervisor and VKS, and a VCF Automation
for the plugin. The repository has no stand-in for them, so nothing here or in CI runs one: try a
change to what the installer does against a lab before it is released.
