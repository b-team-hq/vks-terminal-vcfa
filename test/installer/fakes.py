# © Broadcom. All Rights Reserved.
# The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
# SPDX-License-Identifier: Apache-2.0

"""A vCenter with its Supervisors, and a VCF Automation, on this machine, for testing VKS
Terminal's installer: just the calls it makes, with the state those change, and faults on
demand. Every name and secret in them is made up."""

import base64
import http.server
import io
import json
import pathlib
import re
import ssl
import subprocess
import threading
import time
import urllib.parse
import zipfile

VERSION = (pathlib.Path(__file__).resolve().parents[2] / "VERSION").read_text().strip()
PACKAGE = "vks-terminal.example.com"  # the add-on's package, and the Supervisor Service's name
PUBLIC = "vmware-system-vks-public"
MANAGEMENT = "/api/vcenter/namespace-management"
ADDONS = "/apis/addons.kubernetes.vmware.com/v1alpha1"
CLUSTERS = "/apis/cluster.x-k8s.io/v1beta2"
IMAGES = "/apis/imagecontroller.vmware.com/v1"
SERVICE_NAMESPACE = "svc-vks-terminal-ab1cd"  # the service's vSphere Namespace, as a Supervisor names it
SERVICES = "vmware-system-supervisor-services"  # where vCenter keeps what it makes for a service
# The types the installer may ask a Supervisor for, by the path of each one's API.
TYPES = {
    "/api/v1": ("pods", "configmaps", "serviceaccounts"),
    ADDONS: ("addonrepositories", "addonrepositoryinstalls", "addoninstalls", "addons", "addonreleases",
             "addonconfigdefinitions", "clusteraddons", "addonconfigs"),
    CLUSTERS: ("clusters",),
    "/apis/packaging.carvel.dev/v1alpha1": ("packageinstalls",),
    "/apis/data.packaging.carvel.dev/v1alpha1": ("packages",),
    IMAGES: ("images",),
}
USER, PASSWORD = "administrator@vsphere.local", "made-up"
PROVIDER_TOKEN, ACCESS_TOKEN = "made-up-provider-token", "made-up-access-token"


def make_certificate(folder: pathlib.Path) -> None:
    """A CA (ca.pem), a certificate it signs for 127.0.0.1, localhost and vcenter.test (server.pem,
    server.key), and that certificate followed by the CA, as a server that sends its root does
    (chain.pem)."""

    def openssl(*args):
        subprocess.run(["openssl", *args], cwd=folder, check=True, capture_output=True)

    (folder / "openssl.cnf").write_text(
        "[req]\ndistinguished_name=dn\nprompt=no\n[dn]\nCN=VKS Terminal installer test\n"
        "[ca]\nbasicConstraints=critical,CA:TRUE\nkeyUsage=critical,keyCertSign,cRLSign\n"
        "subjectKeyIdentifier=hash\n"
        "[server]\nbasicConstraints=CA:FALSE\nsubjectAltName=IP:127.0.0.1,DNS:localhost,DNS:vcenter.test\n"
        "extendedKeyUsage=serverAuth\nauthorityKeyIdentifier=keyid\n"
    )
    config = ["-config", "openssl.cnf"]
    openssl("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "2", "-subj", "/CN=Test CA",
            "-extensions", "ca", *config, "-keyout", "ca.key", "-out", "ca.pem")
    openssl("req", "-newkey", "rsa:2048", "-nodes", "-subj", "/CN=127.0.0.1", *config,
            "-keyout", "server.key", "-out", "server.csr")
    openssl("x509", "-req", "-in", "server.csr", "-CA", "ca.pem", "-CAkey", "ca.key", "-set_serial", "1",
            "-days", "2", "-extfile", "openssl.cnf", "-extensions", "server", "-out", "server.pem")
    (folder / "chain.pem").write_text((folder / "server.pem").read_text() + (folder / "ca.pem").read_text())


class Fake:
    """An HTTPS server on 127.0.0.1, and what every fake keeps:

    `calls` is every call, as (method, path with its query, body); `changes` those that change
    something, as "METHOD path", but signing in and out, which are in `sessions`.

    Faults: `faults` holds (method, path pattern, codes): each matching call takes the next code
    from the list, where None is the normal answer and (code, message) a refusal that says why;
    the last code repeats. `slow` holds (method, path pattern, seconds): a matching call is
    answered that much later."""

    certificate = "server.pem"

    def __init__(self, folder: pathlib.Path, port=0):
        self.folder = folder
        self.reset()
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(folder / self.certificate, folder / "server.key")
        fake = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def handle_any(self):
                body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
                target = urllib.parse.unquote(self.path)
                with fake.lock:
                    code, answer, headers = fake.call(self.command, target, body, self.headers)
                # A slow call takes effect when it arrives; it is its answer that is late.
                time.sleep(fake.delay(self.command, target.partition("?")[0]))
                data = answer if isinstance(answer, bytes) else b"" if answer is None else json.dumps(answer).encode()
                self.send_response(code)
                for name, value in headers.items():
                    self.send_header(name, value)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            do_GET = do_POST = do_PUT = do_PATCH = do_DELETE = handle_any

            def log_message(self, *args):
                pass

        class Server(http.server.ThreadingHTTPServer):
            # An installer may look at the certificate first, and drop that connection.
            def handle_error(self, request, client_address):
                pass

        self.server = Server(("127.0.0.1", port), Handler)
        self.server.socket = context.wrap_socket(self.server.socket, server_side=True)
        self.port = self.server.server_address[1]
        # As the installer is given it, and as it says it: without the port, if that is 443.
        self.address = "127.0.0.1" if self.port == 443 else f"127.0.0.1:{self.port}"
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def stop(self):
        """Stops listening, so that the next fake can have the port."""
        self.server.shutdown()
        self.server.server_close()

    def reset(self):
        self.lock = threading.Lock()
        self.faults = []
        self.slow = []
        self.calls = []
        self.changes = []
        self.sessions = []

    def delay(self, method, path):
        return max([seconds for m, pattern, seconds in self.slow if m == method and re.fullmatch(pattern, path)], default=0)

    def fault(self, method, path):
        for fault in self.faults:
            if fault[0] == method and re.fullmatch(fault[1], path):
                codes = fault[2]
                return codes.pop(0) if len(codes) > 1 else codes[0]
        return None

    def session(self, method, path):
        """Whether a call signs in or out."""
        raise NotImplementedError

    def answer(self, method, path, query, body, headers):
        raise NotImplementedError

    def call(self, method, target, body, headers):
        path, _, query = target.partition("?")
        self.calls.append((method, target, body))
        if self.session(method, path):
            self.sessions.append(f"{method} {path}")
        elif method != "GET":
            self.changes.append(f"{method} {target}")
        code = self.fault(method, path)
        if isinstance(code, tuple):
            return code[0], {"message": code[1]}, {}
        if code:
            return code, {"message": f"made-up refusal {code}"}, {}
        route = self.answer(method, path, query, body, headers)
        return route if len(route) == 3 else (*route, {})


class Supervisor:
    """One Supervisor, as the add-on's installer sees it, with what VKS does on it.

    `service` is the Supervisor Service on it, as [name, version, status], or None; `objects` its
    Kubernetes objects, by (plural, namespace, name); `namespaces` its vSphere Namespaces, and
    `ending` those it is deleting: name -> the times they are still found.
    `configures_after` is how many times the service is asked for before it is CONFIGURED,
    `lists_after` how many times the AddonReleases are before VKS lists this version's, and
    `lingers` how many times a deleted service, AddonRepositoryInstall, pod or ConfigMap is still
    found. `appears_after` is how many times a service just installed is asked for before vCenter
    finds it: once, as a vCenter answers "not found" straight after it took the install.
    `not_ready` is how many times vCenter refuses to install the service yet, as it can for a
    service it was given a moment ago.

    What VKS does (reconcile): a cluster that an AddonInstall of the add-on selects gets a
    ClusterAddon, an AddonConfig and a settings ConfigMap, and one that none selects loses them.
    `readies_after` is how many times the ClusterAddons are listed before a new one is Ready, and
    `leaves_after` how many times before VKS takes the add-on off a cluster. `namespace_lingers`
    is how many times the service's vSphere Namespace is still found, being deleted, once the
    service is uninstalled. `keeps` is whether VKS's and vCenter's own objects stay once the
    add-on is off. `forbidden` is what the vSphere administrator may not do, as (verb, plural)."""

    def __init__(self, name, host):
        self.name, self.host = name, host
        self.service = None
        self.messages = []
        self.objects = {}
        self.namespaces = {"team-a", "team-b"}
        self.ending = {}
        self.configures_after = self.lists_after = self.lingers = 0
        self.readies_after = self.leaves_after = self.namespace_lingers = 0
        self.keeps = False
        self.forbidden = {("delete", "clusteraddons"), ("delete", "addons"), ("delete", "addonreleases")}
        self.groups = {"cluster.x-k8s.io": "v1beta2", "imagecontroller.vmware.com": "v1"}
        self.catalog_address = "ghcr.io/b-team-hq/vks-terminal/catalog:stable"
        self.appears_after = 1
        self.not_ready = 0
        self.appears = 0  # the times a service just installed is still not found
        self.fails = ""  # why the service ends up in ERROR, if it does
        self.leaving = {}  # what was deleted and is still found: its key -> the times left
        self.vcenters = set()  # what vCenter made for the service, and deletes with it: the objects' keys
        self.signed_in = ""

    def register(self, name="vks-terminal-stable", install=True):
        """The per-vSphere-Namespace way's registration, as an earlier run left it."""
        self.objects[("addonrepositories", PUBLIC, name)] = repository(name)
        if install:
            self.objects[("addonrepositoryinstalls", PUBLIC, name)] = {
                "metadata": {"name": name, "namespace": PUBLIC}, "spec": {"addonRepositoryRef": {"name": name, "namespace": PUBLIC}},
                "status": {"conditions": [{"type": "Ready", "status": "True", "reason": "InfoReported"}]}}
        self.reconcile()

    def enable(self, namespace, name="vks-terminal"):
        """An AddonInstall of the add-on in a vSphere Namespace."""
        self.objects[("addoninstalls", namespace, name)] = {
            "metadata": {"name": name, "namespace": namespace},
            "spec": {"addonRef": {"name": "vks-terminal", "namespace": PUBLIC}, "crossNamespaceSelection": "Blocked",
                     "clusters": [{"selector": {"matchLabels": {"vks-terminal": "enabled"}}}]},
            "status": {"conditions": [{"type": "Reconciled", "status": "True", "reason": "ReconcileSucceeded"}]}}
        self.reconcile()

    def cluster(self, namespace, name, label=None, phase="Provisioned"):
        """A VKS cluster, with its vks-terminal label if it has one."""
        self.namespaces.add(namespace)
        self.objects[("clusters", namespace, name)] = {
            "metadata": {"name": name, "namespace": namespace, "labels": {} if label is None else {"vks-terminal": label}},
            "status": {"phase": phase}}
        self.reconcile()

    def toolbox(self, namespace, cluster, user, pod=True):
        """A user's toolbox for a cluster, as the page makes it: a ConfigMap, and a pod unless it ended."""
        name = f"{cluster}-toolbox-{user}"
        labels = {"app.kubernetes.io/name": "vks-terminal", "app.kubernetes.io/instance": name, "vks-terminal/cluster": cluster}
        for plural in ("configmaps", "pods") if pod else ("configmaps",):
            self.objects[(plural, namespace, name)] = {"metadata": {"name": name, "namespace": namespace, "labels": dict(labels)}}

    def serve(self, name, version):
        """What a configured Supervisor Service has on the Supervisor: its vSphere Namespace with the
        add-on's registration, which its package makes, and vCenter's own objects for it."""
        release = f"{name}.{version}"
        labels = {"app.kubernetes.io/name": "vks-terminal"}
        self.namespaces.add(SERVICE_NAMESPACE)
        self.ending.pop(SERVICE_NAMESPACE, None)
        self.objects[("addonrepositories", SERVICE_NAMESPACE, "vks-terminal")] = {
            "metadata": {"name": "vks-terminal", "namespace": SERVICE_NAMESPACE, "labels": dict(labels)},
            "spec": {"targetRepositoryName": "vks-terminal", "fetch": {"imgpkgBundle": {"imageURL": self.catalog_address}}}}
        self.objects[("addonrepositoryinstalls", SERVICE_NAMESPACE, "vks-terminal")] = {
            "metadata": {"name": "vks-terminal", "namespace": SERVICE_NAMESPACE, "labels": dict(labels)},
            "spec": {"addonRepositoryRef": {"name": "vks-terminal", "namespace": SERVICE_NAMESPACE}},
            "status": {"conditions": [{"type": "Ready", "status": "True", "reason": "InfoReported"}]}}
        self.objects[("addoninstalls", SERVICE_NAMESPACE, "vks-terminal")] = {
            "metadata": {"name": "vks-terminal", "namespace": SERVICE_NAMESPACE, "labels": dict(labels)},
            "spec": {"addonRef": {"name": "vks-terminal", "namespace": PUBLIC}, "crossNamespaceSelection": "Allowed",
                     "releaseFilter": {"ref": {"name": release, "namespace": PUBLIC}}, "stopMatchingBehavior": "Delete",
                     "clusters": [{"selector": {"matchExpressions": [{"key": "vks-terminal", "operator": "NotIn", "values": ["disabled"]}]}}]},
            "status": {"conditions": [{"type": "Reconciled", "status": "True", "reason": "ReconcileSucceeded"}]}}
        for plural, made in (("packageinstalls", f"svc-{name}"), ("configmaps", f"svc-{name}.app"),
                             ("serviceaccounts", "sa-vks-terminal-x1y2z"), ("packages", release)):
            self.objects[(plural, SERVICES, made)] = {"metadata": {"name": made, "namespace": SERVICES}}
            self.vcenters.add((plural, SERVICES, made))
        self.reconcile()

    def other_flavor(self):
        """VKS Terminal for vCenter beside this one, as a Supervisor can have it: another product's
        Supervisor Service, with its own vSphere Namespace, toolbox pods and vCenter's objects for it.
        Its names start as this product's do."""
        ns = "svc-vks-terminal-vcenter-ab1cd"
        self.namespaces.add(ns)
        toolbox = {"app.kubernetes.io/name": "vks-terminal-vcenter-toolbox", "app.kubernetes.io/part-of": "vks-terminal-vcenter"}
        self.objects[("pods", ns, "toolbox-ann")] = {"metadata": {"name": "toolbox-ann", "namespace": ns, "labels": toolbox}}
        self.objects[("configmaps", ns, "vks-terminal-vcenter-certificate")] = {
            "metadata": {"name": "vks-terminal-vcenter-certificate", "namespace": ns, "labels": {"app.kubernetes.io/name": "vks-terminal-vcenter"}}}
        for plural, made in (("packageinstalls", "svc-vks-terminal-vcenter.example.com"), ("configmaps", "svc-vks-terminal-vcenter.example.com.app"),
                             ("serviceaccounts", "sa-vks-terminal-vcenter-x1y2z"), ("packages", "vks-terminal-vcenter.example.com.0.5.0")):
            self.objects[(plural, SERVICES, made)] = {"metadata": {"name": made, "namespace": SERVICES}}
        self.objects[("images", ns, "vks-terminal-vcenter-0a1b2c-v1")] = {"metadata": {"name": "vks-terminal-vcenter-0a1b2c-v1", "namespace": ns}}
        return {k: v for k, v in self.objects.items() if "vcenter" in k[1] or "vcenter" in k[2]}

    def unserve(self):
        """What becomes of all that once the service is uninstalled: the Supervisor deletes the
        service's vSphere Namespace with what is in it, and vCenter its own objects."""
        for key in [k for k in self.objects if k[1] == SERVICE_NAMESPACE or (k in self.vcenters and not self.keeps)]:
            del self.objects[key]
        if SERVICE_NAMESPACE in self.namespaces:
            self.namespaces.discard(SERVICE_NAMESPACE)
            self.ending[SERVICE_NAMESPACE] = self.namespace_lingers
        self.reconcile()

    def selected(self, namespace, labels):
        """The release a cluster gets, if an AddonInstall of the add-on selects it: the one its
        AddonInstall pins, or this version's. None if none selects it."""
        for (plural, ns, _), install in self.objects.items():
            if plural != "addoninstalls" or install["spec"].get("addonRef", {}).get("name") != "vks-terminal":
                continue
            if install["spec"].get("crossNamespaceSelection") != "Allowed" and ns != namespace:
                continue
            for entry in install["spec"].get("clusters", []):
                selector = entry.get("selector", {})
                if all(labels.get(k) == v for k, v in selector.get("matchLabels", {}).items()) and all(
                        labels.get(e["key"]) not in e["values"] for e in selector.get("matchExpressions", []) if e["operator"] == "NotIn"):
                    return install["spec"].get("releaseFilter", {}).get("ref", {}).get("name") or f"{PACKAGE}.{VERSION}"
        return None

    def reconcile(self):
        """What VKS does with the add-on's registration and its AddonInstalls: it lists the catalog's
        releases, gives every cluster an AddonInstall selects the add-on, and takes it off the rest."""
        registered = any(plural == "addonrepositoryinstalls" for plural, _, _ in self.objects)
        own = {("addons", "vks-terminal"), ("addonreleases", f"{PACKAGE}.{VERSION}"), ("addonconfigdefinitions", f"{PACKAGE}.{VERSION}"),
               ("packages", f"{PACKAGE}.{VERSION}"), ("configmaps", "vks-terminal.pkgr")}
        for plural, name in own:
            if registered:
                self.objects.setdefault((plural, PUBLIC, name), {
                    "metadata": {"name": name, "namespace": PUBLIC, "labels": {"addon.kubernetes.vmware.com/addon-name": "vks-terminal"}},
                    "spec": {"addonRef": {"name": "vks-terminal"}}})
            elif not self.keeps:
                self.objects.pop((plural, PUBLIC, name), None)
        for (plural, namespace, name), cluster in list(self.objects.items()):
            if plural != "clusters":
                continue
            key = ("clusteraddons", namespace, f"{name}-vks-terminal")
            release = self.selected(namespace, cluster["metadata"]["labels"])
            addon = self.objects.get(key)
            if release and (addon is None or addon["status"]["releaseRef"]["name"] != release):
                labels = {"addon.kubernetes.vmware.com/addon-name": "vks-terminal", "cluster.x-k8s.io/cluster-name": name}
                self.objects[key] = {"metadata": {"name": key[2], "namespace": namespace, "labels": dict(labels)},
                                     "spec": {"addonRef": {"name": "vks-terminal", "namespace": PUBLIC}, "clusterName": name},
                                     "status": {"releaseRef": {"name": release, "namespace": PUBLIC}}, "waits": self.readies_after}
                self.objects.setdefault(("addonconfigs", namespace, key[2]), {
                    "metadata": {"name": key[2], "namespace": namespace, "labels": dict(labels),
                                 "annotations": {"clusteraddon.addons.kubernetes.vmware.com/owned-for-deletion": "true"}}})
                self.objects[("configmaps", namespace, key[2])] = {
                    "metadata": {"name": key[2], "namespace": namespace}, "data": {"addonVersion": release.rsplit(PACKAGE + ".", 1)[-1]}}
            elif release and addon is not None:
                addon.pop("leaves", None)
            elif not release and addon is not None and "leaves" not in addon:
                addon["leaves"] = self.leaves_after
        self.passes(0)

    def passes(self, reads):
        """`reads` more times the ClusterAddons were listed: a new one gets nearer to Ready, and one
        that VKS takes off its cluster nearer to gone, with the AddonConfig VKS may delete and the
        settings ConfigMap."""
        for key, addon in [(k, o) for k, o in self.objects.items() if k[0] == "clusteraddons"]:
            addon["waits"] = max(0, addon.get("waits", 0) - reads)
            if "leaves" not in addon:
                continue
            addon["leaves"] -= reads
            if addon["leaves"] < 0 or (reads == 0 and addon["leaves"] == 0):
                del self.objects[key]
                self.objects.pop(("configmaps", key[1], key[2]), None)
                config = self.objects.get(("addonconfigs", key[1], key[2]))
                if config and "clusteraddon.addons.kubernetes.vmware.com/owned-for-deletion" in config["metadata"].get("annotations", {}):
                    del self.objects[("addonconfigs", key[1], key[2])]

    def has(self, plural):
        return sorted(f"{ns}/{name}" for (p, ns, name) in self.objects if p == plural)


def repository(name, labelled=True):
    """An AddonRepository of the add-on: known by its label, or by the package it offers."""
    offerings = json.dumps({"repositoryVersion": "1.0.0", "packages": {PACKAGE: {"versions": []}}})
    return {"metadata": {"name": name, "namespace": PUBLIC, "labels": {"app.kubernetes.io/name": "vks-terminal"} if labelled else {},
                         "annotations": {"addons.kubernetes.vmware.com/package-offerings": offerings}},
            "spec": {"targetRepositoryName": name}}


class FakeVCenter(Fake):
    """A vCenter and its Supervisors. A Supervisor is known by the host it is called at: the
    first is 127.0.0.1, as vCenter is, and a second is localhost.

    `catalog` is vCenter's Supervisor Services: name -> {"state", "versions": {version: state}};
    `packages` the Supervisor Service files it was given; `signed_in` the user and password of
    the last sign-in, as user:password."""

    def reset(self):
        super().reset()
        self.supervisors = {"sup-1": Supervisor("test", "127.0.0.1")}
        self.catalog = {}
        self.packages = []
        self.signed_in = ""

    @property
    def supervisor(self):
        return self.supervisors["sup-1"]

    def second_supervisor(self):
        self.supervisors["sup-2"] = Supervisor("other", "localhost")
        return self.supervisors["sup-2"]

    def install(self, supervisor=None, version="0.1.0", status="CONFIGURED", name=PACKAGE):
        """The Supervisor Service as an earlier run left it."""
        supervisor = supervisor or self.supervisor
        supervisor.service = [name, version, status]
        self.catalog.setdefault(name, {"state": "ACTIVATED", "versions": {}})["versions"][version] = "ACTIVATED"
        if status == "CONFIGURED":
            supervisor.serve(name, version)

    def session(self, method, path):
        return path in ("/api/session", "/wcp/login")

    def answer(self, method, path, query, body, headers):
        if path == "/wcp/login" or path.startswith(("/apis/", "/api/v1/")):
            host = headers.get("Host", "").rsplit(":", 1)[0] if ":" in headers.get("Host", "") else headers.get("Host", "")
            for supervisor in self.supervisors.values():
                if supervisor.host == host:
                    return self.kubernetes(supervisor, method, path, query, body, headers)
            return 500, {"message": f"no Supervisor is at {host}"}
        if method == "GET" and path == "/":
            return 200, {}
        if method == "GET" and path == "/certs/download.zip":
            # vCenter's CA list, as it gives it: each CA for Linux, macOS and Windows, with its CRL.
            ca, other = (self.folder / "ca.pem").read_text(), (self.folder / "server.pem").read_text()
            archive = io.BytesIO()
            with zipfile.ZipFile(archive, "w") as z:
                for name, text in (("certs/lin/0a1b2c3d.0", other), ("certs/lin/4e5f6a7b.0", ca), ("certs/lin/4e5f6a7b.r0", "a CRL"),
                                   ("certs/mac/4e5f6a7b.0", ca), ("certs/win/4e5f6a7b.0.crt", ca)):
                    z.writestr(name, text)
            return 200, archive.getvalue()
        if path == "/api/session":
            if method == "DELETE":
                return 204, None
            self.signed_in = base64.b64decode(headers.get("Authorization", "")[len("Basic "):]).decode()
            return (201, "test-session") if self.signed_in == f"{USER}:{PASSWORD}" else (401, {"error_type": "UNAUTHENTICATED"})
        if headers.get("vmware-api-session-id") != "test-session":
            return 401, {"error_type": "UNAUTHENTICATED"}
        if not path.startswith(MANAGEMENT + "/"):
            return 500, {"message": f"a call the installer must not make: {method} {path}"}
        return self.management(method, path[len(MANAGEMENT):], query, body)

    # --- vCenter's namespace-management API ---

    def management(self, method, path, query, body):
        missing = 404, {"error_type": "NOT_FOUND", "messages": [{"default_message": f"{path} was not found"}]}
        request = json.loads(body) if body else {}
        if path == "/supervisor-services" and method == "GET":
            return 200, [{"supervisor_service": name, "state": service["state"]} for name, service in self.catalog.items()]
        if path == "/supervisors/summaries":
            return 200, {"items": [{"supervisor": i, "info": {"name": s.name, "APIEndpoint": self.endpoint(s)}}
                                   for i, s in self.supervisors.items()]}
        match = re.fullmatch(r"/supervisors/([^/]+)/(summary|supervisor-services)(?:/([^/]+))?", path)
        if match and match[1] in self.supervisors:
            supervisor, what, name = self.supervisors[match[1]], match[2], match[3]
            if what == "summary":
                return 200, {"APIEndpoint": self.endpoint(supervisor)}
            key = ("service", "", "")
            if name is None and method == "GET":
                service = supervisor.service
                return 200, {"supervisor_services": [{"supervisor_service": service[0], "current_version": service[1],
                                                      "config_status": service[2]}] if service else []}
            if method == "POST":
                name = request["supervisor_service"]
            if method in ("POST", "PUT"):
                assert request["accept_unverified_service"] is True, request
                if request["version"] not in self.catalog.get(name, {"versions": {}})["versions"]:
                    return 400, {"messages": [{"default_message": f"vCenter has no version {request['version']} of {name}"}]}
                if supervisor.not_ready > 0:
                    supervisor.not_ready -= 1
                    return 500, {"messages": [{"args": [name, request["version"], match[1]], "default_message":
                                               f"Failed to create Supervisor Service ({name}) version ({request['version']}) on cluster ({match[1]}). "
                                               "The service account is not ready. Please try again later."}]}
                supervisor.appears = supervisor.appears_after if method == "POST" else 0
                supervisor.service = [name, request["version"], "CONFIGURING"]
                supervisor.waits = supervisor.configures_after
                return 204, None
            found = supervisor.service and supervisor.service[0] == name
            if found and method == "GET" and supervisor.appears > 0:
                supervisor.appears -= 1
                return missing
            if not found and supervisor.leaving.get(key, 0) > 0:
                supervisor.leaving[key] -= 1
                return 200, {"config_status": "REMOVING"}
            if not found:
                return missing
            if method == "DELETE":
                supervisor.service = None
                supervisor.leaving[key] = supervisor.lingers
                supervisor.unserve()
                return 204, None
            if supervisor.service[2] == "CONFIGURING":
                if supervisor.waits > 0:
                    supervisor.waits -= 1
                elif supervisor.fails:
                    supervisor.service[2], supervisor.messages = "ERROR", [{"default_message": supervisor.fails}]
                else:
                    supervisor.service[2] = "CONFIGURED"
                    # The catalog the service's package registers is the one in the file vCenter was given.
                    for text in self.packages:
                        named = re.search(r"catalog: (\S+)", text)
                        if named and f"version: {supervisor.service[1]}" in text:
                            supervisor.catalog_address = named[1]
                    supervisor.serve(supervisor.service[0], supervisor.service[1])
            return 200, {"config_status": supervisor.service[2], "current_version": supervisor.service[1], "messages": supervisor.messages}
        if path == "/supervisor-services" and method == "POST":
            return self.add(request["carvel_spec"]["version_spec"]["content"], new=True)
        match = re.fullmatch(r"/supervisor-services/([^/]+)(/versions(?:/([^/]+))?)?", path)
        if not match:
            return 500, {"message": f"a call the installer must not make: {method} {path}"}
        name, versions, version = match.groups()
        service = self.catalog.get(name)
        if service is None:
            return missing
        if versions and version is None:
            if method == "POST":
                return self.add(request["carvel_spec"]["content"], new=False)
            return 200, [{"version": v} for v in service["versions"]]
        if version is not None and version not in service["versions"]:
            return missing
        if method == "PATCH":
            state = {"action=activate": "ACTIVATED", "action=deactivate": "DEACTIVATED"}[query]
            if version is None:
                service["state"] = state
            else:
                service["versions"][version] = state
            return 204, None
        if method == "DELETE":
            if any(s.service and s.service[0] == name and version in (None, s.service[1]) for s in self.supervisors.values()):
                return 400, {"messages": [{"default_message": f"{name} is in use on a Supervisor"}]}
            if version is None:
                del self.catalog[name]
            else:
                del service["versions"][version]
            return 204, None
        return 200, {"state": service["state"] if version is None else service["versions"][version]}

    def endpoint(self, supervisor):
        return supervisor.host if self.port == 443 else f"{supervisor.host}:{self.port}"

    def add(self, content, new):
        """A Supervisor Service file, given to vCenter's catalog: a new service, or a new version."""
        text = base64.b64decode(content).decode()
        self.packages.append(text)
        name = re.search(r"^  refName: (\S+)", text, re.M)[1].strip("\"'")
        version = re.search(r"^  version: (\S+)", text, re.M)[1].strip("\"'")
        if new and name in self.catalog:
            return 400, {"messages": [{"default_message": f"vCenter has {name} already"}]}
        self.catalog.setdefault(name, {"state": "ACTIVATED", "versions": {}})["versions"][version] = "ACTIVATED"
        return 201, None

    # --- A Supervisor's Kubernetes API ---

    def kubernetes(self, supervisor, method, path, query, body, headers):
        def refuse(code, message):
            return code, {"kind": "Status", "status": "Failure", "message": message, "code": code}

        if path == "/wcp/login":
            supervisor.signed_in = base64.b64decode(headers.get("Authorization", "")[len("Basic "):]).decode()
            if supervisor.signed_in != f"{USER}:{PASSWORD}":
                return refuse(401, "Unauthorized")
            return 200, {"session_id": "test-token-" + supervisor.name}
        if headers.get("Authorization") != "Bearer test-token-" + supervisor.name:
            return refuse(401, "Unauthorized")
        # An API group, and the version of it the Supervisor prefers.
        match = re.fullmatch(r"/apis/([a-z0-9.-]+)", path)
        if match and method == "GET":
            if match[1] not in supervisor.groups:
                return refuse(404, "the server could not find the requested resource")
            version = supervisor.groups[match[1]]
            return 200, {"kind": "APIGroup", "name": match[1], "preferredVersion": {"groupVersion": f"{match[1]}/{version}", "version": version}}
        # vSphere Namespaces: one that the Supervisor is deleting is still found for a while.
        going = {"metadata": {"deletionTimestamp": "now"}, "status": {"phase": "Terminating"}}
        if path == "/api/v1/namespaces" and method == "GET":
            if ("list", "namespaces") in supervisor.forbidden:
                return refuse(403, "namespaces is forbidden")
            # A Supervisor labels the vSphere Namespace it makes for a service with the first part of the service's name.
            def labels(n):
                return {"appplatform.vmware.com/serviceId": n[len("svc-"):].rsplit("-", 1)[0]} if n.startswith("svc-") else {}
            return 200, {"items": [{"metadata": {"name": n, "labels": labels(n)}, "status": {"phase": "Active"}} for n in sorted(supervisor.namespaces)]
                         + [{"metadata": {"name": n, "labels": labels(n), **going["metadata"]}, "status": going["status"]} for n in sorted(supervisor.ending)]}
        match = re.fullmatch(r"/api/v1/namespaces/([a-z0-9-]+)", path)
        if match and method == "GET":
            if match[1] in supervisor.namespaces:
                return 200, {"metadata": {"name": match[1]}, "status": {"phase": "Active"}}
            if supervisor.ending.get(match[1], 0) > 0:
                supervisor.ending[match[1]] -= 1
                return 200, {"metadata": {"name": match[1], **going["metadata"]}, "status": going["status"]}
            supervisor.ending.pop(match[1], None)
            return refuse(404, f'namespaces "{match[1]}" not found')
        for base, plurals in TYPES.items():
            match = re.fullmatch(re.escape(base) + r"(?:/namespaces/([a-z0-9-]+))?/([a-z]+)(?:/([a-z0-9.-]+))?", path)
            if match and match[2] in plurals:
                break
        else:
            return refuse(500, f"a call the installer must not make: {method} {path}")
        namespace, plural, name = match.groups()
        verb = {"GET": "list" if name is None else "get", "POST": "create", "DELETE": "delete"}.get(method, method)
        if (verb, plural) in supervisor.forbidden:
            return refuse(403, f'{plural} is forbidden: User "{USER}" cannot {verb} resource "{plural}"')
        if plural == "addonreleases" and method == "GET" and name is None:
            if any(p == "addonrepositoryinstalls" for p, _, _ in supervisor.objects) and supervisor.lists_after > 0:
                supervisor.lists_after -= 1
                return 200, {"items": []}
        if plural == "clusteraddons" and method == "GET" and name is None:
            supervisor.passes(1)
        if name is None and method == "GET":
            wanted = dict(pair.split("=", 1) for pair in urllib.parse.parse_qs(query).get("labelSelector", [""])[0].split(",") if pair)
            items = []
            for (p, ns, _), o in sorted(supervisor.objects.items()):
                labels = o.get("metadata", {}).get("labels", {})
                if p == plural and namespace in (None, ns) and all(labels.get(k) == v for k, v in wanted.items()):
                    items.append(self.shown(plural, o))
            return 200, {"items": items}
        if name is None and method == "POST":
            sent = body.decode()
            if headers.get("Content-Type") == "application/yaml":
                obj = from_yaml(sent)
            else:
                obj = json.loads(sent)
            assert obj["metadata"]["namespace"] == namespace, (obj, namespace)
            key = (plural, namespace, obj["metadata"]["name"])
            if key in supervisor.objects:
                return refuse(409, f'{plural} "{key[2]}" already exists')
            if plural == "addoninstalls" and namespace not in supervisor.namespaces:
                return refuse(404, f'namespaces "{namespace}" not found')
            supervisor.objects[key] = obj
            supervisor.reconcile()
            return 201, obj
        key = (plural, namespace, name)
        if key not in supervisor.objects:
            if supervisor.leaving.get(key, 0) > 0:
                supervisor.leaving[key] -= 1
                return 200, {"metadata": {"name": name, "namespace": namespace, "deletionTimestamp": "now"}}
            return refuse(404, f'{plural} "{name}" not found')
        if method == "DELETE":
            if plural == "addonrepositories" and any(
                    p == "addonrepositoryinstalls" and o["spec"]["addonRepositoryRef"]["name"] == name
                    for (p, _, _), o in list(supervisor.objects.items()) + [(k, {"spec": {"addonRepositoryRef": {"name": k[2]}}})
                                                                              for k, n in supervisor.leaving.items() if n > 0]):
                return refuse(403, f"AddonRepository {name} is in use by an AddonRepositoryInstall")
            del supervisor.objects[key]
            if plural in ("addonrepositoryinstalls", "pods", "configmaps"):
                supervisor.leaving[key] = supervisor.lingers
            supervisor.reconcile()
            return 200, {}
        return 200, self.shown(plural, supervisor.objects[key])

    @staticmethod
    def shown(plural, obj):
        """An object as the Supervisor gives it, with what VKS says of it: that a registration is
        ready, unless the object says otherwise itself, and whether a ClusterAddon is Ready."""
        says = {"addonrepositoryinstalls": {"type": "Ready", "status": "True", "reason": "InfoReported"},
                "addoninstalls": {"type": "Reconciled", "status": "True", "reason": "ReconcileSucceeded"}}
        if plural in says and "status" not in obj:
            return {**obj, "status": {"conditions": [says[plural]]}}
        if "waits" not in obj:
            return obj
        ready = {"type": "Ready", "status": "True", "reason": "InfoReported"}
        if obj["waits"] > 0:
            ready = {"type": "Ready", "status": "False", "reason": "Reconciling", "message": "the add-on is being installed"}
        if "leaves" in obj:
            return {**{k: v for k, v in obj.items() if k not in ("waits", "leaves")},
                    "metadata": {**obj["metadata"], "deletionTimestamp": "now"}}
        return {**{k: v for k, v in obj.items() if k != "waits"}, "status": {**obj["status"], "conditions": [ready]}}


def from_yaml(text):
    """One document of addonrepository.yaml, as the Supervisor would keep it: just what the
    installer reads back. The text itself is kept too, as `sent`."""
    def field(pattern):
        found = re.search(pattern, text, re.M)
        return found[1].strip("\"'") if found else ""

    kind = field(r"^kind: (\S+)")
    name = field(r"^metadata:\n(?:  .*\n)*?  name: (\S+)")
    obj = {"kind": kind, "metadata": {"name": name, "namespace": field(r"^  namespace: (\S+)"), "labels": {}, "annotations": {}},
           "spec": {}, "sent": text}
    if field(r"^    app\.kubernetes\.io/name: (\S+)"):
        obj["metadata"]["labels"]["app.kubernetes.io/name"] = field(r"^    app\.kubernetes\.io/name: (\S+)")
    offerings = re.search(r"^    addons\.kubernetes\.vmware\.com/package-offerings: '(.*)'$", text, re.M)
    if offerings:
        obj["metadata"]["annotations"]["addons.kubernetes.vmware.com/package-offerings"] = offerings[1]
    if kind == "AddonRepositoryInstall":
        obj["spec"]["addonRepositoryRef"] = {"name": field(r"^  addonRepositoryRef:\n    name: (\S+)"), "namespace": PUBLIC}
    else:
        obj["spec"]["fetch"] = {"imgpkgBundle": {"imageURL": field(r"^      imageURL: (\S+)")}}
    return obj


class FakeVcfa(Fake):
    """A VCF Automation, which sends its root CA with its certificate.

    `plugins` is its UI plugins, by ID: each has what it was registered with, and `plugin_status`,
    `zip` (the upload) and `published` ("all", a list of organization names, or None). `orgs` is
    its organizations: name -> ID. `ready_after` is how many times a plugin is asked for after its
    upload before it is ready; `unpacks` whether it gets ready at all. `says_tenants` is whether
    it answers which organizations a plugin is published to; `publishes` whether it does what it
    says when it is asked to publish one; and `keeps` whether a plugin that is deleted is there still."""

    certificate = "chain.pem"

    def reset(self):
        super().reset()
        self.plugins = {}
        self.orgs = {"acme": "urn:vcloud:org:1", "globex": "urn:vcloud:org:2"}
        self.ready_after = 0
        self.unpacks = True
        self.says_tenants = True
        self.publishes = True
        self.keeps = False
        self.exchanged = ""  # the provider API token given last
        self.made = 0

    @property
    def url(self):
        return f"https://{self.address}"

    def install(self, version="0.1.0", name="VKS Terminal", vendor="vks-terminal"):
        """A plugin as an earlier run left it."""
        self.made += 1
        plugin_id = f"urn:vcloud:uiPlugin:{self.made}"
        self.plugins[plugin_id] = {"id": plugin_id, "pluginName": name, "vendor": vendor, "version": version,
                                   "plugin_status": "ready", "zip": b"", "published": "all"}
        return plugin_id

    def settings(self, plugin_id=None):
        """The settings in the plugin uploaded last (assets/config.json), and the names in its zip."""
        plugin = self.plugins[plugin_id or sorted(self.plugins)[-1]]
        with zipfile.ZipFile(io.BytesIO(plugin["zip"])) as z:
            return json.loads(z.read("assets/config.json")), z.namelist()

    def session(self, method, path):
        return path in ("/oauth/provider/token", "/cloudapi/1.0.0/sessions/current")

    def answer(self, method, path, query, body, headers):
        def refuse(code, message):
            return code, {"minorErrorCode": "BAD_REQUEST", "message": message}

        if method == "GET" and path == "/":
            return 200, {}
        if path == "/oauth/provider/token":
            form = urllib.parse.parse_qs(body.decode())
            self.exchanged = form.get("refresh_token", [""])[0]
            if form.get("grant_type") != ["refresh_token"] or self.exchanged != PROVIDER_TOKEN:
                return 400, {"error": "invalid_grant", "error_description": "Invalid refresh token"}
            return 200, {"access_token": ACCESS_TOKEN, "token_type": "Bearer", "expires_in": 1800}
        if headers.get("Authorization") != "Bearer " + ACCESS_TOKEN:
            return refuse(401, "This operation is denied.")
        if path == "/cloudapi/1.0.0/sessions/current" and method == "DELETE":
            return 204, None
        match = re.fullmatch(r"/transfer/(.+)/plugin\.zip", path)
        if match and method == "PUT" and match[1] in self.plugins:
            plugin = self.plugins[match[1]]
            assert headers.get("Content-Type") == "application/octet-stream", headers.get("Content-Type")
            assert len(body) == plugin["size"], (len(body), plugin["size"])
            plugin["zip"], plugin["waits"] = body, self.ready_after
            return 200, None
        if not path.startswith("/cloudapi/"):
            return refuse(500, f"a call the installer must not make: {method} {path}")
        assert headers.get("Accept") == "application/json;version=9.1.0", headers.get("Accept")
        if path == "/cloudapi/1.0.0/orgs" and method == "GET":
            assert query.startswith("filter=name=="), query
            name = query[len("filter=name=="):]
            return 200, {"resultTotal": int(name in self.orgs), "values": [{"id": self.orgs[name], "name": name}] if name in self.orgs else []}
        shown = ("id", "pluginName", "vendor", "version", "plugin_status", "description", "license", "link",
                 "tenant_scoped", "provider_scoped", "enabled")
        if path == "/cloudapi/extensions/ui":
            if method == "GET":
                return 200, [{k: v for k, v in p.items() if k in shown} for p in self.plugins.values()]
            request = json.loads(body)
            self.made += 1
            plugin_id = f"urn:vcloud:uiPlugin:{self.made}"
            self.plugins[plugin_id] = {**request, "id": plugin_id, "plugin_status": "unavailable", "zip": b"", "published": None}
            return 201, {k: v for k, v in self.plugins[plugin_id].items() if k in shown}
        match = re.fullmatch(r"/cloudapi/extensions/ui/([^/]+)(/plugin|/tenants/publishAll|/tenants/publish|/tenants)?", path)
        if not match:
            return refuse(500, f"a call the installer must not make: {method} {path}")
        plugin = self.plugins.get(match[1])
        if plugin is None:
            return refuse(404, f"No plugin {match[1]}")
        if match[2] == "/plugin" and method == "POST":
            request = json.loads(body)
            assert request["fileName"] == "plugin.zip", request
            plugin["size"] = request["size"]
            return 204, None, {"Link": f'<{self.url}/transfer/{match[1]}/plugin.zip>;rel="upload:default";type="application/octet-stream"'}
        if match[2] == "/tenants" and method == "GET":
            if not self.says_tenants:
                return refuse(404, "No such resource")
            names = list(self.orgs) if plugin["published"] == "all" else plugin["published"] or []
            return 200, [{"name": name, "id": self.orgs[name]} for name in names]
        if match[2] == "/tenants/publishAll" and method == "POST":
            plugin["published"] = "all"
            return 200, []
        if match[2] == "/tenants/publish" and method == "POST":
            refs = json.loads(body)
            assert all(self.orgs.get(r["name"]) == r["id"] for r in refs), refs
            if self.publishes:
                plugin["published"] = [r["name"] for r in refs]
            return 200, refs
        if method == "DELETE":
            if not self.keeps:
                del self.plugins[match[1]]
            return 204, None
        if plugin["zip"] and plugin["plugin_status"] != "ready" and self.unpacks:
            if plugin["waits"] > 0:
                plugin["waits"] -= 1
            else:
                plugin["plugin_status"] = "ready"
        return 200, {k: v for k, v in plugin.items() if k in shown}
