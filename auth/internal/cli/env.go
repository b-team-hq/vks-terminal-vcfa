package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/login"
	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/state"
)

// Env holds where the commands read and write, so that tests can point them elsewhere.
type Env struct {
	settingsFile string    // KEY='value' lines written by the page
	state        state.Dir // the portal token and the cached cluster credential
	attachment   string    // the page's terminal connection, for token and release
	shell        string    // the socket of the page's shell, for release
	kubeconfig   string    // written by setup
	self         string    // this executable, for the kubeconfig's credential plugin
	version      string
	now          func() time.Time
	vcfaClient   login.HTTPDoer // VCF Automation, checked against the system CAs
}

// DefaultEnv is a toolbox pod's: the settings, state and kubeconfig where the image and the page
// put them, or where $VKS_TERMINAL_ENV, $VKS_TERMINAL_STATE and $KUBECONFIG say.
func DefaultEnv(version string) *Env {
	e := &Env{
		settingsFile: getenv("VKS_TERMINAL_ENV", "/opt/vks-terminal/vks-terminal.env"),
		state:        state.Dir(getenv("VKS_TERMINAL_STATE", "/var/lib/vks-terminal")),
		attachment:   os.Getenv("VKS_TERMINAL_ATTACHMENT"),
		shell:        os.Getenv("VKS_TERMINAL_SHELL"),
		kubeconfig:   kubeconfigPath(os.Getenv("KUBECONFIG")),
		version:      version,
		now:          time.Now,
		vcfaClient:   &http.Client{Timeout: 30 * time.Second},
	}
	if self, err := os.Executable(); err == nil {
		e.self = self
	} else {
		e.self = "vks-terminal-auth"
	}
	return e
}

// kubeconfigPath is the file setup writes, chosen as kubectl config chooses the file to write: of
// the files in $KUBECONFIG, the first that exists, else the last; without $KUBECONFIG,
// ~/.kube/config.
func kubeconfigPath(list string) string {
	paths := filepath.SplitList(list)
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if len(paths) > 0 {
		return paths[len(paths)-1]
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".kube", "config")
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
