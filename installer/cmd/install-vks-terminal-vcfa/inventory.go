// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/doc"
)

// --- What is there: the inventory --status shows, an install ends with, and --remove checks ---------
//
// The add-on leaves things in five places. VKS Terminal's own are what an install makes and a
// remove must leave nothing of: the Supervisor Service in vCenter and on the Supervisor, the
// add-on's registration (an AddonRepository, its AddonRepositoryInstall and AddonInstalls), each
// cluster's ClusterAddon, AddonConfig and settings ConfigMap, and users' toolboxes. VKS makes
// objects of its own from the add-on's catalog, vCenter makes some for the service, and the
// Supervisor one for each image a toolbox pulled: those are shown apart, and are theirs to delete.
// What the add-on makes inside a cluster is not read: that would take each cluster's administrator
// credentials. VKS takes it out of a cluster before it deletes the cluster's ClusterAddon.

const (
	addonName    = "vks-terminal"
	addonLabel   = "addon.kubernetes.vmware.com/addon-name"
	clusterLabel = "cluster.x-k8s.io/cluster-name"
	// An AddonConfig with this annotation goes with its cluster's ClusterAddon; one without it stays.
	deletedWith = "clusteraddon.addons.kubernetes.vmware.com/owned-for-deletion"

	clusterGroup    = "cluster.x-k8s.io"
	imageGroup      = "imagecontroller.vmware.com"
	packageInstalls = "/apis/packaging.carvel.dev/v1alpha1"
	packages        = "/apis/data.packaging.carvel.dev/v1alpha1"
	// Where vCenter keeps what it makes for a Supervisor Service.
	services = "vmware-system-supervisor-services"
	// The add-on's label: on users' toolboxes, pods and ConfigMaps, which the page lists by it, and,
	// from the add-on's own template, on a cluster's settings ConfigMap. So it finds candidates
	// only: see toolbox.
	nameLabel    = "app.kubernetes.io/name"
	toolboxQuery = "?labelSelector=app.kubernetes.io%2Fname%3Dvks-terminal"
	// What else the page gives each toolbox: its own name, the cluster it is for, and its user.
	instanceLabel       = "app.kubernetes.io/instance"
	toolboxClusterLabel = "vks-terminal/cluster"
	toolboxUser         = "vks-terminal/user"
	// A list of names and labels only, for a type that a Supervisor can have thousands of.
	namesOnly = "application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1"
)

// The label a Supervisor gives the vSphere Namespace it makes for a Supervisor Service: the first
// part of the service's name.
const serviceLabel = "appplatform.vmware.com/serviceId"

// madeFor is whether a Supervisor or vCenter named something for this product's Supervisor
// Service: prefix, the first part of the service's name, and what tells it from others of that
// name (five characters on VCF 9.1; a cluster's ID before). VKS Terminal for vCenter's service is
// vks-terminal-vcenter, another product's, which a Supervisor can have beside this one.
func madeFor(prefix, name string) bool {
	rest, ok := strings.CutPrefix(name, prefix+addonName+"-")
	return ok && rest != "" && rest != "vcenter" && !strings.HasPrefix(rest, "vcenter-")
}

// serviceNamespace is whether a vSphere Namespace is, by its name, the service's own.
func serviceNamespace(name string) bool { return madeFor("svc-", name) }

// serviceAccount is whether a ServiceAccount is, by its name, the one vCenter made for the service.
func serviceAccount(name string) bool { return madeFor("sa-", name) }

// thing is one object of the Supervisor's, as the inventory shows it.
type thing struct {
	kind, namespace, name string
	uid                   string // which object of that name it is: a delete is of this one, and never of another made under its name
	path                  string // in the Supervisor's Kubernetes API
	state                 string // what it says of itself, as Ready or "not Ready: why"; empty if it says nothing
	ready                 bool   // whether that is what an install leaves
	going                 bool   // being deleted
}

// String is the thing as a line names it: its kind, its name, and what it says of itself.
func (t thing) String() string {
	text := t.kind + " " + t.name
	switch {
	case t.going:
		text += " (being deleted)"
	case t.state != "":
		text += " (" + t.state + ")"
	}
	return text
}

// says is what the thing says of itself, or that it is being deleted; empty if it says nothing.
func (t thing) says() string {
	if t.going {
		return "being deleted"
	}
	return t.state
}

// where is the thing with its namespace, for a line that stands alone.
func (t thing) where() string { return t.kind + " " + t.namespace + "/" + t.name }

// cluster is a VKS cluster, and what it has of the add-on.
type cluster struct {
	namespace, name string
	listed          bool   // whether the Supervisor lists the cluster; false for one that only an object is named for
	label           string // its vks-terminal label; empty if it has none
	unready         string // why it has no add-on yet, as far as the cluster says; empty if it is provisioned
	deleting        bool   // being deleted: VKS takes the add-on off it, and an install does not wait for it
	selected        bool   // whether an AddonInstall of the add-on selects it
	pinned          string // the release that AddonInstall pins; empty if it pins none
	addon           *thing // its ClusterAddon
	release         string // the release the ClusterAddon names
	config          *thing // its AddonConfig
	kept            bool   // whether the AddonConfig stays when the ClusterAddon goes
	settings        *thing // its settings ConfigMap, which the page reads
	settingsVersion string // the add-on's version the settings ConfigMap is of
	settingsWhy     string // why the settings ConfigMap could not be read
	foreign         bool   // whether a ConfigMap of the settings' name is there that is not the add-on's
}

// catalogService is a VKS Terminal Supervisor Service in vCenter's list, with its versions.
type catalogService struct {
	name     string
	versions []string
}

// inventory is what vCenter and a Supervisor have of the add-on.
type inventory struct {
	catalog    []catalogService // in vCenter
	catalogWhy string           // why vCenter's list could not be read; empty if it could

	namespaces   []thing    // the service's vSphere Namespaces
	registration []thing    // the service's AddonRepository, AddonRepositoryInstall and AddonInstall
	repos        []thing    // the per-vSphere-Namespace way's AddonRepositories,
	aris         []thing    // their AddonRepositoryInstalls,
	installs     []thing    // and the AddonInstalls in vSphere Namespaces
	strays       []thing    // the add-on's AddonRepositories and their installs in any other namespace, where no way puts one
	clusters     []*cluster // those that have something of the add-on, or that an AddonInstall selects
	others       int        // the clusters that are neither
	pods         []thing    // users' toolbox pods
	configMaps   []thing    // and their ConfigMaps
	shared       []string   // catalogs that offer the add-on beside other packages: not VKS Terminal's
	unsure       []string   // what is named or labelled like something of VKS Terminal's, and is not shown to be: nobody's to delete here

	vks      []string // VKS's own objects for the add-on, by kind
	vcenters []string // vCenter's own objects for the service, by kind
	images   int      // the Supervisor's image objects of toolbox images

	unread  []string // what of VKS Terminal's own could not be read, and why
	skipped []string // what of the rest could not be read, and why
}

// unknown is what of VKS Terminal's own could not be read, vCenter's list of services included:
// what is not read is not known to be absent, so a remove decides nothing by an inventory that has
// any.
func (inv *inventory) unknown() []string {
	lines := slices.Clone(inv.unread)
	if inv.catalogWhy != "" {
		lines = append(lines, "vCenter's Supervisor Services: "+inv.catalogWhy)
	}
	return lines
}

// --- Reading ---------------------------------------------------------------------------------------

// quiet is a GET that says nothing itself: the answer's body; missing if the answer is a 404; or
// why there is no answer to read.
func (a *addon) quiet(ctx context.Context, client *http.Client, session map[string]string, address, accept string) (body []byte, missing bool, why string) {
	header := map[string]string{}
	for name, value := range session {
		header[name] = value
	}
	if accept != "" {
		header["Accept"] = accept
	}
	got := call(ctx, client, http.MethodGet, address, header, nil)
	switch {
	case got.ok():
		return got.Body, false, ""
	case got.Code == http.StatusNotFound:
		return nil, true, ""
	case got.Code == 0:
		return nil, false, string(got.Body)
	}
	return nil, false, strings.TrimSpace(fmt.Sprintf("HTTP %03d %s", got.Code, refusal(got.Body)))
}

// fromSupervisor is a quiet GET of the Supervisor's Kubernetes API.
func (a *addon) fromSupervisor(ctx context.Context, path, accept string) (body []byte, missing bool, why string) {
	return a.quiet(ctx, a.svc, map[string]string{"Authorization": "Bearer " + a.token}, "https://"+a.sv+path, accept)
}

// items is the objects of a list in the Supervisor's Kubernetes API. A type of another API that
// the Supervisor does not have has none; Kubernetes' own types it always has. why is why the
// Supervisor did not say; it is empty if it did. An answer that is not a list is no answer: what
// cannot be read is not a list of nothing.
func (a *addon) items(ctx context.Context, path, accept string) (items []any, why string) {
	body, missing, why := a.fromSupervisor(ctx, path, accept)
	switch {
	case why != "":
		return nil, why
	case missing && strings.HasPrefix(path, "/api/v1/"):
		return nil, "not found"
	case missing:
		return nil, ""
	}
	items, ok := kubeList(body)
	if !ok {
		return nil, "an answer that is not a list this installer can read"
	}
	return items, ""
}

// kubeList is the objects of a Kubernetes list. ok is false for an answer of another form, and for
// a list with an object that has no name.
func kubeList(body []byte) (items []any, ok bool) {
	value, parsed := doc.Parse(body)
	object, isObject := value.(map[string]any)
	if !parsed || !isObject {
		return nil, false
	}
	switch list := object["items"].(type) {
	case []any:
		items = list
	case nil:
		// A list of nothing may leave its items out, if it says that it is a list.
		if !strings.HasSuffix(doc.Text(object["kind"]), "List") {
			return nil, false
		}
	default:
		return nil, false
	}
	for _, item := range items {
		if name(item) == "" {
			return nil, false
		}
	}
	return items, true
}

// placed is why a list of objects that each have a namespace is not one: an object without it
// cannot be told from another of its name. It is empty if every object has one.
func placed(items []any) string {
	for _, item := range items {
		if namespace(item) == "" {
			return "an answer with an object that has no namespace"
		}
	}
	return ""
}

// groupPath is the path of an API group's preferred version on the Supervisor, as
// /apis/GROUP/VERSION. It is empty if the Supervisor has no such group; why is why it did not say.
func (a *addon) groupPath(ctx context.Context, group string) (path, why string) {
	body, missing, why := a.fromSupervisor(ctx, "/apis/"+group, "")
	if missing || why != "" {
		return "", why
	}
	value, _ := doc.Parse(body)
	if gv := doc.Text(doc.At(value, "preferredVersion", "groupVersion")); strings.HasPrefix(gv, group+"/") {
		return "/apis/" + gv, ""
	}
	return "", "an answer without a version"
}

func name(object any) string      { return doc.Text(doc.At(object, "metadata", "name")) }
func namespace(object any) string { return doc.Text(doc.At(object, "metadata", "namespace")) }
func label(object any, key string) string {
	return doc.Text(doc.At(object, "metadata", "labels", key))
}
func going(object any) bool {
	return doc.Text(doc.At(object, "metadata", "deletionTimestamp")) != ""
}
func uid(object any) string { return doc.Text(doc.At(object, "metadata", "uid")) }

// --- Whose an object is ------------------------------------------------------------------------------
//
// A name or a label of the add-on's does not make an object the add-on's: anyone can give either to
// anything. Each kind is told by what VKS, the add-on's template or the page writes on its own, and
// what has the name or the label without that is shown apart, and is never deleted.

// toolbox is whether a pod or a ConfigMap is a user's toolbox, by everything the page gives one:
// the add-on's label, its own name as its instance, the cluster it is for, <cluster>-toolbox-<user>
// as its name, and its user.
func toolbox(object any) bool {
	n, c := name(object), label(object, toolboxClusterLabel)
	_, user := doc.At(object, "metadata", "annotations", toolboxUser).(string)
	return label(object, nameLabel) == addonName && n != "" && label(object, instanceLabel) == n &&
		c != "" && strings.HasPrefix(n, c+"-toolbox-") && user
}

// settingsOf is whether a ConfigMap named <cluster>-vks-terminal is the add-on's settings for that
// cluster, by what the add-on's template writes: the add-on's version and the toolbox image's
// repository. VKS makes it without an owner, and without the template's labels: if it has those,
// they name the add-on and the cluster, and none says that it is a toolbox.
func settingsOf(object any, cluster string) bool {
	data, _ := doc.At(object, "data").(map[string]any)
	version, _ := data["addonVersion"].(string)
	if _, repository := data["imageRepository"].(string); !repository || !versionText.MatchString(version) {
		return false
	}
	if l := label(object, nameLabel); l != "" && l != addonName {
		return false
	}
	if l := label(object, toolboxClusterLabel); l != "" && l != cluster {
		return false
	}
	return label(object, instanceLabel) == ""
}

// versionText is an add-on's version as a settings ConfigMap has it.
var versionText = regexp.MustCompile(`^[0-9]+[.][0-9]+[.][0-9]+[0-9A-Za-z.+-]*$`)

// configOf is whether an AddonConfig named <cluster>-vks-terminal is the add-on's for that cluster,
// by what VKS writes on one: the add-on's label, a definition of the add-on's, or the cluster's
// ClusterAddon as its owner; and no other cluster's name. One that only has the name is somebody's
// file that VKS never took up, or another add-on's whose name ends the same.
func configOf(object any, cluster string) bool {
	if c := doc.Text(doc.At(object, "spec", "clusterName")); c != "" && c != cluster {
		return false
	}
	if c := label(object, clusterLabel); c != "" && c != cluster {
		return false
	}
	if l := label(object, addonLabel); l != "" {
		return l == addonName
	}
	if strings.HasPrefix(doc.Text(doc.At(object, "spec", "addonConfigDefinitionRef", "name")), addonName+".") {
		return true
	}
	for _, owner := range doc.List(doc.At(object, "metadata", "ownerReferences")) {
		if doc.Text(doc.At(owner, "kind")) == "ClusterAddon" && doc.Text(doc.At(owner, "name")) == cluster+"-"+addonName {
			return true
		}
	}
	return false
}

// clusterAddon is whether a ClusterAddon is the add-on's: it names the add-on, in the namespace VKS
// keeps add-ons in; or, if it names none, VKS's label for it does.
func clusterAddon(object any) bool {
	if named := doc.Text(doc.At(object, "spec", "addonRef", "name")); named != "" {
		in := doc.Text(doc.At(object, "spec", "addonRef", "namespace"))
		return named == addonName && (in == "" || in == public)
	}
	return label(object, addonLabel) == addonName
}

// condition is what an object's condition of that type says: whether it is True, and otherwise
// why, as far as the object says.
func condition(object any, kind string) (is bool, why string) {
	for _, c := range doc.List(doc.At(object, "status", "conditions")) {
		if doc.Text(doc.At(c, "type")) != kind {
			continue
		}
		if doc.Text(doc.At(c, "status")) == "True" {
			return true, ""
		}
		why = doc.Text(doc.At(c, "reason"))
		if message := doc.Text(doc.At(c, "message")); message != "" {
			why = strings.TrimSpace(why + ": " + message)
		}
		if len(why) > 200 {
			why = why[:200]
		}
		return false, strings.TrimPrefix(why, ": ")
	}
	return false, ""
}

// said is a thing of that kind for an object, with what its condition of that type says.
func said(kind, path string, object any, conditionType string) thing {
	t := thing{kind: kind, namespace: namespace(object), name: name(object), uid: uid(object), going: going(object)}
	t.path = path + "/namespaces/" + t.namespace + "/" + strings.ToLower(kind) + "s/" + t.name
	if kind == "AddonRepository" {
		t.path = path + "/namespaces/" + t.namespace + "/addonrepositories/" + t.name
	}
	if conditionType == "" {
		t.ready = true
		return t
	}
	is, why := condition(object, conditionType)
	switch {
	case is:
		t.state, t.ready = conditionType, true
	case why != "":
		t.state = "not " + conditionType + ": " + why
	default:
		t.state = "not " + conditionType
	}
	return t
}

// selects is whether an AddonInstall selects a cluster, by where the cluster is and what it is
// labelled: any of its selectors has to match, as Kubernetes matches labels.
func selects(install any, clusterNamespace, clusterName string, labels map[string]any) bool {
	if doc.Text(doc.At(install, "spec", "crossNamespaceSelection")) != "Allowed" && namespace(install) != clusterNamespace {
		return false
	}
	has := func(key string) (string, bool) {
		value, there := labels[key].(string)
		return value, there
	}
	for _, entry := range doc.List(doc.At(install, "spec", "clusters")) {
		if named := doc.Text(doc.At(entry, "name")); named != "" && named != clusterName {
			continue
		}
		matches := true
		if wanted, _ := doc.At(entry, "selector", "matchLabels").(map[string]any); wanted != nil {
			for key, value := range wanted {
				if got, there := has(key); !there || got != doc.Text(value) {
					matches = false
				}
			}
		}
		for _, expression := range doc.List(doc.At(entry, "selector", "matchExpressions")) {
			got, there := has(doc.Text(doc.At(expression, "key")))
			in := slices.ContainsFunc(doc.List(doc.At(expression, "values")), func(v any) bool { return doc.Text(v) == got })
			switch doc.Text(doc.At(expression, "operator")) {
			case "In":
				matches = matches && there && in
			case "NotIn":
				matches = matches && !(there && in)
			case "Exists":
				matches = matches && there
			case "DoesNotExist":
				matches = matches && !there
			default:
				matches = false
			}
		}
		if matches {
			return true
		}
	}
	return false
}

// readCatalog is the VKS Terminal Supervisor Services in vCenter's list, each with its versions.
func (a *addon) readCatalog(ctx context.Context) (all []catalogService, why string) {
	session := map[string]string{"vmware-api-session-id": a.session}
	at := "https://" + a.o.vcenter + management + "/supervisor-services"
	body, missing, why := a.quiet(ctx, a.vc, session, at, "")
	if missing {
		why = "not found"
	}
	if why != "" {
		return nil, why
	}
	list, _ := doc.Parse(body)
	for _, item := range doc.List(list) {
		svc := doc.Text(doc.At(item, "supervisor_service"))
		if !strings.HasPrefix(svc, addonName+".") {
			continue
		}
		entry := catalogService{name: svc}
		body, missing, why := a.quiet(ctx, a.vc, session, at+"/"+svc+"/versions", "")
		if why != "" {
			return nil, why
		}
		if !missing {
			versions, _ := doc.Parse(body)
			for _, v := range doc.List(versions) {
				entry.versions = append(entry.versions, doc.Text(doc.At(v, "version")))
			}
		}
		all = append(all, entry)
	}
	return all, ""
}

// read is the inventory of the Supervisor at hand, which look has looked at.
func (a *addon) read(ctx context.Context) *inventory {
	inv := &inventory{}
	inv.catalog, inv.catalogWhy = a.readCatalog(ctx)
	unread := func(what, why string) {
		if why != "" {
			inv.unread = append(inv.unread, what+": "+why)
		}
	}
	skipped := func(what, why string) {
		if why != "" {
			inv.skipped = append(inv.skipped, what+": "+why)
		}
	}

	// The service's vSphere Namespaces, and the registration, which look has listed.
	spaces, why := a.items(ctx, "/api/v1/namespaces", namesOnly)
	unread("the vSphere Namespaces", why)
	for _, ns := range spaces {
		// By its name, and by the Supervisor's label for it if it has one.
		if of := label(ns, serviceLabel); serviceNamespace(name(ns)) && (of == "" || of == addonName) {
			inv.namespaces = append(inv.namespaces, thing{kind: "vSphere Namespace", name: name(ns),
				going: going(ns) || doc.Text(doc.At(ns, "status", "phase")) == "Terminating"})
		}
	}
	inv.shared = slices.Clone(a.shared)
	inv.unsure = slices.Clone(a.apart)
	var addonInstalls []any // every AddonInstall of the add-on
	for _, object := range a.found.repos {
		switch t := said("AddonRepository", addons, object, ""); {
		case serviceNamespace(t.namespace):
			inv.registration = append(inv.registration, t)
		case t.namespace == public:
			inv.repos = append(inv.repos, t)
		default:
			inv.strays = append(inv.strays, t)
		}
	}
	for _, object := range a.found.aris {
		switch t := said("AddonRepositoryInstall", addons, object, "Ready"); {
		case serviceNamespace(t.namespace):
			inv.registration = append(inv.registration, t)
		case t.namespace == public:
			inv.aris = append(inv.aris, t)
		default:
			inv.strays = append(inv.strays, t)
		}
	}
	for _, object := range a.found.installs {
		addonInstalls = append(addonInstalls, object)
		if t := said("AddonInstall", addons, object, "Reconciled"); serviceNamespace(t.namespace) {
			inv.registration = append(inv.registration, t)
		} else {
			inv.installs = append(inv.installs, t)
		}
	}

	// What has the add-on's label. Each is sorted once: a user's toolbox, by everything the page
	// gives one; a cluster's settings ConfigMap, which the add-on's template labels too, and which
	// is read with its cluster; or neither, which is shown apart.
	core := func(kind string, object any) thing {
		return thing{kind: kind, namespace: namespace(object), name: name(object), uid: uid(object), going: going(object),
			path: "/api/v1/namespaces/" + namespace(object) + "/" + strings.ToLower(kind) + "s/" + name(object)}
	}
	pods, why := a.items(ctx, "/api/v1/pods"+toolboxQuery, namesOnly)
	if why == "" {
		why = placed(pods)
	}
	unread("users' toolbox pods", why)
	for _, pod := range pods {
		if t := core("Pod", pod); why != "" {
			break
		} else if toolbox(pod) {
			inv.pods = append(inv.pods, t)
		} else {
			inv.unsure = append(inv.unsure, t.where()+": has the add-on's label, but not what the page gives a toolbox")
		}
	}
	maps, why := a.items(ctx, "/api/v1/configmaps"+toolboxQuery, namesOnly)
	if why == "" {
		why = placed(maps)
	}
	unread("users' toolbox ConfigMaps", why)
	var labelled []any // those that are no toolbox
	for _, m := range maps {
		if why != "" {
			break
		} else if toolbox(m) {
			inv.configMaps = append(inv.configMaps, core("ConfigMap", m))
		} else {
			labelled = append(labelled, m)
		}
	}

	a.readClusters(ctx, inv, addonInstalls, labelled)

	// VKS's own, from the add-on's catalog, and vCenter's own, for the service.
	count := func(into *[]string, what, path, accept string, is func(object any) bool) {
		objects, why := a.items(ctx, path, accept)
		skipped(what+"s", why)
		n, one := 0, ""
		for _, object := range objects {
			if is(object) {
				n, one = n+1, name(object)
			}
		}
		switch {
		case n == 1 && (what == "Addon" || what == "PackageInstall" || what == "ServiceAccount"):
			*into = append(*into, what+" "+one)
		case n == 1:
			*into = append(*into, "1 "+what)
		case n > 1:
			*into = append(*into, fmt.Sprintf("%d %ss", n, what))
		}
	}
	named := func(prefix string) func(any) bool {
		return func(object any) bool { return strings.HasPrefix(name(object), prefix) }
	}
	ofAddon := func(object any) bool {
		return label(object, addonLabel) == addonName || doc.Text(doc.At(object, "spec", "addonRef", "name")) == addonName ||
			strings.HasPrefix(name(object), addonName+".")
	}
	in := "/namespaces/" + public
	count(&inv.vks, "Addon", addons+in+"/addons", "", func(object any) bool { return name(object) == addonName })
	count(&inv.vks, "AddonRelease", addons+in+"/addonreleases", "", ofAddon)
	count(&inv.vks, "AddonConfigDefinition", addons+in+"/addonconfigdefinitions", namesOnly, ofAddon)
	count(&inv.vks, "Package", packages+in+"/packages", namesOnly, named(addonName+"."))
	count(&inv.vks, "ConfigMap", "/api/v1"+in+"/configmaps", namesOnly, func(object any) bool {
		return strings.HasPrefix(name(object), addonName) && strings.Contains(name(object), ".pkgr")
	})
	in = "/namespaces/" + services
	count(&inv.vcenters, "PackageInstall", packageInstalls+in+"/packageinstalls", namesOnly, named("svc-"+addonName+"."))
	count(&inv.vcenters, "Package", packages+in+"/packages", namesOnly, named(addonName+"."))
	count(&inv.vcenters, "ConfigMap", "/api/v1"+in+"/configmaps", namesOnly, named("svc-"+addonName+"."))
	count(&inv.vcenters, "ServiceAccount", "/api/v1"+in+"/serviceaccounts", namesOnly, func(object any) bool {
		return serviceAccount(name(object))
	})

	// The Supervisor's own: an object for each image a toolbox pod pulled.
	if path, why := a.groupPath(ctx, imageGroup); path != "" {
		images, why := a.items(ctx, path+"/images", namesOnly)
		skipped("the image objects", why)
		for _, image := range images {
			if n := name(image); strings.HasPrefix(n, addonName+"-") && !strings.HasPrefix(n, addonName+"-vcenter-") &&
				!strings.HasPrefix(namespace(image), "svc-") {
				inv.images++
			}
		}
	} else {
		skipped("the image objects", why)
	}
	return inv
}

// readClusters reads the clusters, and what each has of the add-on, into inv. labelled is the
// ConfigMaps that have the add-on's label and are no toolbox: a cluster's settings, if they are
// named and filled as those are.
func (a *addon) readClusters(ctx context.Context, inv *inventory, addonInstalls []any, labelled []any) {
	byName := map[string]*cluster{}
	var order []string
	of := func(ns, clusterName string) *cluster {
		key := ns + "/" + clusterName
		if byName[key] == nil {
			byName[key] = &cluster{namespace: ns, name: clusterName}
			order = append(order, key)
		}
		return byName[key]
	}
	unread := func(what, why string) {
		if why != "" {
			inv.unread = append(inv.unread, what+": "+why)
		}
	}

	path, why := a.groupPath(ctx, clusterGroup)
	unread("the VKS clusters", why)
	if path != "" {
		clusters, why := a.items(ctx, path+"/clusters", "")
		if why == "" {
			if why = placed(clusters); why != "" {
				clusters = nil
			}
		}
		unread("the VKS clusters", why)
		for _, object := range clusters {
			c := of(namespace(object), name(object))
			c.listed, c.label = true, label(object, addonName)
			switch phase := doc.Text(doc.At(object, "status", "phase")); {
			case going(object):
				c.unready, c.deleting = "being deleted", true
			case phase != "" && phase != "Provisioned":
				c.unready = "not provisioned yet (" + phase + ")"
			}
			labels, _ := doc.At(object, "metadata", "labels").(map[string]any)
			for _, install := range addonInstalls {
				if !going(install) && selects(install, c.namespace, c.name, labels) {
					c.selected = true
					c.pinned = doc.Text(doc.At(install, "spec", "releaseFilter", "ref", "name"))
				}
			}
		}
	}
	clusterAddons, why := a.items(ctx, addons+"/clusteraddons", "")
	if why == "" {
		if why = placed(clusterAddons); why != "" {
			clusterAddons = nil
		}
	}
	unread("the ClusterAddons", why)
	for _, object := range clusterAddons {
		if !clusterAddon(object) {
			continue
		}
		owner := doc.Text(doc.At(object, "spec", "clusterName"))
		if owner == "" {
			if owner = label(object, clusterLabel); owner == "" {
				owner = strings.TrimSuffix(name(object), "-"+addonName)
			}
		}
		c := of(namespace(object), owner)
		t := said("ClusterAddon", addons, object, "Ready")
		c.addon, c.release = &t, doc.Text(doc.At(object, "status", "releaseRef", "name"))
	}
	configs, why := a.items(ctx, addons+"/addonconfigs", "")
	if why == "" {
		if why = placed(configs); why != "" {
			configs = nil
		}
	}
	unread("the AddonConfigs", why)
	for _, object := range configs {
		owner := strings.TrimSuffix(name(object), "-"+addonName)
		if owner == name(object) {
			continue // not named for the add-on
		}
		t := said("AddonConfig", addons, object, "")
		if !configOf(object, owner) {
			// Named like one. For a cluster there is, or with the add-on's label, it is worth a
			// line; any other is another add-on's, whose name ends the same.
			if label(object, addonLabel) == addonName || byName[namespace(object)+"/"+owner] != nil {
				inv.unsure = append(inv.unsure, t.where()+": named as cluster "+owner+"'s settings for the add-on, without what VKS writes on one of the add-on's")
			}
			continue
		}
		c := of(namespace(object), owner)
		_, annotated := doc.At(object, "metadata", "annotations", deletedWith).(string)
		c.config, c.kept = &t, !annotated
	}
	// A ConfigMap with the add-on's label that is no toolbox is a cluster's settings if it is named
	// for the cluster its label names: it is read below, with that cluster. Any other is nobody's
	// here.
	for _, m := range labelled {
		if owner := label(m, toolboxClusterLabel); owner != "" && name(m) == owner+"-"+addonName && label(m, instanceLabel) == "" {
			of(namespace(m), owner)
			continue
		}
		inv.unsure = append(inv.unsure, "ConfigMap "+namespace(m)+"/"+name(m)+": has the add-on's label, but is neither a toolbox nor a cluster's settings")
	}
	// VKS writes the settings ConfigMap without a label to find it by: it is asked for by its name,
	// for each cluster, and is the add-on's only if it holds what the add-on's template writes.
	for _, key := range order {
		c := byName[key]
		at := "/api/v1/namespaces/" + c.namespace + "/configmaps/" + c.name + "-" + addonName
		body, missing, why := a.fromSupervisor(ctx, at, "")
		switch {
		case why != "":
			c.settingsWhy = why
		case !missing:
			value, ok := doc.Parse(body)
			switch {
			case !ok || name(value) != c.name+"-"+addonName:
				c.settingsWhy = "an answer that is not the ConfigMap"
			case !settingsOf(value, c.name):
				c.foreign = true
				inv.unsure = append(inv.unsure, "ConfigMap "+c.namespace+"/"+c.name+"-"+addonName+": named as cluster "+c.name+
					"'s settings, without the add-on's version and image repository in it")
			default:
				c.settingsVersion = doc.Text(doc.At(value, "data", "addonVersion"))
				c.settings = &thing{kind: "ConfigMap", namespace: c.namespace, name: c.name + "-" + addonName, uid: uid(value), path: at,
					going: going(value), ready: true, state: "add-on " + c.settingsVersion}
			}
		}
	}
	sort.Strings(order)
	settingsUnread := ""
	for _, key := range order {
		c := byName[key]
		if c.settingsWhy != "" && settingsUnread == "" {
			settingsUnread = c.settingsWhy
		}
		if c.selected || c.addon != nil || c.config != nil || c.settings != nil {
			inv.clusters = append(inv.clusters, c)
		} else {
			inv.others++
		}
	}
	unread("the clusters' settings ConfigMaps", settingsUnread)
}

// --- Showing ---------------------------------------------------------------------------------------

// shown writes what a run shows as the console does: a line that says something, and lines under
// it. --status writes its report to standard output with it.
type shown struct{ out io.Writer }

func (to shown) Info(format string, a ...any) { fmt.Fprintf(to.out, "==> "+format+"\n", a...) }
func (to shown) Note(format string, a ...any) { fmt.Fprintf(to.out, "    "+format+"\n", a...) }

// report is where an inventory is shown: the console, or --status's lines.
type report interface {
	Info(format string, a ...any)
	Note(format string, a ...any)
}

// names is things on one line.
func names(things []thing) string {
	all := make([]string, len(things))
	for i, t := range things {
		all[i] = t.String()
	}
	return strings.Join(all, ", ")
}

// plural is a number of things, as "1 pod" or "2 pods".
func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// way is which way the Supervisor has, as --status's first line for it says.
func (a *addon) way(s supervisor) string {
	switch {
	case a.service != nil && a.perNamespaceWay():
		return fmt.Sprintf("%s: both ways, which conflict: Supervisor Service %s; per vSphere Namespace: %s. Keep one: --remove asks about each.",
			s.name, a.service, a.summary())
	case a.service != nil:
		return fmt.Sprintf("%s: every cluster (Supervisor Service %s)", s.name, a.service)
	case a.perNamespaceWay():
		return fmt.Sprintf("%s: per vSphere Namespace (%s)", s.name, a.summary())
	}
	return s.name + ": not installed"
}

// showCatalog says what vCenter's list of Supervisor Services has of VKS Terminal.
func showCatalog(to report, inv *inventory) {
	switch {
	case inv.catalogWhy != "":
		to.Info("In vCenter: its Supervisor Services could not be read: %s", inv.catalogWhy)
	case len(inv.catalog) == 0:
		to.Info("In vCenter: no VKS Terminal Supervisor Service")
	}
	for _, entry := range inv.catalog {
		to.Info("In vCenter: the service %s, versions %s", entry.name, oneline(entry.versions))
	}
}

// show says what the Supervisor has of the add-on: VKS Terminal's own, then what is VKS's,
// vCenter's and the Supervisor's, then what was not read.
func (a *addon) show(to report, s supervisor, inv *inventory) {
	to.Info("Supervisor %s", a.way(s))
	for _, ns := range inv.namespaces {
		var here []thing
		for _, t := range inv.registration {
			if t.namespace == ns.name {
				here = append(here, t)
			}
		}
		state := ""
		if ns.going {
			state = ", which the Supervisor is deleting"
		}
		if len(here) == 0 {
			to.Note("The service's vSphere Namespace %s%s: no registration of the add-on in it", ns.name, state)
		} else {
			to.Note("Registration in the service's vSphere Namespace %s%s: %s", ns.name, state, names(here))
		}
	}
	if len(inv.repos)+len(inv.aris) > 0 {
		to.Note("Registration in %s: %s", public, names(append(slices.Clone(inv.repos), inv.aris...)))
	}
	for _, t := range inv.strays {
		to.Note("Registration where neither way puts it, which --remove leaves: %s %s/%s", t.kind, t.namespace, t.name)
	}
	for _, t := range inv.installs {
		to.Note("AddonInstall %s/%s%s", t.namespace, t.name, strings.TrimPrefix(t.String(), t.kind+" "+t.name))
	}
	if len(inv.clusters) > 0 {
		to.Note("Clusters with the add-on, or that it is for: %d", len(inv.clusters))
	}
	for _, c := range inv.clusters {
		to.Note("  %s", c)
	}
	if inv.others > 0 {
		to.Note("Clusters without the add-on, which no AddonInstall selects: %d", inv.others)
	}
	if len(inv.clusters)+inv.others == 0 {
		to.Note("Clusters: none")
	}
	if len(inv.pods)+len(inv.configMaps) == 0 {
		to.Note("Users' toolboxes: none")
	} else {
		to.Note("Users' toolboxes: %s", toolboxes(inv))
	}
	if len(inv.vks) > 0 {
		to.Note("VKS's own objects for the add-on (only VKS deletes them): %s", strings.Join(inv.vks, ", "))
	}
	if len(inv.vcenters) > 0 {
		to.Note("vCenter's own objects for the service (only vCenter deletes them): %s", strings.Join(inv.vcenters, ", "))
	}
	if inv.images > 0 {
		to.Note("The Supervisor's own objects for the images toolboxes pulled (only it deletes them): %s", plural(inv.images, "image"))
	}
	showApart(to, inv)
	for _, line := range inv.unread {
		to.Note("Could not be read, so not checked: %s", line)
	}
	for _, line := range inv.skipped {
		to.Note("Could not be read (not VKS Terminal's own): %s", line)
	}
	to.Note("Not read: what the add-on makes inside each cluster (the role bindings for its groups, and its package's records)")
}

// showApart says what is like something of VKS Terminal's and is not shown to be: neither counted
// as the add-on's, nor deleted by --remove.
func showApart(to report, inv *inventory) {
	for _, line := range inv.shared {
		to.Note("A catalog that offers the add-on beside other packages, so not VKS Terminal's to delete: %s", line)
	}
	for _, line := range inv.unsure {
		to.Note("Not shown to be VKS Terminal's, so not counted, and left by --remove: %s", line)
	}
}

// String is a cluster's line: its label, and what it has of the add-on.
func (c *cluster) String() string {
	parts := []string{"no vks-terminal label"}
	if c.label != "" {
		parts[0] = "label " + c.label
	}
	if !c.listed {
		parts[0] = "no such cluster"
	}
	switch {
	case c.addon == nil:
		parts = append(parts, "no ClusterAddon")
	case c.addon.going:
		parts = append(parts, "ClusterAddon being deleted")
	default:
		parts = append(parts, strings.TrimSpace("add-on "+c.addon.state+after(", release ", c.release)))
	}
	switch {
	case c.settings != nil:
		parts = append(parts, "settings ConfigMap")
	case c.settingsWhy != "":
		parts = append(parts, "settings ConfigMap not read")
	case c.foreign:
		parts = append(parts, "no settings ConfigMap (one of that name is not the add-on's)")
	default:
		parts = append(parts, "no settings ConfigMap")
	}
	switch {
	case c.config == nil:
		parts = append(parts, "no AddonConfig")
	case c.kept:
		parts = append(parts, "AddonConfig (which stays when the add-on comes off)")
	default:
		parts = append(parts, "AddonConfig")
	}
	if c.unready != "" {
		parts = append(parts, c.unready)
	}
	return c.namespace + "/" + c.name + ": " + strings.Join(parts, ", ")
}

// toolboxes is users' toolboxes on one line: how many there are, in which vSphere Namespaces.
func toolboxes(inv *inventory) string {
	type counts struct{ pods, maps, alone int }
	by := map[string]*counts{}
	var order []string
	in := func(ns string) *counts {
		if by[ns] == nil {
			by[ns] = &counts{}
			order = append(order, ns)
		}
		return by[ns]
	}
	for _, pod := range inv.pods {
		in(pod.namespace).pods++
	}
	for _, m := range inv.configMaps {
		c := in(m.namespace)
		c.maps++
		if !slices.ContainsFunc(inv.pods, func(pod thing) bool { return pod.namespace == m.namespace && pod.name == m.name }) {
			c.alone++
		}
	}
	sort.Strings(order)
	var parts []string
	for _, ns := range order {
		c := by[ns]
		part := fmt.Sprintf("%s and %s in %s", plural(c.pods, "pod"), plural(c.maps, "ConfigMap"), ns)
		if c.alone > 0 {
			part += fmt.Sprintf(" (%s without a pod)", plural(c.alone, "ConfigMap"))
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "; ")
}

// --- The check an install ends with: what is there, against what an install makes ------------------

// differences is where the inventory is not as an install leaves it: of the service svc at version
// ver for the every-cluster way, or of the per-vSphere-Namespace way if svc is empty.
func (a *addon) differences(s supervisor, inv *inventory, svc, ver string) (differs []string) {
	differ := func(format string, args ...any) { differs = append(differs, fmt.Sprintf(format, args...)) }
	for _, line := range inv.unread {
		differ("%s (could not be read, so it could not be checked)", line)
	}
	if svc != "" {
		if a.service == nil || a.service.name != svc || a.service.status != "CONFIGURED" || a.service.version != ver {
			has := "none"
			if a.service != nil {
				has = a.service.String()
			}
			differ("the service on Supervisor %s: %s, not %s %s CONFIGURED", s.name, has, svc, ver)
		}
		switch {
		case inv.catalogWhy != "":
			differ("the service in vCenter: could not be read: %s", inv.catalogWhy)
		case !slices.ContainsFunc(inv.catalog, func(c catalogService) bool { return c.name == svc && slices.Contains(c.versions, ver) }):
			differ("the service in vCenter: no version %s of %s", ver, svc)
		}
		if len(inv.namespaces) == 0 {
			differ("the service's vSphere Namespace: not there")
		}
		for _, kind := range []string{"AddonRepository", "AddonRepositoryInstall", "AddonInstall"} {
			if !slices.ContainsFunc(inv.registration, func(t thing) bool { return t.kind == kind }) {
				differ("the service's %s: not there", kind)
			}
		}
	} else {
		if len(inv.repos) == 0 {
			differ("the add-on's AddonRepository in %s: not there", public)
		}
		if len(inv.aris) == 0 {
			differ("the add-on's AddonRepositoryInstall in %s: not there", public)
		}
		for _, ns := range a.o.enables {
			if !slices.ContainsFunc(inv.installs, func(t thing) bool { return t.namespace == ns }) {
				differ("the AddonInstall in %s: not there", ns)
			}
		}
	}
	for _, t := range slices.Concat(inv.registration, inv.repos, inv.aris, inv.installs) {
		if t.going || !t.ready {
			differ("%s: %s", t.where(), t.says())
		}
	}
	release := ""
	if svc != "" {
		release = svc + "." + ver
		for _, t := range inv.registration {
			if t.kind != "AddonInstall" {
				continue
			}
			for _, object := range a.found.installs {
				if pinned := doc.Text(doc.At(object, "spec", "releaseFilter", "ref", "name")); namespace(object) == t.namespace && name(object) == t.name && pinned != release {
					differ("%s: for release %s, not %s", t.where(), oneline(strings.Fields(pinned)), release)
				}
			}
		}
	}
	for _, c := range inv.clusters {
		if !c.selected || c.deleting {
			continue // VKS takes the add-on off a cluster that is being deleted
		}
		at := "cluster " + c.namespace + "/" + c.name
		if c.unready != "" && c.addon == nil {
			// VKS gives a cluster the add-on once it is provisioned: until then the install is not
			// all there, and that is said, not passed over.
			differ("%s: %s, so it has no add-on yet", at, c.unready)
			continue
		}
		want := release
		if want == "" {
			want = c.pinned
		}
		switch {
		case c.addon == nil:
			differ("%s: no ClusterAddon yet", at)
		case c.addon.going || !c.addon.ready:
			differ("%s: the add-on is %s", at, c.addon.says())
		case want != "" && c.release != want:
			differ("%s: the add-on is Ready at release %s, not %s", at, oneline(strings.Fields(c.release)), want)
		}
		// The page offers a terminal for the cluster by its settings ConfigMap: one that is going,
		// or of another version than the add-on the cluster has, is not what an install leaves.
		switch {
		case c.settingsWhy != "":
		case c.foreign:
			differ("%s: a ConfigMap %s-%s is there that is not the add-on's, in the place of the settings the page reads", at, c.name, addonName)
		case c.settings == nil:
			differ("%s: no settings ConfigMap %s-%s, which the page reads", at, c.name, addonName)
		case c.settings.going:
			differ("%s: the settings ConfigMap %s-%s is being deleted", at, c.name, addonName)
		case ver != "" && c.settingsVersion != ver:
			differ("%s: the settings ConfigMap is of add-on %s, not %s", at, c.settingsVersion, ver)
		case ver == "" && c.release != "" && !strings.HasSuffix(c.release, "."+c.settingsVersion):
			differ("%s: the settings ConfigMap is of add-on %s, not of the release the cluster has, %s", at, c.settingsVersion, c.release)
		}
	}
	return differs
}

// checkInstall is the inventory an install ends with: everything --status shows, held against what
// an install makes. It waits, ten minutes at most, until the registration is ready and every
// cluster the add-on is for has it Ready; then it shows what is there. What --remove removes is
// what this finds.
//
// It fails, with the add-on installed, if something an install makes is not there, is not ready,
// or cannot be read.
func (a *addon) checkInstall(ctx context.Context, s supervisor, svc, ver string) error {
	a.con.Info("Checking what is there against what an install makes")
	var inv *inventory
	var differs []string
	said := false
	// Ten minutes, however long vCenter and the Supervisor take to answer.
	reading := a.limit(60, 10*time.Second)
	for {
		if err := a.look(ctx, s); err != nil {
			why := "" // what vCenter or the Supervisor refused is said already
			if !errors.Is(err, errSaid) {
				why = ": " + err.Error()
			}
			return fmt.Errorf("installed, but the check of what is there did not finish%s. addon --status runs it again.", why)
		}
		inv = a.read(ctx)
		differs = a.differences(s, inv, svc, ver)
		// Only what VKS is still doing is worth the wait: what could not be read stays unread.
		if len(differs) == 0 || len(inv.unread) > 0 || inv.catalogWhy != "" || ctx.Err() != nil || !reading.again() {
			break
		}
		if !said {
			n := 0
			for _, c := range inv.clusters {
				if c.selected && !c.deleting {
					n++
				}
			}
			if n == 0 {
				a.con.Info("Waiting until VKS has the add-on's registration ready, 10 minutes at most")
			} else {
				a.con.Info("Waiting until VKS has the add-on Ready on every cluster it is for (%s), 10 minutes at most", plural(n, "cluster"))
			}
			said = true
		}
		a.wait(reading.pause)
	}
	showCatalog(a.con, inv)
	a.show(a.con, s, inv)
	if len(differs) > 0 {
		a.con.Info("Installed, but not everything is as an install leaves it:")
		for _, line := range differs {
			a.con.Note("%s", line)
		}
		return fmt.Errorf("installed, but what is there differs from what an install makes, or could not be checked (above): " +
			"addon --status shows it all again")
	}
	a.con.Note("Everything an install makes is there, each found the way --remove finds it")
	return nil
}
