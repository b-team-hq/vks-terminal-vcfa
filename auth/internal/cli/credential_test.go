package cli

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// cacheJSON is a cached credential file: the credential expiring at exp, made from the portal
// session token.
func cacheJSON(token, exp string) string {
	sum := sha256.Sum256([]byte(token))
	return `{"session":"` + hex.EncodeToString(sum[:]) + `","credential":` + strings.TrimSpace(execCredentialJSON(exp)) + "}\n"
}

func TestCredential(t *testing.T) {
	fresh := execCredentialJSON("2026-12-10T12:10:00Z")
	cases := []struct{ name, cache, want string }{
		{"no cache", "", fresh},
		{"more than a minute left", cacheJSON("portal-token", "2026-12-10T12:01:01Z"), execCredentialJSON("2026-12-10T12:01:01Z")},
		{"a minute left", cacheJSON("portal-token", "2026-12-10T12:01:00Z"), fresh},
		{"broken cache", "{", fresh},
		{"another session's", cacheJSON("other-token", "2026-12-10T12:05:00Z"), fresh},
		{"an earlier version's, without its session", execCredentialJSON("2026-12-10T12:05:00Z"), fresh},
	}
	for _, tc := range cases {
		f := newClusterFixture(t, reply{}, reply{})
		if tc.cache != "" {
			f.write("state/cluster-credential.json", tc.cache)
		}
		code, out, stderr := f.run("", "credential")
		if code != 0 || out != tc.want {
			t.Errorf("%s: %d %q %s", tc.name, code, out, stderr)
		}
		if c := f.e.state.ReadCredential("portal-token"); c == nil || execCredentialJSON(c.Status.ExpirationTimestamp) != tc.want {
			t.Errorf("%s: cached %+v", tc.name, c)
		}
	}
}

// TestCredentialAfterForget: once the page forgot the session, a cached credential is not used,
// and a credential request that was under way does not leave one behind (A01).
func TestCredentialAfterForget(t *testing.T) {
	f := newClusterFixture(t, reply{}, reply{})
	f.write("state/cluster-credential.json", cacheJSON("portal-token", "2026-12-10T12:05:00Z"))
	f.run("", "forget")
	f.write("state/cluster-credential.json", cacheJSON("portal-token", "2026-12-10T12:05:00Z")) // as if left behind
	if code, out, stderr := f.run("", "credential"); code != 1 || out != "" || !strings.Contains(stderr, "no portal session") {
		t.Errorf("cached credential after forget: %d %q %q", code, out, stderr)
	}

	// A request under way while the page forgets the session.
	f = newClusterFixture(t, reply{}, reply{})
	asked, release := make(chan struct{}), make(chan struct{})
	slow := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(asked)
		<-release
		w.WriteHeader(201)
		io.WriteString(w, `{"status":{"token":"cluster-jwt"}}`)
	}))
	t.Cleanup(slow.Close)
	settingsText := f.read("opt/vks-terminal.env")
	vcfa := strings.SplitN(strings.SplitN(settingsText, "VCFA_URL='", 2)[1], "'", 2)[0]
	f.write("opt/vks-terminal.env", strings.Replace(settingsText, vcfa, slow.URL, 1))
	f.e.vcfaClient = slow.Client()
	type result struct {
		code        int
		out, stderr string
	}
	done := make(chan result, 1)
	go func() {
		code, out, stderr := f.run("", "credential")
		done <- result{code, out, stderr}
	}()
	<-asked
	if code, _, stderr := f.run("", "forget"); code != 0 {
		t.Fatalf("forget: %d %q", code, stderr)
	}
	close(release)
	r := <-done
	if r.code != 1 || r.out != "" || !strings.Contains(r.stderr, "portal session ended") {
		t.Errorf("credential finishing after forget: %d %q %q", r.code, r.out, r.stderr)
	}
	if f.read("state/cluster-credential.json") != "" || f.read("state/portal-token") != "" {
		t.Error("a credential or token was left after forget")
	}
	if code, _, stderr := f.run("", "credential"); code != 1 || !strings.Contains(stderr, "no portal session") {
		t.Errorf("next credential: %d %q", code, stderr)
	}
}

func TestCredentialErrors(t *testing.T) {
	cases := []struct {
		vcfa, cluster reply
		want          string
	}{
		{reply{401, ""}, reply{}, "your portal session has expired"},
		{reply{404, `{"message":"cluster not found"}`}, reply{}, "refused a credential for cluster my-cluster: HTTP 404 cluster not found"},
		{reply{500, `{"status":{"message":"no such cluster"}}`}, reply{}, "refused a credential for cluster my-cluster: HTTP 500 no such cluster"},
		{reply{502, "<html>"}, reply{}, "refused a credential for cluster my-cluster: HTTP 502 Bad Gateway"},
		{reply{}, reply{403, `{"kind":"Status","status":"Failure","message":"forbidden"}`}, "cluster my-cluster refused the login: HTTP 403 forbidden"},
		{reply{}, reply{200, "<html>"}, "could not reach cluster my-cluster at https://127.0.0.1"},
		{reply{}, reply{201, `{"status":{"message":"authentication failed"}}`}, "refused the login: authentication failed (authenticator tm-vks-jwt-authenticator)"},
	}
	for _, tc := range cases {
		f := newClusterFixture(t, tc.vcfa, tc.cluster)
		if code, _, stderr := f.run("", "credential"); code != 1 || !strings.Contains(stderr, tc.want) {
			t.Errorf("want %q: %d %q", tc.want, code, stderr)
		}
	}
	// The cluster is checked against its own CA only.
	f := newClusterFixture(t, reply{}, reply{})
	f.write("opt/cluster-ca.crt", otherCA(t))
	if _, _, stderr := f.run("", "credential"); !strings.Contains(stderr, "could not reach cluster my-cluster") {
		t.Errorf("untrusted cluster: %q", stderr)
	}
}

// otherCA is a CA certificate (PEM) that signed none of the test servers' certificates.
func otherCA(t *testing.T) string {
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}
