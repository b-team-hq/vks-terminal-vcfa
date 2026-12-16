// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// env is what toolbox info reads: the image's environment and files, and kubectl's contexts.
type env struct {
	kubernetes  string                 // VKS_TERMINAL_KUBERNETES: the image's Kubernetes version
	settings    string                 // VKS_TERMINAL_ENV: a VKS Terminal pod's settings file
	kubeconfigs []string               // KUBECONFIG's files, else ~/.kube/config
	versions    string                 // one file per CLI, with the version the image build recorded
	dpkg        string                 // the dpkg records of the image's Ubuntu packages
	idle        string                 // when the toolbox ends by itself, as toolbox start wrote it
	kubectl     func() ([]byte, error) // kubectl config view -o json
	color       bool                   // colour the YAML
}

func defaultEnv() env {
	kubeconfigs := filepath.SplitList(os.Getenv("KUBECONFIG"))
	if len(kubeconfigs) == 0 {
		if home, err := os.UserHomeDir(); err == nil {
			kubeconfigs = []string{filepath.Join(home, ".kube", "config")}
		}
	}
	return env{
		kubernetes:  os.Getenv("VKS_TERMINAL_KUBERNETES"),
		settings:    os.Getenv("VKS_TERMINAL_ENV"),
		kubeconfigs: kubeconfigs,
		versions:    "/usr/local/share/vks-terminal/versions",
		dpkg:        "/var/lib/dpkg/status.d",
		idle:        filepath.Join(stateDir, idleFile),
		kubectl:     kubectlConfig,
		color:       isTerminal(os.Stdout) && os.Getenv("NO_COLOR") == "",
	}
}

// kubectlConfig asks kubectl for its merged configuration, as it would use it.
func kubectlConfig() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "kubectl", "config", "view", "-o", "json").Output()
}

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// settingLine is one of the pod's settings: KEY='value', where the page never writes a quote.
var settingLine = regexp.MustCompile(`^([A-Z_][A-Z0-9_]*)='([^']*)'$`)

// readSettings reads a VKS Terminal pod's settings, as data: nothing in them runs. A toolbox
// outside such a pod has none.
func readSettings(path string) map[string]string {
	values := map[string]string{}
	if path == "" {
		return values
	}
	f, err := os.Open(path)
	if err != nil {
		return values
	}
	defer f.Close()
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		if m := settingLine.FindStringSubmatch(lines.Text()); m != nil {
			values[m[1]] = m[2]
		}
	}
	return values
}

// asYou says whether kubectl acts as the signed-in user: the pod's settings name a cluster, and
// vks-terminal-auth setup has written the kubeconfig.
func (e env) asYou(settings map[string]string) bool {
	if settings["CLUSTER"] == "" {
		return false
	}
	for _, path := range e.kubeconfigs {
		if fi, err := os.Stat(path); err == nil && fi.Size() > 0 {
			return true
		}
	}
	return false
}

// describe makes the document: its fields, in this order, are in docs/toolbox.md.
func (e env) describe(settings map[string]string) object {
	var cluster any
	if settings["CLUSTER"] != "" {
		cluster = object{
			{"name", settings["CLUSTER"]},
			{"vSphereNamespace", orNull(settings["NAMESPACE"])},
			{"organization", orNull(settings["ORG"])},
			{"project", orNull(settings["PROJECT"])},
		}
	}
	return object{
		{"vksTerminal", orNull(version)},
		{"kubernetes", orNull(e.kubernetes)},
		{"cluster", cluster},
		{"kubectl", e.contexts(settings)},
		{"clis", e.clis()},
	}
}

func orNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// The parts of kubectl's configuration that toolbox info reads.
type kubeconfig struct {
	CurrentContext string `json:"current-context"`
	Contexts       []struct {
		Name    string `json:"name"`
		Context struct {
			Cluster string `json:"cluster"`
		} `json:"context"`
	} `json:"contexts"`
	Clusters []struct {
		Name    string `json:"name"`
		Cluster struct {
			Server string `json:"server"`
		} `json:"cluster"`
	} `json:"clusters"`
}

// contexts lists kubectl's contexts, each with the API server it reaches: the cluster's, the
// vSphere Namespace's (through VCF Automation's proxy), or another. Without kubectl, or without a
// configuration, there are none.
func (e env) contexts(settings map[string]string) object {
	var current any
	contexts := list{}
	var config kubeconfig
	if out, err := e.kubectl(); err == nil && json.Unmarshal(out, &config) == nil {
		current = orNull(config.CurrentContext)
		servers := map[string]string{}
		for _, c := range config.Clusters {
			servers[c.Name] = c.Cluster.Server
		}
		for _, c := range config.Contexts {
			server := servers[c.Context.Cluster]
			contexts = append(contexts, object{
				{"name", c.Name},
				{"reaches", reaches(server, settings)},
				{"server", orNull(server)},
			})
		}
	}
	return object{{"currentContext", current}, {"contexts", contexts}}
}

func reaches(server string, settings map[string]string) string {
	switch endpoint := settings["NAMESPACE_ENDPOINT"]; {
	case server == "":
		return "other"
	case server == settings["CLUSTER_SERVER"]:
		return "cluster"
	case endpoint != "" && strings.HasSuffix(server, endpoint):
		return "vSphereNamespace"
	}
	return "other"
}

// The CLI groups: those that follow the cluster's Kubernetes version, those for VKS add-ons, and
// the other tools.
var cliGroups = map[string]string{
	"antctl": "kubernetes", "calicoctl": "kubernetes", "kubectl": "kubernetes",
	"cilium": "addOns", "cmctl": "addOns", "hubble": "addOns", "istioctl": "addOns",
	"velero": "addOns",
}

// ubuntuTools are the commands from Ubuntu packages that toolbox info lists, by package. The
// image build records no version for them; their dpkg records have it.
var ubuntuTools = map[string]string{"git": "git", "jq": "jq", "ssh": "openssh-client", "vi": "vim-tiny"}

// clis lists every CLI with its version, in groups, each in name order.
func (e env) clis() object {
	groups := map[string]map[string]string{"kubernetes": {}, "addOns": {}, "tools": {}}
	entries, _ := os.ReadDir(e.versions)
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		group := cliGroups[entry.Name()]
		if group == "" {
			group = "tools"
		}
		groups[group][entry.Name()] = firstLine(filepath.Join(e.versions, entry.Name()))
	}
	for command, pkg := range ubuntuTools {
		if v := packageVersion(filepath.Join(e.dpkg, pkg)); v != "" {
			groups["tools"][command] = v
		}
	}
	return object{
		{"kubernetes", byName(groups["kubernetes"])},
		{"addOns", byName(groups["addOns"])},
		{"tools", byName(groups["tools"])},
	}
}

func byName(versions map[string]string) object {
	names := make([]string, 0, len(versions))
	for name := range versions {
		names = append(names, name)
	}
	sort.Strings(names)
	o := object{}
	for _, name := range names {
		o = append(o, field{name, orNull(versions[name])})
	}
	return o
}

func firstLine(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(data), "\n")
	return strings.TrimSpace(line)
}

// packageVersion reads a dpkg record's Version, without its epoch and Ubuntu revision: the
// upstream version, as the other CLIs have theirs.
func packageVersion(record string) string {
	data, err := os.ReadFile(record)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "Version: "); ok {
			v = strings.TrimSpace(v)
			if _, after, ok := strings.Cut(v, ":"); ok {
				v = after
			}
			if i := strings.LastIndex(v, "-"); i > 0 {
				v = v[:i]
			}
			return v
		}
	}
	return ""
}
