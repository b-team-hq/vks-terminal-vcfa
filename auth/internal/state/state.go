// Package state keeps what vks-terminal-auth saves in a toolbox pod: the portal session token and
// the cached cluster credential, each with mode 0600.
//
// The cached credential names the session it was made from, and is used only while that session's
// token is the saved one. Forget and saving a credential take turns on a lock file, across
// processes, so a credential request that was under way when the page signed the toolbox out
// cannot leave a credential behind.
//
// A token may come with the attachment it is for: the terminal connection, of one browser tab, that
// gave it. Release removes the token only if no other tab has given one since, so a tab whose shell
// ended cannot sign out the tab the user went on in.
package state

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/kubectl"
	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/safefile"
)

// Dir is the state directory.
type Dir string

// TokenFile holds the portal session token; the vSphere Namespace's kubectl context reads it.
func (d Dir) TokenFile() string { return filepath.Join(string(d), "portal-token") }

// CredentialFile holds the cached cluster credential.
func (d Dir) CredentialFile() string { return filepath.Join(string(d), "cluster-credential.json") }

// attachmentFile names the attachment the portal session token was saved for, if it came with one.
func (d Dir) attachmentFile() string { return filepath.Join(string(d), "portal-attachment") }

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

// SaveToken keeps the portal session token, given for attachment ("" if the page named none).
func (d Dir) SaveToken(token, attachment string) error {
	if attachment != "" {
		if _, _, err := parseAttachment(attachment); err != nil {
			return err
		}
	}
	unlock, err := d.lock()
	if err != nil {
		return err
	}
	defer unlock()
	// The attachment first: cut off between the two, the token is kept, not taken for another tab's.
	if attachment == "" {
		err = remove(d.attachmentFile())
	} else {
		err = safefile.Write(d.attachmentFile(), []byte(attachment), 0o600)
	}
	if err != nil {
		return err
	}
	return safefile.Write(d.TokenFile(), []byte(token), 0o600)
}

// parseAttachment splits an attachment, TAB.N: a name the browser tab made up, and the number of
// its connection in that tab, which counts up.
func parseAttachment(s string) (tab string, n int, err error) {
	tab, num, ok := strings.Cut(s, ".")
	n, err = strconv.Atoi(num)
	if !ok || tab == "" || len(s) > 100 || err != nil || n < 0 {
		return "", 0, errors.New("not an attachment: want TAB.NUMBER")
	}
	return tab, n, nil
}

// Release is Forget for a terminal whose shell ended: it removes the token and the credential if
// the token was given for attachment, or for an earlier one of the same tab. It keeps them, and
// says so, if another tab, or a later connection of this one, has given a token since (or one came
// without an attachment, so that it cannot tell), or if shell, the socket the shell's dtach listens
// on, still answers: then only the terminal's connection ended, as when another tab, whose token
// may still be on its way, took the shell over.
func (d Dir) Release(attachment, shell string) (kept bool, err error) {
	tab, n, err := parseAttachment(attachment)
	if err != nil {
		return false, err
	}
	unlock, err := d.lock()
	if err != nil {
		return false, err
	}
	defer unlock()
	if shell != "" {
		// dtach removes the socket when the shell ends; one left behind by a crash refuses.
		if c, err := net.DialTimeout("unix", shell, 2*time.Second); err == nil {
			c.Close()
			return true, nil
		}
	}
	if _, err := os.Stat(d.TokenFile()); err == nil {
		b, err := os.ReadFile(d.attachmentFile())
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		if curTab, curN, err := parseAttachment(string(b)); err != nil || curTab != tab || curN > n {
			return true, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return false, d.forget()
}

// Forget removes the portal session token and the cached cluster credential, so that kubectl in
// the pod no longer acts as the user until the page gives it a token again.
func (d Dir) Forget() error {
	unlock, err := d.lock()
	if err != nil {
		return err
	}
	defer unlock()
	return d.forget()
}

// forget is Forget, for a caller that holds the lock.
func (d Dir) forget() error {
	for _, f := range []string{d.TokenFile(), d.CredentialFile(), d.attachmentFile()} {
		if err := remove(f); err != nil {
			return err
		}
	}
	return nil
}

// remove removes a file, if there is one.
func remove(file string) error {
	if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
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
