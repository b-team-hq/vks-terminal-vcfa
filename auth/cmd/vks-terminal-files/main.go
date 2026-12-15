// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Command vks-terminal-files writes the files a user uploads from the VKS Terminal page (or VKS
// Terminal for vCenter) into their home folder in the toolbox pod: `vks-terminal-files put`, run by
// the page over a pod exec. It handles no credentials, and links none of vks-terminal-auth's code
// that does: only internal/upload.
package main

import (
	"fmt"
	"os"

	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/upload"
)

// version is set at build time (-ldflags "-X main.version=...").
var version = "dev"

func main() {
	switch {
	case len(os.Args) == 2 && os.Args[1] == "--version":
		fmt.Println("vks-terminal-files", version)
	case len(os.Args) == 2 && os.Args[1] == "put":
		os.Exit(upload.DefaultPut().Run(os.Stdin, os.Stdout))
	case len(os.Args) == 2 && (os.Args[1] == "--help" || os.Args[1] == "-h" || os.Args[1] == "help"):
		fmt.Print(upload.Usage)
	default:
		fmt.Fprint(os.Stderr, upload.Usage)
		os.Exit(2)
	}
}
