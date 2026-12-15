// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Command vks-terminal-kubeconfig gives a new kubeconfig the choices the user made in the one it is
// to replace. VKS Terminal for vCenter runs it in the toolbox pod on every new kubeconfig, before it
// renames that into place; docs/toolbox.md says what it promises.
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
)

// version is VKS Terminal's, set at build time (-ldflags "-X main.version=...").
var version = "dev"

const usage = `usage: vks-terminal-kubeconfig keep-choices OLD NEW
       vks-terminal-kubeconfig version

keep-choices changes the file NEW, a kubeconfig in JSON that nothing uses yet: it gives it the
current context of the kubeconfig OLD, also if NEW has no such context (kubectl then refuses to run
rather than use another), and the namespace OLD has for each context that is in NEW too. If kubectl
cannot read OLD, NEW gets no current context. OLD stays as it is. If it fails, do not use NEW.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, kubectlView))
}

// run is the command, on arguments, outputs and a reader of kubeconfigs given, for the tests. It
// returns the exit status: 2 for a usage error, 1 if it failed.
func run(args []string, stdout, stderr io.Writer, view func(file string) ([]byte, error)) int {
	switch {
	case len(args) == 3 && args[0] == "keep-choices":
		if err := keepChoices(args[1], args[2], view); err != nil {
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
// mostly), without its secrets.
func kubectlView(file string) ([]byte, error) {
	return exec.Command("kubectl", "--kubeconfig", file, "config", "view", "-o", "json").Output()
}
