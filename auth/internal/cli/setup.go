package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/kubectl"
	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/safefile"
	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/settings"
)

// setup writes the kubeconfig (kubectl.NewConfig) with mode 0600. One that exists already is kept
// as it is: the settings do not change during a pod's life, and the user may have changed it.
func (e *Env) setup(w io.Writer) error {
	s, err := settings.Load(e.settingsFile)
	if err != nil {
		return err
	}
	if _, err := os.Stat(e.kubeconfig); err == nil {
		fmt.Fprintln(w, "kept the existing", e.kubeconfig)
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var ca []byte
	if s.HasCluster() {
		if ca, err = s.ClusterCA(); err != nil {
			return err
		}
	}
	k := kubectl.NewConfig(s, ca, e.self, e.state.TokenFile())
	data, err := json.MarshalIndent(k, "", "  ")
	if err != nil {
		return err
	}
	if err := safefile.Write(e.kubeconfig, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if len(k.Contexts) == 1 {
		fmt.Fprintf(w, "wrote %s: context %s (current)\n", e.kubeconfig, k.Contexts[0].Name)
	} else {
		fmt.Fprintf(w, "wrote %s: contexts %s (current) and %s\n", e.kubeconfig, k.Contexts[0].Name, k.Contexts[1].Name)
	}
	return nil
}
