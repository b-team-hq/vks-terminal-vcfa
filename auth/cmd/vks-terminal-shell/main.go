// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Command vks-terminal-shell starts the user's shell in a VKS Terminal toolbox pod, or returns to
// it: `vks-terminal-shell USER ROWS COLS`, which the page runs as the command of every terminal
// connection. It handles no credentials, and links none of vks-terminal-auth's code that does: only
// internal/dtach, which vks-terminal-auth release also uses to tell whether the shell still runs.
package main

import (
	"os"

	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/dtach"
)

// version is set at build time (-ldflags "-X main.version=...").
var version = "dev"

func main() {
	os.Exit(dtach.DefaultLaunch().Run(os.Args[1:], version))
}
