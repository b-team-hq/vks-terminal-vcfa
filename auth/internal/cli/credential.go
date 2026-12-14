package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/kubectl"
	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/login"
	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/settings"
)

// credential prints a client certificate for the VKS cluster in the signed-in user's name and VCF
// Automation groups, from the saved portal session token (package login says how). The
// certificate is kept in the state directory (mode 0600) and reused while more than a minute of it
// is left and the session it was made from is still the saved one, so kubectl does not ask again on
// every command, and does not act as the user after forget.
func (e *Env) credential(w io.Writer) error {
	s, err := settings.Load(e.settingsFile)
	if err != nil {
		return err
	}
	if !s.HasCluster() {
		return fmt.Errorf("%s names no VKS cluster (CLUSTER, CLUSTER_UID, CLUSTER_SERVER)", e.settingsFile)
	}
	// A cached credential counts only while the session it was made from is the saved one.
	token, err := e.state.ReadToken()
	if err != nil {
		return err
	}
	if c := e.state.ReadCredential(token); c != nil && c.Expiry().Sub(e.now()) > time.Minute {
		return json.NewEncoder(w).Encode(c)
	}
	ca, err := s.ClusterCA()
	if err != nil {
		return err
	}
	cert, err := login.ClusterCertificate(e.vcfaClient, s, ca, token)
	if err != nil {
		return err
	}
	c := kubectl.NewExecCredential(*cert)
	// Kept, and printed, only if the session was not forgotten (or replaced) meanwhile.
	if err := e.state.SaveCredential(token, c); err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(c)
}
