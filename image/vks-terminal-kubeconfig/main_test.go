// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fresh is a kubeconfig as VKS Terminal for vCenter sends it.
const fresh = `{
  "apiVersion": "v1", "kind": "Config", "preferences": {}, "current-context": "supervisor",
  "clusters": [{"name": "ns/a", "cluster": {"server": "https://a.example:6443/?x=1&y=<2>", "certificate-authority": "/a.crt"}}],
  "users": [{"name": "ns/a", "user": {"tokenFile": "/a-token"}}],
  "contexts": [
    {"name": "supervisor", "context": {"cluster": "supervisor", "user": "supervisor"}},
    {"name": "ns", "context": {"cluster": "supervisor", "user": "supervisor", "namespace": "ns"}},
    {"name": "ns/a", "context": {"cluster": "ns/a", "user": "ns/a"}}
  ]
}`

// unreadable is what kubectl returns for a kubeconfig it cannot read: it ran, and exited 1.
var unreadable = exec.Command("sh", "-c", "exit 1").Run()

// shown is a reader of kubeconfigs that finds out.
func shown(out string) func(string) ([]byte, error) {
	return func(string) ([]byte, error) { return []byte(out), nil }
}

// testOptions are the options, with a reader of kubeconfigs, and without the waits.
func testOptions(view func(string) ([]byte, error)) options {
	return options{view: view, lockWait: 50 * time.Millisecond}
}

// pod is a kubeconfig the user has (old), and a new one from VKS Terminal for vCenter (new).
type pod struct{ old, new string }

func newPod(t *testing.T) pod {
	t.Helper()
	dir := t.TempDir()
	p := pod{filepath.Join(dir, "config"), filepath.Join(dir, "config.new.1")}
	if err := os.WriteFile(p.old, []byte("the user's\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.new, []byte(fresh), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// replace runs replace on the pod and returns its exit status and its errors.
func (p pod) replace(o options) (int, string) {
	var stdout, stderr bytes.Buffer
	status := run([]string{"replace", p.old, p.new}, &stdout, &stderr, o)
	return status, stderr.String()
}

// placed checks that the new kubeconfig is in place of the old one, and returns it.
func (p pod) placed(t *testing.T) map[string]any {
	t.Helper()
	if _, err := os.Stat(p.new); !os.IsNotExist(err) {
		t.Errorf("the new kubeconfig is still there: %v", err)
	}
	if _, err := os.Stat(p.old + ".lock"); !os.IsNotExist(err) {
		t.Errorf("the lock is still there: %v", err)
	}
	st, err := os.Stat(p.old)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("mode %o", st.Mode().Perm())
	}
	var got map[string]any
	b, _ := os.ReadFile(p.old)
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	return got
}

// want is fresh with a current context and the namespaces of supervisor, ns and ns/a ("" for
// fresh's own).
func want(current string, namespaces ...string) map[string]any {
	var w map[string]any
	json.Unmarshal([]byte(fresh), &w)
	w["current-context"] = current
	for i, ns := range namespaces {
		if ns != "" {
			w["contexts"].([]any)[i].(map[string]any)["context"].(map[string]any)["namespace"] = ns
		}
	}
	return w
}

func TestReplace(t *testing.T) {
	for _, c := range []struct {
		name string
		view func(string) ([]byte, error)
		want map[string]any
	}{
		{"the context and the namespaces", shown(`{"current-context": "ns/a", "contexts": [
			{"name": "ns/a", "context": {"namespace": "apps"}},
			{"name": "ns", "context": {"namespace": "other"}}]}`), want("ns/a", "", "other", "apps")},
		{"a context that is gone stays chosen, and is not brought back", shown(`{"current-context": "ns/b",
			"contexts": [{"name": "ns/b", "context": {"namespace": "apps"}}]}`), want("ns/b")},
		{"no current context stays none", shown(`{"current-context": "", "contexts": null}`), want("")},
		{"names are compared whole", shown(`{"current-context": "a\tb", "contexts": [
			{"name": "ns/a ", "context": {"namespace": "x"}}]}`), want("a\tb")},
		{"a kubeconfig kubectl cannot read", func(string) ([]byte, error) { return nil, unreadable }, want("")},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newPod(t)
			if status, stderr := p.replace(testOptions(c.view)); status != 0 || stderr != "" {
				t.Fatalf("exit %d: %s", status, stderr)
			}
			if got := p.placed(t); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %v\nwant %v", got, c.want)
			}
		})
	}
}

// A kubeconfig that a tool was writing (kubectx truncates it, then writes it) is read again.
func TestReplaceReadsAgain(t *testing.T) {
	p := newPod(t)
	reads := 0
	view := func(string) ([]byte, error) {
		if reads++; reads == 1 {
			return nil, unreadable
		}
		return []byte(`{"current-context": "ns/a", "contexts": [{"name": "ns", "context": {"namespace": "apps"}}]}`), nil
	}
	if status, stderr := p.replace(testOptions(view)); status != 0 || stderr != "" || reads != 2 {
		t.Fatalf("exit %d after %d reads: %s", status, reads, stderr)
	}
	if got := p.placed(t); !reflect.DeepEqual(got, want("ns/a", "", "apps")) {
		t.Errorf("got %v", got)
	}
}

// A kubeconfig that changed while it was read is read again, and the new one has the last choices.
func TestReplaceChanged(t *testing.T) {
	p := newPod(t)
	reads := 0
	view := func(file string) ([]byte, error) {
		reads++
		if reads == 1 {
			// kubens, which takes no lock, wrote it meanwhile.
			if err := os.WriteFile(file, []byte("the user's, changed\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return []byte(`{"current-context": "ns", "contexts": []}`), nil
		}
		return []byte(fmt.Sprintf(`{"current-context": "ns/a", "contexts": [{"name": "ns", "context": {"namespace": "read%d"}}]}`, reads)), nil
	}
	if status, stderr := p.replace(testOptions(view)); status != 0 || stderr != "" || reads != 2 {
		t.Fatalf("exit %d after %d reads: %s", status, reads, stderr)
	}
	if got := p.placed(t); !reflect.DeepEqual(got, want("ns/a", "", "read2")) {
		t.Errorf("got %v", got)
	}

	// One that changes every time is left as it is, and the new one is not put in its place.
	p = newPod(t)
	reads = 0
	view = func(file string) ([]byte, error) {
		reads++
		os.WriteFile(file, []byte(strings.Repeat("x", reads)), 0o600)
		return []byte(`{}`), nil
	}
	if status, stderr := p.replace(testOptions(view)); status != 1 || !strings.Contains(stderr, "changed each time") || reads != attempts {
		t.Errorf("exit %d after %d reads: %s", status, reads, stderr)
	}
	if b, _ := os.ReadFile(p.old); string(b) != strings.Repeat("x", attempts) {
		t.Errorf("the old kubeconfig is now %q", b)
	}
	if _, err := os.Stat(p.new); err != nil {
		t.Errorf("the new kubeconfig: %v", err)
	}
	if _, err := os.Stat(p.old + ".lock"); !os.IsNotExist(err) {
		t.Errorf("the lock is still there: %v", err)
	}
}

// kubectl's lock (an empty FILE.lock) is waited for, and held while the kubeconfig is read.
func TestReplaceLocks(t *testing.T) {
	p := newPod(t)
	lock := p.old + ".lock"
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	go func(lock string) {
		time.Sleep(100 * time.Millisecond)
		os.Remove(lock)
	}(lock)
	held := false
	view := func(string) ([]byte, error) {
		b, err := os.ReadFile(lock)
		held = err == nil && strings.HasPrefix(string(b), lockTag)
		return []byte(`{"current-context": "ns"}`), nil
	}
	o := testOptions(view)
	o.lockWait = 5 * time.Second
	start := time.Now()
	if status, stderr := p.replace(o); status != 0 || stderr != "" {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	if !held || time.Since(start) < 100*time.Millisecond {
		t.Errorf("held the lock: %v, after %v", held, time.Since(start))
	}
	p.placed(t)

	// A lock that stays (a kubectl that died) is waited for, then gone on without, and kept.
	p = newPod(t)
	lock = p.old + ".lock"
	os.WriteFile(lock, nil, 0o600)
	if status, stderr := p.replace(testOptions(shown(`{"current-context": "ns"}`))); status != 0 || !strings.Contains(stderr, "going on without it") {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	if _, err := os.Stat(lock); err != nil {
		t.Errorf("removed kubectl's lock: %v", err)
	}

	// One this program left behind is removed at once.
	p = newPod(t)
	lock = p.old + ".lock"
	dead := exec.Command("sh", "-c", "exit 0")
	dead.Run()
	os.WriteFile(lock, []byte(fmt.Sprintf("%s%d\n", lockTag, dead.Process.Pid)), 0o600)
	o = testOptions(shown(`{"current-context": "ns"}`))
	o.lockWait = time.Hour
	if status, stderr := p.replace(o); status != 0 || stderr != "" {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	p.placed(t)
}

// When it fails, the old kubeconfig is as it was.
func TestReplaceFails(t *testing.T) {
	for name, view := range map[string]func(string) ([]byte, error){
		"no kubectl":            func(string) ([]byte, error) { return nil, exec.ErrNotFound },
		"not a kubectl's words": shown("Config\n"),
		"cannot start":          func(string) ([]byte, error) { return nil, errors.New("out of memory") },
	} {
		p := newPod(t)
		if status, stderr := p.replace(testOptions(view)); status != 1 || stderr == "" {
			t.Errorf("%s: exit %d, %q", name, status, stderr)
		}
		if b, _ := os.ReadFile(p.old); string(b) != "the user's\n" {
			t.Errorf("%s: the old kubeconfig is now %q", name, b)
		}
		if _, err := os.Stat(p.old + ".lock"); !os.IsNotExist(err) {
			t.Errorf("%s: the lock is still there: %v", name, err)
		}
	}
	// A new kubeconfig that is gone is not made again.
	p := newPod(t)
	os.Remove(p.new)
	if status, _ := p.replace(testOptions(shown("{}"))); status != 1 {
		t.Errorf("without the new kubeconfig: exit %d", status)
	}
	if _, err := os.Stat(p.new); !os.IsNotExist(err) {
		t.Error("made the new kubeconfig")
	}
	for _, bad := range []string{"", "null", "{broken", `{"contexts": [{"name": "ns"}]}`} {
		if _, err := apply(choices{}, []byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// Exit status 2 is for a usage error only: VKS Terminal for vCenter then does the job itself.
func TestUsage(t *testing.T) {
	for args, want := range map[string]int{
		"": 2, "replace": 2, "replace a": 2, "replace a b c": 2, "keep-choices a b": 2, "other a b": 2, "version": 0, "--help": 0,
	} {
		var stdout, stderr bytes.Buffer
		if got := run(strings.Fields(args), &stdout, &stderr, testOptions(shown("{}"))); got != want || (stdout.Len() > 0) != (want == 0) {
			t.Errorf("%q: exit %d, want %d; %s%s", args, got, want, &stdout, &stderr)
		}
	}
}
