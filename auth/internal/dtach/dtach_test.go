package dtach

import (
	"bytes"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestValidUser(t *testing.T) {
	for _, u := range []string{"a", "administrator-vsphere.local", "first.last", "_x", "0", strings.Repeat("a", 64)} {
		if !ValidUser(u) {
			t.Errorf("%q refused", u)
		}
	}
	for _, u := range []string{"", ".", "..", ".x", "-x", "A", "a/b", "a b", "a\x00", "../x", "x\n", strings.Repeat("a", 65)} {
		if ValidUser(u) {
			t.Errorf("%q taken", u)
		}
	}
}

func TestClamp(t *testing.T) {
	for _, c := range []struct{ n, min, want int }{{1, 2, 2}, {24, 2, 24}, {5000, 2, 1000}, {-3, 10, 10}, {1000, 10, 1000}} {
		if got := Clamp(c.n, c.min); got != c.want {
			t.Errorf("Clamp(%d, %d) = %d", c.n, c.min, got)
		}
	}
}

func TestLive(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, "s")
	if Live(socket) {
		t.Error("no socket, but live")
	}
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	if !Live(socket) {
		t.Error("listening, but not live")
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	l.Close()
	if _, err := os.Stat(socket); err != nil {
		t.Fatal(err)
	}
	if Live(socket) {
		t.Error("a socket left behind is live")
	}
}

// fakeProc is a proc file system in a folder.
type fakeProc struct {
	t   *testing.T
	dir string
}

func newFakeProc(t *testing.T) fakeProc {
	p := fakeProc{t, t.TempDir()}
	p.unix("")
	return p
}

// process adds a process, with the sockets (inodes) it holds.
func (p fakeProc) process(pid, ppid int, comm string, args []string, sockets ...string) {
	d := filepath.Join(p.dir, strconv.Itoa(pid))
	os.MkdirAll(filepath.Join(d, "fd"), 0o755)
	os.WriteFile(filepath.Join(d, "stat"), []byte(strconv.Itoa(pid)+" ("+comm+") S "+strconv.Itoa(ppid)+" 1 1 0 -1\n"), 0o644)
	os.WriteFile(filepath.Join(d, "cmdline"), []byte(strings.Join(args, "\x00")+"\x00"), 0o644)
	os.Symlink("/dev/null", filepath.Join(d, "fd", "0"))
	for i, s := range sockets {
		os.Symlink("socket:["+s+"]", filepath.Join(d, "fd", strconv.Itoa(i+3)))
	}
}

// unix writes net/unix: lines of "inode path state" ("L" for listening).
func (p fakeProc) unix(lines string) {
	b := "Num       RefCount Protocol Flags    Type St Inode Path\n"
	for _, l := range strings.Split(strings.TrimSpace(lines), "\n") {
		if l == "" {
			continue
		}
		f := strings.Fields(l)
		flags := "00000000"
		if f[2] == "L" {
			flags = "00010000"
		}
		b += "0000000000000000: 00000002 00000000 " + flags + " 0001 01 " + f[0] + " " + f[1] + "\n"
	}
	os.MkdirAll(filepath.Join(p.dir, "net"), 0o755)
	os.WriteFile(filepath.Join(p.dir, "net", "unix"), []byte(b), 0o644)
}

func TestShell(t *testing.T) {
	p := newFakeProc(t)
	sock, other := "/tmp/vks-terminal/ann", "/tmp/vks-terminal/bob"
	p.unix("100 " + sock + " L\n101 " + other + " L\n102 " + sock + " C")
	// The master holds the listening socket; its first client started it, so is its parent.
	p.process(10, 0, "dtach", Args(sock), "102")
	p.process(11, 10, "dtach", Args(sock), "100")
	p.process(12, 11, "bash", []string{"bash", "-l"})
	p.process(13, 0, "dtach", Args(sock), "103")
	// Not clients: another user's shell, a command line that differs, and the caller itself.
	p.process(20, 0, "dtach", Args(other))
	p.process(21, 0, "dtach", []string{"dtach", "-A", sock, "-z", "bash", "-l"})
	p.process(22, 0, "dtach", Args(sock+"x"))
	p.process(30, 0, "vks-terminal-shell", Args(sock))
	// comm with a space and a parenthesis.
	p.process(40, 12, "a) b", []string{"sleep", "1"})
	s, err := Proc(p.dir).Shell(sock, 30)
	if err != nil {
		t.Fatal(err)
	}
	if s.Master != 11 || !slices.Equal(s.Clients, []int{10, 13}) || !slices.Equal(s.Children, []int{12}) {
		t.Errorf("got %+v", s)
	}

	// No shell listening: every process with the command line is a client left behind.
	p.unix("")
	if s, err := Proc(p.dir).Shell(sock, 30); err != nil || s.Master != 0 || !slices.Equal(s.Clients, []int{10, 11, 13}) || s.Children != nil {
		t.Errorf("without a master: %+v %v", s, err)
	}

	// Without net/unix, /proc cannot tell the master: Shell says so rather than guess.
	os.Remove(filepath.Join(p.dir, "net", "unix"))
	if _, err := Proc(p.dir).Shell(sock, 30); err == nil {
		t.Error("no error without net/unix")
	}
}

// launch is a Launch with fakes, which records what it would run.
type launch struct {
	Launch
	stdout, stderr bytes.Buffer
	ran            []string
	env            []string
}

func newLaunch(t *testing.T, programs ...string) *launch {
	l := &launch{}
	l.Launch = Launch{
		Dir:     filepath.Join(t.TempDir(), "vks-terminal"),
		Proc:    Proc(newFakeProc(t).dir),
		TTY:     -1,
		Environ: []string{"HOME=/home/toolbox", "TERM=dumb"},
		LookPath: func(p string) (string, error) {
			if slices.Contains(programs, p) {
				return "/usr/bin/" + p, nil
			}
			return "", errors.New(p + " not found")
		},
		Exec: func(path string, args, env []string) error {
			l.ran = append([]string{path}, args...)
			l.env = env
			return errors.New("not in a test")
		},
	}
	l.Stdout, l.Stderr = &l.stdout, &l.stderr
	return l
}

func TestRun(t *testing.T) {
	l := newLaunch(t, "dtach", "bash")
	if code := l.Run([]string{"--version"}, "1.2.3"); code != 0 || l.stdout.String() != "vks-terminal-shell 1.2.3\n" {
		t.Errorf("--version: %d %q", code, l.stdout.String())
	}
	for _, args := range [][]string{nil, {"ann"}, {"ann", "24"}, {"ann", "24", "80", "x"}, {"../ann", "24", "80"},
		{"version", "x", "80"}, {"ann", "24", "80.5"}, {"-x", "24", "80"}, {"", "24", "80"}} {
		l := newLaunch(t, "dtach", "bash")
		if code := l.Run(args, "dev"); code != 2 || !strings.HasPrefix(l.stderr.String(), "Usage:") || l.ran != nil {
			t.Errorf("%q: %d %q %q", args, code, l.stderr.String(), l.ran)
		}
	}

	l = newLaunch(t, "dtach", "bash")
	if code := l.Run([]string{"first.last", "1", "5000"}, "dev"); code != 1 {
		t.Errorf("exit %d", code)
	}
	if want := append([]string{"/usr/bin/dtach"}, Args(filepath.Join(l.Dir, "first.last"))...); !slices.Equal(l.ran, want) {
		t.Errorf("ran %q", l.ran)
	}
	if !slices.Equal(l.env, []string{"HOME=/home/toolbox", "TERM=xterm-256color"}) {
		t.Errorf("env %q", l.env)
	}
	if fi, err := os.Stat(l.Dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("socket folder: %v %v", fi, err)
	}

	// Without dtach, a plain login shell.
	l = newLaunch(t, "bash")
	l.Run([]string{"ann", "24", "80"}, "dev")
	if !slices.Equal(l.ran, []string{"/usr/bin/bash", "bash", "-l"}) {
		t.Errorf("without dtach: ran %q", l.ran)
	}
}
