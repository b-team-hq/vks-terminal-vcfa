package state

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/kubectl"
)

// TestForgetWaitsForSave: Forget and SaveCredential take turns on the lock, which another process
// may hold (A01).
func TestForgetWaitsForSave(t *testing.T) {
	d := Dir(t.TempDir())
	if err := d.SaveToken("tok", ""); err != nil {
		t.Fatal(err)
	}
	c := kubectl.NewExecCredential(kubectl.ClientCredential{ExpirationTimestamp: "2026-12-10T12:10:00Z"})
	unlock, err := d.lock() // a save under way
	if err != nil {
		t.Fatal(err)
	}
	forgot := make(chan error, 1)
	go func() { forgot <- d.Forget() }()
	select {
	case <-forgot:
		t.Fatal("forget did not wait for the lock")
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	if err := <-forgot; err != nil {
		t.Fatal(err)
	}
	if err := d.SaveCredential("tok", c); err != ErrSessionEnded {
		t.Errorf("save after forget: %v", err)
	}
	if d.ReadCredential("tok") != nil {
		t.Error("a credential was kept after forget")
	}

	// Held by another process (flock(1), where there is one).
	flock, err := exec.LookPath("flock")
	if err != nil {
		t.Skip("no flock")
	}
	d.SaveToken("tok", "")
	held := exec.Command(flock, d.lockFile(), "sleep", "0.3")
	if err := held.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	if err := d.Forget(); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited < 100*time.Millisecond {
		t.Errorf("forget waited %s for another process's lock", waited)
	}
	held.Wait()
}

// TestRelease: a terminal whose shell ended removes the session it gave, and no one else's (A10).
func TestRelease(t *testing.T) {
	for _, c := range []struct {
		name  string
		saved []string // the attachments that gave a token, in order
		from  string
		kept  bool
	}{
		{"its own", []string{"a.1"}, "a.1", false},
		{"its own, from an earlier connection", []string{"a.1"}, "a.10", false},
		{"nothing saved", nil, "a.1", false},
		{"another tab since", []string{"a.1", "b.1"}, "a.1", true},
		{"a later connection of the same tab", []string{"a.9", "a.10"}, "a.9", true},
		{"a token without an attachment since", []string{"a.1", ""}, "a.1", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := Dir(t.TempDir())
			for _, a := range c.saved {
				// Both tabs have the same portal session, so the token cannot tell them apart.
				if err := d.SaveToken("tok", a); err != nil {
					t.Fatal(err)
				}
			}
			if kept, err := d.Release(c.from, ""); kept != c.kept || err != nil {
				t.Fatalf("release: kept %v, %v", kept, err)
			}
			if _, err := d.ReadToken(); (err == nil) != c.kept {
				t.Errorf("token after release: %v", err)
			}
		})
	}
	d := Dir(t.TempDir())
	d.SaveToken("tok", "a.1")
	for _, bad := range []string{"", "a", "a.", ".1", "a.-1", "a.b"} {
		if _, err := d.Release(bad, ""); err == nil {
			t.Errorf("released for attachment %q", bad)
		}
	}
	if _, err := d.ReadToken(); err != nil {
		t.Error(err)
	}
	// Forget, which the user asked for, does not ask whose it is.
	if err := d.Forget(); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ReadToken(); err == nil {
		t.Error("forget left the token")
	}
}

// TestReleaseRace: however a release and another tab's token fall together, the other tab's stays.
func TestReleaseRace(t *testing.T) {
	for range 200 {
		d := Dir(t.TempDir())
		if err := d.SaveToken("tok", "a.1"); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 2)
		go func() { _, err := d.Release("a.1", ""); done <- err }()
		go func() { done <- d.SaveToken("tok", "b.1") }()
		for range 2 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		if _, err := d.ReadToken(); err != nil {
			t.Fatal("the other tab's token was removed:", err)
		}
	}
}

// TestReleaseRunningShell: while the shell runs, only the connection to it ended, as when another
// tab took it over and its token has not come yet.
func TestReleaseRunningShell(t *testing.T) {
	d := Dir(t.TempDir())
	if err := d.SaveToken("tok", "a.1"); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "shell")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	if kept, err := d.Release("a.1", socket); !kept || err != nil {
		t.Errorf("release while the shell runs: kept %v, %v", kept, err)
	}
	if _, err := d.ReadToken(); err != nil {
		t.Error(err)
	}
	// A socket left behind, with no shell.
	l.Close()
	if _, err := os.Stat(socket); err != nil {
		t.Fatal(err)
	}
	if kept, err := d.Release("a.1", socket); kept || err != nil {
		t.Errorf("release with a socket left behind: kept %v, %v", kept, err)
	}
	if _, err := d.ReadToken(); err == nil {
		t.Error("the token was kept")
	}
}
