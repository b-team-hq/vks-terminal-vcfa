// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

// What a review of this installer found, each as the test that failed then (the TestReview tests),
// and the rules that came of it: a remove deletes only what it read, asked about and can show is
// the add-on's, by the object's ID; what cannot be read is not nothing; a change is for one
// Supervisor; and the plugin is VKS Terminal's own, published to what was asked for. Every reply
// is written in its test: nothing here listens, and nothing is called.

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/console"
	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/trust"
)

// replies answers every call a test's installer makes: the HTTP status and the body.
type replies func(*http.Request) (int, string)

func (f replies) RoundTrip(r *http.Request) (*http.Response, error) {
	code, body := f(r)
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func answering(f replies) *http.Client { return &http.Client{Transport: f} }

// quiet is a tool that says nothing, waits no time, and has no terminal to ask on.
func quiet() *tool {
	return &tool{con: newConsole(io.Discard), stdout: io.Discard, stderr: io.Discard, wait: func(time.Duration) {}}
}

// typed is a terminal on which the answers are typed already.
type typed struct{ *strings.Reader }

func (typed) Close() error             { return nil }
func (typed) EchoOff() (func(), error) { return func() {}, nil }

func says(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("the error is %v, want one that says %q", err, want)
	}
}

func zipped(t *testing.T, manifest string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, err := z.Create("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Write([]byte(manifest)); err != nil {
		t.Fatal(err)
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// Enter at "which Supervisor" names none: an install is for one, and --yes does not make it every one.
func TestReviewBlankSupervisor(t *testing.T) {
	c := answering(func(*http.Request) (int, string) {
		return 200, `{"items":[{"supervisor":"s1","info":{"name":"East"}},{"supervisor":"s2","info":{"name":"West"}}]}`
	})
	for _, answer := range []string{"\n", "  \n", ""} {
		a := &addon{tool: quiet(), o: &addonOptions{mode: "every-cluster", vcenter: "vc.invalid"}, vc: c}
		a.con = console.NewWith(io.Discard, func() (console.Terminal, error) { return typed{strings.NewReader(answer)}, nil })
		a.con.Yes = true
		got, err := a.supervisors(context.Background())
		if err == nil || len(got) != 0 {
			t.Errorf("the answer %q gave Supervisors %v and the error %v, want none and an error", answer, got, err)
		}
	}
	// --status shows every one.
	a := &addon{tool: quiet(), o: &addonOptions{mode: "status", vcenter: "vc.invalid"}, vc: c}
	if got, err := a.supervisors(context.Background()); err != nil || len(got) != 2 {
		t.Errorf("--status has Supervisors %v and the error %v, want both", got, err)
	}
}

func TestPick(t *testing.T) {
	all := []supervisor{{"s1", "East"}, {"s2", "West"}, {"s3", "West"}, {"East", "s9"}}
	for _, c := range []struct{ wanted, id, why string }{
		{"s2", "s2", ""},
		{"s9", "East", ""},
		{"East", "East", ""}, // an ID comes before a name
		{"West", "", "vCenter has 2 Supervisors named West: pass --supervisor with the ID of one (s2, s3)"},
		{"North", "", "vCenter has no Supervisor North (it has: "},
	} {
		got, err := pick(all, c.wanted)
		if c.why != "" {
			says(t, err, c.why)
		} else if err != nil || got.id != c.id {
			t.Errorf("pick %s: %v, %v; want %s", c.wanted, got, err, c.id)
		}
	}
	if _, err := pick(nil, "East"); err == nil {
		t.Error("picked a Supervisor from none")
	}
}

func TestSupervisorList(t *testing.T) {
	for _, body := range []string{`{}`, `[]`, `{"items":{}}`, `{"items":[{"supervisor":"s1"}]}`, `{"items":[{"info":{"name":"East"}}]}`, `not JSON`} {
		if got, err := supervisorList([]byte(body)); err == nil {
			t.Errorf("%s: read as the Supervisors %v", body, got)
		}
	}
	got, err := supervisorList([]byte(`{"items":[]}`))
	if err != nil || len(got) != 0 {
		t.Errorf("a list of none: %v, %v", got, err)
	}
}

// A remove deletes nothing it did not ask about, nothing that is not shown to be the add-on's, and
// nothing while what it decides by cannot be read. Every call goes to the replies below: there is
// no service and no registration, only what an earlier remove could have left.
func TestReviewRemoval(t *testing.T) {
	const settingsPath = "/api/v1/namespaces/team/configmaps/alpha-vks-terminal"
	const settings = `{"metadata":{"name":"alpha-vks-terminal","namespace":"team","uid":"settings","labels":{"app.kubernetes.io/name":"vks-terminal","vks-terminal/cluster":"alpha"}},"data":{"addonVersion":"0.12.0","imageRepository":"example.test/vks-terminal"}}`
	const cluster = `{"items":[{"metadata":{"name":"alpha","namespace":"team"}}]}`
	const addonList = `{"items":[{"metadata":{"name":"alpha-vks-terminal","namespace":"team","uid":"addon"},"spec":{"clusterName":"alpha","addonRef":{"name":"vks-terminal"}}}]}`
	const pod = `{"items":[{"metadata":{"name":"alpha-toolbox-user","namespace":"team","uid":"pod-1","labels":{"app.kubernetes.io/name":"vks-terminal","app.kubernetes.io/instance":"alpha-toolbox-user","vks-terminal/cluster":"alpha"},"annotations":{"vks-terminal/user":"user"}}}]}`
	for _, c := range []struct {
		scenario string
		yes      bool
		why      string // what the error says; none if it ends well
	}{
		{"first list failed", false, "nothing changed: what could not be read (above) may be users' toolboxes"},
		{"settings still in use", true, "could not remove everything"},
		{"unrelated ConfigMap", true, ""},
		{"new pod after empty inventory", false, "could not remove everything"},
		{"new pod after empty inventory", true, "could not remove everything"}, // --yes answers a question, and none was asked
	} {
		t.Run(c.scenario, func(t *testing.T) {
			var deleted []string
			podReads := 0
			client := answering(func(r *http.Request) (int, string) {
				path := r.URL.Path
				if r.Method == http.MethodDelete {
					deleted = append(deleted, path)
					return 200, `{"status":"Success"}`
				}
				switch path {
				case management + "/supervisor-services":
					return 200, "[]"
				case management + "/supervisors/summaries":
					return 200, `{"items":[{"supervisor":"s1","info":{"name":"East"}}]}`
				case management + "/supervisors/s1/supervisor-services":
					return 200, `{"supervisor_services":[]}`
				case "/api/v1/pods":
					podReads++
					if c.scenario == "first list failed" && podReads == 1 {
						return 503, `{"message":"busy"}`
					}
					if podReads >= 2 && (c.scenario == "first list failed" || c.scenario == "new pod after empty inventory") {
						return 200, pod
					}
				case "/apis/" + clusterGroup:
					return 200, `{"preferredVersion":{"groupVersion":"cluster.x-k8s.io/v1beta1"}}`
				case "/apis/" + clusterGroup + "/v1beta1/clusters":
					return 200, cluster
				case "/apis/" + imageGroup:
					return 404, ""
				case addons + "/clusteraddons":
					if c.scenario == "settings still in use" {
						return 200, addonList
					}
				case "/api/v1/configmaps":
					if c.scenario == "settings still in use" {
						return 200, `{"items":[` + settings + `]}`
					}
				case settingsPath:
					if c.scenario == "settings still in use" {
						return 200, settings
					}
					if c.scenario == "unrelated ConfigMap" {
						return 200, `{"metadata":{"name":"alpha-vks-terminal","namespace":"team","uid":"other"},"data":{"team-notes":"keep me"}}`
					}
					return 404, ""
				}
				return 200, `{"items":[]}`
			})
			a := &addon{tool: quiet(), o: &addonOptions{mode: "remove", vcenter: "vc.invalid"}, vc: client, sv: "sup.invalid", svc: client}
			a.con.Yes = c.yes
			err := a.remove(context.Background(), supervisor{"s1", "East"})
			if len(deleted) > 0 {
				t.Errorf("deleted %v (and returned %v)", deleted, err)
			}
			if c.why == "" && err != nil {
				t.Errorf("returned %v, want no error", err)
			} else if c.why != "" {
				says(t, err, c.why)
			}
		})
	}
}

// A toolbox is what the page makes: the add-on's label is on a cluster's settings too, and on
// anything someone gives it.
func TestToolbox(t *testing.T) {
	const page = `{"metadata":{"name":"alpha-toolbox-ann","namespace":"team","labels":{"app.kubernetes.io/name":"vks-terminal",
		"app.kubernetes.io/instance":"alpha-toolbox-ann","vks-terminal/cluster":"alpha"},"annotations":{"vks-terminal/user":"ann"}}}`
	if !toolbox(parsed(t, page)) {
		t.Error("the page's toolbox is not read as one")
	}
	for name, object := range map[string]string{
		"a cluster's settings": `{"metadata":{"name":"alpha-vks-terminal","labels":{"app.kubernetes.io/name":"vks-terminal","vks-terminal/cluster":"alpha"}}}`,
		"the label alone":      `{"metadata":{"name":"report","labels":{"app.kubernetes.io/name":"vks-terminal"}}}`,
		"without its user": `{"metadata":{"name":"alpha-toolbox-ann","labels":{"app.kubernetes.io/name":"vks-terminal",
			"app.kubernetes.io/instance":"alpha-toolbox-ann","vks-terminal/cluster":"alpha"}}}`,
		"another's instance": `{"metadata":{"name":"alpha-toolbox-ann","labels":{"app.kubernetes.io/name":"vks-terminal",
			"app.kubernetes.io/instance":"alpha-toolbox-bob","vks-terminal/cluster":"alpha"},"annotations":{"vks-terminal/user":"ann"}}}`,
		"another cluster's name": `{"metadata":{"name":"alpha-toolbox-ann","labels":{"app.kubernetes.io/name":"vks-terminal",
			"app.kubernetes.io/instance":"alpha-toolbox-ann","vks-terminal/cluster":"beta"},"annotations":{"vks-terminal/user":"ann"}}}`,
		"another product": `{"metadata":{"name":"alpha-toolbox-ann","labels":{"app.kubernetes.io/name":"vks-terminal-vcenter",
			"app.kubernetes.io/instance":"alpha-toolbox-ann","vks-terminal/cluster":"alpha"},"annotations":{"vks-terminal/user":"ann"}}}`,
		"no object": `[]`,
	} {
		if toolbox(parsed(t, object)) {
			t.Errorf("%s is read as a user's toolbox", name)
		}
	}
}

// A cluster's settings are VKS's ConfigMap of that name, which has no label to know it by: it is the
// add-on's by what the add-on's template writes in it.
func TestSettingsOf(t *testing.T) {
	for _, c := range []struct {
		name, object string
		want         bool
	}{
		{"as VKS writes it", `{"metadata":{"name":"alpha-vks-terminal"},"data":{"addonVersion":"0.12.0","busyHours":"8","idleHours":"24","imageRepository":"ghcr.io/x"}}`, true},
		{"a pre-release", `{"data":{"addonVersion":"1.0.0-rc.1","imageRepository":"ghcr.io/x"}}`, true},
		{"with the add-on's labels", `{"metadata":{"labels":{"app.kubernetes.io/name":"vks-terminal","vks-terminal/cluster":"alpha"}},"data":{"addonVersion":"0.12.0","imageRepository":"r"}}`, true},
		{"someone's notes", `{"metadata":{"name":"alpha-vks-terminal"},"data":{"team-notes":"keep me"}}`, false},
		{"no data", `{"metadata":{"name":"alpha-vks-terminal"}}`, false},
		{"a version that is none", `{"data":{"addonVersion":"latest","imageRepository":"r"}}`, false},
		{"no image repository", `{"data":{"addonVersion":"0.12.0"}}`, false},
		{"another product's label", `{"metadata":{"labels":{"app.kubernetes.io/name":"other"}},"data":{"addonVersion":"0.12.0","imageRepository":"r"}}`, false},
		{"another cluster's", `{"metadata":{"labels":{"vks-terminal/cluster":"beta"}},"data":{"addonVersion":"0.12.0","imageRepository":"r"}}`, false},
		{"a toolbox's", `{"metadata":{"labels":{"app.kubernetes.io/instance":"alpha-toolbox-ann"}},"data":{"addonVersion":"0.12.0","imageRepository":"r"}}`, false},
	} {
		if got := settingsOf(parsed(t, c.object), "alpha"); got != c.want {
			t.Errorf("%s: settingsOf is %t, want %t", c.name, got, c.want)
		}
	}
}

func TestConfigOf(t *testing.T) {
	for _, c := range []struct {
		name, object string
		want         bool
	}{
		{"as VKS makes it", `{"metadata":{"labels":{"addon.kubernetes.vmware.com/addon-name":"vks-terminal","cluster.x-k8s.io/cluster-name":"alpha"},
			"ownerReferences":[{"kind":"ClusterAddon","name":"alpha-vks-terminal"}]},
			"spec":{"addonConfigDefinitionRef":{"name":"vks-terminal.example.com.0.12.0"},"clusterName":"alpha"}}`, true},
		{"applied by hand, for the add-on's definition", `{"spec":{"addonConfigDefinitionRef":{"name":"vks-terminal.example.com.0.12.0"},"clusterName":"alpha","values":{}}}`, true},
		{"owned by the cluster's ClusterAddon", `{"metadata":{"ownerReferences":[{"kind":"ClusterAddon","name":"alpha-vks-terminal"}]}}`, true},
		{"the name alone", `{"metadata":{"name":"alpha-vks-terminal"}}`, false},
		{"another add-on's label", `{"metadata":{"labels":{"addon.kubernetes.vmware.com/addon-name":"other"}},"spec":{"addonConfigDefinitionRef":{"name":"vks-terminal.x.1.0.0"}}}`, false},
		{"another cluster's, by its spec", `{"metadata":{"labels":{"addon.kubernetes.vmware.com/addon-name":"vks-terminal"}},"spec":{"clusterName":"beta"}}`, false},
		{"another cluster's, by its label", `{"metadata":{"labels":{"addon.kubernetes.vmware.com/addon-name":"vks-terminal","cluster.x-k8s.io/cluster-name":"beta"}}}`, false},
		{"another product's definition", `{"spec":{"addonConfigDefinitionRef":{"name":"vks-terminal-vcenter.example.com.0.5.0"}}}`, false},
		{"another cluster's ClusterAddon", `{"metadata":{"ownerReferences":[{"kind":"ClusterAddon","name":"beta-vks-terminal"}]}}`, false},
	} {
		if got := configOf(parsed(t, c.object), "alpha"); got != c.want {
			t.Errorf("%s: configOf is %t, want %t", c.name, got, c.want)
		}
	}
}

func TestClusterAddon(t *testing.T) {
	for _, c := range []struct {
		object string
		want   bool
	}{
		{`{"spec":{"addonRef":{"name":"vks-terminal","namespace":"vmware-system-vks-public"},"clusterName":"alpha"}}`, true},
		{`{"spec":{"addonRef":{"name":"vks-terminal"}}}`, true},
		{`{"metadata":{"labels":{"addon.kubernetes.vmware.com/addon-name":"vks-terminal"}}}`, true},
		{`{"spec":{"addonRef":{"name":"vks-terminal","namespace":"team"}}}`, false},
		{`{"spec":{"addonRef":{"name":"cert-manager"}},"metadata":{"labels":{"addon.kubernetes.vmware.com/addon-name":"vks-terminal"}}}`, false},
		{`{"metadata":{"name":"alpha-vks-terminal"}}`, false},
	} {
		if got := clusterAddon(parsed(t, c.object)); got != c.want {
			t.Errorf("%s: clusterAddon is %t, want %t", c.object, got, c.want)
		}
	}
}

// A list is one only if it says so: an answer in another form is not a list of nothing.
func TestKubeList(t *testing.T) {
	for _, c := range []struct {
		body string
		n    int
		ok   bool
	}{
		{`{"kind":"PodList","items":[]}`, 0, true},
		{`{"items":[{"metadata":{"name":"a"}},{"metadata":{"name":"b"}}]}`, 2, true},
		{`{"kind":"ConfigMapList","items":null}`, 0, true},
		{`{"kind":"ConfigMapList"}`, 0, true},
		{`{}`, 0, false},
		{`{"kind":"Status","status":"Success"}`, 0, false},
		{`{"items":{}}`, 0, false},
		{`{"items":"none"}`, 0, false},
		{`{"items":[{"metadata":{}}]}`, 0, false},
		{`{"items":["a"]}`, 0, false},
		{`[]`, 0, false},
		{``, 0, false},
		{`<html>`, 0, false},
	} {
		if items, ok := kubeList([]byte(c.body)); ok != c.ok || len(items) != c.n {
			t.Errorf("%s: %d items, %t; want %d, %t", c.body, len(items), ok, c.n, c.ok)
		}
	}
	items, _ := kubeList([]byte(`{"items":[{"metadata":{"name":"a","namespace":"team"}},{"metadata":{"name":"b"}}]}`))
	if placed(items) == "" {
		t.Error("an object without a namespace passed for one with a place")
	}
	if why := placed(items[:1]); why != "" {
		t.Errorf("an object with a namespace: %s", why)
	}
}

// A catalog is the add-on's own only if the add-on is all it offers.
func TestOffered(t *testing.T) {
	repo := func(offerings string) any {
		annotations := map[string]any{}
		if offerings != "" {
			annotations[offeringsKey] = offerings
		}
		return map[string]any{"metadata": map[string]any{"annotations": annotations}}
	}
	for _, c := range []struct {
		offerings            string
		ours, others, unread bool
	}{
		{`{"repositoryVersion":"1.0.0","packages":{"vks-terminal.example.com":{"versions":[]}}}`, true, false, false},
		{`{"packages":{"vks-terminal.example.com":{},"cert-manager.example.com":{}}}`, true, true, false},
		{`{"packages":{"cert-manager.example.com":{}}}`, false, true, false},
		{`{"packages":{"vks-terminal-vcenter.example.com":{}}}`, false, true, false},
		{`{"packages":{}}`, false, false, false},
		{``, false, false, false},
		{`"vks-terminal.example.com": not JSON`, true, false, true}, // it names the add-on, and what else it offers is not known
		{`not JSON`, false, false, true},
	} {
		if ours, others, unread := offered(repo(c.offerings)); ours != c.ours || others != c.others || unread != c.unread {
			t.Errorf("%s: ours %t, others %t, unread %t; want %t, %t, %t", c.offerings, ours, others, unread, c.ours, c.others, c.unread)
		}
	}
}

// A catalog that offers the add-on beside other packages is not the add-on's registration: no way
// has it, a remove deletes neither it nor its AddonRepositoryInstall, and an AddonInstall for an
// add-on of the name in another namespace is not the add-on's either.
func TestReviewSharedCatalog(t *testing.T) {
	const mixed = `{"items":[{"metadata":{"name":"team-catalog","namespace":"vmware-system-vks-public","uid":"r","annotations":{"addons.kubernetes.vmware.com/package-offerings":"{\"packages\":{\"vks-terminal.example.test\":{},\"other.example.test\":{}}}"}}}]}`
	const attached = `{"items":[{"metadata":{"name":"team-install","namespace":"vmware-system-vks-public","uid":"i"},"spec":{"addonRepositoryRef":{"name":"team-catalog","namespace":"vmware-system-vks-public"}}}]}`
	const elsewhere = `{"items":[{"metadata":{"name":"theirs","namespace":"team","uid":"a"},"spec":{"addonRef":{"name":"vks-terminal","namespace":"team"}}}]}`
	var deletes []string
	c := answering(func(r *http.Request) (int, string) {
		if r.Method == http.MethodDelete {
			deletes = append(deletes, r.URL.Path)
			return 200, "{}"
		}
		switch r.URL.Path {
		case management + "/supervisors/s1/supervisor-services":
			return 200, `{"supervisor_services":[]}`
		case addons + "/addonrepositories":
			return 200, mixed
		case addons + "/addonrepositoryinstalls":
			return 200, attached
		case addons + "/addoninstalls":
			return 200, elsewhere
		}
		return 404, ""
	})
	a := &addon{tool: quiet(), o: &addonOptions{mode: "remove", vcenter: "vc.invalid"}, vc: c, sv: "sup.invalid", svc: c}
	ctx := context.Background()
	if err := a.look(ctx, supervisor{"s1", "East"}); err != nil {
		t.Fatal(err)
	}
	if a.perNamespaceWay() || len(a.regs)+len(a.aris)+len(a.installs) != 0 {
		t.Errorf("a shared catalog is taken for the add-on's registration: %v, %v, %v", a.regs, a.aris, a.installs)
	}
	want := []string{"AddonRepository vmware-system-vks-public/team-catalog", "AddonRepositoryInstall vmware-system-vks-public/team-install"}
	if !slices.Equal(a.shared, want) {
		t.Errorf("shared is %v, want %v", a.shared, want)
	}
	if len(a.apart) != 1 || !strings.HasPrefix(a.apart[0], "AddonInstall team/theirs: ") {
		t.Errorf("apart is %v, want the AddonInstall for another namespace's add-on", a.apart)
	}
	if err := a.removeRegistration(ctx); err != nil || len(deletes) > 0 {
		t.Errorf("deleted %v of a shared catalog (and returned %v)", deletes, err)
	}
	// Lists in another form are not lists of nothing.
	for _, broken := range []string{addons + "/addonrepositories", addons + "/addonrepositoryinstalls", addons + "/addoninstalls",
		management + "/supervisors/s1/supervisor-services"} {
		c := answering(func(r *http.Request) (int, string) {
			if r.URL.Path == broken {
				return 200, `{"kind":"Status"}`
			}
			if strings.HasPrefix(r.URL.Path, management) {
				return 200, `{"supervisor_services":[]}`
			}
			return 200, `{"items":[]}`
		})
		a := &addon{tool: quiet(), o: &addonOptions{mode: "remove", vcenter: "vc.invalid"}, vc: c, sv: "sup.invalid", svc: c}
		says(t, a.look(ctx, supervisor{"s1", "East"}), "came in a form this installer cannot read: nothing changed")
	}
}

// A delete is for the object that was read, by its UID, and is sent once: the wait for it only reads.
func TestDeleteThings(t *testing.T) {
	type call struct{ method, path, body string }
	var calls []call
	reads := map[string]int{}
	c := answering(func(r *http.Request) (int, string) {
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
		}
		calls = append(calls, call{r.Method, r.URL.Path, strings.TrimSpace(string(body))})
		name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if r.Method == http.MethodDelete {
			switch name {
			case "gone":
				return 404, `{"message":"not found"}`
			case "replaced":
				return 409, `{"message":"Precondition failed: UID in precondition: u-replaced, UID in object meta: other"}`
			case "refused":
				return 403, `{"message":"pods is forbidden"}`
			}
			return 200, `{}`
		}
		reads[name]++
		switch {
		case name == "slow" && reads[name] < 3:
			return 200, `{"metadata":{"name":"slow","uid":"u-slow","deletionTimestamp":"now"}}`
		case name == "remade":
			return 200, `{"metadata":{"name":"remade","uid":"another"}}`
		}
		return 404, `{"message":"not found"}`
	})
	a := &addon{tool: quiet(), o: &addonOptions{mode: "remove"}, sv: "sup.invalid", svc: c}
	var things []thing
	for _, name := range []string{"gone", "replaced", "refused", "slow", "remade", "quick"} {
		things = append(things, thing{kind: "Pod", namespace: "team", name: name, uid: "u-" + name, path: "/api/v1/namespaces/team/pods/" + name})
	}
	things = append(things, thing{kind: "Pod", namespace: "team", name: "unnamed", path: "/api/v1/namespaces/team/pods/unnamed"})
	left := map[string]string{}
	a.deleteThings(context.Background(), things, left)
	want := map[string]string{
		"/api/v1/namespaces/team/pods/replaced": another,
		"/api/v1/namespaces/team/pods/refused":  "HTTP 403 pods is forbidden",
		"/api/v1/namespaces/team/pods/remade":   another,
		"/api/v1/namespaces/team/pods/unnamed":  "the Supervisor gave no UID for it, so it cannot be told from another of its name: not deleted",
	}
	if len(left) != len(want) {
		t.Errorf("left is %v, want %v", left, want)
	}
	for path, why := range want {
		if left[path] != why {
			t.Errorf("%s: left for %q, want %q", path, left[path], why)
		}
	}
	deletes := map[string]int{}
	for _, c := range calls {
		if c.method != http.MethodDelete {
			continue
		}
		deletes[c.path]++
		name := c.path[strings.LastIndex(c.path, "/")+1:]
		var options struct {
			Kind          string `json:"kind"`
			Preconditions struct {
				UID string `json:"uid"`
			} `json:"preconditions"`
		}
		if err := json.Unmarshal([]byte(c.body), &options); err != nil || options.Kind != "DeleteOptions" || options.Preconditions.UID != "u-"+name {
			t.Errorf("DELETE %s was sent with %q, want DeleteOptions for the UID u-%s", c.path, c.body, name)
		}
	}
	for path, n := range deletes {
		if n != 1 {
			t.Errorf("DELETE %s was sent %d times, want once", path, n)
		}
	}
	if deletes["/api/v1/namespaces/team/pods/unnamed"] != 0 {
		t.Error("a delete was sent for an object without a UID")
	}
	if reads["slow"] != 3 {
		t.Errorf("the object that takes time was read %d times, want until it was gone (3)", reads["slow"])
	}
}

// A selected cluster that is still being made has no add-on yet: that is a difference, not a pass.
func TestReviewProvisioningCluster(t *testing.T) {
	a := &addon{o: &addonOptions{mode: "per-namespace", enables: []string{"team"}}}
	inv := &inventory{repos: []thing{{ready: true}}, aris: []thing{{ready: true}}, installs: []thing{{namespace: "team", ready: true}},
		clusters: []*cluster{{listed: true, namespace: "team", name: "alpha", selected: true, unready: "not provisioned yet (Provisioning)"}}}
	diff := a.differences(supervisor{"s1", "East"}, inv, "", "")
	if len(diff) != 1 || !strings.Contains(diff[0], "cluster team/alpha") || !strings.Contains(diff[0], "so it has no add-on yet") {
		t.Errorf("a selected cluster that is being made, without a ClusterAddon: the differences are %q", diff)
	}
	// One that is being deleted is not waited for.
	inv.clusters[0].deleting = true
	if diff := a.differences(supervisor{"s1", "East"}, inv, "", ""); len(diff) != 0 {
		t.Errorf("a cluster that is being deleted: the differences are %q, want none", diff)
	}
}

// A certificate for other names than the address it was sent from is told from one that is for
// it and has another CA: only the first is helped by --supervisor-address.
func TestNotFor(t *testing.T) {
	srv := httptest.NewTLSServer(nil) // for its certificate, which is for 127.0.0.1, ::1, example.com and *.example.com
	defer srv.Close()
	sent := []*x509.Certificate{srv.Certificate()}
	for _, c := range []struct {
		host  string
		other bool
	}{
		{"127.0.0.1", false},
		{"127.0.0.1:6443", false},
		{"example.com", false},
		{"192.0.2.10", true},
		{"192.0.2.10:443", true},
		{"supervisor.example.net", true},
	} {
		names, other := notFor(sent, c.host)
		if other != c.other {
			t.Errorf("reached at %s: for another address is %v, want %v", c.host, other, c.other)
		}
		if want := "example.com"; c.other && strings.Join(names, " ") != want {
			t.Errorf("reached at %s: the names it is for are %q, want %q", c.host, names, want)
		}
		if !c.other && names != nil {
			t.Errorf("reached at %s: it names %q for a certificate that is for the address", c.host, names)
		}
	}
	// Names that are no host names (a wildcard, or text for the terminal) are not passed on, and
	// no more than three are.
	many := *srv.Certificate()
	many.DNSNames = []string{"*.example.com", "a.example.com", "x\x1b[31m", "b.example.com", "c.example.com", "d.example.com"}
	if names, other := notFor([]*x509.Certificate{&many}, "192.0.2.10"); !other || strings.Join(names, " ") != "a.example.com b.example.com c.example.com" {
		t.Errorf("the names passed on are %q (another address: %v)", names, other)
	}
	if names, other := notFor(nil, "192.0.2.10"); other || names != nil {
		t.Errorf("no certificate sent: %q, %v", names, other)
	}
}

// Only certificates go into the plugin, and a file with a private key is refused unseen.
func TestReviewMixedPEM(t *testing.T) {
	srv := httptest.NewTLSServer(nil) // for its certificate only
	defer srv.Close()
	certificate := trust.PEM(srv.Certificate())
	const marker = "NON_CERTIFICATE_LOCAL_MARKER"
	file := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(file, []byte("notes: "+marker+"\n"+certificate+marker+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	p := &plugin{tool: quiet(), o: &pluginOptions{vcfa: "https://portal.invalid", allOrgs: true, ca: file}}
	if err := p.check(); err != nil {
		t.Fatal(err)
	}
	if p.o.caText != strings.TrimSpace(certificate) && p.o.caText != certificate {
		t.Errorf("the CA for the plugin is %q, want the certificate alone", p.o.caText)
	}
	prepared, err := withSettings(zipped(t, `{}`), settings{CA: p.o.caText})
	if err != nil {
		t.Fatal(err)
	}
	if added, ok := inZip(prepared, settingsZip); !ok || bytes.Contains(added, []byte(marker)) {
		t.Errorf("what is in the file beside the certificate went into %s: %s", settingsZip, added)
	}
	for _, kind := range []string{"PRIVATE KEY", "RSA PRIVATE KEY", "EC PRIVATE KEY", "ENCRYPTED PRIVATE KEY"} {
		key := "-----BEGIN " + kind + "-----\nTUFERS1VUC1LRVk=\n-----END " + kind + "-----\n"
		if err := os.WriteFile(file, []byte(certificate+key), 0600); err != nil {
			t.Fatal(err)
		}
		p := &plugin{tool: quiet(), o: &pluginOptions{vcfa: "https://portal.invalid", allOrgs: true, ca: file}}
		err := p.check()
		says(t, err, "has a private key in it")
		if err != nil && strings.Contains(err.Error(), "TUFERS1VUC1LRVk") {
			t.Errorf("the error shows the key: %v", err)
		}
	}
}

// An install checks where the plugin is published against what was asked for: not less, not more,
// and what VCF Automation does not say is not checked, which fails too.
func TestReviewPublication(t *testing.T) {
	const plugins = `[{"id":"urn:vcloud:uiPlugin:p","pluginName":"VKS Terminal","vendor":"vks-terminal","enabled":true,"version":"0.12.0","plugin_status":"ready"}]`
	const orgs = `{"resultTotal":3,"pageCount":1,"page":1,"pageSize":128,"values":[{"name":"System","id":"s"},{"name":"east","id":"e"},{"name":"west","id":"w"}]}`
	for _, c := range []struct {
		label  string
		status int
		body   string
		all    bool
		why    string // what it says is different; none if the check passes
	}{
		{"as asked", 200, `[{"name":"east","id":"e"}]`, false, ""},
		{"wrong scope", 200, `[{"name":"east","id":"e"},{"name":"west","id":"w"}]`, false, "also published to organization west, which was not asked for"},
		{"another organization of the name", 200, `[{"name":"east","id":"other"}]`, false, "not published to organization east"},
		{"tenants unreadable", 404, "", false, "does not say which organizations"},
		{"tenants refused", 403, `{"message":"no"}`, false, "could not be read"},
		{"tenants in another form", 200, `{"unexpected":true}`, false, "could not be read"},
		{"tenants without their IDs", 200, `[{"name":"east"}]`, false, "could not be read"},
		{"tenants as a page of them", 200, `{"values":[{"name":"east","id":"e"}]}`, false, ""},
		{"all requested and published", 200, `[{"name":"east","id":"e"},{"name":"west","id":"w"}]`, true, ""},
		{"all requested and published, the provider's too", 200, `[{"name":"System","id":"s"},{"name":"east","id":"e"},{"name":"west","id":"w"}]`, true, ""},
		{"all requested but none published", 200, "[]", true, "not published to organization east"},
		{"all requested, one missing", 200, `[{"name":"east","id":"e"}]`, true, "not published to organization west"},
	} {
		t.Run(c.label, func(t *testing.T) {
			var notes bytes.Buffer
			client := answering(func(r *http.Request) (int, string) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/tenants"):
					return c.status, c.body
				case r.URL.Path == "/cloudapi/1.0.0/orgs":
					return 200, orgs
				}
				return 200, plugins
			})
			opts := &pluginOptions{vcfa: "https://portal.invalid", allOrgs: c.all}
			p := &plugin{tool: quiet(), o: opts, client: client, manifest: map[string]any{"name": "VKS Terminal", "vendor": "vks-terminal"}}
			p.con = newConsole(&notes)
			if !c.all {
				opts.orgs, p.orgIDs = []string{"east"}, map[string]string{"east": "e"}
			}
			err := p.checkInstall(context.Background(), "urn:vcloud:uiPlugin:p", "0.12.0")
			switch {
			case c.why == "" && err != nil:
				t.Errorf("returned %v, want no error (it said: %s)", err, notes.String())
			case c.why != "" && (err == nil || !strings.Contains(notes.String(), c.why)):
				t.Errorf("returned %v and said %q, want a difference that says %q", err, notes.String(), c.why)
			}
		})
	}
}

// "Every organization" is VCF Automation's own list of them, read whole, without the provider's own.
func TestOrganizations(t *testing.T) {
	pages := []string{
		`{"resultTotal":3,"pageCount":2,"page":1,"pageSize":2,"values":[{"name":"System","id":"s"},{"name":"east","id":"e"}]}`,
		`{"resultTotal":3,"pageCount":2,"page":2,"pageSize":2,"values":[{"name":"west","id":"w"}]}`,
	}
	var asked []string
	client := answering(func(r *http.Request) (int, string) {
		asked = append(asked, r.URL.Query().Get("page"))
		return 200, pages[len(asked)-1]
	})
	p := &plugin{tool: quiet(), o: &pluginOptions{vcfa: "https://portal.invalid"}, client: client}
	names, ids, why := p.organizations(context.Background())
	if why != "" || !slices.Equal(names, []string{"east", "west"}) || !slices.Equal(ids, []string{"e", "w"}) || !slices.Equal(asked, []string{"1", "2"}) {
		t.Errorf("organizations: %v, %v, %q, after pages %v", names, ids, why, asked)
	}
	for _, body := range []string{`[]`, `{}`, `{"values":[]}`, `{"values":{},"pageCount":1}`, `{"values":[{"name":"east"}],"pageCount":1}`,
		`{"values":["east"],"pageCount":1}`, `{"values":[],"pageCount":0}`, `not JSON`} {
		client := answering(func(*http.Request) (int, string) { return 200, body })
		p := &plugin{tool: quiet(), o: &pluginOptions{vcfa: "https://portal.invalid"}, client: client}
		if names, _, why := p.organizations(context.Background()); why == "" {
			t.Errorf("%s: read as the organizations %v", body, names)
		}
	}
}

// An answer that is no list of plugins is not a list without the plugin.
func TestReviewPluginListShape(t *testing.T) {
	for _, body := range []string{`{"unexpected":true}`, `{"values":[]}`, `["VKS Terminal"]`, `[{"pluginName":"VKS Terminal","vendor":"vks-terminal"}]`,
		`[{"pluginName":"VKS Terminal","vendor":"vks-terminal","id":"../../1.0.0/orgs"}]`, `null`, ``} {
		var changes []string
		c := answering(func(r *http.Request) (int, string) {
			if r.Method != http.MethodGet {
				changes = append(changes, r.Method+" "+r.URL.Path)
			}
			return 200, body
		})
		for _, remove := range []bool{true, false} {
			p := &plugin{tool: quiet(), o: &pluginOptions{vcfa: "https://portal.invalid", remove: remove, allOrgs: !remove}, client: c,
				zip: zipped(t, `{}`), manifest: map[string]any{"name": "VKS Terminal", "vendor": "vks-terminal", "version": "0.12.0"}}
			p.con.Yes = true
			if err := p.change(context.Background()); err == nil || len(changes) > 0 {
				t.Errorf("%s (remove %t): returned %v after %v, want an error and no change", body, remove, err, changes)
			}
		}
	}
}

// Which plugin is VKS Terminal's is fixed: a remove takes no zip, and an install refuses a zip
// that says it is another plugin, before it signs in.
func TestReviewLocalPluginIdentity(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vks-terminal-1.0.0.zip"), zipped(t, `{"name":"Other plugin","vendor":"other","version":"1.0.0"}`), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := parsePlugin([]string{"--vcfa", "https://portal.invalid", "--remove", "--files", dir, "--yes"})
	says(t, err, "takes no --files")
	opts, err := parsePlugin([]string{"--vcfa", "https://portal.invalid", "--all-orgs", "--files", dir, "--yes"})
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	c := answering(func(r *http.Request) (int, string) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		return 200, `[{"pluginName":"Other plugin","vendor":"other","id":"urn:vcloud:uiPlugin:other","version":"1.0.0"}]`
	})
	p := &plugin{tool: quiet(), o: opts, client: c}
	p.con.Yes = true
	says(t, p.load(context.Background()), "is not VKS Terminal's plugin")
	if len(calls) > 0 {
		t.Errorf("called %v for a zip that is another plugin", calls)
	}
	// A remove looks for VKS Terminal's own, and leaves a plugin of any other name.
	p = &plugin{tool: quiet(), o: &pluginOptions{vcfa: "https://portal.invalid", remove: true}, client: c}
	p.con.Yes = true
	if err := p.load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := p.change(context.Background()); err != nil {
		t.Errorf("a remove with only another plugin there: %v", err)
	}
	for _, call := range calls {
		if !strings.HasPrefix(call, "GET ") {
			t.Errorf("a remove changed something with only another plugin there: %s", call)
		}
	}
}

// The name the installer knows the plugin by is the one the plugin is built with.
func TestPluginIdentityIsTheManifests(t *testing.T) {
	text, err := os.ReadFile(filepath.Join("..", "..", "..", "portal", "public", "manifest.json"))
	if err != nil {
		t.Skip("the plugin's manifest is not here (the installer's folder alone is checked)")
	}
	var manifest struct{ Name, Vendor string }
	if err := json.Unmarshal(text, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Name != pluginName || manifest.Vendor != pluginVendor {
		t.Errorf("portal/public/manifest.json is the plugin %q of %q; the installer looks for %q of %q", manifest.Name, manifest.Vendor, pluginName, pluginVendor)
	}
}

// A plugin older than the one VCF Automation has is refused before anything is deleted.
func TestReviewPluginDowngrade(t *testing.T) {
	for _, c := range []struct {
		installed, new string
		refused        bool
	}{
		{"0.12.0", "0.11.0", true},
		{"0.12.0", "0.12.0-rc.1", true},
		{"1.0.0", "0.99.9", true},
		{"0.12.0", "0.12.0", false},
		{"0.12.0-rc.1", "0.12.0", false},
		{"0.11.0", "0.12.0", false},
		{"not a version", "0.12.0", false}, // one that has no order is replaced, as it always was
	} {
		var changes []string
		client := answering(func(r *http.Request) (int, string) {
			if r.Method == http.MethodGet {
				return 200, `[{"pluginName":"VKS Terminal","vendor":"vks-terminal","id":"urn:vcloud:uiPlugin:there","version":"` + c.installed + `"}]`
			}
			changes = append(changes, r.Method+" "+r.URL.Path)
			return 409, "{}"
		})
		manifest := `{"name":"VKS Terminal","vendor":"vks-terminal","version":"` + c.new + `"}`
		p := &plugin{tool: quiet(), o: &pluginOptions{vcfa: "https://portal.invalid", allOrgs: true}, client: client, zip: zipped(t, manifest),
			manifest: map[string]any{"name": "VKS Terminal", "vendor": "vks-terminal", "version": c.new}}
		p.con.Yes = true
		err := p.change(context.Background())
		if c.refused {
			says(t, err, "newer than this plugin's "+c.new)
			if len(changes) > 0 {
				t.Errorf("%s over %s: %v before it was refused", c.new, c.installed, changes)
			}
		} else if len(changes) == 0 || changes[0] != "DELETE /cloudapi/extensions/ui/urn:vcloud:uiPlugin:there" {
			t.Errorf("%s over %s: changes %v (returned %v), want the installed one replaced", c.new, c.installed, changes, err)
		}
	}
}

// Before the question, an install says which image the toolbox pods will run: it does not read the
// settings of the plugin it replaces, so nothing else would say that a custom image is left behind.
func TestPluginSaysTheToolboxImage(t *testing.T) {
	image := "registry.example.com/tools/toolbox@sha256:" + strings.Repeat("a", 64)
	for _, c := range []struct {
		name, installed, image, registry string
		want, wantNot                    []string
	}{
		{name: "a first install of the release's images", wantNot: []string{"Toolbox pods will run"}},
		{name: "a first install of a custom image", image: image,
			want:    []string{"Toolbox pods will run " + image + ", not this release's toolbox images"},
			wantNot: []string{"--registry", "pass it again"}},
		{name: "a custom image and a registry", image: image, registry: "mirror.example.com",
			want: []string{"Toolbox pods will run " + image, "--registry mirror.example.com does not change that image: it is pulled as given"}},
		{name: "an upgrade without the option", installed: "0.13.1",
			want:    []string{"Toolbox pods will run this release's toolbox images. If the plugin that is replaced was installed with --toolbox-image, pass it again to keep that image"},
			wantNot: []string{image}},
		{name: "an upgrade with it", installed: "0.13.1", image: image,
			want: []string{"Toolbox pods will run " + image}, wantNot: []string{"pass it again"}},
	} {
		var said bytes.Buffer
		var changes []string
		client := answering(func(r *http.Request) (int, string) {
			if r.Method == http.MethodGet {
				if c.installed == "" {
					return 200, `[]`
				}
				return 200, `[{"pluginName":"VKS Terminal","vendor":"vks-terminal","id":"urn:vcloud:uiPlugin:there","version":"` + c.installed + `"}]`
			}
			if len(changes) == 0 && len(c.want) > 0 && !strings.Contains(said.String(), c.want[0]) {
				t.Errorf("%s: the first change came before the image was said: %q", c.name, said.String())
			}
			changes = append(changes, r.Method+" "+r.URL.Path)
			return 409, "{}"
		})
		tool := quiet()
		tool.con = newConsole(&said)
		manifest := `{"name":"VKS Terminal","vendor":"vks-terminal","version":"0.14.0"}`
		p := &plugin{tool: tool, o: &pluginOptions{vcfa: "https://portal.invalid", allOrgs: true, toolboxImage: c.image, registry: c.registry},
			client: client, zip: zipped(t, manifest), manifest: map[string]any{"name": "VKS Terminal", "vendor": "vks-terminal", "version": "0.14.0"}}
		p.con.Yes = true
		_ = p.change(context.Background()) // it ends at the first change, which the stand-in refuses
		if len(changes) == 0 {
			t.Errorf("%s: nothing was changed, so the question was not reached: %q", c.name, said.String())
		}
		for _, want := range c.want {
			if !strings.Contains(said.String(), want) {
				t.Errorf("%s: said %q, which lacks %q", c.name, said.String(), want)
			}
		}
		for _, not := range c.wantNot {
			if strings.Contains(said.String(), not) {
				t.Errorf("%s: said %q, which has %q", c.name, said.String(), not)
			}
		}
	}
}
