package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
)

func TestRerunStatusCheckpointReasonsAndExpiredBackoff(t *testing.T) {
	a, st := toolApp(t)
	now := time.Date(2026, 12, 27, 4, 27, 50, 0, time.UTC)
	a.c.Now = func() time.Time { return now }

	writeMeta := func(day string, meta curate.DailyCheckpointMeta) {
		t.Helper()
		dir := curate.DailyCheckpointDir(st.Dir, day)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(meta)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "meta.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	longErr := "daily stage-1 hub read timed out: kb.list:docs:observed_since after 120.1s\n" + strings.Repeat("detail-word ", 40)
	writeMeta("2026-12-23", curate.DailyCheckpointMeta{
		Version:      1,
		Day:          "2026-12-23",
		Stage:        curate.DailyStageS1,
		GracefulStop: false,
		LastError:    longErr,
		UpdatedAt:    "2026-12-27T04:27:50Z",
	})
	writeMeta("2026-12-24", curate.DailyCheckpointMeta{
		Version:      1,
		Day:          "2026-12-24",
		Stage:        curate.DailyStageS2,
		GracefulStop: true,
		StopReason:   "background curation paused",
		UpdatedAt:    "2026-12-27T04:22:03Z",
	})

	a.mu.Lock()
	a.dailyBackoff = map[string]dailyBackoffState{
		"2026-12-23": {failures: 2, nextTry: now.Add(15 * time.Minute)},
		"2026-12-24": {failures: 1, nextTry: now.Add(-47 * time.Second)}, // expired backoff
		"2026-12-22": {failures: 0, nextTry: now.Add(-10 * time.Second)}, // expired zero-failure hold: omitted
	}
	a.mu.Unlock()

	status, err := call(t, a, "enkeep_rerun_status", map[string]any{})
	if err != nil {
		t.Fatalf("enkeep_rerun_status: %v", err)
	}

	// 1. Daily checkpoint lines include clipped LastError (<= 300 bytes, single-line) and StopReason.
	var line23, line24, boLine string
	for _, line := range strings.Split(status, "\n") {
		switch {
		case strings.HasPrefix(line, "Daily checkpoint: 2026-12-23 "):
			line23 = line
		case strings.HasPrefix(line, "Daily checkpoint: 2026-12-24 "):
			line24 = line
		case strings.HasPrefix(line, "Daily failure backoff:"):
			boLine = line
		}
	}
	if line23 == "" {
		t.Fatalf("missing 2026-12-23 checkpoint line in:\n%s", status)
	}
	if !strings.Contains(line23, `last_error="daily stage-1 hub read timed out: kb.list:docs:observed_since after 120.1s`) {
		t.Fatalf("2026-12-23 checkpoint line missing last_error:\n%s", line23)
	}
	if !strings.Contains(line23, `..."`) {
		t.Fatalf("long last_error was not truncated:\n%s", line23)
	}
	// Verify clipped last_error value is <= 300 bytes.
	if clipped := clipStatusReason(longErr, 300); len(clipped) > 300 || strings.ContainsAny(clipped, "\r\n") {
		t.Fatalf("clipStatusReason violated 300-byte single-line cap: len=%d val=%q", len(clipped), clipped)
	}
	if !strings.Contains(line24, `stop_reason="background curation paused"`) {
		t.Fatalf("2026-12-24 checkpoint line missing stop_reason:\n%s", line24)
	}

	// 2. Daily failure backoff surfaces expired failure counts alongside active ones.
	for _, want := range []string{
		"2026-12-23 (failures=2, next_try=",
		"2026-12-24 (failures=1, retry_due)",
	} {
		if !strings.Contains(boLine, want) {
			t.Fatalf("Daily failure backoff missing %q:\n%s", want, boLine)
		}
	}
	if strings.Contains(boLine, "2026-12-22") {
		t.Fatalf("expired zero-failure hold must not appear in Daily failure backoff:\n%s", boLine)
	}
}
