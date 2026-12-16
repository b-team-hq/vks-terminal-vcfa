// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// starter is toolbox start: the toolbox container's command (PID 1). Everything is in the image
// already, so it only prepares what the pod needs, prints "vks-terminal: ready", which the VKS
// Terminal page waits for, and stays up for kubectl exec. If a step fails, it prints why and
// "vks-terminal: install failed" instead, so that the page shows the failure rather than a
// terminal that cannot work. The root filesystem may be read-only: the pod mounts writable volumes
// at /var/lib/vks-terminal, /home/toolbox and /tmp.
//
// With idle settings next to the settings (toolbox-idle.env, from the VKS Terminal page), it ends
// the pod once it goes unused: it forgets the user's session, says why, and exits 0, which with the
// pod's restartPolicy OnFailure ends the pod for good (see watch). Without them (VKS Terminal for
// vCenter's pods, whose server deletes them) it stays up until the pod is deleted.
//
// As PID 1 it reaps every process handed to it, such as the dtach shells the page keeps (one per
// user) and the jobs a user leaves running (nohup, &), and exits 0 at once on SIGTERM or SIGINT,
// when the pod is deleted.
type starter struct {
	state     string // the state volume, /var/lib/vks-terminal
	home      string // the user's home, a volume
	tmp       string // /tmp, a volume
	settings  string // a VKS Terminal pod's settings; ca.crt and toolbox-idle.env are next to it
	systemCAs string // the image's public CAs
	auth      string // vks-terminal-auth
	proc      string // the pod's /proc
	self      int    // this process's PID: 1
	hour      time.Duration
	poll      time.Duration // between two looks at the pod
	stdout    io.Writer
	stderr    io.Writer
	stop      <-chan os.Signal // SIGTERM or SIGINT: end now
	children  <-chan os.Signal // SIGCHLD: a process to reap
}

func defaultStarter() *starter {
	settings := os.Getenv("VKS_TERMINAL_ENV")
	if settings == "" {
		settings = "/opt/vks-terminal/vks-terminal.env"
	}
	home := os.Getenv("HOME")
	if home == "" {
		home = "/home/toolbox"
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	children := make(chan os.Signal, 1)
	signal.Notify(children, syscall.SIGCHLD)
	return &starter{
		state:     stateDir,
		home:      home,
		tmp:       "/tmp",
		settings:  settings,
		systemCAs: "/etc/ssl/certs/ca-certificates.crt",
		auth:      "/usr/local/bin/vks-terminal-auth",
		proc:      "/proc",
		self:      os.Getpid(),
		// An hour and the time between two looks, in seconds; only the tests change them.
		hour:     seconds(os.Getenv("VKS_TERMINAL_IDLE_HOUR"), time.Hour),
		poll:     seconds(os.Getenv("VKS_TERMINAL_IDLE_POLL"), time.Minute),
		stdout:   os.Stdout,
		stderr:   os.Stderr,
		stop:     stop,
		children: children,
	}
}

// seconds reads a number of seconds, such as 2 or 0.5; anything else is FALLBACK.
func seconds(s string, fallback time.Duration) time.Duration {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f <= 0 || f > 1e6 {
		return fallback
	}
	return time.Duration(f * float64(time.Second))
}

// start prepares the pod and stays up; it returns only to end the pod, with the exit status.
func (s *starter) start() int {
	// The pod is being deleted: nothing is left to do, whatever step this is in.
	go func() {
		<-s.stop
		os.Exit(0)
	}()
	if err := s.checkVolumes(); err != nil {
		return s.fail(fmt.Sprintf("%s, %s and /tmp must be writable (the pod mounts emptyDir volumes there)", s.state, s.home))
	}
	if err := s.writeCABundle(); err != nil {
		return s.fail(fmt.Sprintf("could not write the CA bundle %s (is ca.crt next to the settings a PEM certificate?)",
			filepath.Join(s.state, "ca-certificates.crt")))
	}
	if err := s.setUpKubectl(); err != nil {
		return s.fail("vks-terminal-auth setup failed (above), so kubectl could not act as you; Recreate toolbox to try again")
	}
	fmt.Fprintln(s.stdout, "vks-terminal: ready")
	return s.stay()
}

// fail says why the start failed, that it failed, and stays up, so that the page can read the log
// and the user can look inside.
func (s *starter) fail(why string) int {
	fmt.Fprintf(s.stderr, "vks-terminal: %s\n", why)
	fmt.Fprintln(s.stdout, "vks-terminal: install failed")
	return s.stay()
}

// checkVolumes checks that the writable volumes are there: the state, the kubeconfig's directory
// and the shells' sockets, whose directory is the user's alone, as vks-terminal-shell makes it.
func (s *starter) checkVolumes() error {
	if err := os.MkdirAll(s.state, 0o777); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(s.home, ".kube"), 0o777); err != nil {
		return err
	}
	// Only a directory made here gets mode 700; one that is there already is kept as it is.
	if err := os.MkdirAll(filepath.Join(s.tmp, "vks-terminal"), 0o700); err != nil {
		return err
	}
	probe := filepath.Join(s.state, ".writable")
	if err := os.WriteFile(probe, nil, 0o666); err != nil {
		return err
	}
	return os.Remove(probe)
}

// writeCABundle writes the CA bundle every Go CLI uses (SSL_CERT_FILE): the image's public CAs,
// plus the toolbox CA (ca.crt next to the settings) when the pod has one, which must be a PEM
// certificate.
func (s *starter) writeCABundle() error {
	bundle, err := os.ReadFile(s.systemCAs)
	if err != nil {
		return err
	}
	ca := filepath.Join(filepath.Dir(s.settings), "ca.crt")
	if fi, err := os.Stat(ca); err == nil && fi.Size() > 0 {
		pem, err := os.ReadFile(ca)
		if err != nil {
			return err
		}
		if !bytes.Contains(pem, []byte("-----BEGIN CERTIFICATE-----")) {
			return errors.New(ca + " is not a PEM certificate")
		}
		bundle = append(bundle, pem...)
	}
	path := filepath.Join(s.state, "ca-certificates.crt")
	if err := os.WriteFile(path+".new", bundle, 0o666); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// setUpKubectl sets up, in a pod made by the VKS Terminal page, which has settings, the kubectl
// contexts that act as the user. vks-terminal-auth reads the settings and says what is wrong with
// them. A pod without settings (VKS Terminal for vCenter's, whose server sets kubectl up) skips
// this.
func (s *starter) setUpKubectl() error {
	if !readable(s.settings) {
		return nil
	}
	cmd := exec.Command(s.auth, "setup")
	cmd.Stdout, cmd.Stderr = s.stdout, s.stderr
	return cmd.Run()
}

func readable(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	f.Close()
	return true
}

// stay stays up as PID 1, reaping the processes handed to it, until the pod is deleted. With idle
// settings it ends the pod once it goes unused (watch).
func (s *starter) stay() int {
	idle, busy, bad := readIdleSettings(filepath.Join(filepath.Dir(s.settings), "toolbox-idle.env"))
	if bad != "" {
		fmt.Fprintln(s.stderr, bad)
	}
	var looks <-chan time.Time
	path := filepath.Join(s.state, idleFile)
	if idle > 0 || busy > 0 {
		ticker := time.NewTicker(s.poll)
		defer ticker.Stop()
		looks = ticker.C
		_ = os.WriteFile(path, formatIdle(idle, busy), 0o666) // only the login shell's note
	} else {
		_ = os.Remove(path) // from before a restart, with other settings
	}
	w := watch{idle: idle, busy: busy, hour: s.hour, lastActivity: time.Now(), lastAttached: time.Now()}
	for {
		select {
		case <-s.children:
			reap()
		case now := <-looks:
			reap()
			processes, err := readProcesses(s.proc)
			if err != nil {
				continue
			}
			u := look(processes, s.self)
			if why := w.see(u, now); why != "" {
				return s.endUnused(why, u.shells)
			}
		}
	}
}

// watch ends the pod when it has been unused for IDLE hours, or for BUSY hours since anyone was
// last connected, whichever comes first (0: never). A connection resets both clocks; work resets
// only the idle one, so a forgotten k9s or watch ends BUSY hours after the user left, and a long
// job has that long to finish.
type watch struct {
	idle, busy   int
	hour         time.Duration
	lastActivity time.Time
	lastAttached time.Time
}

// see takes in one look at the pod, at NOW, and says why the pod ends, if it does.
func (w *watch) see(u use, now time.Time) string {
	if u.attached {
		w.lastAttached = now
	}
	if u.attached || u.busy {
		w.lastActivity = now
	}
	if w.idle > 0 && now.Sub(w.lastActivity) >= time.Duration(w.idle)*w.hour {
		return fmt.Sprintf("after %d idle hours", w.idle)
	}
	if w.busy > 0 && now.Sub(w.lastAttached) >= time.Duration(w.busy)*w.hour {
		return fmt.Sprintf("%d hours after anyone was last connected", w.busy)
	}
	return ""
}

// endUnused forgets the user's session, hangs up the shells and ends the pod (exit 0).
func (s *starter) endUnused(when string, shells []int) int {
	fmt.Fprintf(s.stdout, "vks-terminal: ended %s\n", when)
	if readable(s.settings) {
		if err := exec.Command(s.auth, "forget").Run(); err != nil {
			fmt.Fprintln(s.stderr, "vks-terminal: could not forget the session; the pod's memory goes with it")
		}
	}
	for _, pid := range shells {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	return 0
}

// reap reaps every process that has ended among PID 1's children: its own, and those handed to
// it. It runs only where no exec.Cmd waits, so it takes no one else's.
func reap() {
	for {
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &status, syscall.WNOHANG, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil || pid <= 0 {
			return
		}
	}
}
