# © Broadcom. All Rights Reserved.
# The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
# SPDX-License-Identifier: Apache-2.0

"""Runs the installer tests (test_installer.py) once for each installer, keeps everything each run
said, its exit code and every call it made to the fakes, with what it sent, and shows where the Go
installer differs from the scripts it replaces.

    SHELLS=bash,pwsh,go INSTALL_VKS_TERMINAL_VCFA=... python3 test/installer/compare_installers.py [-v]

It compares go with the first other shell in $SHELLS (bash, as the reference), and that one with
the rest. It fails if the tests fail, or if go and the reference differ in a way that is not in
EXPECTED below. -v prints every difference, the expected ones too.
"""

import base64
import difflib
import io
import json
import re
import sys
import unittest
import zipfile

import fakes
import test_installer

# What each run left: {shell: {(test, n): {"code", "said", "calls"}}}
RUNS = {}
# Differences between go and the reference in what a run said that are meant: (pattern in the
# reference's line, pattern in go's line, why). A pair of lines that differ is expected if both
# patterns match.
EXPECTED = [
    (r"^curl: \(\d+\) ", r"^$", "curl's own line before the installer's error: Go gives the reason in its error"),
    (r"CN = Test CA", r"CN=Test CA", "the CA's name as openssl prints it (which differs between its versions), and as Go does"),
    (r"FOLDER/\S+/supervisor-service\.yaml is not VKS Terminal's Supervisor Service", r"supervisor-service\.yaml is not VKS Terminal's Supervisor Service",
     "the file by its name: the script names its own copy of it, in a temporary folder"),
    (r"Uploading the plugin \(\d+ bytes\)", r"Uploading the plugin \(\d+ bytes\)", "the zip with the settings added, as zip writes it and as Go does"),
]
# The same for a call: (pattern in the reference's call, pattern in go's call, why).
EXPECTED_CALLS = [
    (r"^PUT /transfer/.* plugin of \d+ bytes: ", r"^PUT /transfer/.* plugin of \d+ bytes: ", "the zip with the settings added, as zip writes it and as Go does"),
    (r'"size": \d+', r'"size": \d+', "the size of that zip"),
]

calls = []
call = fakes.Fake.call


def sent(body):
    """What a call sent, to compare: JSON as its values, with whether a new line ended it; a
    Supervisor Service as its text; a plugin as its files and its settings; anything else as it is."""
    if not body:
        return ""
    if body[:2] == b"PK":
        with zipfile.ZipFile(io.BytesIO(body)) as z:
            settings = z.read("assets/config.json").decode() if "assets/config.json" in z.namelist() else None
            return f" plugin of {len(body)} bytes: {sorted(z.namelist())} with settings {settings!r}"
    try:
        value = json.loads(body)
        for spec in (value.get("carvel_spec", {}), value.get("carvel_spec", {}).get("version_spec", {})) if isinstance(value, dict) else ():
            if "content" in spec:
                spec["content"] = base64.b64decode(spec["content"]).decode()
        return " " + json.dumps(value, sort_keys=True) + (" (and a new line)" if body.endswith(b"\n") else "")
    except ValueError:
        return " " + repr(body.decode("utf-8", "replace"))


def recording(self, method, target, body, headers):
    """Keeps the call: where it went, how it signed in, what it said it sends and accepts, and what it sent."""
    how = " ".join(f"{name}={headers.get(name)}" for name in ("Host", "Authorization", "vmware-api-session-id", "Content-Type", "Accept")
                   if headers.get(name) and headers.get(name) != "*/*")
    calls.append(f"{method} {target} [{how}]{sent(body)}")
    return call(self, method, target, body, headers)


fakes.Fake.call = recording
run_installer = test_installer.Installer.run_installer
run_on_terminal = test_installer.Installer.run_on_terminal


def recorded(self, *flags, **options):
    calls.clear()
    return record(self, run_installer(self, *flags, **options))


def recorded_on_terminal(self, answers, *flags, **options):
    calls.clear()
    return record(self, run_on_terminal(self, answers, *flags, **options))


def record(self, result):
    code, said = result
    runs = RUNS.setdefault(self.shell, {})
    test = f"{self.tool} {self.id().split('.')[-1]}"
    key = (test, sum(1 for k in runs if k[0] == test))
    # Each shell's tests have fakes of their own, with their own addresses and certificates.
    here = re.compile(rf"\b(127\.0\.0\.1|localhost|vcenter\.test):{self.fake.port}\b")
    same = here.sub(r"\1", said).replace(str(self.folder), "FOLDER")
    same = re.sub(r"\b[0-9A-F]{2}(:[0-9A-F]{2}){31}\b", "FINGERPRINT", same)
    same = re.sub(r"\b(install-addon|install-plugin|install-vks-terminal-vcfa)(\.ps1)?: ", "ME: ", same)
    made = re.compile(r"-----BEGIN CERTIFICATE-----.*?-----END CERTIFICATE-----", re.S)
    runs[key] = {"code": code, "said": same,
                 "calls": [made.sub("CERTIFICATE", here.sub(r"\1", c)) for c in calls]}
    return code, said


test_installer.Installer.run_installer = recorded
test_installer.Installer.run_on_terminal = recorded_on_terminal


def sentences(said):
    """What a run said, a line for each thing it said (the tests join its lines)."""
    return re.sub(r" (==> |ME: )", r"\n\1", said).split("\n")


def differences(a, b, what):
    """The differences between two shells' runs, as (key, kind, text)."""
    found = []
    for key in sorted(set(RUNS[a]) | set(RUNS[b])):
        x, y = RUNS[a].get(key), RUNS[b].get(key)
        if x is None or y is None:
            found.append((key, "runs", f"only {a if y is None else b} ran this"))
            continue
        if x["code"] != y["code"]:
            found.append((key, "exit code", f"{a} {x['code']}, {b} {y['code']}"))
        for kind in what:
            left, right = (sentences(x["said"]), sentences(y["said"])) if kind == "said" else (x[kind], y[kind])
            if left != right:
                diff = [l for l in difflib.unified_diff(left, right, a, b, lineterm="", n=0) if not l.startswith(("---", "+++", "@@"))]
                found.append((key, kind, "\n".join(diff)))
    return found


def expected(kind, text):
    """Whether a difference is all meant: each - line pairs with a + line in EXPECTED."""
    table = {"said": EXPECTED, "calls": EXPECTED_CALLS}.get(kind, [])
    minus = [l[1:] for l in text.split("\n") if l.startswith("-")]
    plus = [l[1:] for l in text.split("\n") if l.startswith("+")]
    if len(minus) != len(plus):
        return False
    return all(any(re.search(r, m) and re.search(g, p) for r, g, _ in table) for m, p in zip(minus, plus))


def main():
    verbose = "-v" in sys.argv
    shells = test_installer.SHELLS
    suite = unittest.defaultTestLoader.loadTestsFromModule(test_installer)
    result = unittest.TextTestRunner(verbosity=1).run(suite)
    if not result.wasSuccessful():
        return 1
    if "go" not in shells or len(shells) < 2:
        print("nothing to compare: SHELLS needs go and a shell")
        return 1
    reference = [s for s in shells if s != "go"][0]
    failed = 0
    print(f"\n=== go against {reference}: what was said, the exit codes, and the calls to the fakes")
    for key, kind, text in differences(reference, "go", ["said", "calls"]):
        meant = expected(kind, text)
        if not meant:
            failed += 1
        if verbose or not meant:
            print(f"\n{key[0]} (run {key[1] + 1}), {kind}{' (expected)' if meant else ''}:\n{text}")
    print(f"\n{failed} difference(s) between go and {reference} that are not expected")
    for other in [s for s in shells if s not in ("go", reference)]:
        found = differences(reference, other, ["said", "calls"] if verbose else ["calls"])
        codes = [f for f in found if f[1] == "exit code"]
        print(f"\n=== {other} against {reference}: {len(codes)} exit code(s) differ, {len(found) - len(codes)} run(s) differ in their calls")
        if verbose:
            for key, kind, text in found:
                print(f"\n{key[0]} (run {key[1] + 1}), {kind}:\n{text}")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
