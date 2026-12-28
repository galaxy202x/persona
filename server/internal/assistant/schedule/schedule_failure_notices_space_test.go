package schedule

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"pgregory.net/rapid"
)

type recordedSpacePush struct {
	src   string
	title string
	space string
}

type spaceRedactHost struct {
	*hostL4
	mu             sync.Mutex
	redactedSpaces map[string]bool
	pushes         []recordedSpacePush
}

func (h *spaceRedactHost) ExitRedact(_ context.Context, _, _, space string) bool {
	return h.redactedSpaces[space]
}

func (h *spaceRedactHost) RedactedNotice(_ context.Context, _ i18n.Lang, _ string) (string, string) {
	return "Private update", ""
}

func (h *spaceRedactHost) PushRoutine(ctx context.Context, src string, n assistantwire.Notification, taskID, taskName, runID string, status assistantwire.NotificationRunStatus, space string, spaceKnown bool) error {
	if err := h.hostL4.PushRoutine(ctx, src, n, taskID, taskName, runID, status, space, spaceKnown); err != nil {
		return err
	}
	h.mu.Lock()
	h.pushes = append(h.pushes, recordedSpacePush{src: src, title: n.Title, space: space})
	h.mu.Unlock()
	return nil
}

func (h *spaceRedactHost) recorded() []recordedSpacePush {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]recordedSpacePush(nil), h.pushes...)
}

func newSpaceRedactFailureNoticeService(t testing.TB, redacted ...string) (*Component, *hubL4, *spaceRedactHost) {
	t.Helper()
	f := newFakeHubL4().withMachine()
	f.setLocale(string(i18n.En))
	b := platformtest.NewBase(t)
	b.HandleCalls(f.call)
	f.mu.Lock()
	f.applyLocked(b)
	f.bases = append(f.bases, b)
	f.mu.Unlock()
	baseHost := &hostL4{FakeBase: b, f: f, models: models.New(&modelsTestHost{base: b})}
	red := make(map[string]bool, len(redacted))
	for _, sp := range redacted {
		red[sp] = true
	}
	sh := &spaceRedactHost{hostL4: baseHost, redactedSpaces: red}
	return NewWithFeatures(sh, nil, nil, sh.PushRoutine), f, sh
}

func TestFailureNoticeRecoveryPreservesSpaceAndRedactsTitle(t *testing.T) {
	s, _, sh := newSpaceRedactFailureNoticeService(t, "health")
	ctx := context.Background()
	now := time.Now().UTC()

	task := failureNoticeTask()
	task.Title = "Private diagnosis patrol"
	task.Space = "health"
	setTasks(s, task)

	failed := failureNoticeRun(now, "API Error: 503")
	failed.Title = task.Title
	s.SettleFailureNoticeFailure(ctx, task, failed, failed.Error, false)

	succeeded := successNoticeRun(now.Add(time.Minute))
	succeeded.Title = task.Title
	s.SettleFailureNoticeSuccess(ctx, task, succeeded)

	got := sh.recorded()
	if len(got) != 2 {
		t.Fatalf("recorded pushes = %+v, want 2 (failure + recovery)", got)
	}
	for i, wantSrc := range []string{cardScheduleFailed, cardScheduleRecovered} {
		if got[i].src != wantSrc {
			t.Fatalf("push[%d].src = %q, want %q", i, got[i].src, wantSrc)
		}
		if got[i].space != "health" {
			t.Fatalf("push[%d] (%s) space = %q, want %q", i, wantSrc, got[i].space, "health")
		}
		if strings.Contains(got[i].title, task.Title) {
			t.Fatalf("push[%d] (%s) leaked sensitive task title: %q", i, wantSrc, got[i].title)
		}
	}
}

func TestFailureNoticeCoalescedFailureUpdatesSpace(t *testing.T) {
	s, f, sh := newSpaceRedactFailureNoticeService(t, "health")
	ctx := context.Background()
	now := time.Now().UTC()
	s.SetFailureNoticeNow(func() time.Time { return now })

	task := failureNoticeTask()
	task.Title = "Private diagnosis patrol"
	task.Space = ""
	setTasks(s, task)

	// First delivery attempt fails so the pending failure notice stays queued for retry.
	f.failNotify = 1
	first := failureNoticeRun(now, "API Error: 503 request_id=a")
	first.Title = task.Title
	s.SettleFailureNoticeFailure(ctx, task, first, first.Error, false)
	if len(sh.recorded()) != 0 {
		t.Fatalf("expected initial delivery failure, got %+v", sh.recorded())
	}

	// Task moves into a redacted space and hits the same error while the first notice is pending.
	task.Space = "health"
	setTasks(s, task)
	second := failureNoticeRun(now.Add(time.Second), "API Error: 503 request_id=b")
	second.Title = task.Title
	s.SettleFailureNoticeFailure(ctx, task, second, second.Error, false)

	now = now.Add(FailureNoticeMaxDelay)
	s.SweepFailureNotices(ctx, now)

	got := sh.recorded()
	if len(got) != 1 {
		t.Fatalf("recorded pushes = %+v, want 1", got)
	}
	if got[0].space != "health" {
		t.Fatalf("coalesced failure space = %q, want %q", got[0].space, "health")
	}
	if strings.Contains(got[0].title, task.Title) {
		t.Fatalf("coalesced failure leaked sensitive task title: %q", got[0].title)
	}
}

func TestFailureNoticeBookSpaceInvariantProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s, f, sh := newSpaceRedactFailureNoticeService(t, "health", "private")
		ctx := context.Background()
		now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
		s.SetFailureNoticeNow(func() time.Time { return now })

		const secretTitle = "Sensitive routine secret"
		spaces := []string{"", "work", "health", "private"}
		errs := []string{"API Error: 503", "API Error: 529"}

		steps := rapid.IntRange(2, 12).Draw(rt, "steps")
		for step := range steps {
			now = now.Add(FailureNoticeMaxDelay)
			space := rapid.SampledFrom(spaces).Draw(rt, "space")
			task := failureNoticeTask()
			task.Title = secretTitle
			task.Space = space
			setTasks(s, task)

			if rapid.Bool().Draw(rt, "failNotify") {
				f.mu.Lock()
				f.failNotify = 1
				f.mu.Unlock()
			}
			before := len(sh.recorded())
			if rapid.Bool().Draw(rt, "isFailure") {
				msg := rapid.SampledFrom(errs).Draw(rt, "err")
				run := failureNoticeRun(now, msg)
				run.Title = secretTitle
				s.SettleFailureNoticeFailure(ctx, task, run, msg, false)
			} else {
				run := successNoticeRun(now)
				run.Title = secretTitle
				s.SettleFailureNoticeSuccess(ctx, task, run)
			}
			// Drain due deliveries after clearing transient hub errors.
			f.mu.Lock()
			f.failNotify = 0
			f.mu.Unlock()
			now = now.Add(FailureNoticeMaxDelay)
			s.SweepFailureNotices(ctx, now)

			for _, p := range sh.recorded()[before:] {
				if (p.space == "health" || p.space == "private") && strings.Contains(p.title, secretTitle) {
					rt.Fatalf("step %d: leaked title in redacted space %q: %+v", step, p.space, p)
				}
				if p.src == cardScheduleRecovered && p.space != space {
					rt.Fatalf("step %d: recovery space = %q, want %q", step, p.space, space)
				}
			}
		}
	})
}
