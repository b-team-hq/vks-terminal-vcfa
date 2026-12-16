// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// stateDir is the toolbox's state, a writable volume in the pod; idleFile, in it, says when the
// toolbox ends by itself: "IDLE BUSY", in hours, which toolbox start writes and toolbox info
// --brief reads. There is no such file when the toolbox never ends by itself.
const (
	stateDir = "/var/lib/vks-terminal"
	idleFile = "idle"
)

func formatIdle(idle, busy int) []byte { return fmt.Appendf(nil, "%d %d\n", idle, busy) }

// parseIdle reads what formatIdle wrote.
func parseIdle(data []byte) (idle, busy int, ok bool) {
	fields := strings.Fields(string(data))
	if len(fields) != 2 {
		return 0, 0, false
	}
	idle, err1 := strconv.Atoi(fields[0])
	busy, err2 := strconv.Atoi(fields[1])
	if err1 != nil || err2 != nil || idle < 0 || busy < 0 {
		return 0, 0, false
	}
	return idle, busy, true
}

// hoursValue is an idle setting's value: digits only, at most four.
var hoursValue = regexp.MustCompile(`^[0-9]{1,4}$`)

// readIdleSettings reads the idle settings, toolbox-idle.env: IDLE_HOURS and BUSY_HOURS, whole
// numbers of hours (0, missing or no file: never). Each line must be KEY='digits'; the file is
// read, never run. A file that is not like that turns both off and says why (bad is not empty): a
// pod is better kept than ended by a setting nobody meant.
func readIdleSettings(path string) (idle, busy int, bad string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, ""
	}
	values := map[string]string{"IDLE_HOURS": "0", "BUSY_HOURS": "0"}
	other := false
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		key, value, _ := strings.Cut(line, "=")
		if _, known := values[key]; !known || len(value) < 2 || value[0] != '\'' || value[len(value)-1] != '\'' {
			other = true
			continue
		}
		values[key] = value[1 : len(value)-1]
	}
	if other || !hoursValue.MatchString(values["IDLE_HOURS"]) || !hoursValue.MatchString(values["BUSY_HOURS"]) {
		return 0, 0, fmt.Sprintf("vks-terminal: %s is not two whole numbers of hours; the toolbox never ends by itself", path)
	}
	idle, _ = strconv.Atoi(values["IDLE_HOURS"])
	busy, _ = strconv.Atoi(values["BUSY_HOURS"])
	return idle, busy, ""
}

// process is what the toolbox knows of one of the pod's processes, from /proc/PID/stat.
type process struct {
	ppid   int
	comm   string
	zombie bool
}

// readProcesses lists the processes under PROC, the pod's /proc, by PID. A process that ends
// meanwhile is left out.
func readProcesses(proc string) (map[int]process, error) {
	entries, err := os.ReadDir(proc)
	if err != nil {
		return nil, err
	}
	processes := map[int]process{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join(proc, entry.Name(), "stat"))
		if err != nil {
			continue
		}
		if p, ok := parseStat(string(stat)); ok {
			processes[pid] = p
		}
	}
	return processes, nil
}

// parseStat reads /proc/PID/stat: "PID (COMM) STATE PPID ...", where COMM may hold spaces and
// parentheses, so it ends at the last ")".
func parseStat(stat string) (process, bool) {
	open, end := strings.IndexByte(stat, '('), strings.LastIndexByte(stat, ')')
	if open < 0 || end < open {
		return process{}, false
	}
	rest := strings.Fields(stat[end+1:])
	if len(rest) < 2 {
		return process{}, false
	}
	ppid, err := strconv.Atoi(rest[1])
	if err != nil {
		return process{}, false
	}
	return process{ppid: ppid, comm: stat[open+1 : end], zombie: rest[0] == "Z"}, true
}

// use is what one look at the pod's processes found.
type use struct {
	attached bool  // someone is connected
	busy     bool  // something runs on its own
	shells   []int // the dtach shells' own processes, which the end hangs up
}

// look sorts the pod's processes, other than SELF (PID 1):
//   - a process whose parent is 0 is a connection into the pod (kubectl exec, which is how the
//     page's terminal, its token commands and a user's own kubectl exec arrive): someone is
//     connected;
//   - each dtach shell's own process (a child of PID 1 named dtach) and that dtach's shell are
//     what an unused toolbox has;
//   - anything else runs on its own, under a shell or handed to PID 1 (nohup, &): the toolbox is at
//     work, though nobody is connected.
//
// A process that has ended but is not yet reaped counts for nothing.
func look(processes map[int]process, self int) use {
	var u use
	for pid, p := range processes {
		if pid == self || p.zombie {
			continue
		}
		if p.ppid == 0 {
			u.attached = true
			continue
		}
		// The process's ancestor just below PID 1 (or a connection), and how far below it it is.
		top, depth := pid, 0
		for {
			parent, ok := processes[top]
			if !ok || parent.ppid == self || parent.ppid == 0 {
				break
			}
			top, depth = parent.ppid, depth+1
		}
		if processes[top].ppid != self {
			continue // part of a connection, or gone meanwhile
		}
		if processes[top].comm == "dtach" && depth <= 1 {
			if depth == 0 {
				u.shells = append(u.shells, pid)
			}
			continue
		}
		u.busy = true
	}
	return u
}
