package summarywriter_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	sw "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
)

// tailModel cites the first and the last line it was given, or only up to the line stop says; a merge keeps every note.
type tailModel struct {
	stop    func(part int, lines []string) string // the line the nth part call stops at ("": it reads to the end)
	fail    func(call int, merge bool) error
	took    func(ctx context.Context, call int)
	users   []string       // every question asked, in order
	paid    map[string]int // and how often each was answered or refused
	parts   int
	systems []string
}

func (m *tailModel) CompleteJSON(ctx context.Context, _, system, user string, maxTokens int) ([]byte, error) {
	m.users, m.systems = append(m.users, user), append(m.systems, system)
	merge := maxTokens == 8000
	if !merge {
		m.parts++
	}
	if m.took != nil {
		m.took(ctx, len(m.users))
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w: %w", sw.ErrModelTimeout, err)
	}
	if m.paid == nil {
		m.paid = map[string]int{}
	}
	if m.fail != nil {
		if err := m.fail(len(m.users), merge); err != nil {
			if err == sw.ErrModelRefused {
				m.paid[user]++
			}
			return nil, err
		}
	}
	m.paid[user]++
	var lines []string
	for _, at := range citedLine.FindAllStringSubmatch(user, -1) {
		lines = append(lines, at[1])
	}
	cites := lines
	if !merge {
		last := lines[len(lines)-1]
		if m.stop != nil {
			if at := m.stop(m.parts, lines); at != "" {
				last = at
			}
		}
		cites = []string{lines[0], last}
	}
	var points []string
	for _, line := range slices.Compact(cites) {
		points = append(points, fmt.Sprintf(`{"text":"Said at line %[1]s","line":%[1]s}`, line))
	}
	return []byte(`{"title":"Plan","points":[` + strings.Join(points, ",") + `]}`), nil
}

// paidTwice is how many answers were paid for again.
func (m *tailModel) paidTwice() (n int) {
	for _, times := range m.paid {
		n += times - 1
	}
	return n
}

func stopAt(part int, line string) func(int, []string) string {
	return func(n int, _ []string) string {
		if n == part {
			return line
		}
		return ""
	}
}

func latestPoint(t *testing.T, st *fakeStore) (at float64) {
	t.Helper()
	var doc struct {
		Points []struct {
			At float64 `json:"at"`
		} `json:"points"`
	}
	if err := json.Unmarshal(st.partBytes(testRecID, "minutes"), &doc); err != nil {
		t.Fatalf("no minutes: %v", err)
	}
	for _, p := range doc.Points {
		at = max(at, p.At)
	}
	return at
}

// A meeting read in one call whose answer stops well before its end has the rest asked for as part 2 of 2, and both are
// merged. A rest that cannot be used leaves the first answer as the minutes. A rest or a merge that cannot be had now
// leaves them to a later round, which pays for nothing again.
func TestAnAnswerThatStopsEarlyIsAskedForItsRest(t *testing.T) {
	for name, tc := range map[string]struct {
		rest, merge error
		calls       int
		wrote       bool
		end         float64 // when the last thing in the minutes was said
		later       int     // calls of the round after
		timeouts    any
	}{
		"merged":            {calls: 3, wrote: true, end: 1190},
		"rest refused":      {rest: sw.ErrModelRefused, calls: 2, wrote: true, end: 390},
		"rest no JSON":      {rest: sw.ErrModelNoObject, calls: 2, wrote: true, end: 390},
		"rest unreachable":  {rest: sw.ErrModelFailed, calls: 2, later: 2, end: 1190},
		"model paused":      {rest: sw.ErrModelPaused, calls: 2, later: 2, end: 1190},
		"rest out of time":  {rest: sw.ErrModelTimeout, calls: 2, later: 2, end: 1190, timeouts: 1.0},
		"merge unreachable": {merge: sw.ErrModelFailed, calls: 3, later: 1, end: 1190},
	} {
		t.Run(name, func(t *testing.T) {
			st, now, away := newFakeStore(), fixedNow, true
			model := &tailModel{stop: stopAt(1, "40")}
			model.fail = func(call int, merge bool) error {
				switch {
				case !away || call == 1:
					return nil
				case merge:
					return tc.merge
				}
				return tc.rest
			}
			svc := newTestService(t, st, model, nil, sw.WithClock(func() time.Time { return now }))
			seedLines(t, st, 120, 40) // 20 minutes, one call
			n, err := svc.WriteMinutes(t.Context(), 1)
			if err != nil || (n == 1) != tc.wrote {
				t.Fatalf("WriteMinutes = %d, %v; want written %t", n, err, tc.wrote)
			}
			if len(model.users) != tc.calls {
				t.Fatalf("%d calls, want %d", len(model.users), tc.calls)
			}
			if rest := model.users[1]; !strings.Contains(rest, "This is part 2 of 2.") || citedLine.FindStringSubmatch(rest)[1] != "41" {
				t.Fatalf("asked for the rest with:\n%.300s", rest)
			}
			if !tc.wrote {
				if meta := st.meta(testRecID); meta["minutes_state"] == "failed" || meta["minutes_fails"] != nil || meta["minutes_timeouts"] != tc.timeouts {
					t.Fatalf("while it waits: %v, %v unusable, %v timeouts", meta["minutes_state"], meta["minutes_fails"], meta["minutes_timeouts"])
				}
				away, now = false, now.Add(3*time.Minute)
				if n, err := svc.WriteMinutes(t.Context(), 1); err != nil || n != 1 {
					t.Fatalf("the round after: %d, %v", n, err)
				}
				if got := len(model.users) - tc.calls; got != tc.later {
					t.Fatalf("the round after made %d calls, want %d", got, tc.later)
				}
			}
			if at := latestPoint(t, st); at != tc.end {
				t.Fatalf("the minutes end at %v s, want %v", at, tc.end)
			}
			if model.paidTwice() != 0 {
				t.Fatalf("%d answers paid for twice", model.paidTwice())
			}
			// Written minutes are not asked for again, by this process or the next one.
			before := len(model.users)
			for _, s := range []*sw.Service{svc, newTestService(t, st, model, nil)} {
				if n, err := s.WriteMinutes(t.Context(), 1); err != nil || n != 0 || len(model.users) != before {
					t.Fatalf("written minutes: %d more, %v, %d calls", n, err, len(model.users)-before)
				}
			}
		})
	}
}

// A long meeting's part that stops early is asked again for its rest as the same part.
func TestAPartThatStopsEarlyIsAskedForItsRest(t *testing.T) {
	st, model := newFakeStore(), &tailModel{stop: stopAt(2, "150")}
	svc := newTestService(t, st, model, nil)
	seedLines(t, st, 300, 80) // three parts: lines 1 to 125, to 250 and to 300
	if n, err := svc.WriteMinutes(t.Context(), 1); err != nil || n != 1 {
		t.Fatalf("WriteMinutes = %d, %v", n, err)
	}
	if model.parts != 4 {
		t.Fatalf("%d part calls, want 4", model.parts)
	}
	if rest := model.users[2]; !strings.Contains(rest, "This is part 2 of 3.") || citedLine.FindStringSubmatch(rest)[1] != "151" {
		t.Fatalf("asked for the rest with:\n%.300s", rest)
	}
}

// A rest whose answer cannot be used was paid for too: it is not asked for again when a later part has to wait.
func TestARestThatCannotBeUsedIsPaidForOnce(t *testing.T) {
	st, now := newFakeStore(), fixedNow
	model := &tailModel{stop: stopAt(1, "20")}
	model.fail = func(call int, _ bool) error {
		return map[int]error{2: sw.ErrModelRefused, 3: sw.ErrModelFailed}[call] // the first part's rest, then the second part
	}
	svc := newTestService(t, st, model, nil, sw.WithClock(func() time.Time { return now }))
	seedLines(t, st, 300, 80)
	if n, err := svc.WriteMinutes(t.Context(), 1); err != nil || n != 0 || len(model.users) != 3 {
		t.Fatalf("WriteMinutes = %d, %v after %d calls; want none written after 3", n, err, len(model.users))
	}
	now = now.Add(3 * time.Minute)
	if n, err := svc.WriteMinutes(t.Context(), 1); err != nil || n != 1 {
		t.Fatalf("the round after: %d, %v", n, err)
	}
	if model.paidTwice() != 0 || len(model.users) != 6 { // the second and third part, and the merge
		t.Fatalf("%d calls, %d paid for twice; want 6 and none", len(model.users), model.paidTwice())
	}
}

// Asking for rests stops at the split limit: a model that always stops at once is asked three times for a meeting of one
// call, four times for a part of a long one.
func TestAskingForRestsStopsAtTheSplitLimit(t *testing.T) {
	for name, tc := range map[string]struct{ lines, size, parts int }{
		"one call": {250, 40, 3},
		"parts":    {300, 80, 4 + 4 + 1}, // the last part is shorter than ten minutes
	} {
		st, model := newFakeStore(), &tailModel{stop: func(_ int, lines []string) string { return lines[0] }}
		svc := newTestService(t, st, model, nil)
		seedLines(t, st, tc.lines, tc.size)
		if n, err := svc.WriteMinutes(t.Context(), 1); err != nil || n != 1 || model.parts != tc.parts {
			t.Errorf("%s: %d written, %v, %d part calls; want %d", name, n, err, model.parts, tc.parts)
		}
	}
}

// The rest is asked for within the time all the calls of one recording share.
func TestTheRestSharesTheOverallLimit(t *testing.T) {
	st, now, slow := newFakeStore(), fixedNow, true
	model := &tailModel{stop: stopAt(1, "40")}
	model.took = func(ctx context.Context, call int) {
		if slow && call == 2 {
			<-ctx.Done()
		}
	}
	svc := newTestService(t, st, model, nil, sw.WithClock(func() time.Time { return now }), sw.WithMinutesLimit(150*time.Millisecond))
	seedLines(t, st, 120, 40)
	if n, err := svc.WriteMinutes(t.Context(), 1); err != nil || n != 0 || st.meta(testRecID)["minutes_timeouts"] != 1.0 {
		t.Fatalf("after the limit: %d, %v, %v timeouts", n, err, st.meta(testRecID)["minutes_timeouts"])
	}
	slow, now = false, now.Add(3*time.Minute)
	if n, err := svc.WriteMinutes(t.Context(), 1); err != nil || n != 1 || model.paidTwice() != 0 || latestPoint(t, st) != 1190 {
		t.Fatalf("the round after: %d, %v, %d paid for twice", n, err, model.paidTwice())
	}
}
