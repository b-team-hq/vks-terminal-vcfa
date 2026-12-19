// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/console"
	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/doc"
)

// The tests run with no terminal, wherever they are run from: nothing they do may wait for an
// answer. A proxy that this machine is set to use is not for them.
func TestMain(m *testing.M) {
	newConsole = func(out io.Writer) *console.Console {
		return console.NewWith(out, func() (console.Terminal, error) { return nil, errors.New("no terminal") })
	}
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		os.Unsetenv(name)
	}
	os.Exit(m.Run())
}

func TestRun(t *testing.T) {
	t.Setenv("VSPHERE_USER", "")
	for _, c := range []struct {
		args        string
		code        int
		out, errors string
	}{
		{"", 2, "", usage},
		{"--help", 0, usage, ""},
		{"-h", 0, usage, ""},
		{"status", 2, "", usage},
		{"--bogus", 2, "", usage},
		{"--version", 0, "install-vks-terminal-vcfa built from source, of no release\n", ""},
		{"--licenses", 1, "", "install-vks-terminal-vcfa: this build has no licences in it: see LICENSE and NOTICE in the source it was built from, and Go's own\n"},

		{"addon --help", 0, addonUsage, ""},
		{"addon --status -h --bogus", 0, addonUsage, ""},
		{"addon --bogus", 2, "", addonUsage},
		{"addon extra", 2, "", addonUsage},
		{"addon --vcenter", 1, "", "install-vks-terminal-vcfa: --vcenter needs a value\n"},
		{"addon --enable -", 1, "", "install-vks-terminal-vcfa: --enable needs a value\n"},
		{"addon --status --remove", 1, "", "install-vks-terminal-vcfa: one of --every-cluster, --per-namespace, --status, --remove\n"},
		{"addon --status --status --vcenter", 1, "", "install-vks-terminal-vcfa: --vcenter needs a value\n"},
		// What it cannot ask for, it says how to pass.
		{"addon --status", 1, "", "install-vks-terminal-vcfa: pass --vcenter HOST, or run this in a terminal\n"},
		{"addon --status --vcenter vc.example.com", 1, "", "install-vks-terminal-vcfa: pass --user USER, or run this in a terminal\n"},
		{"addon --status --vcenter https://vc.example.com/ui", 1, "", "install-vks-terminal-vcfa: vCenter's address must be a host name, e.g. vcenter.example.com\n"},
		{"addon --status --vcenter vc.example.com --resolve vc.example.com:443", 1, "",
			"install-vks-terminal-vcfa: --resolve takes HOST:PORT:IP, such as vcenter.example.com:443:192.0.2.10\n"},
		{"addon --status --vcenter vc.example.com --enable team-a", 1, "", "install-vks-terminal-vcfa: --enable goes with --per-namespace\n"},
		{"addon --status --vcenter vc.example.com --keep-service", 1, "", "install-vks-terminal-vcfa: --keep-service goes with --remove\n"},
		{"addon --vcenter vc.example.com --keep-service", 1, "", "install-vks-terminal-vcfa: --keep-service goes with --remove\n"},
		{"addon --vcenter vc.example.com --enable team-a", 1, "", "install-vks-terminal-vcfa: --enable goes with --per-namespace\n"},
		{"addon --per-namespace --vcenter vc.example.com --enable Team_A", 1, "", "install-vks-terminal-vcfa: not a vSphere Namespace name: Team_A\n"},
		{"addon --status --vcenter vc.example.com --registry Mirror.example.com", 1, "",
			"install-vks-terminal-vcfa: --registry must look like registry.example.com[:port][/path], in lower case\n"},
		{"addon --status --vcenter vc.example.com --user a:b", 1, "", "install-vks-terminal-vcfa: unexpected characters in the user name\n"},
		{"addon --status --vcenter vc.example.com --ca /nowhere/ca.pem", 1, "", "install-vks-terminal-vcfa: --ca /nowhere/ca.pem is not a PEM certificate file\n"},
		{"addon --status --vcenter vc.example.com --supervisor-ca /nowhere/ca.pem", 1, "",
			"install-vks-terminal-vcfa: --supervisor-ca /nowhere/ca.pem is not a PEM certificate file\n"},
		{"addon --status --vcenter vc.example.com --supervisor-address https://supervisor.example.com/", 1, "",
			"install-vks-terminal-vcfa: --supervisor-address takes the host name at which the Supervisor's API endpoint is reached, e.g. supervisor.example.com\n"},
		{"addon --status --supervisor-address", 1, "", "install-vks-terminal-vcfa: --supervisor-address needs a value\n"},
		// The default way says which it is, and a build of no release has no files of its own.
		{"addon --vcenter vc.example.com --user u", 1, "",
			"==> Installing VKS Terminal's add-on for every cluster (--per-namespace is the other way; --status and --remove do the rest; --help lists every option)\n" +
				"install-vks-terminal-vcfa: which release? Use the installer of a GitHub release, or pass --files DIR\n"},
		{"addon --per-namespace --vcenter vc.example.com --user u --files /nowhere/", 1, "", "install-vks-terminal-vcfa: cannot read /nowhere/addonrepository.yaml\n"},

		{"plugin --help", 0, pluginUsage, ""},
		{"plugin --bogus", 2, "", pluginUsage},
		{"plugin -", 2, "", pluginUsage},
		{"plugin --org", 1, "", "install-vks-terminal-vcfa: --org needs a value\n"},
		// The plugin zip is no argument: it is read from --files DIR.
		{"plugin vks-terminal-1.2.3.zip", 1, "",
			"install-vks-terminal-vcfa: unexpected argument vks-terminal-1.2.3.zip: the plugin zip is read from a folder, with --files DIR. Nothing changed.\n"},
		{"plugin --files", 1, "", "install-vks-terminal-vcfa: --files needs a value\n"},
		{"plugin --org acme --all-orgs", 1, "",
			"install-vks-terminal-vcfa: --org and --all-orgs cannot go together: pass the organizations, or --all-orgs. Nothing changed.\n"},
		{"plugin --remove --all-orgs", 1, "",
			"install-vks-terminal-vcfa: --remove removes the plugin for every organization, and takes no --org or --all-orgs. Nothing changed.\n"},
		{"plugin --remove", 1, "", "install-vks-terminal-vcfa: pass --vcfa URL, or run this in a terminal\n"},
		{"plugin --status", 1, "", "install-vks-terminal-vcfa: pass --vcfa URL, or run this in a terminal\n"},
		{"plugin --status --remove", 1, "",
			"install-vks-terminal-vcfa: --status shows the plugin VCF Automation has, and takes no --remove, --org, --all-orgs or --files\n"},
		{"plugin --status --all-orgs", 1, "",
			"install-vks-terminal-vcfa: --status shows the plugin VCF Automation has, and takes no --remove, --org, --all-orgs or --files\n"},
		{"plugin --status --files .", 1, "",
			"install-vks-terminal-vcfa: --status shows the plugin VCF Automation has, and takes no --remove, --org, --all-orgs or --files\n"},
		{"plugin --vcfa https://vcfa.example.com/provider --all-orgs", 1, "", "install-vks-terminal-vcfa: VCF Automation's address must look like https://host[:port]\n"},
		{"plugin --vcfa http://vcfa.example.com --all-orgs", 1, "", "install-vks-terminal-vcfa: VCF Automation's address must look like https://host[:port]\n"},
		{"plugin --vcfa vcfa.example.com", 1, "", "install-vks-terminal-vcfa: pass --org ORG or --all-orgs, or run this in a terminal\n"},
		{"plugin --vcfa vcfa.example.com --org ac,me", 1, "", "install-vks-terminal-vcfa: unexpected characters in the organization name ac,me\n"},
		{"plugin --vcfa vcfa.example.com --all-orgs --pod-vcfa vcfa.internal", 1, "", "install-vks-terminal-vcfa: --pod-vcfa must look like https://host[:port]\n"},
		{"plugin --vcfa vcfa.example.com --all-orgs --registry https://mirror.example.com", 1, "",
			"install-vks-terminal-vcfa: --registry must look like registry.example.com[:port][/path], in lower case\n"},
		{"plugin --vcfa vcfa.example.com --all-orgs", 1, "", "install-vks-terminal-vcfa: which release? Use the installer of a GitHub release, or pass --files DIR\n"},
		{"plugin --remove --toolbox-image registry.example.com/tools/toolbox@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 1, "",
			"install-vks-terminal-vcfa: --toolbox-image is the image an installed plugin starts, and goes with an install: not with --remove or --status. Nothing changed.\n"},
		{"plugin --status --toolbox-image registry.example.com/tools/toolbox@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 1, "",
			"install-vks-terminal-vcfa: --toolbox-image is the image an installed plugin starts, and goes with an install: not with --remove or --status. Nothing changed.\n"},
		{"plugin --toolbox-image", 1, "", "install-vks-terminal-vcfa: --toolbox-image needs a value\n"},
		// A toolbox image is named by its digest, and by nothing that can be moved.
		{"plugin --vcfa vcfa.example.com --all-orgs --toolbox-image registry.example.com/tools/toolbox:1.0", 1, "",
			"install-vks-terminal-vcfa: --toolbox-image registry.example.com/tools/toolbox:1.0 is not an image named by its digest: users' sessions go into pods of this image, " +
				"so pass it as registry.example.com[:port]/path@sha256:DIGEST, in lower case and without a tag. Nothing changed.\n"},
		{"plugin --vcfa vcfa.example.com --all-orgs --toolbox-image registry.example.com/tools/toolbox:1.0@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 1, "",
			"install-vks-terminal-vcfa: --toolbox-image registry.example.com/tools/toolbox:1.0@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa is not an image named by its digest: users' sessions go into pods of this image, " +
				"so pass it as registry.example.com[:port]/path@sha256:DIGEST, in lower case and without a tag. Nothing changed.\n"},
		// One that is named by its digest passes: the run goes on to what it installs.
		{"plugin --vcfa vcfa.example.com --all-orgs --toolbox-image registry.example.com:5443/tools/toolbox@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 1, "",
			"install-vks-terminal-vcfa: which release? Use the installer of a GitHub release, or pass --files DIR\n"},
		{"plugin --vcfa vcfa.example.com --all-orgs --files /nowhere", 1, "", "install-vks-terminal-vcfa: cannot read the folder /nowhere\n"},
	} {
		var out, errors bytes.Buffer
		code := run(strings.Fields(c.args), &out, &errors)
		if code != c.code || out.String() != c.out || errors.String() != c.errors {
			t.Errorf("%q: exit code %d, standard output %q, standard error %q; want %d, %q, %q", c.args, code, out.String(), errors.String(), c.code, c.out, c.errors)
		}
	}
}

// A secret in the environment is out of it as soon as a run begins, whatever the run then does.
func TestSecretsLeaveTheEnvironment(t *testing.T) {
	for _, c := range [][]string{{"addon", "VSPHERE_PASSWORD"}, {"plugin", "VCFA_PROVIDER_TOKEN"}, {"plugin", "VCFA_ACCESS_TOKEN"}} {
		t.Setenv(c[1], "made-up")
		run([]string{c[0], "--bogus"}, io.Discard, io.Discard)
		if value, set := os.LookupEnv(c[1]); set {
			t.Errorf("%s: %s is still in the environment (%q)", c[0], c[1], value)
		}
	}
}

// The cases were run through jq, as the bash installer that this one replaced compared versions,
// and jq gave the same answers.
func TestOlder(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"1.2.3", "1.2.4", true}, {"1.2.4", "1.2.3", false}, {"1.2.3", "1.2.3", false},
		{"1.9.0", "1.10.0", true}, {"0.12.0", "99.0.0", true}, {"1.2", "1.2.0", true},
		// A pre-release comes before its release, and after the release before.
		{"1.2.3-rc.1", "1.2.3", true}, {"1.2.3", "1.2.3-rc.1", false}, {"1.2.2", "1.2.3-rc.1", true}, {"0.12.0", "99.0.0-rc.1", true},
		// Pre-releases: numbers by their value and before words, words by their letters, fewer parts first.
		{"1.0.0-rc.2", "1.0.0-rc.10", true}, {"1.0.0-rc.10", "1.0.0-rc.2", false}, {"1.0.0-alpha", "1.0.0-beta", true},
		{"1.0.0-1", "1.0.0-alpha", true}, {"1.0.0-alpha", "1.0.0-1", false}, {"1.0.0-rc", "1.0.0-rc.1", true}, {"1.0.0-rc10", "1.0.0-rc2", true},
		{"1.0.0-x-y.1", "1.0.0-x-y.2", true},
		// Build metadata does not count.
		{"1.2.3+build.1", "1.2.3+build.2", false}, {"1.2.3+build.9", "1.2.4", true}, {"1.2.3-rc.1+b", "1.2.3", true},
		// What vCenter gives for a service with no version.
		{"0.12.0", "-", false}, {"-", "0.12.0", true},
	} {
		if got := older(c.a, c.b); got != c.want {
			t.Errorf("older(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// The cases were run through what the bash installer that this one replaced made of a reply
// (jq, or the reply's first 300 bytes without control characters), which gave the same answers.
func TestRefusal(t *testing.T) {
	long := strings.Repeat("é", 200)
	for _, c := range []struct{ body, want string }{
		{`{"messages":[{"default_message":"from vCenter"}],"message":"other"}`, "from vCenter"},
		{`{"message":"from a Supervisor","error":"x"}`, "from a Supervisor"},
		{`{"error_description":"Invalid refresh token","error":"invalid_grant"}`, "Invalid refresh token"},
		{`{"error_type":"UNAUTHENTICATED"}`, "UNAUTHENTICATED"},
		{`{"error":"invalid_grant"}`, "invalid_grant"},
		// An object that says none of those is shown as it came, so that what it does say is not lost.
		{`{"other":"field"}`, `{"other":"field"}`},
		{`{"value":{"messages":[{"default_message":"older API"}]}}`, `{"value":{"messages":[{"default_message":"older API"}]}}`},
		{`{}`, ""},
		{`{"error_type":null,"messages":[]}`, ""},
		{`null`, ""},
		{``, ""},
		{`"a string"`, `"a string"`},
		{`[1,2]`, `[1,2]`},
		{`5`, `5`},
		{`{"messages":"str"}`, `{"messages":"str"}`},
		{`{"messages":[]}`, ""},
		{`{"messages":[null],"message":"m"}`, "m"},
		{`{"messages":["x"]}`, `{"messages":["x"]}`},
		{`{"messages":{"a":1}}`, `{"messages":{"a":1}}`},
		{`{"messages":[{"default_message":false}],"message":"m"}`, "m"},
		{`{"messages":[{"default_message":null}],"error_type":"T"}`, "T"},
		{`{"messages":[{}],"error_description":"D"}`, "D"},
		{`{"message":false,"error":"e"}`, "e"},
		{`{"message":true}`, "true"},
		{`{"message":5}`, "5"},
		{`{"message":""}`, ""},
		{`{"message":"tab\there\u0007 and \u007f del"}`, "tabhere and  del"},
		{"not json\r\nat all", "not jsonat all"},
		{`<html><body>502 Bad Gateway</body></html>`, `<html><body>502 Bad Gateway</body></html>`},
		{`{"message":"` + long + `"}`, long[:300]},
	} {
		if got := refusal([]byte(c.body)); got != c.want {
			t.Errorf("refusal(%q) = %q, want %q", c.body, got, c.want)
		}
	}
}

func TestServiceMessages(t *testing.T) {
	for answer, want := range map[string]string{
		`{"config_status":"CONFIGURED"}`:               "",
		`{"config_status":"CONFIGURED","messages":[]}`: "",
		// As vCenter gives them.
		`{"messages":[{"severity":"ERROR","details":{"id":"a.b","default_message":"The package could not be reconciled.","args":[]}}]}`:      "The package could not be reconciled.",
		`{"messages":[{"severity":"WARNING","details":{"default_message":"one"}},{"severity":"ERROR","details":{"default_message":"two"}}]}`: "one; two",
		// Without the severity around them, and in a shape this does not know: nothing is lost.
		`{"messages":[{"default_message":"plain"}]}`:  "plain",
		`{"messages":[{"severity":"ERROR"},"words"]}`: `[{"severity":"ERROR"},"words"]`,
	} {
		value, ok := doc.Parse([]byte(answer))
		if got := serviceMessages(value); !ok || got != want {
			t.Errorf("serviceMessages of %s = %q, want %q", answer, got, want)
		}
	}
}

func TestLeft(t *testing.T) {
	var l left
	if got := l.get(); got != "" {
		t.Errorf("a run that has changed nothing leaves %q", got)
	}
	l.set("the add-on is not installed yet")
	if got := l.get(); got != "the add-on is not installed yet" {
		t.Errorf("left %q", got)
	}
	l.set("")
	if got := l.get(); got != "" {
		t.Errorf("once the run says it itself, it leaves %q", got)
	}
}

func TestReply(t *testing.T) {
	for _, c := range []struct {
		code      int
		body      string
		missingOK bool
		rc        int
		says      string
	}{
		{200, "body", false, 0, ""},
		{204, "", false, 0, ""},
		{404, `{"message":"gone"}`, false, 2, "install-vks-terminal-vcfa: GET /x: not found\n"},
		{404, `{"message":"gone"}`, true, 2, ""},
		{403, `{"message":"no"}`, true, 1, "install-vks-terminal-vcfa: GET /x: HTTP 403 no\n"},
		{500, "", false, 1, "install-vks-terminal-vcfa: GET /x: HTTP 500\n"},
		{0, "connection refused", false, 1, "install-vks-terminal-vcfa: GET /x: HTTP 000 connection refused\n"},
	} {
		var said bytes.Buffer
		body, rc := (&tool{stderr: &said}).reply("GET /x", answer{Code: c.code, Body: []byte(c.body)}, c.missingOK)
		if rc != c.rc || said.String() != c.says || (rc == 0 && string(body) != c.body) {
			t.Errorf("reply to %d %q: %d, %q, saying %q; want %d, saying %q", c.code, c.body, rc, body, said.String(), c.rc, c.says)
		}
	}
	// What the call is to the run, said once: it names the next call only.
	var said bytes.Buffer
	t1 := &tool{stderr: &said}
	t1.refusing("vCenter refused the install")
	t1.reply("POST /x", answer{Code: 400, Body: []byte(`{"message":"no"}`)}, false)
	t1.reply("GET /y", answer{Code: 403}, false)
	if want := "install-vks-terminal-vcfa: vCenter refused the install: HTTP 400 no\ninstall-vks-terminal-vcfa: GET /y: HTTP 403\n"; said.String() != want {
		t.Errorf("a refusal named for the run: %q, want %q", said.String(), want)
	}
	// A call that is answered uses the name up too.
	said.Reset()
	t1.refusing("reading the service from vCenter")
	t1.reply("GET /x", answer{Code: 200}, false)
	t1.reply("GET /y", answer{Code: 500}, false)
	if want := "install-vks-terminal-vcfa: GET /y: HTTP 500\n"; said.String() != want {
		t.Errorf("a name that an answered call used up: %q, want %q", said.String(), want)
	}
}

func TestEscape(t *testing.T) {
	for text, want := range map[string]string{
		"name==acme":    "name%3D%3Dacme",
		"AZaz09-._~":    "AZaz09-._~",
		"a b+c/d=e&f%":  "a%20b%2Bc%2Fd%3De%26f%25",
		"é":             "%C3%A9",
		"line\nbreak\t": "line%0Abreak%09",
	} {
		if got := escape(text); got != want {
			t.Errorf("escape(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestServicePackage(t *testing.T) {
	const metadata = "apiVersion: data.packaging.carvel.dev/v1alpha1\nkind: PackageMetadata\nmetadata:\n  name: other\nspec:\n  refName: not-this\n  version: 9.9.9\n---\n"
	for _, c := range []struct{ file, name, version string }{
		{metadata + "kind: Package\nspec:\n  refName: vks-terminal.example.com\n  version: 1.2.3\n", "vks-terminal.example.com", "1.2.3"},
		{"kind: Package\r\nspec:\r\n  refName: \"vks-terminal.example.com\"\r\n  version: '1.2.3-rc.1'\r\n", "vks-terminal.example.com", "1.2.3-rc.1"},
		// The first of each after the Package begins; one indented otherwise is not it.
		{"kind: Package\nspec:\n    refName: deeper\n  refName: first\n  refName: second\n  version: 1.0.0\n  version: 2.0.0\n", "first", "1.0.0"},
		{"kind: PackageMetadata\nspec:\n  refName: x\n  version: 1.0.0\n", "", ""},
		{"", "", ""},
	} {
		if name, version := servicePackage([]byte(c.file)); name != c.name || version != c.version {
			t.Errorf("servicePackage(%q) = %q, %q; want %q, %q", c.file, name, version, c.name, c.version)
		}
	}
}

func TestDocuments(t *testing.T) {
	const repository = "apiVersion: v1\nkind: AddonRepository\nmetadata:\n  name: one\n  namespace: public\n  labels:\n    name: not-this\nspec:\n  name: nor-this\n  namespace: nor-that"
	const install = "kind: AddonRepositoryInstall\nmetadata:\n  namespace: public\n  name: two"
	want := []document{{"AddonRepository", "one", "public", repository}, {"AddonRepositoryInstall", "two", "public", install}}
	for name, file := range map[string]string{
		"two documents":                       repository + "\n---\n" + install + "\n",
		"no new line at the end":              repository + "\n---\n" + install,
		"a separator first, and one last":     "---\n" + repository + "\n---\n" + install + "\n---\n",
		"empty lines at a document's end":     repository + "\n\n\n---\n" + install + "\n\n",
		"as Windows writes lines":             strings.ReplaceAll(repository+"\n---\n"+install+"\n", "\n", "\r\n"),
		"a document with nothing between ---": repository + "\n---\n---\n" + install + "\n",
	} {
		if got := documents([]byte(file)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: documents = %q, want %q", name, got, want)
		}
	}
	if got := documents(nil); got != nil {
		t.Errorf("documents of nothing = %q", got)
	}
	// What is not a line of --- alone does not part documents.
	if got := documents([]byte("kind: A\n--- \n ---\n----\nmetadata:\n  name: n\n")); len(got) != 1 || got[0].name != "n" {
		t.Errorf("documents = %q, want one", got)
	}
}

func TestRelocate(t *testing.T) {
	for text, want := range map[string]string{
		"imageURL: ghcr.io/b-team-hq/vks-terminal/catalog:stable": "imageURL: mirror.example.com:5443/vks/vks-terminal/catalog:stable",
		"a: ghcr.io/owner/x b: ghcr.io/other-owner/y/z":           "a: mirror.example.com:5443/vks/x b: mirror.example.com:5443/vks/y/z",
		"ghcrXio/owner/x ghcr.io//x ghcr.io/-owner/x":             "ghcrXio/owner/x ghcr.io//x ghcr.io/-owner/x",
	} {
		if got := string(ghcr.ReplaceAllLiteral([]byte(text), []byte("mirror.example.com:5443/vks/"))); got != want {
			t.Errorf("relocated %q = %q, want %q", text, got, want)
		}
	}
}

func TestZipIn(t *testing.T) {
	was := version
	defer func() { version = was }()
	version = "1.2.3"
	folder := func(names ...string) string {
		dir := t.TempDir()
		for _, name := range names {
			if err := os.WriteFile(dir+"/"+name, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	for _, c := range []struct {
		names []string
		want  string // the zip, or what the error says
	}{
		{[]string{"vks-terminal-1.2.3.zip", "supervisor-service.yaml"}, "vks-terminal-1.2.3.zip"},
		// One of another version is what the folder holds: it is the one to install.
		{[]string{"vks-terminal-1.0.0-rc.1.zip"}, "vks-terminal-1.0.0-rc.1.zip"},
		// Of several, this release's.
		{[]string{"vks-terminal-1.2.2.zip", "vks-terminal-1.2.3.zip"}, "vks-terminal-1.2.3.zip"},
		{[]string{"vks-terminal-1.2.2.zip", "vks-terminal-1.2.4.zip"}, "has more than one plugin zip (vks-terminal-1.2.2.zip, vks-terminal-1.2.4.zip): leave the one to install"},
		// What is not a release's plugin zip is not taken for one.
		{[]string{"vks-terminal-auth_1.2.3_linux_amd64.tar.gz", "plugin.zip", "vks-terminal-.zip"}, "has no plugin zip (vks-terminal-VERSION.zip)"},
		{nil, "has no plugin zip (vks-terminal-VERSION.zip)"},
	} {
		dir := folder(c.names...)
		got, err := zipIn(dir)
		if err != nil {
			got = strings.TrimPrefix(err.Error(), dir+" ")
		}
		if got != c.want {
			t.Errorf("zipIn of %v: %q, want %q", c.names, got, c.want)
		}
	}
	if _, err := zipIn("/nowhere"); err == nil || err.Error() != "cannot read the folder /nowhere" {
		t.Errorf("zipIn of a folder that is not there: %v", err)
	}
}

func TestUploadAddress(t *testing.T) {
	const upload = `<https://vcfa.example.com/transfer/1/plugin.zip>;rel="upload:default";type="application/octet-stream"`
	for _, c := range []struct {
		links []string
		want  string
	}{
		{[]string{upload}, "https://vcfa.example.com/transfer/1/plugin.zip"},
		{[]string{`<https://vcfa.example.com/other>;rel="up"`, "  " + upload}, "https://vcfa.example.com/transfer/1/plugin.zip"},
		// The first address of a header that has the upload among several is the one taken.
		{[]string{`<https://vcfa.example.com/first>;rel="up", ` + upload}, "https://vcfa.example.com/first"},
		{[]string{`<https://vcfa.example.com/other>;rel="upload:other"`}, ""},
		{[]string{`<>;rel="upload:default"`, `https://vcfa.example.com/x;rel="upload:default"`}, ""},
		{nil, ""},
	} {
		header := http.Header{}
		for _, link := range c.links {
			header.Add("Link", link)
		}
		if got := uploadAddress(header); got != c.want {
			t.Errorf("uploadAddress(%q) = %q, want %q", c.links, got, c.want)
		}
	}
}

func TestRegistration(t *testing.T) {
	for _, c := range []struct {
		manifest map[string]any
		want     string
	}{
		{map[string]any{"name": "VKS Terminal", "vendor": "vks-terminal", "description": `A "terminal" <for> VKS & more`, "version": "1.2.3",
			"license": "Apache-2.0", "link": "https://example.com", "scope": []any{"tenant", "service-provider"}, "urn": "left out"},
			`{"pluginName":"VKS Terminal","vendor":"vks-terminal","description":"A \"terminal\" <for> VKS & more","version":"1.2.3",` +
				`"license":"Apache-2.0","link":"https://example.com","tenant_scoped":true,"provider_scoped":true,"enabled":true}`},
		// What a manifest lacks is null, but its link, which is empty; and a scope can be a text.
		{map[string]any{"name": "n", "vendor": "v", "version": "1", "scope": "tenant"},
			`{"pluginName":"n","vendor":"v","description":null,"version":"1","license":null,"link":"","tenant_scoped":true,"provider_scoped":false,"enabled":true}`},
		{map[string]any{"name": "n", "vendor": "v", "version": "1", "link": false, "scope": []any{"service-provider"}},
			`{"pluginName":"n","vendor":"v","description":null,"version":"1","license":null,"link":"","tenant_scoped":false,"provider_scoped":true,"enabled":true}`},
	} {
		if got := string(registration(c.manifest)); got != c.want {
			t.Errorf("registration:\n got %s\nwant %s", got, c.want)
		}
	}
}

func TestWithSettings(t *testing.T) {
	var plugin bytes.Buffer
	w := zip.NewWriter(&plugin)
	for name, text := range map[string]string{"manifest.json": `{"name":"VKS Terminal"}`, "bundle.js": strings.Repeat("// the page\n", 100),
		"assets/config.json": `{"ca":"an older one"}`, "assets/logo.svg": "<svg/>"} {
		file, _ := w.Create(name)
		io.WriteString(file, text)
	}
	w.Close()
	for _, c := range []struct {
		s    settings
		want string
	}{
		{settings{}, "{}\n"},
		{settings{CA: "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----"}, "{\n  \"ca\": \"-----BEGIN CERTIFICATE-----\\nAAAA\\n-----END CERTIFICATE-----\"\n}\n"},
		{settings{VcfaURL: "https://vcfa.internal.example.com", CA: "CA", Registry: "mirror.example.com:5443/vks"},
			"{\n  \"vcfaUrl\": \"https://vcfa.internal.example.com\",\n  \"ca\": \"CA\",\n  \"registry\": \"mirror.example.com:5443/vks\"\n}\n"},
		{settings{CA: "CA", ToolboxImage: "registry.example.com/tools/toolbox@sha256:" + strings.Repeat("a", 64)},
			"{\n  \"ca\": \"CA\",\n  \"toolboxImage\": \"registry.example.com/tools/toolbox@sha256:" + strings.Repeat("a", 64) + "\"\n}\n"},
	} {
		prepared, err := withSettings(plugin.Bytes(), c.s)
		if err != nil {
			t.Fatal(err)
		}
		again, _ := withSettings(plugin.Bytes(), c.s)
		if !bytes.Equal(prepared, again) {
			t.Error("the same plugin and settings gave another zip")
		}
		files, err := zip.NewReader(bytes.NewReader(prepared), int64(len(prepared)))
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, file := range files.File {
			if _, twice := got[file.Name]; twice {
				t.Errorf("%s is in the zip twice", file.Name)
			}
			reader, _ := file.Open()
			text, _ := io.ReadAll(reader)
			got[file.Name] = string(text)
		}
		want := map[string]string{"manifest.json": `{"name":"VKS Terminal"}`, "bundle.js": strings.Repeat("// the page\n", 100),
			"assets/config.json": c.want, "assets/logo.svg": "<svg/>"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the zip has %q, want %q", got, want)
		}
	}
	if _, err := withSettings([]byte("not a zip"), settings{}); err == nil {
		t.Error("what is no zip got settings")
	}
	if text, found := inZip([]byte("not a zip"), "manifest.json"); found {
		t.Errorf("what is no zip has a manifest: %q", text)
	}
}
