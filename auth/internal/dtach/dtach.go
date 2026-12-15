// Package dtach is the user's shell in a toolbox pod: one bash -l per user, run by dtach so that it
// outlives the terminal connection, with its socket in Dir. vks-terminal-shell starts the shell or
// returns to it (Launch); vks-terminal-auth release asks whether it still runs (Live).
//
// A shell is a dtach master, which listens on the socket and runs bash on a pseudo-terminal, and
// the dtach clients attached to it: one for each terminal connection, which the exec API runs on
// the connection's terminal. A connection that dropped can leave its client behind, so returning
// to the shell ends the shell's other clients first. They are found through /proc, by their exact
// command line (Args): a client is any process with that command line that does not hold the
// socket's listening end, which only the master does.
package dtach

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// Dir is where the shells' sockets are in the pod, one per user: Dir/<user>.
const Dir = "/tmp/vks-terminal"

// MinRows, MinCols and MaxSize bound the terminal size a shell is started at.
const (
	MinRows = 2
	MinCols = 10
	MaxSize = 1000
)

// userName is a user's name as the page and the vCenter server make it for a file name: lower
// case letters, digits, '.', '_' and '-', not starting with '.' or '-', at most 64 characters.
var userName = regexp.MustCompile(`^[a-z0-9_][a-z0-9._-]{0,63}$`)

// ValidUser says whether user can name a shell.
func ValidUser(user string) bool { return userName.MatchString(user) }

// Args is the command line of every process of the shell whose socket is socket: its master, and
// each client attached to it. -E and -z: no detach character and no suspend key, so everything the
// user types reaches the shell; -r winch: on attaching, the shell is told its size has changed.
func Args(socket string) []string {
	return []string{"dtach", "-A", socket, "-E", "-z", "-r", "winch", "bash", "-l"}
}

// Live says whether a shell answers on socket. dtach removes its socket when the shell ends; one
// left behind by a crash refuses the connection.
func Live(socket string) bool {
	c, err := net.DialTimeout("unix", socket, 2*time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// Clamp is n bounded to [least, MaxSize].
func Clamp(n, least int) int {
	return max(least, min(n, MaxSize))
}

// SetSize sets the size of the terminal open as fd. When the size changes, the terminal's
// foreground processes get SIGWINCH.
func SetSize(fd, rows, cols int) error {
	ws := struct{ rows, cols, x, y uint16 }{uint16(rows), uint16(cols), 0, 0}
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.TIOCSWINSZ, uintptr(unsafe.Pointer(&ws)))
	if e != 0 {
		return e
	}
	return nil
}

// Size reads the size of the terminal open as fd.
func Size(fd int) (rows, cols int, err error) {
	var ws struct{ rows, cols, x, y uint16 }
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws)))
	if e != 0 {
		return 0, 0, e
	}
	return int(ws.rows), int(ws.cols), nil
}

// Proc is a proc file system, normally "/proc".
type Proc string

// process is what Proc tells of a process.
type process struct {
	pid, ppid, pgrp, tpgid int
	args                   []string
}

// processes lists the processes Proc can read. One that ends while it is read is left out.
func (p Proc) processes() ([]process, error) {
	entries, err := os.ReadDir(string(p))
	if err != nil {
		return nil, err
	}
	var ps []process
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		dir := filepath.Join(string(p), e.Name())
		stat, err1 := os.ReadFile(filepath.Join(dir, "stat"))
		cmdline, err2 := os.ReadFile(filepath.Join(dir, "cmdline"))
		if err1 != nil || err2 != nil {
			continue
		}
		// pid (comm) state ppid ...: comm may hold spaces and parentheses, so read after the last ')'.
		i := strings.LastIndexByte(string(stat), ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(string(stat[i+1:]))
		// state ppid pgrp session tty_nr tpgid
		if len(f) < 6 {
			continue
		}
		ppid, err1 := strconv.Atoi(f[1])
		pgrp, err2 := strconv.Atoi(f[2])
		tpgid, err3 := strconv.Atoi(f[5])
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		ps = append(ps, process{pid, ppid, pgrp, tpgid, strings.Split(strings.TrimSuffix(string(cmdline), "\x00"), "\x00")})
	}
	return ps, nil
}

// listening is the inodes of the unix sockets listening on path, from Proc's net/unix.
func (p Proc) listening(path string) (map[string]bool, error) {
	b, err := os.ReadFile(filepath.Join(string(p), "net", "unix"))
	if err != nil {
		return nil, err
	}
	inodes := map[string]bool{}
	// Num RefCount Protocol Flags Type St Inode Path; Flags 00010000 is __SO_ACCEPTCON, listening.
	for _, line := range strings.Split(string(b), "\n")[1:] {
		f := strings.Fields(line)
		if len(f) == 8 && f[7] == path && f[3] == "00010000" {
			inodes[f[6]] = true
		}
	}
	return inodes, nil
}

// holds says whether process pid has an open file descriptor on one of the sockets inodes names.
func (p Proc) holds(pid int, inodes map[string]bool) bool {
	dir := filepath.Join(string(p), strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		l, err := os.Readlink(filepath.Join(dir, e.Name()))
		if err == nil && strings.HasPrefix(l, "socket:[") && inodes[strings.TrimSuffix(l[len("socket:["):], "]")] {
			return true
		}
	}
	return false
}

func same(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Shell is what Proc shows of the shell whose socket is socket.
type Shell struct {
	// Master is the dtach master's process ID, 0 if it has none.
	Master int
	// Clients are the dtach clients attached to it, or left behind by connections that dropped.
	Clients []int
	// Children are the master's children: the shell's bash, normally one.
	Children []int
	// Foreground is the process group in the foreground of the shell's terminal (bash's, or that
	// of the program it runs), as the first child shows it.
	Foreground int
}

// Shell finds the processes of the shell whose socket is socket, other than the process self.
func (p Proc) Shell(socket string, self int) (Shell, error) {
	ps, err := p.processes()
	if err != nil {
		return Shell{}, err
	}
	inodes, err := p.listening(socket)
	if err != nil {
		return Shell{}, err
	}
	want := Args(socket)
	var s Shell
	for _, q := range ps {
		if q.pid == self || !same(q.args, want) {
			continue
		}
		if len(inodes) > 0 && p.holds(q.pid, inodes) {
			s.Master = q.pid
		} else {
			s.Clients = append(s.Clients, q.pid)
		}
	}
	if s.Master != 0 {
		for _, q := range ps {
			if q.ppid == s.Master {
				if s.Children == nil {
					s.Foreground = q.tpgid
				}
				s.Children = append(s.Children, q.pid)
			}
		}
	}
	return s, nil
}

// args reads a process's command line, nil if it has ended.
func (p Proc) args(pid int) []string {
	b, err := os.ReadFile(filepath.Join(string(p), strconv.Itoa(pid), "cmdline"))
	if err != nil || len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
}

// End ends the clients of the shell whose socket is socket: SIGTERM, on which dtach puts its
// terminal back and exits, and SIGKILL for one still there after a second. A process ID is only
// signalled while it still has the client's command line, so a reused one is left alone.
func (p Proc) End(socket string, clients []int) {
	want := Args(socket)
	signal := func(pid int, sig syscall.Signal) bool {
		if !same(p.args(pid), want) {
			return false
		}
		return syscall.Kill(pid, sig) == nil
	}
	var left []int
	for _, pid := range clients {
		if signal(pid, syscall.SIGTERM) {
			left = append(left, pid)
		}
	}
	for deadline := time.Now().Add(time.Second); len(left) > 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
		var still []int
		for _, pid := range left {
			if same(p.args(pid), want) {
				still = append(still, pid)
			}
		}
		left = still
	}
	for _, pid := range left {
		signal(pid, syscall.SIGKILL)
	}
}

// ShellTerminal opens the terminal of the shell's bash (a child of the master), for its size.
func (p Proc) ShellTerminal(s Shell) (*os.File, error) {
	for _, pid := range s.Children {
		f, err := os.OpenFile(filepath.Join(string(p), strconv.Itoa(pid), "fd", "0"), os.O_WRONLY|syscall.O_NOCTTY, 0)
		if err != nil {
			continue
		}
		if _, _, err := Size(int(f.Fd())); err == nil {
			return f, nil
		}
		f.Close()
	}
	return nil, errors.New("found no terminal of the shell")
}

// Resize sets the size of the shell's terminal, t, and waits until the processes in its foreground
// (bash, or the program it runs) have taken the SIGWINCH that sends, so that they read the size
// before it changes again: at most timeout.
func (p Proc) Resize(s Shell, t *os.File, rows, cols int, timeout time.Duration) error {
	if err := SetSize(int(t.Fd()), rows, cols); err != nil {
		return err
	}
	if s.Foreground <= 0 {
		return nil
	}
	for deadline := time.Now().Add(timeout); ; time.Sleep(2 * time.Millisecond) {
		pending, err := p.pending(s.Foreground, syscall.SIGWINCH)
		if err != nil || !pending {
			return err
		}
		if time.Now().After(deadline) {
			return errors.New("the shell's programs have not taken the size change")
		}
	}
}

// pending says whether a process in process group pgrp has sig pending.
func (p Proc) pending(pgrp int, sig syscall.Signal) (bool, error) {
	ps, err := p.processes()
	if err != nil {
		return false, err
	}
	bit := uint64(1) << (uint(sig) - 1)
	for _, q := range ps {
		if q.pgrp != pgrp {
			continue
		}
		b, err := os.ReadFile(filepath.Join(string(p), strconv.Itoa(q.pid), "status"))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			k, v, ok := strings.Cut(line, ":")
			if ok && (k == "SigPnd" || k == "ShdPnd") {
				if m, err := strconv.ParseUint(strings.TrimSpace(v), 16, 64); err == nil && m&bit != 0 {
					return true, nil
				}
			}
		}
	}
	return false, nil
}
