// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// install-vks-terminal-vcfa installs VKS Terminal for VCF Automation. It is two installers in one
// program, for the two administrators who each run a part:
//
//	addon    puts the add-on on a Supervisor, one of two ways, as a vSphere administrator
//	plugin   installs the portal plugin in VCF Automation, as a provider administrator
//
// Each asks before it changes anything, and for whatever it is not given. It is one program with
// nothing to install beside it. addon talks to vCenter and to the Supervisor, plugin to VCF
// Automation's provider API, and either to GitHub only to download this release's files. A
// password or an API token is typed without echo, or read from the environment, and stays in this
// process's memory: never a command line, never a file. Every TLS connection is verified.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/console"
	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/release"
	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/trust"
)

// version is the release this installer is of. The build sets it (the Makefile, from ../VERSION);
// one built without it knows no release, and installs only the files it is given.
var version string

// noWait is set in no release, and by nothing in the Makefile. A build made with -X main.noWait=1
// takes no time for the waits between tries, for a test that runs the installer whole.
var noWait string

const (
	me       = "install-vks-terminal-vcfa"
	releases = "https://github.com/b-team-hq/vks-terminal-vcfa/releases"
)

const usage = `usage: install-vks-terminal-vcfa addon [options]    the add-on on a Supervisor, as a vSphere administrator
       install-vks-terminal-vcfa plugin [options]   the portal plugin in VCF Automation, as a provider
                                                    administrator
       install-vks-terminal-vcfa --version | --licenses

  addon --help and plugin --help list each one's options.
  --version      this installer's version
  --licenses     the licences of what is in this installer
`

// newConsole makes the console of a run. The tests have another, with no terminal.
var newConsole = console.New

// What a command line can ask for instead of a run.
var (
	errHelp  = errors.New("--help")
	errUsage = errors.New("usage")
)

// errSaid ends a run that has said why already.
var errSaid = errors.New("the run has said why it ends")

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is the whole run: its exit code.
func run(args []string, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintf(stderr, "%s: %v\n", me, err)
		return 1
	}
	if version != "" && !release.Semver.MatchString(version) {
		return fail(fmt.Errorf("unexpected version %s", version))
	}
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	t := &tool{
		stdout: stdout,
		stderr: stderr,
		dialer: &trust.Dialer{UserAgent: me + "/" + versionOr("dev")},
		wait:   time.Sleep,
	}
	if noWait != "" {
		t.wait = func(time.Duration) {}
	}
	// A secret in the environment is taken out of it at once: nothing this runs needs it.
	secret := func(name string) string {
		value := os.Getenv(name)
		os.Unsetenv(name)
		return value
	}
	var (
		work    func(context.Context) error // the run
		end     func(failed bool)           // what ends it, however it ends: signing out
		toolUse string
	)
	switch args[0] {
	case "addon":
		a := &addon{tool: t, password: secret("VSPHERE_PASSWORD")}
		o, err := parseAddon(args[1:])
		a.o, work, end, toolUse = o, a.run, a.end, addonUsage
		if err != nil {
			return t.refuse(err, toolUse)
		}
	case "plugin":
		p := &plugin{tool: t, bearer: secret("VCFA_ACCESS_TOKEN"), token: secret("VCFA_PROVIDER_TOKEN")}
		o, err := parsePlugin(args[1:])
		p.o, work, end, toolUse = o, p.run, p.end, pluginUsage
		if err != nil {
			return t.refuse(err, toolUse)
		}
	case "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	case "--version":
		fmt.Fprintln(stdout, me, versionOr("built from source, of no release"))
		return 0
	case "--licenses":
		if err := printLicenses(stdout); err != nil {
			return fail(err)
		}
		return 0
	default:
		fmt.Fprint(stderr, usage)
		return 2
	}
	t.con = newConsole(stderr)

	// Whatever ends the run signs out: its end, an error, or a signal.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var once sync.Once
	finish := func(failed bool) { once.Do(func() { end(failed) }) }
	signals, over := make(chan os.Signal, 1), make(chan struct{})
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer close(over)
	defer signal.Stop(signals)
	go func() {
		var s os.Signal
		select {
		case s = <-signals:
		case <-over:
			return
		}
		signal.Reset() // a second signal ends it at once
		cancel()
		t.con.Restore()
		finish(true)
		code := 128 + 15
		if n, ok := s.(syscall.Signal); ok && n > 0 && n < 128 {
			code = 128 + int(n)
		}
		os.Exit(code)
	}()

	err := work(ctx)
	if ctx.Err() != nil {
		select {} // a signal is ending the run
	}
	code := 0
	if err != nil {
		code = 1
		if !errors.Is(err, errSaid) {
			fail(err)
		}
	}
	finish(err != nil)
	return code
}

// refuse answers a command line that asks for no run: help, or one that cannot be read.
func (t *tool) refuse(err error, toolUsage string) int {
	switch {
	case errors.Is(err, errHelp):
		fmt.Fprint(t.stdout, toolUsage)
		return 0
	case errors.Is(err, errUsage):
		fmt.Fprint(t.stderr, toolUsage)
		return 2
	}
	fmt.Fprintf(t.stderr, "%s: %v\n", me, err)
	return 1
}

// versionOr is this installer's version, or otherwise if it has none.
func versionOr(otherwise string) string {
	if version != "" {
		return version
	}
	return otherwise
}
