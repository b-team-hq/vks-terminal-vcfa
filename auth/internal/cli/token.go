package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
)

// maxLine is the longest token line taken: far longer than a portal session token.
const maxLine = 64 << 10

// release has the toolbox forget the portal session of a terminal whose shell ended, and prints
// whether it did: "kept" if the shell still runs, or another browser tab
// has saved a token since.
func (e *Env) release(stdout io.Writer) error {
	kept, err := e.state.Release(e.attachment, e.shell)
	if err != nil {
		return err
	}
	if kept {
		fmt.Fprintln(stdout, "kept")
	} else {
		fmt.Fprintln(stdout, "removed")
	}
	return nil
}

// token reads the portal session token, one line, from r and keeps it in the state directory. The
// token is never printed or passed as an argument.
func (e *Env) token(r io.Reader) error {
	line, err := bufio.NewReader(io.LimitReader(r, maxLine+1)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if len(strings.TrimSuffix(line, "\n")) > maxLine {
		return errors.New("the line on standard input is longer than 64 KiB")
	}
	token := strings.TrimSpace(line)
	if token == "" {
		return errors.New("no token on standard input")
	}
	for i := 0; i < len(token); i++ {
		if token[i] <= ' ' || token[i] > '~' {
			return errors.New("the token on standard input has characters a token cannot have")
		}
	}
	return e.state.SaveToken(token, e.attachment)
}
