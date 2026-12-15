// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Command vks-terminal-kubeconfig puts a new kubeconfig in place of the user's, with the choices the
// user made in the old one. VKS Terminal for vCenter runs it in the toolbox pod on every new
// kubeconfig; docs/toolbox.md says what it promises.
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"
)

// version is VKS Terminal's, set at build time (-ldflags "-X main.version=...").
var version = "dev"

const usage = `usage: vks-terminal-kubeconfig replace OLD NEW
       vks-terminal-kubeconfig version

replace renames the kubeconfig NEW, in JSON, over the kubeconfig OLD, once it has OLD's current
context (also if NEW has no such context: kubectl then refuses to run rather than use another) and
the namespace OLD has for each context that is in NEW too. It holds kubectl's lock on OLD meanwhile,
and reads OLD again if it changed. If kubectl cannot read OLD, NEW gets no current context. If it
fails, OLD stays as it was. It exits 2 only for a usage error.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, defaults))
}

// options are what replace depends on, so that the tests can change them.
type options struct {
	// view reads a kubeconfig as kubectl does.
	view func(file string) ([]byte, error)
	// lockWait is how long to wait for kubectl's lock, and settle how long to keep it after the
	// rename; pause is the time between two reads of a kubeconfig.
	lockWait, settle, pause time.Duration
}

var defaults = options{view: kubectlView, lockWait: 2 * time.Second, settle: 250 * time.Millisecond, pause: 100 * time.Millisecond}

// run is the command, on arguments, outputs and options given, for the tests. It returns the exit
// status: 2 for a usage error, 1 if it failed.
func run(args []string, stdout, stderr io.Writer, o options) int {
	switch {
	case len(args) == 3 && args[0] == "replace":
		if err := replace(args[1], args[2], stderr, o); err != nil {
			fmt.Fprintf(stderr, "vks-terminal-kubeconfig: %v\n", err)
			return 1
		}
	case len(args) == 1 && args[0] == "version":
		fmt.Fprintln(stdout, "vks-terminal-kubeconfig", version)
	case len(args) == 1 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help"):
		fmt.Fprint(stdout, usage)
	default:
		fmt.Fprint(stderr, usage)
		return 2
	}
	return 0
}

// kubectlView reads a kubeconfig as kubectl does, whichever way the user's tools wrote it (YAML,
// mostly), without its secrets. The user's kuberc is not read: its defaults (--minify) could hide
// contexts.
func kubectlView(file string) ([]byte, error) {
	cmd := exec.Command("kubectl", "--kubeconfig", file, "config", "view", "--minify=false", "-o", "json")
	cmd.Env = append(os.Environ(), "KUBECTL_KUBERC=false")
	return cmd.Output()
}
