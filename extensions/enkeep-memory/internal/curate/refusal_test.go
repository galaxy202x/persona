package curate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

// The hub's refusal, as model.Hub passes it on.
var errDeclined = fmt.Errorf("%w: model.complete: ai: the model declined to answer", model.ErrRefused)

// A refused batch is never split or retried: it is called once and immediately recorded as skipped.
// An unreadable batch still splits in halves down to minRefusedBatch/maxRefusalDepth to recover clean lines.
func TestRefusedBatchIsSplit(t *testing.T) {
	c := &Curator{}
	u := &Unit{Ref: "chats/c1", Meta: kbsrc.Meta{Name: "Synthetic Group"}, Day: "2026-11-03"}
	d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{}}
	for n := 1; n <= 40; n++ {
		d.Shown[n] = true
	}

	// Refusal: strictly 1 call, no halving, immediately skipped.
	run := &store.Run{Counts: map[string]int{}}
	refuseCalls := 0
	err := c.inBatches("daily", u, d, run, func(d triage.Decision, part string) error {
		refuseCalls++
		return errDeclined
	})
	if err != nil {
		t.Fatal(err)
	}
	if refuseCalls != 1 {
		t.Fatalf("refusal calls = %d, want 1 (must not split on refusal)", refuseCalls)
	}
	if len(run.Refusals) != 1 || run.Refusals[0].From != 1 || run.Refusals[0].To != 40 ||
		run.Refusals[0].Outcome != store.RefusalSkipped || run.Refusals[0].Reason != "ai: the model declined to answer" {
		t.Fatalf("refusals = %+v, want single 1-40 skipped refusal", run.Refusals)
	}
	if run.Counts["daily_refused"] != 1 || run.Counts["daily_refused_skipped"] != 1 || run.Counts["daily_refused_lines"] != 40 {
		t.Errorf("counts %v", run.Counts)
	}

	// Unreadable output: still splits in halves and recovers every clean sub-batch.
	run = &store.Run{Counts: map[string]int{}}
	var read []int
	parts := map[string]bool{}
	err = c.inBatches("daily", u, d, run, func(d triage.Decision, part string) error {
		if d.Shown[17] {
			return &model.UnreadableOutputError{Message: "cut off at max_tokens"}
		}
		parts[part] = true
		read = append(read, shownLines(d)...)
		return nil
	})
	if !errors.Is(err, model.ErrUnreadableOutput) || run.Counts["daily_unreadable_pending"] != 1 {
		t.Fatalf("unreadable batch = %v, counts = %v, want one pending leaf", err, run.Counts)
	}
	slices.Sort(read)
	var want []int
	for n := 1; n <= 40; n++ {
		if n < 16 || n > 20 {
			want = append(want, n)
		}
	}
	if !slices.Equal(read, want) {
		t.Fatalf("read %v, want every line but 16–20", read)
	}
	for _, p := range []string{"1-10", "11-15", "21-40"} {
		if !parts[p] {
			t.Errorf("no batch %s (got %v)", p, parts)
		}
	}
	var got []string
	for _, r := range run.Refusals {
		got = append(got, fmt.Sprintf("%d-%d %s", r.From, r.To, r.Outcome))
	}
	if w := []string{"1-40 split", "1-20 split", "11-20 split"}; !slices.Equal(got, w) {
		t.Fatalf("unreadable splits %v, want %v", got, w)
	}
	if run.Counts["daily_refused"] != 0 || run.Counts["daily_refused_skipped"] != 0 {
		t.Errorf("unreadable splits polluted refusal counts: %v", run.Counts)
	}

	// Any other error is the caller's: not split, not skipped.
	run = &store.Run{Counts: map[string]int{}}
	calls := 0
	err = c.inBatches("daily", u, d, run, func(triage.Decision, string) error { calls++; return model.ErrUnavailable })
	if !errors.Is(err, model.ErrUnavailable) || calls != 1 || len(run.Refusals) != 0 {
		t.Fatalf("an unavailable model: %v after %d calls, %d refusals", err, calls, len(run.Refusals))
	}
}

// A refused unit is skipped in one call without splitting, while other normal units on the same day
// are still digested and recorded normally.
func TestDailyRefusalKeepsTheRest(t *testing.T) {
	m := &stub.Model{}
	declinedCalls := 0
	declines := stub.Scripted(func(r model.Request) (string, error) {
		if (r.Step == "daily" || r.Step == "memory") && strings.Contains(r.User, "限流上限") {
			declinedCalls++
			return "", errDeclined
		}
		resp, err := m.Complete(context.Background(), r)
		return resp.Text, err
	})
	c, _ := newCurator(t, declines, "shadow")
	c.Live = &Live{}
	run, err := c.RunDaily(context.Background(), "2026-11-03", false)
	if err != nil {
		t.Fatal(err)
	}
	if declinedCalls != 1 {
		t.Fatalf("declinedCalls = %d, want 1 (must not split or retry refused unit)", declinedCalls)
	}
	var atlas []store.Refusal
	for _, r := range run.Refusals {
		if r.Unit == "chats/lark-grp-atlas" && r.Step == "daily" {
			atlas = append(atlas, r)
		}
	}
	if len(atlas) != 1 || atlas[0].Outcome != store.RefusalSkipped || atlas[0].From != 3 || atlas[0].To != 7 {
		t.Fatalf("Orchard refusals: %+v, want single skipped 3-7", atlas)
	}
	if run.Counts["digested"] == 0 || run.Counts["digest_errors"] != 0 {
		t.Errorf("the other units: %v", run.Counts)
	}
	for _, s := range []string{"## 模型拒答", "chats/lark-grp-atlas", "Orchard 项目群", "3–7（5 行）", "ai: the model declined to answer", "跳过"} {
		if !strings.Contains(run.Report, s) {
			t.Errorf("the report does not say %q:\n%s", s, run.Report)
		}
	}
	// The health page's snapshot has them.
	if s := c.Live.Snapshot(); s == nil || s.Daily == nil || s.Daily.Period != "2026-11-03" || len(s.Daily.Refusals) != len(run.Refusals) || s.Daily.Skipped != 5 {
		t.Fatalf("snapshot: %+v", s)
	}
	// Again: the already-digested units are unchanged.
	calls := m.Calls["daily"]
	again, err := c.RunDaily(context.Background(), "2026-11-03", false)
	if err != nil {
		t.Fatal(err)
	}
	if m.Calls["daily"] != calls || again.Counts["digest_unchanged"] == 0 {
		t.Errorf("parts digested again: %d → %d calls, %v", calls, m.Calls["daily"], again.Counts)
	}
	// Forgetting the source takes its refusals and their report lines with it.
	if _, err := c.Forget("lark"); err != nil {
		t.Fatal(err)
	}
	for _, r := range c.St.S.Runs {
		if slices.ContainsFunc(r.Refusals, func(x store.Refusal) bool { return strings.HasPrefix(x.Unit, "chats/lark-") }) ||
			strings.Contains(r.Report, "chats/lark-grp-atlas") {
			t.Fatalf("a forgotten source's refusal is still there: %+v\n%s", r.Refusals, r.Report)
		}
	}
	if s := c.Live.Snapshot(); slices.ContainsFunc(s.Daily.Refusals, func(x store.Refusal) bool { return strings.HasPrefix(x.Unit, "chats/lark-") }) {
		t.Fatalf("the snapshot still has a forgotten source's refusal: %+v", s.Daily.Refusals)
	}
}

// A declined triage call sends the unit to the weekly pass, as when the model is down, and says why.
func TestTriageRefusal(t *testing.T) {
	m := &stub.Model{}
	declines := stub.Scripted(func(r model.Request) (string, error) {
		if r.Step == "triage" {
			return "", errDeclined
		}
		resp, err := m.Complete(context.Background(), r)
		return resp.Text, err
	})
	c, _ := newCurator(t, declines, "shadow")
	run, err := c.RunDaily(context.Background(), "2026-11-03", false)
	if err != nil {
		t.Fatal(err)
	}
	if run.Counts["triage_refused"] == 0 || !slices.ContainsFunc(run.Refusals, func(r store.Refusal) bool {
		return r.Step == "triage" && r.Outcome == store.RefusalWeekly
	}) {
		t.Fatalf("triage refusals: %v %+v", run.Counts, run.Refusals)
	}
}

func TestDailyBatchUpstreamHTTPStatuses(t *testing.T) {
	c := &Curator{}
	u := &Unit{Ref: "chats/c-status", Meta: kbsrc.Meta{Name: "Synthetic Chat"}, Day: "2026-11-03"}
	d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{}}
	for n := 1; n <= 40; n++ {
		d.Shown[n] = true
	}

	// 413 oversized input: splits in halves until chunks fit and recovers all lines.
	run := &store.Run{Counts: map[string]int{}}
	var read []int
	err := c.inBatches("daily", u, d, run, func(pd triage.Decision, part string) error {
		if len(pd.Shown) > 10 {
			return &model.InputError{StatusCode: 413, Message: "HTTP 413: payload too large"}
		}
		read = append(read, shownLines(pd)...)
		return nil
	})
	if err != nil {
		t.Fatalf("413 split recovery error = %v", err)
	}
	slices.Sort(read)
	if len(read) != 40 || run.Counts["daily_refused"] != 0 {
		t.Fatalf("413 recovery: read=%d refused=%d", len(read), run.Counts["daily_refused"])
	}

	// Persistent 413: bounded by maxRefusalDepth (1+2+4+8 = 15 calls), records skipped, never retries infinitely.
	run = &store.Run{Counts: map[string]int{}}
	calls413 := 0
	err = c.inBatches("daily", u, d, run, func(triage.Decision, string) error {
		calls413++
		return &model.InputError{StatusCode: 413, Message: "HTTP 413: payload too large"}
	})
	if err != nil {
		t.Fatalf("persistent 413 returned err = %v, want nil (bounded skip)", err)
	}
	if calls413 != 15 {
		t.Fatalf("persistent 413 calls = %d, want 15 (max depth 3 -> 8 leaves)", calls413)
	}
	if countDailySkipped(run.Refusals) != 8 || run.Counts["daily_refused"] != 0 || countRefusalsOnly(run.Refusals) != 0 {
		t.Fatalf("persistent 413 refusals=%+v counts=%v", run.Refusals, run.Counts)
	}

	// 422 on one bad line: splits and skips only the minimal failing leaf without marking refusal.
	run = &store.Run{Counts: map[string]int{}}
	read = nil
	err = c.inBatches("daily", u, d, run, func(pd triage.Decision, _ string) error {
		if pd.Shown[17] {
			return &model.InputError{StatusCode: 422, Message: "HTTP 422: unprocessable entity"}
		}
		read = append(read, shownLines(pd)...)
		return nil
	})
	if err != nil {
		t.Fatalf("422 partial error = %v", err)
	}
	if len(read) != 35 || countDailySkipped(run.Refusals) != 1 || run.Counts["daily_refused"] != 0 {
		t.Fatalf("422 partial: read=%d skipped=%d refused=%d", len(read), countDailySkipped(run.Refusals), run.Counts["daily_refused"])
	}

	// 429 rate limit: never splits, never records refusal/bad content, surfaces ErrRateLimited + ErrUnavailable.
	run = &store.Run{Counts: map[string]int{}}
	calls429 := 0
	err = c.inBatches("daily", u, d, run, func(triage.Decision, string) error {
		calls429++
		return &model.RateLimitError{StatusCode: 429, Message: "HTTP 429: too many requests"}
	})
	if !errors.Is(err, model.ErrRateLimited) || !errors.Is(err, model.ErrUnavailable) || calls429 != 1 || len(run.Refusals) != 0 {
		t.Fatalf("429: err=%v calls=%d refusals=%d", err, calls429, len(run.Refusals))
	}

	// 502 / legacy error text without HTTP status: never splits, never records refusal.
	for _, rawErr := range []error{
		errors.New("model.complete: ai: HTTP 502: bad gateway"),
		errors.New("model.complete: ai: upstream closed stream"),
	} {
		run = &store.Run{Counts: map[string]int{}}
		calls := 0
		err = c.inBatches("daily", u, d, run, func(triage.Decision, string) error {
			calls++
			return rawErr
		})
		if !errors.Is(err, rawErr) || calls != 1 || len(run.Refusals) != 0 {
			t.Fatalf("transient %v: err=%v calls=%d refusals=%d", rawErr, err, calls, len(run.Refusals))
		}
	}

	// All-400 with 0 prior live successes: aborts instead of terminating normal units as skipped.
	run = &store.Run{Counts: map[string]int{}}
	err = c.inBatches("daily", u, d, run, func(triage.Decision, string) error {
		return &model.InputError{StatusCode: 400, Message: "HTTP 400: bad gateway config"}
	})
	if !errors.Is(err, model.ErrInputRejected) || len(run.Refusals) != 0 {
		t.Fatalf("all-400 guard: err=%v refusals=%+v, want ErrInputRejected and 0 refusals", err, run.Refusals)
	}

	// 400 after a prior unit already succeeded: allowed to isolate and skip the failing unit.
	run = &store.Run{Counts: map[string]int{"digested": 1}}
	err = c.inBatches("daily", u, d, run, func(triage.Decision, string) error {
		return &model.InputError{StatusCode: 400, Message: "HTTP 400: bad payload"}
	})
	if err != nil || countDailySkipped(run.Refusals) != 8 || run.Counts["daily_refused"] != 0 {
		t.Fatalf("400 after prior success: err=%v skipped=%d refused=%d", err, countDailySkipped(run.Refusals), run.Counts["daily_refused"])
	}
}

func TestRunDailyRateLimitAndAll400DoNotTerminateUnits(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"rate_limit_429", &model.RateLimitError{StatusCode: 429, Message: "HTTP 429: too many requests"}},
		{"all_400_bad_request", &model.InputError{StatusCode: 400, Message: "HTTP 400: invalid request"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &stub.Model{}
			calls := 0
			scripted := stub.Scripted(func(r model.Request) (string, error) {
				if r.Step == "daily" {
					calls++
					return "", tc.err
				}
				resp, err := m.Complete(context.Background(), r)
				return resp.Text, err
			})
			c, _ := newCurator(t, scripted, "shadow")
			run, err := c.RunDaily(context.Background(), "2026-11-03", false)
			if !errors.Is(err, ErrModelDown) {
				t.Fatalf("%s: RunDaily err = %v, want ErrModelDown (run=%+v)", tc.name, err, run)
			}
			if c.St.S.ModelPause == nil {
				t.Fatalf("%s: expected ModelPause to be recorded", tc.name)
			}
			if len(c.St.S.Runs) != 0 {
				t.Fatalf("%s: day must not be committed as finished, got %d runs", tc.name, len(c.St.S.Runs))
			}
			if tc.name == "rate_limit_429" && calls != 1 {
				t.Fatalf("rate_limit_429 daily calls = %d, want 1 (must stop immediately without splitting)", calls)
			}
		})
	}
}

func dailyReqChat(user string) string {
	var payload struct {
		Chat string `json:"chat"`
	}
	_ = json.Unmarshal([]byte(user), &payload)
	return payload.Chat
}

// First unit succeeds, then every subsequent unit fails with HTTP 400: at most one all-400 unit is
// skipped before the day pauses, remaining units stay pending, and a follow-up pass completes them.
func TestRunDailyMidRun400PausesAndResumes(t *testing.T) {
	m := &stub.Model{}
	err400 := &model.InputError{StatusCode: 400, Message: "HTTP 400: region restricted"}

	seenOrder := map[string]int{}
	outageActive := true
	pass2Digested := map[string]bool{}
	scripted := stub.Scripted(func(r model.Request) (string, error) {
		if r.Step == "daily" {
			chat := dailyReqChat(r.User)
			idx, ok := seenOrder[chat]
			if !ok {
				idx = len(seenOrder) + 1
				seenOrder[chat] = idx
			}
			if outageActive && idx >= 2 {
				return "", err400
			}
			if !outageActive {
				pass2Digested[chat] = true
			}
		}
		resp, err := m.Complete(context.Background(), r)
		return resp.Text, err
	})

	c, _ := newCurator(t, scripted, "shadow")
	run1, err := c.RunDaily(context.Background(), "2026-11-03", false)
	if !errors.Is(err, ErrModelDown) {
		t.Fatalf("pass 1 RunDaily err = %v, want ErrModelDown (run=%+v)", err, run1)
	}
	if c.St.S.ModelPause == nil {
		t.Fatal("pass 1 expected ModelPause to be recorded")
	}
	if len(c.St.S.Runs) != 0 {
		t.Fatalf("pass 1 must not commit day as finished, got %d runs", len(c.St.S.Runs))
	}
	// Unit 1 succeeded, unit 2 was the single allowed all-400 skip, unit 3 triggered pause; units 4-5 untouched.
	if len(seenOrder) != 3 {
		t.Fatalf("pass 1 touched %d distinct units (%v), want 3 (1 ok, 1 skipped, 1 paused)", len(seenOrder), seenOrder)
	}

	// Upstream recovers: resume must finish the day and read the remaining pending units.
	outageActive = false
	run2, err := c.RunDaily(context.Background(), "2026-11-03", false)
	if err != nil {
		t.Fatalf("pass 2 RunDaily err = %v", err)
	}
	if len(c.St.S.Runs) != 1 || c.St.S.ModelPause != nil {
		t.Fatalf("pass 2 expected finished day and cleared pause, runs=%d pause=%+v", len(c.St.S.Runs), c.St.S.ModelPause)
	}
	if len(seenOrder) != 5 {
		t.Fatalf("pass 2 total units seen = %d, want 5", len(seenOrder))
	}
	if len(pass2Digested) < 3 {
		t.Fatalf("pass 2 live digested chats = %v, expected remaining units to be read on resume", pass2Digested)
	}
	if run2.Counts["digested"] != 5 {
		t.Fatalf("pass 2 digested = %d, want 5", run2.Counts["digested"])
	}
}

// Interleaved single 400s (ok, 400, ok, 400, ok) skip each isolated bad unit and still complete the day.
func TestRunDailyInterleavedSingle400SkipsBothAndFinishes(t *testing.T) {
	m := &stub.Model{}
	err400 := &model.InputError{StatusCode: 400, Message: "HTTP 400: invalid input"}

	seenOrder := map[string]int{}
	scripted := stub.Scripted(func(r model.Request) (string, error) {
		if r.Step == "daily" {
			chat := dailyReqChat(r.User)
			idx, ok := seenOrder[chat]
			if !ok {
				idx = len(seenOrder) + 1
				seenOrder[chat] = idx
			}
			if idx == 2 || idx == 4 {
				return "", err400
			}
		}
		resp, err := m.Complete(context.Background(), r)
		return resp.Text, err
	})

	c, _ := newCurator(t, scripted, "shadow")
	run, err := c.RunDaily(context.Background(), "2026-11-03", false)
	if err != nil {
		t.Fatalf("RunDaily err = %v, want nil", err)
	}
	if len(c.St.S.Runs) != 1 || c.St.S.ModelPause != nil {
		t.Fatalf("expected finished day with no pause, runs=%d pause=%+v", len(c.St.S.Runs), c.St.S.ModelPause)
	}
	if run.Counts["digested"] != 3 {
		t.Fatalf("digested = %d, want 3 healthy units", run.Counts["digested"])
	}
	skippedUnits := map[string]bool{}
	for _, r := range run.Refusals {
		if r.Step == "daily" && r.Outcome == store.RefusalSkipped {
			skippedUnits[r.Unit] = true
		}
	}
	if len(skippedUnits) != 2 || run.Counts["daily_refused"] != 0 {
		t.Fatalf("skippedUnits = %v (daily_refused=%d), want 2 isolated bad units and 0 safety refusals", skippedUnits, run.Counts["daily_refused"])
	}

	// Verify per-run watermark does not leak to a fresh run on the same Curator.
	freshRun := &store.Run{Counts: map[string]int{}}
	u := &Unit{Ref: "chats/fresh", Meta: kbsrc.Meta{Name: "Fresh Chat"}, Day: "2026-11-04"}
	d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true, 2: true, 3: true, 4: true}}
	if err := c.inBatches("daily", u, d, freshRun, func(triage.Decision, string) error { return err400 }); !errors.Is(err, model.ErrInputRejected) {
		t.Fatalf("fresh run all-400 err = %v, want ErrInputRejected (watermark must not leak across runs)", err)
	}
}

func keys[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
