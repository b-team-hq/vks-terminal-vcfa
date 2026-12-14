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
