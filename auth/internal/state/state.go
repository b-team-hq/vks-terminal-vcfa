// Package state keeps what vks-terminal-auth saves in a toolbox pod: the portal session token and
// the cached cluster credential, each with mode 0600.
package state

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/kubectl"
	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/safefile"
)

// Dir is the state directory.
type Dir string

// TokenFile holds the portal session token; the vSphere Namespace's kubectl context reads it.
func (d Dir) TokenFile() string { return filepath.Join(string(d), "portal-token") }

// CredentialFile holds the cached cluster credential.
func (d Dir) CredentialFile() string { return filepath.Join(string(d), "cluster-credential.json") }

// ReadToken is the saved portal session token.
func (d Dir) ReadToken() (string, error) {
	b, err := os.ReadFile(d.TokenFile())
	if errors.Is(err, os.ErrNotExist) || (err == nil && strings.TrimSpace(string(b)) == "") {
		return "", errors.New("there is no portal session in this toolbox yet: open it in VKS Terminal")
	}
	return strings.TrimSpace(string(b)), err
}

// SaveToken keeps the portal session token.
func (d Dir) SaveToken(token string) error {
	return safefile.Write(d.TokenFile(), []byte(token), 0o600)
}

// Forget removes the portal session token and the cached cluster credential, so that kubectl in
// the pod no longer acts as the user until the page gives it a token again.
func (d Dir) Forget() error {
	for _, f := range []string{d.TokenFile(), d.CredentialFile()} {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// ReadCredential is the cached cluster credential, or nil if there is none with a readable expiry.
func (d Dir) ReadCredential() *kubectl.ExecCredential {
	var c kubectl.ExecCredential
	if b, err := os.ReadFile(d.CredentialFile()); err != nil || json.Unmarshal(b, &c) != nil || c.Expiry().IsZero() {
		return nil
	}
	return &c
}

// SaveCredential caches the cluster credential.
func (d Dir) SaveCredential(c *kubectl.ExecCredential) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return safefile.Write(d.CredentialFile(), append(b, '\n'), 0o600)
}
