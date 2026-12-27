package models

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
)

func healthLinesService(t *testing.T, records ...LauncherHealth) *Component {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	for i := range records {
		if records[i].Machine == "" {
			records[i].Machine = "server"
		}
		if records[i].CheckedAt.IsZero() {
			records[i].CheckedAt = now
		}
	}
	st := &platformtest.MemStore{}
	if err := st.PutSetting(ctx, LaunchersHealthKey, HealthStore{Records: records}); err != nil {
		t.Fatal(err)
	}
	return newServiceOn(t, newFakeHub().withMachine(), st)
}

func TestHealthLinesSeparatesAgyModelQuota(t *testing.T) {
	ctx := context.Background()
	reset := time.Now().UTC().Add(2 * time.Hour)
	quota := func(launcher string, models ...string) LauncherHealth {
		limitModels := make([]string, 0, len(models))
		for _, model := range models {
			limitModels = append(limitModels, "model:"+model)
		}
		return LauncherHealth{
			Launcher:    launcher,
			Agent:       "agy",
			State:       HealthFailing,
			Kind:        ErrKindUsageLimit,
			Error:       "synthetic model quota reached",
			ResetsAt:    &reset,
			LimitModels: limitModels,
		}
	}
	whole := LauncherHealth{
		Launcher: "codex",
		Agent:    "codex",
		State:    HealthFailing,
		Kind:     ErrKindTimeout,
		Error:    "synthetic timeout",
	}
	wholeUsageLimit := LauncherHealth{
		Launcher:    "claude",
		Agent:       "claude",
		State:       HealthFailing,
		Kind:        ErrKindUsageLimit,
		Error:       "synthetic subscription limit reached",
		ResetsAt:    &reset,
		LimitModels: []string{"model:opus"},
	}

	t.Run("single model quota is partial and repeatable", func(t *testing.T) {
		s := healthLinesService(t, quota("agy", "model-alpha"))
		lines := s.HealthLines(ctx, "server")
		if strings.Contains(lines, "Launchers that do not work now") {
			t.Fatalf("partial quota used the whole-launcher heading:\n%s", lines)
		}
		if !strings.Contains(lines, "Launchers with model-specific usage limits") ||
			!strings.Contains(lines, "other models are not blocked by these records") {
			t.Fatalf("missing partial-quota heading:\n%s", lines)
		}
		for _, want := range []string{
			"machine=server launcher=agy · failing · partial usage_limit: synthetic model quota reached",
			"limit_models=model-alpha",
			"resets_at=" + reset.Format(time.RFC3339),
		} {
			if !strings.Contains(lines, want) {
				t.Fatalf("missing %q in:\n%s", want, lines)
			}
		}
		if got := len(strings.Split(strings.TrimSpace(lines), "\n")); got != 2 {
			t.Fatalf("got %d lines, want one heading and one record:\n%s", got, lines)
		}
		stable := func(text string) string {
			var prefixes []string
			for _, line := range strings.Split(text, "\n") {
				if checked := strings.Index(line, " · checked "); checked >= 0 {
					line = line[:checked] // drop the relative age and reset countdown
				}
				prefixes = append(prefixes, line)
			}
			return strings.Join(prefixes, "\n")
		}
		again := s.HealthLines(ctx, "server")
		if stable(again) != stable(lines) {
			t.Fatalf("unchanged health changed the stable rendering:\nfirst:\n%s\nsecond:\n%s", lines, again)
		}
	})

	t.Run("whole launcher failure keeps existing wording", func(t *testing.T) {
		s := healthLinesService(t, whole)
		lines := s.HealthLines(ctx, "server")
		if !strings.HasPrefix(lines, "Launchers that do not work now (agent_start / task_plan move off them):\n") ||
			!strings.Contains(lines, "machine=server launcher=codex · failing · timeout: synthetic timeout") {
			t.Fatalf("whole-launcher wording changed:\n%s", lines)
		}
		if strings.Contains(lines, "partial usage_limit") || strings.Contains(lines, "limit_models=") ||
			strings.Contains(lines, "model-specific usage limits") {
			t.Fatalf("whole-launcher failure was marked partial:\n%s", lines)
		}
	})

	t.Run("mixed faults preserve both scopes", func(t *testing.T) {
		s := healthLinesService(t, quota("agy", "model-alpha"), whole)
		lines := s.HealthLines(ctx, "server")
		wholeHeading := strings.Index(lines, "Launchers that do not work now")
		wholeLine := strings.Index(lines, "launcher=codex")
		partialHeading := strings.Index(lines, "Launchers with model-specific usage limits")
		partialLine := strings.Index(lines, "launcher=agy")
		if wholeHeading < 0 || wholeLine <= wholeHeading || partialHeading <= wholeLine || partialLine <= partialHeading {
			t.Fatalf("mixed faults were not separated into whole and partial groups:\n%s", lines)
		}
	})

	t.Run("multiple models are all listed in stable order", func(t *testing.T) {
		s := healthLinesService(t, quota("agy", "model-beta", "model-alpha"))
		lines := s.HealthLines(ctx, "server")
		if !strings.Contains(lines, "limit_models=model-alpha,model-beta") {
			t.Fatalf("missing sorted model list:\n%s", lines)
		}
	})

	t.Run("duplicate and blank model entries are normalized", func(t *testing.T) {
		record := quota("agy")
		record.LimitModels = []string{
			"opus", "model:opus", "  model: opus  ", "model:", " model:   ", "", "   ",
		}
		s := healthLinesService(t, record)
		lines := s.HealthLines(ctx, "server")
		if !strings.Contains(lines, " · limit_models=opus\n") {
			t.Fatalf("duplicate/blank model entries were not normalized:\n%s", lines)
		}
		if strings.Count(lines, "opus") != 1 || strings.Contains(lines, ",,") || strings.Contains(lines, "model:") {
			t.Fatalf("model list contains a duplicate, empty value or raw prefix:\n%s", lines)
		}
	})

	t.Run("non-AGY usage limit remains whole launcher", func(t *testing.T) {
		s := healthLinesService(t, wholeUsageLimit)
		lines := s.HealthLines(ctx, "server")
		if !strings.Contains(lines, "launcher=claude · failing · usage_limit: synthetic subscription limit reached") ||
			!strings.Contains(lines, "Launchers that do not work now") {
			t.Fatalf("non-AGY usage limit was reclassified:\n%s", lines)
		}
		if strings.Contains(lines, "partial usage_limit") {
			t.Fatalf("non-AGY limit marked partial:\n%s", lines)
		}
	})

	t.Run("unknown model scope is explicit", func(t *testing.T) {
		unknown := quota("agy")
		unknown.LimitModels = []string{"", "   ", "model:", " model:   "}
		unknown.Error = "synthetic third-party quota reached"
		s := healthLinesService(t, unknown)
		lines := s.HealthLines(ctx, "server")
		if !strings.Contains(lines, "limit_models=unknown") {
			t.Fatalf("unknown model scope was not disclosed:\n%s", lines)
		}
	})

	t.Run("matching model success recovers the footer", func(t *testing.T) {
		s := healthLinesService(t, quota("agy", "model-alpha"))
		if lines := s.HealthLines(ctx, "server"); !strings.Contains(lines, "limit_models=model-alpha") {
			t.Fatalf("test did not start with an active model quota:\n%s", lines)
		}
		out := s.RecordHealth(ctx, "server", "agy", HealthResult{
			Ok: true, Agent: "agy", Model: "model-alpha", Source: HealthSourceCheck,
		})
		if out.State != HealthOK {
			t.Fatalf("matching model success left state %q: %+v", out.State, out)
		}
		if lines := s.HealthLines(ctx, "server"); lines != "" {
			t.Fatalf("recovered quota produced warnings:\n%s", lines)
		}
	})
}
