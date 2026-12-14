// Package state keeps what vks-terminal-auth saves in a toolbox pod: the portal session token and
// the cached cluster credential, each with mode 0600.
//
// The cached credential names the session it was made from, and is used only while that session's
// token is the saved one. Forget and saving a credential take turns on a lock file, across
// processes, so a credential request that was under way when the page signed the toolbox out
// cannot leave a credential behind.
package state

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/kubectl"
	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/safefile"
)

// Dir is the state directory.
type Dir string

// TokenFile holds the portal session token; the vSphere Namespace's kubectl context reads it.
func (d Dir) TokenFile() string { return filepath.Join(string(d), "portal-token") }

// CredentialFile holds the cached cluster credential.
func (d Dir) CredentialFile() string { return filepath.Join(string(d), "cluster-credential.json") }

// lockFile is what Forget and SaveCredential lock to take turns.
func (d Dir) lockFile() string { return filepath.Join(string(d), ".lock") }

// ErrSessionEnded: the portal session a credential was made from is no longer the saved one.
var ErrSessionEnded = errors.New("the portal session ended while the cluster credential was being made: open this toolbox in VKS Terminal again")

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
	unlock, err := d.lock()
	if err != nil {
		return err
	}
	defer unlock()
	for _, f := range []string{d.TokenFile(), d.CredentialFile()} {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// cached is the credential file: the credential, and the Session it was made from.
type cached struct {
	Session    string                  `json:"session"`
	Credential *kubectl.ExecCredential `json:"credential"`
}

// session names a portal session token without holding it.
func session(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ReadCredential is the cached cluster credential made from the portal session token, or nil if
// there is none with a readable expiry, or it was made from another session (or none).
func (d Dir) ReadCredential(token string) *kubectl.ExecCredential {
	var c cached
	if b, err := os.ReadFile(d.CredentialFile()); err != nil || json.Unmarshal(b, &c) != nil || c.Credential == nil ||
		c.Credential.Expiry().IsZero() || token == "" || c.Session != session(token) {
		return nil
	}
	return c.Credential
}

// SaveCredential caches the cluster credential made from the portal session token, if that token
// is still the saved one: ErrSessionEnded if not (the page signed the toolbox out, or gave it
// another session, meanwhile).
func (d Dir) SaveCredential(token string, c *kubectl.ExecCredential) error {
	b, err := json.Marshal(cached{Session: session(token), Credential: c})
	if err != nil {
		return err
	}
	unlock, err := d.lock()
	if err != nil {
		return err
	}
	defer unlock()
	if cur, err := d.ReadToken(); err != nil || cur != token {
		return ErrSessionEnded
	}
	return safefile.Write(d.CredentialFile(), append(b, '\n'), 0o600)
}

// lock holds the state directory's lock file until unlock is called. Another process that locks it
// meanwhile waits.
func (d Dir) lock() (unlock func(), err error) {
	if err := os.MkdirAll(string(d), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(d.lockFile(), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
