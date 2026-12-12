package login

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"time"

	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/kubectl"
	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/settings"
)

// pinnipedLogin trades the cluster's JWT for a client certificate. The request carries no other
// credential (the JWT is the credential); the cluster is checked against its own CA only.
func pinnipedLogin(s *settings.Settings, ca []byte, jwt string) (*kubectl.ClientCredential, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, fmt.Errorf("the CA for cluster %s holds no certificate", s.Cluster)
	}
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		Proxy:           http.ProxyFromEnvironment,
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	}}
	body := map[string]any{
		"apiVersion": "login.concierge.pinniped.dev/v1alpha1",
		"kind":       "TokenCredentialRequest",
		"spec": map[string]any{
			"token": jwt,
			"authenticator": map[string]string{
				"apiGroup": "authentication.concierge.pinniped.dev", "kind": "JWTAuthenticator", "name": s.Authenticator,
			},
		},
	}
	var answer struct {
		Status struct{ Credential *kubectl.ClientCredential }
	}
	url := s.ClusterServer + "/apis/login.concierge.pinniped.dev/v1alpha1/tokencredentialrequests"
	code, message, err := post(client, url, "", body, &answer)
	c := answer.Status.Credential
	switch {
	case err != nil:
		return nil, fmt.Errorf("could not reach cluster %s at %s: %w", s.Cluster, s.ClusterServer, err)
	case code/100 != 2:
		return nil, fmt.Errorf("cluster %s refused the login: HTTP %d %s", s.Cluster, code, message)
	case c == nil || c.ClientCertificateData == "" || c.ClientKeyData == "":
		return nil, fmt.Errorf("cluster %s refused the login: %s (authenticator %s)", s.Cluster, message, s.Authenticator)
	}
	exp, err := time.Parse(time.RFC3339, c.ExpirationTimestamp)
	if err != nil {
		return nil, fmt.Errorf("cluster %s returned a credential without a valid expiry (%q)", s.Cluster, c.ExpirationTimestamp)
	}
	c.ExpirationTimestamp = exp.UTC().Format(time.RFC3339)
	return c, nil
}
