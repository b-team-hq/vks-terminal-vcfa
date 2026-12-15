package dtach

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// The tests start vks-terminal-shell as this test binary, with VKS_TERMINAL_SHELL_TEST_DIR set to
// the folder for the sockets. In the shell, the binary with VKS_TERMINAL_SHELL_TEST_WINCH set is a
// program that, like a full-screen one, says its terminal's size when it starts and when it changes
// (to a size it has not drawn at).
func TestMain(m *testing.M) {
	if os.Getenv("VKS_TERMINAL_SHELL_TEST_WINCH") != "" {
		winch := make(chan os.Signal, 1)
		signal.Notify(winch, syscall.SIGWINCH)
		// Like many programs, it redraws only for a size it has not drawn at.
		rows, cols, _ := Size(0)
		fmt.Printf("started at %d x %d\r\n", rows, cols)
		for range winch {
			if r, c, _ := Size(0); r != rows || c != cols {
				rows, cols = r, c
				fmt.Printf("resized to %d x %d\r\n", rows, cols)
			}
		}
	}
	if dir := os.Getenv("VKS_TERMINAL_SHELL_TEST_DIR"); dir != "" {
		l := DefaultLaunch()
		l.Dir = dir
		os.Exit(l.Run(os.Args[1:], "test"))
	}
	os.Exit(m.Run())
}

func ioctl(fd uintptr, req uint, arg unsafe.Pointer) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(req), uintptr(arg)); e != 0 {
		return e
	}
	return nil
}

// terminal is vks-terminal-shell on a pseudo-terminal of its own, as on a terminal connection.
type terminal struct {
	t    *testing.T
	pty  *os.File
	cmd  *exec.Cmd
	done chan struct{}
	mu   sync.Mutex
	out  strings.Builder
}

func startTerminal(t *testing.T, dir, user string, rows, cols int) *terminal {
	t.Helper()
	pty, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminals: %v", err)
	}
	var unlock int32
	var n uint32
	if err := ioctl(pty.Fd(), syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)); err != nil {
		t.Fatal(err)
	}
	if err := ioctl(pty.Fd(), syscall.TIOCGPTN, unsafe.Pointer(&n)); err != nil {
		t.Fatal(err)
	}
	tty, err := os.OpenFile("/dev/pts/"+strconv.Itoa(int(n)), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer tty.Close()
	home := filepath.Join(filepath.Dir(dir), "home")
	os.MkdirAll(home, 0o700)
	// A prompt the tests know, whatever the system's profile sets.
	os.WriteFile(filepath.Join(home, ".bash_profile"), []byte("PS1='$ '\n"), 0o600)
	cmd := exec.Command(os.Args[0], user, strconv.Itoa(rows), strconv.Itoa(cols))
	cmd.Env = append(os.Environ(), "VKS_TERMINAL_SHELL_TEST_DIR="+dir, "HOME="+home)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	term := &terminal{t: t, pty: pty, cmd: cmd, done: make(chan struct{})}
	go func() {
		b := make([]byte, 4096)
		for {
			n, err := pty.Read(b)
			term.mu.Lock()
			term.out.Write(b[:n])
			term.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	go func() { cmd.Wait(); close(term.done) }()
	t.Cleanup(func() {
		cmd.Process.Kill()
		<-term.done
		pty.Close()
	})
	return term
}

func (term *terminal) output() string {
	term.mu.Lock()
	defer term.mu.Unlock()
	return term.out.String()
}

func (term *terminal) send(s string) {
	if _, err := term.pty.Write([]byte(s)); err != nil {
		term.t.Fatal(err)
	}
}

// expect waits for the terminal to show s.
func (term *terminal) expect(s string) {
	term.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if strings.Contains(term.output(), s) {
			return
		}
	}
	term.t.Fatalf("the terminal never showed %q; it shows:\n%s", s, term.output())
}

// ended waits for vks-terminal-shell, by then dtach, to exit.
func (term *terminal) ended() {
	term.t.Helper()
	select {
	case <-term.done:
	case <-time.After(10 * time.Second):
		term.t.Fatalf("still attached; the terminal shows:\n%s", term.output())
	}
}

// TestShellReturns runs the real dtach and bash: a second connection to the same shell ends the
// first one's client, and a program in the shell sees its terminal change size once the new
// connection is attached, which is what makes it redraw; even when the size is the one it had.
func TestShellReturns(t *testing.T) {
	for _, p := range []string{"dtach", "bash"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skipf("no %s", p)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "vks-terminal")
	socket := filepath.Join(dir, "ann")

	a := startTerminal(t, dir, "ann", 30, 100)
	a.expect("$ ")
	a.send("VKS_TERMINAL_SHELL_TEST_WINCH=1 " + self + "\r")
	a.expect("started at 30 x 100")
	if !Live(socket) {
		t.Fatal("no shell answers on the socket")
	}

	b := startTerminal(t, dir, "ann", 40, 120)
	a.ended()
	b.expect("resized to 40 x 120")

	// Back at the same size.
	c := startTerminal(t, dir, "ann", 40, 120)
	b.ended()
	c.expect("resized to 40 x 120")
	if strings.Contains(c.output(), "39 x") {
		t.Errorf("the connection showed the size it was not for:\n%s", c.output())
	}

	// Another user's shell is another shell, and leaves this one's client alone.
	d := startTerminal(t, dir, "bob", 24, 80)
	d.expect("$ ")
	d.send(`echo "si""ze $(stty size)"` + "\r")
	d.expect("size 24 80")
	select {
	case <-c.done:
		t.Fatal("another user's shell ended this one's client")
	case <-time.After(200 * time.Millisecond):
	}

	c.send("\x03")
	c.expect("$ ")
	c.send("exit\r")
	c.ended()
	for deadline := time.Now().Add(5 * time.Second); Live(socket) && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	if Live(socket) {
		t.Error("the shell exited, but its socket still answers")
	}
	d.send("exit\r")
	d.ended()
}
