// Package upload is vks-terminal-files put: it writes files that the VKS Terminal page uploads into
// the user's home folder in a toolbox pod, and nowhere else.
//
// The page (or VKS Terminal for vCenter's server) runs it over a pod exec, whose standard input can
// never be closed (v4.channel.k8s.io), and through VCF Automation's proxy, which mangles &, + and %
// in a command's arguments. So it takes nothing in its arguments: standard input carries a header,
// one line of JSON, then the files' bytes one after another, exactly as many as the header says.
// It answers on standard output, one line of JSON each time:
//
//	{"ready":true}                        the header is good: send the files' bytes
//	{"error":"...","code":"..."}          refused or failed (and the command exits 1)
//	{"done":true,"saved":["a/b.txt"]}     every file is in place (and the command exits 0)
//
// With "check":true in the header, it answers done or the refusal at once, and reads no bytes.
//
// Every path is opened through an os.Root on the home folder, so no name, .. or symlink reaches
// outside it. A file is written under a temporary name in its folder and only then given its name,
// so nobody sees half a file, and an existing file is replaced only if the header says so. Before
// the first byte, it checks that the files fit: in the volume's free space, and in the home
// folder's size limit (Kubernetes evicts a pod whose emptyDir outgrows its limit, which would end
// the user's shell).
package upload

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// Usage is vks-terminal-files's usage.
const Usage = `Usage: vks-terminal-files put
       vks-terminal-files --version

put writes files that the VKS Terminal page uploads into your home folder. The page runs it and
sends what it needs on standard input; there is nothing to type.
`

// HomeLimit is the size limit of the home folder's volume in a toolbox pod (sizeLimit of its
// emptyDir, in both VKS Terminal and VKS Terminal for vCenter).
const HomeLimit = 2 << 30

// Reserve is room left free after an upload, for the shell's history and the CLIs' caches.
const Reserve = 4 << 20

// tempPrefix starts the names of files being written. Uploads may not use it.
const tempPrefix = ".vks-terminal-upload-"

// maxHeader bounds the header line; maxFiles the number of files in one upload.
const (
	maxHeader = 1 << 20
	maxFiles  = 1000
)

// Header is the first line on standard input.
type Header struct {
	// Dir is the folder for the files, relative to the home folder ("" for the home folder itself).
	// Missing folders are made.
	Dir string `json:"dir"`
	// Replace lets a file replace an existing file of its name; without it, an upload that would
	// replace one is refused before any byte is written.
	Replace bool   `json:"replace"`
	Files   []File `json:"files"`
	// Check only checks the upload (names, existing files, room) and answers done, or why not,
	// without reading any bytes: for a client that must know before it sends them (VKS Terminal
	// for vCenter's server, whose browser request cannot be answered halfway).
	Check bool `json:"check,omitempty"`
}

// File is one file of an upload: its bytes follow those of the files before it.
type File struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// Answer is a line on standard output.
type Answer struct {
	Ready bool   `json:"ready,omitempty"`
	Done  bool   `json:"done,omitempty"`
	Error string `json:"error,omitempty"`
	// Code: "bad" (the header), "name" (a file or folder name), "exists" (Exists lists them),
	// "space" (Free and Need say how much), "stopped" (the bytes stopped coming) or "write".
	Code   string   `json:"code,omitempty"`
	Exists []string `json:"exists,omitempty"`
	Free   int64    `json:"free,omitempty"`
	Need   int64    `json:"need,omitempty"`
	// Saved: the files in place, relative to the home folder (also with an error, those written
	// before it).
	Saved []string `json:"saved,omitempty"`
}

// Put is vks-terminal-files put.
type Put struct {
	Home string // the home folder
	// Limit is the home folder's size limit (HomeLimit), or 0 for none.
	Limit int64
	// Free is the free space in the volume that holds dir, in bytes (statfs).
	Free func(dir string) (int64, error)
	// Stall: when no byte has come for this long, the upload ends with code "stopped", and its
	// unfinished file is removed. A dropped connection may otherwise never end the command.
	Stall time.Duration
	// Exit ends the command after a stall (os.Exit): the read it waits on cannot be interrupted.
	Exit func(code int)
}

// DefaultPut is the Put of the command in a toolbox pod.
func DefaultPut() Put {
	home := os.Getenv("HOME")
	if home == "" {
		home = "/home/toolbox"
	}
	return Put{Home: home, Limit: HomeLimit, Free: statfsFree, Stall: 2 * time.Minute, Exit: os.Exit}
}

func statfsFree(dir string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

// failure is a refusal or failure, with its Answer code.
type failure struct {
	code string
	msg  string
	a    Answer
}

func (f *failure) Error() string { return f.msg }

func fail(code, format string, args ...any) *failure {
	return &failure{code: code, msg: fmt.Sprintf(format, args...)}
}

// Run reads the header and the files from in, and answers on out. It returns the exit code.
func (p Put) Run(in io.Reader, out io.Writer) int {
	w := &writer{out: out}
	r := bufio.NewReaderSize(in, maxHeader)
	h, err := readHeader(r)
	if err != nil {
		return w.fail(err, nil)
	}
	root, err := os.OpenRoot(p.Home)
	if err != nil {
		return w.fail(fail("write", "cannot open your home folder: %v", err), nil)
	}
	defer root.Close()
	if err := p.check(root, h); err != nil {
		return w.fail(err, nil)
	}
	if h.Check {
		w.send(Answer{Done: true})
		return 0
	}
	if h.Dir != "" {
		if err := root.MkdirAll(h.Dir, 0o755); err != nil {
			return w.fail(fail("name", "cannot make folder ~/%s: %v", h.Dir, cleanErr(err)), nil)
		}
	}
	w.send(Answer{Ready: true})

	s := &stall{}
	if p.Stall > 0 {
		done := make(chan struct{})
		defer close(done)
		go p.watch(s, root, w, done)
	}
	var saved []string
	for _, f := range h.Files {
		target := path.Join(h.Dir, f.Name)
		if err := p.write(root, s, r, h, f, target); err != nil {
			if s.stopped() {
				return 1 // the watch has answered, and ends the command
			}
			return w.fail(err, saved)
		}
		saved = append(saved, target)
	}
	w.send(Answer{Done: true, Saved: saved})
	return 0
}

func readHeader(r *bufio.Reader) (Header, error) {
	var h Header
	// The reader's buffer is maxHeader long, so a longer line stops at ErrBufferFull.
	line, err := r.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return h, fail("bad", "the header is longer than %d bytes", maxHeader)
	}
	if err != nil {
		return h, fail("bad", "no header line on standard input (this command is run by the VKS Terminal page)")
	}
	dec := json.NewDecoder(strings.NewReader(string(line)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&h); err != nil {
		return h, fail("bad", "unreadable header: %v", err)
	}
	if len(h.Files) == 0 {
		return h, fail("bad", "no files to upload")
	}
	if len(h.Files) > maxFiles {
		return h, fail("bad", "more than %d files in one upload", maxFiles)
	}
	dir, err := CleanDir(h.Dir)
	if err != nil {
		return h, err
	}
	h.Dir = dir
	seen := map[string]bool{}
	for _, f := range h.Files {
		if err := CheckName(f.Name); err != nil {
			return h, err
		}
		if f.Size < 0 {
			return h, fail("bad", "file %q has a negative size", f.Name)
		}
		if seen[f.Name] {
			return h, fail("name", "file %q is in the upload twice", f.Name)
		}
		seen[f.Name] = true
	}
	return h, nil
}

// CheckName says why name cannot be a file's or folder's name in an upload, or nil if it can: a
// name, not a path, of at most 255 bytes of UTF-8, without control characters, not . or .., and
// not one of the temporary names of files being written.
func CheckName(name string) error {
	switch {
	case name == "" || name == "." || name == "..":
		return fail("name", "%q is not a file name", name)
	case len(name) > 255:
		return fail("name", "name %.40q… is longer than 255 bytes", name)
	case !utf8.ValidString(name):
		return fail("name", "name %q is not UTF-8", name)
	case strings.ContainsRune(name, '/'):
		return fail("name", "name %q holds a /", name)
	case strings.HasPrefix(name, tempPrefix):
		return fail("name", "name %q is kept for files being uploaded", name)
	}
	for _, c := range name {
		if unicode.IsControl(c) {
			return fail("name", "name %q holds a control character", name)
		}
	}
	return nil
}

// CleanDir is dir as a relative path in the home folder, "" for the folder itself. It takes a
// leading ~/ (or ~) and trailing slashes, and refuses absolute paths, and . or .. anywhere.
func CleanDir(dir string) (string, error) {
	d := strings.TrimSpace(dir)
	switch {
	case d == "~":
		d = ""
	case strings.HasPrefix(d, "~/"):
		d = d[2:]
	}
	d = strings.TrimRight(d, "/")
	if d == "" {
		return "", nil
	}
	if strings.HasPrefix(d, "/") {
		return "", fail("name", "folder %q is not in your home folder: give it relative to it, like uploads/today", dir)
	}
	var parts []string
	for _, part := range strings.Split(d, "/") {
		if part == "" {
			continue // a doubled slash
		}
		if err := CheckName(part); err != nil {
			return "", fail("name", "folder %q: %v", dir, err)
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "/"), nil
}

// check refuses an upload that would replace files (without Replace) or not fit.
func (p Put) check(root *os.Root, h Header) error {
	var exists []string
	for _, f := range h.Files {
		target := path.Join(h.Dir, f.Name)
		fi, err := root.Lstat(target)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil && isNotDir(err):
			return fail("name", "~/%s: a part of the folder is a file", h.Dir)
		case err != nil:
			return fail("name", "~/%s: %v", target, cleanErr(err))
		case !fi.Mode().IsRegular():
			return fail("name", "~/%s exists and is not a file (a folder or a link): it cannot be replaced", target)
		}
		exists = append(exists, target)
	}
	if len(exists) > 0 && !h.Replace {
		f := fail("exists", "%s already exist%s", strings.Join(exists, ", "), map[bool]string{true: "s"}[len(exists) == 1])
		f.a.Exists = exists
		return f
	}
	var need int64
	for _, f := range h.Files {
		need += (f.Size + 4095) &^ 4095 // whole blocks
	}
	free, err := p.free(root)
	if err != nil {
		return fail("write", "cannot tell how much room your home folder has: %v", err)
	}
	if need+Reserve > free {
		f := fail("space", "the upload needs %s, and your home folder has %s free", size(need), size(max(free-Reserve, 0)))
		f.a.Free, f.a.Need = max(free-Reserve, 0), need
		return f
	}
	return nil
}

// free is the room left in the home folder: the volume's free space, and what is left of Limit.
func (p Put) free(root *os.Root) (int64, error) {
	free, err := p.Free(p.Home)
	if err != nil {
		return 0, err
	}
	if p.Limit > 0 {
		used := usage(root.FS())
		free = min(free, p.Limit-used)
	}
	return free, nil
}

// usage is what the files in fsys take on disk, as Kubernetes counts an emptyDir's use.
func usage(fsys fs.FS) int64 {
	var total int64
	fs.WalkDir(fsys, ".", func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d == nil {
			return nil // unreadable: skip
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			total += st.Blocks * 512
		} else {
			total += fi.Size()
		}
		return nil
	})
	return total
}

// write writes one file from r: under a temporary name, then under its own.
func (p Put) write(root *os.Root, s *stall, r io.Reader, h Header, f File, target string) error {
	tmp := path.Join(h.Dir, tempPrefix+random())
	out, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fail("write", "cannot write in ~/%s: %v", h.Dir, cleanErr(err))
	}
	if !s.start(root, tmp) {
		out.Close()
		root.Remove(tmp)
		return fail("stopped", "the upload stopped")
	}
	defer func() {
		if s.finish() {
			root.Remove(tmp) // after the rename or link, there is nothing left to remove
		}
	}()
	n, err := io.CopyN(out, &counting{r: r, s: s}, f.Size)
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	switch {
	case errors.Is(err, io.EOF):
		return fail("stopped", "the upload of %s stopped after %d of %d bytes", f.Name, n, f.Size)
	case err != nil:
		return fail("write", "writing ~/%s: %v", target, cleanErr(err))
	}
	if h.Replace {
		err = root.Rename(tmp, target)
	} else {
		// A link fails if the name has been taken since the check: nothing is replaced.
		err = root.Link(tmp, target)
		if errors.Is(err, fs.ErrExist) {
			f := fail("exists", "~/%s was made while it uploaded, and is kept", target)
			f.a.Exists = []string{target}
			return f
		}
	}
	if err != nil {
		return fail("write", "saving ~/%s: %v", target, cleanErr(err))
	}
	return nil
}

func random() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func isNotDir(err error) bool {
	return errors.Is(err, syscall.ENOTDIR)
}

// cleanErr drops the operation and path from err, which messages name themselves.
func cleanErr(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Err
	}
	return err
}

func size(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

// writer writes answers, one at a time.
type writer struct {
	mu  sync.Mutex
	out io.Writer
}

func (w *writer) send(a Answer) {
	b, _ := json.Marshal(a)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.out.Write(append(b, '\n'))
}

func (w *writer) fail(err error, saved []string) int {
	var f *failure
	if !errors.As(err, &f) {
		f = fail("write", "%v", err)
	}
	a := f.a
	a.Error, a.Code, a.Saved = f.msg, f.code, saved
	w.send(a)
	return 1
}

// stall tracks the file being written and when its last bytes came, for watch.
type stall struct {
	mu      sync.Mutex
	root    *os.Root
	tmp     string
	last    time.Time
	writing bool
	ended   bool
}

func (s *stall) start(root *os.Root, tmp string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.root, s.tmp, s.last, s.writing = root, tmp, time.Now(), true
	return !s.ended
}

// finish ends a file: it says whether its temporary file is still the writer's to remove.
func (s *stall) finish() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writing = false
	return !s.ended
}

func (s *stall) progress() {
	s.mu.Lock()
	s.last = time.Now()
	s.mu.Unlock()
}

func (s *stall) stopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended
}

// watch ends the upload when no byte has come for p.Stall: removes the unfinished file, answers,
// and ends the command.
func (p Put) watch(s *stall, root *os.Root, w *writer, done <-chan struct{}) {
	tick := time.NewTicker(min(p.Stall/4, time.Second))
	defer tick.Stop()
	for {
		select {
		case <-done:
			return
		case <-tick.C:
		}
		s.mu.Lock()
		if s.writing && time.Since(s.last) >= p.Stall {
			s.ended = true
			root.Remove(s.tmp)
			s.mu.Unlock()
			w.fail(fail("stopped", "no data came for %s: the upload stopped", p.Stall), nil)
			p.Exit(1)
			return
		}
		s.mu.Unlock()
	}
}

type counting struct {
	r io.Reader
	s *stall
}

func (c *counting) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	if n > 0 {
		c.s.progress()
	}
	return n, err
}
