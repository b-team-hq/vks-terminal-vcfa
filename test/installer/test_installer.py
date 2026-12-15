# © Broadcom. All Rights Reserved.
# The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
# SPDX-License-Identifier: Apache-2.0

"""Runs VKS Terminal's installers, whole, against a fake vCenter with its Supervisors and a fake
VCF Automation on this machine (fakes.py), and expects the same of each: the bash and PowerShell
scripts (addon/install-addon, portal/install-plugin and their .ps1), and the Go installer that
replaces them, as "go". Python 3.9 or later and openssl; no packages.

    SHELLS=bash,pwsh python3 test/installer/test_installer.py -v    the scripts
    SHELLS=go INSTALL_VKS_TERMINAL_VCFA=installer/dist/test/install-vks-terminal-vcfa_Linux_x86_64 \\
        python3 test/installer/test_installer.py                    the Go one

The scripts reach a Supervisor on port 443 only, so with them the fake vCenter is on 127.0.0.1:443,
which this user must be allowed to listen on (on Linux: root, or
sysctl net.ipv4.ip_unprivileged_port_start=0).
"""

import hashlib
import io
import json
import os
import pathlib
import shutil
import signal
import ssl
import subprocess
import sys
import tempfile
import time
import unittest
import zipfile

from fakes import ACCESS_TOKEN, ADDONS, MANAGEMENT, PACKAGE, PASSWORD, PROVIDER_TOKEN, PUBLIC, USER, VERSION, FakeVcfa, FakeVCenter, make_certificate

REPO = pathlib.Path(__file__).resolve().parents[2]
SERVICE_FILE = f"""apiVersion: data.packaging.carvel.dev/v1alpha1
kind: PackageMetadata
metadata:
  name: {PACKAGE}
spec:
  displayName: VKS Terminal
---
apiVersion: data.packaging.carvel.dev/v1alpha1
kind: Package
metadata:
  name: {PACKAGE}.{VERSION}
spec:
  refName: {PACKAGE}
  version: {VERSION}
  template:
    spec:
      fetch:
      - inline:
          paths:
            config/release.yaml: |
              #@data/values
              ---
              catalog: ghcr.io/b-team-hq/vks-terminal/catalog:stable
              package: {PACKAGE}
              release: {PACKAGE}.{VERSION}
"""
REPOSITORY_FILE = f"""apiVersion: addons.kubernetes.vmware.com/v1alpha1
kind: AddonRepository
metadata:
  name: vks-terminal-stable
  namespace: {PUBLIC}
  labels:
    app.kubernetes.io/name: vks-terminal
  annotations:
    addons.kubernetes.vmware.com/package-offerings: '{{"packages":{{"{PACKAGE}":{{"versions":[]}}}},"repositoryVersion":"1.0.0"}}'
spec:
  targetRepositoryName: vks-terminal-stable
  version: 1.0.0
  fetch:
    imgpkgBundle:
      imageURL: ghcr.io/b-team-hq/vks-terminal/catalog:stable
---
apiVersion: addons.kubernetes.vmware.com/v1alpha1
kind: AddonRepositoryInstall
metadata:
  name: vks-terminal-stable
  namespace: {PUBLIC}
  labels:
    app.kubernetes.io/name: vks-terminal
spec:
  addonRepositoryRef:
    name: vks-terminal-stable
    namespace: {PUBLIC}
"""
MANIFEST = {"name": "VKS Terminal", "vendor": "vks-terminal", "version": VERSION, "description": "A terminal for VKS clusters",
            "license": "Apache-2.0", "link": "https://example.com/vks-terminal", "scope": ["tenant"],
            "urn": "vmware:vcloud:plugin:vks-terminal", "containerVersion": "9.1.0"}
SERVICE = f"{MANAGEMENT}/supervisors/sup-1/supervisor-services"
CATALOG = f"{MANAGEMENT}/supervisor-services"
# The Go installer to test, as "go": a build whose waits take no time.
GO = os.environ.get("INSTALL_VKS_TERMINAL_VCFA", "")
GO = os.path.abspath(GO) if GO else ""
# The shells to test: those that $SHELLS names, or all that are here.
SHELLS = [s for s in os.environ.get("SHELLS", "").split(",") if s]
if not SHELLS:
    SHELLS = [s for s in ("bash", "pwsh", "powershell") if shutil.which(s) and (os.name != "nt" or s != "bash")]
    SHELLS += ["go"] if GO else []
SCRIPTS = any(s != "go" for s in SHELLS)
# How each option is spelled in PowerShell, where it is not its words run together.
POWERSHELL = {"vcenter": "VCenter", "vcfa": "Vcfa", "pod_vcfa": "PodVcfa"}


class Installer:
    """What the tests of both installers share: the fakes, and how an installer is run in each
    shell (the classes at the end)."""

    shell = ""
    tool = ""  # addon or plugin

    @classmethod
    def setUpClass(cls):
        cls.folder = pathlib.Path(tempfile.mkdtemp())
        cls.addClassCleanup(shutil.rmtree, cls.folder, True)
        make_certificate(cls.folder)
        (cls.folder / "files").mkdir()
        (cls.folder / "files" / "supervisor-service.yaml").write_text(SERVICE_FILE)
        (cls.folder / "files" / "addonrepository.yaml").write_text(REPOSITORY_FILE)
        with zipfile.ZipFile(cls.folder / "plugin.zip", "w", zipfile.ZIP_DEFLATED) as z:
            z.writestr("manifest.json", json.dumps(MANIFEST))
            z.writestr("bundle.js", "// the page\n" * 100)
            z.writestr("assets/logo.svg", "<svg/>")
        # The waits between tries take no time here.
        (cls.folder / "bin").mkdir()
        (cls.folder / "bin" / "sleep").write_text("#!/bin/sh\n")
        (cls.folder / "bin" / "sleep").chmod(0o755)
        cls.start()
        cls.addClassCleanup(cls.fake.stop)

    def defaults(self):
        """The options every run of this installer is given, unless a test says otherwise."""
        raise NotImplementedError

    def command(self, *flags, yes=True, secrets=True, positional=(), **options):
        """The command line that runs the installer in self.shell, and its environment. flags and
        options are in bash's spelling, without dashes; an option that is None is left out, and one
        that is a list is given once for each."""
        shell = self.shell
        options = {**self.defaults(), **options}
        options = {name: value for name, value in options.items() if value is not None}
        flags = (*(["yes"] if yes else []), *flags)
        # The installers talk to this machine only, whatever proxy the tests are run behind.
        env = dict(os.environ)
        for name in ("NO_PROXY", "no_proxy"):
            env[name] = ",".join(filter(None, [env.get(name), "127.0.0.1,localhost,vcenter.test"]))
        for name in ("VSPHERE_USER", "VSPHERE_PASSWORD", "VCFA_PROVIDER_TOKEN", "VCFA_ACCESS_TOKEN"):
            env.pop(name, None)
        if secrets is True:
            secrets = {"VSPHERE_PASSWORD": PASSWORD} if self.tool == "addon" else {"VCFA_PROVIDER_TOKEN": PROVIDER_TOKEN}
        env.update(secrets or {})
        script = REPO / ("addon/install-addon" if self.tool == "addon" else "portal/install-plugin")
        if shell in ("bash", "go"):
            env["PATH"] = f"{self.folder / 'bin'}{os.pathsep}{env['PATH']}"
            args = ["bash", str(script)] if shell == "bash" else [GO, self.tool]
            args += [f"--{f.replace('_', '-')}" for f in flags]
            for name, value in options.items():
                for v in value if isinstance(value, list) else [value]:
                    args += [f"--{name.replace('_', '-')}", v]
            args += positional
        else:
            def spell(name):
                return "-" + POWERSHELL.get(name, "".join(w.capitalize() for w in name.split("_")))

            quoted = [spell(f) for f in flags]
            for name, value in options.items():
                quoted.append(f"{spell(name)} " + ",".join(f"'{v}'" for v in (value if isinstance(value, list) else [value])))
            quoted += [f"'{p}'" for p in positional]
            args = [shell, "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command",
                    f"function global:Start-Sleep {{}}; & '{script}.ps1' {' '.join(quoted)}; exit $LASTEXITCODE"]
        return args, env

    def run_installer(self, *flags, terminal=None, **options):
        """Runs the installer in self.shell: its exit code and what it said. terminal=False runs it
        where there is no terminal to ask on, for certain; otherwise it has the tests' own, if any."""
        args, env = self.command(*flags, **options)
        apart = {}
        if terminal is False:
            apart = {"creationflags": 0x00000008} if os.name == "nt" else {"start_new_session": True}  # DETACHED_PROCESS
        run = subprocess.run(args, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                             stderr=subprocess.STDOUT, timeout=300, **apart)
        # PowerShell may wrap a long error: compare without line breaks.
        return run.returncode, " ".join(run.stdout.decode("utf-8", "replace").split())

    def run_on_terminal(self, answers, *flags, **options):
        """Runs the installer on a terminal of its own, with nothing on its standard input, and
        types each of answers, (question, answer), once its question shows (on_terminal.py). Its
        exit code, and everything the terminal showed: what the installer said, and what was typed
        if it echoed."""
        args, env = self.command(*flags, **options)
        # bash asks, and only then stops the terminal's echo: the answer waits for that.
        pause = "0.5" if self.shell == "bash" else "0"
        run = subprocess.run([sys.executable, str(pathlib.Path(__file__).with_name("on_terminal.py")), json.dumps(answers), pause, *args],
                             env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=300)
        return run.returncode, " ".join(run.stdout.decode("utf-8", "replace").split())

    def interrupt(self, *flags, after, until=None, **options):
        """Runs the installer, and interrupts it as Ctrl-C on a terminal does, once it has signed
        in `after` times (and until() holds, if given): its exit code and what it said."""
        args, env = self.command(*flags, **options)
        with subprocess.Popen(args, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                              start_new_session=True) as run:
            deadline = time.time() + 60
            while (len(self.fake.sessions) < after or (until and not until())) and time.time() < deadline:
                time.sleep(0.1)
            time.sleep(0.5)
            os.killpg(run.pid, signal.SIGINT)
            said = run.communicate(timeout=60)[0].decode("utf-8", "replace")
        # The script ends by the signal, once it has cleaned up, and the Go installer exits 130: a
        # shell that ran either shows 130.
        return 130 if run.returncode == -signal.SIGINT else run.returncode, said

    def needs(self, *shells, posix=False):
        """Skips a test of what only some installers do, or do only on Linux and macOS."""
        if self.shell not in shells or (posix and os.name != "posix"):
            self.skipTest(f"not for {self.shell} on {os.name}")

    def option(self, name):
        """An option as this shell's installer says it in a message."""
        if self.shell in ("bash", "go"):
            return "--" + name.replace("_", "-")
        return "-" + POWERSHELL.get(name, "".join(w.capitalize() for w in name.split("_")))

    def setUp(self):
        self.fake.reset()

    def assertRun(self, result, code, *said):
        self.assertEqual(result[0], code, result[1])
        for text in said:
            self.assertIn(text, result[1])

    def fingerprint(self):
        """The SHA-256 fingerprint of the fakes' CA, as the installers show it."""
        der = ssl.PEM_cert_to_DER_cert((self.folder / "ca.pem").read_text())
        return ":".join(f"{b:02X}" for b in hashlib.sha256(der).digest())


class Addon(Installer):
    """install-addon: the add-on on a Supervisor, one of two ways, as a vSphere administrator."""

    tool = "addon"

    @classmethod
    def start(cls):
        cls.fake = FakeVCenter(cls.folder, 443 if SCRIPTS else 0)

    def defaults(self):
        return {"vcenter": self.fake.address, "user": USER, "ca": str(self.folder / "ca.pem"), "files": str(self.folder / "files")}

    def signs_out(self, supervisors=1):
        """Whatever a run did, it signed in once to vCenter and to each Supervisor, and signed out of vCenter."""
        self.assertEqual(self.fake.sessions, ["POST /api/session", *["POST /wcp/login"] * supervisors, "DELETE /api/session"])

    # --- Status ---

    def test_status(self):
        sup = self.fake.supervisor
        self.assertRun(self.run_installer("status"), 0, "test: not installed")
        self.fake.install()
        self.assertRun(self.run_installer("status"), 0, f"test: every cluster (Supervisor Service {PACKAGE} 0.1.0 CONFIGURED)")
        sup.register()
        sup.enable("team-a")
        self.assertRun(self.run_installer("status"), 0, "test: both ways, which conflict", f"Supervisor Service {PACKAGE} 0.1.0 CONFIGURED;",
                       "per vSphere Namespace: registration vks-terminal-stable; AddonInstalls: team-a/vks-terminal.",
                       f"Keep one: {self.option('remove')} asks about each.")
        sup.service = None
        sup.enable("team-b")
        self.assertRun(self.run_installer("status"), 0,
                       "test: per vSphere Namespace (registration vks-terminal-stable; AddonInstalls: team-a/vks-terminal, team-b/vks-terminal)")
        self.assertEqual(self.fake.changes, [])

    def test_status_shows_every_supervisor(self):
        other = self.fake.second_supervisor()
        other.register()
        self.fake.install()
        self.fake.sessions = []
        self.assertRun(self.run_installer("status"), 0, f"test: every cluster (Supervisor Service {PACKAGE} 0.1.0 CONFIGURED)",
                       "other: per vSphere Namespace (registration vks-terminal-stable; AddonInstalls: none)")
        self.signs_out(supervisors=2)
        self.assertRun(self.run_installer("status", supervisor="other"), 0, "other: per vSphere Namespace")
        self.assertRun(self.run_installer("status", supervisor="another"), 1, "vCenter has no Supervisor another (it has: test, other)")

    def test_status_knows_the_addon_by_what_it_offers(self):
        """A registration without the label is still the add-on's, by the package it offers; and an
        AddonInstall in the service's own namespace is the service's, not the other way's."""
        from fakes import repository
        sup = self.fake.supervisor
        sup.objects[("addonrepositories", PUBLIC, "renamed")] = repository("renamed", labelled=False)
        sup.objects[("addonrepositories", PUBLIC, "someone-elses")] = {
            "metadata": {"name": "someone-elses", "namespace": PUBLIC, "labels": {}, "annotations": {}}, "spec": {}}
        sup.enable("svc-vks-terminal-domain-c9")
        self.assertRun(self.run_installer("status"), 0, "test: per vSphere Namespace (registration renamed; AddonInstalls: none)")

    # --- Every cluster: the Supervisor Service ---

    def test_every_cluster(self):
        sup = self.fake.supervisor
        sup.configures_after = 2
        result = self.run_installer()
        self.assertRun(result, 0, "Installing the add-on for every cluster, the quickstart's way",
                       f"Adding {PACKAGE} {VERSION} to vCenter's Supervisor Services",
                       f"Supervisor test has {PACKAGE} {VERSION}. VKS reads the add-on's catalog within minutes")
        self.assertEqual(sup.service, [PACKAGE, VERSION, "CONFIGURED"])
        self.assertEqual(self.fake.packages, [SERVICE_FILE])
        self.assertEqual(self.fake.changes, [f"POST {CATALOG}", f"POST {SERVICE}"])
        self.signs_out()
        # Again: there already, and nothing changes.
        self.fake.changes = []
        self.assertRun(self.run_installer("every_cluster"), 0, f"Supervisor test has {PACKAGE} {VERSION} already (CONFIGURED)")
        self.assertEqual(self.fake.changes, [])

    def test_every_cluster_upgrades(self):
        self.fake.install(version="0.1.0")
        self.assertRun(self.run_installer("every_cluster"), 0, f"Adding {PACKAGE} {VERSION} to vCenter's Supervisor Services",
                       f"Supervisor test has {PACKAGE} {VERSION}.")
        self.assertEqual(self.fake.supervisor.service, [PACKAGE, VERSION, "CONFIGURED"])
        self.assertEqual(self.fake.changes, [f"POST {CATALOG}/{PACKAGE}/versions", f"PUT {SERVICE}/{PACKAGE}"])
        self.assertEqual(json.loads(self.fake.calls[[c[0] for c in self.fake.calls].index("PUT")][2]),
                         {"version": VERSION, "accept_unverified_service": True})

    def test_every_cluster_uses_what_vcenter_has(self):
        """A version vCenter has already is not added again; a deactivated one is activated."""
        self.fake.catalog[PACKAGE] = {"state": "DEACTIVATED", "versions": {VERSION: "DEACTIVATED"}}
        self.assertRun(self.run_installer("every_cluster"), 0, f"Supervisor test has {PACKAGE} {VERSION}.")
        self.assertEqual(self.fake.changes, [f"PATCH {CATALOG}/{PACKAGE}?action=activate",
                                             f"PATCH {CATALOG}/{PACKAGE}/versions/{VERSION}?action=activate", f"POST {SERVICE}"])
        self.assertEqual(self.fake.catalog[PACKAGE], {"state": "ACTIVATED", "versions": {VERSION: "ACTIVATED"}})

    def test_every_cluster_refuses(self):
        sup = self.fake.supervisor
        cases = {
            "the same version, in ERROR": (lambda: self.fake.install(version=VERSION, status="ERROR"),
                                           f"Supervisor test has {PACKAGE} {VERSION} in ERROR; the vSphere Client says why"),
            "a newer version": (lambda: self.fake.install(version="99.0.0"),
                                f"Supervisor test has {PACKAGE} 99.0.0, newer than this release's {VERSION}. Changed nothing."),
            "a release, over this pre-release's": (lambda: self.fake.install(version=VERSION + "+build.2") if False else self.fake.install(version="99.0.0-rc.1"),
                                                   "newer than this release's"),
            "another VKS Terminal service": (lambda: self.fake.install(name="vks-terminal.other.example"),
                                             "Supervisor test has another VKS Terminal Supervisor Service, vks-terminal.other.example: take it off first"),
            "the other way": (lambda: (sup.register(), sup.enable("team-a")),
                              "Supervisor test has the per-vSphere-Namespace way (registration vks-terminal-stable; AddonInstalls: team-a/vks-terminal), "
                              "and a Supervisor has one way only. Changed nothing"),
            "an AddonInstall alone": (lambda: sup.enable("team-b"), "has the per-vSphere-Namespace way (registration none; AddonInstalls: team-b/vks-terminal)"),
        }
        for name, (before, said) in cases.items():
            with self.subTest(case=name):
                self.fake.reset()
                sup = self.fake.supervisor
                before()
                self.assertRun(self.run_installer("every_cluster"), 1, said)
                self.assertEqual(self.fake.changes, [])
                self.signs_out()

    def test_every_cluster_fails_on_the_supervisor(self):
        sup = self.fake.supervisor
        sup.configures_after, sup.fails = 1, "made-up failure"
        self.assertRun(self.run_installer("every_cluster"), 1, f"{PACKAGE} is in ERROR on the Supervisor: made-up failure")
        self.fake.reset()
        self.fake.supervisor.configures_after = 1000
        self.assertRun(self.run_installer("every_cluster"), 1, f"{PACKAGE} on Supervisor test is CONFIGURING after 10 minutes")
        self.signs_out()

    # --- Per vSphere Namespace: the registration, and AddonInstalls ---

    def test_per_namespace(self):
        sup = self.fake.supervisor
        self.assertRun(self.run_installer("per_namespace"), 0, f"Creating AddonRepository vks-terminal-stable in {PUBLIC}",
                       f"Creating AddonRepositoryInstall vks-terminal-stable in {PUBLIC}", "Supervisor test offers the add-on.")
        self.assertEqual((sup.has("addonrepositories"), sup.has("addonrepositoryinstalls"), sup.has("addoninstalls")),
                         ([f"{PUBLIC}/vks-terminal-stable"], [f"{PUBLIC}/vks-terminal-stable"], []))
        sent = [o["sent"] for o in sup.objects.values()]
        if self.shell not in ("bash", "go"):
            # PowerShell sends a document that follows a --- with the line break after it.
            sent = [s.lstrip("\n") for s in sent]
        self.assertEqual("---\n".join(sent), REPOSITORY_FILE)
        self.assertEqual(self.fake.changes, [f"POST {ADDONS}/namespaces/{PUBLIC}/addonrepositories",
                                             f"POST {ADDONS}/namespaces/{PUBLIC}/addonrepositoryinstalls"])
        self.signs_out()
        self.fake.changes = []
        self.assertRun(self.run_installer("per_namespace"), 0, "Supervisor test has the add-on's registration (vks-terminal-stable) already")
        self.assertEqual(self.fake.changes, [])

    def test_per_namespace_enable(self):
        sup = self.fake.supervisor
        sup.lists_after = 2
        self.assertRun(self.run_installer("per_namespace", enable=["team-a", "team-b"]), 0,
                       f"Waiting until VKS lists {PACKAGE}.{VERSION} (it reads the catalog within minutes)",
                       "Turning the add-on on in vSphere Namespace team-a, for its clusters labelled vks-terminal=enabled",
                       "Turning the add-on on in vSphere Namespace team-b", "Supervisor test offers the add-on.")
        self.assertEqual(sup.has("addoninstalls"), ["team-a/vks-terminal", "team-b/vks-terminal"])
        self.assertEqual(sup.objects[("addoninstalls", "team-a", "vks-terminal")], {
            "apiVersion": "addons.kubernetes.vmware.com/v1alpha1", "kind": "AddonInstall",
            "metadata": {"name": "vks-terminal", "namespace": "team-a", "labels": {"app.kubernetes.io/name": "vks-terminal"}},
            "spec": {"addonRef": {"name": "vks-terminal", "namespace": PUBLIC}, "crossNamespaceSelection": "Blocked",
                     "stopMatchingBehavior": "Delete", "clusters": [{"selector": {"matchLabels": {"vks-terminal": "enabled"}}}]}})
        # One more vSphere Namespace later: only its AddonInstall is new.
        sup.namespaces.add("team-c")
        self.fake.changes = []
        self.assertRun(self.run_installer("per_namespace", enable=["team-a", "team-c"]), 0, "Turning the add-on on in vSphere Namespace team-c")
        self.assertEqual(self.fake.changes, [f"POST {ADDONS}/namespaces/team-c/addoninstalls"])
        self.fake.changes = []
        self.assertRun(self.run_installer("per_namespace", enable=["team-a", "team-c"]), 0,
                       "Supervisor test has the add-on's registration (vks-terminal-stable), and AddonInstalls in team-a team-c, already")
        self.assertEqual(self.fake.changes, [])

    def test_per_namespace_refuses(self):
        cases = {
            "the other way": (lambda sup: self.fake.install(), {},
                              f"Supervisor test has the Supervisor Service {PACKAGE}, and a Supervisor has one way only. Changed nothing"),
            "a vSphere Namespace that is not there": (lambda sup: None, {"enable": ["team-a", "nowhere"]},
                                                      "Supervisor test has no vSphere Namespace nowhere. Changed nothing."),
            "another registration, cut short": (lambda sup: sup.register("another", install=False), {},
                                                "Supervisor test has another registration of the add-on, another, without its AddonRepositoryInstall. Changed nothing"),
        }
        for name, (before, options, said) in cases.items():
            with self.subTest(case=name):
                self.fake.reset()
                before(self.fake.supervisor)
                self.assertRun(self.run_installer("per_namespace", **options), 1, said)
                self.assertEqual(self.fake.changes, [])
                self.signs_out()

    def test_per_namespace_finishes_a_run_cut_short(self):
        sup = self.fake.supervisor
        sup.register(install=False)
        self.assertRun(self.run_installer("per_namespace"), 0, "AddonRepository vks-terminal-stable is there already",
                       f"Creating AddonRepositoryInstall vks-terminal-stable in {PUBLIC}")
        self.assertEqual(self.fake.changes, [f"POST {ADDONS}/namespaces/{PUBLIC}/addonrepositoryinstalls"])

    def test_per_namespace_not_listed(self):
        self.fake.supervisor.lists_after = 1000
        self.assertRun(self.run_installer("per_namespace", enable=["team-a"]), 1,
                       f"VKS lists no {PACKAGE}.{VERSION} after 10 minutes. The registration is in place, without AddonInstalls: run this again later.")
        self.assertEqual(self.fake.supervisor.has("addoninstalls"), [])

    # --- Remove ---

    def test_remove_the_service(self):
        sup = self.fake.supervisor
        self.fake.install(version="0.1.0")
        self.fake.catalog[PACKAGE]["versions"]["0.0.9"] = "ACTIVATED"
        sup.lingers = 2
        self.assertRun(self.run_installer("remove"), 0, f"Removed {PACKAGE} from Supervisor test", f"Removed {PACKAGE} from vCenter's Supervisor Services")
        self.assertEqual((sup.service, self.fake.catalog), (None, {}))
        self.assertEqual(self.fake.changes, [
            f"DELETE {SERVICE}/{PACKAGE}",
            f"PATCH {CATALOG}/{PACKAGE}/versions/0.1.0?action=deactivate", f"DELETE {CATALOG}/{PACKAGE}/versions/0.1.0",
            f"PATCH {CATALOG}/{PACKAGE}/versions/0.0.9?action=deactivate", f"DELETE {CATALOG}/{PACKAGE}/versions/0.0.9",
            f"PATCH {CATALOG}/{PACKAGE}?action=deactivate", f"DELETE {CATALOG}/{PACKAGE}"])
        self.signs_out()
        self.assertRun(self.run_installer("remove"), 0, "Supervisor test has neither way: nothing to remove")

    def test_remove_keeps_the_service_another_supervisor_has(self):
        other = self.fake.second_supervisor()
        self.fake.install()
        self.fake.install(other)
        self.assertRun(self.run_installer("remove", supervisor="test"), 0, f"Removed {PACKAGE} from Supervisor test")
        self.assertEqual((self.fake.supervisor.service, other.service, list(self.fake.catalog)), (None, [PACKAGE, "0.1.0", "CONFIGURED"], [PACKAGE]))
        self.assertEqual(self.fake.changes, [f"DELETE {SERVICE}/{PACKAGE}"])

    def test_remove_the_registration(self):
        sup = self.fake.supervisor
        sup.register()
        sup.enable("team-a")
        sup.enable("team-b")
        sup.lingers = 2
        self.assertRun(self.run_installer("remove"), 0,
                       "Supervisor test has the per-vSphere-Namespace way: registration vks-terminal-stable; AddonInstalls: team-a/vks-terminal, team-b/vks-terminal.",
                       "Deleted AddonInstall team-a/vks-terminal", "Deleted AddonInstall team-b/vks-terminal",
                       "Deleted AddonRepositoryInstall vks-terminal-stable", "Deleted AddonRepository vks-terminal-stable")
        self.assertEqual(sup.objects, {})
        self.assertEqual(self.fake.changes, [
            f"DELETE {ADDONS}/namespaces/team-a/addoninstalls/vks-terminal", f"DELETE {ADDONS}/namespaces/team-b/addoninstalls/vks-terminal",
            f"DELETE {ADDONS}/namespaces/{PUBLIC}/addonrepositoryinstalls/vks-terminal-stable",
            f"DELETE {ADDONS}/namespaces/{PUBLIC}/addonrepositories/vks-terminal-stable"])
        self.signs_out()

    def test_remove_both_ways(self):
        sup = self.fake.supervisor
        self.fake.install()
        sup.register()
        self.assertRun(self.run_installer("remove"), 0, f"Removed {PACKAGE} from Supervisor test", "Deleted AddonRepository vks-terminal-stable")
        self.assertEqual((sup.service, sup.objects, self.fake.catalog), (None, {}, {}))

    def test_remove_registration_that_stays(self):
        sup = self.fake.supervisor
        sup.register()
        sup.lingers = 1000
        self.assertRun(self.run_installer("remove"), 1,
                       f"AddonRepositoryInstall vks-terminal-stable is still there after 5 minutes: run {self.option('remove')} again later")
        self.assertEqual(sup.has("addonrepositories"), [f"{PUBLIC}/vks-terminal-stable"])

    # --- A private registry ---

    def test_registry(self):
        mirror = "mirror.example.com:5443/vks"
        self.assertRun(self.run_installer("every_cluster", registry=mirror + "/"), 0, f"The add-on catalog: {mirror}/vks-terminal/catalog")
        self.assertEqual(self.fake.packages, [SERVICE_FILE.replace("ghcr.io/b-team-hq/", mirror + "/")])
        self.fake.reset()
        self.assertRun(self.run_installer("per_namespace", registry=mirror), 0, f"The add-on catalog: {mirror}/vks-terminal/catalog")
        sent = self.fake.supervisor.objects[("addonrepositories", PUBLIC, "vks-terminal-stable")]
        self.assertEqual(sent["spec"]["fetch"]["imgpkgBundle"]["imageURL"], f"{mirror}/vks-terminal/catalog:stable")
        self.fake.reset()
        for registry in ("Mirror.example.com", "https://mirror.example.com", "mirror.example.com//vks"):
            with self.subTest(registry=registry):
                self.assertRun(self.run_installer("every_cluster", registry=registry), 1, "must look like registry.example.com[:port][/path], in lower case")
        (self.folder / "other").mkdir(exist_ok=True)
        (self.folder / "other" / "supervisor-service.yaml").write_text(SERVICE_FILE.replace("ghcr.io/", "registry.example.com/"))
        self.assertRun(self.run_installer("every_cluster", registry=mirror, files=str(self.folder / "other")), 1,
                       f"supervisor-service.yaml names no add-on catalog to fetch from {mirror}")
        self.assertRun(self.run_installer("every_cluster", files=str(self.folder / "none")), 1, "cannot read")
        self.assertEqual((self.fake.changes, self.fake.sessions), ([], []))

    # --- What it is given, and what it refuses before it connects ---

    def test_refuses(self):
        cases = {
            "two ways at once": (("status", "remove"), {}, "one of"),
            "enable without the way": (("every_cluster",), {"enable": ["team-a"]}, f"{self.option('enable')} goes with {self.option('per_namespace')}"),
            "a name that is no vSphere Namespace's": (("per_namespace",), {"enable": ["Team_A"]}, "not a vSphere Namespace name: Team_A"),
            "an address that is not a host": (("status",), {"vcenter": "https://vc.example.com/ui"}, "vCenter's address must be a host name"),
            "a CA file that is not one": (("status",), {"ca": str(self.folder / "files" / "supervisor-service.yaml")}, "is not a PEM certificate file"),
            "a user name with a password in it": (("status",), {"user": USER + ":secret"}, "unexpected characters in the user name"),
        }
        for name, (flags, options, said) in cases.items():
            with self.subTest(case=name):
                self.assertRun(self.run_installer(*flags, **options), 1, said)
        self.assertEqual(self.fake.sessions, [])

    def test_no_such_supervisor(self):
        self.assertRun(self.run_installer("status", supervisor="another"), 1, "vCenter has no Supervisor another (it has: test)")
        self.fake.supervisors = {}
        self.assertRun(self.run_installer("status"), 1, "vCenter has no Supervisor")
        self.assertRun(self.run_installer("every_cluster"), 1, "vCenter has no Supervisor")
        self.assertEqual(self.fake.changes, [])

    def test_more_than_one_supervisor(self):
        other = self.fake.second_supervisor()
        self.assertRun(self.run_installer("every_cluster", terminal=False), 1, f"pass {self.option('supervisor')} NAME, or run this in a")
        self.assertEqual(self.fake.changes, [])
        self.assertRun(self.run_installer("every_cluster", supervisor="other"), 0, f"Supervisor other has {PACKAGE} {VERSION}.")
        self.assertEqual((self.fake.supervisor.service, other.service), (None, [PACKAGE, VERSION, "CONFIGURED"]))

    def test_vcenter_refuses(self):
        """What vCenter or the Supervisor refuses ends the run, with what it said, and the vCenter session is signed out."""
        cases = {
            # name: (set up, flags, faults, what it says)
            "the sign-in": (None, ("status",), [("POST", "/api/session", [401])], ["vCenter did not accept the login (HTTP 401"]),
            "the Supervisor's sign-in": (None, ("status",), [("POST", "/wcp/login", [401])], ["Supervisor test did not accept the login"]),
            "its Supervisors": (None, ("status",), [("GET", ".*/supervisors/summaries", [(403, "made-up refusal")])], ["HTTP 403", "made-up refusal"]),
            "the registrations": (None, ("status",), [("GET", ".*/addonrepositories", [(403, "made-up refusal")])],
                                  ["made-up refusal"]),
            "the service": (None, ("every_cluster",), [("POST", CATALOG, [(400, "made-up refusal")])],
                            ["made-up refusal", f"vCenter did not take {PACKAGE} {VERSION}"]),
            "the install": (None, ("every_cluster",), [("POST", SERVICE, [(400, "made-up refusal")])], ["made-up refusal", f"vCenter did not install {PACKAGE}"]),
            "the upgrade": ("installed", ("every_cluster",), [("PUT", f"{SERVICE}/{PACKAGE}", [(400, "made-up refusal")])],
                            ["made-up refusal", f"vCenter did not upgrade {PACKAGE}"]),
            "the removal": ("installed", ("remove",), [("DELETE", f"{SERVICE}/{PACKAGE}", [(400, "made-up refusal")])],
                            ["made-up refusal", f"vCenter did not remove {PACKAGE}"]),
            "the registration": (None, ("per_namespace",), [("POST", ".*/addonrepositories", [(403, "made-up refusal")])],
                                 ["made-up refusal", "could not create AddonRepository vks-terminal-stable"]),
            "an AddonInstall's deletion": ("enabled", ("remove",), [("DELETE", ".*/addoninstalls/.*", [(403, "made-up refusal")])],
                                           ["made-up refusal", "could not delete namespaces/team-a/addoninstalls/vks-terminal"]),
        }
        for name, (before, flags, faults, says) in cases.items():
            with self.subTest(case=name):
                self.fake.reset()
                if before == "installed":
                    self.fake.install()
                if before == "enabled":
                    self.fake.supervisor.register()
                    self.fake.supervisor.enable("team-a")
                self.fake.faults = faults
                self.assertRun(self.run_installer(*flags), 1, *says)
                self.assertEqual(self.fake.sessions[-1], "POST /api/session" if name == "the sign-in" else "DELETE /api/session")

    # --- A name this machine cannot resolve ---

    def test_resolve(self):
        self.needs("bash", "go")
        name = "vcenter.test" if self.fake.port == 443 else f"vcenter.test:{self.fake.port}"
        self.assertRun(self.run_installer("status", vcenter=name, resolve=f"vcenter.test:{self.fake.port}:127.0.0.1"), 0, "test: not installed")
        self.signs_out()
        self.fake.sessions = []
        code, said = self.run_installer("status", vcenter=name)
        self.assertEqual((code, self.fake.sessions), (1, []), said)

    # --- On a terminal, and without one ---

    def test_asks_on_the_terminal(self):
        """With nothing given, it asks for everything, on the terminal and not on standard input; it
        shows the CA it would trust, which it finds in vCenter's CA list; and the password does not show."""
        self.needs("bash", "go", posix=True)
        answers = [("vCenter's address (e.g. vcenter.example.com): ", self.fake.address),
                   ("vSphere user (e.g. administrator@vsphere.local): ", USER),
                   ("Trust this CA for vCenter and the Supervisor? [y/N] ", "y"),
                   (f"Password for {USER} (hidden): ", PASSWORD),
                   (f"Install {PACKAGE} {VERSION} on Supervisor test, as unverified? [y/N] ", "yes")]
        code, shown = self.run_on_terminal(answers, yes=False, secrets=False, vcenter=None, user=None, ca=None)
        self.assertRun((code, shown), 0, "vCenter's certificate is signed by this root CA:", "Test CA", f"SHA-256 fingerprint {self.fingerprint()}",
                       "Check the fingerprint against the CA your browser shows for 127.0.0.1, or ask whoever runs your CA.",
                       "VKS Terminal's Supervisor Service is not signed: vCenter installs it as unverified.",
                       f"Supervisor test has {PACKAGE} {VERSION}.")
        self.assertNotIn(PASSWORD, shown)
        self.assertEqual((self.fake.signed_in, self.fake.supervisor.service), (f"{USER}:{PASSWORD}", [PACKAGE, VERSION, "CONFIGURED"]))
        self.signs_out()

    def test_asks_which_supervisor(self):
        self.needs("bash", "go", posix=True)
        other = self.fake.second_supervisor()
        code, shown = self.run_on_terminal([("vCenter has more than one Supervisor. Which one (test, other): ", "other")], "per_namespace")
        self.assertRun((code, shown), 0, "Supervisor other offers the add-on.")
        self.assertEqual((self.fake.supervisor.has("addonrepositories"), other.has("addonrepositories")), ([], [f"{PUBLIC}/vks-terminal-stable"]))

    def test_no_is_no(self):
        self.needs("bash", "go", posix=True)
        sup = self.fake.supervisor
        # A CA is trusted only on a yes, which --yes does not give; without it, nobody signs in.
        for answer in ("", "n", "yes please"):
            with self.subTest(trust=answer):
                code, shown = self.run_on_terminal([("Trust this CA for vCenter and the Supervisor? [y/N] ", answer)], ca=None)
                self.assertRun((code, shown), 1, "CA not trusted: pass it with --ca FILE")
                self.assertEqual((self.fake.sessions, self.fake.changes), ([], []))
        # Anything but yes to the question about the change itself changes nothing, and signs out.
        code, shown = self.run_on_terminal([("as unverified? [y/N] ", "n")], yes=False)
        self.assertRun((code, shown), 1, "Changed nothing.")
        self.assertEqual(self.fake.changes, [])
        self.signs_out()
        code, shown = self.run_on_terminal([("Register the add-on on Supervisor test, and add its AddonInstall in team-a? [y/N] ", "")],
                                           "per_namespace", yes=False, enable=["team-a"])
        self.assertRun((code, shown), 1, "Changed nothing.")
        self.assertEqual(self.fake.changes, [])
        self.fake.install()
        code, shown = self.run_on_terminal([(f"Take the Supervisor Service {PACKAGE} 0.1.0 off Supervisor test? The add-on comes off every cluster. [y/N] ", "no")],
                                           "remove", yes=False)
        self.assertRun((code, shown), 1, "Changed nothing.")
        self.assertEqual((self.fake.changes, sup.service), ([], [PACKAGE, "0.1.0", "CONFIGURED"]))

    def test_remove_asks_about_each_way(self):
        """A Supervisor with both ways: --remove asks about each, and a no keeps that one."""
        self.needs("bash", "go", posix=True)
        service = (f"Take the Supervisor Service {PACKAGE} 0.1.0 off Supervisor test? "
                   "The add-on comes off every cluster that no vSphere Namespace's AddonInstall selects. [y/N] ")
        registration = "Delete these? Each AddonInstall takes the add-on off its vSphere Namespace's clusters. [y/N] "
        cases = {
            # name: (answers, exit code, what it says, whether the service is left, whether the registration is)
            "the service only": (("y", "n"), 1, [f"Removed {PACKAGE} from Supervisor test", "Changed nothing more."], False, True),
            "the registration only": (("n", "y"), 0, [f"Kept {PACKAGE}", "Deleted AddonRepository vks-terminal-stable"], True, False),
            "neither": (("n", "n"), 1, [f"Kept {PACKAGE}", "Changed nothing."], True, True),
        }
        for name, (answers, code, says, service_left, registration_left) in cases.items():
            with self.subTest(case=name):
                self.fake.reset()
                sup = self.fake.supervisor
                self.fake.install()
                sup.register()
                sup.enable("team-a")
                result = self.run_on_terminal([(service, answers[0]), (registration, answers[1])], "remove", yes=False)
                self.assertRun(result, code, "Supervisor test has the per-vSphere-Namespace way: registration vks-terminal-stable; AddonInstalls: team-a/vks-terminal.", *says)
                self.assertEqual((sup.service is not None, bool(sup.objects)), (service_left, registration_left))
                self.signs_out()

    def test_without_a_terminal(self):
        """Where it cannot ask, it says what to pass instead, and changes nothing."""
        self.needs("bash", "go")
        cases = {
            "no vCenter": ({"vcenter": None}, "pass --vcenter HOST, or run this in a terminal"),
            "no user": ({"user": None}, "pass --user USER, or run this in a terminal"),
            "no password": ({"secrets": False}, "set VSPHERE_PASSWORD, or run this in a terminal"),
            "no yes": ({"yes": False}, f"Install {PACKAGE} {VERSION} on Supervisor test, as unverified? Answer in a terminal, or pass --yes."),
            "no CA": ({"ca": None}, f"SHA-256 fingerprint {self.fingerprint()}. Once you have checked that, pass the CA with --ca FILE, or answer in a terminal."),
        }
        for name, (options, said) in cases.items():
            with self.subTest(case=name):
                self.fake.reset()
                self.assertRun(self.run_installer(terminal=False, **options), 1, said)
                self.assertEqual(self.fake.changes, [])

    def test_interrupted(self):
        """Ctrl-C signs out of vCenter."""
        self.needs("bash", "go", posix=True)
        self.fake.slow = [("GET", ".*/supervisors/summaries", 30)]
        code, said = self.interrupt("status", after=1)
        self.assertEqual((code, self.fake.sessions), (130, ["POST /api/session", "DELETE /api/session"]), said)
        self.assertNotIn("test:", said)


class Plugin(Installer):
    """install-plugin: the portal plugin in VCF Automation, as a provider administrator."""

    tool = "plugin"

    @classmethod
    def start(cls):
        cls.fake = FakeVcfa(cls.folder)

    def defaults(self):
        return {"vcfa": self.fake.url, "ca": str(self.folder / "ca.pem")}

    def install(self, *flags, **options):
        options.setdefault("positional", [str(self.folder / "plugin.zip")])
        return self.run_installer(*flags, **options)

    def ca(self):
        return (self.folder / "ca.pem").read_text()

    def test_install(self):
        result = self.install(org=["acme"])
        self.assertRun(result, 0, f"Registering VKS Terminal {VERSION}", "Uploading the plugin (",
                       f"Installed VKS Terminal {VERSION} (urn:vcloud:uiPlugin:1), published to acme only.")
        (plugin,) = self.fake.plugins.values()
        self.assertEqual({k: plugin[k] for k in ("pluginName", "vendor", "description", "version", "license", "link",
                                                 "tenant_scoped", "provider_scoped", "enabled", "published")},
                         {"pluginName": "VKS Terminal", "vendor": "vks-terminal", "description": MANIFEST["description"], "version": VERSION,
                          "license": "Apache-2.0", "link": MANIFEST["link"], "tenant_scoped": True, "provider_scoped": False,
                          "enabled": True, "published": ["acme"]})
        settings, names = self.fake.settings()
        # The CA goes into the plugin, for toolbox pods; the rest is the zip as it was.
        self.assertEqual(settings["ca"].strip(), self.ca().strip())
        self.assertEqual(set(settings), {"ca"})
        self.assertEqual(sorted(names), ["assets/config.json", "assets/logo.svg", "bundle.js", "manifest.json"])
        self.assertEqual(self.fake.sessions, ["POST /oauth/provider/token", "DELETE /cloudapi/1.0.0/sessions/current"])
        self.assertEqual(self.fake.exchanged, PROVIDER_TOKEN)

    def test_install_for_every_organization(self):
        self.assertRun(self.install("all_orgs", pod_vcfa="https://vcfa.internal.example.com", registry="mirror.example.com:5443/vks/"), 0,
                       f"Installed VKS Terminal {VERSION} (urn:vcloud:uiPlugin:1), published to every organization.")
        (plugin,) = self.fake.plugins.values()
        self.assertEqual(plugin["published"], "all")
        settings, _ = self.fake.settings()
        self.assertEqual({k: v for k, v in settings.items() if k != "ca"},
                         {"vcfaUrl": "https://vcfa.internal.example.com", "registry": "mirror.example.com:5443/vks"})

    def test_replaces_the_installed_plugin(self):
        old = self.fake.install("0.1.0")
        self.fake.install("0.1.0", name="Another plugin", vendor="someone")
        self.assertRun(self.install(org=["acme", "globex"]), 0, f"Removing VKS Terminal 0.1.0 ({old})",
                       f"Installed VKS Terminal {VERSION} (urn:vcloud:uiPlugin:3), published to acme globex only.")
        self.assertEqual(sorted((p["pluginName"], p["version"]) for p in self.fake.plugins.values()),
                         [("Another plugin", "0.1.0"), ("VKS Terminal", VERSION)])
        self.assertEqual(self.fake.plugins["urn:vcloud:uiPlugin:3"]["published"], ["acme", "globex"])

    def test_remove(self):
        self.assertRun(self.run_installer("remove"), 0, "VKS Terminal is not installed")
        self.assertEqual(self.fake.changes, [])
        old = self.fake.install("0.1.0")
        other = self.fake.install("0.1.0", name="Another plugin", vendor="someone")
        self.assertRun(self.run_installer("remove"), 0, f"Removing VKS Terminal 0.1.0 ({old})", "Removed VKS Terminal.")
        self.assertEqual(list(self.fake.plugins), [other])
        self.assertEqual(self.fake.sessions[-1], "DELETE /cloudapi/1.0.0/sessions/current")

    def test_refuses(self):
        zipped = [str(self.folder / "plugin.zip")]
        (self.folder / "not.zip").write_text("not a zip")
        cases = {
            "organizations and every organization": (("all_orgs",), {"org": ["acme"], "positional": zipped}, f"{self.option('org')} and {self.option('all_orgs')} cannot go together"),
            "remove for one organization": (("remove",), {"org": ["acme"]}, f"{self.option('remove')} removes the plugin for every organization"),
            "an address that is not one": (("all_orgs",), {"vcfa": "https://vcfa.example.com/provider", "positional": zipped}, "VCF Automation's address must look like https://host[:port]"),
            "an address for pods that is not one": (("all_orgs",), {"pod_vcfa": "vcfa.example.com", "positional": zipped}, f"{self.option('pod_vcfa')} must look like https://host[:port]"),
            "an organization's name with a space": ((), {"org": ["ac me"], "positional": zipped}, "unexpected characters in the organization name"),
            "a CA file that is not one": (("all_orgs",), {"ca": str(self.folder / "not.zip"), "positional": zipped}, "is not a PEM certificate file"),
            "a registry that is not one": (("all_orgs",), {"registry": "https://mirror.example.com", "positional": zipped}, "must look like registry.example.com[:port][/path], in lower case"),
            "a file that is no plugin": (("all_orgs",), {"positional": [str(self.folder / "not.zip")]}, "is not a plugin zip (no manifest.json)"),
        }
        for name, (flags, options, said) in cases.items():
            with self.subTest(case=name):
                self.assertRun(self.run_installer(*flags, **options), 1, said)
        self.assertEqual((self.fake.sessions, self.fake.changes), ([], []))

    def test_no_such_organization(self):
        self.fake.install("0.1.0")
        self.assertRun(self.install(org=["acme", "initech"]), 1, "VCF Automation has no organization initech. Changed nothing.")
        self.assertEqual(self.fake.changes, [])
        self.assertEqual(self.fake.sessions[-1], "DELETE /cloudapi/1.0.0/sessions/current")

    def test_an_access_token_is_the_callers(self):
        """With VCFA_ACCESS_TOKEN nothing is exchanged, and the session is left as it is."""
        self.assertRun(self.install("all_orgs", secrets={"VCFA_ACCESS_TOKEN": ACCESS_TOKEN}), 0, "published to every organization")
        self.assertEqual(self.fake.sessions, [])
        self.assertRun(self.install("all_orgs", secrets={"VCFA_ACCESS_TOKEN": "another-token"}), 1, "HTTP 401")

    def test_vcfa_refuses(self):
        ui = "/cloudapi/extensions/ui"
        cases = {
            # name: (installed before, faults or what the fake does, what it says, how many plugins are left)
            "the token": (False, [("POST", "/oauth/provider/token", [400])], ["VCF Automation did not accept the provider API token (HTTP 400"], 0),
            "the list of plugins": (False, [("GET", ui, [(403, "made-up refusal")])], ["HTTP 403", "made-up refusal"], 0),
            "the old plugin's removal": (True, [("DELETE", ui + "/.*", [(400, "made-up refusal")])], ["made-up refusal"], 1),
            "the registration": (True, [("POST", ui, [(400, "made-up refusal")])], ["made-up refusal", "VKS Terminal is not installed now: run this again"], 0),
            "the upload": (False, [("PUT", "/transfer/.*", [(500, "made-up refusal")])], ["made-up refusal", "VKS Terminal is not installed now: run this again"], 1),
            "the publishing": (False, [("POST", ui + "/.*/tenants/publishAll", [(400, "made-up refusal")])],
                               ["made-up refusal", "VKS Terminal is installed, and not published: run this again"], 1),
        }
        for name, (installed, faults, says, left) in cases.items():
            with self.subTest(case=name):
                self.fake.reset()
                if installed:
                    self.fake.install("0.1.0")
                self.fake.faults = faults
                self.assertRun(self.install("all_orgs"), 1, *says)
                self.assertEqual(len(self.fake.plugins), left)

    def test_upload_that_is_not_unpacked(self):
        self.fake.ready_after = 3
        self.assertRun(self.install("all_orgs"), 0, "published to every organization")
        self.fake.reset()
        self.fake.unpacks = False
        self.assertRun(self.install("all_orgs"), 1, "VCF Automation did not accept the plugin (its status after 2 minutes: unavailable)",
                       "VKS Terminal is not installed now: run this again")

    # --- A name this machine cannot resolve ---

    def test_resolve(self):
        self.needs("bash", "go")
        self.fake.install("0.1.0")
        url = f"https://vcenter.test:{self.fake.port}"
        self.assertRun(self.run_installer("remove", vcfa=url, resolve=f"vcenter.test:{self.fake.port}:127.0.0.1"), 0, "Removed VKS Terminal.")
        self.fake.sessions = []
        code, said = self.run_installer("remove", vcfa=url)
        self.assertEqual((code, self.fake.sessions), (1, []), said)

    # --- On a terminal, and without one ---

    def test_asks_on_the_terminal(self):
        """With nothing given, it asks for everything, on the terminal and not on standard input; it
        shows the root CA VCF Automation sends, which goes into the plugin once trusted; and the
        token does not show."""
        self.needs("bash", "go", posix=True)
        answers = [("VCF Automation's address (e.g. https://vcfa.example.com): ", self.fake.address),  # a bare host name means https
                   ("Organizations to publish VKS Terminal to, separated by spaces or commas (Enter: every one): ", "acme, globex"),
                   ("Trust this CA, here and in toolbox pods? [y/N] ", "y"),
                   ("VCF Automation provider API token (hidden): ", PROVIDER_TOKEN),
                   (f"Install VKS Terminal {VERSION} in VCF Automation, published to acme globex only? [y/N] ", "y")]
        code, shown = self.run_on_terminal(answers, yes=False, secrets=False, vcfa=None, ca=None, positional=[str(self.folder / "plugin.zip")])
        self.assertRun((code, shown), 0, "VCF Automation's certificate is signed by this root CA:", "Test CA", f"SHA-256 fingerprint {self.fingerprint()}",
                       "Check the fingerprint against the CA your browser shows for 127.0.0.1, or ask whoever runs your CA.",
                       f"Installed VKS Terminal {VERSION} (urn:vcloud:uiPlugin:1), published to acme globex only.")
        self.assertNotIn(PROVIDER_TOKEN, shown)
        (plugin,) = self.fake.plugins.values()
        self.assertEqual((plugin["published"], self.fake.exchanged), (["acme", "globex"], PROVIDER_TOKEN))
        settings, _ = self.fake.settings()
        self.assertEqual(settings, {"ca": self.ca().strip()})
        self.assertEqual(self.fake.sessions, ["POST /oauth/provider/token", "DELETE /cloudapi/1.0.0/sessions/current"])

    def test_enter_is_every_organization(self):
        self.needs("bash", "go", posix=True)
        answers = [("separated by spaces or commas (Enter: every one): ", "")]
        self.assertRun(self.run_on_terminal(answers, positional=[str(self.folder / "plugin.zip")]), 0, "published to every organization.")
        (plugin,) = self.fake.plugins.values()
        self.assertEqual(plugin["published"], "all")

    def test_no_is_no(self):
        self.needs("bash", "go", posix=True)
        zipped = [str(self.folder / "plugin.zip")]
        old = self.fake.install("0.1.0")
        # A CA is trusted only on a yes, which --yes does not give; without it, no token is sent.
        for answer in ("", "n", "yes please"):
            with self.subTest(trust=answer):
                code, shown = self.run_on_terminal([("Trust this CA, here and in toolbox pods? [y/N] ", answer)], "all_orgs", ca=None, positional=zipped)
                self.assertRun((code, shown), 1, "CA not trusted: pass it with --ca FILE")
                self.assertEqual((self.fake.sessions, self.fake.changes), ([], []))
        # Anything but yes to the question about the change itself changes nothing, and ends the session.
        question = f"Replace VKS Terminal 0.1.0 in VCF Automation with {VERSION}, published to every organization? [y/N] "
        code, shown = self.run_on_terminal([(question, "n")], "all_orgs", yes=False, positional=zipped)
        self.assertRun((code, shown), 1, "Changed nothing.")
        code, shown = self.run_on_terminal([("Remove VKS Terminal 0.1.0 from VCF Automation, for every organization? [y/N] ", "")], "remove", yes=False)
        self.assertRun((code, shown), 1, "Changed nothing.")
        self.assertEqual((self.fake.changes, list(self.fake.plugins)), ([], [old]))
        self.assertEqual(self.fake.sessions[-1], "DELETE /cloudapi/1.0.0/sessions/current")
        self.assertNotIn("run this again", shown)

    def test_without_a_terminal(self):
        """Where it cannot ask, it says what to pass instead, and changes nothing."""
        self.needs("bash", "go")
        cases = {
            "no VCF Automation": ({"vcfa": None}, "pass --vcfa URL, or run this in a terminal"),
            "no organizations": ({"flags": ()}, "pass --org ORG or --all-orgs, or run this in a terminal"),
            "no token": ({"secrets": False}, "set VCFA_PROVIDER_TOKEN, or run this in a terminal"),
            "no yes": ({"yes": False}, f"Install VKS Terminal {VERSION} in VCF Automation, published to every organization? Answer in a terminal, or pass --yes."),
            "no CA": ({"ca": None}, f"VCF Automation's root CA is", f"SHA-256 fingerprint {self.fingerprint()}. Once you have checked that, pass the CA with --ca FILE, or answer in a terminal."),
        }
        for name, (options, *said) in cases.items():
            with self.subTest(case=name):
                self.fake.reset()
                flags = options.pop("flags", ("all_orgs",))
                self.assertRun(self.install(*flags, terminal=False, **options), 1, *said)
                self.assertEqual(self.fake.changes, [])

    def test_no_root_ca_to_show(self):
        """A VCF Automation that sends no root CA, and that this machine does not trust: the CA has to be given."""
        self.needs("bash", "go")
        other = FakeVCenter(self.folder)  # any server that sends its own certificate only
        self.addCleanup(other.stop)
        self.assertRun(self.install("all_orgs", vcfa=f"https://{other.address}", ca=None), 1,
                       f"this machine does not trust VCF Automation's certificate, and VCF Automation sends no root CA: pass the CA with {self.option('ca')} FILE")
        self.assertEqual(other.sessions, [])

    def test_interrupted(self):
        """Ctrl-C ends the session the token was exchanged for, and says what is left undone."""
        self.needs("bash", "go", posix=True)
        self.fake.slow = [("GET", "/cloudapi/extensions/ui", 30)]
        code, said = self.interrupt("all_orgs", positional=[str(self.folder / "plugin.zip")], after=1)
        self.assertEqual((code, self.fake.sessions), (130, ["POST /oauth/provider/token", "DELETE /cloudapi/1.0.0/sessions/current"]), said)
        self.assertEqual(self.fake.changes, [])
        self.fake.reset()
        self.fake.unpacks = False
        self.fake.slow = [("GET", "/cloudapi/extensions/ui/.+", 30)]
        code, said = self.interrupt("all_orgs", positional=[str(self.folder / "plugin.zip")], after=1, until=lambda: any(p["zip"] for p in self.fake.plugins.values()))
        self.assertEqual((code, self.fake.sessions[-1]), (130, "DELETE /cloudapi/1.0.0/sessions/current"), said)
        if self.shell == "go":
            # The script says this only when it ends on an error: its trap sees no failure in a Ctrl-C.
            self.assertIn("VKS Terminal is not installed now: run this again", " ".join(said.split()))


for name in SHELLS:
    for tool in (Addon, Plugin):
        globals()[f"{tool.__name__}_{name}"] = type(f"{tool.__name__}_{name}", (tool, unittest.TestCase), {"shell": name})

if __name__ == "__main__":
    unittest.main()
