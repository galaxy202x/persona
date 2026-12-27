package assistant

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestStaleProbeRejection(t *testing.T) {
	now, timing := time.Now(), DefaultStaleTurnTiming()
	for _, tc := range []struct {
		anyWorking, staleWorking, recovering bool
		tasks                                int
		quiet                                time.Duration
		last                                 time.Time
		want                                 uint8
	}{
		{false, false, false, 0, time.Hour, time.Time{}, staleSilent},
		{true, false, false, 1, time.Hour, time.Time{}, staleTasks},
		{true, false, false, 0, time.Hour, time.Time{}, staleNotWorking},
		{true, false, false, 1, 0, time.Time{}, staleSilent},
		{true, false, false, 0, timing.Quiet() - 1, time.Time{}, staleSilent},
		{true, true, true, 0, time.Hour, time.Time{}, StaleRecovering},
		{true, true, true, 0, 0, time.Time{}, staleSilent},
		{true, true, false, 0, timing.Quiet() - 1, time.Time{}, staleSilent},
		{true, true, false, 0, time.Hour, now.Add(-timing.Recheck() + 1), staleSilent},
		{true, true, false, 0, timing.Quiet(), now.Add(-timing.Recheck()), StaleAllowed},
	} {
		if got := StaleProbeRejection(tc.anyWorking, tc.staleWorking, tc.recovering, tc.tasks, tc.quiet, now, tc.last, timing); got != tc.want {
			t.Errorf("probe %+v: got %d", tc, got)
		}
	}
}

func TestClaudeEvidenceRejection(t *testing.T) {
	now, timing := time.Now(), DefaultStaleTurnTiming()
	idle := now.Add(-timing.Quiet())
	path := filepath.Join(t.TempDir(), "private-transcript")
	for _, tc := range []struct {
		status string
		since  time.Time
		ok     bool
		body   string
		want   uint8
	}{
		{"idle", idle, false, "", staleRecordUnknown},
		{"busy", time.Time{}, false, "", staleRecordUnknown},
		{"busy", time.Time{}, true, "", staleRecordActive},
		{"waiting", time.Time{}, true, "", staleRecordActive},
		{"idle", time.Time{}, true, "", staleRecordUnknown},
		{"shell", time.Time{}, true, "", staleRecordUnknown},
		{"private status", idle, true, "", staleRecordActive},
		{"shell", now, true, "", staleRecordRecent},
		{"idle", idle, true, "", staleTranscriptMissing},
		{"idle", idle, true, "private message", staleTranscriptUnknown},
		{"shell", idle, true, `{"type":"user","message":{"content":"private message"}}`, staleTranscriptOpen},
		{"idle", idle, true, `{"type":"assistant","message":{"stop_reason":"tool_use"}}`, staleTranscriptOpen},
		{"shell", idle, true, `{"type":"assistant","message":{"stop_reason":"end_turn"}}`, StaleAllowed},
	} {
		got := ClaudeEvidenceRejection(tc.status, tc.since, now, tc.ok, timing, "chat", func(id string) string {
			if !ClaudeRuntimeRecordIdle(tc.status, tc.since, now, tc.ok, timing) || id != "chat" {
				t.Fatal("unexpected transcript lookup")
			}
			if tc.body == "" {
				return ""
			}
			if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			return path
		})
		if got != tc.want {
			t.Errorf("evidence %+v: got %d", tc, got)
		}
	}
}

func TestStaleRejectionLogFields(t *testing.T) {
	var l rejectionLog
	names := []string{"recovering", "background_tasks", "not_turn_work", "record_unknown", "record_active", "record_recent", "transcript_missing", "transcript_unknown", "transcript_open", "state_changed"}
	l.log("first", StaleRecovering, time.Minute, nil)
	if l.until != nil {
		t.Fatal("a nil logger consumed a window")
	}
	var lines []string
	for reason := StaleAllowed; int(reason) < len(rejectionNames); reason++ {
		l.log("/private/transcript\nprivate message", reason, 91*time.Second, func(format string, args ...any) {
			lines = append(lines, fmt.Sprintf(format, args...))
		})
	}
	if len(lines) != len(names) {
		t.Fatalf("got %d diagnostics, want %d", len(lines), len(names))
	}
	for i, line := range lines {
		if !regexp.MustCompile("^assistant [a-f0-9]{12}: stale turn rejected reason=" + names[i] + " quiet=1m31s$").MatchString(line) {
			t.Errorf("unexpected diagnostic %q", line)
		}
	}
}

func TestStaleRejectionWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l rejectionLog
		var count atomic.Int32
		logf := func(string, ...any) { count.Add(1) }
		reject := func() { l.log("first", StaleRecovering, time.Minute, logf) }
		var wg sync.WaitGroup
		for range 32 {
			wg.Go(reject)
		}
		wg.Wait()
		if count.Load() != 1 {
			t.Fatal("concurrent rejections escaped the limit")
		}
		l.log("second", StaleRecovering, time.Minute, logf)
		l.log("first", StaleStateChanged, time.Minute, logf)
		<-time.After(5*time.Minute - time.Nanosecond)
		reject()
		if count.Load() != 3 {
			t.Fatal("session and reason windows must be independent")
		}
		previous := l.until
		<-time.After(time.Nanosecond)
		reject()
		if len(previous) != 0 {
			t.Fatal("the empty map was reused after the sweep")
		}
		if count.Load() != 4 || len(l.until) != 1 {
			t.Fatal("expected the window to reopen and expired entries to be removed")
		}
	})
}

func TestStaleRejectionCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l rejectionLog
		key := func(i int) rejectionKey {
			return rejectionKey{sha256.Sum256([]byte(fmt.Sprint(i))), StaleRecovering}
		}
		for i := range maxRejectionKeys {
			if !l.allow(key(i)) {
				t.Fatalf("key %d refused before capacity", i)
			}
		}
		l.until[key(1)] = time.Now()
		if !l.allow(key(maxRejectionKeys)) || len(l.until) != maxRejectionKeys {
			t.Fatal("capacity must trigger a sweep before the scheduled cleanup")
		}
		extra := key(maxRejectionKeys + 1)
		if l.allow(extra) || len(l.until) != maxRejectionKeys || l.allow(key(0)) {
			t.Fatal("overflow must preserve the cap and all live windows")
		}
		<-time.After(5 * time.Minute)
		if !l.allow(extra) || len(l.until) != 1 {
			t.Fatal("expired entries blocked a new key")
		}
	})
}
