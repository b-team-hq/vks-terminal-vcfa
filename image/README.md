# Toolbox images

The container images toolbox pods run: one per Kubernetes minor version, with every CLI built in,
so nothing is downloaded or installed when a pod starts. Each is tagged with its Kubernetes minor
version and VKS Terminal's version ([../VERSION](../VERSION)), such as `vks-terminal:1.36-0.7.0`,
and the portal plugin of the same version asks for it. [../docs/toolbox.md](../docs/toolbox.md)
says what an image holds.

A [VKS Terminal release](../README.md#release-a-version) builds, tests and publishes them. Build
them yourself to change them.

## Before you start

| You need | For |
| --- | --- |
| podman (Linux, or a podman machine on macOS) and make | Building and testing |
| More than 14 GB free on disk, even for one image: the build keeps every CLI set twice (aqua's downloads and its copies) | Building |
| [aqua](https://aquaproj.github.io) | Updating the CLIs |

## Build the images

```bash
make                                                            # every image: vks-terminal:1.34-<version> … 1.37-<version>
make 1.36                                                       # one image
make REPOSITORY=registry.example.com/vks-terminal/vks-terminal  # tagged for a registry
```

`make` first builds vks-terminal-auth from [`../auth`](../auth/README.md), as the image
`vks-terminal-auth:<version>`, and each image carries that build. A change to `../auth` is in the
next images you build.

## Test the images

```bash
make test        # every image
make test-1.36   # one image
```

Each test starts the image as the VKS Terminal page starts it: user 1000 without privileges, a
read-only root filesystem, writable `/var/lib/vks-terminal`, `/home/toolbox` and `/tmp` only, no
network, and the settings in [`tests/settings`](tests/settings) (neutral values and two test
CAs). Once the image says `vks-terminal: ready`, [goss](https://github.com/goss-org/goss) checks it
from inside:

| Tests | Check |
| --- | --- |
| [`tests/clis.yaml`](tests/clis.yaml) | Every CLI runs, and kubectl is the tag's version |
| [`tests/kubeconfig.yaml`](tests/kubeconfig.yaml) | `vks-terminal-kubeconfig` keeps the context and namespaces that kubectl set |
| [`tests/licenses.yaml`](tests/licenses.yaml) | VKS Terminal's licence and notice, every CLI's licence, and the Ubuntu packages' copyright files |
| [`tests/scanners.yaml`](tests/scanners.yaml) | The dpkg records scanners read |
| [`tests/git.yaml`](tests/git.yaml) | git clones, commits and pushes, its credential cache stays in memory, and ssh's agent and keys work |
| [`tests/shell.yaml`](tests/shell.yaml) | What a user's shell needs and shows: the login shell's first lines, `toolbox info`, bash completion, and the commands the page's shell command uses |
| [`tests/start.yaml`](tests/start.yaml) | What `toolbox start` leaves: the CA bundle, kubectl's context, the environment, and that the image is for its tag's Kubernetes version |

The image then starts twice more, without its writable volumes and with settings whose cluster CA
is not a certificate ([`tests/bad-settings`](tests/bad-settings)), and must say `vks-terminal:
install failed` each time.

## Build with a published vks-terminal-auth

To skip building `../auth`, name a vks-terminal-auth image, such as a release's, by digest. (A
release builds `../auth` in each image's job instead, in a job that may not publish; the build is
reproducible, so the binary is the one the release publishes.)

```bash
make AUTH_IMAGE=ghcr.io/b-team-hq/vks-terminal/vks-terminal-auth@sha256:…
```

## Update the CLIs

[aqua](https://aquaproj.github.io) installs the CLIs when an image is built, from the sets in
[`clis/`](clis/): [`clis/all/aqua.yaml`](clis/all/aqua.yaml) for every image, and
`clis/1.34/aqua.yaml` to `clis/1.37/aqua.yaml` for one Kubernetes version. The comment next to each
CLI says which version line it follows ([which versions](../docs/toolbox.md#which-versions)).

1. From this folder, take the new releases. `aqua update` asks GitHub's API; set `GITHUB_TOKEN` if
   it hits the rate limit.

   ```bash
   export AQUA_POLICY_CONFIG=$PWD/clis/aqua-policy.yaml # lets aqua use clis/aqua-registry.yaml
   aqua -c clis/all/aqua.yaml update                    # the latest-release CLIs, and the registry
   aqua -c clis/1.36/aqua.yaml update -r                # the registry, for each Kubernetes version's set
   ```

2. `aqua update` leaves a package with a `version:` field alone: such a package follows a version
   line. Set it by hand to that line's newest patch release.
3. Write the checksums of each set that changed:

   ```bash
   aqua -c clis/1.36/aqua.yaml update-checksum --prune
   ```

4. Take the licence files of the versions the sets now name, which the image carries next to each
   CLI. CI checks them; the build stops at a CLI that has none.

   ```bash
   licenses/update
   ```

5. Check the sets against their tests and the guide, which CI does too, before any build:

   ```bash
   tests/check-clis
   ```

   A new CLI needs a line in the list in `licenses/update`, a test in `tests/clis.yaml` that runs it,
   and a place in [the tools](../docs/toolbox.md#the-tools); a CLI taken out leaves none of them.

6. Review the diff of the `aqua.yaml`, `aqua-checksums.json` and `licenses/` files, then `make` and
   `make test`.

When a new VKS catalog moves a version line, update its name and date in three places: the header
of `clis/all/aqua.yaml`, [which versions](../docs/toolbox.md#which-versions), and the
`vks-terminal.catalog` label in the `Containerfile`.

## Add a Kubernetes minor version

1. Copy the newest set, such as `cp -R clis/1.37 clis/1.38`.
2. In `clis/1.38/aqua.yaml`, set the versions of kubectl, antctl and calicoctl for that Kubernetes
   version, and add its row to [which versions](../docs/toolbox.md#which-versions).
3. Write its checksums: `aqua -c clis/1.38/aqua.yaml update-checksum --prune`.
4. Take the licence files of its versions: `licenses/update`.
5. `tests/check-clis`, then `make 1.38` and `make test-1.38`.

`make`, CI and releases build an image for every set in `clis/`.

## Files

| File | What it does |
| --- | --- |
| [`clis/`](clis/) | The CLI sets, each an `aqua.yaml` and its `aqua-checksums.json`. `aqua-registry.yaml` defines antctl and kctrl, which aqua's standard registry lacks; `aqua-policy.yaml` lets aqua use it. |
| [`Containerfile`](Containerfile) | The image, stage by stage |
| [`licenses/`](licenses/) | Each CLI's licence and notice files, and [`update`](licenses/update), which takes them from each CLI's project at the version the sets name (`update --check` compares only) |
| [`Makefile`](Makefile) | Builds vks-terminal-auth, then the images; tests the images |
| [`os/dpkg-status`](os/dpkg-status) | Writes the dpkg records scanners read ([scanning](../docs/security.md#scanning-the-image)) |
| [`os/slices/`](os/slices/) | The Chisel slices for bash-completion and dtach |
| [`overlay/`](overlay/) | Files the image carries as they are: the login shell's setup, and `THIRD-PARTY`, which says where every part's licence is |
| [`tests/`](tests/) | The goss tests, the pod's settings for them, `run`, which tests one image, and `check-clis`, which checks the sets against `clis.yaml`, `licenses/update` and [the guide](../docs/toolbox.md) without building (with its tests, `check_clis_test.py`) |
| [`../auth/cmd/vks-terminal-shell/`](../auth/cmd/vks-terminal-shell/main.go) | `vks-terminal-shell`, which the build checks and builds as it does toolbox, from `../auth` (the build context `auth-source`, which make passes) |
| [`../auth/cmd/vks-terminal-files/`](../auth/cmd/vks-terminal-files/main.go) | `vks-terminal-files`, which writes the files a user uploads from the page; checked and built as `vks-terminal-shell` is |
| [`toolbox/`](toolbox/) | `toolbox`, in Go with no dependencies: `toolbox info` ([what it shows](../docs/toolbox.md#toolbox-info); `toolbox-info` is a link to it) and `toolbox start`, the image's command. The build checks it (`gofmt`, `go vet`, `go test`) and builds it in the Go image `../auth` pins. |
| [`vks-terminal-kubeconfig/`](vks-terminal-kubeconfig/) | `vks-terminal-kubeconfig`, checked and built in the same way ([what it does](../docs/toolbox.md#vks-terminal-kubeconfig)) |
