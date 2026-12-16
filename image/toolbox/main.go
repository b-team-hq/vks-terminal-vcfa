// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Command toolbox is the VKS toolbox's own command.
//
// toolbox info describes the toolbox as one document: VKS Terminal's version, the Kubernetes
// version the image is for, the cluster of a VKS Terminal pod, kubectl's contexts, and every CLI
// with its version. It prints YAML by default and JSON with -o json; the fields are in
// docs/toolbox.md. With --brief it prints what a login shell shows first. Run as toolbox-info (a
// link to toolbox in the image), it is toolbox info.
//
// toolbox start is the toolbox container's command, its PID 1 (start.go). It is not for a shell,
// and refuses to run as any other process.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// version is VKS Terminal's, set at build time (-ldflags "-X main.version=...").
var version = "dev"

const usage = `usage: toolbox info [-o yaml|json]
       toolbox info --brief

Describes this VKS toolbox: VKS Terminal's version, the Kubernetes version it is for, the
cluster, kubectl's contexts, and every CLI with its version. YAML by default; -o json for
scripts. --brief prints what a login shell shows first. toolbox-info is the same as toolbox info.
`

func main() {
	os.Exit(dispatch(filepath.Base(os.Args[0]), os.Args[1:], os.Stdout, os.Stderr, os.Getpid()))
}

// dispatch runs the command that NAME (the program's name) and ARGS ask for, as process PID, and
// returns the exit status: 2 for a usage error.
func dispatch(name string, args []string, stdout, stderr io.Writer, pid int) int {
	if name == "toolbox-info" {
		return info(args, stdout, stderr, defaultEnv())
	}
	if len(args) == 0 {
		fmt.Fprint(stdout, usage)
		return 0
	}
	switch args[0] {
	case "info":
		return info(args[1:], stdout, stderr, defaultEnv())
	case "start":
		if len(args) > 1 {
			fmt.Fprintf(stderr, "toolbox start: unexpected argument %q\n", args[1])
			return 2
		}
		// PID 1 is what toolbox start is for: it reaps every process handed to it, and the pod
		// ends when it ends. Anywhere else it would only redo the pod's setup and wait.
		if pid != 1 {
			fmt.Fprintln(stderr, "toolbox start: this is the toolbox pod's own first process (PID 1), not for a shell; to see the toolbox: toolbox info")
			return 2
		}
		return defaultStarter().start()
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	}
	fmt.Fprintf(stderr, "toolbox: unknown command %q\n%s", args[0], usage)
	return 2
}

// info is toolbox info, on arguments and outputs given, for the tests. It returns the exit
// status: 2 for a usage error, 1 if it could not write.
func info(args []string, stdout, stderr io.Writer, e env) int {
	fs := flag.NewFlagSet("toolbox info", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	output := "yaml"
	fs.StringVar(&output, "o", "yaml", "")
	fs.StringVar(&output, "output", "yaml", "")
	brief := fs.Bool("brief", false, "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		fmt.Fprint(stderr, usage) // flag has said what was wrong
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "toolbox info: unexpected argument %q\n%s", fs.Arg(0), usage)
		return 2
	}
	if output != "yaml" && output != "json" {
		fmt.Fprintf(stderr, "toolbox info: -o %s: the formats are yaml and json\n", output)
		return 2
	}

	settings := readSettings(e.settings)
	var err error
	switch {
	case *brief:
		err = writeBrief(stdout, e, settings)
	case output == "json":
		err = writeJSON(stdout, e.describe(settings))
	default:
		err = writeYAML(stdout, e.describe(settings), e.color)
		if err == nil && e.asYou(settings) {
			err = writeComment(stdout, e.color,
				"kubectl acts as you while VKS Terminal is connected and in use, until you leave it",
				"(vks-terminal-auth status). For another context: kubectl --context <name> ...")
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "toolbox info: %v\n", err)
		return 1
	}
	return 0
}

// writeBrief writes what a login shell shows first: the cluster and its Kubernetes version, and
// where to find more; then, if the toolbox ends by itself, when (as toolbox start wrote it).
func writeBrief(w io.Writer, e env, settings map[string]string) error {
	k8s := orQuestion(e.kubernetes)
	var first, second string
	if cluster := settings["CLUSTER"]; cluster != "" {
		first = fmt.Sprintf("VKS toolbox for %s (vSphere Namespace %s), Kubernetes %s",
			cluster, orQuestion(settings["NAMESPACE"]), k8s)
	} else {
		first = "VKS toolbox, Kubernetes " + k8s
	}
	if e.asYou(settings) {
		second = fmt.Sprintf("kubectl, helm and k9s act as you on %s while VKS Terminal is connected. Session: vks-terminal-auth status. Tools: toolbox info",
			settings["CLUSTER"])
	} else {
		second = "Tools and details: toolbox info"
	}
	lines := []string{first, second}
	if data, err := os.ReadFile(e.idle); err == nil {
		if idle, busy, ok := parseIdle(data); ok {
			if idle > 0 {
				lines = append(lines, fmt.Sprintf("This toolbox ends after %d hours with no terminal open and nothing running, and your files go with it.", idle))
			}
			if busy > 0 {
				lines = append(lines, fmt.Sprintf("If something still runs, it ends %d hours after you were last connected.", busy))
			}
		}
	}
	for _, line := range lines {
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}
	return nil
}

func orQuestion(s string) string {
	if s == "" {
		return "?"
	}
	return s
}
