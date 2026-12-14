package state

import (
	"os/exec"
	"testing"
	"time"

	"github.com/b-team-hq/vks-terminal-vcfa/auth/internal/kubectl"
)

// TestForgetWaitsForSave: Forget and SaveCredential take turns on the lock, which another process
// may hold (A01).
func TestForgetWaitsForSave(t *testing.T) {
	d := Dir(t.TempDir())
	if err := d.SaveToken("tok"); err != nil {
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
	d.SaveToken("tok")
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
