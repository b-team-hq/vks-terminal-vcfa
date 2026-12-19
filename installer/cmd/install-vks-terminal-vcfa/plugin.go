// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/doc"
	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/release"
	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/trust"
)

// plugin installs the VKS Terminal portal plugin in VCF Automation and publishes it to
// organizations, as a provider administrator. It adds this environment's settings to the plugin
// first (assets/config.json: the CA, the address toolbox pods reach VCF Automation at, the private
// registry, if any, they pull their image from, and the image they run, if not this release's),
// and replaces an installed VKS Terminal.
//
// The provider API token is exchanged for a short-lived access token, which this ends when it
// ends, however it ends.
const pluginUsage = `usage: install-vks-terminal-vcfa plugin [options] [--org ORG ... | --all-orgs]
       install-vks-terminal-vcfa plugin [options] --remove
       install-vks-terminal-vcfa plugin [options] --status

  --vcfa URL            VCF Automation, e.g. https://vcfa.example.com (default: asked)
  --org ORG             publish the plugin to this organization (repeatable; default: asked)
  --all-orgs            publish it to every organization (not with --org)
  --ca FILE             the PEM CA that signs VCF Automation's certificate; toolbox pods trust it
                        too, so the file holds certificates only, and no private key (default:
                        the root CA VCF Automation sends, once you have checked its fingerprint)
  --pod-vcfa URL        VCF Automation's address for toolbox pods (default: the portal's)
  --registry REGISTRY   a private registry with a copy of this release (see docs/air-gap.md), such
                        as registry.example.com: toolbox pods pull ghcr.io/<owner>/<path> from
                        REGISTRY/<path> instead, by the same digest (default: ghcr.io)
  --toolbox-image IMAGE every toolbox pod runs IMAGE, an image of your own that keeps the toolbox
                        contract (vks-terminal-toolbox's docs/build-your-own.md), named by digest
                        as registry.example.com/path@sha256:..., and pulled as given, whatever
                        --registry says. Pass it on every install: one without it goes back to
                        this release's toolbox images (default: this release's)
  --resolve HOST:443:IP connect to IP for HOST, for a name this machine cannot resolve
  --files DIR           the plugin zip, vks-terminal-VERSION.zip, from DIR (default: this
                        release's, checked against its SHA256SUMS; not with --remove)
  --remove              delete the plugin, for every organization (no --org or --all-orgs), and
                        check that VCF Automation has none left
  --status              show the plugin VCF Automation has, and the organizations it is published
                        to, and change nothing (addon --status shows the add-on on the Supervisors)
  --yes                 answer yes to every question, except whether to trust a CA

The provider API token is VCFA_PROVIDER_TOKEN, or asked. A script that holds an access token for it
can set VCFA_ACCESS_TOKEN instead.
`

const (
	vcfaAPI     = "application/json;version=9.1.0"
	settingsZip = "assets/config.json" // this environment's settings, in the plugin

	// What the plugin is to VCF Automation: the name and the vendor in its manifest
	// (portal/public/manifest.json). --remove and --status look for these, and an install takes no
	// zip that names another: a file says what to install, never what to delete.
	pluginName   = "VKS Terminal"
	pluginVendor = "vks-terminal"
	// The provider's own organization, which a plugin for tenants is not published to.
	providerOrg = "System"
)

var (
	vcfaAddress = regexp.MustCompile(`^https://[A-Za-z0-9.-]+(:[0-9]+)?$`)
	orgName     = regexp.MustCompile(`^[A-Za-z0-9._:/@+-]+$`)
)

// pluginOptions is what plugin's command line asks for.
type pluginOptions struct {
	vcfa, ca, podVcfa, registry string
	toolboxImage                string // --toolbox-image: the image every toolbox pod runs
	files                       string // --files: the folder the plugin zip is in
	orgs, resolves              []string
	allOrgs, remove, status     bool
	yes                         bool

	// cas is the certificates that verify VCF Automation, and caText is them as toolbox pods get
	// them: from the file --ca names, or the root CA that was trusted.
	cas    []*x509.Certificate
	caText string
}

// parsePlugin reads plugin's command line. Its error is errHelp, errUsage, or what is wrong with it.
func parsePlugin(args []string) (*pluginOptions, error) {
	o := &pluginOptions{}
	for i := 0; i < len(args); i++ {
		var into *string
		switch name := args[i]; name {
		case "--vcfa":
			into = &o.vcfa
		case "--ca":
			into = &o.ca
		case "--pod-vcfa":
			into = &o.podVcfa
		case "--registry":
			into = &o.registry
		case "--toolbox-image":
			into = &o.toolboxImage
		case "--files":
			into = &o.files
		case "--org", "--resolve":
			v, err := value(args, &i)
			if err != nil {
				return nil, err
			}
			if name == "--org" {
				o.orgs = append(o.orgs, v)
			} else {
				o.resolves = append(o.resolves, v)
			}
		case "--all-orgs":
			o.allOrgs = true
		case "--remove":
			o.remove = true
		case "--status":
			o.status = true
		case "--yes":
			o.yes = true
		case "-h", "--help":
			return nil, errHelp
		default:
			if strings.HasPrefix(name, "-") {
				return nil, errUsage
			}
			return nil, fmt.Errorf("unexpected argument %s: the plugin zip is read from a folder, with --files DIR. Nothing changed.", name)
		}
		if into != nil {
			v, err := value(args, &i)
			if err != nil {
				return nil, err
			}
			*into = v
		}
	}
	o.podVcfa = strings.TrimSuffix(o.podVcfa, "/")
	o.registry = strings.TrimSuffix(o.registry, "/")
	// Where to publish is one choice, made before anything is asked or sent.
	if len(o.orgs) > 0 && o.allOrgs {
		return nil, errors.New("--org and --all-orgs cannot go together: pass the organizations, or --all-orgs. Nothing changed.")
	}
	if o.remove && (len(o.orgs) > 0 || o.allOrgs) {
		return nil, errors.New("--remove removes the plugin for every organization, and takes no --org or --all-orgs. Nothing changed.")
	}
	if o.remove && o.files != "" {
		return nil, errors.New("--remove removes VKS Terminal's plugin, which it finds by its name, and takes no --files. Nothing changed.")
	}
	if o.status && (o.remove || len(o.orgs) > 0 || o.allOrgs || o.files != "") {
		return nil, errors.New("--status shows the plugin VCF Automation has, and takes no --remove, --org, --all-orgs or --files")
	}
	if o.toolboxImage != "" && (o.remove || o.status) {
		return nil, errors.New("--toolbox-image is the image an installed plugin starts, and goes with an install: not with --remove or --status. Nothing changed.")
	}
	return o, nil
}

// plugin is one run of it.
type plugin struct {
	*tool
	o *pluginOptions

	// token is the provider API token, and bearer the access token: the caller's, or the one the
	// provider API token was exchanged for, which is then this run's own session, to end.
	token, bearer string
	ownSession    bool

	client *http.Client // verifies VCF Automation

	// The plugin: what its zip is called in a message, the zip, and its manifest.
	zipName  string
	zip      []byte
	manifest map[string]any

	orgIDs map[string]string // the organizations to publish to, as VCF Automation has them: each one's ID by its name

	unfinished left // what a run stopped now leaves undone
}

// run does what was asked.
func (p *plugin) run(ctx context.Context) error {
	p.con.Yes = p.o.yes
	if err := p.check(); err != nil {
		return err
	}
	if err := p.load(ctx); err != nil {
		return err
	}
	if err := p.trust(ctx); err != nil {
		return err
	}
	if err := p.login(ctx); err != nil {
		return err
	}
	if p.o.status {
		return p.status(ctx)
	}
	return p.change(ctx)
}

// end ends the session the provider API token was exchanged for, and says what a run that failed
// left undone.
func (p *plugin) end(failed bool) {
	if p.ownSession {
		ctx, cancel := context.WithTimeout(context.Background(), probeTime)
		defer cancel()
		call(ctx, p.client, http.MethodDelete, p.o.vcfa+"/cloudapi/1.0.0/sessions/current",
			map[string]string{"Accept": vcfaAPI, "Authorization": "Bearer " + p.bearer}, nil)
		p.ownSession = false
	}
	if left := p.unfinished.get(); failed && left != "" {
		fmt.Fprintf(p.stderr, "%s: %s: run this again\n", me, left)
	}
}

// check completes the options, asking for VCF Automation and the organizations if they were not
// given, and refuses what cannot work, before anything connects.
func (p *plugin) check() error {
	o := p.o
	for _, r := range o.resolves {
		if err := p.dialer.Resolve(r); err != nil {
			return err
		}
	}
	if o.vcfa == "" {
		var err error
		if o.vcfa, err = p.con.AskFor("VCF Automation's address (e.g. https://vcfa.example.com)", "pass --vcfa URL"); err != nil {
			return err
		}
	}
	o.vcfa = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, o.vcfa)
	o.vcfa = strings.TrimSuffix(o.vcfa, "/")
	if o.vcfa != "" && !strings.Contains(o.vcfa, "://") {
		o.vcfa = "https://" + o.vcfa // a bare host name means https
	}
	if !vcfaAddress.MatchString(o.vcfa) {
		return errors.New("VCF Automation's address must look like https://host[:port]")
	}
	if !o.remove && !o.status && len(o.orgs) == 0 && !o.allOrgs {
		answer, err := p.con.AskFor("Organizations to publish VKS Terminal to, separated by spaces or commas (Enter: every one)", "pass --org ORG or --all-orgs")
		if err != nil {
			return err
		}
		o.orgs = strings.FieldsFunc(answer, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
		o.allOrgs = len(o.orgs) == 0
	}
	for _, org := range o.orgs {
		if !orgName.MatchString(org) {
			return fmt.Errorf("unexpected characters in the organization name %s", org)
		}
	}
	if o.podVcfa != "" && !vcfaAddress.MatchString(o.podVcfa) {
		return errors.New("--pod-vcfa must look like https://host[:port]")
	}
	if o.ca != "" {
		// The file is read once. Toolbox pods get its certificates, written again from what was
		// read as one, and nothing else that is in the file: every user of the portal can read the
		// plugin. A file with a private key in it is refused, whatever else it has.
		text, _ := os.ReadFile(o.ca)
		if hasPrivateKey(text) {
			return fmt.Errorf("--ca %s has a private key in it: pass a file with the CA's certificate only. Nothing changed.", o.ca)
		}
		if o.cas = trust.Certificates(text); len(o.cas) == 0 {
			return fmt.Errorf("--ca %s is not a PEM certificate file", o.ca)
		}
		o.caText = pemText(o.cas)
	}
	if o.registry != "" && !registryName.MatchString(o.registry) {
		return errors.New("--registry must look like registry.example.com[:port][/path], in lower case")
	}
	if o.toolboxImage != "" && !imageByDigest.MatchString(o.toolboxImage) {
		// The page gives the pod of this image each user's session, so a tag, which whoever can
		// push to the registry can move, does not name it.
		return fmt.Errorf("--toolbox-image %s is not an image named by its digest: users' sessions go into pods of this image, "+
			"so pass it as registry.example.com[:port]/path@sha256:DIGEST, in lower case and without a tag. Nothing changed.", o.toolboxImage)
	}
	return nil
}

// hasPrivateKey is whether PEM text has a private key in it, of any kind.
func hasPrivateKey(text []byte) bool {
	for {
		var block *pem.Block
		if block, text = pem.Decode(text); block == nil {
			return false
		}
		if strings.Contains(block.Type, "PRIVATE KEY") {
			return true
		}
	}
}

// pemText is certificates as toolbox pods get them: PEM, one after the other, and the same text
// from every system.
func pemText(cas []*x509.Certificate) string {
	var text strings.Builder
	for _, ca := range cas {
		text.WriteString(trust.PEM(ca))
	}
	return strings.TrimRight(text.String(), "\n")
}

// --- The plugin: the zip in --files DIR, or this release's -------------------------------------------

// A release's plugin zip, by its name.
var pluginZip = regexp.MustCompile(`^vks-terminal-[0-9]+[.][0-9]+[.][0-9]+[0-9A-Za-z.+-]*[.]zip$`)

// zipIn is the name of the plugin zip in a folder: this release's if it is there, or the only one.
func zipIn(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("cannot read the folder %s", dir)
	}
	var zips []string
	for _, entry := range entries {
		if !entry.IsDir() && pluginZip.MatchString(entry.Name()) {
			zips = append(zips, entry.Name())
		}
	}
	own := "vks-terminal-" + version + ".zip"
	switch {
	case slices.Contains(zips, own):
		return own, nil
	case len(zips) == 1:
		return zips[0], nil
	case len(zips) == 0:
		return "", fmt.Errorf("%s has no plugin zip (vks-terminal-VERSION.zip)", dir)
	}
	return "", fmt.Errorf("%s has more than one plugin zip (%s): leave the one to install", dir, strings.Join(zips, ", "))
}

// load reads the plugin and its manifest. --remove and --status take no plugin: they go by VKS
// Terminal's name. An install takes VKS Terminal's plugin only, at a version that reads as one:
// what it replaces is found by VKS Terminal's name, whatever the zip says.
func (p *plugin) load(ctx context.Context) error {
	switch {
	case p.o.remove || p.o.status:
		p.manifest = map[string]any{"name": pluginName, "vendor": pluginVendor}
		return nil
	case p.o.files != "":
		name, err := zipIn(p.o.files)
		if err != nil {
			return err
		}
		p.zipName = name
		if p.zip, err = os.ReadFile(p.o.files + "/" + name); err != nil {
			return fmt.Errorf("cannot read %s/%s", p.o.files, name)
		}
	default:
		if version == "" {
			return errors.New("which release? Use the installer of a GitHub release, or pass --files DIR")
		}
		p.zipName = "vks-terminal-" + version + ".zip"
		var err error
		if p.zip, err = p.fetch(ctx, p.zipName); err != nil {
			return err
		}
	}
	text, found := inZip(p.zip, "manifest.json")
	if !found {
		return fmt.Errorf("%s is not a plugin zip (no manifest.json)", p.zipName)
	}
	value, _ := doc.Parse(text)
	manifest, _ := value.(map[string]any)
	for _, name := range []string{"name", "vendor", "version"} {
		if !truthy(manifest[name]) {
			return fmt.Errorf("%s has no plugin manifest", p.zipName)
		}
	}
	if manifest["name"] != any(pluginName) || manifest["vendor"] != any(pluginVendor) {
		return fmt.Errorf("%s is not %s's plugin: its manifest names another plugin. Nothing changed.", p.zipName, pluginName)
	}
	if v, _ := manifest["version"].(string); !release.Semver.MatchString(v) {
		return fmt.Errorf("%s has a version in its manifest that is not one (such as 1.2.3). Nothing changed.", p.zipName)
	}
	p.manifest = manifest
	return nil
}

// inZip is the file name in a zip; found is false if the zip has no such file, or is no zip.
func inZip(archive []byte, name string) (text []byte, found bool) {
	files, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, false
	}
	for _, file := range files.File {
		if file.Name != name {
			continue
		}
		reader, err := file.Open()
		if err != nil {
			return nil, false
		}
		defer reader.Close()
		text, err := io.ReadAll(io.LimitReader(reader, maxAnswer))
		return text, err == nil
	}
	return nil, false
}

// truthy is whether a JSON value is there: anything but null and false.
func truthy(value any) bool {
	return value != nil && value != false
}

// written is a JSON value as a message shows it: a string as it is, anything else as JSON.
func written(value any) string {
	if text, isText := value.(string); isText {
		return text
	}
	return string(compact(value))
}

// --- Trust: --ca, or the root CA VCF Automation sends --------------------------------------------------

// trust settles what verifies VCF Automation, and makes the client that does. Every call trusts
// that CA only, and toolbox pods trust it too. Without --ca, it is the root CA VCF Automation
// sends, once you have checked its fingerprint; or this machine's CAs, if VCF Automation sends no
// root CA and this machine trusts it: then it is taken for a public CA, which pods trust too.
func (p *plugin) trust(ctx context.Context) error {
	address := p.o.vcfa + "/"
	config, from := trust.System(), "the CA in "+p.o.ca
	if p.o.cas == nil {
		host := strings.TrimPrefix(p.o.vcfa, "https://")
		sent, err := p.sent(ctx, host)
		if err != nil {
			return err
		}
		if root := trust.Signer(sent, sent); root != nil {
			name, _, _ := strings.Cut(host, ":")
			if err := p.trustCA(root, "VCF Automation", name, "Trust this CA, here and in toolbox pods?"); err != nil {
				return err
			}
			p.o.cas, p.o.caText, from = []*x509.Certificate{root}, strings.TrimRight(trust.PEM(root), "\n"), "that CA"
		} else if p.verifies(ctx, address, config) {
			p.con.Info("This machine trusts VCF Automation's certificate, and VCF Automation sends no root CA: " +
				"taken for a public CA, which toolbox pods trust too (if it is not, pass it with --ca FILE)")
		} else {
			return errors.New("this machine does not trust VCF Automation's certificate, and VCF Automation sends no root CA: pass the CA with --ca FILE")
		}
	}
	if p.o.cas != nil {
		config = trust.Only(p.o.cas)
		if !p.verifies(ctx, address, config) {
			return fmt.Errorf("VCF Automation's certificate does not verify with %s", from)
		}
	}
	p.client = p.dialer.Client(config, callTime)
	return nil
}

// --- VCF Automation's API ----------------------------------------------------------------------------

// send is one call to the provider API, with body, if it is not nil, as JSON and the new line that
// ends it.
func (p *plugin) send(ctx context.Context, method, path string, body []byte) answer {
	header := map[string]string{"Accept": vcfaAPI, "Authorization": "Bearer " + p.bearer}
	if body != nil {
		header["Content-Type"] = "application/json"
		body = append(bytes.Clone(body), '\n')
	}
	return call(ctx, p.client, method, p.o.vcfa+path, header, body)
}

// api is a call to the provider API, and its reply: see reply.
func (p *plugin) api(ctx context.Context, method, path string, body []byte) ([]byte, int) {
	return p.reply(method+" "+path, p.send(ctx, method, path, body), false)
}

// login exchanges the provider API token for an access token, unless the caller gave one.
func (p *plugin) login(ctx context.Context) error {
	if p.bearer == "" {
		if p.token == "" {
			var err error
			if p.token, err = p.con.AskHidden("VCF Automation provider API token (hidden)", "set VCFA_PROVIDER_TOKEN"); err != nil {
				return err
			}
		}
		if p.token == "" {
			return errors.New("no API token")
		}
		p.con.Info("Signing in to VCF Automation %s with the provider API token", p.o.vcfa)
		form := "grant_type=refresh_token&refresh_token=" + escape(p.token)
		p.token = ""
		got := call(ctx, p.client, http.MethodPost, p.o.vcfa+"/oauth/provider/token",
			map[string]string{"Accept": "application/json", "Content-Type": "application/x-www-form-urlencoded"}, []byte(form))
		if got.Code != http.StatusOK {
			return fmt.Errorf("VCF Automation did not accept the provider API token (HTTP %03d)", got.Code)
		}
		value, _ := doc.Parse(got.Body)
		if access := doc.At(value, "access_token"); truthy(access) {
			p.bearer = written(access)
		}
		// Ended when this ends, however it ends. An access token from VCFA_ACCESS_TOKEN is the
		// caller's, and left as it is.
		p.ownSession = tokenOK(p.bearer)
	} else {
		p.con.Info("Using the access token in VCFA_ACCESS_TOKEN for VCF Automation %s", p.o.vcfa)
	}
	if !tokenOK(p.bearer) {
		return errors.New("no access token, or an unexpected one")
	}
	return nil
}

// --- What VCF Automation has of the plugin ---------------------------------------------------------------

// installed is one VKS Terminal plugin as VCF Automation has it.
type installed struct {
	id, version, status string
	enabled             bool

	// The organizations it is published to, by name and by ID; why VCF Automation did not say; or
	// unsaid, if it has no answer to the question at all.
	orgs, orgIDs []string
	orgsWhy      string
	unsaid       bool
}

// state is what VCF Automation says of the plugin, on one line.
func (i installed) state() string {
	state := i.status
	if state == "" {
		state = "no status"
	}
	if !i.enabled {
		state += ", disabled"
	}
	return state
}

// installedPlugins is the VKS Terminal plugins VCF Automation has, by the plugin's name and
// vendor: with the organizations each is published to, if withOrgs. What VCF Automation refuses
// for the list ends it, and is said, and so does a list in a form this cannot read: that is not a
// VCF Automation without the plugin. What it refuses for a plugin's organizations is that plugin's
// orgsWhy.
func (p *plugin) installedPlugins(ctx context.Context, withOrgs bool) ([]installed, error) {
	p.refusing("reading the plugins from VCF Automation")
	body, rc := p.api(ctx, http.MethodGet, "/cloudapi/extensions/ui", nil)
	if rc != 0 {
		return nil, errSaid
	}
	unreadable := errors.New("VCF Automation's list of plugins came in a form this installer cannot read, so whether it has the plugin is not known")
	value, _ := doc.Parse(body)
	list, isList := value.([]any)
	if !isList {
		return nil, unreadable
	}
	var all []installed
	for _, item := range list {
		if _, isObject := item.(map[string]any); !isObject {
			return nil, unreadable
		}
		if doc.At(item, "pluginName") != any(pluginName) || doc.At(item, "vendor") != any(pluginVendor) {
			continue
		}
		one := installed{id: doc.Text(doc.At(item, "id")), version: doc.Text(doc.At(item, "version")),
			status: doc.Text(doc.At(item, "plugin_status")), enabled: doc.At(item, "enabled") != any(false)}
		if !pluginID.MatchString(one.id) {
			return nil, unreadable
		}
		if withOrgs {
			got := p.send(ctx, http.MethodGet, "/cloudapi/extensions/ui/"+one.id+"/tenants", nil)
			switch {
			case got.ok():
				value, _ := doc.Parse(got.Body)
				refs, isList := value.([]any)
				if !isList {
					refs, isList = doc.At(value, "values").([]any)
				}
				one.orgs, one.orgIDs, one.orgsWhy = references(refs, isList)
			case got.Code == http.StatusNotFound || got.Code == http.StatusMethodNotAllowed || got.Code == http.StatusNotImplemented:
				one.unsaid = true
			case got.Code == 0:
				one.orgsWhy = string(got.Body)
			default:
				one.orgsWhy = strings.TrimSpace(fmt.Sprintf("HTTP %03d %s", got.Code, refusal(got.Body)))
			}
		}
		all = append(all, one)
	}
	return all, nil
}

// pluginID is a plugin's ID as it can go into a path.
var pluginID = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)

// references is the names and IDs of a list of organizations; why says so if it is not one in
// which each has both.
func references(refs []any, isList bool) (names, ids []string, why string) {
	const unreadable = "an answer in a form this installer cannot read"
	if !isList {
		return nil, nil, unreadable
	}
	for _, ref := range refs {
		name, id := doc.Text(doc.At(ref, "name")), doc.Text(doc.At(ref, "id"))
		if name == "" || id == "" {
			return nil, nil, unreadable
		}
		names, ids = append(names, name), append(ids, id)
	}
	return names, ids, ""
}

// organizations is every organization VCF Automation has but the provider's own, by name and by
// ID; why is why it did not say.
func (p *plugin) organizations(ctx context.Context) (names, ids []string, why string) {
	for page := 1; ; page++ {
		got := p.send(ctx, http.MethodGet, fmt.Sprintf("/cloudapi/1.0.0/orgs?page=%d&pageSize=128", page), nil)
		switch {
		case got.Code == 0:
			return nil, nil, string(got.Body)
		case !got.ok():
			return nil, nil, strings.TrimSpace(fmt.Sprintf("HTTP %03d %s", got.Code, refusal(got.Body)))
		}
		value, _ := doc.Parse(got.Body)
		refs, isList := doc.At(value, "values").([]any)
		some, their, why := references(refs, isList)
		if why != "" {
			return nil, nil, why
		}
		for i, name := range some {
			if name != providerOrg {
				names, ids = append(names, name), append(ids, their[i])
			}
		}
		pages, err := strconv.Atoi(doc.Text(doc.At(value, "pageCount")))
		if err != nil || pages < 1 || pages > 1000 {
			return nil, nil, "an answer in a form this installer cannot read"
		}
		if page >= pages {
			return names, ids, ""
		}
	}
}

// show says what VCF Automation has of the plugin.
func (p *plugin) show(to report, all []installed) {
	name := written(p.manifest["name"])
	if len(all) == 0 {
		to.Info("VCF Automation %s: %s is not installed", p.o.vcfa, name)
		return
	}
	to.Info("VCF Automation %s", p.o.vcfa)
	for _, one := range all {
		to.Note("%s %s (%s): %s", name, one.version, one.id, one.state())
		switch {
		case one.orgsWhy != "":
			to.Note("  Published to: could not be read: %s", one.orgsWhy)
		case one.unsaid:
			to.Note("  Published to: VCF Automation does not say which organizations")
		case len(one.orgs) == 0:
			to.Note("  Published to no organization")
		default:
			names, more := one.orgs, ""
			if len(names) > 20 {
				names, more = names[:20], fmt.Sprintf(", and %d more", len(one.orgs)-20)
			}
			to.Note("  Published to %s: %s%s", plural(len(one.orgs), "organization"), strings.Join(names, ", "), more)
		}
	}
	if len(all) > 1 {
		to.Note("More than one %s is registered: an install replaces them all with one", name)
	}
	to.Note("Not read: this environment's settings inside the plugin (the CA, the address and the registry for toolbox pods, and a --toolbox-image)")
}

// status shows what VCF Automation has of the plugin, on standard output, and changes nothing.
func (p *plugin) status(ctx context.Context) error {
	all, err := p.installedPlugins(ctx, true)
	if err != nil {
		return err
	}
	to := shown{p.stdout}
	p.show(to, all)
	to.Note("The add-on on the Supervisors is vCenter's: %s addon --status shows it", me)
	return nil
}

// checkInstall is the check an install ends with: what VCF Automation has now, held against what
// the install made: one plugin, this version, ready and enabled, published to the organizations
// asked for. It fails, with the plugin installed, if that is not so, or cannot be read.
func (p *plugin) checkInstall(ctx context.Context, id, version string) error {
	name := written(p.manifest["name"])
	p.con.Info("Checking what VCF Automation has now against what an install makes")
	all, err := p.installedPlugins(ctx, true)
	if err != nil {
		return fmt.Errorf("installed and published, but the check of what VCF Automation has did not finish. plugin --status runs it again.")
	}
	p.show(p.con, all)
	var differs []string
	differ := func(format string, args ...any) { differs = append(differs, fmt.Sprintf(format, args...)) }
	if len(all) != 1 {
		differ("VCF Automation has %d plugins named %s, not one", len(all), name)
	}
	found := false
	for _, one := range all {
		if one.id != id {
			continue
		}
		found = true
		if one.version != version {
			differ("the plugin is version %s, not %s", oneline(strings.Fields(one.version)), version)
		}
		if one.status != "ready" || !one.enabled {
			differ("the plugin is %s, not ready and enabled", one.state())
		}
		// Published to the organizations asked for, and to no other: what VCF Automation does not
		// say is not checked, and that is a difference too.
		switch {
		case one.orgsWhy != "":
			differ("the organizations it is published to could not be read, so they could not be checked: %s", one.orgsWhy)
		case one.unsaid:
			differ("VCF Automation does not say which organizations the plugin is published to, so that could not be checked")
		case p.o.allOrgs:
			every, ids, why := p.organizations(ctx)
			if why != "" {
				differ("VCF Automation's organizations could not be read, so that the plugin is published to every one could not be checked: %s", why)
			}
			for i, org := range every {
				if !slices.Contains(one.orgIDs, ids[i]) {
					differ("the plugin is not published to organization %s", org)
				}
			}
		default:
			// By ID, where this run has each organization's from VCF Automation; by name otherwise.
			byID := len(p.orgIDs) == len(p.o.orgs)
			var wanted []string
			for _, org := range p.o.orgs {
				wanted = append(wanted, p.orgIDs[org])
				if has := slices.Contains(one.orgs, org); (byID && !slices.Contains(one.orgIDs, p.orgIDs[org])) || (!byID && !has) {
					differ("the plugin is not published to organization %s", org)
				}
			}
			for i, org := range one.orgs {
				if asked := slices.Contains(p.o.orgs, org); (byID && !slices.Contains(wanted, one.orgIDs[i])) || (!byID && !asked) {
					differ("the plugin is also published to organization %s, which was not asked for", org)
				}
			}
		}
	}
	if !found {
		differ("the plugin this run registered, %s, is not there", id)
	}
	if len(differs) > 0 {
		p.con.Info("Installed, but not everything is as an install leaves it:")
		for _, line := range differs {
			p.con.Note("%s", line)
		}
		return errors.New("installed, but what VCF Automation has differs from what an install makes, or could not be checked (above): " +
			"plugin --status shows it all again")
	}
	p.con.Note("Everything an install makes is there, each found the way --remove finds it")
	return nil
}

// --- What changes, asked before anything does ----------------------------------------------------------

// change removes the installed plugin, and installs and publishes the new one, once the answer to
// what that changes is yes. What it removes is VKS Terminal's plugin, found by its name: and an
// install refuses, before it removes anything, to put an older version in the place of a newer one.
func (p *plugin) change(ctx context.Context) error {
	name := pluginName
	found, err := p.installedPlugins(ctx, false)
	if err != nil {
		if errors.Is(err, errSaid) {
			return err
		}
		return fmt.Errorf("%w. Nothing changed.", err)
	}
	var ids, versions []string
	for _, one := range found {
		ids, versions = append(ids, one.id), append(versions, one.version)
	}
	old := strings.Join(versions, ", ")
	ask := func(question string) error {
		if yes, err := p.con.Ask(question); err != nil {
			return err
		} else if !yes {
			return errChangedNothing
		}
		return nil
	}
	var refs []string
	var who, newVersion string
	if p.o.remove {
		if len(ids) == 0 {
			p.con.Info("%s is not installed", name)
			fmt.Fprintf(p.stdout, "Removed: nothing of %s is left in VCF Automation\n", name)
			return nil
		}
		if err := ask(fmt.Sprintf("Remove %s %s from VCF Automation %s, for every organization? The portal loses its %s page; users' toolboxes and the add-on stay.",
			name, old, p.o.vcfa, name)); err != nil {
			return err
		}
	} else {
		newVersion = written(p.manifest["version"])
		if !release.Semver.MatchString(newVersion) {
			return fmt.Errorf("the plugin's version, %s, is not one (such as 1.2.3). Nothing changed.", oneline(strings.Fields(newVersion)))
		}
		// An older plugin is never put in the place of a newer one: the newer one is removed first,
		// by whoever means to go back.
		for _, v := range versions {
			if release.Semver.MatchString(v) && older(newVersion, v) {
				return fmt.Errorf("VCF Automation has %s %s, newer than this plugin's %s (a pre-release, such as 1.2.0-rc.1, is older than 1.2.0). "+
					"Nothing changed: remove it first with plugin --remove to go back to an older version.", name, v, newVersion)
			}
		}
		p.orgIDs = map[string]string{}
		for _, org := range p.o.orgs {
			p.refusing("reading organization " + org + " from VCF Automation")
			body, rc := p.api(ctx, http.MethodGet, "/cloudapi/1.0.0/orgs?filter="+escape("name=="+org), nil)
			if rc != 0 {
				return errSaid
			}
			found, _ := doc.Parse(body)
			id := doc.At(found, "values", 0, "id")
			if !truthy(id) || written(id) == "" {
				return fmt.Errorf("VCF Automation has no organization %s. Nothing changed.", org)
			}
			refs = append(refs, fmt.Sprintf(`{"name":%s,"id":%s}`, compact(org), compact(written(id))))
			p.orgIDs[org] = written(id)
		}
		who = "every organization"
		if !p.o.allOrgs {
			who = strings.Join(p.o.orgs, " ") + " only"
		}
		question := fmt.Sprintf("Install %s %s in VCF Automation %s, published to %s?", name, newVersion, p.o.vcfa, who)
		if len(ids) > 0 {
			question = fmt.Sprintf("Replace %s %s in VCF Automation %s with %s, published to %s?", name, old, p.o.vcfa, newVersion, who)
		}
		// Which image the toolbox pods run is said before the question: the settings of the plugin
		// that is replaced are not read, so nothing else would say that an install without
		// --toolbox-image leaves a custom image behind.
		switch {
		case p.o.toolboxImage != "":
			p.con.Note("Toolbox pods will run %s, not this release's toolbox images: the toolbox contract it keeps is checked when a pod starts", p.o.toolboxImage)
			if p.o.registry != "" {
				p.con.Note("--registry %s does not change that image: it is pulled as given", p.o.registry)
			}
		case len(ids) > 0:
			p.con.Note("Toolbox pods will run this release's toolbox images. If the plugin that is replaced was installed with --toolbox-image, " +
				"pass it again to keep that image: this does not read the settings of the plugin it replaces")
		}
		if err := ask(question); err != nil {
			return err
		}
	}

	// This environment's settings go into the plugin, before anything changes.
	var prepared []byte
	if !p.o.remove {
		var err error
		if prepared, err = withSettings(p.zip, settings{p.o.podVcfa, p.o.caText, p.o.registry, p.o.toolboxImage}); err != nil {
			return errors.New("could not add the settings to the plugin zip. Nothing changed.")
		}
		manifest, _ := inZip(prepared, "manifest.json")
		added, found := inZip(prepared, settingsZip)
		if _, isJSON := doc.Parse(added); !found || !isJSON || !truthy(doc.At(first(doc.Parse(manifest)), "name")) {
			return errors.New("the plugin zip with the settings added does not read back. Nothing changed.")
		}
	}

	// Remove the installed plugin. A run that stops from here on has changed something: what it
	// leaves is said from the first removal on, not only once every copy is gone.
	for _, id := range ids {
		if p.o.remove {
			p.unfinished.set(name + " is not all removed from VCF Automation")
		} else {
			p.unfinished.set(name + " may not be installed now")
		}
		p.con.Info("Removing %s %s (%s) from VCF Automation", name, old, id)
		p.refusing("VCF Automation refused the removal")
		if _, rc := p.api(ctx, http.MethodDelete, "/cloudapi/extensions/ui/"+id, nil); rc != 0 {
			return errSaid
		}
	}
	if p.o.remove {
		// Everything again: what VCF Automation has now is what the remove leaves.
		left, err := p.installedPlugins(ctx, false)
		if err != nil {
			return fmt.Errorf("removed, but the check of what VCF Automation has left did not finish. plugin --status runs it again.")
		}
		p.unfinished.set("") // what is left is said here
		if len(left) > 0 {
			p.con.Info("Not everything is removed. Left:")
			for _, one := range left {
				p.con.Note("%s %s (%s): still registered", name, one.version, one.id)
			}
			return errors.New("could not remove everything: run --remove again")
		}
		fmt.Fprintf(p.stdout, "Removed: nothing of %s is left in VCF Automation\n", name)
		return nil
	}

	// Register, upload and publish the prepared plugin.
	p.unfinished.set(name + " is not installed now")
	p.con.Info("Registering %s %s in VCF Automation", name, newVersion)
	p.refusing("VCF Automation refused the registration")
	body, rc := p.api(ctx, http.MethodPost, "/cloudapi/extensions/ui", registration(p.manifest))
	if rc != 0 {
		return errSaid
	}
	registered, _ := doc.Parse(body)
	id := ""
	if value := doc.At(registered, "id"); truthy(value) {
		id = written(value)
	}
	if id == "" {
		return errors.New("VCF Automation returned no plugin ID")
	}
	p.con.Info("Uploading the plugin (%d bytes)", len(prepared))
	got := p.send(ctx, http.MethodPost, "/cloudapi/extensions/ui/"+id+"/plugin", fmt.Appendf(nil, `{"fileName":"plugin.zip","size":%d}`, len(prepared)))
	if _, rc := p.reply("VCF Automation refused the upload", got, false); rc != 0 {
		return errSaid
	}
	upload := uploadAddress(got.Header)
	if !strings.HasPrefix(upload, p.o.vcfa+"/") {
		// Only where it points is said: the rest of such an address can hold what lets one upload.
		where := "none"
		if at, err := url.Parse(upload); upload != "" && err == nil && at.Host != "" {
			where = at.Scheme + "://" + at.Host
		} else if upload != "" {
			where = "one that is not an address"
		}
		return fmt.Errorf("VCF Automation gave no upload address for the plugin, or one elsewhere: %s", where)
	}
	got = call(ctx, p.client, http.MethodPut, upload,
		map[string]string{"Authorization": "Bearer " + p.bearer, "Content-Type": "application/octet-stream"}, prepared)
	if _, rc := p.reply("VCF Automation refused the upload", got, false); rc != 0 {
		return errSaid
	}
	// VCF Automation unpacks the upload: the plugin is "unavailable" until then.
	p.con.Info("Waiting for VCF Automation to unpack the plugin")
	status := ""
	ready, _ := p.poll(ctx, 60, 2*time.Second, func() (bool, error) {
		p.refusing("reading the plugin from VCF Automation")
		body, _ := p.api(ctx, http.MethodGet, "/cloudapi/extensions/ui/"+id, nil)
		value, _ := doc.Parse(body)
		status = ""
		if s := doc.At(value, "plugin_status"); truthy(s) {
			status = written(s)
		}
		return status == "ready", nil
	})
	if !ready {
		if status == "" {
			status = "unknown"
		}
		return fmt.Errorf("VCF Automation did not accept the plugin (its status after 2 minutes: %s)", status)
	}
	p.con.Note("ready")
	p.unfinished.set(name + " is installed, and not published")
	p.con.Info("Publishing %s to %s", name, who)
	p.refusing("VCF Automation refused to publish the plugin")
	if p.o.allOrgs {
		_, rc = p.api(ctx, http.MethodPost, "/cloudapi/extensions/ui/"+id+"/tenants/publishAll", nil)
	} else {
		_, rc = p.api(ctx, http.MethodPost, "/cloudapi/extensions/ui/"+id+"/tenants/publish", []byte("["+strings.Join(refs, ",")+"]"))
	}
	if rc != 0 {
		return errSaid
	}
	p.unfinished.set("")
	if err := p.checkInstall(ctx, id, newVersion); err != nil {
		return err
	}
	fmt.Fprintf(p.stdout, "Installed %s %s (%s), published to %s. Users find it in the portal's navigation; a portal that was open needs a reload.\n",
		name, newVersion, id, who)
	return nil
}

// first is the first of two values.
func first(value any, _ bool) any { return value }

// registration is what registers a plugin with VCF Automation, from its manifest.
func registration(manifest map[string]any) []byte {
	link := manifest["link"]
	if !truthy(link) {
		link = ""
	}
	// Whether the manifest's scope names a scope: as one of a list, or in a text.
	scoped := func(scope string) bool {
		switch all := manifest["scope"].(type) {
		case []any:
			for _, one := range all {
				if one == any(scope) {
					return true
				}
			}
		case string:
			return strings.Contains(all, scope)
		}
		return false
	}
	return fmt.Appendf(nil, `{"pluginName":%s,"vendor":%s,"description":%s,"version":%s,"license":%s,"link":%s,"tenant_scoped":%t,"provider_scoped":%t,"enabled":true}`,
		compact(manifest["name"]), compact(manifest["vendor"]), compact(manifest["description"]), compact(manifest["version"]),
		compact(manifest["license"]), compact(link), scoped("tenant"), scoped("service-provider"))
}

var uploadRel = `rel="upload:default"`

// uploadAddress is the address an answer gives to upload the plugin to, in a Link header: the
// first address of the first such header that has rel="upload:default". It is empty if no header
// has one.
func uploadAddress(header http.Header) string {
	for _, link := range header.Values("Link") {
		link = strings.TrimLeft(link, " ")
		if !strings.HasPrefix(link, "<") {
			continue
		}
		address, rest, closed := strings.Cut(link[1:], ">")
		if closed && address != "" && strings.Contains(rest, uploadRel) {
			return address
		}
	}
	return ""
}

// --- This environment's settings, in the plugin ----------------------------------------------------------

// settings is what the page reads from assets/config.json: the address toolbox pods reach VCF
// Automation at, the CA that signs its certificate, the private registry pods pull their image
// from, and the image every toolbox pod runs in place of the release's. One that is empty is left
// out.
type settings struct {
	VcfaURL      string `json:"vcfaUrl,omitempty"`
	CA           string `json:"ca,omitempty"`
	Registry     string `json:"registry,omitempty"`
	ToolboxImage string `json:"toolboxImage,omitempty"`
}

// withSettings is the plugin zip with the settings in it, in place of any it had. Every other file
// is copied as it is, compressed as it was.
func withSettings(plugin []byte, s settings) ([]byte, error) {
	from, err := zip.NewReader(bytes.NewReader(plugin), int64(len(plugin)))
	if err != nil {
		return nil, err
	}
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(s); err != nil {
		return nil, err
	}
	var prepared bytes.Buffer
	to := zip.NewWriter(&prepared)
	for _, file := range from.File {
		if file.Name == settingsZip {
			continue
		}
		if err := to.Copy(file); err != nil {
			return nil, err
		}
	}
	// No time and no owner: the same plugin and settings make the same zip.
	added, err := to.CreateHeader(&zip.FileHeader{Name: settingsZip, Method: zip.Deflate})
	if err != nil {
		return nil, err
	}
	if _, err := added.Write(text.Bytes()); err != nil {
		return nil, err
	}
	if err := to.Close(); err != nil {
		return nil, err
	}
	return prepared.Bytes(), nil
}
