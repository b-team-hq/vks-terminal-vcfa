package login

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/settings"
)

// clusterToken asks VCF Automation, with the portal session token, for a JWT for the cluster: a
// VksCredentialRequest, as the vcf CLI makes. An expired session is answered with 401.
func clusterToken(client HTTPDoer, s *settings.Settings, token string) (string, error) {
	body := map[string]any{
		"apiVersion": "infrastructure.cci.vmware.com/v1alpha1",
		"kind":       "VksCredentialRequest",
		"metadata":   map[string]string{"generateName": "vks-terminal-"},
		"spec":       map[string]string{"clusterId": s.ClusterUID, "clusterName": s.Cluster},
	}
	var answer struct{ Status struct{ Token string } }
	url := s.VCFAURL + "/cci/kubernetes/apis/infrastructure.cci.vmware.com/v1alpha1/vkscredentialrequests"
	code, message, err := post(client, url, token, body, &answer)
	switch {
	case err != nil:
		return "", fmt.Errorf("could not reach VCF Automation at %s: %w", s.VCFAURL, err)
	case code == http.StatusUnauthorized:
		return "", errors.New("your portal session has expired: connect to this toolbox in VKS Terminal again")
	case code/100 != 2:
		return "", fmt.Errorf("VCF Automation refused a credential for cluster %s: HTTP %d %s", s.Cluster, code, message)
	case answer.Status.Token == "":
		return "", fmt.Errorf("VCF Automation returned no token for cluster %s", s.Cluster)
	}
	return answer.Status.Token, nil
}
