// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// attempts is how many times replace reads the old kubeconfig before it gives up on one that keeps
// changing.
const attempts = 3

// replace renames newFile over oldFile, once newFile has the choices made in oldFile.
//
// It holds kubectl's lock on oldFile meanwhile, and for o.settle after the rename. A kubectl config
// command (use-context, set-context) reads the kubeconfig before it takes that lock, and then writes
// what it read with its change: one that read oldFile and finds the lock taken fails ("file exists")
// rather than put the old contexts back over the new ones. kubectx and kubens take no lock: if
// oldFile changed while it was read, it is read again.
func replace(oldFile, newFile string, stderr io.Writer, o options) error {
	fresh, err := os.ReadFile(newFile)
	if err != nil {
		return err
	}
	unlock, err := lock(oldFile, o.lockWait)
	if err != nil {
		// kubectl died holding it, or holds it for longer than kubectl ever does: kubectl itself
		// cannot change the kubeconfig either, so a check that it did not change is enough.
		fmt.Fprintf(stderr, "vks-terminal-kubeconfig: %v; going on without it\n", err)
		unlock = nil
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	for i := 1; ; i++ {
		before, err := os.Stat(oldFile)
		if err != nil {
			return err
		}
		old, err := readChoices(oldFile, o)
		if err != nil {
			return err
		}
		b, err := apply(old, fresh)
		if err != nil {
			return fmt.Errorf("%s: %w", newFile, err)
		}
		if err := rewrite(newFile, b); err != nil {
			return err
		}
		after, err := os.Stat(oldFile)
		if err != nil {
			return err
		}
		if same(before, after) {
			if err := os.Rename(newFile, oldFile); err != nil {
				return err
			}
			if unlock != nil {
				time.Sleep(o.settle)
			}
			return nil
		}
		if i == attempts {
			return fmt.Errorf("%s changed each time it was read; try again", oldFile)
		}
		time.Sleep(o.pause)
	}
}

// readChoices returns the choices in a kubeconfig. One that kubectl cannot read is read once more
// after a pause, as a tool may have been writing it; if it still cannot, the user broke it, and has
// chosen nothing in it.
func readChoices(file string, o options) (choices, error) {
	var c choices
	for i := 0; ; i++ {
		out, err := o.view(file)
		var exit *exec.ExitError
		switch {
		case errors.As(err, &exit) && exit.Exited():
			if i == 0 {
				time.Sleep(o.pause)
				continue
			}
			return choices{}, nil
		case err != nil:
			return c, fmt.Errorf("kubectl config view: %w", err)
		}
		if err := json.Unmarshal(out, &c); err != nil {
			return c, fmt.Errorf("kubectl config view: %w", err)
		}
		return c, nil
	}
}

// rewrite writes a file that is there, and does not make one that is gone: what started this was
// interrupted, and a later run has cleaned up.
func rewrite(file string, b []byte) error {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	return errors.Join(err, f.Close())
}

// same tells whether a file is the same and unchanged.
func same(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// lockTag starts the lock files this program makes, followed by its process ID: kubectl's are empty.
const lockTag = "vks-terminal-kubeconfig "

// lock takes kubectl's lock on a kubeconfig (client-go makes FILE.lock, and fails if it is there).
// It waits for it at most wait, and removes one that a run of this program left behind.
func lock(file string, wait time.Duration) (unlock func(), err error) {
	name := file + ".lock"
	deadline := time.Now().Add(wait)
	for {
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			_, err = fmt.Fprintf(f, "%s%d\n", lockTag, os.Getpid())
			if err = errors.Join(err, f.Close()); err != nil {
				os.Remove(name)
				return nil, err
			}
			return func() { os.Remove(name) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if leftBehind(name) {
			os.Remove(name)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%s is still there", name)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// leftBehind tells whether a lock file is this program's, from a process that has ended.
func leftBehind(name string) bool {
	b, err := os.ReadFile(name)
	if err != nil || !bytes.HasPrefix(b, []byte(lockTag)) {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b[len(lockTag):])))
	return err == nil && pid > 0 && pid != os.Getpid() && errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}
