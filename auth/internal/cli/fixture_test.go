package cli

import (
	"bytes"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/state"
)

var testNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// fixture is a toolbox pod's files in a temporary directory: the settings and cluster CA in opt/,
// the state in state/ and the kubeconfig in home/.kube/config.
type fixture struct {
	t   *testing.T
	dir string
	e   *Env
}

func newFixture(t *testing.T, settingsText string) *fixture {
	f := &fixture{t: t, dir: t.TempDir()}
	f.e = &Env{
		settingsFile: f.path("opt/vks-terminal.env"),
		state:        state.Dir(f.path("state")),
		kubeconfig:   f.path("home/.kube/config"),
		self:         "/usr/local/bin/vks-terminal-auth",
		now:          func() time.Time { return testNow },
	}
	f.write("opt/vks-terminal.env", settingsText)
	return f
}

func (f *fixture) path(name string) string { return filepath.Join(f.dir, name) }

func (f *fixture) write(name, text string) {
	if os.MkdirAll(filepath.Dir(f.path(name)), 0o700) != nil || os.WriteFile(f.path(name), []byte(text), 0o600) != nil {
		f.t.Fatal("cannot write", name)
	}
}

// read is the file's contents, or "" if there is none.
func (f *fixture) read(name string) string {
	b, _ := os.ReadFile(f.path(name))
	return string(b)
}

func (f *fixture) run(stdin string, args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := Run(args, strings.NewReader(stdin), &out, &errb, f.e)
	return code, out.String(), errb.String()
}

func clusterSettings(vcfa, server string) string {
	return fmt.Sprintf(`VCFA_URL='%s'
ORG='my-org'
PROJECT='default-project'
NAMESPACE='my-namespace'
NAMESPACE_ENDPOINT='/proxy/k8s/namespaces/my-namespace'
CLUSTER='my-cluster'
CLUSTER_UID='0b7c2f5e-1111-2222-3333-444455556666'
CLUSTER_SERVER='%s'
`, vcfa, server)
}

// execCredentialJSON is what credential prints for the fake cluster's certificate, expiring at exp.
func execCredentialJSON(exp string) string {
	return `{"apiVersion":"client.authentication.k8s.io/v1","kind":"ExecCredential","status":` +
		`{"clientCertificateData":"CERT","clientKeyData":"KEY","expirationTimestamp":"` + exp + `"}}` + "\n"
}

// reply is a fake server's answer to a good request.
type reply struct {
	status int
	body   string
}

// newClusterFixture is a toolbox pod for my-cluster, with the portal session token "portal-token",
// in front of a fake VCF Automation and a fake cluster (with its own CA). Each answers a good
// request with its reply (the zero reply: success) and other requests with 400.
func newClusterFixture(t *testing.T, vcfa, cluster reply) *fixture {
	if vcfa == (reply{}) {
		vcfa = reply{201, `{"status":{"token":"cluster-jwt"}}`}
	}
	if cluster == (reply{}) {
		cluster = reply{201, `{"status":{"credential":{"clientCertificateData":"CERT","clientKeyData":"KEY","expirationTimestamp":"2026-12-10T12:10:00Z"}}}`}
	}
	v := fakeServer(t, vcfa, func(r *http.Request, body string) bool {
		return r.URL.Path == "/cci/kubernetes/apis/infrastructure.cci.vmware.com/v1alpha1/vkscredentialrequests" &&
			r.Header.Get("Authorization") == "Bearer portal-token" && strings.Contains(body, `"kind":"VksCredentialRequest"`) &&
			strings.Contains(body, `"spec":{"clusterId":"0b7c2f5e-1111-2222-3333-444455556666","clusterName":"my-cluster"}`)
	})
	c := fakeServer(t, cluster, func(r *http.Request, body string) bool {
		return r.URL.Path == "/apis/login.concierge.pinniped.dev/v1alpha1/tokencredentialrequests" &&
			r.Header.Get("Authorization") == "" && strings.Contains(body, `"token":"cluster-jwt"`) &&
			strings.Contains(body, `"name":"tm-vks-jwt-authenticator"`)
	})
	f := newFixture(t, clusterSettings(v.URL, c.URL))
	f.write("opt/cluster-ca.crt", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Certificate().Raw})))
	f.write("state/portal-token", "portal-token")
	f.e.vcfaClient = v.Client()
	return f
}

func fakeServer(t *testing.T, r reply, good func(*http.Request, string) bool) *httptest.Server {
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if body, _ := io.ReadAll(req.Body); !good(req, string(body)) {
			w.WriteHeader(400)
			return
		}
		w.WriteHeader(r.status)
		io.WriteString(w, r.body)
	}))
	t.Cleanup(s.Close)
	return s
}
