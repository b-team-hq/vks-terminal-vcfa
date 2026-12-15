// Package cli is vks-terminal-auth's commands: token, setup, credential, release, status and version.
package cli

import (
	"fmt"
	"io"
)

const usage = `usage: vks-terminal-auth COMMAND

Commands (in a toolbox pod made by VKS Terminal):
  token       save the portal session token read from standard input (the page runs this)
  forget      remove the portal session token and the cached cluster credential (the page runs
              this when you leave it, sign out of the toolbox, or stop typing for a while)
  release     forget, unless your shell still runs or another browser tab has saved a token
              since: prints "removed" or "kept" (the page runs this when your shell ends)
  setup       write the kubectl contexts portal:<cluster> and portal:<vSphere Namespace>,
              unless the kubeconfig exists already (the pod's start runs this)
  credential  kubectl's credential plugin for portal:<cluster>: a short-lived client
              certificate from VCF Automation and the cluster's Pinniped Concierge
  status      how long the portal session and the cluster credential are valid
  version     print the version

Settings: $VKS_TERMINAL_ENV (default /opt/vks-terminal/vks-terminal.env), with the cluster's CA as
cluster-ca.crt next to it. State: $VKS_TERMINAL_STATE (default /var/lib/vks-terminal).
$VKS_TERMINAL_ATTACHMENT, which the page sets, names its connection for token and release;
$VKS_TERMINAL_SHELL is the socket of the shell, for release.
`

// Run runs the command in args and returns the exit code: 0, 1 if the command failed, 2 if args
// name no command.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer, e *Env) int {
	if len(args) != 1 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	var err error
	switch args[0] {
	case "token":
		err = e.token(stdin)
	case "forget":
		err = e.state.Forget()
	case "release":
		err = e.release(stdout)
	case "setup":
		err = e.setup(stdout)
	case "credential":
		err = e.credential(stdout)
	case "status":
		err = e.status(stdout)
	case "version", "--version":
		fmt.Fprintln(stdout, "vks-terminal-auth", e.version)
		return 0
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprint(stderr, usage)
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "vks-terminal-auth %s: %v\n", args[0], err)
		return 1
	}
	return 0
}
