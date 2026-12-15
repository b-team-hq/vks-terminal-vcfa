package dtach

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Usage is vks-terminal-shell's usage.
const Usage = `Usage: vks-terminal-shell USER ROWS COLS
       vks-terminal-shell --version

Starts USER's shell in this toolbox pod, ROWS by COLS characters, or returns to it: bash -l under
dtach, with its socket in ` + Dir + `/USER, so that it outlives the terminal connection. The VKS
Terminal page (and VKS Terminal for vCenter) runs it as the command of every terminal connection.
Returning to the shell, it ends the shell's other connections and makes it redraw at the new size.
USER is lower case letters, digits, '.', '_' and '-', not starting with '.' or '-'.
`

// Launch is vks-terminal-shell: it starts a user's shell, or returns to it, on its own terminal.
type Launch struct {
	Dir     string // where the sockets are: the package's Dir
	Proc    Proc
	TTY     int // the terminal: the connection's, on standard input
	Stdout  io.Writer
	Stderr  io.Writer
	Environ []string
	// LookPath finds a program; Exec runs one in place of this one (syscall.Exec), and returns only
	// if it could not.
	LookPath func(string) (string, error)
	Exec     func(path string, args, env []string) error
}

// DefaultLaunch is the Launch of the command in a toolbox pod.
func DefaultLaunch() Launch {
	return Launch{
		Dir:      Dir,
		Proc:     "/proc",
		TTY:      0,
		Stdout:   os.Stdout,
		Stderr:   os.Stderr,
		Environ:  os.Environ(),
		LookPath: exec.LookPath,
		Exec:     syscall.Exec,
	}
}

// Run runs the command line args (without the program's name) and returns its exit status, if it
// does not become the shell: 1 if it could not start one, 2 for a usage error.
//
// Returning to a shell that runs, it first ends the shell's other clients, then sets the shell's
// terminal one row short of ROWS and waits until the shell's programs have taken that change (the
// signal, not a guessed time), and sets this terminal to ROWS. dtach then attaches and gives the
// shell this terminal's size: a real change, which makes bash, or a full-screen program, redraw what
// a fresh terminal would otherwise not show, whatever size the shell had before.
func (l Launch) Run(args []string, version string) int {
	if len(args) == 1 && args[0] == "--version" {
		fmt.Fprintln(l.Stdout, "vks-terminal-shell", version)
		return 0
	}
	if len(args) != 3 {
		fmt.Fprint(l.Stderr, Usage)
		return 2
	}
	user := args[0]
	rows, err1 := strconv.Atoi(args[1])
	cols, err2 := strconv.Atoi(args[2])
	if !ValidUser(user) || err1 != nil || err2 != nil {
		fmt.Fprint(l.Stderr, Usage)
		return 2
	}
	rows, cols = Clamp(rows, MinRows), Clamp(cols, MinCols)
	env := withTerm(l.Environ)

	dtach, err := l.LookPath("dtach")
	if err != nil {
		// A toolbox without dtach: a plain login shell, which ends with the connection.
		_ = SetSize(l.TTY, rows, cols)
		return l.exec("bash", []string{"bash", "-l"}, env)
	}
	if err := os.MkdirAll(l.Dir, 0o700); err != nil {
		fmt.Fprintf(l.Stderr, "vks-terminal-shell: %v\n", err)
		return 1
	}
	socket := filepath.Join(l.Dir, user)
	// If /proc cannot tell the master from the clients, no client is ended: dtach attaches anyway.
	if s, err := l.Proc.Shell(socket, os.Getpid()); err == nil {
		l.Proc.End(socket, s.Clients)
		if s.Master != 0 && Live(socket) {
			if f, err := l.Proc.ShellTerminal(s); err == nil {
				// Best effort: without it, the shell still gets SIGWINCH, but may not redraw.
				_ = l.Proc.Resize(s, f, rows-1, cols, 500*time.Millisecond)
				f.Close()
			}
		}
	}
	_ = SetSize(l.TTY, rows, cols)
	return l.exec(dtach, Args(socket), env)
}

// exec runs program in place of this one; it returns only if it could not.
func (l Launch) exec(program string, args, env []string) int {
	path := program
	if !filepath.IsAbs(path) {
		p, err := l.LookPath(program)
		if err != nil {
			fmt.Fprintf(l.Stderr, "vks-terminal-shell: %v\n", err)
			return 1
		}
		path = p
	}
	err := l.Exec(path, args, env)
	fmt.Fprintf(l.Stderr, "vks-terminal-shell: running %s: %v\n", program, err)
	return 1
}

// withTerm is env with TERM=xterm-256color, the terminal the page shows (xterm.js).
func withTerm(env []string) []string {
	out := make([]string, 0, len(env)+1)
	for _, e := range env {
		if !strings.HasPrefix(e, "TERM=") {
			out = append(out, e)
		}
	}
	return append(out, "TERM=xterm-256color")
}
