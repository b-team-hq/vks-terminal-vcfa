// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/doc"
	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/trust"
)

// addon puts VKS Terminal's add-on on a Supervisor, as a vSphere administrator, one of two ways. A
// Supervisor has one or the other, never both:
//
//	--every-cluster  (the default) the VKS Terminal Supervisor Service, which turns the add-on on
//	                 for every VKS cluster, except one labelled vks-terminal=disabled
//	--per-namespace  the add-on's registration only; each vSphere Namespace then turns it on for
//	                 its clusters labelled vks-terminal=enabled, with an AddonInstall (--enable)
//
// It reads the Supervisor first, and changes nothing if the Supervisor has the other way.
const addonUsage = `usage: install-vks-terminal-vcfa addon [options] [--every-cluster]
       install-vks-terminal-vcfa addon [options] --per-namespace [--enable NAMESPACE]...
       install-vks-terminal-vcfa addon [options] --status | --remove [--keep-service]

  --every-cluster       the VKS Terminal Supervisor Service: the add-on on every VKS cluster,
                        except one labelled vks-terminal=disabled (the default)
  --per-namespace       the add-on's registration only: vSphere Namespaces turn it on
  --enable NAMESPACE    with --per-namespace, turn it on in this vSphere Namespace, for its
                        clusters labelled vks-terminal=enabled (repeatable)
  --status              show which way each Supervisor has, and everything the add-on has there:
                        its registration, each cluster's add-on, users' toolboxes
  --remove              remove whichever way the Supervisor has, delete every user's toolbox
                        with the files in it, and check that nothing of the add-on is left
  --keep-service        with --remove, keep the Supervisor Service and its versions in vCenter

  --vcenter HOST        vCenter, e.g. vcenter.example.com (default: asked)
  --user USER           vSphere user (default: VSPHERE_USER, or asked); the password is
                        VSPHERE_PASSWORD, or asked
  --supervisor NAME     the Supervisor, by its name or its ID, if vCenter has more than one
                        (default: asked; --remove takes the one that has the add-on). An install
                        or a remove is for one Supervisor; --status shows every one
  --ca FILE             the PEM CA that signs vCenter's certificate (default: this machine's CAs,
                        or vCenter's own root CA once you have checked its fingerprint)
  --supervisor-address NAME
                        the name at which to reach the Supervisor's API endpoint, where its
                        certificate is for a DNS name alone, as one from a public CA is (default:
                        the endpoint's address as vCenter has it). It is one Supervisor's: where
                        vCenter has more than one, pass --supervisor too
  --supervisor-ca FILE  the PEM CA that signs the certificate of the Supervisor's API endpoint,
                        which is then verified by it alone (default: --ca or this machine's CAs,
                        or else the CA in vCenter's CA list that signs it)
  --resolve HOST:443:IP connect to IP for HOST, for a name this machine cannot resolve
  --files DIR           supervisor-service.yaml or addonrepository.yaml from DIR (default: this
                        release's, checked against its SHA256SUMS)
  --registry REGISTRY   a private registry with a copy of this release (see docs/air-gap.md), such
                        as registry.example.com: the Supervisor and the clusters fetch the add-on
                        catalog from REGISTRY/<path> instead of ghcr.io/<owner>/<path>
  --yes                 answer yes to every question, except whether to trust a CA
`

const (
	management = "/api/vcenter/namespace-management"
	addons     = "/apis/addons.kubernetes.vmware.com/v1alpha1"
	public     = "vmware-system-vks-public"
)

var (
	hostName      = regexp.MustCompile(`^[A-Za-z0-9.-]+(:[0-9]+)?$`)
	dnsName       = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	namespaceName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	ghcr          = regexp.MustCompile(`ghcr[.]io/[a-z0-9]([-a-z0-9]*[a-z0-9])?/`)
)

// addonOptions is what addon's command line asks for.
type addonOptions struct {
	mode string // every-cluster, per-namespace, status or remove

	vcenter, supervisor, user string
	ca, files, registry       string
	resolves, enables         []string
	yes, keepService          bool

	// Where the Supervisor's API endpoint is reached, if not where vCenter says, and the file of
	// the CAs that verify it there, if they are its own.
	supervisorAddress, supervisorCA string

	// cas is the certificates in the file --ca names, and supervisorCAs those in --supervisor-ca's.
	cas, supervisorCAs []*x509.Certificate
}

// parseAddon reads addon's command line. Its error is errHelp, errUsage, or what is wrong with it.
func parseAddon(args []string) (*addonOptions, error) {
	o := &addonOptions{user: os.Getenv("VSPHERE_USER")}
	for i := 0; i < len(args); i++ {
		var into *string
		switch name := args[i]; name {
		case "--vcenter":
			into = &o.vcenter
		case "--supervisor":
			into = &o.supervisor
		case "--supervisor-address":
			into = &o.supervisorAddress
		case "--supervisor-ca":
			into = &o.supervisorCA
		case "--user":
			into = &o.user
		case "--ca":
			into = &o.ca
		case "--files":
			into = &o.files
		case "--registry":
			into = &o.registry
		case "--resolve", "--enable":
			v, err := value(args, &i)
			if err != nil {
				return nil, err
			}
			if name == "--resolve" {
				o.resolves = append(o.resolves, v)
			} else {
				o.enables = append(o.enables, v)
			}
		case "--every-cluster", "--per-namespace", "--status", "--remove":
			if mode := strings.TrimPrefix(name, "--"); o.mode == "" || o.mode == mode {
				o.mode = mode
			} else {
				return nil, errors.New("one of --every-cluster, --per-namespace, --status, --remove")
			}
		case "--keep-service":
			o.keepService = true
		case "--yes":
			o.yes = true
		case "-h", "--help":
			return nil, errHelp
		default:
			return nil, errUsage
		}
		if into != nil {
			v, err := value(args, &i)
			if err != nil {
				return nil, err
			}
			*into = v
		}
	}
	if o.keepService && o.mode != "remove" {
		return nil, errors.New("--keep-service goes with --remove")
	}
	o.files = strings.TrimSuffix(o.files, "/")
	o.registry = strings.TrimSuffix(o.registry, "/")
	return o, nil
}

// addon is one run of it.
type addon struct {
	*tool
	o        *addonOptions
	password string

	// The file to install, by its name: supervisor-service.yaml or addonrepository.yaml.
	fileName string
	file     []byte

	// vCenter: what verifies it, the client that does, and the session in it.
	vcTrust *tls.Config
	vc      *http.Client
	session string

	// The Supervisor at hand: its address, the client that verifies it, the session in it, and
	// what it has of either way.
	sv       string
	svc      *http.Client
	token    string
	service  *service // the Supervisor Service (every cluster); nil if it has none
	regs     []string // the add-on's AddonRepositories in vmware-system-vks-public (per vSphere Namespace)
	aris     []string // their AddonRepositoryInstalls
	installs []string // the add-on's AddonInstalls outside the service's own namespace, as NAMESPACE/NAME
	// The add-on's registration wherever it is, the service's own included, as the Supervisor gave
	// it: the inventory is made of these.
	found struct{ repos, aris, installs []any }
	// What offers or names the add-on and is not its registration: shared catalogs with their
	// installs, and AddonInstalls for an add-on of its name elsewhere. Shown, and never deleted.
	shared, apart []string
	// Which object each of regs, aris and installs is, by its path: a delete is of that one.
	uids map[string]string

	named      map[string]bool // the Supervisors this run has said it reached, by ID
	unfinished left            // what a run that stops now leaves, once it has changed something
}

// supervisor is a Supervisor of vCenter's.
type supervisor struct{ id, name string }

// service is VKS Terminal's Supervisor Service on a Supervisor: its name, its version there and its
// state. What vCenter does not say is "-".
type service struct{ name, version, status string }

func (s *service) String() string { return s.name + " " + s.version + " " + s.status }

// run does what was asked.
func (a *addon) run(ctx context.Context) error {
	a.con.Yes = a.o.yes
	if err := a.check(); err != nil {
		return err
	}
	if err := a.load(ctx); err != nil {
		return err
	}
	if err := a.trustVCenter(ctx); err != nil {
		return err
	}
	if err := a.login(ctx); err != nil {
		return err
	}
	chosen, err := a.supervisors(ctx)
	if err != nil {
		return err
	}
	if a.o.supervisorAddress != "" && len(chosen) > 1 {
		return fmt.Errorf("--supervisor-address is one Supervisor's address, and vCenter has %d: pass --supervisor NAME", len(chosen))
	}
	if a.o.mode == "remove" && len(chosen) > 1 {
		if chosen, err = a.withAddon(ctx, chosen); err != nil {
			return err
		}
	}
	if a.o.mode != "status" && len(chosen) != 1 {
		return fmt.Errorf("%d Supervisors chosen, and a run that changes something is for one: pass --supervisor NAME", len(chosen))
	}
	// Each Supervisor in turn: the one chosen, or every one for --status.
	for i, s := range chosen {
		if err := a.connect(ctx, s); err != nil {
			return err
		}
		if err := a.look(ctx, s); err != nil {
			return err
		}
		switch a.o.mode {
		case "status":
			// The report is what was asked for: it goes to standard output.
			inv, to := a.read(ctx), shown{a.stdout}
			if i == 0 {
				showCatalog(to, inv)
			}
			a.show(to, s, inv)
			if i == len(chosen)-1 {
				to.Note("The portal plugin is VCF Automation's: %s plugin --status shows it", me)
			}
		case "every-cluster":
			err = a.everyCluster(ctx, s)
		case "per-namespace":
			err = a.perNamespace(ctx, s)
		case "remove":
			err = a.remove(ctx, s)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// end ends the vCenter session, if the run has one, and says what a run that failed after its
// first change leaves.
func (a *addon) end(failed bool) {
	if a.session != "" {
		ctx, cancel := context.WithTimeout(context.Background(), probeTime)
		defer cancel()
		call(ctx, a.vc, http.MethodDelete, "https://"+a.o.vcenter+"/api/session", map[string]string{"vmware-api-session-id": a.session}, nil)
		a.session = ""
	}
	if left := a.unfinished.get(); failed && left != "" {
		fmt.Fprintf(a.stderr, "%s: %s: run this again\n", me, left)
	}
}

// check completes the options, asking for vCenter and the user if they were not given, and
// refuses what cannot work, before anything connects.
func (a *addon) check() error {
	o := a.o
	for _, r := range o.resolves {
		if err := a.dialer.Resolve(r); err != nil {
			return err
		}
	}
	if o.vcenter == "" {
		var err error
		if o.vcenter, err = a.con.AskFor("vCenter's address (e.g. vcenter.example.com)", "pass --vcenter HOST"); err != nil {
			return err
		}
	}
	o.vcenter = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, o.vcenter)
	o.vcenter = strings.TrimSuffix(strings.TrimPrefix(o.vcenter, "https://"), "/")
	if !hostName.MatchString(o.vcenter) {
		return errors.New("vCenter's address must be a host name, e.g. vcenter.example.com")
	}
	if o.mode == "" {
		o.mode = "every-cluster"
		if len(o.enables) == 0 {
			a.con.Info("Installing %s for every cluster (--per-namespace is the other way; --status and --remove do the rest; --help lists every option)", product)
		}
	}
	if len(o.enables) > 0 && o.mode != "per-namespace" {
		return errors.New("--enable goes with --per-namespace")
	}
	for _, ns := range o.enables {
		if !namespaceName.MatchString(ns) {
			return fmt.Errorf("not a vSphere Namespace name: %s", ns)
		}
	}
	if o.ca != "" {
		var err error
		if o.cas, err = certificates("--ca", o.ca); err != nil {
			return err
		}
	}
	if o.supervisorAddress != "" && !hostName.MatchString(o.supervisorAddress) {
		return errors.New("--supervisor-address takes the host name at which the Supervisor's API endpoint is reached, e.g. supervisor.example.com")
	}
	if o.supervisorCA != "" {
		var err error
		if o.supervisorCAs, err = certificates("--supervisor-ca", o.supervisorCA); err != nil {
			return err
		}
	}
	if o.registry != "" && !registryName.MatchString(o.registry) {
		return errors.New("--registry must look like registry.example.com[:port][/path], in lower case")
	}
	if o.user == "" {
		var err error
		if o.user, err = a.con.AskFor("vSphere user (e.g. administrator@vsphere.local)", "pass --user USER"); err != nil {
			return err
		}
	}
	if o.user == "" || strings.ContainsFunc(o.user, func(r rune) bool { return r == ':' || unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return errors.New("unexpected characters in the user name")
	}
	return nil
}

// load reads the file to install: from --files DIR, or this release's. With --registry, the
// catalog's address in it becomes the one on the private registry: the same path, without ghcr.io
// and its owner. Its tag (stable) is the one the air-gap steps push the catalog to.
func (a *addon) load(ctx context.Context) error {
	switch a.o.mode {
	case "every-cluster":
		a.fileName = "supervisor-service.yaml"
	case "per-namespace":
		a.fileName = "addonrepository.yaml"
	default:
		return nil
	}
	var err error
	if a.o.files != "" {
		if a.file, err = os.ReadFile(a.o.files + "/" + a.fileName); err != nil {
			return fmt.Errorf("cannot read %s/%s", a.o.files, a.fileName)
		}
	} else {
		if version == "" {
			return errors.New("which release? Use the installer of a GitHub release, or pass --files DIR")
		}
		if a.file, err = a.fetch(ctx, a.fileName); err != nil {
			return err
		}
	}
	if registry := a.o.registry; registry != "" {
		a.file = ghcr.ReplaceAllLiteral(a.file, []byte(registry+"/"))
		if !bytes.Contains(a.file, []byte(registry+"/vks-terminal/catalog:")) {
			return fmt.Errorf("%s names no add-on catalog to fetch from %s", a.fileName, registry)
		}
		a.con.Info("The add-on catalog: %s/vks-terminal/catalog", registry)
	}
	return nil
}

// --- Trust: --ca, this machine's CAs, or the root CA in vCenter's own CA list ----------------------

// trustVCenter settles what verifies vCenter's certificate, and makes the client that does.
func (a *addon) trustVCenter(ctx context.Context) error {
	address := "https://" + a.o.vcenter + "/"
	config, from := trust.System(), ""
	switch {
	case a.o.cas != nil:
		config, from = trust.Only(a.o.cas), "the CA in "+a.o.ca
	case !a.verifies(ctx, address, config):
		sent, err := a.sent(ctx, a.o.vcenter)
		if err != nil {
			return err
		}
		// Not verified: the question below is the check.
		list, err := a.caList(ctx, &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true})
		if err != nil {
			return err
		}
		root := trust.Signer(sent, list)
		if root == nil {
			return errors.New("this machine does not trust vCenter's certificate, and no CA in vCenter's CA list signs it: pass the CA with --ca FILE")
		}
		host, _, _ := strings.Cut(a.o.vcenter, ":")
		if err := a.trustCA(root, "vCenter", host, "Trust this CA for vCenter and the Supervisor?"); err != nil {
			return err
		}
		a.o.cas = []*x509.Certificate{root}
		config, from = trust.Only(a.o.cas), "that CA"
	}
	if from != "" && !a.verifies(ctx, address, config) {
		return fmt.Errorf("vCenter's certificate does not verify with %s", from)
	}
	a.vcTrust, a.vc = config, a.dialer.Client(config, callTime)
	return nil
}

// caList is the CA certificates in vCenter's CA list (certs/download.zip, which needs no login),
// downloaded from a vCenter that config verifies.
func (a *addon) caList(ctx context.Context, config *tls.Config) ([]*x509.Certificate, error) {
	address := "https://" + a.o.vcenter + "/certs/download.zip"
	failed := fmt.Errorf("could not download vCenter's CA list (%s)", address)
	client := a.dialer.Client(config, time.Minute)
	defer client.CloseIdleConnections()
	const most = 1000000 // bytes: of the list, and of each file in it
	got := call(ctx, client, http.MethodGet, address, nil, nil)
	if !got.ok() || len(got.Body) > most {
		return nil, failed
	}
	var cas []*x509.Certificate
	if files, err := zip.NewReader(bytes.NewReader(got.Body), int64(len(got.Body))); err == nil {
		for _, file := range files.File {
			if !strings.HasPrefix(file.Name, "certs/lin/") || !strings.HasSuffix(file.Name, ".0") {
				continue
			}
			if text, err := file.Open(); err == nil {
				pem, _ := io.ReadAll(io.LimitReader(text, most))
				text.Close()
				cas = append(cas, trust.Certificates(pem)...)
			}
		}
	}
	if len(cas) == 0 {
		return nil, errors.New("vCenter's CA list has no CA certificates")
	}
	return cas, nil
}

// --- vCenter's and the Supervisor's APIs -------------------------------------------------------------

// ask is one call in a session: what it is, for reply, and its answer. A body goes as JSON, unless
// kind says otherwise, with the new line that ends it.
func (a *addon) ask(ctx context.Context, client *http.Client, session map[string]string, method, address string, body []byte, kind string) (string, answer) {
	header := map[string]string{}
	for name, value := range session {
		header[name] = value
	}
	if body != nil {
		if kind == "" {
			kind = "application/json"
		}
		header["Content-Type"] = kind
		body = append(bytes.Clone(body), '\n')
	}
	return method + " " + address, call(ctx, client, method, address, header, body)
}

// api is one call in a session, and its reply: see reply.
func (a *addon) api(ctx context.Context, client *http.Client, session map[string]string, method, address string, body []byte, kind string, missingOK bool) ([]byte, int) {
	what, got := a.ask(ctx, client, session, method, address, body, kind)
	return a.reply(what, got, missingOK)
}

// vcapi calls vCenter's namespace-management API.
func (a *addon) vcapi(ctx context.Context, method, path string, body []byte, missingOK bool) ([]byte, int) {
	return a.api(ctx, a.vc, map[string]string{"vmware-api-session-id": a.session}, method,
		"https://"+a.o.vcenter+management+path, body, "", missingOK)
}

// svapi calls the Supervisor's Kubernetes API.
func (a *addon) svapi(ctx context.Context, method, path string, body []byte, kind string, missingOK bool) ([]byte, int) {
	return a.api(ctx, a.svc, map[string]string{"Authorization": "Bearer " + a.token}, method, "https://"+a.sv+path, body, kind, missingOK)
}

// exists is whether a call's reply says that what it asks for is there. A 404 is no; any other
// refusal ends the run.
func exists(_ []byte, rc int) (bool, error) {
	switch rc {
	case 0:
		return true, nil
	case 2:
		return false, nil
	}
	return false, errSaid
}

// --- Sign in to vCenter ------------------------------------------------------------------------------

func (a *addon) login(ctx context.Context) error {
	if a.password == "" {
		var err error
		if a.password, err = a.con.AskHidden("Password for "+a.o.user+" (hidden)", "set VSPHERE_PASSWORD"); err != nil {
			return err
		}
	}
	if a.password == "" {
		return errors.New("no password")
	}
	a.con.Info("Signing in to vCenter %s as %s", a.o.vcenter, a.o.user)
	got := call(ctx, a.vc, http.MethodPost, "https://"+a.o.vcenter+"/api/session", map[string]string{"Authorization": basic(a.o.user, a.password)}, nil)
	if got.Code != http.StatusOK && got.Code != http.StatusCreated {
		return fmt.Errorf("vCenter did not accept the login (HTTP %03d)", got.Code)
	}
	value, _ := doc.Parse(got.Body)
	session, _ := value.(string)
	if !tokenOK(session) {
		return errors.New("no session in vCenter's reply")
	}
	a.session = session
	return nil
}

// --- The Supervisor ------------------------------------------------------------------------------------

// supervisorList is the Supervisors in vCenter's answer. An answer of another form is an error:
// what cannot be read is not a vCenter without Supervisors.
func supervisorList(body []byte) ([]supervisor, error) {
	value, ok := doc.Parse(body)
	items, isList := doc.At(value, "items").([]any)
	if !ok || !isList {
		return nil, errors.New("vCenter's list of Supervisors is not in the form this installer reads (it has no items)")
	}
	var all []supervisor
	for _, item := range items {
		s := supervisor{doc.Text(doc.At(item, "supervisor")), doc.Text(doc.At(item, "info", "name"))}
		if s.id == "" || s.name == "" {
			return nil, errors.New("vCenter's list of Supervisors is not in the form this installer reads (one has no ID or no name)")
		}
		all = append(all, s)
	}
	return all, nil
}

// pick is the one Supervisor that wanted names, by its ID or by its name. A name that more than
// one has is refused: the ID tells them apart.
func pick(all []supervisor, wanted string) (supervisor, error) {
	var named []supervisor
	for _, s := range all {
		if s.id == wanted {
			return s, nil
		}
		if s.name == wanted {
			named = append(named, s)
		}
	}
	switch len(named) {
	case 1:
		return named[0], nil
	case 0:
		has := "none"
		if len(all) > 0 {
			has = supervisorNames(all)
		}
		return supervisor{}, fmt.Errorf("vCenter has no Supervisor %s (it has: %s)", wanted, has)
	}
	ids := make([]string, len(named))
	for i, s := range named {
		ids[i] = s.id
	}
	return supervisor{}, fmt.Errorf("vCenter has %d Supervisors named %s: pass --supervisor with the ID of one (%s)", len(named), wanted, strings.Join(ids, ", "))
}

// supervisors is the Supervisors the run is about: the one named or asked for, the only one, or
// every one for --status. A run that changes something is about exactly one: an answer that names
// none is refused, and never read as every one.
func (a *addon) supervisors(ctx context.Context) ([]supervisor, error) {
	a.refusing("reading the Supervisors from vCenter")
	body, rc := a.vcapi(ctx, http.MethodGet, "/supervisors/summaries", nil, false)
	if rc != 0 {
		return nil, errSaid
	}
	all, err := supervisorList(body)
	if err != nil {
		return nil, err
	}
	wanted := a.o.supervisor
	// --status shows every one, and --remove takes the one that has the add-on: see withAddon.
	if wanted == "" && len(all) > 1 && a.o.mode != "status" && a.o.mode != "remove" {
		if wanted, err = a.con.AskFor(whichSupervisor(all), "pass --supervisor NAME"); err != nil {
			return nil, err
		}
		if wanted = strings.TrimSpace(wanted); wanted == "" {
			return nil, errors.New("no Supervisor named, and an install is for one Supervisor: pass --supervisor NAME")
		}
	}
	if wanted != "" {
		one, err := pick(all, wanted)
		if err != nil {
			return nil, err
		}
		all = []supervisor{one}
	}
	if len(all) == 0 {
		return nil, errors.New("vCenter has no Supervisor")
	}
	return all, nil
}

// supervisorNames is the names of Supervisors, on one line.
func supervisorNames(all []supervisor) string {
	names := make([]string, len(all))
	for i, s := range all {
		names[i] = s.name
	}
	return strings.Join(names, ", ")
}

// whichSupervisor is the question of which of vCenter's Supervisors a run is about.
func whichSupervisor(all []supervisor) string {
	return "vCenter has more than one Supervisor. Which one (" + supervisorNames(all) + ")"
}

// withAddon is the Supervisor to take the add-on off, of several and with none named: the one that
// has it, or, if none or more than one does, the one asked for.
func (a *addon) withAddon(ctx context.Context, all []supervisor) ([]supervisor, error) {
	var with []supervisor
	for _, s := range all {
		if err := a.connect(ctx, s); err != nil {
			return nil, err
		}
		if err := a.look(ctx, s); err != nil {
			return nil, err
		}
		if a.service != nil || a.perNamespaceWay() {
			with = append(with, s)
		}
	}
	if len(with) == 1 {
		a.con.Note("Supervisor %s has the add-on", with[0].name)
		return with, nil
	}
	wanted, err := a.con.AskFor(whichSupervisor(all), "pass --supervisor NAME")
	if err != nil {
		return nil, err
	}
	if wanted = strings.TrimSpace(wanted); wanted == "" {
		return nil, errors.New("no Supervisor named, and a remove is for one Supervisor: pass --supervisor NAME")
	}
	one, err := pick(all, wanted)
	if err != nil {
		return nil, err
	}
	return []supervisor{one}, nil
}

// connect finds the Supervisor's address, settles what verifies its certificate, and signs in.
func (a *addon) connect(ctx context.Context, s supervisor) error {
	a.refusing("reading Supervisor " + s.name + " from vCenter")
	body, rc := a.vcapi(ctx, http.MethodGet, "/supervisors/"+s.id+"/summary", nil, false)
	if rc != 0 {
		return errSaid
	}
	summary, _ := doc.Parse(body)
	endpoint := doc.Text(doc.At(summary, "APIEndpoint"))
	if a.sv = endpoint; a.o.supervisorAddress != "" {
		a.sv = a.o.supervisorAddress
	}
	if !hostName.MatchString(a.sv) {
		return fmt.Errorf("vCenter gives no address for Supervisor %s", s.name)
	}
	config, err := a.trusted(ctx, s)
	if err != nil {
		return err
	}
	a.svc = a.dialer.Client(config, callTime)
	got := call(ctx, a.svc, http.MethodPost, "https://"+a.sv+"/wcp/login",
		map[string]string{"Authorization": basic(a.o.user, a.password), "Content-Type": "application/json"}, nil)
	if got.Code != http.StatusOK {
		return fmt.Errorf("Supervisor %s did not accept the login (HTTP %03d)", s.name, got.Code)
	}
	value, _ := doc.Parse(got.Body)
	token := doc.Text(doc.At(value, "session_id"))
	if !tokenOK(token) {
		return fmt.Errorf("no session in the reply of Supervisor %s", s.name)
	}
	a.token = token
	if !a.named[s.id] {
		if a.named == nil {
			a.named = map[string]bool{}
		}
		a.named[s.id] = true
		if a.sv != endpoint {
			a.con.Note("Supervisor %s (%s), API endpoint %s (--supervisor-address), not %s as vCenter has it", s.name, s.id, a.sv, endpoint)
		} else {
			a.con.Note("Supervisor %s (%s), API endpoint %s", s.name, s.id, a.sv)
		}
	}
	return nil
}

// trusted settles what verifies the certificate of the Supervisor's API endpoint, at a.sv:
//
//   - with --supervisor-ca, its CAs alone;
//   - else the CA of --ca, or without --ca this machine's CAs;
//   - else the CA in vCenter's CA list that signs it: vCenter is trusted by now. With --ca, the
//     machine's own CAs are not asked: the Supervisor is trusted by that CA, or by the one
//     vCenter, which that CA vouches for, names for it.
//
// A certificate that is not for the address verifies with no CA: that is said first, with the
// names it is for, as a Supervisor with a certificate for a DNS name alone is reached by that name
// (--supervisor-address).
func (a *addon) trusted(ctx context.Context, s supervisor) (*tls.Config, error) {
	address := "https://" + a.sv + "/"
	var config *tls.Config
	switch {
	case a.o.supervisorCAs != nil:
		config = trust.Only(a.o.supervisorCAs)
	case a.o.cas != nil:
		config = trust.Only(a.o.cas)
	default:
		config = trust.System()
	}
	if a.verifies(ctx, address, config) {
		return config, nil
	}
	sent, err := a.sent(ctx, a.sv)
	if err != nil {
		return nil, err
	}
	if names, other := notFor(sent, a.sv); other {
		is := "is not for " + a.sv
		if len(names) > 0 {
			is = "is for " + strings.Join(names, ", ") + ", not for " + a.sv
		}
		if a.o.supervisorAddress != "" {
			return nil, fmt.Errorf("the certificate of Supervisor %s %s (--supervisor-address)", s.name, is)
		}
		return nil, fmt.Errorf("the certificate of Supervisor %s %s, the address vCenter has for it: "+
			"pass the name your Supervisor's API endpoint has with --supervisor-address NAME", s.name, is)
	}
	if a.o.supervisorCAs != nil {
		return nil, fmt.Errorf("the certificate of Supervisor %s (%s) does not verify with the CA in --supervisor-ca", s.name, a.sv)
	}
	list, err := a.caList(ctx, a.vcTrust)
	if err != nil {
		return nil, err
	}
	root := trust.Signer(sent, list)
	if root == nil {
		return nil, fmt.Errorf("no CA in vCenter's CA list signs the certificate of Supervisor %s (%s): pass its CA with --supervisor-ca FILE", s.name, a.sv)
	}
	config = trust.Only([]*x509.Certificate{root})
	if !a.verifies(ctx, address, config) {
		return nil, fmt.Errorf("the certificate of Supervisor %s (%s) does not verify with vCenter's CA", s.name, a.sv)
	}
	if a.o.cas != nil && !a.named[s.id] {
		a.con.Note("Supervisor %s (%s) is not signed by the CA in --ca: trusting it by the CA in vCenter's CA list that signs it, %s (SHA-256 %s)",
			s.name, a.sv, trust.Subject(root), trust.Fingerprint(root))
	}
	return config, nil
}

// notFor is whether the certificate a server sent is for another address than host, the one it
// was reached at (other), and then the DNS names it is for, three at most. What a server sends
// before it is verified is anybody's: the names are shown so that an administrator sees their
// Supervisor's name among them or does not, and a server reached by a name is verified like any
// other.
func notFor(sent []*x509.Certificate, host string) (names []string, other bool) {
	if len(sent) == 0 {
		return nil, false
	}
	name, _, _ := strings.Cut(host, ":")
	if sent[0].VerifyHostname(name) == nil {
		return nil, false
	}
	for _, n := range sent[0].DNSNames {
		if dnsName.MatchString(n) && len(names) < 3 {
			names = append(names, n)
		}
	}
	return names, true
}

// What an AddonRepository says it offers, as VKS reads it.
const offeringsKey = "addons.kubernetes.vmware.com/package-offerings"

var offersAddon = regexp.MustCompile(`"vks-terminal[.]`)

// offered is what an AddonRepository says it offers: the add-on's package (ours), any other
// (others), or something this cannot read (unread), which may be either.
func offered(repo any) (ours, others, unread bool) {
	text, has := doc.At(repo, "metadata", "annotations", offeringsKey).(string)
	if !has {
		return false, false, false
	}
	value, ok := doc.Parse([]byte(text))
	packages, isObject := doc.At(value, "packages").(map[string]any)
	if !ok || !isObject {
		return offersAddon.MatchString(text), false, true
	}
	for name := range packages {
		if strings.HasPrefix(name, addonName+".") {
			ours = true
		} else {
			others = true
		}
	}
	return ours, others, false
}

// look reads what the Supervisor has of either way: service, regs, aris and installs; and the
// add-on's registration wherever it is, for the inventory (found).
//
// The add-on's registration is an AddonRepository for the add-on's catalog alone, as an install
// makes it: one that offers other packages too is somebody's shared catalog, which is not VKS
// Terminal's to delete, and neither is the AddonRepositoryInstall that points at it (shared).
func (a *addon) look(ctx context.Context, s supervisor) error {
	a.service, a.regs, a.aris, a.installs = nil, nil, nil, nil
	a.found.repos, a.found.aris, a.found.installs = nil, nil, nil
	a.shared, a.apart, a.uids = nil, nil, map[string]string{}
	unreadable := func(what string) error {
		return fmt.Errorf("%s on Supervisor %s came in a form this installer cannot read: nothing changed", what, s.name)
	}
	a.refusing("reading the services on Supervisor " + s.name + " from vCenter")
	body, rc := a.vcapi(ctx, http.MethodGet, "/supervisors/"+s.id+"/supervisor-services", nil, false)
	if rc != 0 {
		return errSaid
	}
	or := func(text, otherwise string) string {
		if text == "" {
			return otherwise
		}
		return text
	}
	list, _ := doc.Parse(body)
	onIt, isList := doc.At(list, "supervisor_services").([]any)
	if !isList {
		return unreadable("vCenter's list of the services")
	}
	for _, item := range onIt {
		if name := doc.Text(doc.At(item, "supervisor_service")); strings.HasPrefix(name, "vks-terminal.") {
			a.service = &service{name, or(doc.Text(doc.At(item, "current_version")), "-"), or(doc.Text(doc.At(item, "config_status")), "-")}
			break
		}
	}
	a.refusing("reading the add-on's registrations on Supervisor " + s.name + ", which needs a vSphere administrator")
	if body, rc = a.svapi(ctx, http.MethodGet, addons+"/addonrepositories", nil, "", false); rc != 0 {
		return errSaid
	}
	repos, ok := kubeList(body)
	if !ok || placed(repos) != "" {
		return unreadable("the list of AddonRepositories")
	}
	var ours, mixed []string // the add-on's AddonRepositories, and the shared ones that offer it, as NAMESPACE/NAME
	for _, item := range repos {
		offers, others, unread := offered(item)
		if label(item, nameLabel) != addonName && !offers {
			continue
		}
		at := namespace(item) + "/" + name(item)
		if others || unread {
			mixed = append(mixed, at)
			a.shared = append(a.shared, "AddonRepository "+at)
			continue
		}
		a.found.repos = append(a.found.repos, item)
		ours = append(ours, at)
		if namespace(item) == public {
			a.regs = append(a.regs, name(item))
			a.uids[addonsPath("addonrepositories", public, name(item))] = uid(item)
		}
	}
	a.refusing("reading the add-on's registrations on Supervisor " + s.name)
	if body, rc = a.svapi(ctx, http.MethodGet, addons+"/addonrepositoryinstalls", nil, "", false); rc != 0 {
		return errSaid
	}
	installs, ok := kubeList(body)
	if !ok || placed(installs) != "" {
		return unreadable("the list of AddonRepositoryInstalls")
	}
	for _, item := range installs {
		ref, isText := doc.At(item, "spec", "addonRepositoryRef", "name").(string)
		in := or(doc.Text(doc.At(item, "spec", "addonRepositoryRef", "namespace")), namespace(item))
		switch {
		case isText && slices.Contains(mixed, in+"/"+ref):
			a.shared = append(a.shared, "AddonRepositoryInstall "+namespace(item)+"/"+name(item))
		case isText && slices.Contains(ours, in+"/"+ref):
			a.found.aris = append(a.found.aris, item)
			if namespace(item) == public && in == public {
				a.aris = append(a.aris, name(item))
				a.uids[addonsPath("addonrepositoryinstalls", public, name(item))] = uid(item)
			}
		}
	}
	a.refusing("reading the AddonInstalls on Supervisor " + s.name)
	if body, rc = a.svapi(ctx, http.MethodGet, addons+"/addoninstalls", nil, "", false); rc != 0 {
		return errSaid
	}
	addonInstalls, ok := kubeList(body)
	if !ok || placed(addonInstalls) != "" {
		return unreadable("the list of AddonInstalls")
	}
	for _, item := range addonInstalls {
		if doc.Text(doc.At(item, "spec", "addonRef", "name")) != addonName {
			continue
		}
		// VKS keeps its add-ons in one namespace: an AddonInstall that names one of that name in
		// another is not for this add-on.
		if in := doc.Text(doc.At(item, "spec", "addonRef", "namespace")); in != "" && in != public {
			a.apart = append(a.apart, fmt.Sprintf("AddonInstall %s/%s: for an add-on %s in %s, not VKS's in %s",
				namespace(item), name(item), addonName, in, public))
			continue
		}
		a.found.installs = append(a.found.installs, item)
		// One in the service's own vSphere Namespace is the service's, not the other way's.
		if !serviceNamespace(namespace(item)) {
			a.installs = append(a.installs, namespace(item)+"/"+name(item))
			a.uids[addonsPath("addoninstalls", namespace(item), name(item))] = uid(item)
		}
	}
	return nil
}

// addonsPath is the path of an object of the add-ons API on the Supervisor.
func addonsPath(kind, namespace, name string) string {
	return addons + "/namespaces/" + namespace + "/" + kind + "/" + name
}

// perNamespaceWay is whether the Supervisor has anything of the per-vSphere-Namespace way.
func (a *addon) perNamespaceWay() bool { return len(a.regs)+len(a.installs) > 0 }

// oneline is names on one line, or none.
func oneline(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// summary is the per-vSphere-Namespace way as the Supervisor has it.
func (a *addon) summary() string {
	return "registration " + oneline(a.regs) + "; AddonInstalls: " + oneline(a.installs)
}
