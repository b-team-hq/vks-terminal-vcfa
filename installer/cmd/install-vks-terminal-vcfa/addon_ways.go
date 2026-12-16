// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/doc"
	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/release"
)

// errChangedNothing is the answer no to a question.
var errChangedNothing = errors.New("nothing changed")

// product is what addon installs, as a run names it. The Supervisor Service that carries it is "the
// service"; a run says its ID in vCenter once.
const product = "VKS Terminal's add-on"

// lines is the lines of a file. A file that Windows wrote has them end in a carriage return, which
// is not part of a line.
func lines(text []byte) []string {
	all := strings.Split(string(text), "\n")
	for i, line := range all {
		all[i] = strings.TrimSuffix(line, "\r")
	}
	return all
}

// second is the second word of a line: the value of a YAML line that is "name: value".
func second(line string) string {
	if words := strings.Fields(line); len(words) > 1 {
		return words[1]
	}
	return ""
}

// --- Every cluster: the Supervisor Service ---------------------------------------------------------------

var serviceName = regexp.MustCompile(`^vks-terminal[.][a-z0-9.-]+$`)

// servicePackage is the name and the version of the Supervisor Service in a supervisor-service.yaml:
// the refName and version of its Package.
func servicePackage(file []byte) (name, version string) {
	inPackage := false
	for _, line := range lines(file) {
		if line == "kind: Package" {
			inPackage = true
		}
		if !inPackage {
			continue
		}
		if name == "" && strings.HasPrefix(line, "  refName:") {
			name = second(line)
		}
		if version == "" && strings.HasPrefix(line, "  version:") {
			version = second(line)
		}
	}
	unquoted := strings.NewReplacer(`"`, "", "'", "")
	return unquoted.Replace(name), unquoted.Replace(version)
}

func (a *addon) everyCluster(ctx context.Context, s supervisor) error {
	if a.perNamespaceWay() {
		return fmt.Errorf("Supervisor %s has the per-vSphere-Namespace way (%s), and a Supervisor has one way only. "+
			"Nothing changed: keep it, or remove it first with --remove.", s.name, a.summary())
	}
	if a.service == nil && len(a.shared) > 0 {
		return a.besideShared(s)
	}
	svc, ver := servicePackage(a.file)
	if !serviceName.MatchString(svc) || !release.Semver.MatchString(ver) {
		return fmt.Errorf("%s is not VKS Terminal's Supervisor Service", a.fileName)
	}
	var cur, curVer, curStatus string
	if a.service != nil {
		cur, curVer, curStatus = a.service.name, a.service.version, a.service.status
	}
	a.con.Note("In vCenter, %s is the Supervisor Service %s", product, svc)
	// How an install ends, also one that found the version there already: with the check of what
	// is there, and then the line that says what the Supervisor has, which is what was asked for.
	end := func() error {
		a.unfinished.set("")
		if err := a.checkInstall(ctx, s, svc, ver); err != nil {
			return err
		}
		fmt.Fprintf(a.stdout, "Supervisor %s has %s %s. Every VKS cluster has the add-on, and a new one gets it, except one labelled vks-terminal=disabled.\n",
			s.name, product, ver)
		return nil
	}
	if cur == svc && curVer == ver {
		if curStatus == "ERROR" {
			return fmt.Errorf("Supervisor %s has %s %s, and the service is in ERROR; the vSphere Client says why (Supervisor Management > Services). "+
				"Remove it with --remove, then install it again.", s.name, product, ver)
		}
		a.con.Info("Supervisor %s has %s %s already (the service is %s)", s.name, product, ver, curStatus)
		a.sameCatalog()
		return end()
	}
	if cur != "" && cur != svc {
		return fmt.Errorf("Supervisor %s has another Supervisor Service of VKS Terminal's, %s: remove it first with --remove", s.name, cur)
	}
	// vCenter refuses to move a service to an older version, but only once it has that version.
	if cur != "" && older(ver, curVer) {
		return fmt.Errorf("Supervisor %s has %s %s, newer than this release's %s (a pre-release, such as 1.2.0-rc.1, is older than 1.2.0). "+
			"Nothing changed: remove it first to go back to an older version.", s.name, product, curVer, ver)
	}
	a.con.Note("%s is not signed by Broadcom: vCenter installs it as an unverified Supervisor Service. "+
		"It holds no container images, only the add-on's registration and one AddonInstall.", product)
	question := fmt.Sprintf("Install %s %s on Supervisor %s, for every VKS cluster?", product, ver, s.name)
	if cur != "" {
		question = fmt.Sprintf("Upgrade %s from %s to %s on Supervisor %s?", product, curVer, ver, s.name)
	}
	if yes, err := a.con.Ask(question); err != nil {
		return err
	} else if !yes {
		return errChangedNothing
	}
	// What a run that stops from here on leaves, from its first change.
	pending := fmt.Sprintf("%s %s is not installed on Supervisor %s yet", product, ver, s.name)
	if err := a.catalog(ctx, svc, ver, pending); err != nil {
		return err
	}
	a.unfinished.set(pending)
	on := "/supervisors/" + s.id + "/supervisor-services"
	if cur != "" {
		a.con.Info("Upgrading the service on the Supervisor to %s", ver)
		body := fmt.Sprintf(`{"version":%s,"accept_unverified_service":true}`, compact(ver))
		if rc := a.place(ctx, "vCenter refused the upgrade", http.MethodPut, on+"/"+svc, []byte(body), "new version"); rc != 0 {
			return errSaid
		}
	} else {
		a.con.Info("Installing the service on the Supervisor")
		body := fmt.Sprintf(`{"supervisor_service":%s,"version":%s,"accept_unverified_service":true}`, compact(svc), compact(ver))
		if rc := a.place(ctx, "vCenter refused the install", http.MethodPost, on, []byte(body), "service"); rc != 0 {
			return errSaid
		}
	}
	a.con.Info("Waiting for the Supervisor to configure the service")
	var state, at, notes string
	inError, unread := 0, 0
	configured, err := a.poll(ctx, 90, 10*time.Second, func() (bool, error) {
		var why string
		var lasting bool
		state, at, notes, why, lasting = a.configured(ctx, on+"/"+svc)
		// What vCenter refuses this user, it refuses the next time too; what fails otherwise can pass.
		if why != "" {
			if unread++; lasting || unread >= unreadTries {
				return false, fmt.Errorf("the service was sent to the Supervisor, and vCenter does not say how it is there: %s. "+
					"Once vCenter answers, addon --status shows it, and running this again finishes it", why)
			}
			return false, nil
		}
		unread = 0
		if state != "ERROR" {
			inError = 0
			// CONFIGURED at the version it had is vCenter's report from before an upgrade: it goes
			// on giving that for a moment before it begins.
			return state == "CONFIGURED" && at == ver, nil
		}
		// vCenter can report a service in ERROR for a moment, before the Supervisor has taken up
		// what it was just given: only an ERROR that stays ends the run.
		if inError++; inError == 1 {
			why := ""
			if notes != "" {
				why = " (" + notes + ")"
			}
			a.con.Note("vCenter reports the service in ERROR%s: that can pass, so this waits %d s more before it gives up", why, errorTries*10)
		}
		if inError > errorTries {
			return false, fmt.Errorf("the Supervisor could not configure the service%s", after(": ", notes))
		}
		return false, nil
	})
	if err != nil {
		return err
	}
	if !configured {
		if state = strings.TrimSpace(state + " " + at); state == "" {
			state = "not configured"
		}
		return fmt.Errorf("the service is not configured after 15 minutes (%s%s)", state, after(": ", notes))
	}
	a.con.Note("configured")
	return end()
}

var catalogAddress = regexp.MustCompile(`[A-Za-z0-9.:/_-]+/vks-terminal/catalog:[A-Za-z0-9._-]+`)

// sameCatalog says so if the service that is installed fetches the add-on's catalog from another
// address than this run's file names: a version that is installed is not installed again, so a new
// --registry, or other files, change nothing.
func (a *addon) sameCatalog() {
	wanted, installed := string(catalogAddress.Find(a.file)), ""
	for _, repo := range a.found.repos {
		if serviceNamespace(namespace(repo)) {
			installed = doc.Text(doc.At(repo, "spec", "fetch", "imgpkgBundle", "imageURL"))
		}
	}
	const how = "remove the add-on with --remove and install it again, which takes each cluster's settings for the add-on (its AddonConfig) with it"
	switch {
	case wanted != "" && installed != "" && wanted != installed:
		a.con.Note("The installed service fetches the add-on's catalog from %s, not from %s: a version that is installed is not installed again. "+
			"To change where the catalog comes from, %s.", installed, wanted, how)
	case installed == "" && a.o.registry != "":
		a.con.Note("The installed service is unchanged, and where it fetches the add-on's catalog from could not be read: a version that is "+
			"installed is not installed again. To change where the catalog comes from, %s.", how)
	}
}

// What vCenter says when it refuses to install a service for a reason that passes with time, and
// how often the request is sent again then. A version just added may not have its signature check
// recorded yet ("signature verification"). vCenter installs a service again only once the vSphere
// Namespace it had before is deleted, which takes a while after an uninstall ("... is in
// terminating status"). And a vCenter that was given the service only a moment ago can say that it
// is not ready for it ("Failed to create Supervisor Service (...) version (...) on cluster (...).
// The service account is not ready. Please try again later.").
const (
	signatureCheck       = "signature verification"
	signatureTries       = 9 // 20 seconds apart
	namespaceTerminating = "is in terminating status"
	terminatingTries     = 60 // 10 seconds apart
	accountNotReady      = "The service account is not ready"
	notReadyTries        = 30 // 10 seconds apart
)

// errorTries is how often the service is read again while vCenter reports it in ERROR after an
// install or an upgrade, 10 seconds apart: an ERROR in the first moments can pass by itself.
const errorTries = 6

// place sends the request that installs the service on the Supervisor, or upgrades it there, until
// vCenter takes it, and gives what reply gives for its answer; a refusal is said as refused says.
// The refusals that pass with time are waited out here, each said as it starts; what is what a
// signature check is of.
func (a *addon) place(ctx context.Context, refused, method, path string, body []byte, what string) int {
	// Each refusal is tried again a number of times, and for no longer than those tries' waits add
	// up to: a vCenter that is slow to answer does not stretch it.
	checking, deleting, notReady := a.limit(signatureTries, 20*time.Second), a.limit(terminatingTries, 10*time.Second), a.limit(notReadyTries, 10*time.Second)
	for {
		sent, got := a.ask(ctx, a.vc, map[string]string{"vmware-api-session-id": a.session}, method,
			"https://"+a.o.vcenter+management+path, body, "")
		switch {
		case got.ok() || ctx.Err() != nil:
		case bytes.Contains(got.Body, []byte(signatureCheck)) && checking.again():
			a.con.Note("vCenter is still checking the %s (try %d); waiting 20 s", what, checking.n)
			a.wait(checking.pause)
			continue
		case bytes.Contains(got.Body, []byte(namespaceTerminating)) && deleting.again():
			if deleting.n == 1 {
				a.con.Note("vCenter is still deleting the vSphere Namespace the service had before: trying again every 10 s, for %d minutes at most",
					terminatingTries*10/60)
			}
			a.wait(deleting.pause)
			continue
		case bytes.Contains(got.Body, []byte(accountNotReady)) && notReady.again():
			if notReady.n == 1 {
				a.con.Note("vCenter is not ready to install the service yet (its service account): trying again every 10 s, for %d minutes at most",
					notReadyTries*10/60)
			}
			a.wait(notReady.pause)
			continue
		}
		a.refusing(refused)
		_, rc := a.reply(sent, got, false)
		return rc
	}
}

// after is text after a separator, or nothing if there is no text.
func after(separator, text string) string {
	if text == "" {
		return ""
	}
	return separator + text
}

// catalog puts the service, and this version of it, in vCenter's catalog, active (a --remove cut
// short leaves them deactivated). pending is what a run that stops after the first change leaves.
func (a *addon) catalog(ctx context.Context, svc, ver, pending string) error {
	path := "/supervisor-services/" + svc
	content := compact(base64.StdEncoding.EncodeToString(a.file))
	a.refusing("reading the service from vCenter")
	if has, err := exists(a.vcapi(ctx, http.MethodGet, path, nil, true)); err != nil {
		return err
	} else if !has {
		a.con.Info("Adding the service to vCenter, version %s", ver)
		a.unfinished.set(pending)
		a.refusing("vCenter refused the service")
		if _, rc := a.vcapi(ctx, http.MethodPost, "/supervisor-services", []byte(fmt.Sprintf(`{"carvel_spec":{"version_spec":{"content":%s}}}`, content)), false); rc != 0 {
			return errSaid
		}
		return nil
	}
	if err := a.active(ctx, path, "the service", pending); err != nil {
		return err
	}
	a.refusing("reading version " + ver + " of the service from vCenter")
	if has, err := exists(a.vcapi(ctx, http.MethodGet, path+"/versions/"+ver, nil, true)); err != nil {
		return err
	} else if !has {
		a.con.Info("Adding version %s of the service to vCenter", ver)
		a.unfinished.set(pending)
		a.refusing("vCenter refused the version")
		if _, rc := a.vcapi(ctx, http.MethodPost, path+"/versions", []byte(fmt.Sprintf(`{"carvel_spec":{"content":%s}}`, content)), false); rc != 0 {
			return errSaid
		}
		return nil
	}
	a.con.Note("vCenter has version %s of the service", ver)
	return a.active(ctx, path+"/versions/"+ver, "version "+ver+" of the service", pending)
}

// active activates the service, or a version of it (what), at path in vCenter's catalog, if it is
// deactivated.
func (a *addon) active(ctx context.Context, path, what, pending string) error {
	a.refusing("reading " + what + " from vCenter")
	body, rc := a.vcapi(ctx, http.MethodGet, path, nil, false)
	if rc != 0 {
		return errSaid
	}
	value, _ := doc.Parse(body)
	if doc.Text(doc.At(value, "state")) != "DEACTIVATED" {
		return nil
	}
	a.con.Info("Activating %s in vCenter, where it is deactivated", what)
	a.unfinished.set(pending)
	a.refusing("vCenter refused to activate " + what)
	if _, rc := a.vcapi(ctx, http.MethodPatch, path+"?action=activate", nil, false); rc != 0 {
		return errSaid
	}
	return nil
}

// configured is the state of the service on the Supervisor, the version it has there, and what
// vCenter notes about it. vCenter does not find a service that it has just been told to install,
// for a moment: that is the service not configured yet, and nothing to say.
//
// why is why vCenter's answer says nothing of that, if it does not: lasting is whether asking again
// cannot help, as when vCenter refuses this user the answer.
func (a *addon) configured(ctx context.Context, path string) (state, version, notes, why string, lasting bool) {
	_, got := a.ask(ctx, a.vc, map[string]string{"vmware-api-session-id": a.session}, http.MethodGet, "https://"+a.o.vcenter+management+path, nil, "")
	switch {
	case got.Code == http.StatusNotFound:
		return "", "", "", "", false
	case got.Code == 0:
		return "", "", "", string(got.Body), false
	case !got.ok():
		lasting = got.Code == http.StatusUnauthorized || got.Code == http.StatusForbidden
		return "", "", "", strings.TrimSpace(fmt.Sprintf("HTTP %03d %s", got.Code, refusal(got.Body))), lasting
	}
	value, parsed := doc.Parse(got.Body)
	if _, isObject := value.(map[string]any); !parsed || !isObject {
		return "", "", "", "an answer in a form this installer cannot read", true
	}
	return doc.Text(doc.At(value, "config_status")), doc.Text(doc.At(value, "current_version")), serviceMessages(value), "", false
}

// unreadTries is how many times in a row the state of the service may fail to be read while a run
// waits for it, 10 s apart, before the run gives up: a vCenter that is busy answers again.
const unreadTries = 6

// serviceMessages is what vCenter says about a service on a Supervisor, in one line: the text of
// each of its messages ({"severity": ..., "details": {"default_message": ...}}), or the messages as
// they came if they are not of that shape.
func serviceMessages(service any) string {
	messages := doc.List(doc.At(service, "messages"))
	var texts []string
	for _, message := range messages {
		text := doc.Text(doc.At(message, "details", "default_message"))
		if text == "" {
			text = doc.Text(doc.At(message, "default_message"))
		}
		if text != "" {
			texts = append(texts, text)
		}
	}
	if len(texts) == 0 && len(messages) > 0 {
		return string(compact(messages))
	}
	return strings.Join(texts, "; ")
}

// older is whether version a comes before version b, by semantic versioning (1.2.3-rc.1 < 1.2.3).
func older(a, b string) bool { return compareVersions(a, b) < 0 }

// compareVersions orders two versions: negative if a comes first, positive if b does. What is not
// a number where one belongs counts as 0, and build metadata (+...) does not count.
func compareVersions(a, b string) int {
	type identifier struct {
		text    bool // a pre-release identifier that is not a number: after every number
		number  float64
		written string
	}
	key := func(v string) (numbers []float64, pre []identifier, released bool) {
		v, _, _ = strings.Cut(v, "+")
		core, rest, isPre := strings.Cut(v, "-")
		if core != "" {
			for _, part := range strings.Split(core, ".") {
				n, _ := strconv.ParseFloat(part, 64)
				numbers = append(numbers, n)
			}
		}
		if !isPre {
			return numbers, nil, true
		}
		if rest != "" {
			for _, part := range strings.Split(rest, ".") {
				if strings.Trim(part, "0123456789") == "" && part != "" {
					n, _ := strconv.ParseFloat(part, 64)
					pre = append(pre, identifier{number: n})
				} else {
					pre = append(pre, identifier{text: true, written: part})
				}
			}
		}
		return numbers, pre, false
	}
	an, ap, aReleased := key(a)
	bn, bp, bReleased := key(b)
	if c := slices.Compare(an, bn); c != 0 {
		return c
	}
	if aReleased != bReleased {
		if bReleased {
			return -1
		}
		return 1
	}
	return slices.CompareFunc(ap, bp, func(x, y identifier) int {
		switch {
		case x.text != y.text:
			if y.text {
				return -1
			}
			return 1
		case x.text:
			return strings.Compare(x.written, y.written)
		case x.number < y.number:
			return -1
		case x.number > y.number:
			return 1
		}
		return 0
	})
}

// --- Per vSphere Namespace: the registration, and an AddonInstall for each --enable ---------------------

// document is one document of addonrepository.yaml: an AddonRepository, or its
// AddonRepositoryInstall.
type document struct {
	kind, name, namespace string
	text                  string // as it is sent
}

// documents is the documents of a YAML file, which lines that are --- part.
func documents(file []byte) []document {
	var all []document
	var text []string
	end := func() {
		if len(text) == 0 {
			return
		}
		d := document{text: strings.TrimRight(strings.Join(text, "\n"), "\n")}
		inMetadata := false
		for _, line := range text {
			if strings.HasPrefix(line, "kind:") {
				d.kind = second(line)
			}
			if strings.HasPrefix(line, "metadata:") {
				inMetadata = true
				continue
			}
			if line != "" && line[0] != ' ' {
				inMetadata = false
			}
			if inMetadata && strings.HasPrefix(line, "  name:") {
				d.name = second(line)
			}
			if inMetadata && strings.HasPrefix(line, "  namespace:") {
				d.namespace = second(line)
			}
		}
		all, text = append(all, d), nil
	}
	rows := lines(file)
	if len(rows) > 0 && rows[len(rows)-1] == "" {
		rows = rows[:len(rows)-1] // what follows the last line's end is not a line
	}
	for _, line := range rows {
		if line == "---" {
			end()
			continue
		}
		text = append(text, line)
	}
	end()
	return all
}

var (
	objectName     = regexp.MustCompile(`^[a-z0-9.-]+$`)
	offeredPackage = regexp.MustCompile(`"(vks-terminal[.][^"\n]*)"`)
)

const addonInstall = `{"apiVersion":"addons.kubernetes.vmware.com/v1alpha1","kind":"AddonInstall",` +
	`"metadata":{"name":"vks-terminal","namespace":%s,"labels":{"app.kubernetes.io/name":"vks-terminal"}},` +
	`"spec":{"addonRef":{"name":"vks-terminal","namespace":"vmware-system-vks-public"},` +
	`"crossNamespaceSelection":"Blocked","stopMatchingBehavior":"Delete",` +
	`"clusters":[{"selector":{"matchLabels":{"vks-terminal":"enabled"}}}]}}`

func (a *addon) perNamespace(ctx context.Context, s supervisor) error {
	if a.service != nil {
		return fmt.Errorf("Supervisor %s has the every-cluster way (the Supervisor Service %s), and a Supervisor has one way only. "+
			"Nothing changed: keep it (a cluster labelled vks-terminal=disabled is left out), or remove it first with --remove.", s.name, a.service.name)
	}
	// How an install ends, also one that found everything there already: see everyCluster.
	end := func() error {
		a.unfinished.set("")
		if err := a.checkInstall(ctx, s, "", ""); err != nil {
			return err
		}
		fmt.Fprintf(a.stdout, "Supervisor %s offers %s. Turn it on per vSphere Namespace with --per-namespace --enable NAMESPACE, "+
			"and per cluster with: kubectl label cluster CLUSTER vks-terminal=enabled\n", s.name, product)
		return nil
	}
	var fresh []string // the vSphere Namespaces to turn it on in, which have no AddonInstall yet
	for _, ns := range a.o.enables {
		a.refusing("reading vSphere Namespace " + ns + " on the Supervisor")
		if has, err := exists(a.svapi(ctx, http.MethodGet, "/api/v1/namespaces/"+ns, nil, "", true)); err != nil {
			return err
		} else if !has {
			return fmt.Errorf("Supervisor %s has no vSphere Namespace %s. Nothing changed.", s.name, ns)
		}
		if !slices.ContainsFunc(a.installs, func(install string) bool { return strings.HasPrefix(install, ns+"/") }) {
			fresh = append(fresh, ns)
		}
	}
	register := len(a.regs) == 0 || len(a.aris) == 0
	if register && len(a.shared) > 0 {
		return a.besideShared(s)
	}
	var docs []document
	if register {
		// addonrepository.yaml: an AddonRepository and its AddonRepositoryInstall, one document each
		for _, d := range documents(a.file) {
			if d.kind != "AddonRepository" && d.kind != "AddonRepositoryInstall" {
				return fmt.Errorf("unexpected kind %s in addonrepository.yaml", d.kind)
			}
			if d.namespace != public || !objectName.MatchString(d.name) {
				return fmt.Errorf("unexpected %s %s in %s, in addonrepository.yaml", d.kind, d.name, d.namespace)
			}
			// A run cut short may have made the registration and not its AddonRepositoryInstall.
			if d.kind == "AddonRepository" && len(a.regs) > 0 && !slices.Contains(a.regs, d.name) {
				return fmt.Errorf("Supervisor %s has another registration of the add-on, %s, without its AddonRepositoryInstall. "+
					"Nothing changed: remove it with --remove, then run this again.", s.name, oneline(a.regs))
			}
			docs = append(docs, d)
		}
	}
	if !register && len(fresh) == 0 {
		enabled := ""
		if len(a.o.enables) > 0 {
			enabled = ", and AddonInstalls in " + strings.Join(a.o.enables, " ") + ","
		}
		a.con.Info("Supervisor %s has the add-on's registration (%s)%s already", s.name, oneline(a.regs), enabled)
		return end()
	}
	named := product
	if version != "" {
		named += " " + version
	}
	var question string
	switch {
	case register && len(fresh) > 0:
		question = fmt.Sprintf("Install %s on Supervisor %s, the per-vSphere-Namespace way: register it, and turn it on in %s?",
			named, s.name, strings.Join(fresh, " "))
	case register:
		question = fmt.Sprintf("Install %s on Supervisor %s, the per-vSphere-Namespace way: register it, with no vSphere Namespace turned on yet?",
			named, s.name)
	default:
		question = fmt.Sprintf("Turn %s on in %s, on Supervisor %s?", product, strings.Join(fresh, " "), s.name)
	}
	if yes, err := a.con.Ask(question); err != nil {
		return err
	} else if !yes {
		return errChangedNothing
	}
	// What a run that stops from here on leaves, from its first change.
	pending := fmt.Sprintf("%s is not all in place on Supervisor %s yet", product, s.name)
	for _, d := range docs {
		plural := "addonrepositoryinstalls"
		if d.kind == "AddonRepository" {
			plural = "addonrepositories"
		}
		at := addons + "/namespaces/" + public + "/" + plural
		a.refusing("reading " + d.kind + " " + d.name + " on the Supervisor")
		if has, err := exists(a.svapi(ctx, http.MethodGet, at+"/"+d.name, nil, "", true)); err != nil {
			return err
		} else if has {
			a.con.Note("The Supervisor has %s %s", d.kind, d.name)
			continue
		}
		a.con.Info("Registering the add-on: %s %s in %s", d.kind, d.name, public)
		a.unfinished.set(pending)
		a.refusing("the Supervisor refused " + d.kind + " " + d.name)
		if _, rc := a.svapi(ctx, http.MethodPost, at, []byte(d.text), "application/yaml", false); rc != 0 {
			return errSaid
		}
	}
	if register && len(fresh) > 0 {
		// An AddonInstall gives a cluster the newest release VKS lists at that moment, until the
		// cluster's next Kubernetes upgrade, and VKS lists a new registration's releases one by one.
		// So the AddonInstalls go in once VKS lists this version's release.
		release, what, none := "", "a release of the add-on", "release of the add-on"
		if pkg := offeredPackage.FindSubmatch(a.file); version != "" && pkg != nil {
			release = string(pkg[1]) + "." + version
			what, none = release, release
		}
		a.con.Info("Waiting until VKS lists %s (it reads the catalog within minutes)", what)
		if listed, _ := a.poll(ctx, 60, 10*time.Second, func() (bool, error) { return a.listed(ctx, release), nil }); !listed {
			a.unfinished.set("") // what follows says it
			return fmt.Errorf("VKS lists no %s after 10 minutes. The registration is in place, without AddonInstalls: run this again later.", none)
		}
		a.con.Note("listed")
	}
	for _, ns := range fresh {
		// The same AddonInstall as vsphere-namespace/addoninstall.yaml.
		a.con.Info("Turning the add-on on in vSphere Namespace %s, for its clusters labelled vks-terminal=enabled", ns)
		body := fmt.Sprintf(addonInstall, compact(ns))
		a.unfinished.set(pending)
		a.refusing("the Supervisor refused the AddonInstall in " + ns)
		if _, rc := a.svapi(ctx, http.MethodPost, addons+"/namespaces/"+ns+"/addoninstalls", []byte(body), "", false); rc != 0 {
			return errSaid
		}
	}
	return end()
}

// besideShared refuses to register the add-on on a Supervisor where a catalog of somebody's offers
// it already, beside other packages: that catalog is not this installer's to change or to delete,
// and a second registration of the same package beside it is not one --remove could tell from it.
func (a *addon) besideShared(s supervisor) error {
	return fmt.Errorf("Supervisor %s has a catalog that offers the add-on beside other packages (%s), which this installer neither changes "+
		"nor registers the add-on a second time beside. Nothing changed: take the add-on's package out of that catalog, or delete the catalog, "+
		"then run this again; or turn the add-on on from that catalog by hand.", s.name, strings.Join(a.shared, ", "))
}

// listed is whether VKS lists release (or, without one, any release of the add-on).
func (a *addon) listed(ctx context.Context, release string) bool {
	a.refusing("reading the add-on's releases on the Supervisor")
	body, rc := a.svapi(ctx, http.MethodGet, addons+"/namespaces/"+public+"/addonreleases", nil, "", false)
	if rc != 0 {
		return false
	}
	list, _ := doc.Parse(body)
	for _, item := range doc.List(doc.At(list, "items")) {
		if doc.Text(doc.At(item, "spec", "addonRef", "name")) == "vks-terminal" &&
			(release == "" || doc.Text(doc.At(item, "metadata", "name")) == release) {
			return true
		}
	}
	return false
}

// --- Remove whichever way the Supervisor has, and everything the add-on left -------------------------

// elsewhere is the other Supervisors that have a VKS Terminal Supervisor Service, by the service's
// name: vCenter keeps a service while a Supervisor has it.
func (a *addon) elsewhere(ctx context.Context, s supervisor) (map[string][]string, error) {
	a.refusing("reading the Supervisors from vCenter")
	body, rc := a.vcapi(ctx, http.MethodGet, "/supervisors/summaries", nil, false)
	if rc != 0 {
		return nil, errSaid
	}
	all, err := supervisorList(body)
	if err != nil {
		return nil, err
	}
	with := map[string][]string{}
	for _, other := range all {
		if other.id == s.id {
			continue
		}
		a.refusing("reading the services on Supervisor " + other.name + " from vCenter")
		body, rc := a.vcapi(ctx, http.MethodGet, "/supervisors/"+other.id+"/supervisor-services", nil, false)
		if rc != 0 {
			return nil, errSaid
		}
		// What cannot be read is not a Supervisor without the service: vCenter's service would be
		// deleted from under it.
		services, _ := doc.Parse(body)
		onIt, isList := doc.At(services, "supervisor_services").([]any)
		if !isList {
			return nil, fmt.Errorf("vCenter's list of the services on Supervisor %s came in a form this installer cannot read: nothing changed", other.name)
		}
		for _, service := range onIt {
			if svc := doc.Text(doc.At(service, "supervisor_service")); strings.HasPrefix(svc, addonName+".") {
				with[svc] = append(with[svc], other.name)
			}
		}
	}
	return with, nil
}

// remove takes whichever way the Supervisor has off it. Once neither way is left, it deletes what
// VKS leaves behind (users' toolboxes, and a cluster's settings that are not VKS's to delete), the
// service from vCenter if no other Supervisor has it, and then reads everything again: it fails if
// anything of VKS Terminal's own is left.
//
// It decides by what it read, and deletes by what was agreed to. If something of VKS Terminal's
// own could not be read, it stops before it asks: what is not read is not known to be absent. And
// nothing is deleted that no question covered: a run that finds nothing to remove only checks, and
// what it finds on its second look is said, for the next run to ask about.
func (a *addon) remove(ctx context.Context, s supervisor) error {
	inv := a.read(ctx)
	if unknown := inv.unknown(); len(unknown) > 0 {
		a.con.Info("Could not read everything of %s on Supervisor %s that a remove decides by:", product, s.name)
		for _, line := range unknown {
			a.con.Note("%s", line)
		}
		return errors.New("nothing changed: what could not be read (above) may be users' toolboxes, or the add-on on a cluster. " +
			"Run --remove again once it can be read; --status shows what can be read now")
	}
	others, err := a.elsewhere(ctx, s)
	if err != nil {
		return err
	}
	// The services vCenter would be left with for no Supervisor: this one's, and any an earlier
	// remove left.
	var orphans []string
	for _, entry := range inv.catalog {
		if len(others[entry.name]) == 0 && !a.o.keepService {
			orphans = append(orphans, entry.name)
		}
	}
	users := ""
	if len(inv.pods)+len(inv.configMaps) > 0 {
		users = toolboxes(inv)
	}
	with := 0 // the clusters that have something of the add-on
	for _, c := range inv.clusters {
		if c.addon != nil || c.config != nil || c.settings != nil {
			with++
		}
	}
	ask := func(question string) (bool, error) { return a.con.Ask(question) }
	on := fmt.Sprintf("Supervisor %s on %s", s.name, a.o.vcenter)
	// What a run does once neither way is left, after its first step, for a question.
	then := func(first string) string {
		parts := []string{first, "delete every user's toolbox"}
		if len(orphans) > 0 {
			parts = append(parts, "delete the service from vCenter")
		}
		return steps(parts)
	}
	// What that costs, said with every question that leaves neither way, whatever is there now.
	lost := losses(users)
	if len(a.shared) > 0 {
		lost += " What stays: " + strings.Join(a.shared, ", ") + ", a catalog that offers other packages too, so not VKS Terminal's to delete."
	}

	svc, hadService := "", a.service != nil
	removeService, removeRegistration, deleting := false, false, false
	if hadService {
		a.con.Note("In vCenter, %s is the Supervisor Service %s", product, a.service.name)
	}
	switch {
	case a.service != nil && a.perNamespaceWay():
		// Both ways, which conflict: one can stay, so each has its question.
		svc = a.service.name
		fromVCenter := ""
		if len(orphans) > 0 {
			fromVCenter = ", then delete it from vCenter"
		}
		if removeService, err = ask(fmt.Sprintf("Remove %s %s from %s, the every-cluster way: uninstall the service%s? The add-on comes off every cluster "+
			"that no vSphere Namespace's AddonInstall selects, with its settings for that cluster, custom group bindings included; a reinstall does not restore them.",
			product, a.service.version, on, fromVCenter)); err != nil {
			return err
		}
		if !removeService {
			a.con.Note("keeping the service")
		}
		a.con.Say(fmt.Sprintf("Supervisor %s has the per-vSphere-Namespace way: %s.", s.name, a.summary()))
		last := " The service stays, and users' toolboxes with it."
		if removeService {
			last = " With neither way left, this run then deletes every user's toolbox. " + lost
		}
		if removeRegistration, err = ask("Delete these from " + on + "? Each AddonInstall takes the add-on off its vSphere Namespace's clusters, with its settings for each." + last); err != nil {
			return err
		}
		if !removeService && !removeRegistration {
			return errChangedNothing
		}
	case a.service != nil:
		svc = a.service.name
		if removeService, err = ask(fmt.Sprintf("Remove %s %s from %s: %s? %s", product, a.service.version, on,
			then(fmt.Sprintf("uninstall the service, which takes the add-on off every cluster (%s)", nowHave(with))), lost)); err != nil {
			return err
		}
		if !removeService {
			return errChangedNothing
		}
	case a.perNamespaceWay():
		a.con.Say(fmt.Sprintf("Supervisor %s has the per-vSphere-Namespace way: %s.", s.name, a.summary()))
		if removeRegistration, err = ask(fmt.Sprintf("Remove %s from %s: %s? %s", product, on,
			then(fmt.Sprintf("delete these, which takes the add-on off those vSphere Namespaces' clusters (%s)", nowHave(with))), lost)); err != nil {
			return err
		}
		if !removeRegistration {
			return errChangedNothing
		}
	default:
		// Neither way: what an earlier remove left, if anything.
		var leftovers []string
		if with > 0 {
			leftovers = append(leftovers, "what is left of it for "+plural(with, "cluster"))
		}
		if users != "" {
			leftovers = append(leftovers, "every user's toolbox")
		}
		if len(orphans) > 0 {
			leftovers = append(leftovers, "the service "+strings.Join(orphans, ", ")+" in vCenter")
		}
		if len(leftovers) > 0 {
			a.con.Info("Supervisor %s has neither way, and something of the add-on is left", s.name)
			if yes, err := ask(fmt.Sprintf("Delete what is left of %s on %s: %s? %s", product, on, strings.Join(leftovers, ", "), lost)); err != nil {
				return err
			} else if !yes {
				return errChangedNothing
			}
			deleting = true
		} else {
			a.con.Info("Supervisor %s has neither way, and nothing of the add-on to delete: checking only", s.name)
		}
	}
	// What a run that stops from here on leaves, from its first change.
	if removeService || removeRegistration || deleting {
		a.unfinished.set(fmt.Sprintf("%s is not all removed from Supervisor %s yet", product, s.name))
	}
	// Whether a question was answered that leaves neither way: only then does this run delete
	// users' toolboxes and what VKS leaves of a cluster's settings.
	agreed := (removeService || removeRegistration || deleting) && (!hadService || removeService) && (!a.perNamespaceWay() || removeRegistration)

	// With neither way left, users' toolboxes go: their pods first, so that the tokens in them do
	// not outlast a run that stops halfway. What fails here, or is made meanwhile, is deleted below.
	if agreed && len(inv.pods) > 0 {
		a.con.Info("Deleting users' toolbox pods (%d), so that the tokens in them go first", len(inv.pods))
		for _, pod := range inv.pods {
			a.deleteOne(ctx, pod)
		}
	}
	if removeService {
		if err := a.uninstall(ctx, s, svc); err != nil {
			return err
		}
	}
	if removeRegistration {
		if err := a.removeRegistration(ctx); err != nil {
			return err
		}
	}
	if hadService && !removeService {
		a.unfinished.set("")
		a.con.Info("Supervisor %s keeps the service, and users' toolboxes with it", s.name)
		return nil
	}
	// The service in vCenter goes with the last Supervisor that had it, whether or not the other
	// way stays here. stays is the ones vCenter has still: it has said why.
	fromVCenter := func() (stays []string, err error) {
		for _, entry := range orphans {
			// The Supervisor's own service has been named; one an earlier remove left has not.
			what := "the service"
			if entry != svc {
				what = "the service " + entry
			}
			there, err := a.deleteFromCatalog(ctx, entry, what)
			if err != nil {
				return nil, err
			}
			if there {
				stays = append(stays, entry)
			}
		}
		return stays, nil
	}
	if a.perNamespaceWay() && !removeRegistration {
		// Both ways, and only the service went: the other way serves the clusters it selects.
		stays, err := fromVCenter()
		if err != nil {
			return err
		}
		a.unfinished.set("")
		a.con.Info("Supervisor %s keeps the per-vSphere-Namespace way, and users' toolboxes with it", s.name)
		if len(stays) > 0 {
			return fmt.Errorf("vCenter did not delete the service %s (above): nothing more changed", strings.Join(stays, ", "))
		}
		return errors.New("nothing more changed")
	}

	// Neither way is left. VKS takes the add-on off the clusters by itself: until it has, what a
	// cluster has says nothing about what will be left.
	left := map[string]string{} // what could not be deleted, by its path, and why
	if agreed {
		if with > 0 {
			a.con.Info("Waiting until VKS has taken the add-on off every cluster")
		}
		why := "" // why the ClusterAddons could not be read, the last time they were asked for
		off, err := a.poll(ctx, 60, 5*time.Second, func() (bool, error) {
			var clusterAddons []any
			if clusterAddons, why = a.items(ctx, addons+"/clusteraddons", ""); why != "" {
				return false, nil
			}
			return !slices.ContainsFunc(clusterAddons, clusterAddon), nil
		})
		if err != nil {
			return err
		}
		// A list that cannot be read is not a list without the add-on: nothing more is deleted on
		// a state that is not known.
		if why != "" {
			return fmt.Errorf("the ClusterAddons could not be read (%s), so whether VKS has taken the add-on off every cluster is not known: "+
				"nothing more was deleted", why)
		}
		if !off {
			a.con.Note("VKS has not taken the add-on off every cluster after 5 minutes: what such a cluster has of it stays, and is said below")
		}
		if err := a.look(ctx, s); err != nil {
			return err
		}
		inv = a.read(ctx)
		if unknown := inv.unknown(); len(unknown) > 0 {
			a.con.Info("Could not read what is left of %s on Supervisor %s:", product, s.name)
			for _, line := range unknown {
				a.con.Note("%s", line)
			}
			return errors.New("what is left could not be read (above), so nothing more was deleted")
		}
		// What VKS leaves: users' toolboxes, an AddonConfig that someone applied without the
		// annotation that deletes it with the add-on, and any settings ConfigMap it forgot. A
		// cluster that has its ClusterAddon still keeps both: VKS has not finished with it, and the
		// page reads its settings.
		var doomed []thing
		doomed = append(append(doomed, inv.pods...), inv.configMaps...)
		for _, c := range inv.clusters {
			if c.addon != nil {
				continue // said below
			}
			if c.config != nil {
				doomed = append(doomed, *c.config)
			}
			if c.settings != nil {
				doomed = append(doomed, *c.settings)
			}
		}
		if len(inv.pods)+len(inv.configMaps) > 0 {
			a.con.Info("Deleting what is left of users' toolboxes: %s", toolboxes(inv))
		}
		if n := len(doomed) - len(inv.pods) - len(inv.configMaps); n > 0 {
			a.con.Info("Deleting what VKS left of the add-on's settings for clusters: %s", plural(n, "object"))
		}
		a.deleteThings(ctx, doomed, left)
	}

	// The Supervisor deletes the service's vSphere Namespace, with the registration in it.
	going := map[string]bool{}
	for _, ns := range inv.namespaces {
		if state, _ := a.namespaceAfterUninstall(ctx, ns.name, removeService); state == namespaceGoing {
			going[ns.name] = true
		}
	}

	if _, err := fromVCenter(); err != nil {
		return err
	}

	// Everything again: what is left now is what the remove leaves.
	a.con.Info("Checking what is left of %s", product)
	if err := a.look(ctx, s); err != nil {
		return err
	}
	inv = a.read(ctx)
	var remains []string
	add := func(format string, args ...any) { remains = append(remains, fmt.Sprintf(format, args...)) }
	still := func(t thing) {
		why := "still there"
		if reason := left[t.path]; reason != "" {
			why = reason
		}
		add("%s: %s", t.where(), why)
	}
	if a.service != nil {
		add("the service %s on Supervisor %s: still there (%s)", a.service.name, s.name, a.service.status)
	}
	for _, ns := range inv.namespaces {
		if going[ns.name] {
			add("the service's vSphere Namespace %s: the Supervisor is still deleting it, after %d minutes", ns.name, namespaceEndTries*5/60)
		}
	}
	for _, t := range slices.Concat(inv.registration, inv.repos, inv.aris, inv.installs) {
		if !going[t.namespace] { // what is in a vSphere Namespace that is going is said with it
			still(t)
		}
	}
	for _, t := range inv.strays {
		add("%s: where neither way puts the add-on's registration, so --remove leaves it: delete it by hand", t.where())
	}
	// What this run found only now, and no question covered: said, and left for the next run.
	later := ""
	if !agreed {
		later = ": found only on this run's second look, so not deleted: run --remove again, which asks"
	}
	for _, c := range inv.clusters {
		if c.addon != nil {
			add("%s: VKS has not taken the add-on off cluster %s", c.addon.where(), c.name)
		}
		for _, t := range []*thing{c.config, c.settings} {
			switch {
			case t == nil:
			case later != "":
				add("%s%s", t.where(), later)
			case c.addon != nil && left[t.path] == "":
				add("%s: kept while cluster %s has its ClusterAddon", t.where(), c.name)
			default:
				still(*t)
			}
		}
	}
	for _, t := range append(slices.Clone(inv.pods), inv.configMaps...) {
		if later != "" {
			add("%s%s", t.where(), later)
		} else {
			still(t)
		}
	}
	for _, line := range inv.unread {
		add("%s (could not be read, so it could not be checked)", line)
	}
	kept := ""
	switch {
	case inv.catalogWhy != "":
		add("vCenter's Supervisor Services: could not be read, so not checked: %s", inv.catalogWhy)
	default:
		for _, entry := range inv.catalog {
			switch {
			case len(others[entry.name]) > 0:
				kept = fmt.Sprintf("; vCenter keeps the service %s, which Supervisor %s has", entry.name, strings.Join(others[entry.name], ", "))
			case a.o.keepService:
				kept = fmt.Sprintf("; vCenter keeps the service %s and its versions (--keep-service)", entry.name)
			default:
				add("the service %s in vCenter: still there", entry.name)
			}
		}
	}

	for _, ns := range inv.namespaces {
		if !going[ns.name] {
			a.con.Note("The Supervisor keeps the service's vSphere Namespace, %s", ns.name)
		}
	}
	if len(inv.vks) > 0 {
		a.con.Note("VKS's own objects for the add-on, which only VKS deletes, and does within minutes: %s", strings.Join(inv.vks, ", "))
	}
	if len(inv.vcenters) > 0 {
		a.con.Note("vCenter's own objects for the service, which only vCenter deletes: %s", strings.Join(inv.vcenters, ", "))
	}
	if inv.images > 0 {
		a.con.Note("The Supervisor's own objects for the images toolboxes pulled, which only it deletes: %s", plural(inv.images, "image"))
	}
	showApart(a.con, inv)
	for _, line := range inv.skipped {
		a.con.Note("Could not be read (not VKS Terminal's own): %s", line)
	}
	a.con.Note("Not read: what the add-on made inside each cluster. VKS takes it out of a cluster before it deletes the cluster's ClusterAddon.")
	a.unfinished.set("") // what is left is said here, and what to run
	if len(remains) > 0 {
		a.con.Info("Not everything is removed. Left:")
		for _, line := range remains {
			a.con.Note("%s", line)
		}
		return errors.New("could not remove everything (a toolbox pod can still hold its user's tokens): once the cause is fixed, " +
			"or the Supervisor answers again, run --remove again")
	}
	where := "in vCenter or on Supervisor " + s.name
	if kept != "" {
		where = "on Supervisor " + s.name
	}
	fmt.Fprintf(a.stdout, "Removed: nothing of %s is left %s%s\n", product, where, kept)
	return nil
}

// losses is what a remove that leaves neither way costs, for its question: users is their toolboxes
// now. It is said whatever is there now: a toolbox made before the remove ends goes too.
func losses(users string) string {
	now := "none now, and one made before this ends goes too"
	if users != "" {
		now = users
	}
	return "This stops every user's running toolbox work and permanently deletes the files in their toolboxes (" + now + "): back up anything needed first. " +
		"It also removes the add-on's settings for each cluster, custom group bindings included; a reinstall does not restore them."
}

// steps is what a run will do, for a question: "this, that, then the last".
func steps(parts []string) string {
	if n := len(parts); n > 1 {
		return strings.Join(parts[:n-1], ", ") + ", then " + parts[n-1]
	}
	return strings.Join(parts, "")
}

// nowHave is how many clusters have something of the add-on now, for a question.
func nowHave(n int) string {
	switch n {
	case 0:
		return "none has it now"
	case 1:
		return "1 has it now"
	}
	return fmt.Sprintf("%d have it now", n)
}

// uninstall takes the Supervisor Service off the Supervisor, and waits until vCenter says it is
// gone.
func (a *addon) uninstall(ctx context.Context, s supervisor, svc string) error {
	on := "/supervisors/" + s.id + "/supervisor-services/" + svc
	a.con.Info("Uninstalling the service from the Supervisor")
	a.refusing("vCenter refused the uninstall")
	if _, rc := a.vcapi(ctx, http.MethodDelete, on, nil, false); rc != 0 {
		return errSaid
	}
	gone, err := a.poll(ctx, 90, 10*time.Second, func() (bool, error) {
		a.refusing("reading the service on the Supervisor from vCenter")
		has, err := exists(a.vcapi(ctx, http.MethodGet, on, nil, true))
		return !has, err
	})
	if err != nil {
		return err
	}
	if !gone {
		return errors.New("the service is still on the Supervisor after 15 minutes")
	}
	a.con.Note("uninstalled")
	return nil
}

// deleteFromCatalog deletes a service and its versions from vCenter's Supervisor Services. stays is
// whether vCenter has it still: it has said why, then.
func (a *addon) deleteFromCatalog(ctx context.Context, svc, what string) (stays bool, err error) {
	in := "/supervisor-services/" + svc
	a.con.Info("Deleting %s from vCenter", what)
	a.refusing("reading the versions of the service " + svc + " from vCenter")
	body, rc := a.vcapi(ctx, http.MethodGet, in+"/versions", nil, false)
	if rc != 0 {
		return false, errSaid
	}
	// A version, and the service, can be deleted once deactivated; one that is deactivated already
	// refuses that, which does not matter, and is not said.
	deactivate := func(path string) {
		said := a.stderr
		a.stderr = io.Discard
		a.vcapi(ctx, http.MethodPatch, path+"?action=deactivate", nil, false)
		a.stderr = said
	}
	versions, _ := doc.Parse(body)
	list, isList := versions.([]any)
	if !isList {
		return false, fmt.Errorf("vCenter's list of the versions of the service %s came in a form this installer cannot read: the service is not deleted", svc)
	}
	for _, item := range list {
		v := doc.Text(doc.At(item, "version"))
		if !release.Semver.MatchString(v) {
			return false, fmt.Errorf("vCenter's list of the versions of the service %s has one that is no version: the service is not deleted", svc)
		}
		deactivate(in + "/versions/" + v)
		a.refusing("vCenter refused to delete version " + v + " of the service " + svc)
		a.vcapi(ctx, http.MethodDelete, in+"/versions/"+v, nil, true)
	}
	deactivate(in)
	a.refusing("vCenter refused to delete the service " + svc)
	a.vcapi(ctx, http.MethodDelete, in, nil, true)
	a.refusing("reading the service " + svc + " from vCenter")
	return exists(a.vcapi(ctx, http.MethodGet, in, nil, true))
}

// removeRegistration deletes the per-vSphere-Namespace way: the AddonInstalls, then the
// registration. Each is the object look read, and no other of its name: see gone.
func (a *addon) removeRegistration(ctx context.Context) error {
	a.con.Info("Deleting the add-on's registration from the Supervisor, each AddonInstall first")
	for _, install := range a.installs {
		namespace, name, _ := strings.Cut(install, "/")
		if err := a.gone(ctx, addonsPath("addoninstalls", namespace, name)); err != nil {
			return err
		}
		a.con.Note("deleted AddonInstall %s", install)
	}
	for _, ari := range a.aris {
		if err := a.gone(ctx, addonsPath("addonrepositoryinstalls", public, ari)); err != nil {
			return err
		}
		a.con.Note("deleted AddonRepositoryInstall %s", ari)
	}
	// VKS refuses to delete an AddonRepository while its AddonRepositoryInstall exists, which it
	// does until VKS has finished with it.
	for _, ari := range a.aris {
		gone, err := a.poll(ctx, 60, 5*time.Second, func() (bool, error) {
			a.refusing("reading AddonRepositoryInstall " + ari + " on the Supervisor")
			has, err := exists(a.svapi(ctx, http.MethodGet, addonsPath("addonrepositoryinstalls", public, ari), nil, "", true))
			return !has, err
		})
		if err != nil {
			return err
		}
		if !gone {
			a.unfinished.set("") // what follows says it
			return fmt.Errorf("AddonRepositoryInstall %s is still there after 5 minutes: run --remove again later", ari)
		}
	}
	for _, reg := range a.regs {
		if err := a.gone(ctx, addonsPath("addonrepositories", public, reg)); err != nil {
			return err
		}
		a.con.Note("deleted AddonRepository %s", reg)
	}
	a.regs, a.aris, a.installs = nil, nil, nil
	return nil
}

// deleteOptions is the body of a delete of the object with that UID, and of no other: if another
// object has its name by now, the Supervisor refuses (HTTP 409), and deletes nothing.
func deleteOptions(uid string) []byte {
	return compact(map[string]any{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": map[string]any{"uid": uid}})
}

// gone deletes an object of the add-on's registration that look read, unless it is gone already.
func (a *addon) gone(ctx context.Context, path string) error {
	what := strings.TrimPrefix(path, addons+"/")
	id := a.uids[path]
	if id == "" {
		return fmt.Errorf("the Supervisor gave no UID for %s, so it cannot be told from another of its name: not deleted", what)
	}
	a.refusing("the Supervisor refused to delete " + what)
	if _, rc := a.svapi(ctx, http.MethodDelete, path, deleteOptions(id), "", true); rc == 1 {
		return errSaid
	}
	return nil
}

// What became of the delete of a thing.
type deleted int

const (
	deletedGone     deleted = iota // it is not there
	deletedGoing                   // the Supervisor took the delete
	deletedOther                   // another object has its name now: the one read is gone, and that one stays
	deletedNoAnswer                // the Supervisor did not answer
	deletedRefused                 // the Supervisor refused, or the thing has no UID to delete it by
)

// deleteOne asks the Supervisor to delete t: the object that was read, by its UID, and never
// another that has its name by now. why is why it is there still.
func (a *addon) deleteOne(ctx context.Context, t thing) (state deleted, why string) {
	if t.uid == "" {
		return deletedRefused, "the Supervisor gave no UID for it, so it cannot be told from another of its name: not deleted"
	}
	got := call(ctx, a.svc, http.MethodDelete, "https://"+a.sv+t.path,
		map[string]string{"Authorization": "Bearer " + a.token, "Content-Type": "application/json"}, append(deleteOptions(t.uid), '\n'))
	switch {
	case got.Code == http.StatusNotFound:
		return deletedGone, ""
	case got.Code == http.StatusConflict:
		return deletedOther, another
	case got.ok():
		return deletedGoing, "still being deleted"
	case got.Code == 0:
		return deletedNoAnswer, string(got.Body)
	}
	return deletedRefused, strings.TrimSpace(fmt.Sprintf("HTTP %03d %s", got.Code, refusal(got.Body)))
}

// another is why a thing of that name is there after the one this run read is gone.
const another = "another object has this name now, made after this run read what to delete, so it is not deleted"

// deleteThings deletes things of the Supervisor's, and waits until they are gone: five minutes at
// most, and not at all for what the Supervisor refuses. Each is asked for once, by its UID; from
// then on it is only read, until a 404 says that it is gone, or its name is another object's. Why
// one is left goes into left, by its path.
func (a *addon) deleteThings(ctx context.Context, things []thing, left map[string]string) {
	asked := map[string]bool{} // by path: the Supervisor took the delete
	// Five minutes, however long the Supervisor takes to answer.
	reading := a.limit(60, 5*time.Second)
	for len(things) > 0 {
		var waiting []thing
		for _, t := range things {
			if !asked[t.path] {
				switch state, why := a.deleteOne(ctx, t); state {
				case deletedGone:
					delete(left, t.path)
				case deletedGoing:
					asked[t.path], left[t.path] = true, why
					waiting = append(waiting, t)
				case deletedNoAnswer:
					left[t.path] = why
					waiting = append(waiting, t)
				default:
					left[t.path] = why
				}
				continue
			}
			body, missing, why := a.fromSupervisor(ctx, t.path, "")
			switch value, _ := doc.Parse(body); {
			case missing:
				delete(left, t.path)
			case why != "":
				left[t.path] = why
				waiting = append(waiting, t)
			case uid(value) != t.uid:
				left[t.path] = another
			default:
				left[t.path] = "still being deleted"
				waiting = append(waiting, t)
			}
		}
		things = waiting
		if len(things) == 0 || ctx.Err() != nil || !reading.again() {
			return
		}
		a.wait(reading.pause)
	}
}

// What the Supervisor says of a vSphere Namespace.
type namespaceState int

const (
	namespaceThere   namespaceState = iota // there, and not being deleted
	namespaceGoing                         // there, and being deleted
	namespaceGone                          // not there
	namespaceUnknown                       // the Supervisor did not say
)

// namespaceNow is what the Supervisor says of ns now; why is why it did not say. If it does not
// let this user read the vSphere Namespace by its name, the list says as much.
func (a *addon) namespaceNow(ctx context.Context, ns string) (state namespaceState, why string) {
	stateOf := func(object any) namespaceState {
		if going(object) || doc.Text(doc.At(object, "status", "phase")) == "Terminating" {
			return namespaceGoing
		}
		return namespaceThere
	}
	body, missing, why := a.fromSupervisor(ctx, "/api/v1/namespaces/"+ns, "")
	if missing {
		return namespaceGone, ""
	}
	if value, ok := doc.Parse(body); why == "" && ok && name(value) == ns {
		return stateOf(value), ""
	}
	all, listWhy := a.items(ctx, "/api/v1/namespaces", namesOnly)
	if listWhy != "" {
		if why == "" {
			why = listWhy
		}
		return namespaceUnknown, why
	}
	for _, item := range all {
		if name(item) == ns {
			return stateOf(item), ""
		}
	}
	return namespaceGone, ""
}

// How long --remove waits for the Supervisor to start deleting the service's vSphere Namespace
// once the service is uninstalled, and then to finish: tries, 5 seconds apart.
const (
	namespaceStartTries = 12
	namespaceEndTries   = 120
)

// namespaceAfterUninstall is what becomes of the service's vSphere Namespace. A Supervisor deletes
// it, with everything in it, once the service is uninstalled: it starts a while after vCenter says
// that the service is gone. So this waits: a minute for the deletion to start, if uninstalled says
// that this run uninstalled the service, and ten for it to end.
func (a *addon) namespaceAfterUninstall(ctx context.Context, ns string, uninstalled bool) (state namespaceState, why string) {
	said := false
	// Each wait is limited by its tries, and by the time they add up to: a Supervisor that is slow
	// to answer does not stretch it.
	start, end := a.limit(namespaceStartTries, 5*time.Second), a.limit(namespaceEndTries, 5*time.Second)
	for {
		state, why = a.namespaceNow(ctx, ns)
		switch {
		case ctx.Err() != nil:
			return state, why
		case state == namespaceThere && uninstalled && start.again():
		case state == namespaceGoing && end.again():
		default:
			return state, why
		}
		if !said {
			a.con.Info("Waiting for the Supervisor to delete the service's vSphere Namespace, %s", ns)
			said = true
		}
		a.wait(5 * time.Second)
	}
}
