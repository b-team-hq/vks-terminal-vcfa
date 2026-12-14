package cli

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/kubectl"
	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/settings"
)

// status says how long the saved portal session and the cached cluster credential are valid,
// without printing either.
func (e *Env) status(w io.Writer) error {
	now := e.now()
	token, err := e.state.ReadToken()
	if err != nil {
		token = ""
		fmt.Fprintln(w, "portal session: none (open this toolbox in VKS Terminal)")
	} else if exp, ok := jwtExpiry(token); ok {
		fmt.Fprintln(w, "portal session:", validity(exp, now))
	} else {
		fmt.Fprintln(w, "portal session: present (its expiry is not readable)")
	}
	s, err := settings.Load(e.settingsFile)
	if err != nil {
		return err
	}
	if !s.HasCluster() {
		return nil
	}
	cctx, _ := kubectl.ContextNames(s)
	if c := e.state.ReadCredential(token); c != nil {
		fmt.Fprintf(w, "cluster credential (%s): %s\n", cctx, validity(c.Expiry(), now))
	} else {
		fmt.Fprintf(w, "cluster credential (%s): none yet (kubectl asks for one when it needs it)\n", cctx)
	}
	return nil
}

func validity(exp, now time.Time) string {
	left := exp.Sub(now).Round(time.Second)
	if left <= 0 {
		return "expired at " + exp.UTC().Format("15:04:05 MST")
	}
	return fmt.Sprintf("valid until %s (%s left)", exp.UTC().Format("15:04:05 MST"), left)
}

// jwtExpiry reads the exp claim of a JWT without checking its signature (only for display).
func jwtExpiry(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp float64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Exp <= 0 {
		return time.Time{}, false
	}
	return time.Unix(int64(claims.Exp), 0), true
}
