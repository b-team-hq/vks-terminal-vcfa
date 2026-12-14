// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Command toolbox-info describes a VKS toolbox as one document: VKS Terminal's version, the
// Kubernetes version the image is for, the cluster of a VKS Terminal pod, kubectl's contexts, and
// every CLI with its version. It prints YAML by default and JSON with -o json; the fields are in
// docs/toolbox.md. With --brief it prints the two lines a login shell shows first.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

// version is VKS Terminal's, set at build time (-ldflags "-X main.version=...").
var version = "dev"

const usage = `usage: toolbox-info [-o yaml|json]
       toolbox-info --brief

Describes this VKS toolbox: VKS Terminal's version, the Kubernetes version it is for, the
cluster, kubectl's contexts, and every CLI with its version. YAML by default; -o json for
scripts. --brief prints the two lines a login shell shows first.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, defaultEnv()))
}

// run is the command, on arguments and outputs given, for the tests. It returns the exit status:
// 2 for a usage error, 1 if it could not write.
func run(args []string, stdout, stderr io.Writer, e env) int {
	fs := flag.NewFlagSet("toolbox-info", flag.ContinueOnError)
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
		fmt.Fprintf(stderr, "toolbox-info: unexpected argument %q\n%s", fs.Arg(0), usage)
		return 2
	}
	if output != "yaml" && output != "json" {
		fmt.Fprintf(stderr, "toolbox-info: -o %s: the formats are yaml and json\n", output)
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
		fmt.Fprintf(stderr, "toolbox-info: %v\n", err)
		return 1
	}
	return 0
}

// writeBrief writes the two lines a login shell shows first: the cluster and its Kubernetes
// version, and where to find more.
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
		second = fmt.Sprintf("kubectl, helm and k9s act as you on %s while VKS Terminal is connected. Session: vks-terminal-auth status. Tools: toolbox-info",
			settings["CLUSTER"])
	} else {
		second = "Tools and details: toolbox-info"
	}
	_, err := fmt.Fprintf(w, "%s\n%s\n", first, second)
	return err
}

func orQuestion(s string) string {
	if s == "" {
		return "?"
	}
	return s
}
