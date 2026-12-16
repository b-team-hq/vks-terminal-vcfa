// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

// A wait is limited by time, and not only by its tries: a vCenter or a Supervisor that is slow to
// answer does not stretch it. The time here is each test's own, and passes only as the test says:
// with a wait, and with an answer that takes some.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// clock is a test's time.
type clock struct{ at time.Time }

func (c *clock) now() time.Time       { return c.at }
func (c *clock) pass(d time.Duration) { c.at = c.at.Add(d) }

// timed is a tool that says nothing, and whose time is the clock's: a wait takes its time at once.
func timed(c *clock) *tool {
	t := quiet()
	t.wait, t.now = c.pass, c.now
	return t
}

func TestPoll(t *testing.T) {
	ctx := context.Background()
	c := &clock{}
	tl := timed(c)
	n := 0
	if ok, err := tl.poll(ctx, 7, time.Hour, func() (bool, error) { n++; return false, nil }); ok || err != nil || n != 7 {
		t.Errorf("a check that never says yes ran %d times (%t, %v), want 7", n, ok, err)
	}
	n = 0
	if ok, err := tl.poll(ctx, 7, time.Hour, func() (bool, error) { n++; return n == 3, nil }); !ok || err != nil || n != 3 {
		t.Errorf("a check that says yes the third time ran %d times (%t, %v)", n, ok, err)
	}
	n = 0
	failed := errors.New("failed")
	if ok, err := tl.poll(ctx, 7, time.Hour, func() (bool, error) { n++; return false, failed }); ok || err != failed || n != 1 {
		t.Errorf("a check that fails ran %d times (%t, %v)", n, ok, err)
	}
	// 90 tries 10 seconds apart are 15 minutes: checks that take a minute each do not run 90 times.
	n = 0
	began := c.at
	if ok, err := tl.poll(ctx, 90, 10*time.Second, func() (bool, error) { n++; c.pass(time.Minute); return false, nil }); ok || err != nil || n > 15 || c.at.Sub(began) > 17*time.Minute {
		t.Errorf("slow checks ran %d times, for %s (%t, %v): the time they took did not count", n, c.at.Sub(began), ok, err)
	}
	stopped, stop := context.WithCancel(ctx)
	stop()
	n = 0
	if ok, err := tl.poll(stopped, 7, time.Hour, func() (bool, error) { n++; return false, nil }); ok || err != nil || n != 1 {
		t.Errorf("a run that was stopped checked %d times (%t, %v)", n, ok, err)
	}

	again := tl.limit(3, time.Hour)
	for n = 0; again.again(); n++ {
	}
	if n != 3 || again.n != 3 {
		t.Errorf("3 tries were %d", n)
	}
	again = tl.limit(60, 10*time.Second)
	for n = 0; again.again(); n++ {
		c.pass(time.Minute)
	}
	if n > 10 {
		t.Errorf("slow tries were %d: the time they took did not count", n)
	}
	// The machine's time, where a test gives none.
	if now := (&tool{}).clock(); time.Since(now) > time.Minute || time.Since(now) < 0 {
		t.Errorf("the time without a test's clock is %s", now)
	}
}

// What an install and a remove wait for, with a vCenter and a Supervisor that take half a minute
// over every answer: each wait ends by its time. With answers that take no time, it ends by its
// tries.
func TestWaitsEndByTime(t *testing.T) {
	ctx := context.Background()
	for _, slow := range []bool{false, true} {
		c := &clock{}
		calls := 0
		answer := func(code int, body string) replies {
			return func(*http.Request) (int, string) {
				calls++
				if slow {
					c.pass(30 * time.Second)
				}
				return code, body
			}
		}
		// within holds what a wait took against its limit: its calls if nothing was slow, and its
		// time, with one answer and one pause to spare, if every answer was.
		within := func(what string, began time.Time, limit time.Duration, fast int) {
			t.Helper()
			took := c.at.Sub(began)
			switch {
			case !slow && calls != fast:
				t.Errorf("%s: %d calls, want %d", what, calls, fast)
			case slow && (took > limit+time.Minute || calls >= fast):
				t.Errorf("%s, every answer taking 30 s: it took %s and %d calls, for a limit of %s", what, took, calls, limit)
			}
			calls = 0
		}

		// An install that vCenter refuses with a reason that passes with time.
		for refusal, limit := range map[string]struct {
			time time.Duration
			fast int
		}{
			"Unable to complete signature verification":           {3 * time.Minute, signatureTries + 1},
			"The namespace (svc-x) is in terminating status.":     {10 * time.Minute, terminatingTries + 1},
			"The service account is not ready. Please try later.": {5 * time.Minute, notReadyTries + 1},
		} {
			a := &addon{tool: timed(c), o: &addonOptions{mode: "every-cluster", vcenter: "vc.invalid"}, session: "s",
				vc: answering(answer(400, `{"messages":[{"default_message":"`+refusal+`"}]}`))}
			began := c.at
			if rc := a.place(ctx, "vCenter refused the install", http.MethodPost, "/supervisors/s1/supervisor-services", []byte(`{}`), "service"); rc == 0 {
				t.Errorf("%s: an install that vCenter went on refusing ended well", refusal)
			}
			within("an install that vCenter refuses ("+refusal+")", began, limit.time, limit.fast)
		}

		// The check an install ends with, of a Supervisor that can be read and never has the add-on's
		// registration: ten minutes. A look at everything is many calls, and one that has begun is
		// finished, so the time to spare is one look's.
		a := &addon{tool: timed(c), o: &addonOptions{mode: "per-namespace", vcenter: "vc.invalid", enables: []string{"team"}}, session: "s", sv: "sup.invalid", token: "t"}
		a.vc = answering(func(r *http.Request) (int, string) {
			if strings.HasSuffix(r.URL.Path, "/namespace-management/supervisor-services") {
				return answer(200, `[]`)(r)
			}
			return answer(200, `{"supervisor_services":[]}`)(r)
		})
		a.svc = answering(func(r *http.Request) (int, string) {
			if group, isGroup := strings.CutPrefix(r.URL.Path, "/apis/"); isGroup && !strings.Contains(group, "/") {
				return answer(200, `{"kind":"APIGroup","preferredVersion":{"groupVersion":"`+group+`/v1"}}`)(r)
			}
			return answer(200, `{"kind":"List","items":[]}`)(r)
		})
		began := c.at
		says(t, a.checkInstall(ctx, supervisor{"s1", "East"}, "", ""), "installed, but what is there differs from what an install makes")
		look := calls / 61 // a look's calls, if nothing was slow
		switch took := c.at.Sub(began); {
		case !slow && (calls%61 != 0 || look < 10):
			t.Errorf("the check an install ends with: %d calls, want 61 looks", calls)
		case slow && (took > 10*time.Minute+30*30*time.Second || calls >= 61*10):
			t.Errorf("the check an install ends with, every answer taking 30 s: it took %s and %d calls, for a limit of 10 minutes", took, calls)
		}
		calls = 0

		// A delete that the Supervisor took, of a thing that stays: five minutes.
		a = &addon{tool: timed(c), o: &addonOptions{mode: "remove"}, sv: "sup.invalid", token: "t"}
		a.svc = answering(func(r *http.Request) (int, string) {
			if r.Method == http.MethodDelete {
				return answer(200, `{}`)(r)
			}
			return answer(200, `{"metadata":{"name":"stays","uid":"u-stays","deletionTimestamp":"now"}}`)(r)
		})
		left := map[string]string{}
		began = c.at
		a.deleteThings(ctx, []thing{{kind: "Pod", namespace: "team", name: "stays", uid: "u-stays", path: "/api/v1/namespaces/team/pods/stays"}}, left)
		if left["/api/v1/namespaces/team/pods/stays"] != "still being deleted" {
			t.Errorf("a thing that stays is left for %q", left)
		}
		within("a delete of a thing that stays", began, 5*time.Minute, 61)

		// The service's vSphere Namespace after an uninstall: a minute for its deletion to start,
		// and ten for it to end.
		a.svc = answering(answer(200, `{"metadata":{"name":"svc-x"},"status":{"phase":"Active"}}`))
		began = c.at
		if state, _ := a.namespaceAfterUninstall(ctx, "svc-x", true); state != namespaceThere {
			t.Errorf("a vSphere Namespace that stays is %v", state)
		}
		within("a vSphere Namespace that is not deleted", began, time.Minute, namespaceStartTries+1)
		a.svc = answering(answer(200, `{"metadata":{"name":"svc-x"},"status":{"phase":"Terminating"}}`))
		began = c.at
		if state, _ := a.namespaceAfterUninstall(ctx, "svc-x", true); state != namespaceGoing {
			t.Errorf("a vSphere Namespace that is being deleted for good is %v", state)
		}
		within("a vSphere Namespace that is being deleted for good", began, 10*time.Minute, namespaceEndTries+1)
	}
}
