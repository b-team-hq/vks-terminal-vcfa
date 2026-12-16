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
var errChangedNothing = errors.New("Changed nothing.")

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
			"Changed nothing: keep it, or take it off first with --remove.", s.name, a.summary())
	}
	svc, ver := servicePackage(a.file)
	if !serviceName.MatchString(svc) || !release.Semver.MatchString(ver) {
		return fmt.Errorf("%s is not VKS Terminal's Supervisor Service", a.fileName)
	}
	var cur, curVer, curStatus string
	if a.service != nil {
		cur, curVer, curStatus = a.service.name, a.service.version, a.service.status
	}
	if cur == svc && curVer == ver {
		if curStatus == "ERROR" {
			return fmt.Errorf("Supervisor %s has %s %s in ERROR; the vSphere Client says why (Supervisor Management > Services). "+
				"Take it off with --remove, then install it again.", s.name, svc, ver)
		}
		a.con.Info("Supervisor %s has %s %s already (%s)", s.name, svc, ver, curStatus)
		return nil
	}
	if cur != "" && cur != svc {
		return fmt.Errorf("Supervisor %s has another VKS Terminal Supervisor Service, %s: take it off first with --remove", s.name, cur)
	}
	// vCenter refuses to move a service to an older version, but only once it has that version.
	if cur != "" && older(ver, curVer) {
		return fmt.Errorf("Supervisor %s has %s %s, newer than this release's %s. Changed nothing.", s.name, svc, curVer, ver)
	}
	a.con.Say("VKS Terminal's Supervisor Service is not signed: vCenter installs it as unverified. It holds no container images, only the add-on's registration and one AddonInstall.")
	question := fmt.Sprintf("Install %s %s on Supervisor %s, as unverified?", svc, ver, s.name)
	if cur != "" {
		question = fmt.Sprintf("Upgrade %s on Supervisor %s from %s to %s, as unverified?", svc, s.name, curVer, ver)
	}
	if yes, err := a.con.Ask(question); err != nil {
		return err
	} else if !yes {
		return errChangedNothing
	}
	if err := a.catalog(ctx, svc, ver); err != nil {
		return err
	}
	on := "/supervisors/" + s.id + "/supervisor-services"
	if cur != "" {
		body := fmt.Sprintf(`{"version":%s,"accept_unverified_service":true}`, compact(ver))
		if rc := a.place(ctx, http.MethodPut, on+"/"+svc, []byte(body)); rc != 0 {
			return fmt.Errorf("vCenter did not upgrade %s", svc)
		}
	} else {
		body := fmt.Sprintf(`{"supervisor_service":%s,"version":%s,"accept_unverified_service":true}`, compact(svc), compact(ver))
		if rc := a.place(ctx, http.MethodPost, on, []byte(body)); rc != 0 {
			return fmt.Errorf("vCenter did not install %s", svc)
		}
	}
	var state, notes string
	configured, err := a.poll(ctx, 60, 10*time.Second, func() (bool, error) {
		var err error
		state, notes, err = a.configured(ctx, on+"/"+svc, svc)
		return state == "CONFIGURED", err
	})
	if err != nil {
		return err
	}
	if !configured {
		if state == "" {
			state = "not configured"
		}
		return fmt.Errorf("%s on Supervisor %s is %s after 10 minutes%s", svc, s.name, state, after(": ", notes))
	}
	a.con.Info("Supervisor %s has %s %s. VKS reads the add-on's catalog within minutes; then every VKS cluster gets the add-on, except one labelled vks-terminal=disabled.",
		s.name, svc, ver)
	return nil
}

// What vCenter says when it refuses to install a service because it is not ready for it yet ("Failed
// to create Supervisor Service (...) version (...) on cluster (...). The service account is not
// ready. Please try again later."), and how often the request is sent again then, 10 seconds apart.
const (
	accountNotReady = "The service account is not ready"
	notReadyTries   = 30
)

// place sends the request that installs the service on the Supervisor, or upgrades it there, and
// gives what reply gives for its answer. A vCenter that was given the service only a moment ago can
// refuse it for a while, and says to try again later: that is done here, and said once.
func (a *addon) place(ctx context.Context, method, path string, body []byte) int {
	for tries := 0; ; tries++ {
		what, got := a.ask(ctx, a.vc, map[string]string{"vmware-api-session-id": a.session}, method,
			"https://"+a.o.vcenter+management+path, body, "")
		if got.ok() || !bytes.Contains(got.Body, []byte(accountNotReady)) || tries == notReadyTries || ctx.Err() != nil {
			_, rc := a.reply(what, got, false)
			return rc
		}
		if tries == 0 {
			a.con.Note("vCenter is not ready to install the service yet (its service account): trying again every 10 s, for %d minutes at most",
				notReadyTries*10/60)
		}
		a.wait(10 * time.Second)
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
// short leaves them deactivated).
func (a *addon) catalog(ctx context.Context, svc, ver string) error {
	path := "/supervisor-services/" + svc
	content := compact(base64.StdEncoding.EncodeToString(a.file))
	add := func(path, body string) error {
		a.con.Info("Adding %s %s to vCenter's Supervisor Services", svc, ver)
		if _, rc := a.vcapi(ctx, http.MethodPost, path, []byte(body), false); rc != 0 {
			return fmt.Errorf("vCenter did not take %s %s", svc, ver)
		}
		return nil
	}
	if has, err := exists(a.vcapi(ctx, http.MethodGet, path, nil, true)); err != nil {
		return err
	} else if !has {
		return add("/supervisor-services", fmt.Sprintf(`{"carvel_spec":{"version_spec":{"content":%s}}}`, content))
	}
	if err := a.active(ctx, path); err != nil {
		return err
	}
	if has, err := exists(a.vcapi(ctx, http.MethodGet, path+"/versions/"+ver, nil, true)); err != nil {
		return err
	} else if !has {
		return add(path+"/versions", fmt.Sprintf(`{"carvel_spec":{"content":%s}}`, content))
	}
	return a.active(ctx, path+"/versions/"+ver)
}

// active activates the service, or a version of it, at path in vCenter's catalog, if it is
// deactivated.
func (a *addon) active(ctx context.Context, path string) error {
	body, _ := a.vcapi(ctx, http.MethodGet, path, nil, false)
	value, _ := doc.Parse(body)
	if doc.Text(doc.At(value, "state")) != "DEACTIVATED" {
		return nil
	}
	if _, rc := a.vcapi(ctx, http.MethodPatch, path+"?action=activate", nil, false); rc != 0 {
		return fmt.Errorf("vCenter did not activate %s", strings.TrimPrefix(path, "/supervisor-services/"))
	}
	return nil
}

// configured is the state of the service on the Supervisor, and what vCenter notes about it. A
// service in ERROR ends the run. vCenter does not find a service that it has just been told to
// install, for a moment: that is the service not configured yet, and nothing to say.
func (a *addon) configured(ctx context.Context, path, svc string) (state, notes string, err error) {
	body, _ := a.vcapi(ctx, http.MethodGet, path, nil, true)
	value, _ := doc.Parse(body)
	state = doc.Text(doc.At(value, "config_status"))
	var messages []string
	for _, message := range doc.List(doc.At(value, "messages")) {
		messages = append(messages, doc.Text(doc.At(message, "default_message")))
	}
	notes = strings.Join(messages, "; ")
	if state == "ERROR" {
		return state, notes, fmt.Errorf("%s is in ERROR on the Supervisor%s", svc, after(": ", notes))
	}
	return state, notes, nil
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
		return fmt.Errorf("Supervisor %s has the Supervisor Service %s, and a Supervisor has one way only. Changed nothing: "+
			"keep it (a cluster labelled vks-terminal=disabled is left out), or take it off first with --remove.", s.name, a.service.name)
	}
	var fresh []string // the vSphere Namespaces to turn it on in, which have no AddonInstall yet
	for _, ns := range a.o.enables {
		if has, err := exists(a.svapi(ctx, http.MethodGet, "/api/v1/namespaces/"+ns, nil, "", true)); err != nil {
			return err
		} else if !has {
			return fmt.Errorf("Supervisor %s has no vSphere Namespace %s. Changed nothing.", s.name, ns)
		}
		if !slices.ContainsFunc(a.installs, func(install string) bool { return strings.HasPrefix(install, ns+"/") }) {
			fresh = append(fresh, ns)
		}
	}
	register := len(a.regs) == 0 || len(a.aris) == 0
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
					"Changed nothing: take it off with --remove, then run this again.", s.name, oneline(a.regs))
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
		return nil
	}
	var question string
	switch {
	case register && len(fresh) > 0:
		question = fmt.Sprintf("Register the add-on on Supervisor %s, and add its AddonInstall in %s?", s.name, strings.Join(fresh, " "))
	case register:
		question = fmt.Sprintf("Register the add-on on Supervisor %s?", s.name)
	default:
		question = fmt.Sprintf("Add the add-on's AddonInstall in %s, on Supervisor %s?", strings.Join(fresh, " "), s.name)
	}
	if yes, err := a.con.Ask(question); err != nil {
		return err
	} else if !yes {
		return errChangedNothing
	}
	for _, d := range docs {
		plural := "addonrepositoryinstalls"
		if d.kind == "AddonRepository" {
			plural = "addonrepositories"
		}
		at := addons + "/namespaces/" + public + "/" + plural
		if has, err := exists(a.svapi(ctx, http.MethodGet, at+"/"+d.name, nil, "", true)); err != nil {
			return err
		} else if has {
			a.con.Info("%s %s is there already", d.kind, d.name)
			continue
		}
		a.con.Info("Creating %s %s in %s", d.kind, d.name, public)
		if _, rc := a.svapi(ctx, http.MethodPost, at, []byte(d.text), "application/yaml", false); rc != 0 {
			return fmt.Errorf("could not create %s %s", d.kind, d.name)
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
			return fmt.Errorf("VKS lists no %s after 10 minutes. The registration is in place, without AddonInstalls: run this again later.", none)
		}
	}
	for _, ns := range fresh {
		// The same AddonInstall as vsphere-namespace/addoninstall.yaml.
		a.con.Info("Turning the add-on on in vSphere Namespace %s, for its clusters labelled vks-terminal=enabled", ns)
		body := fmt.Sprintf(addonInstall, compact(ns))
		if _, rc := a.svapi(ctx, http.MethodPost, addons+"/namespaces/"+ns+"/addoninstalls", []byte(body), "", false); rc != 0 {
			return fmt.Errorf("could not create the AddonInstall in %s", ns)
		}
	}
	a.con.Info("Supervisor %s offers the add-on. Turn it on per vSphere Namespace with --per-namespace --enable NAMESPACE, "+
		"and per cluster with: kubectl label cluster CLUSTER vks-terminal=enabled", s.name)
	return nil
}

// listed is whether VKS lists release (or, without one, any release of the add-on).
func (a *addon) listed(ctx context.Context, release string) bool {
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

// --- Remove whichever way the Supervisor has ---------------------------------------------------------

func (a *addon) remove(ctx context.Context, s supervisor) error {
	a.removed = false
	if a.service == nil && !a.perNamespaceWay() {
		a.con.Info("Supervisor %s has neither way: nothing to remove", s.name)
	}
	if a.service != nil {
		if err := a.removeService(ctx, s); err != nil {
			return err
		}
	}
	if a.perNamespaceWay() {
		return a.removeRegistration(ctx, s)
	}
	return nil
}

func (a *addon) removeService(ctx context.Context, s supervisor) error {
	svc, ver := a.service.name, a.service.version
	where := "every cluster"
	if a.perNamespaceWay() {
		where = "every cluster that no vSphere Namespace's AddonInstall selects"
	}
	if yes, err := a.con.Ask(fmt.Sprintf("Take the Supervisor Service %s %s off Supervisor %s? The add-on comes off %s.", svc, ver, s.name, where)); err != nil {
		return err
	} else if !yes {
		if !a.perNamespaceWay() {
			return errChangedNothing
		}
		a.con.Info("Kept %s", svc)
		return nil
	}
	on := "/supervisors/" + s.id + "/supervisor-services/" + svc
	if _, rc := a.vcapi(ctx, http.MethodDelete, on, nil, false); rc != 0 {
		return fmt.Errorf("vCenter did not remove %s", svc)
	}
	gone, err := a.poll(ctx, 60, 10*time.Second, func() (bool, error) {
		has, err := exists(a.vcapi(ctx, http.MethodGet, on, nil, true))
		return !has, err
	})
	if err != nil {
		return err
	}
	if !gone {
		return fmt.Errorf("%s is still on Supervisor %s after 10 minutes", svc, s.name)
	}
	a.removed = true
	a.con.Info("Removed %s from Supervisor %s", svc, s.name)
	// vCenter's catalog keeps the service while another Supervisor has it.
	body, rc := a.vcapi(ctx, http.MethodGet, "/supervisors/summaries", nil, false)
	if rc != 0 {
		return errSaid
	}
	list, _ := doc.Parse(body)
	for _, item := range doc.List(doc.At(list, "items")) {
		body, rc := a.vcapi(ctx, http.MethodGet, "/supervisors/"+doc.Text(doc.At(item, "supervisor"))+"/supervisor-services", nil, false)
		if rc != 0 {
			return errSaid
		}
		services, _ := doc.Parse(body)
		for _, service := range doc.List(doc.At(services, "supervisor_services")) {
			if doc.Text(doc.At(service, "supervisor_service")) == svc {
				return nil
			}
		}
	}
	in := "/supervisor-services/" + svc
	if body, rc = a.vcapi(ctx, http.MethodGet, in+"/versions", nil, false); rc != 0 {
		return errSaid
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
	for _, item := range doc.List(versions) {
		v := doc.Text(doc.At(item, "version"))
		deactivate(in + "/versions/" + v)
		a.vcapi(ctx, http.MethodDelete, in+"/versions/"+v, nil, false)
	}
	deactivate(in)
	if _, rc := a.vcapi(ctx, http.MethodDelete, in, nil, false); rc == 0 {
		a.con.Info("Removed %s from vCenter's Supervisor Services", svc)
	} else {
		a.con.Say(fmt.Sprintf("%s: vCenter kept %s in its Supervisor Services; the vSphere Client can remove it", me, svc))
	}
	return nil
}

func (a *addon) removeRegistration(ctx context.Context, s supervisor) error {
	a.con.Say(fmt.Sprintf("Supervisor %s has the per-vSphere-Namespace way: %s.", s.name, a.summary()))
	if yes, err := a.con.Ask("Delete these? Each AddonInstall takes the add-on off its vSphere Namespace's clusters."); err != nil {
		return err
	} else if !yes {
		if a.removed {
			return errors.New("Changed nothing more.")
		}
		return errChangedNothing
	}
	for _, install := range a.installs {
		namespace, name, _ := strings.Cut(install, "/")
		if err := a.gone(ctx, addons+"/namespaces/"+namespace+"/addoninstalls/"+name); err != nil {
			return err
		}
		a.con.Info("Deleted AddonInstall %s", install)
	}
	for _, ari := range a.aris {
		if err := a.gone(ctx, addons+"/namespaces/"+public+"/addonrepositoryinstalls/"+ari); err != nil {
			return err
		}
		a.con.Info("Deleted AddonRepositoryInstall %s", ari)
	}
	// VKS refuses to delete an AddonRepository while its AddonRepositoryInstall exists, which it
	// does until VKS has finished with it.
	for _, ari := range a.aris {
		gone, err := a.poll(ctx, 60, 5*time.Second, func() (bool, error) {
			has, err := exists(a.svapi(ctx, http.MethodGet, addons+"/namespaces/"+public+"/addonrepositoryinstalls/"+ari, nil, "", true))
			return !has, err
		})
		if err != nil {
			return err
		}
		if !gone {
			return fmt.Errorf("AddonRepositoryInstall %s is still there after 5 minutes: run --remove again later", ari)
		}
	}
	for _, reg := range a.regs {
		if err := a.gone(ctx, addons+"/namespaces/"+public+"/addonrepositories/"+reg); err != nil {
			return err
		}
		a.con.Info("Deleted AddonRepository %s", reg)
	}
	return nil
}

// gone deletes a Supervisor object, unless it is gone already.
func (a *addon) gone(ctx context.Context, path string) error {
	if _, rc := a.svapi(ctx, http.MethodDelete, path, nil, "", true); rc == 1 {
		return fmt.Errorf("could not delete %s", strings.TrimPrefix(path, addons+"/"))
	}
	return nil
}
