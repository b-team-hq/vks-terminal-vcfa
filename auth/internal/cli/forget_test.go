package cli

import (
	"strings"
	"testing"
)

func TestForget(t *testing.T) {
	f := newFixture(t, "")
	if code, _, stderr := f.run("", "forget"); code != 0 {
		t.Errorf("forget with nothing saved: %d %q", code, stderr)
	}
	f.run("eyJ.abc.def\n", "token")
	f.write("state/cluster-credential.json", "{}")
	if code, _, stderr := f.run("", "forget"); code != 0 || f.read("state/portal-token") != "" || f.read("state/cluster-credential.json") != "" {
		t.Errorf("forget: %d %q", code, stderr)
	}
	if _, out, _ := f.run("", "status"); !strings.Contains(out, "portal session: none") {
		t.Errorf("status after forget: %q", out)
	}
}

func TestReleaseCommand(t *testing.T) {
	f := newFixture(t, "")
	f.e.attachment = "a.1"
	f.run("eyJ.abc.def\n", "token")
	f.write("state/cluster-credential.json", "{}")
	f.e.attachment = "b.1"
	f.run("eyJ.abc.def\n", "token")
	f.e.attachment = "a.1"
	if code, out, stderr := f.run("", "release"); code != 0 || out != "kept\n" || f.read("state/portal-token") == "" {
		t.Errorf("release after another tab's token: %d %q %q", code, out, stderr)
	}
	f.e.attachment = "b.1"
	if code, out, stderr := f.run("", "release"); code != 0 || out != "removed\n" || f.read("state/portal-token") != "" || f.read("state/cluster-credential.json") != "" {
		t.Errorf("release: %d %q %q", code, out, stderr)
	}
	f.e.attachment = ""
	if code, _, _ := f.run("", "release"); code != 1 {
		t.Errorf("release without an attachment: %d", code)
	}
}
