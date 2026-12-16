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
    """One Supervisor, as the add-on's installer sees it.

    `service` is the Supervisor Service on it, as [name, version, status], or None; `objects` the
    add-on API's objects, by (plural, namespace, name); `namespaces` its vSphere Namespaces.
    `configures_after` is how many times the service is asked for before it is CONFIGURED,
    `lists_after` how many times the AddonReleases are before VKS lists this version's, and
    `lingers` how many times a deleted service or AddonRepositoryInstall is still found.
    `appears_after` is how many times a service just installed is asked for before vCenter finds
    it: once, as a vCenter answers "not found" straight after it took the install. `not_ready` is
    how many times vCenter refuses to install the service yet, as it can for a service it was
    given a moment ago."""

    def __init__(self, name, host):
        self.name, self.host = name, host
        self.service = None
        self.messages = []
        self.objects = {}
        self.namespaces = {"team-a", "team-b"}
        self.configures_after = self.lists_after = self.lingers = 0
        self.appears_after = 1
        self.not_ready = 0
        self.appears = 0  # the times a service just installed is still not found
        self.fails = ""  # why the service ends up in ERROR, if it does
        self.leaving = {}  # what was deleted and is still found: its key -> the times left
        self.signed_in = ""

    def register(self, name="vks-terminal-stable", install=True):
        """The per-vSphere-Namespace way's registration, as an earlier run left it."""
        self.objects[("addonrepositories", PUBLIC, name)] = repository(name)
        if install:
            self.objects[("addonrepositoryinstalls", PUBLIC, name)] = {
                "metadata": {"name": name, "namespace": PUBLIC}, "spec": {"addonRepositoryRef": {"name": name, "namespace": PUBLIC}}}

    def enable(self, namespace, name="vks-terminal"):
        """An AddonInstall of the add-on in a vSphere Namespace."""
        self.objects[("addoninstalls", namespace, name)] = {
            "metadata": {"name": name, "namespace": namespace}, "spec": {"addonRef": {"name": "vks-terminal", "namespace": PUBLIC}}}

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
        (supervisor or self.supervisor).service = [name, version, status]
        self.catalog.setdefault(name, {"state": "ACTIVATED", "versions": {}})["versions"][version] = "ACTIVATED"

    def session(self, method, path):
        return path in ("/api/session", "/wcp/login")

    def answer(self, method, path, query, body, headers):
        if path == "/wcp/login" or path.startswith(("/apis/", "/api/v1/")):
            host = headers.get("Host", "").rsplit(":", 1)[0] if ":" in headers.get("Host", "") else headers.get("Host", "")
            for supervisor in self.supervisors.values():
                if supervisor.host == host:
                    return self.kubernetes(supervisor, method, path, body, headers)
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
                return 204, None
            if supervisor.service[2] == "CONFIGURING":
                if supervisor.waits > 0:
                    supervisor.waits -= 1
                elif supervisor.fails:
                    supervisor.service[2], supervisor.messages = "ERROR", [{"default_message": supervisor.fails}]
                else:
                    supervisor.service[2] = "CONFIGURED"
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

    def kubernetes(self, supervisor, method, path, body, headers):
        def refuse(code, message):
            return code, {"kind": "Status", "status": "Failure", "message": message, "code": code}

        if path == "/wcp/login":
            supervisor.signed_in = base64.b64decode(headers.get("Authorization", "")[len("Basic "):]).decode()
            if supervisor.signed_in != f"{USER}:{PASSWORD}":
                return refuse(401, "Unauthorized")
            return 200, {"session_id": "test-token-" + supervisor.name}
        if headers.get("Authorization") != "Bearer test-token-" + supervisor.name:
            return refuse(401, "Unauthorized")
        match = re.fullmatch(r"/api/v1/namespaces/([a-z0-9-]+)", path)
        if match and method == "GET":
            return (200, {"metadata": {"name": match[1]}}) if match[1] in supervisor.namespaces else refuse(404, f'namespaces "{match[1]}" not found')
        match = re.fullmatch(ADDONS + r"(?:/namespaces/([a-z0-9-]+))?/([a-z]+)(?:/([a-z0-9.-]+))?", path)
        if not match:
            return refuse(500, f"a call the installer must not make: {method} {path}")
        namespace, plural, name = match.groups()
        if plural == "addonreleases" and method == "GET" and name is None:
            registered = any(p == "addonrepositoryinstalls" for p, _, _ in supervisor.objects)
            if registered and supervisor.lists_after > 0:
                supervisor.lists_after -= 1
                registered = False
            return 200, {"items": [{"metadata": {"name": f"{PACKAGE}.{VERSION}", "namespace": PUBLIC},
                                    "spec": {"addonRef": {"name": "vks-terminal"}}}] if registered else []}
        if plural not in ("addonrepositories", "addonrepositoryinstalls", "addoninstalls"):
            return refuse(500, f"a call the installer must not make: {method} {path}")
        if name is None and method == "GET":
            items = [o for (p, ns, _), o in sorted(supervisor.objects.items()) if p == plural and namespace in (None, ns)]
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
            if plural == "addonrepositoryinstalls":
                supervisor.leaving[key] = supervisor.lingers
            return 200, {}
        return 200, supervisor.objects[key]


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
    upload before it is ready; `unpacks` whether it gets ready at all."""

    certificate = "chain.pem"

    def reset(self):
        super().reset()
        self.plugins = {}
        self.orgs = {"acme": "urn:vcloud:org:1", "globex": "urn:vcloud:org:2"}
        self.ready_after = 0
        self.unpacks = True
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
        match = re.fullmatch(r"/cloudapi/extensions/ui/([^/]+)(/plugin|/tenants/publishAll|/tenants/publish)?", path)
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
        if match[2] == "/tenants/publishAll" and method == "POST":
            plugin["published"] = "all"
            return 200, []
        if match[2] == "/tenants/publish" and method == "POST":
            refs = json.loads(body)
            assert all(self.orgs.get(r["name"]) == r["id"] for r in refs), refs
            plugin["published"] = [r["name"] for r in refs]
            return 200, refs
        if method == "DELETE":
            del self.plugins[match[1]]
            return 204, None
        if plugin["zip"] and plugin["plugin_status"] != "ready" and self.unpacks:
            if plugin["waits"] > 0:
                plugin["waits"] -= 1
            else:
                plugin["plugin_status"] = "ready"
        return 200, {k: v for k, v in plugin.items() if k in shown}
