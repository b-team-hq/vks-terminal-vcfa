# The vks-terminal add-on

A VKS add-on that turns VKS Terminal on for a cluster: the VKS Terminal page offers a terminal only
on clusters that have it, and starts toolbox pods from the image repository it names. It can also
bind VCF Automation groups to cluster roles. It comes from VKS Terminal's own add-on catalog, which
VKS 3.7 and later accept next to their built-in one.

## One way per Supervisor

`install-vks-terminal-vcfa addon` (the installer of a release, downloaded as in the
[quickstart](../README.md#quickstart); its source is in [installer](../installer/README.md)) puts
the add-on on a Supervisor one of two ways, never both. Below, `addon` stands for that command:

| Way | Clusters with the add-on |
| --- | --- |
| `addon` (the [quickstart](../README.md#quickstart)): the [VKS Terminal Supervisor Service](supervisor-service/) | Every VKS cluster, except one labelled `vks-terminal=disabled` |
| `addon --per-namespace [--enable NS]...`: the catalog's registration, and an AddonInstall per vSphere Namespace | Clusters labelled `vks-terminal=enabled`, in a vSphere Namespace with an AddonInstall |

With both, neither way controls a cluster's add-on, so `addon` refuses the second.
`--status` shows which way a Supervisor has, with everything the add-on has there, and `--remove`
takes it off: see [Status and remove](#status-and-remove). Installing by hand checks
nothing: run `--status` first. `addon` needs a vSphere administrator, and nothing installed beside
it, on macOS, Linux or Windows; `--help` lists its options, which are the same on every system.

An install is for one Supervisor. It ends once every cluster the add-on is for has it Ready, ten
minutes at most, and shows what `--status` shows. It fails, with the add-on installed, if
something an install makes is not there or cannot be read: a cluster that cannot get the add-on,
such as one whose Kubernetes is older than the release supports, is such a failure, and the run
names it. A cluster that is still being made counts too: the install waits for it, and fails if it
has no add-on after the ten minutes. Run `addon --status` once the cluster is there.

The Supervisor Service is not signed, so vCenter installs it as unverified, once the installer has
asked. Every cluster runs the service's version: a later release's `addon` upgrades the service,
and every cluster moves.

For your own registry, [release](#release-it-by-hand) to it. Then `make supervisor` with the same
`DOMAIN` and `PULL` makes both ways' files in `dist`, and `addon --files dist` uses them.

### A Supervisor with a DNS name and a certificate of its own

`addon` signs in to the Supervisor at the address vCenter has for its API endpoint. Where the
endpoint was given a DNS name and a certificate for that name alone, as one from a public CA is (it
signs none for a private address), no CA verifies the certificate at the address, and `addon` stops
before it signs in, naming what the certificate is for. Say where to reach the endpoint:

```
install-vks-terminal-vcfa addon --supervisor-address supervisor.example.com
```

`--supervisor-ca FILE` names the CA that signs that certificate, as PEM, if it is neither
`--ca`'s, nor one this machine trusts, nor in vCenter's CA list; the endpoint is then verified by
that CA alone. Both options are for one Supervisor and for one run: `--status` and `--remove` take
them too, and with more than one Supervisor in vCenter, `--supervisor` as well. They change
nothing on the Supervisor, in vCenter or in the clusters.

## Status and remove

`addon --status` changes nothing. It writes to standard output, for each Supervisor:

| What | Where it is |
| --- | --- |
| The Supervisor Service and its versions | vCenter's list of Supervisor Services, and the Supervisor |
| The add-on's registration: its AddonRepository, AddonRepositoryInstall and AddonInstalls | The service's vSphere Namespace (`svc-vks-terminal-...`), or `vmware-system-vks-public` and each vSphere Namespace that was enabled |
| Each cluster the add-on is for, or that has something of it: its label, its ClusterAddon with the release, its AddonConfig, and the settings ConfigMap the page reads | The cluster's vSphere Namespace |
| Users' toolboxes: their pods and ConfigMaps | The clusters' vSphere Namespaces |
| VKS's own objects for the catalog, vCenter's own for the service, and the Supervisor's for the images that toolboxes pulled | `vmware-system-vks-public`, `vmware-system-supervisor-services`, the vSphere Namespaces |

It does not read inside a cluster, where the add-on's package makes the role bindings for
[groups](#give-groups-rights-in-a-cluster): VKS takes those out before it deletes a cluster's
ClusterAddon, so a ClusterAddon that is gone stands for them. What the Supervisor does not let the
administrator read, the list says. The portal plugin is the other half:
`install-vks-terminal-vcfa plugin --status`.

`addon --remove` is for one Supervisor. It first reads everything above. If it cannot read
something it decides by, such as users' toolboxes or the clusters' add-ons, it stops there and
changes nothing: what it cannot read may be there. Then it asks once, naming the Supervisor and
its vCenter, how many clusters and toolboxes it is about, and what is lost: **every user's running
toolbox work stops, the files in their toolboxes are deleted for good, and each cluster's settings
for the add-on go, custom group bindings included.** Back up what is needed first. On a yes, it:

1. deletes users' toolbox pods, so that the tokens in them go first;
2. takes the way off the Supervisor: it uninstalls the Supervisor Service, or deletes the
   AddonInstalls and the registration;
3. waits until VKS has taken the add-on off every cluster, five minutes at most. That deletes each
   cluster's AddonConfig with it, so **a cluster's own settings, such as its group bindings, do not
   come back with a later install**: keep a copy of an AddonConfig you changed
   (`kubectl get addonconfig my-cluster-vks-terminal -n my-namespace -o yaml`);
4. deletes what VKS leaves: every user's toolbox ConfigMap, any pod made meanwhile, and an
   AddonConfig or settings ConfigMap that did not go with its cluster's add-on. A cluster that has
   its ClusterAddon still keeps both, and the run names it as left;
5. waits until the Supervisor has deleted the service's vSphere Namespace, and deletes the service
   from vCenter, unless another Supervisor has it or `--keep-service` was given;
6. reads everything again. If anything of VKS Terminal's own is left, it names it, with the reason,
   and fails: run it again once the cause is fixed.

It deletes only what it can show is the add-on's, and only the object it read:

- A toolbox is what the page makes: a pod or ConfigMap named `CLUSTER-toolbox-USER` with the
  add-on's labels for that name and cluster, and the user the page writes on it. A cluster's
  settings ConfigMap is the add-on's if it holds the add-on's version and image repository, and an
  AddonConfig if it is for the add-on's definition, or has the add-on's label, for that cluster.
- Anything else that has the add-on's label or such a name is shown apart, as "not shown to be VKS
  Terminal's", by `--status` and `--remove`, and is left: it is not counted as the add-on's, and is
  no failure.
- A catalog (AddonRepository) that offers the add-on beside other packages is its owner's: it and
  its AddonRepositoryInstall are shown and left, the question says so, and an install does not
  register the add-on a second time beside it.
- Every delete names the object's ID, so one that was deleted and made again under the same name
  since the run read it is left, and said. A delete is sent once; the wait for it only reads.

VKS's, vCenter's and the Supervisor's own objects are theirs to delete, and VKS does so within
minutes: the run shows them, and does not count them as left. With both ways on a Supervisor,
`--remove` asks about each, and users' toolboxes stay while one way does. With several Supervisors
and no `--supervisor`, it takes the one that has the add-on, and asks which if more than one does;
Enter there names none, and ends the run. With nothing installed it checks all the same, which
finds what a remove that was cut short left: it asks before it deletes that, and what it finds
only after it asked, or without having asked, it names and leaves for the next run.

## Turn it on for a cluster

With the per-vSphere-Namespace way:

1. Once per vSphere Namespace, unless `addon --enable` added it, set the vSphere Namespace
   in [`vsphere-namespace/addoninstall.yaml`](vsphere-namespace/addoninstall.yaml) and apply it.
2. Label the cluster. Its ClusterAddon `my-cluster-vks-terminal` turns Ready, and the VKS Terminal
   page offers a terminal. `--overwrite` lets the label change a cluster that was labelled
   `vks-terminal=disabled` before:

   ```bash
   kubectl label cluster my-cluster -n my-namespace vks-terminal=enabled --overwrite
   ```

## Turn it off for a cluster

Either way, label the cluster `vks-terminal=disabled` (with `--overwrite` if it was `enabled`). The
add-on comes off, and the example AddonConfig with it:

```bash
kubectl label cluster my-cluster -n my-namespace vks-terminal=disabled --overwrite
```

## Move a cluster to a new version

With the Supervisor Service, upgrade the service. With the per-vSphere-Namespace way, a cluster
keeps its version until its next Kubernetes upgrade. To move it now, pin its vSphere Namespace's
AddonInstall to the new version (`kubectl get addonreleases -A | grep vks-terminal` lists them),
which moves every cluster the AddonInstall selects:

```bash
kubectl patch addoninstall vks-terminal -n my-namespace --type=merge -p \
  '{"spec":{"releaseFilter":{"ref":{"name":"vks-terminal.example.com.1.2.3","namespace":"vmware-system-vks-public"}}}}'
```

Then wait until every cluster it selects has moved: each cluster's ClusterAddon
`<cluster>-vks-terminal` names the new release and is Ready (`kubectl get clusteraddons -n
my-namespace`). Only then remove the pin; removing it earlier can leave a cluster where it was:

```bash
kubectl patch addoninstall vks-terminal -n my-namespace --type=json \
  -p '[{"op":"remove","path":"/spec/releaseFilter"}]'
```

## Give groups rights in a cluster

VCF Automation's `edit-<id>-<project>@<id>.net` group is cluster-admin in its VKS clusters already.
For other groups, set `{group, clusterRole}` pairs, with `namespace` to limit one to a namespace, in
[`vsphere-namespace/addonconfig.yaml`](vsphere-namespace/addonconfig.yaml) and apply it.
`kubectl auth whoami` in a toolbox shows a user's groups as the cluster sees them.

Changing the entries, or upgrading from 0.11.0 or earlier, which made one binding per entry
(`vks-terminal:<cluster role>:<group>`), takes no access away in between: kapp creates and updates
the new bindings first and deletes the bindings that are no longer needed after that
([`cluster/kapp-config.yaml`](cluster/kapp-config.yaml)). `./test-rbac` checks what
[`cluster/`](cluster) renders; it needs ytt and jq.

## Values

| Value | Default | Meaning |
| --- | --- | --- |
| `rbac.bindings` | `[]` | `{group, clusterRole[, namespace]}` entries. The entries without `namespace` make one ClusterRoleBinding `vks-terminal:<cluster role>` per cluster role, and the entries with it one RoleBinding `vks-terminal:<cluster role>` per cluster role in each namespace (which must exist). Each binding lists every group given its role there, exactly as written, once. No group name is part of a binding's name, so two groups can never share or overwrite a binding. Kubernetes' own `system:` groups are refused: `system:authenticated`, for one, is every user and service account of the cluster. Bind `cluster-admin` only to a group whose members you would make cluster administrators. |
| `toolbox.imageRepository` | `<PULL>/vks-terminal/vks-terminal` | The toolbox images ([vks-terminal-toolbox](https://github.com/b-team-hq/vks-terminal-toolbox)) |
| `toolbox.idleHours` | `8` | Hours after which a user's toolbox pod ends by itself when nobody is connected to it and nothing runs in it. Its files go with it; opening the terminal makes a new one. `0`: never. |
| `toolbox.busyHours` | `24` | Hours after which a toolbox pod still running something (a job, a forgotten `k9s` or `watch`) ends by itself, counted from when anyone was last connected. `0`: never. |

VKS also makes ConfigMap `<cluster>-vks-terminal` in the cluster's vSphere Namespace, with
`imageRepository`, `idleHours`, `busyHours` and `addonVersion`: the switch and settings the page
reads, as the signed-in user. A toolbox pod keeps the hours it was made with; a change applies to
pods made after it.

## Release it by hand

A [VKS Terminal release](../README.md#release-a-version) does this from GitHub Actions. By hand,
with make, gzip, base64 and the [Carvel](https://carvel.dev) tools ytt, kctrl, kbld and imgpkg,
raise [`../VERSION`](../VERSION), then:

```bash
make release DOMAIN=example.com PULL=registry.example.com [PUSH=127.0.0.1:5000] [FIRST=yes]
```

| Variable | Meaning |
| --- | --- |
| `DOMAIN` | Your DNS domain: the package is `vks-terminal.<DOMAIN>`. It cannot change once a catalog is published. |
| `PULL` | The registry as the Supervisor and clusters reach it, with the toolbox images as `vks-terminal/vks-terminal:<Kubernetes minor>-<version>`. |
| `PUSH` | The registry to push to, if not `PULL`. Plain HTTP works for `127.0.0.1`. |
| `FIRST` | `yes` for the first release only, which starts the catalog. |

Each release adds its version to the catalog, `vks-terminal/catalog`, and moves its `stable` tag;
VKS lists the new version within about ten minutes. The catalog only grows: a released version is
never rendered again, and a release that cannot pull `stable` stops. If `stable` is lost, the
newest `<version>` tag holds the same catalog. A release pushes tag `<version>` first, then
`stable`; if it stopped between the two, `make promote` (same variables) pushes that version's
catalog as `stable`. It does nothing if `stable` has the version already, and refuses if `stable`
holds a package the version's catalog lacks, such as a newer release. The release workflow runs it
when it is re-run. `make render` renders this version without a registry.

## Files

| Folder | What it holds |
| --- | --- |
| [`build/`](build/) | The build's inputs, its helper and kctrl's push settings |
| [`cluster/`](cluster/) | The ytt templates kapp-controller renders in the cluster |
| [`package/`](package/) | One version's Package, PackageMetadata and AddonConfigDefinition |
| [`supervisor/`](supervisor/) | The catalog's registration, for the per-vSphere-Namespace way |
| [`supervisor-service/`](supervisor-service/) | The Supervisor Service's contents, for every cluster |
| [`vsphere-namespace/`](vsphere-namespace/) | The AddonInstall for a vSphere Namespace, and an example AddonConfig |

## Status

Tested on VCF 9.1.2 with VKS 3.8.1: both ways, each refused while the other was on; turning a
cluster on and off; `--status` and `--remove`; a group binding; and moving a cluster to a new
version. Not tested: a cluster moving at a Kubernetes upgrade, a vCenter with more than one
Supervisor, and a binding for a group a real user is in.
