// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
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

// shown is a reader of kubeconfigs that finds out.
func shown(out string) func(string) ([]byte, error) {
	return func(string) ([]byte, error) { return []byte(out), nil }
}

// keep runs keep-choices on fresh and returns its exit status, its errors and the file after it.
func keep(t *testing.T, view func(string) ([]byte, error)) (int, string, string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "config.new")
	if err := os.WriteFile(file, []byte(fresh), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	status := run([]string{"keep-choices", "old", file}, &stdout, &stderr, view)
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(file); st.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("mode %o", st.Mode().Perm())
	}
	return status, stderr.String(), string(b)
}

func TestKeepChoices(t *testing.T) {
	_, noKubeconfig := exec.Command("go", "no-such-command").Output()
	for _, c := range []struct {
		name       string
		view       func(string) ([]byte, error)
		current    string
		namespaces []string // of supervisor, ns, ns/a
	}{
		{"the context and the namespaces", shown(`{"current-context": "ns/a", "contexts": [
			{"name": "ns/a", "context": {"namespace": "apps"}},
			{"name": "ns", "context": {"namespace": "other"}}]}`), "ns/a", []string{"", "other", "apps"}},
		{"a context that is gone stays chosen, and is not brought back", shown(`{"current-context": "ns/b",
			"contexts": [{"name": "ns/b", "context": {"namespace": "apps"}}]}`), "ns/b", []string{"", "ns", ""}},
		{"no current context stays none", shown(`{"current-context": "", "contexts": null}`), "", []string{"", "ns", ""}},
		{"names are compared whole", shown(`{"current-context": "a\tb", "contexts": [
			{"name": "ns/a ", "context": {"namespace": "x"}}]}`), "a\tb", []string{"", "ns", ""}},
		{"a kubeconfig kubectl cannot read", func(string) ([]byte, error) { return nil, noKubeconfig }, "", []string{"", "ns", ""}},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, stderr, file := keep(t, c.view)
			if status != 0 || stderr != "" {
				t.Fatalf("exit %d: %s", status, stderr)
			}
			var want, got map[string]any
			json.Unmarshal([]byte(fresh), &want)
			if err := json.Unmarshal([]byte(file), &got); err != nil {
				t.Fatal(err)
			}
			want["current-context"] = c.current
			for i, ns := range c.namespaces {
				if ns != "" {
					want["contexts"].([]any)[i].(map[string]any)["context"].(map[string]any)["namespace"] = ns
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got %v\nwant %v", got, want)
			}
		})
	}
}

// When it fails, it has not touched the file: its caller does not use it.
func TestKeepChoicesFails(t *testing.T) {
	for name, view := range map[string]func(string) ([]byte, error){
		"no kubectl":            func(string) ([]byte, error) { return nil, exec.ErrNotFound },
		"not a kubectl's words": shown("Config\n"),
		"cannot start":          func(string) ([]byte, error) { return nil, errors.New("out of memory") },
	} {
		if status, stderr, file := keep(t, view); status != 1 || stderr == "" || file != fresh {
			t.Errorf("%s: exit %d, %q, changed %v", name, status, stderr, file != fresh)
		}
	}
	// A file that is gone is not made again.
	gone := filepath.Join(t.TempDir(), "config.new")
	var out bytes.Buffer
	if status := run([]string{"keep-choices", "old", gone}, &out, &out, shown("{}")); status != 1 {
		t.Errorf("without the new kubeconfig: exit %d", status)
	}
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Error("made the new kubeconfig")
	}
	for _, bad := range []string{"", "null", "{broken", `{"contexts": [{"name": "ns"}]}`} {
		if _, err := apply(choices{}, []byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestUsage(t *testing.T) {
	for args, want := range map[string]int{
		"": 2, "keep-choices": 2, "keep-choices a": 2, "keep-choices a b c": 2, "other a b": 2, "version": 0, "--help": 0,
	} {
		var stdout, stderr bytes.Buffer
		if got := run(strings.Fields(args), &stdout, &stderr, shown("{}")); got != want || (stdout.Len() > 0) != (want == 0) {
			t.Errorf("%q: exit %d, want %d; %s%s", args, got, want, &stdout, &stderr)
		}
	}
}
