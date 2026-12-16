// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"reflect"
	"testing"

	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/doc"
)

func parsed(t *testing.T, text string) any {
	t.Helper()
	value, ok := doc.Parse([]byte(text))
	if !ok {
		t.Fatalf("not JSON: %s", text)
	}
	return value
}

// An AddonInstall selects a cluster as VKS does: in its own vSphere Namespace unless it may select
// across them, and by the cluster's name or labels.
func TestSelects(t *testing.T) {
	// The two AddonInstalls this product makes: the service's, for every cluster that has not opted
	// out, and one vSphere Namespace's, for the clusters that opted in.
	everywhere := `{"metadata":{"namespace":"svc-vks-terminal-ab1cd"},"spec":{"crossNamespaceSelection":"Allowed",
		"clusters":[{"selector":{"matchExpressions":[{"key":"vks-terminal","operator":"NotIn","values":["disabled"]}]}}]}}`
	here := `{"metadata":{"namespace":"team-a"},"spec":{"crossNamespaceSelection":"Blocked",
		"clusters":[{"selector":{"matchLabels":{"vks-terminal":"enabled"}}}]}}`
	for _, c := range []struct {
		name, install, namespace, cluster, labels string
		want                                      bool
	}{
		{"every cluster: one without the label", everywhere, "team-a", "alpha", `{}`, true},
		{"every cluster: one with another value", everywhere, "team-a", "alpha", `{"vks-terminal":"enabled"}`, true},
		{"every cluster: one that opted out", everywhere, "team-a", "alpha", `{"vks-terminal":"disabled"}`, false},
		{"per vSphere Namespace: one that opted in", here, "team-a", "alpha", `{"vks-terminal":"enabled","other":"label"}`, true},
		{"per vSphere Namespace: one without the label", here, "team-a", "alpha", `{}`, false},
		{"per vSphere Namespace: one that opted in, elsewhere", here, "team-b", "alpha", `{"vks-terminal":"enabled"}`, false},
		{"by name", `{"metadata":{"namespace":"team-a"},"spec":{"clusters":[{"name":"alpha"}]}}`, "team-a", "alpha", `{}`, true},
		{"by another name", `{"metadata":{"namespace":"team-a"},"spec":{"clusters":[{"name":"beta"}]}}`, "team-a", "alpha", `{}`, false},
		{"any of several", `{"metadata":{"namespace":"team-a"},"spec":{"clusters":[{"name":"beta"},{"selector":{"matchLabels":{"tier":"dev"}}}]}}`,
			"team-a", "alpha", `{"tier":"dev"}`, true},
		{"In", `{"metadata":{"namespace":"team-a"},"spec":{"clusters":[{"selector":{"matchExpressions":[{"key":"tier","operator":"In","values":["dev","test"]}]}}]}}`,
			"team-a", "alpha", `{"tier":"test"}`, true},
		{"In, without the label", `{"metadata":{"namespace":"team-a"},"spec":{"clusters":[{"selector":{"matchExpressions":[{"key":"tier","operator":"In","values":["dev"]}]}}]}}`,
			"team-a", "alpha", `{}`, false},
		{"Exists", `{"metadata":{"namespace":"team-a"},"spec":{"clusters":[{"selector":{"matchExpressions":[{"key":"tier","operator":"Exists"}]}}]}}`,
			"team-a", "alpha", `{"tier":""}`, true},
		{"DoesNotExist", `{"metadata":{"namespace":"team-a"},"spec":{"clusters":[{"selector":{"matchExpressions":[{"key":"tier","operator":"DoesNotExist"}]}}]}}`,
			"team-a", "alpha", `{"tier":"dev"}`, false},
		{"an operator it does not know selects nothing", `{"metadata":{"namespace":"team-a"},"spec":{"clusters":[{"selector":{"matchExpressions":[{"key":"tier","operator":"Gt","values":["1"]}]}}]}}`,
			"team-a", "alpha", `{"tier":"2"}`, false},
		{"no clusters at all", `{"metadata":{"namespace":"team-a"},"spec":{}}`, "team-a", "alpha", `{}`, false},
	} {
		labels, _ := parsed(t, c.labels).(map[string]any)
		if got := selects(parsed(t, c.install), c.namespace, c.cluster, labels); got != c.want {
			t.Errorf("%s: selects is %t, want %t", c.name, got, c.want)
		}
	}
}

func TestCondition(t *testing.T) {
	for _, c := range []struct {
		object, kind string
		is           bool
		why          string
	}{
		{`{"status":{"conditions":[{"type":"Other","status":"False"},{"type":"Ready","status":"True","reason":"InfoReported"}]}}`, "Ready", true, ""},
		{`{"status":{"conditions":[{"type":"Ready","status":"False","reason":"Reconciling","message":"the add-on is being installed"}]}}`, "Ready", false,
			"Reconciling: the add-on is being installed"},
		{`{"status":{"conditions":[{"type":"Ready","status":"Unknown","message":"waiting"}]}}`, "Ready", false, "waiting"},
		{`{"status":{"conditions":[{"type":"Ready","status":"False"}]}}`, "Ready", false, ""},
		{`{"status":{"conditions":[{"type":"Reconciled","status":"True"}]}}`, "Ready", false, ""},
		{`{}`, "Ready", false, ""},
	} {
		if is, why := condition(parsed(t, c.object), c.kind); is != c.is || why != c.why {
			t.Errorf("%s: %t, %q; want %t, %q", c.object, is, why, c.is, c.why)
		}
	}
}

func TestSaid(t *testing.T) {
	object := parsed(t, `{"metadata":{"name":"vks-terminal","namespace":"svc-vks-terminal-ab1cd"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}`)
	for _, c := range []struct {
		kind, condition, text, path string
		ready                       bool
	}{
		{"AddonRepository", "", "AddonRepository vks-terminal", addons + "/namespaces/svc-vks-terminal-ab1cd/addonrepositories/vks-terminal", true},
		{"AddonRepositoryInstall", "Ready", "AddonRepositoryInstall vks-terminal (Ready)",
			addons + "/namespaces/svc-vks-terminal-ab1cd/addonrepositoryinstalls/vks-terminal", true},
		{"AddonInstall", "Reconciled", "AddonInstall vks-terminal (not Reconciled)", addons + "/namespaces/svc-vks-terminal-ab1cd/addoninstalls/vks-terminal", false},
	} {
		got := said(c.kind, addons, object, c.condition)
		if got.String() != c.text || got.path != c.path || got.ready != c.ready {
			t.Errorf("%s: %q at %s, ready %t; want %q at %s, ready %t", c.kind, got.String(), got.path, got.ready, c.text, c.path, c.ready)
		}
	}
	going := said("ClusterAddon", addons, parsed(t, `{"metadata":{"name":"alpha-vks-terminal","namespace":"team-a","deletionTimestamp":"2026-01-01T00:00:00Z"}}`), "Ready")
	if going.String() != "ClusterAddon alpha-vks-terminal (being deleted)" || going.says() != "being deleted" || going.where() != "ClusterAddon team-a/alpha-vks-terminal" {
		t.Errorf("one that is being deleted: %q, %q, %q", going.String(), going.says(), going.where())
	}
}

// The service's own vSphere Namespace and service account are told from the vCenter flavor's, which
// a Supervisor can have beside this one.
func TestNamesOfTheServices(t *testing.T) {
	for name, want := range map[string]bool{
		"svc-vks-terminal-ab1cd": true, "svc-vks-terminal-domain-c9": true, "svc-vks-terminal-vcenter-ab1cd": false,
		"svc-vks-terminal-vcenter-domain-c9": false, "svc-vks-terminal-vcenter": false, "svc-vks-terminal-": false,
		"svc-vks-terminal": false, "team-a": false, "vks-terminal-ab1cd": false,
	} {
		if got := serviceNamespace(name); got != want {
			t.Errorf("serviceNamespace(%q) is %t, want %t", name, got, want)
		}
	}
	for name, want := range map[string]bool{"sa-vks-terminal-x1y2z": true, "sa-vks-terminal-vcenter-x1y2z": false, "default": false} {
		if got := serviceAccount(name); got != want {
			t.Errorf("serviceAccount(%q) is %t, want %t", name, got, want)
		}
	}
}

func TestToolboxes(t *testing.T) {
	pod := func(ns, name string) thing { return thing{kind: "Pod", namespace: ns, name: name} }
	configMap := func(ns, name string) thing { return thing{kind: "ConfigMap", namespace: ns, name: name} }
	for _, c := range []struct {
		inv  inventory
		want string
	}{
		{inventory{pods: []thing{pod("team-a", "alpha-toolbox-ann")}, configMaps: []thing{configMap("team-a", "alpha-toolbox-ann")}},
			"1 pod and 1 ConfigMap in team-a"},
		{inventory{pods: []thing{pod("team-b", "x-toolbox-ann"), pod("team-a", "alpha-toolbox-ann")},
			configMaps: []thing{configMap("team-b", "x-toolbox-ann"), configMap("team-a", "alpha-toolbox-ann"), configMap("team-a", "alpha-toolbox-bob")}},
			"1 pod and 2 ConfigMaps in team-a (1 ConfigMap without a pod); 1 pod and 1 ConfigMap in team-b"},
		{inventory{configMaps: []thing{configMap("team-a", "alpha-toolbox-ann"), configMap("team-a", "alpha-toolbox-bob")}},
			"0 pods and 2 ConfigMaps in team-a (2 ConfigMaps without a pod)"},
		// The same name in another vSphere Namespace is another toolbox.
		{inventory{pods: []thing{pod("team-b", "alpha-toolbox-ann")}, configMaps: []thing{configMap("team-a", "alpha-toolbox-ann")}},
			"0 pods and 1 ConfigMap in team-a (1 ConfigMap without a pod); 1 pod and 0 ConfigMaps in team-b"},
	} {
		if got := toolboxes(&c.inv); got != c.want {
			t.Errorf("toolboxes: %q, want %q", got, c.want)
		}
	}
}

func TestClusterLine(t *testing.T) {
	ready := &thing{kind: "ClusterAddon", name: "alpha-vks-terminal", state: "Ready", ready: true}
	for _, c := range []struct {
		cluster cluster
		want    string
	}{
		{cluster{namespace: "team-a", name: "alpha", listed: true, addon: ready, release: "vks-terminal.example.com.0.12.0",
			config: &thing{}, settings: &thing{}},
			"team-a/alpha: no vks-terminal label, add-on Ready, release vks-terminal.example.com.0.12.0, settings ConfigMap, AddonConfig"},
		{cluster{namespace: "team-a", name: "beta", listed: true, label: "enabled", unready: "not provisioned yet (Provisioning)"},
			"team-a/beta: label enabled, no ClusterAddon, no settings ConfigMap, no AddonConfig, not provisioned yet (Provisioning)"},
		{cluster{namespace: "team-a", name: "gone", config: &thing{}, kept: true, settingsWhy: "HTTP 403"},
			"team-a/gone: no such cluster, no ClusterAddon, settings ConfigMap not read, AddonConfig (which stays when the add-on comes off)"},
		{cluster{namespace: "team-a", name: "alpha", listed: true, addon: &thing{going: true}},
			"team-a/alpha: no vks-terminal label, ClusterAddon being deleted, no settings ConfigMap, no AddonConfig"},
	} {
		if got := c.cluster.String(); got != c.want {
			t.Errorf("cluster line: %q, want %q", got, c.want)
		}
	}
}

func TestStepsOfAQuestion(t *testing.T) {
	for _, c := range []struct {
		parts []string
		want  string
	}{
		{nil, ""}, {[]string{"this"}, "this"}, {[]string{"this", "that"}, "this, then that"}, {[]string{"this", "that", "the last"}, "this, that, then the last"},
	} {
		if got := steps(c.parts); got != c.want {
			t.Errorf("steps(%q): %q, want %q", c.parts, got, c.want)
		}
	}
	if got := []string{nowHave(0), nowHave(1), nowHave(12)}; !reflect.DeepEqual(got, []string{"none has it now", "1 has it now", "12 have it now"}) {
		t.Errorf("nowHave: %q", got)
	}
	if got := []string{plural(0, "pod"), plural(1, "pod"), plural(2, "pod")}; !reflect.DeepEqual(got, []string{"0 pods", "1 pod", "2 pods"}) {
		t.Errorf("plural: %q", got)
	}
}

func TestStateOfAnInstalledPlugin(t *testing.T) {
	for _, c := range []struct {
		plugin installed
		want   string
	}{
		{installed{status: "ready", enabled: true}, "ready"}, {installed{status: "unavailable", enabled: true}, "unavailable"},
		{installed{status: "ready"}, "ready, disabled"}, {installed{enabled: true}, "no status"},
	} {
		if got := c.plugin.state(); got != c.want {
			t.Errorf("state: %q, want %q", got, c.want)
		}
	}
}
