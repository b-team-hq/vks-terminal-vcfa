# Install from a private registry

Every release from 0.11.0 on is also an imgpkg bundle, `ghcr.io/b-team-hq/vks-terminal/release:<version>`.
It holds the GitHub release's files (the installer for each system, the portal plugin zip, `supervisor-service.yaml`,
`addonrepository.yaml` and `SHA256SUMS`), and its ImagesLock lists, by digest, everything a
Supervisor, its clusters and the toolbox pods pull:

- the toolbox image for each Kubernetes minor version that the release pins
  ([toolbox-images.json](../toolbox-images.json)),
- vks-terminal-auth, of the same toolbox version,
- the add-on catalog, itself an imgpkg bundle, which imgpkg copies along with it.

The portal plugin starts a toolbox image by its digest, never by its tag, so the copy on your
registry is the same image the release tested.

## What you need

- [imgpkg](https://carvel.dev/imgpkg/) 0.49 or later, on a machine that can reach ghcr.io and on one
  that can reach your registry (one machine, if it reaches both).
- A registry the Supervisor and the VKS clusters can pull from, with a project such as `vks-terminal`
  that you can push to. The Supervisor must trust its certificate, as for any image it pulls.
- Below, `REGISTRY` is that registry and its path prefix, such as `registry.example.com` or
  `registry.example.com/mirror`, and `VERSION` is the release, such as `0.11.0`.

## 1. Copy the release to a tarball

On a machine that reaches ghcr.io:

```bash
imgpkg copy -b ghcr.io/b-team-hq/vks-terminal/release:VERSION --to-tar vks-terminal-VERSION.tar
sha256sum vks-terminal-VERSION.tar > vks-terminal-VERSION.tar.sha256
```

imgpkg writes the tarball on your machine, so no release publishes a checksum for it: the file above
is yours, to check the copy once you have moved both files (`shasum -a 256` on macOS, for both
commands). What the tarball holds is checked by digest as imgpkg copies it. The release's
`SHA256SUMS` is for the files of the GitHub release, which step 3 unpacks.

## 2. Copy it to your registry

On a machine that reaches your registry (`docker login REGISTRY` first; imgpkg reads its login):

```bash
sha256sum -c vks-terminal-VERSION.tar.sha256
imgpkg copy --tar vks-terminal-VERSION.tar --to-repo REGISTRY/vks-terminal/vks-terminal
```

imgpkg puts the bundle and every image in it into that one repository, by digest. That is the
repository the toolbox images come from: `REGISTRY/vks-terminal/vks-terminal@sha256:...`.

## 3. Give the catalog its tag

The Supervisor registers the add-on catalog by a tag, `stable`, that each release moves; a
registration can never change once made. imgpkg copies by digest and keeps no tag but the
bundle's own, so push the catalog to its own repository under that tag:

```bash
imgpkg pull --recursive -b REGISTRY/vks-terminal/vks-terminal:VERSION -o vks-terminal-VERSION
imgpkg push -b REGISTRY/vks-terminal/catalog:stable -f vks-terminal-VERSION/.imgpkg/bundles/sha256-*
imgpkg push -b REGISTRY/vks-terminal/catalog:VERSION -f vks-terminal-VERSION/.imgpkg/bundles/sha256-*
```

The pulled folder now holds the installer for each system and the plugin zip, and its `.imgpkg/images.yml` names
each image on your registry. The catalog pushed this way has the same digest it has on ghcr.io. The catalog holds every released version of the add-on, so the latest
release's catalog serves the earlier ones too.

## 4. Install

From the pulled folder, with `--registry`, the files beside the installer, and the installer for
this machine. On macOS or Linux (imgpkg does not keep the installer's execute bit, so set it):

```bash
cd vks-terminal-VERSION
installer=./install-vks-terminal-vcfa_$(uname -s)_$(uname -m)
chmod +x "$installer"
"$installer" addon --files . --registry REGISTRY
"$installer" plugin --files . --registry REGISTRY
```

On Windows, in PowerShell, from the same folder:

```powershell
.\install-vks-terminal-vcfa_Windows_x86_64.exe addon --files . --registry REGISTRY
.\install-vks-terminal-vcfa_Windows_x86_64.exe plugin --files . --registry REGISTRY
```

Releases up to 0.12.0 hold the script installers instead (`install-addon`, `install-plugin` and
their PowerShell versions): run those as that release's copy of this page says.

`--registry` changes where things are pulled from, and nothing else. Every `ghcr.io/<owner>/<path>`
becomes `REGISTRY/<path>`, and a digest stays as it is:

| Who pulls | From ghcr.io | From your registry |
| --- | --- | --- |
| The Supervisor and the clusters: the add-on catalog | `ghcr.io/b-team-hq/vks-terminal/catalog:stable` | `REGISTRY/vks-terminal/catalog:stable` |
| Toolbox pods (the portal plugin starts them) | `ghcr.io/b-team-hq/vks-terminal/vks-terminal@sha256:...` | `REGISTRY/vks-terminal/vks-terminal@sha256:...` |

`addon` writes the catalog's address into what it installs; `plugin` writes the registry into the
plugin's `assets/config.json`, and the page rewrites the toolbox image's repository with it.

A toolbox image of your own (`plugin --toolbox-image`, see
[portal/README.md](../portal/README.md)) is the exception: it is pulled exactly as you named it,
and `--registry` does not move it. Copy it to a registry the Supervisor can reach yourself, and
name it there.

## Upgrade

Repeat steps 1 to 4 for the new release. Step 3 moves `catalog:stable` to the new catalog, which the
Supervisor fetches again on its own; `addon` then moves the clusters to the new version, and
`plugin` replaces the plugin.

## Switch an installation to your registry

A Supervisor that has the add-on from ghcr.io keeps fetching the catalog from there: its registration
cannot change. Remove it first (`addon --remove`), then install again with `--registry`. Installing
the same version again with `--registry` changes nothing, and says so.

The remove takes the add-on off every cluster, and each cluster's settings for it with it: keep a
copy of an AddonConfig you changed, such as one with group bindings, and apply it again after the
install. It also deletes every user's toolbox; users get a new one from the page.
[What a remove deletes](../addon/README.md#status-and-remove).
