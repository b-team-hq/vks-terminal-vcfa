#!/usr/bin/env python3
"""Tests of check-clis: this repository passes, and a copy with one thing wrong does not. The tests
take their versions from the sets, so they still hold once a Kubernetes version is added or dropped."""
import importlib.machinery
import importlib.util
import json
import re
import shutil
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
loader = importlib.machinery.SourceFileLoader("check_clis", str(HERE / "check-clis"))
check_clis = importlib.util.module_from_spec(importlib.util.spec_from_loader("check_clis", loader))
loader.exec_module(check_clis)


def release(version, antrea, calico):
    names = [f"antrea.tanzu.vmware.com.{antrea}+vmware.1-tkg.1", f"calico.tanzu.vmware.com.{calico}+vmware.1-fips-tkg.1"]
    return {"metadata": {"name": version}, "spec": {"version": version, "bootstrapPackages": [{"name": n} for n in names]}}


def minor(version):
    return tuple(map(int, version.split(".")))


class CheckClis(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        for f in ["docs/toolbox.md", "image/tests/clis.yaml", "image/licenses/update"]:
            (self.root / f).parent.mkdir(parents=True, exist_ok=True)
            shutil.copy(HERE.parents[1] / f, self.root / f)
        shutil.copytree(HERE.parent / "clis", self.root / "image/clis")
        _, _, self.lines, _ = check_clis.guide((self.root / "docs/toolbox.md").read_text())
        self.oldest, self.newest = min(self.lines, key=minor), max(self.lines, key=minor)

    def change(self, file, old, new):
        path = self.root / file
        text = path.read_text()
        changed = re.sub(old, new, text, count=1, flags=re.M)
        self.assertNotEqual(text, changed, f"nothing to change in {file}")
        path.write_text(changed)

    def pin(self, kubernetes, package, version):
        """Sets the version: field of PACKAGE in the set of KUBERNETES."""
        self.change(f"image/clis/{kubernetes}/aqua.yaml", rf"(- name: {re.escape(package)}\b.*\n(?:    \w+:.*\n)*?    version: *)\S+", rf"\g<1>{version}")

    def version(self, kubernetes, package):
        return check_clis.packages((self.root / f"image/clis/{kubernetes}/aqua.yaml").read_text())[package]

    def catalog(self, *more):
        rows = [release(f"v{k}.1", f"{v['antctl']}.1", f"{v['calicoctl']}.1") for k, v in self.lines.items()]
        return json.dumps({"items": rows + list(more)})

    def refused(self, want, catalog=None):
        problems = check_clis.check(self.root, catalog)
        self.assertEqual(len(problems), 1, problems)
        self.assertRegex(problems[0], want)

    def test_as_it_is(self):
        self.assertEqual(check_clis.check(self.root), [])
        self.assertEqual(check_clis.check(self.root, self.catalog()), [])

    def test_new_tool(self):
        self.change("image/clis/all/aqua.yaml", r"\Z", "  - name: example-org/examplectl@v1.0.0\n")
        self.refused("example-org/examplectl has no line in image/licenses/update")
        self.change("image/licenses/update", r"^projects='\n", "projects='\nexamplectl example-org/examplectl example-org/examplectl\n")
        problems = check_clis.check(self.root)
        self.assertEqual(len(problems), 2, problems)
        self.change("image/tests/clis.yaml", r"^command:\n", "command:\n  examplectl:\n    exec: examplectl version\n    exit-status: 0\n")
        self.refused("examplectl is not in the table of docs/toolbox.md")
        self.change("docs/toolbox.md", r"^\| --- \| --- \|\n", "| --- | --- |\n| examplectl | Latest release |\n")
        self.assertEqual(check_clis.check(self.root), [])

    def test_lost_test(self):
        self.change("image/tests/clis.yaml", r"exec: hubble version", "exec: true")
        self.refused("hubble has no test")

    def test_removed_tool_left_in_the_guide(self):
        self.change("image/clis/all/aqua.yaml", r"^  - name: derailed/k9s@.*\n", "")
        self.refused("k9s is in the table of docs/toolbox.md, \"The tools\", but in no set")

    def test_tool_in_all_and_in_a_version(self):
        self.change("image/clis/all/aqua.yaml", r"\Z", f"  - name: kubernetes/kubectl@{self.version(self.oldest, 'kubernetes/kubectl')}\n")
        self.refused(f"kubectl is in image/clis/all and in the sets of {self.oldest}, .*: keep one")

    def test_antctl_of_another_line(self):
        if self.lines[self.oldest]["antctl"] == self.lines[self.newest]["antctl"]:
            self.skipTest("one Antrea line for every Kubernetes version")
        self.pin(self.newest, "antrea-io/antrea/antctl", self.version(self.oldest, "antrea-io/antrea/antctl"))
        self.refused(f"{self.newest}: antctl is of {self.lines[self.oldest]['antctl']}, docs/toolbox.md says")

    def test_calicoctl_of_another_line(self):
        if self.lines[self.oldest]["calicoctl"] == self.lines[self.newest]["calicoctl"]:
            self.skipTest("one Calico line for every Kubernetes version")
        self.pin(self.newest, "projectcalico/calico/calicoctl", self.version(self.oldest, "projectcalico/calico/calicoctl"))
        self.refused(f"{self.newest}: calicoctl is of {self.lines[self.oldest]['calicoctl']}, docs/toolbox.md says")

    def test_kubectl_of_another_version(self):
        self.pin(self.newest, "kubernetes/kubectl", self.version(self.oldest, "kubernetes/kubectl"))
        self.refused(f"{self.newest}: kubectl is of {self.oldest}$")

    def test_kubernetes_version_without_a_row(self):
        major, newest = minor(self.newest)
        added = f"{major}.{newest + 1}"
        shutil.copytree(self.root / f"image/clis/{self.newest}", self.root / f"image/clis/{added}")
        problems = check_clis.check(self.root)
        self.assertTrue(any(f"{added}: kubectl is of {self.newest}" in p for p in problems), problems)
        self.assertTrue(any("has version lines for" in p for p in problems), problems)

    def test_guide_table_with_padding(self):
        row = self.lines[self.oldest]
        self.change("docs/toolbox.md", rf"^\| {self.oldest} \| ", f"|  {self.oldest}   |   ")
        self.change("docs/toolbox.md", r"^\| --- \| --- \| --- \| --- \|$", "|:---|---:|:---:|-----|")
        self.assertEqual(check_clis.check(self.root), [])
        self.assertEqual(check_clis.guide((self.root / "docs/toolbox.md").read_text())[2][self.oldest], row)

    def test_guide_columns_moved(self):
        self.change("docs/toolbox.md", r"^\| Image \| kubectl \| antctl \(Antrea\) \| calicoctl \(Calico\) \|$", "| Image | kubectl | calicoctl (Calico) | antctl (Antrea) |")
        problems = check_clis.check(self.root)
        self.assertTrue(any("columns are not Image, kubectl, antctl, calicoctl" in p for p in problems), problems)

    def test_catalog(self):
        antctl = self.lines[self.newest]["antctl"]
        other = f"{antctl.split('.')[0]}.{int(antctl.split('.')[1]) + 1}"
        self.refused(f"{self.newest}: for antctl, the catalog has the lines .*: choose one", self.catalog(release(f"v{self.newest}.9", f"{other}.0", f"{self.lines[self.newest]['calicoctl']}.9")))
        calicoctl = self.lines[self.newest]["calicoctl"]
        self.lines[self.newest] = {**self.lines[self.newest], "calicoctl": "9.99"}
        self.refused(f"calicoctl is of {calicoctl}, the catalog has 9.99", self.catalog())
        del self.lines[self.newest]
        self.refused(f"no release of Kubernetes {self.newest}", self.catalog())


if __name__ == "__main__":
    unittest.main()
