package cli

import (
	"encoding/base64"
	"fmt"
	"testing"
	"time"
)

func TestStatus(t *testing.T) {
	f := newFixture(t, clusterSettings("https://v", "https://c:6443"))
	if _, out, _ := f.run("", "status"); out != "portal session: none (open this toolbox in VKS Terminal)\n"+
		"cluster credential (portal:my-cluster): none yet (kubectl asks for one when it needs it)\n" {
		t.Errorf("nothing saved: %q", out)
	}
	claims := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, testNow.Add(30*time.Minute).Unix())))
	f.write("state/portal-token", "e30."+claims+".sig")
	f.write("state/cluster-credential.json", cacheJSON("e30."+claims+".sig", "2026-12-10T12:10:00Z"))
	if _, out, _ := f.run("", "status"); out != "portal session: valid until 12:30:00 UTC (30m0s left)\n"+
		"cluster credential (portal:my-cluster): valid until 12:10:00 UTC (10m0s left)\n" {
		t.Errorf("saved: %q", out)
	}
}
