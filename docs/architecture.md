# How a terminal works

What happens between a click on **Open terminal** and a shell that acts as the signed-in user, and
what the parts expect of each other. To set VKS Terminal up or change a part, start from the
[README](../README.md).

## The parts

| Part | Runs in | What it does |
| --- | --- | --- |
| [add-on](../addon/README.md) | The Supervisor (VKS) | Makes ConfigMap `<cluster>-vks-terminal` in the cluster's vSphere Namespace, with `imageRepository` and `addonVersion`: the switch the page reads. Binds VCF Automation groups to cluster roles in the cluster. |
| [auth](https://github.com/b-team-hq/vks-terminal-toolbox/blob/main/auth/README.md), in vks-terminal-toolbox | The toolbox pod | Keeps the user's portal session token, writes the kubectl contexts, and gets the cluster certificate. |
| [image](https://github.com/b-team-hq/vks-terminal-toolbox/blob/main/image/README.md), in vks-terminal-toolbox | The toolbox pod | Every CLI, and the pod's start (`toolbox start`). |
| [portal](../portal/README.md) | The user's browser | Lists the user's clusters, creates the user's toolbox pod as that user, and runs the terminal. |

## From a click to a shell

1. **The page lists clusters.** vSphere Namespaces come from the CCI API. Clusters
   (`cluster.x-k8s.io`) and the user's toolbox pods come from each vSphere Namespace's Kubernetes
   API, through VCF Automation's proxy (`/proxy/k8s/namespaces/<urn>`). For each cluster the page
   reads ConfigMap `<cluster>-vks-terminal`; a cluster without it gets no terminal. Where the user
   may read it, the page also reads the cluster's ClusterAddon `<cluster>-vks-terminal`
   (`addons.kubernetes.vmware.com/v1alpha1`) and shows its Ready condition as *installed*,
   *installing* or *failed*; on a 403, or with none, it shows *configured*, since the ConfigMap does
   not say whether the add-on has finished installing. The page asks for no right to read it.
2. **The page creates the toolbox pod**, the first time the user opens that cluster, as the
   signed-in user: vSphere Pod `<cluster>-toolbox-<user>` and a ConfigMap of the same name with the
   pod's settings. The image is in the add-on's `imageRepository`, by the digest the plugin was
   built with for the cluster's Kubernetes minor version
   ([toolbox-images.json](../toolbox-images.json)): `spec.topology.version` `v1.36.6+vmware.2`
   gives the image pinned for `1.36`, as `<imageRepository>@sha256:...`. If the provider installed
   the plugin with an image of their own (`plugin --toolbox-image`, in the plugin's
   `assets/config.json` as `toolboxImage`), every toolbox runs that image instead, as it is named:
   whatever the cluster's Kubernetes version, the add-on's repository and a private registry.
3. **The pod starts.** `toolbox start`, the image's command, checks the writable volumes, writes the
   CA bundle (the image's public CAs plus `ca.crt`) and runs `vks-terminal-auth setup`, which
   writes the kubectl contexts. It then prints `vks-terminal: ready`, or, if a volume is not
   writable, `ca.crt` is not a PEM certificate or `vks-terminal-auth setup` fails, why and
   `vks-terminal: install failed`, and stays up as the pod's first process. The page waits
   for one of the two lines in the pod's log.
4. **The page connects.** The terminal is xterm.js on Kubernetes' exec websocket
   (`v4.channel.k8s.io`), through the same proxy, with a TTY. The browser's portal session cookie
   authenticates it.
5. **The page hands over the session.** It gives `vks-terminal-auth token` the user's portal
   session token on standard input ([below](#the-session-token)).
6. **kubectl acts as the user.** Context `portal:<cluster>` gets a cluster certificate through
   `vks-terminal-auth credential`; context `portal:<vSphere Namespace>` uses the token directly
   ([below](#the-kubectl-contexts)).

## The toolbox pod

- **One per user and cluster.** `<user>` is the user's VCF Automation name in lower case, with every
  run of characters other than a-z and 0-9 as one `-`. If that changes the name (`jan.k` becomes
  `jan-k`), or the pod name would pass 63 characters, the name is shortened to fit and ends in 8
  hex digits of the name's SHA-256, so two users never share a pod. Clusters whose names pass 46
  characters get no toolbox.
- **Only the user's own.** Annotation `vks-terminal/user` names the user; the page lists and opens
  only the user's own pods.
- **Checked before it gets the session.** Whoever creates a pod sets its name and annotation, so
  neither proves the pod is the user's toolbox. Before it passes the session token, each time, the
  page checks the pod is the one it checked when the toolbox became ready (the same UID), runs this
  version's image (by digest, in a release) or the provider's own (by digest, always), has one container with the image's own command, no
  environment, hooks, other containers, other volumes or service account token, has its state
  volume in memory, and that its ConfigMap holds the settings the page gave it. A pod that fails
  any of these gets nothing; **Recreate toolbox** replaces it. That includes a pod an earlier
  version of VKS Terminal made.
  The image check is on the pod's spec: a vSphere Pod's `status.containerStatuses[].imageID` is
  not a digest (on VCF 9.1 it reads like `vks-terminal-5345aed…-v28253`), so the page cannot
  check which image the node actually ran. It compares a digest there only where a pod reports
  one.
- **Locked down.** It runs as the image's user (1000), without privileges or capabilities, on a
  read-only root filesystem, with three emptyDir volumes: `/var/lib/vks-terminal` (in memory, 16
  MiB, so the session token and the cluster certificate never reach a disk), `/home/toolbox` (2
  GiB) and `/tmp` (1 GiB), the sizes VKS Terminal for vCenter's pods have. It gets no service account token and no service environment variables
  (`automountServiceAccountToken` and `enableServiceLinks` are false), so kubectl has no
  credential but the user's to fall back on.
- **No reservations.** Its 2 CPUs, 2 GiB of memory and 4 GiB of disk are limits, with zero CPU and
  memory requests: a vSphere Pod's requests become vSphere reservations.
- **Ends by itself when unused.** `toolbox start`, the pod's PID 1, looks at the pod's processes
  (`/proc`) once a minute, and reaps every process handed to it. A process whose parent is 0 is a connection (the page's terminal and commands, or
  a user's own `kubectl exec`); each dtach shell and the shell at its prompt are what an unused
  toolbox has; anything else (a job under the shell, or one handed to PID 1 with `nohup` or `&`)
  is work. After `toolbox.idleHours` (8) with no connection and no work, or `toolbox.busyHours`
  (24) after the last connection even with work, it runs `vks-terminal-auth forget`, hangs up the
  shells, logs `vks-terminal: ended …` and exits 0. The pod's `restartPolicy` is `OnFailure`, so
  that ends it for good (Succeeded), while a crash restarts the container with the files. The pod
  cannot delete itself (it has no service account token), so the ended pod stays listed, as
  "Ended (unused)", until the user opens the terminal again or removes it. The hours come from the
  add-on through the page, in the ConfigMap's `toolbox-idle.env` (`IDLE_HOURS='8'` and
  `BUSY_HOURS='24'`, digits only; toolbox start reads it, never runs it, and a file with any other line
  turns the end off). That key is the one the check above leaves out: it only says when the pod
  ends itself, which a user who can exec into it can bring about or put off anyway, and a pod keeps
  the hours it was made with when the add-on's change. A pod without the file (VKS Terminal for
  vCenter's, whose server deletes its pods) never ends by itself. Whether an ended vSphere Pod
  stops counting against the namespace's limits is inferred, not checked.
- **Replaced when it has ended.** A pod that has ended (Failed, for example evicted for lack of
  memory, or Succeeded, as an unused one does) never runs again, so opening the terminal replaces
  it, with new files.
- **Part of the cluster.** Deleting the cluster deletes the pod.
- **Kept when it is out of date.** A pod made by an earlier VKS Terminal version, or that runs
  another image than the page would start now (the cluster moved to another Kubernetes minor
  version, or the plugin to another registry or to another toolbox image of the provider's own), keeps running with the user's files and shell. The
  page never replaces it by itself: the cluster list marks it "out of date", and **Recreate
  toolbox** updates it. Until then, one that fails the check above gets no session, and the
  terminal says why.
- **No administrator kubeconfig.** The page reads only the cluster's API server address and CA from
  the cluster's kubeconfig Secret, and keeps nothing else of it.

## The shell

- **It outlives the connection.** The page runs `bash -l` under `dtach`, one per user
  (`/tmp/vks-terminal/<user>` in the pod). Leaving the page or losing the connection leaves the
  shell running; opening the terminal again returns to it, until the user types `exit`.
- **One program starts it.** The command of every terminal connection is the toolbox image's
  `vks-terminal-shell USER ROWS COLS` ([`auth/cmd/vks-terminal-shell`](https://github.com/b-team-hq/vks-terminal-toolbox/blob/main/auth/cmd/vks-terminal-shell/main.go), in vks-terminal-toolbox):
  no script, and nothing in the exec address but the name and the size. The page first asks the
  pod once whether it has the program (`vks-terminal-shell --version`); a toolbox from before it
  gets the script that did the same job, with `ps`, `setsid` and `stty`. VKS Terminal for vCenter
  runs the same program, the same way.
- **The command sets the size.** In a vSphere Pod the exec protocol's size messages do not work:
  the first is ignored (the shell stays 80x25) and the second stops all further input while the
  connection stays open. So the page sends none: the command that starts the shell sets its rows
  and columns (from 2 by 10 up to 1000 by 1000). When the terminal changes size, the page waits half
  a second for it to settle and connects again at the new size, back to the same shell.
- **Returning redraws the screen.** Returning to a shell, the command first ends that shell's
  other clients (a dropped connection leaves its exec process running). It finds them in `/proc`,
  by their exact command line, and tells the shell's own dtach (the one that holds the socket's
  listening end) from them. It then sets the shell's terminal one row short, waits until the
  shell's programs have taken that change (their SIGWINCH is no longer pending, not a guessed
  time), and attaches at the full size. That size change, a real one whatever the size was
  before, makes the shell, or a full-screen program such as k9s, redraw.
- **It stays connected.** VCF Automation closes an exec connection after about 150 seconds
  without traffic (close code 1001, "Connection Idle Timeout"). The page sends an empty stdin frame
  (no keystroke) every 30 seconds, and reconnects up to three times in a row when a connection
  drops anyway (a sleeping laptop, a paused background tab). Keys typed while a connection opens
  are sent once it is open.
- **Emoji fit.** The terminal uses Unicode 11 character widths, so emoji such as k9s's take the two
  cells programs in the pod expect, and falls back to the system's emoji font for them.
- **It signs out when left alone.** After 30 minutes without a keystroke, the page disconnects and
  has the pod forget the session token ([below](#the-session-token)). The shell keeps running;
  **Reconnect** returns to it. Output alone does not count as use.
- **It signs out when the shell ends** (`exit`), once the pod confirms that it did
  ([below](#the-session-token)), and says so; the pod and its files stay. A connection that only
  dropped signs nothing out: the shell may still be at work. When the page gives up reconnecting it
  says the pod may still hold the session, and that **Remove toolbox** ends it.
- **The buttons.** **Reconnect** returns to the user's shell (the pod keeps running). **Recreate
  toolbox** makes a new pod with the current settings; its shells and files are lost. **Remove
  toolbox** has the pod forget the session token (best effort), then deletes the pod and its
  ConfigMap, with the files, the shell and the session, for every tab. It is the one way to end a
  toolbox by hand.
- **No sign-out button.** Credentials live in one place here, the pod: VKS Terminal keeps no
  sign-in of its own, and the page passes the pod the portal session the user is signed in with.
  So deleting the pod ends everything VKS Terminal holds, and a button that only signed the toolbox
  out would add nothing: the page would hand the next connection the same portal session. Signing
  out of the VCF Automation portal is the real sign-out. (The vCenter flavor's server keeps a
  sign-in of its own that could supply a new pod, so there one button does both: **Sign out and
  delete toolbox**.)

A login shell first shows `toolbox info --brief`: the cluster, its vSphere Namespace and
Kubernetes version, when the toolbox ends by itself (if it does), and a pointer to `toolbox info`,
which describes the toolbox as YAML or JSON: the cluster, kubectl's contexts, and the CLIs with
their versions ([toolbox info](https://github.com/b-team-hq/vks-terminal-toolbox/blob/main/docs/toolbox.md#toolbox-info)).

## Uploads

**Upload files**, or files dropped on the terminal, go to `vks-terminal-files put`
([`auth/cmd/vks-terminal-files`](https://github.com/b-team-hq/vks-terminal-toolbox/blob/main/auth/cmd/vks-terminal-files/main.go), in vks-terminal-toolbox) over an exec websocket of
its own, as the user, like every other command the page runs. The page first checks the pod again
(`ToolboxPod.verify`, as before it passes the session token), so a pod someone else made never
gets a file, and asks the pod once whether it has the program (`vks-terminal-files --version`).

The command takes nothing in its arguments, which VCF Automation's proxy would mangle. Standard
input carries a header, one line of JSON (`{"dir": …, "replace": …, "files": [{"name": …, "size":
…}]}`), then the files' bytes one after another, exactly as many as the header says, since the
exec cannot close standard input. It answers on standard output, a line of JSON each time:
`ready` (send the bytes), `done` with the files saved, or an `error` with a `code`: `exists` (the
page asks, then sends the upload again with `replace`), `space`, `name`, `bad`, `stopped` or
`write`. With `"check": true` in the header it only checks, answers at once and reads no bytes:
VKS Terminal for vCenter's server asks that before it takes a file from the browser. The page
reads each file from disk in 64 KiB pieces and waits whenever the browser holds more than 1 MiB
unsent, so a file of any size never sits whole in memory, and the progress bar follows what has
gone out.

In the pod, every path goes through an `os.Root` on the home folder: no name, `..` or symlink
reaches outside it. A name is one file name (no `/`, not `.` or `..`, no control characters, at
most 255 bytes); the folder is relative to the home folder, and missing folders are made. Before
the first byte it checks that the files fit, in the volume's free space and in what is left of the
home folder's 2 GiB limit (Kubernetes evicts a pod whose emptyDir outgrows its limit). Each file is
written under a temporary name in its folder, synced, then given its name: a rename with
`replace`, otherwise a hard link, which fails rather than replace a file someone made meanwhile.
A file cut short, or no byte for two minutes, removes the unfinished file; files finished before
it stay.

## The session token

- **The page keeps it current.** While the terminal is connected, the page gives the pod's
  `vks-terminal-auth token` the user's portal session token on standard input, once on each
  connection and again whenever the portal has renewed it. Every 30 seconds it checks; a token due
  to expire within five minutes is first renewed through the portal.
- **The pod keeps it in a file.** `vks-terminal-auth token` takes one line of at most 64 KiB and
  saves it as `/var/lib/vks-terminal/portal-token`, mode 600. The token is never in an address or a
  command line.
- **The pod forgets it.** When the user leaves the page, removes the toolbox, or types nothing for
  30 minutes, the page runs `vks-terminal-auth forget` in the pod, which removes the token and the
  cached cluster certificate. A token on its way to the pod lands first, never after. Both contexts
  then stop working until the terminal connects again.
- **Unless another tab has the toolbox.** Tabs share the user's shell, and the one that connected
  last has it: the terminal in the earlier one ends as if the shell had. So when its terminal ends, a
  page runs `vks-terminal-auth release` instead. Each token comes with the connection it is for, in
  `$VKS_TERMINAL_ATTACHMENT`: a name the tab made up, and a number that counts up. `release` does
  what `forget` does only if the shell's dtach no longer answers and no other tab, or later
  connection of this one, has given a token since; it asks and removes under one lock, so that a
  newer token cannot fall in between. If it fails, the page offers **Try again**. A toolbox from an
  earlier version has no `release`; there, **Remove toolbox** removes the token with the pod.
- **Or it expires.** If the page cannot reach the pod as it goes (a tab closed at once, a lost
  connection, a toolbox from an earlier version without `forget`), the token works until it
  expires, an hour at most. Signing out of the portal does not reach the pod either, except as
  leaving the page. Whether VCF Automation still accepts a token after its user signs out is up to
  VCF Automation.
- **A refused token.** If the pod refuses the token (a toolbox from an earlier version may), a
  warning under the bar says so; **Recreate toolbox** fixes it. The page tries the same token again
  after five minutes.

## The kubectl contexts

`vks-terminal-auth setup` writes them when the pod starts, unless a kubeconfig exists already. It
writes the file `kubectl config` would write: of the files in `$KUBECONFIG`, the first that exists,
else the last; without `$KUBECONFIG`, `~/.kube/config`. The image sets
`KUBECONFIG=/home/toolbox/.kube/config`.

| Context | Reaches | Authenticates with |
| --- | --- | --- |
| `portal:<cluster>` (current) | The VKS cluster, checked against its own CA only | `vks-terminal-auth credential`, kubectl's credential plugin, below |
| `portal:<vSphere Namespace>` (`…:namespace` if the names clash) | The vSphere Namespace's Kubernetes API, through VCF Automation's proxy | The token file, which kubectl reads each time (helm and k9s every minute and after a 401) |

`vks-terminal-auth credential` does what the `vcf` CLI's cluster kubeconfig does:

1. **VCF Automation:** a `VksCredentialRequest` for the cluster, posted to the CCI API with the
   session token, returns a JWT for that cluster only, valid for five minutes. An expired session
   gets HTTP 401, and the command says to connect in VKS Terminal again.
2. **The cluster:** a `TokenCredentialRequest` with that JWT to the cluster's Pinniped Concierge
   (JWTAuthenticator `tm-vks-jwt-authenticator`) returns a client certificate in the user's name
   and VCF Automation groups, valid for about ten minutes.

The certificate is cached in `/var/lib/vks-terminal/cluster-credential.json` (mode 600) while more
than a minute of it is left, with a SHA-256 digest of the session token it was made from: it is
used only while that token is the saved one, so `forget` (or a new session) ends it at once.
`forget` and saving a certificate take turns on a lock file in the same folder, so a certificate
request that was under way when the page signed the toolbox out cannot leave one behind; it fails
instead. `vks-terminal-auth status` says how long the session and the
certificate are valid, printing neither.

## What the page and the image expect of each other

One VKS Terminal version, with the toolbox images it pins, fixes all of this
([Versions](../README.md#versions)); it may change between versions. The image's side of it is
[the toolbox contract](https://github.com/b-team-hq/vks-terminal-toolbox/blob/main/docs/contract.md),
in vks-terminal-toolbox, which has a number. An image says which contract it keeps, and this
version runs toolboxes of contract 1 and those from before the contract had a number (the images
up to 0.13.1).

| What | The contract |
| --- | --- |
| Image | `<imageRepository>@<digest>`, the digest `toolbox-images.json` pins for the cluster's Kubernetes minor version (the toolbox's tag for it is `<Kubernetes minor>-<toolbox version>`). Or the provider's own, `toolboxImage` in the plugin's settings: one image for every cluster, named by its digest, which has to keep a contract this version runs ([Build your own toolbox image](https://github.com/b-team-hq/vks-terminal-toolbox/blob/main/docs/build-your-own.md)) |
| Settings | `/opt/vks-terminal/vks-terminal.env` (`$VKS_TERMINAL_ENV`), from the page's ConfigMap: `KEY='value'` lines, read and never run, values only of `A-Z a-z 0-9 . _ : / @ + -` |
| Settings keys | `VCFA_URL` (https), `ORG`, `PROJECT`, `NAMESPACE`, `NAMESPACE_ENDPOINT` (`/proxy/k8s/namespaces/…`), `CLUSTER`, `CLUSTER_UID`, `CLUSTER_SERVER` (https); optional `PINNIPED_AUTHENTICATOR` (default `tm-vks-jwt-authenticator`) |
| CAs | `ca.crt` (VCF Automation's, optional) and `cluster-ca.crt` next to the settings |
| Writable volumes | `/home/toolbox` (2 GiB), `/tmp` (1 GiB), `/var/lib/vks-terminal` (`$VKS_TERMINAL_STATE`) |
| Start | `vks-terminal: ready` or `vks-terminal: install failed` in the log. From toolbox 0.14.0 on, `vks-terminal: contract N` comes before them: the page looks for the first such line, and a ready toolbox of a contract this version does not know gets no session and no terminal. The page then says which contracts it runs, since recreating the pod would not change its image |
| Shell | `vks-terminal-shell USER ROWS COLS`: `bash -l` under `dtach`, socket `/tmp/vks-terminal/USER`. Pages for toolboxes without it run a script with `dtach`, `ps`, `setsid` and `stty` |
| Upload | `vks-terminal-files put`: a JSON header line, then the files' bytes, on standard input; JSON lines on standard output ([Uploads](#uploads)). `vks-terminal-files --version` tells whether a toolbox has it |
| Token | `vks-terminal-auth token`, one line on standard input, for the connection in `$VKS_TERMINAL_ATTACHMENT` (`<tab>.<number>`); `vks-terminal-auth forget` removes it; `vks-terminal-auth release`, with the same variable and the shell's socket in `$VKS_TERMINAL_SHELL`, removes it or not, and prints `removed` or `kept` |

## The menu entry

The portal puts every plugin's entry at the top of Build & Deploy > Services, above its own vSphere
Namespace selector (extension point type `navigation:services:vcf` lands in the same place). The
plugin cannot change the entry's indent: every plugin entry has an icon, and the portal's own
entries under Services have none.

The portal ignores an entry's `icon` image (as of VCF Automation 9.1.2) and draws `iconShape`, a
Clarity icon shape, or a cube when there is none. `iconShapeSrc` names an SVG under `assets/` that
the portal registers as that shape when it loads the plugin. The plugin ships Clarity's `terminal`
outline icon as `assets/terminal.svg`, so it matches the portal's other icons and takes the menu's
text colour, and registers it as shape `vks-terminal`, leaving Clarity's own `terminal` alone (the
portal registers that only on some of its own pages). `icon` still names the file, for portals that
draw the image.
