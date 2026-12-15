package upload

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// put is a Put on a fresh home folder with plenty of room.
func put(t *testing.T) Put {
	t.Helper()
	return Put{
		Home:  t.TempDir(),
		Free:  func(string) (int64, error) { return 1 << 40, nil },
		Stall: time.Minute,
		Exit:  func(int) { t.Error("exited") },
	}
}

func header(t *testing.T, h Header) string {
	t.Helper()
	b, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

// run runs p on input, and returns its exit code and answers.
func run(t *testing.T, p Put, input string) (int, []Answer) {
	t.Helper()
	var out bytes.Buffer
	code := p.Run(strings.NewReader(input), &out)
	var answers []Answer
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if line == "" {
			continue
		}
		var a Answer
		if err := json.Unmarshal([]byte(line), &a); err != nil {
			t.Fatalf("answer %q: %v", line, err)
		}
		answers = append(answers, a)
	}
	return code, answers
}

func last(t *testing.T, answers []Answer) Answer {
	t.Helper()
	if len(answers) == 0 {
		t.Fatal("no answer")
	}
	return answers[len(answers)-1]
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// leftovers lists the temporary files left in dir.
func leftovers(t *testing.T, dir string) []string {
	t.Helper()
	var found []string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(d.Name(), tempPrefix) {
			found = append(found, p)
		}
		return nil
	})
	return found
}

func TestPutWritesFiles(t *testing.T) {
	p := put(t)
	h := Header{Dir: "~/uploads/today/", Files: []File{{Name: "a.txt", Size: 5}, {Name: "empty", Size: 0}, {Name: "b c.yaml", Size: 3}}}
	code, answers := run(t, p, header(t, h)+"hello"+"x: 1")
	if code != 0 || len(answers) != 2 || !answers[0].Ready || !answers[1].Done {
		t.Fatalf("code %d, answers %+v", code, answers)
	}
	want := []string{"uploads/today/a.txt", "uploads/today/empty", "uploads/today/b c.yaml"}
	if strings.Join(answers[1].Saved, "|") != strings.Join(want, "|") {
		t.Errorf("saved %q, want %q", answers[1].Saved, want)
	}
	dir := filepath.Join(p.Home, "uploads", "today")
	if read(t, filepath.Join(dir, "a.txt")) != "hello" || read(t, filepath.Join(dir, "empty")) != "" ||
		read(t, filepath.Join(dir, "b c.yaml")) != "x: 1"[:3] {
		t.Error("the files do not hold what was sent")
	}
	if fi, _ := os.Stat(filepath.Join(dir, "a.txt")); fi.Mode().Perm()&0o022 != 0 || fi.Mode().Perm()&0o400 == 0 {
		t.Errorf("mode %v", fi.Mode())
	}
	if l := leftovers(t, p.Home); len(l) > 0 {
		t.Errorf("left %q", l)
	}
}

// It reads exactly the bytes the header names, as the exec's standard input never ends.
func TestPutReadsNoMore(t *testing.T) {
	p := put(t)
	pr, pw := io.Pipe()
	go func() {
		pw.Write([]byte(header(t, Header{Files: []File{{Name: "f", Size: 3}}})))
		pw.Write([]byte("abc"))
		// then nothing more, and no end
	}()
	var out bytes.Buffer
	done := make(chan int)
	go func() { done <- p.Run(pr, &out) }()
	select {
	case code := <-done:
		if code != 0 || read(t, filepath.Join(p.Home, "f")) != "abc" {
			t.Fatalf("code %d: %s", code, out.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("it waited for more input")
	}
	pw.Close()
}

func TestPutRefusesNames(t *testing.T) {
	for _, name := range []string{"", ".", "..", "a/b", "../x", "/etc/passwd", "a\x00b", "a\nb", "a\x1bb",
		tempPrefix + "x", strings.Repeat("n", 256)} {
		p := put(t)
		code, answers := run(t, p, header(t, Header{Files: []File{{Name: name, Size: 1}}})+"x")
		if a := last(t, answers); code != 1 || a.Code != "name" || a.Ready {
			t.Errorf("name %q: code %d, answers %+v", name, code, answers)
		}
	}
}

func TestPutRefusesFolders(t *testing.T) {
	for _, dir := range []string{"/tmp", "/home/toolbox/x", "..", "a/../..", "./a", "a/./b", "~/../x", "a/\x01"} {
		p := put(t)
		code, answers := run(t, p, header(t, Header{Dir: dir, Files: []File{{Name: "f", Size: 1}}})+"x")
		if a := last(t, answers); code != 1 || a.Code != "name" {
			t.Errorf("dir %q: code %d, answers %+v", dir, code, answers)
		}
	}
	for dir, want := range map[string]string{"": "", "~": "", "~/": "", "a//b/": "a/b", " notes ": "notes"} {
		if got, err := CleanDir(dir); err != nil || got != want {
			t.Errorf("CleanDir(%q) = %q, %v; want %q", dir, got, err, want)
		}
	}
}

// A symlink in the home folder that leads out of it is not followed, to write or to make folders.
func TestPutStaysInHome(t *testing.T) {
	p := put(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(p.Home, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "f"), filepath.Join(p.Home, "f")); err != nil {
		t.Fatal(err)
	}
	for _, h := range []Header{
		{Dir: "out", Files: []File{{Name: "x", Size: 1}}},
		{Dir: "out/new", Files: []File{{Name: "x", Size: 1}}},
		{Files: []File{{Name: "f", Size: 1}}, Replace: true},
	} {
		code, answers := run(t, p, header(t, h)+"x")
		if code != 1 || last(t, answers).Ready {
			t.Errorf("%+v: code %d, answers %+v", h, code, answers)
		}
	}
	entries, _ := os.ReadDir(outside)
	if len(entries) > 0 {
		t.Errorf("wrote outside the home folder: %v", entries)
	}
	// A link that stays inside is followed.
	os.Mkdir(filepath.Join(p.Home, "real"), 0o755)
	os.Symlink("real", filepath.Join(p.Home, "in"))
	if code, answers := run(t, p, header(t, Header{Dir: "in", Files: []File{{Name: "y", Size: 1}}})+"y"); code != 0 {
		t.Errorf("link inside: %+v", answers)
	}
	if read(t, filepath.Join(p.Home, "real", "y")) != "y" {
		t.Error("not written through the link inside")
	}
}

func TestPutExisting(t *testing.T) {
	p := put(t)
	os.WriteFile(filepath.Join(p.Home, "a"), []byte("old"), 0o644)
	h := Header{Files: []File{{Name: "a", Size: 3}, {Name: "b", Size: 3}}}
	code, answers := run(t, p, header(t, h)+"newnew")
	if a := last(t, answers); code != 1 || a.Code != "exists" || len(a.Exists) != 1 || a.Exists[0] != "a" || a.Ready {
		t.Fatalf("code %d, answers %+v", code, answers)
	}
	if read(t, filepath.Join(p.Home, "a")) != "old" {
		t.Error("replaced without Replace")
	}
	if _, err := os.Stat(filepath.Join(p.Home, "b")); err == nil {
		t.Error("wrote b although the upload was refused")
	}
	h.Replace = true
	if code, answers := run(t, p, header(t, h)+"newnew"); code != 0 {
		t.Fatalf("with Replace: %+v", answers)
	}
	if read(t, filepath.Join(p.Home, "a")) != "new" {
		t.Error("not replaced with Replace")
	}
	// A folder is never replaced.
	os.Mkdir(filepath.Join(p.Home, "d"), 0o755)
	if code, answers := run(t, p, header(t, Header{Replace: true, Files: []File{{Name: "d", Size: 1}}})+"x"); code != 1 ||
		last(t, answers).Code != "name" {
		t.Errorf("folder: %+v", answers)
	}
	// A folder path through a file.
	if code, answers := run(t, p, header(t, Header{Dir: "a", Files: []File{{Name: "x", Size: 1}}})+"x"); code != 1 {
		t.Errorf("folder through a file: %+v", answers)
	}
}

// A name taken while the file uploads is kept.
func TestPutKeepsNameTakenMeanwhile(t *testing.T) {
	p := put(t)
	pr, pw := io.Pipe()
	var out bytes.Buffer
	done := make(chan int)
	go func() { done <- p.Run(pr, &out) }()
	pw.Write([]byte(header(t, Header{Files: []File{{Name: "a", Size: 2}}})))
	pw.Write([]byte("x"))
	os.WriteFile(filepath.Join(p.Home, "a"), []byte("theirs"), 0o644)
	pw.Write([]byte("y"))
	if code := <-done; code != 1 || !strings.Contains(out.String(), `"code":"exists"`) {
		t.Fatalf("code %d: %s", code, out.String())
	}
	if read(t, filepath.Join(p.Home, "a")) != "theirs" {
		t.Error("replaced")
	}
	if l := leftovers(t, p.Home); len(l) > 0 {
		t.Errorf("left %q", l)
	}
}

func TestPutChecksSpace(t *testing.T) {
	p := put(t)
	p.Free = func(string) (int64, error) { return Reserve + 8192, nil }
	if code, answers := run(t, p, header(t, Header{Files: []File{{Name: "a", Size: 4096}, {Name: "b", Size: 1}}})+strings.Repeat("x", 4097)); code != 0 {
		t.Fatalf("fits: %+v", answers)
	}
	code, answers := run(t, p, header(t, Header{Files: []File{{Name: "c", Size: 8193}}}))
	a := last(t, answers)
	if code != 1 || a.Code != "space" || a.Need != 12288 || a.Free != 8192 || a.Ready {
		t.Fatalf("code %d, answers %+v", code, answers)
	}
	if _, err := os.Stat(filepath.Join(p.Home, "c")); err == nil {
		t.Error("wrote c")
	}
	// The size limit counts what the home folder holds already.
	p = put(t)
	os.WriteFile(filepath.Join(p.Home, "big"), bytes.Repeat([]byte("x"), 1<<20), 0o644)
	// Room for the big file, the folder itself and a few blocks.
	p.Limit = 1<<20 + Reserve + 4*4096
	code, answers = run(t, p, header(t, Header{Files: []File{{Name: "d", Size: 32768}}}))
	if a := last(t, answers); code != 1 || a.Code != "space" {
		t.Fatalf("over the limit: code %d, answers %+v", code, answers)
	}
	if code, answers := run(t, p, header(t, Header{Files: []File{{Name: "d", Size: 10}}})+"0123456789"); code != 0 {
		t.Fatalf("within the limit: %+v", answers)
	}
}

func TestPutBadHeaders(t *testing.T) {
	for _, input := range []string{
		"",
		"not json\n",
		`{"files":[]}` + "\n",
		`{"files":[{"name":"a","size":-1}]}` + "\n",
		`{"files":[{"name":"a","size":1}],"mode":"0777"}` + "\n",
		`{"files":[{"name":"a","size":1},{"name":"a","size":1}]}` + "\n",
		`{"files":[{"name":"a","size":1}]}`, // no newline: the line never ends
		strings.Repeat(" ", maxHeader+10) + "\n",
	} {
		p := put(t)
		code, answers := run(t, p, input)
		if a := last(t, answers); code != 1 || a.Ready || (a.Code != "bad" && a.Code != "name") {
			t.Errorf("%.60q: code %d, answers %+v", input, code, answers)
		}
	}
}

// Input that ends early leaves no file, and the files before it in place.
func TestPutShortInput(t *testing.T) {
	p := put(t)
	h := Header{Files: []File{{Name: "a", Size: 2}, {Name: "b", Size: 10}}}
	code, answers := run(t, p, header(t, h)+"ab"+"short")
	a := last(t, answers)
	if code != 1 || a.Code != "stopped" || len(a.Saved) != 1 || a.Saved[0] != "a" {
		t.Fatalf("code %d, answers %+v", code, answers)
	}
	if _, err := os.Stat(filepath.Join(p.Home, "b")); !errors.Is(err, os.ErrNotExist) {
		t.Error("b exists")
	}
	if l := leftovers(t, p.Home); len(l) > 0 {
		t.Errorf("left %q", l)
	}
}

// When no byte comes for Stall, it removes the unfinished file, answers and exits.
func TestPutStall(t *testing.T) {
	p := put(t)
	p.Stall = 200 * time.Millisecond
	exited := make(chan int, 1)
	p.Exit = func(code int) { exited <- code }
	pr, pw := io.Pipe()
	defer pw.Close()
	var out syncBuffer
	go p.Run(pr, &out)
	pw.Write([]byte(header(t, Header{Files: []File{{Name: "a", Size: 100}}})))
	pw.Write([]byte("some"))
	select {
	case code := <-exited:
		if code != 1 {
			t.Errorf("exit %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no exit")
	}
	if !strings.Contains(out.String(), `"code":"stopped"`) {
		t.Errorf("answers: %s", out.String())
	}
	if l := leftovers(t, p.Home); len(l) > 0 {
		t.Errorf("left %q", l)
	}
	if _, err := os.Stat(filepath.Join(p.Home, "a")); err == nil {
		t.Error("a exists")
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// A check answers at once, reads no bytes and writes nothing.
func TestPutCheck(t *testing.T) {
	p := put(t)
	os.WriteFile(filepath.Join(p.Home, "a"), []byte("old"), 0o644)
	code, answers := run(t, p, header(t, Header{Check: true, Dir: "new", Files: []File{{Name: "b", Size: 10}}}))
	if code != 0 || len(answers) != 1 || !answers[0].Done || len(answers[0].Saved) != 0 {
		t.Fatalf("check: code %d, answers %+v", code, answers)
	}
	if _, err := os.Stat(filepath.Join(p.Home, "new")); err == nil {
		t.Error("a check made the folder")
	}
	code, answers = run(t, p, header(t, Header{Check: true, Files: []File{{Name: "a", Size: 1}}}))
	if a := last(t, answers); code != 1 || a.Code != "exists" {
		t.Errorf("check of an existing file: code %d, answers %+v", code, answers)
	}
}
