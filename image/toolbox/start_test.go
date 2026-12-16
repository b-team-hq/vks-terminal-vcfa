// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDispatch(t *testing.T) {
	for _, c := range []struct {
		name   string
		args   []string
		pid    int
		status int
		stdout string // a prefix
		stderr string // a part
	}{
		{"toolbox", nil, 42, 0, "usage: toolbox info", ""},
		{"toolbox", []string{"--help"}, 42, 0, "usage: toolbox info", ""},
		{"toolbox", []string{"nope"}, 42, 2, "", `toolbox: unknown command "nope"`},
		{"toolbox", []string{"start"}, 42, 2, "", "not for a shell"},
		{"toolbox", []string{"start", "now"}, 1, 2, "", `unexpected argument "now"`},
		{"toolbox", []string{"info", "-o", "xml"}, 42, 2, "", "the formats are yaml and json"},
		{"toolbox-info", []string{"-o", "xml"}, 42, 2, "", "the formats are yaml and json"},
		{"toolbox-info", []string{"-h"}, 42, 0, "usage: toolbox info", ""},
	} {
		var stdout, stderr bytes.Buffer
		status := dispatch(c.name, c.args, &stdout, &stderr, c.pid)
		if status != c.status || !strings.HasPrefix(stdout.String(), c.stdout) || !strings.Contains(stderr.String(), c.stderr) {
			t.Errorf("%s %v as PID %d: exit status %d, stdout %q, stderr %q", c.name, c.args, c.pid, status, stdout.String(), stderr.String())
		}
	}
}

// toolbox info --brief adds when the toolbox ends by itself, as toolbox start wrote it.
func TestBriefIdle(t *testing.T) {
	head := "VKS toolbox for my-cluster (vSphere Namespace my-namespace), Kubernetes 1.36\n" +
		"kubectl, helm and k9s act as you on my-cluster while VKS Terminal is connected. Session: vks-terminal-auth status. Tools: toolbox info\n"
	idleLine := "This toolbox ends after 8 hours with no terminal open and nothing running, and your files go with it.\n"
	busyLine := "If something still runs, it ends 24 hours after you were last connected.\n"
	for content, want := range map[string]string{
		"8 24\n":  head + idleLine + busyLine,
		"8 0\n":   head + idleLine,
		"0 24\n":  head + busyLine,
		"0 0\n":   head,
		"eight\n": head,
		"8 24 1":  head,
	} {
		e := pod(t)
		e.idle = filepath.Join(t.TempDir(), "idle")
		if err := os.WriteFile(e.idle, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := runOK(t, e, "--brief"); got != want {
			t.Errorf("toolbox info --brief with idle file %q:\n%s\nwant:\n%s", content, got, want)
		}
	}
	// What toolbox start writes, toolbox info reads.
	if idle, busy, ok := parseIdle(formatIdle(8, 24)); !ok || idle != 8 || busy != 24 {
		t.Errorf("parseIdle(formatIdle(8, 24)) = %d, %d, %v", idle, busy, ok)
	}
}

func TestReadIdleSettings(t *testing.T) {
	dir := t.TempDir()
	for content, want := range map[string][2]int{
		"IDLE_HOURS='8'\nBUSY_HOURS='24'\n": {8, 24},
		"IDLE_HOURS='8'\nBUSY_HOURS='24'":   {8, 24}, // no last newline
		"BUSY_HOURS='24'\n":                 {0, 24},
		"\nIDLE_HOURS='0012'\n\n":           {12, 0},
		"IDLE_HOURS='0'\nBUSY_HOURS='0'\n":  {0, 0},
		"":                                  {0, 0},
	} {
		path := filepath.Join(dir, "toolbox-idle.env")
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		idle, busy, bad := readIdleSettings(path)
		if [2]int{idle, busy} != want || bad != "" {
			t.Errorf("readIdleSettings(%q) = %d, %d, %q; want %v", content, idle, busy, bad, want)
		}
	}
	// Anything else turns both off, and says so.
	for _, content := range []string{
		"IDLE_HOURS='1; rm -rf ~'\n",
		"IDLE_HOURS='1'\nOTHER='1'\n",
		"OTHER='1'\nIDLE_HOURS='1'\n",
		"IDLE_HOURS=1\n",
		"IDLE_HOURS=''\n",
		"IDLE_HOURS='\n",
		"IDLE_HOURS='12345'\n",
		"IDLE_HOURS='-1'\n",
		"IDLE_HOURS='8'\r\n",
		" IDLE_HOURS='8'\n",
		"export IDLE_HOURS='8'\n",
	} {
		path := filepath.Join(dir, "toolbox-idle.env")
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		idle, busy, bad := readIdleSettings(path)
		if idle != 0 || busy != 0 || !strings.Contains(bad, "is not two whole numbers of hours") {
			t.Errorf("readIdleSettings(%q) = %d, %d, %q; want 0, 0 and why", content, idle, busy, bad)
		}
	}
	if idle, busy, bad := readIdleSettings(filepath.Join(dir, "none")); idle != 0 || busy != 0 || bad != "" {
		t.Errorf("readIdleSettings of no file = %d, %d, %q", idle, busy, bad)
	}
}

func TestParseStat(t *testing.T) {
	for stat, want := range map[string]process{
		"12 (dtach) S 1 12 12 0 -1 4194624 ...":     {ppid: 1, comm: "dtach"},
		"13 (bash) S 12 13 13 34816 13 4194560":     {ppid: 12, comm: "bash"},
		"14 (my (odd) job) R 0 14 14 0 -1 4194560":  {ppid: 0, comm: "my (odd) job"},
		"15 (sleep) Z 1 15 15 0 -1 4227084 0 0 0 0": {ppid: 1, comm: "sleep", zombie: true},
	} {
		if got, ok := parseStat(stat); !ok || got != want {
			t.Errorf("parseStat(%q) = %+v, %v; want %+v", stat, got, ok, want)
		}
	}
	for _, stat := range []string{"", "12 dtach S 1", "12 (dtach) S", "12 (dtach) S x"} {
		if _, ok := parseStat(stat); ok {
			t.Errorf("parseStat(%q) reads a process", stat)
		}
	}
}

func TestReadProcesses(t *testing.T) {
	proc := t.TempDir()
	for pid, stat := range map[string]string{
		"1":  "1 (toolbox) S 0 1 1 0 -1 4194560",
		"12": "12 (dtach) S 1 12 12 0 -1 4194624",
		"13": "13 (bash) S 12 13 13 34816 13 4194560",
	} {
		if err := os.MkdirAll(filepath.Join(proc, pid), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(proc, pid, "stat"), []byte(stat+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Not processes: other entries, and a process that ended meanwhile (no stat).
	for _, dir := range []string{"self", "sys", "99"} {
		if err := os.MkdirAll(filepath.Join(proc, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	got, err := readProcesses(proc)
	want := map[int]process{1: {ppid: 0, comm: "toolbox"}, 12: {ppid: 1, comm: "dtach"}, 13: {ppid: 12, comm: "bash"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("readProcesses = %+v, %v; want %+v", got, err, want)
	}
	if _, err := readProcesses(filepath.Join(proc, "none")); err == nil {
		t.Error("readProcesses of no /proc: no error")
	}
}

func TestLook(t *testing.T) {
	self := process{ppid: 0, comm: "toolbox"}
	dtach := process{ppid: 1, comm: "dtach"}
	for _, c := range []struct {
		name      string
		processes map[int]process
		want      use
	}{
		{"nothing but PID 1", map[int]process{1: self}, use{}},
		{"a shell at its prompt is unused", map[int]process{1: self, 12: dtach, 13: {ppid: 12, comm: "bash"}},
			use{shells: []int{12}}},
		{"a job under a detached shell is work", map[int]process{1: self, 12: dtach, 13: {ppid: 12, comm: "bash"},
			14: {ppid: 13, comm: "sleep"}}, use{busy: true, shells: []int{12}}},
		{"a connection (parent 0)", map[int]process{1: self, 20: {ppid: 0, comm: "bash"}}, use{attached: true}},
		{"what runs under a connection is the connection's", map[int]process{1: self, 20: {ppid: 0, comm: "bash"},
			21: {ppid: 20, comm: "k9s"}}, use{attached: true}},
		{"a job handed to PID 1 (nohup, &) is work", map[int]process{1: self, 30: {ppid: 1, comm: "sleep"}},
			use{busy: true}},
		{"a process named dtach deeper down is work", map[int]process{1: self, 30: {ppid: 1, comm: "make"},
			31: {ppid: 30, comm: "dtach"}}, use{busy: true}},
		{"an ended process, not yet reaped, is nothing", map[int]process{1: self,
			30: {ppid: 1, comm: "sleep", zombie: true}}, use{}},
		{"a process whose parent ended meanwhile is nothing", map[int]process{1: self, 40: {ppid: 39, comm: "sleep"}},
			use{}},
	} {
		if got := look(c.processes, 1); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: look = %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestWatch(t *testing.T) {
	t0 := time.Unix(0, 0)
	at := func(minutes int) time.Time { return t0.Add(time.Duration(minutes) * time.Minute) }
	// IDLE 1 hour and BUSY 3 hours: a job keeps the pod past an idle hour, until 3 hours after the
	// last connection.
	w := watch{idle: 1, busy: 3, hour: time.Hour, lastActivity: t0, lastAttached: t0}
	for minute := 1; minute < 180; minute++ {
		if why := w.see(use{busy: true}, at(minute)); why != "" {
			t.Fatalf("busy, minute %d: ended %s", minute, why)
		}
	}
	if why := w.see(use{busy: true}, at(180)); why != "3 hours after anyone was last connected" {
		t.Errorf("busy, minute 180: %q", why)
	}
	// A connection resets both clocks; the pod ends an idle hour after the last one.
	w = watch{idle: 1, busy: 2, hour: time.Hour, lastActivity: t0, lastAttached: t0}
	for minute := 1; minute <= 300; minute++ {
		if why := w.see(use{attached: true}, at(minute)); why != "" {
			t.Fatalf("connected, minute %d: ended %s", minute, why)
		}
	}
	if why := w.see(use{}, at(359)); why != "" {
		t.Errorf("59 minutes after the last connection: ended %s", why)
	}
	if why := w.see(use{}, at(360)); why != "after 1 idle hours" {
		t.Errorf("an hour after the last connection: %q", why)
	}
	// 0 is never.
	w = watch{idle: 0, busy: 0, hour: time.Hour, lastActivity: t0, lastAttached: t0}
	if why := w.see(use{busy: true}, at(100000)); why != "" {
		t.Errorf("both 0: ended %s", why)
	}
}

// startIn makes a starter whose volumes, settings and image files are under a new directory.
func startIn(t *testing.T) *starter {
	t.Helper()
	dir := t.TempDir()
	for _, d := range []string{"state", "home", "tmp", "settings", "certs"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	system := filepath.Join(dir, "certs", "ca-certificates.crt")
	if err := os.WriteFile(system, []byte("-----BEGIN CERTIFICATE-----\npublic\n-----END CERTIFICATE-----\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return &starter{
		state:     filepath.Join(dir, "state"),
		home:      filepath.Join(dir, "home"),
		tmp:       filepath.Join(dir, "tmp"),
		settings:  filepath.Join(dir, "settings", "vks-terminal.env"),
		systemCAs: system,
	}
}

func TestCheckVolumes(t *testing.T) {
	s := startIn(t)
	if err := s.checkVolumes(); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Join(s.home, ".kube"), filepath.Join(s.tmp, "vks-terminal")} {
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
			t.Errorf("no directory %s", d)
		}
	}
	if fi, _ := os.Stat(filepath.Join(s.tmp, "vks-terminal")); fi.Mode().Perm() != 0o700 {
		t.Errorf("/tmp/vks-terminal has mode %v, want 0700", fi.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(s.state, ".writable")); !os.IsNotExist(err) {
		t.Error("the probe file is left behind")
	}
	if os.Getuid() != 0 { // root writes anywhere
		if err := os.Chmod(s.state, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(s.state, 0o755) })
		if err := s.checkVolumes(); err == nil {
			t.Error("a read-only state volume passes")
		}
	}
}

func TestWriteCABundle(t *testing.T) {
	system, _ := os.ReadFile(startIn(t).systemCAs)
	toolboxCA := "-----BEGIN CERTIFICATE-----\ntoolbox\n-----END CERTIFICATE-----\n"
	for _, c := range []struct {
		name string
		ca   *string // ca.crt, nil for none
		want string  // "" for a failure
	}{
		{"no toolbox CA", nil, string(system)},
		{"an empty ca.crt", new(string), string(system)},
		{"a toolbox CA", &toolboxCA, string(system) + toolboxCA},
		{"a ca.crt that is not PEM", ptr("not a certificate\n"), ""},
	} {
		s := startIn(t)
		if c.ca != nil {
			if err := os.WriteFile(filepath.Join(filepath.Dir(s.settings), "ca.crt"), []byte(*c.ca), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		err := s.writeCABundle()
		got, _ := os.ReadFile(filepath.Join(s.state, "ca-certificates.crt"))
		switch {
		case c.want == "" && err == nil:
			t.Errorf("%s: no error", c.name)
		case c.want != "" && (err != nil || string(got) != c.want):
			t.Errorf("%s: %v, bundle:\n%s", c.name, err, got)
		}
	}
}

func ptr(s string) *string { return &s }

func TestSeconds(t *testing.T) {
	for s, want := range map[string]time.Duration{
		"2": 2 * time.Second, "0.5": 500 * time.Millisecond, "": time.Hour, "x": time.Hour, "0": time.Hour,
		"-1": time.Hour,
	} {
		if got := seconds(s, time.Hour); got != want {
			t.Errorf("seconds(%q) = %v, want %v", s, got, want)
		}
	}
}
