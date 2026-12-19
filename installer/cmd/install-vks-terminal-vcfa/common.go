// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/console"
	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/doc"
	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/release"
	"github.com/b-team-hq/vks-terminal-vcfa/installer/internal/trust"
)

// How long a call may take, to see whether a server answers, and to end a session.
const (
	callTime  = 5 * time.Minute
	probeTime = 30 * time.Second
)

// The largest answer read from a server.
const maxAnswer = 64 << 20

// tool is what both installers are made of: how one says and asks, how it connects, and how it
// waits.
type tool struct {
	con            *console.Console
	stdout, stderr io.Writer
	dialer         *trust.Dialer
	wait           func(time.Duration)
	now            func() time.Time // the time: the machine's, unless a test has its own

	refused string // what the next call that is refused is said to be: see refusing
}

// refusing names what the next call is to the run, such as "vCenter refused the version". If the
// call is refused, the one line that says so starts with that, where it would name the call.
func (t *tool) refusing(what string) { t.refused = what }

var (
	registryName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?(:[0-9]+)?(/[a-z0-9]+([._-][a-z0-9]+)*)*$`)
	// An image named by its digest alone, as the page checks it (portal/src/app/plugin-settings.ts).
	imageByDigest = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?(:[0-9]+)?(/[a-z0-9]+([._-][a-z0-9]+)*)+@sha256:[0-9a-f]{64}$`)
	// tokenOK is whether a token from an answer can go into a header.
	tokenOK = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]+$`).MatchString
)

// basic is the Authorization header that signs user in with password.
func basic(user, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
}

// value is the value of the option at args[*i], which is the next argument.
func value(args []string, i *int) (string, error) {
	name := args[*i]
	if *i+1 >= len(args) || args[*i+1] == "" || args[*i+1] == "-" {
		return "", fmt.Errorf("%s needs a value", name)
	}
	*i++
	return args[*i], nil
}

// certificates is the certificates in the file an option (--ca, say) names; it fails if the file
// has none.
func certificates(option, file string) ([]*x509.Certificate, error) {
	text, _ := os.ReadFile(file)
	cas := trust.Certificates(text)
	if len(cas) == 0 {
		return nil, fmt.Errorf("%s %s is not a PEM certificate file", option, file)
	}
	return cas, nil
}

// --- Calls -----------------------------------------------------------------------------------------

// answer is what a server answered. Code is 0 if it did not answer; Body then says why.
type answer struct {
	Code   int
	Body   []byte
	Header http.Header
}

func (a answer) ok() bool { return a.Code/100 == 2 }

// call sends one request, with body if it is not nil, and reads the answer.
func call(ctx context.Context, client *http.Client, method, address string, header map[string]string, body []byte) answer {
	var sent io.Reader
	if body != nil {
		sent = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, address, sent)
	if err != nil {
		return answer{Body: []byte(err.Error())}
	}
	for name, value := range header {
		request.Header.Set(name, value)
	}
	got, err := client.Do(request)
	if err != nil {
		return answer{Body: []byte(reason(err))}
	}
	text, err := trust.Read(got, maxAnswer)
	if err != nil {
		return answer{Body: []byte(reason(err))}
	}
	return answer{got.StatusCode, text, got.Header}
}

// reason is why a call got no answer, without the address it was for.
func reason(err error) string {
	var u *url.Error
	if errors.As(err, &u) {
		err = u.Err
	}
	return err.Error()
}

// reply is the body of an answer that is a success. For any other it says why, in one line: what
// was refused (see refusing), the HTTP code and the message in the answer. It gives 1 then; for a
// 404 it gives 2, and says so unless missingOK.
func (t *tool) reply(what string, a answer, missingOK bool) ([]byte, int) {
	if t.refused != "" {
		what, t.refused = t.refused, ""
	}
	switch {
	case a.ok():
		return a.Body, 0
	case a.Code == http.StatusNotFound:
		if !missingOK {
			fmt.Fprintf(t.stderr, "%s: %s: not found\n", me, what)
		}
		return nil, 2
	}
	fmt.Fprintln(t.stderr, strings.TrimRight(fmt.Sprintf("%s: %s: HTTP %03d %s", me, what, a.Code, refusal(a.Body)), " "))
	return nil, 1
}

// refusal is why an answer refuses, in one line of 300 bytes at most: the message in it, as
// vCenter, a Supervisor and VCF Automation each give theirs, or the answer itself if it is not
// one of those.
func refusal(body []byte) string {
	text := string(body)
	if value, ok := doc.Parse(body); ok {
		if message, ok := refusalMessage(value); ok {
			text = message
		}
	} else if len(bytes.TrimSpace(body)) == 0 {
		text = ""
	}
	if len(text) > 300 {
		text = text[:300]
	}
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, text)
}

// refusalMessage is the first there is of an answer's messages[0].default_message (vCenter),
// message (a Supervisor, VCF Automation), error_description, error_type and error. ok is false
// for an answer of another shape, which is then shown as it came.
func refusalMessage(value any) (message string, ok bool) {
	if value == nil {
		return "", true
	}
	object, isObject := value.(map[string]any)
	if !isObject {
		return "", false
	}
	candidates := make([]any, 0, 5)
	switch messages := object["messages"].(type) {
	case nil:
	case []any:
		if len(messages) > 0 && messages[0] != nil {
			first, isObject := messages[0].(map[string]any)
			if !isObject {
				return "", false
			}
			candidates = append(candidates, first["default_message"])
		}
	default:
		return "", false
	}
	candidates = append(candidates, object["message"], object["error_description"], object["error_type"], object["error"])
	for _, candidate := range candidates {
		switch candidate := candidate.(type) {
		case nil:
		case bool:
			if candidate {
				return "true", true
			}
		case string:
			return candidate, true
		default:
			return string(compact(candidate)), true
		}
	}
	// An object that says none of that, and holds something else, is shown as it came.
	for key := range object {
		switch key {
		case "messages", "message", "error_description", "error_type", "error":
		default:
			return "", false
		}
	}
	return "", true
}

// compact is a value as JSON, on one line, with nothing escaped that JSON does not need escaped.
func compact(value any) []byte {
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return []byte("null")
	}
	return bytes.TrimSuffix(text.Bytes(), []byte("\n"))
}

// escape is text for a URL's query or a form's value, as curl and jq's @uri write it: every byte
// but letters, digits and -._~ as %XX.
func escape(text string) string {
	var escaped strings.Builder
	for i := 0; i < len(text); i++ {
		switch b := text[i]; {
		case b >= 'A' && b <= 'Z', b >= 'a' && b <= 'z', b >= '0' && b <= '9', strings.IndexByte("-._~", b) >= 0:
			escaped.WriteByte(b)
		default:
			fmt.Fprintf(&escaped, "%%%02X", b)
		}
	}
	return escaped.String()
}

// poll runs check until it succeeds, tries times at most, pause apart. It ends with check's
// error, if it has one.
func (t *tool) poll(ctx context.Context, tries int, pause time.Duration, check func() (bool, error)) (bool, error) {
	// The limit is the time the tries add up to, whichever comes first: a check that takes long
	// itself, as a call to a server that is slow to answer does, counts against it.
	end := t.clock().Add(time.Duration(tries) * pause)
	for {
		ok, err := check()
		if ok || err != nil {
			return ok, err
		}
		if tries--; tries <= 0 || ctx.Err() != nil || !t.clock().Before(end) {
			return false, nil
		}
		t.wait(pause)
	}
}

// clock is the time now.
func (t *tool) clock() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

// retries counts the tries of something that is tried again: tries times at most, and for no
// longer than their pauses add up to, from the first one on. So a server that is slow to answer
// does not stretch the wait: the time its answers take counts against it.
type retries struct {
	tries int
	pause time.Duration
	n     int // how many so far
	end   time.Time
	now   func() time.Time
}

// limit is retries by the tool's clock: tries times at most, pause apart.
func (t *tool) limit(tries int, pause time.Duration) *retries {
	return &retries{tries: tries, pause: pause, now: t.clock}
}

// again counts one more try, and is whether there may be one.
func (r *retries) again() bool {
	if r.n == 0 {
		r.end = r.now().Add(time.Duration(r.tries) * r.pause)
	}
	if r.n >= r.tries || !r.now().Before(r.end) {
		return false
	}
	r.n++
	return true
}

// --- Trust -----------------------------------------------------------------------------------------

// verifies is whether the server at address answers with a certificate that config verifies.
func (t *tool) verifies(ctx context.Context, address string, config *tls.Config) bool {
	client := t.dialer.Client(config, probeTime)
	defer client.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return false
	}
	got, err := client.Do(request)
	if err != nil {
		return false
	}
	got.Body.Close()
	return true
}

// sent is the certificates the server at host (with its port, if that is not 443) sends, its own
// first, taken without verifying them: candidates to show, not certificates to trust.
func (t *tool) sent(ctx context.Context, host string) ([]*x509.Certificate, error) {
	certificates, err := t.dialer.Sent(ctx, "https://"+host+"/", probeTime)
	if err != nil {
		name, port, _ := strings.Cut(host, ":")
		if port == "" {
			port = "443"
		}
		return nil, fmt.Errorf("could not connect to %s:%s, or read its certificate", name, port)
	}
	return certificates, nil
}

// trustCA asks whether to trust root, shown with its name and SHA-256 fingerprint: what is shown
// is what is trusted. --yes does not answer it.
func (t *tool) trustCA(root *x509.Certificate, what, host, question string) error {
	name, fingerprint := trust.Subject(root), trust.Fingerprint(root)
	if !t.con.HasTerminal() {
		return fmt.Errorf("%s's root CA is %s, SHA-256 fingerprint %s. Once you have checked that, pass the CA with --ca FILE, or answer in a terminal.", what, name, fingerprint)
	}
	t.con.Say(what+"'s certificate is signed by this root CA:", "  "+name, "  SHA-256 fingerprint "+fingerprint,
		"Check the fingerprint against the CA your browser shows for "+host+", or ask whoever runs your CA.")
	if yes, err := t.con.Confirm(question); err != nil {
		return err
	} else if !yes {
		return errors.New("CA not trusted: pass it with --ca FILE")
	}
	return nil
}

// --- This release's files ----------------------------------------------------------------------------

// fetch is the file name of this version's GitHub release, checked against its SHA256SUMS.
func (t *tool) fetch(ctx context.Context, name string) ([]byte, error) {
	t.con.Info("Downloading %s from VKS Terminal %s's GitHub release", name, version)
	source := release.Source{URL: releases, Product: "VKS Terminal", Client: release.Client(t.dialer), Wait: t.wait}
	return source.Fetch(ctx, version, name)
}

// left is what a run that stops now leaves undone. Whatever ends the run reads it, a signal too,
// while the run may be setting it: so it is locked.
type left struct {
	mu   sync.Mutex
	text string
}

func (l *left) set(text string) {
	l.mu.Lock()
	l.text = text
	l.mu.Unlock()
}

func (l *left) get() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text
}
