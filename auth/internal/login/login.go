// Package login gets a client certificate for a VKS cluster in the signed-in portal user's name and
// VCF Automation groups, from the user's portal session token, as the vcf CLI's cluster kubeconfig
// does:
//
//  1. VCF Automation: a VksCredentialRequest for the cluster, posted to the CCI API with the
//     token, returns a JWT for that cluster only (five minutes) (vcfa.go).
//  2. The cluster: a TokenCredentialRequest to its Pinniped Concierge, which trusts VCF Automation
//     for that cluster, returns the client certificate (about ten minutes) (pinniped.go).
package login

import (
	"net/http"

	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/kubectl"
	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/settings"
)

// HTTPDoer sends a request: an *http.Client, or a test server's.
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// ClusterCertificate logs in to the settings' cluster with the portal session token. vcfa reaches
// VCF Automation, checked against the system CAs; the cluster is checked against its own CA only
// (ca, PEM).
func ClusterCertificate(vcfa HTTPDoer, s *settings.Settings, ca []byte, token string) (*kubectl.ClientCredential, error) {
	jwt, err := clusterToken(vcfa, s, token)
	if err != nil {
		return nil, err
	}
	return pinnipedLogin(s, ca, jwt)
}
