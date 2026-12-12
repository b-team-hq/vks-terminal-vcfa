// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Command vks-terminal-auth gives the tools in a VKS Terminal toolbox pod the signed-in portal
// user's identity, and nothing more. The VKS Terminal page keeps the user's VCF Automation session
// token in the pod (token); kubectl contexts use it directly for the vSphere Namespace, and through
// this command as a credential plugin for the VKS cluster (setup, credential). The commands are in
// internal/cli.
package main

import (
	"os"

	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/cli"
)

// version is set at build time (-ldflags "-X main.version=...").
var version = "dev"

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, cli.DefaultEnv(version)))
}
