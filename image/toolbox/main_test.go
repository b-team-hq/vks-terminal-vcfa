// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// kubectlView is kubectl config view -o json, as vks-terminal-auth setup leaves it: one context for
// the cluster and one for its vSphere Namespace.
const kubectlView = `{
  "kind": "Config", "apiVersion": "v1", "current-context": "portal:my-cluster",
  "clusters": [
    {"name": "my-cluster", "cluster": {"server": "https://192.0.2.10:6443"}},
    {"name": "my-namespace", "cluster": {"server": "https://vcfa.example.com/proxy/k8s/namespaces/my-namespace"}}
  ],
  "contexts": [
    {"name": "portal:my-cluster", "context": {"cluster": "my-cluster", "user": "portal"}},
    {"name": "portal:my-namespace", "context": {"cluster": "my-namespace", "user": "portal-token"}}
  ]
}`

const podSettings = `CLUSTER='my-cluster'
NAMESPACE='my-namespace'
ORG='my-org'
PROJECT='default-project'
NAMESPACE_ENDPOINT='/proxy/k8s/namespaces/my-namespace'
CLUSTER_SERVER='https://192.0.2.10:6443'
`

// pod makes a toolbox as a VKS Terminal pod has it: settings, a kubeconfig, the versions the build
// recorded and the dpkg records of git, jq, openssh-client and vim-tiny.
func pod(t *testing.T) env {
	t.Helper()
	dir := t.TempDir()
	write := func(path, content string) string {
		path = filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for cli, v := range map[string]string{"kubectl": "1.36.8", "antctl": "2.4.1", "helm": "4.3.3",
		"istioctl": "1.30.0", "vks-terminal-auth": "0.7.0", "yq": "4.54.3"} {
		write("versions/"+cli, v+"\n")
	}
	write("dpkg/jq", "Package: jq\nVersion: 1.7.1-3ubuntu0.24.04.1\nArchitecture: amd64\n")
	write("dpkg/vim-tiny", "Package: vim-tiny\nVersion: 2:9.1.0016-1ubuntu7.9\n")
	write("dpkg/git", "Package: git\nVersion: 1:2.43.0-1ubuntu7.3\n")
	write("dpkg/openssh-client", "Package: openssh-client\nVersion: 1:9.6p1-3ubuntu13.20\n")
	return env{
		kubernetes:  "1.36",
		settings:    write("vks-terminal.env", podSettings),
		kubeconfigs: []string{write("kube/config", "apiVersion: v1\n")},
		versions:    filepath.Join(dir, "versions"),
		dpkg:        filepath.Join(dir, "dpkg"),
		kubectl:     func() ([]byte, error) { return []byte(kubectlView), nil },
	}
}

func setVersion(t *testing.T, v string) {
	t.Helper()
	old := version
	version = v
	t.Cleanup(func() { version = old })
}

func runOK(t *testing.T, e env, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if status := info(args, &stdout, &stderr, e); status != 0 {
		t.Fatalf("toolbox info %v: exit status %d, stderr %q", args, status, stderr.String())
	}
	return stdout.String()
}

func TestYAML(t *testing.T) {
	setVersion(t, "0.7.0")
	got := runOK(t, pod(t))
	want := `vksTerminal: 0.7.0
kubernetes: "1.36"
cluster:
  name: my-cluster
  vSphereNamespace: my-namespace
  organization: my-org
  project: default-project
kubectl:
  currentContext: portal:my-cluster
  contexts:
    - name: portal:my-cluster
      reaches: cluster
      server: https://192.0.2.10:6443
    - name: portal:my-namespace
      reaches: vSphereNamespace
      server: https://vcfa.example.com/proxy/k8s/namespaces/my-namespace
clis:
  kubernetes:
    antctl: 2.4.1
    kubectl: 1.36.8
  addOns:
    istioctl: 1.30.0
  tools:
    git: 2.43.0
    helm: 4.3.3
    jq: 1.7.1
    ssh: 9.6p1
    vi: 9.1.0016
    vks-terminal-auth: 0.7.0
    yq: 4.54.3
# kubectl acts as you while VKS Terminal is connected and in use, until you leave it
# (vks-terminal-auth status). For another context: kubectl --context <name> ...
`
	if got != want {
		t.Errorf("toolbox info:\n%s\nwant:\n%s", got, want)
	}
}

func TestJSON(t *testing.T) {
	setVersion(t, "0.7.0")
	out := runOK(t, pod(t), "-o", "json")
	var got any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("toolbox info -o json is not JSON: %v\n%s", err, out)
	}
	want := map[string]any{
		"vksTerminal": "0.7.0",
		"kubernetes":  "1.36",
		"cluster": map[string]any{"name": "my-cluster", "vSphereNamespace": "my-namespace",
			"organization": "my-org", "project": "default-project"},
		"kubectl": map[string]any{
			"currentContext": "portal:my-cluster",
			"contexts": []any{
				map[string]any{"name": "portal:my-cluster", "reaches": "cluster",
					"server": "https://192.0.2.10:6443"},
				map[string]any{"name": "portal:my-namespace", "reaches": "vSphereNamespace",
					"server": "https://vcfa.example.com/proxy/k8s/namespaces/my-namespace"},
			},
		},
		"clis": map[string]any{
			"kubernetes": map[string]any{"antctl": "2.4.1", "kubectl": "1.36.8"},
			"addOns":     map[string]any{"istioctl": "1.30.0"},
			"tools": map[string]any{"git": "2.43.0", "helm": "4.3.3", "jq": "1.7.1", "ssh": "9.6p1",
				"vi": "9.1.0016", "vks-terminal-auth": "0.7.0", "yq": "4.54.3"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("toolbox info -o json:\n%s", out)
	}
	// The fields keep the documented order, and the output is indented by two spaces.
	if !strings.HasPrefix(out, "{\n  \"vksTerminal\": \"0.7.0\",\n  \"kubernetes\": \"1.36\",\n") {
		t.Errorf("toolbox info -o json starts:\n%s", out[:min(len(out), 80)])
	}
	for _, flags := range [][]string{{"--output", "json"}, {"-output=json"}, {"--output=json"}} {
		if again := runOK(t, pod(t), flags...); again != out {
			t.Errorf("toolbox info %v differs from -o json", flags)
		}
	}
}

// A toolbox outside a VKS Terminal pod: no settings, no kubeconfig, no kubectl.
func TestNoPod(t *testing.T) {
	setVersion(t, "dev")
	e := pod(t)
	e.settings = ""
	e.kubeconfigs = nil
	e.kubectl = func() ([]byte, error) { return nil, errors.New("kubectl: not found") }
	got := runOK(t, e)
	for _, line := range []string{"cluster: null\n", "kubectl:\n  currentContext: null\n  contexts: []\n"} {
		if !strings.Contains(got, line) {
			t.Errorf("toolbox info has no %q:\n%s", line, got)
		}
	}
	if strings.Contains(got, "#") {
		t.Errorf("toolbox info outside a pod has a comment:\n%s", got)
	}
	if brief := runOK(t, e, "--brief"); brief != "VKS toolbox, Kubernetes 1.36\nTools and details: toolbox info\n" {
		t.Errorf("toolbox info --brief:\n%s", brief)
	}
}

func TestBrief(t *testing.T) {
	e := pod(t)
	want := "VKS toolbox for my-cluster (vSphere Namespace my-namespace), Kubernetes 1.36\n" +
		"kubectl, helm and k9s act as you on my-cluster while VKS Terminal is connected. Session: vks-terminal-auth status. Tools: toolbox info\n"
	if got := runOK(t, e, "--brief"); got != want {
		t.Errorf("toolbox info --brief:\n%s\nwant:\n%s", got, want)
	}
	// Before vks-terminal-auth setup has written the kubeconfig.
	e.kubeconfigs = []string{filepath.Join(t.TempDir(), "config")}
	want = "VKS toolbox for my-cluster (vSphere Namespace my-namespace), Kubernetes 1.36\n" +
		"Tools and details: toolbox info\n"
	if got := runOK(t, e, "--brief"); got != want {
		t.Errorf("toolbox info --brief without a kubeconfig:\n%s\nwant:\n%s", got, want)
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{{"-o", "xml"}, {"details"}, {"--verbose"}, {"-o"}} {
		var stdout, stderr bytes.Buffer
		if status := info(args, &stdout, &stderr, pod(t)); status != 2 || stdout.Len() > 0 {
			t.Errorf("toolbox info %v: exit status %d, stdout %q; want 2 and none", args, status, stdout.String())
		}
		if !strings.Contains(stderr.String(), "usage: toolbox info") && !strings.Contains(stderr.String(), "yaml and json") {
			t.Errorf("toolbox info %v: stderr %q", args, stderr.String())
		}
	}
	if got := runOK(t, pod(t), "-h"); !strings.HasPrefix(got, "usage: toolbox info") {
		t.Errorf("toolbox info -h:\n%s", got)
	}
}

func TestColor(t *testing.T) {
	e := pod(t)
	e.color = true
	got := runOK(t, e)
	for _, s := range []string{colorKey + "vksTerminal" + colorDefault, colorString + `"1.36"` + colorDefault,
		colorFaint + "# kubectl acts as you"} {
		if !strings.Contains(got, s) {
			t.Errorf("coloured YAML has no %q", s)
		}
	}
	if strings.Contains(runOK(t, e, "-o", "json"), "\x1b") {
		t.Error("JSON has colours")
	}
}

// Every string reads back as a string: whatever YAML 1.1 or 1.2 would read as a number, a boolean,
// null or a date is quoted.
func TestYAMLScalar(t *testing.T) {
	for s, want := range map[string]string{
		"1.36":              `"1.36"`,
		"1.36.8":            `1.36.8`,
		"9.1.0016":          `9.1.0016`,
		"0755":              `"0755"`,
		"10":                `"10"`,
		"1e3":               `"1e3"`,
		"inf":               `"inf"`,
		"true":              `"true"`,
		"No":                `"No"`,
		"null":              `"null"`,
		"~":                 `"~"`,
		"":                  `""`,
		"2026-12-11":        `"2026-12-11"`,
		"1:20":              `"1:20"`,
		"key:":              `"key:"`,
		"a b":               `"a b"`,
		"-v":                `"-v"`,
		"#x":                `"#x"`,
		"portal:my-cluster": `portal:my-cluster`,
		"https://h:6443/p":  `https://h:6443/p`,
		"vks-terminal-auth": `vks-terminal-auth`,
		`quote"and\back`:    `"quote\"and\\back"`,
		"<context>&":        `"<context>&"`,
	} {
		if got := yamlScalar(s); got != want {
			t.Errorf("yamlScalar(%q) = %s, want %s", s, got, want)
		}
	}
}

func TestPackageVersion(t *testing.T) {
	dir := t.TempDir()
	for record, want := range map[string]string{
		"Version: 1.7.1-3ubuntu0.24.04.1\n": "1.7.1",
		"Version: 2:9.1.0016-1ubuntu7.9\n":  "9.1.0016",
		"Version: 5.2.21\n":                 "5.2.21",
		"Package: x\n":                      "",
	} {
		path := filepath.Join(dir, "record")
		if err := os.WriteFile(path, []byte(record), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := packageVersion(path); got != want {
			t.Errorf("packageVersion(%q) = %q, want %q", record, got, want)
		}
	}
}
