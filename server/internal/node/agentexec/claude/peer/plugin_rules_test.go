package peer

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// TestCCPluginSameEffortUpdatesTimeWithoutRebuildingList updates the effort observation only
// when the level changes or a newer millisecond stamp arrives; a repeat poll
// with the same level/stamp must not rebuild the list notification.
func TestCCPluginSameEffortUpdatesTimeWithoutRebuildingList(t *testing.T) {
	var r PluginRegistry
	now := time.Unix(1_700_000_000, 0)
	poll := func(level string, at int64) bool {
		_, _, _, _, changed := r.Polled("s1", 1, "", "", PluginCaps{}, false, false, PluginEffort{Level: level, AtMS: at}, now)
		return changed
	}
	if !poll("high", 1) || poll("high", 2) || !poll("low", 3) {
		t.Fatal("expected a list notification only for a new or changed level")
	}
	observed, _ := r.ObservedEffort("s1", now)
	if observed.Level != "low" || observed.AtMS != 3 {
		t.Fatalf("last observation: %+v", observed)
	}
}

// TestCCPluginLineSeen pins the transcript-origin classifier the node
// forwards to: a plugin asUser line and a queue-operation enqueue count;
// delivered-as-message echoes, other plugins, meta peer lines and dequeues do
// not.
func TestCCPluginLineSeen(t *testing.T) {
	const needle = "merge it"
	for _, c := range []struct {
		line string
		want bool
	}{
		{`{"type":"user","message":{"role":"user","content":"merge it now"},"origin":{"kind":"plugin","name":"persona","asUser":true}}`, true},
		{`{"type":"user","message":{"role":"user","content":"The persona plugin sent a message:\nmerge it"},"origin":{"kind":"plugin","name":"persona"}}`, false},
		{`{"type":"user","message":{"role":"user","content":"merge it"},"origin":{"kind":"plugin","name":"other","asUser":true}}`, false},
		{`{"type":"user","message":{"role":"user","content":"merge it"},"isMeta":true,"origin":{"kind":"peer","name":"Persona"}}`, false},
		{`{"type":"queue-operation","operation":"enqueue","content":"merge it"}`, true},
		{`{"type":"queue-operation","operation":"dequeue","content":"merge it"}`, false},
		{`{"type":"user","message":{"role":"user","content":"something else"},"origin":{"kind":"plugin","name":"persona","asUser":true}}`, false},
	} {
		if got := pluginLineSeen([]byte(c.line), needle); got != c.want {
			t.Errorf("%s: %v", c.line, got)
		}
	}
}

// TestIsHTTPRequestLine keeps the request-line detector strict: only a
// method token followed by whitespace and an HTTP version counts.
func TestIsHTTPRequestLine(t *testing.T) {
	for line, want := range map[string]bool{
		"POST /claude-plugin/v1/poll HTTP/1.1\r\n": true,
		"GET / HTTP/1.1\r\n":                       true,
		`{"kind":"ping"}` + "\n":                   false,
		"POSTAL\n":                                 false,
	} {
		if IsHTTPRequestLine([]byte(line)) != want {
			t.Errorf("%q", line)
		}
	}
}

// TestCCPluginCompactionRegistryRacesCleanly exercises the compaction ledger's
// pid-scoped end semantics under concurrent begin/read/end across two sessions.
func TestCCPluginCompactionRegistryRacesCleanly(t *testing.T) {
	var r PluginRegistry
	now := time.Now()
	const sidA = "0d000000-0000-4000-8000-00000000000a"
	const sidB = "0d000000-0000-4000-8000-00000000000b"
	r.BeginCompaction(sidA, PluginCompaction{Pid: 10, Started: now}, now)
	r.EndCompaction(sidA, 11)
	if _, ok := r.Compaction(sidA); !ok {
		t.Fatal("a different process ended the report")
	}
	r.EndCompaction(sidA, 10)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := sidA
			if i%2 == 0 {
				id = sidB
			}
			r.BeginCompaction(id, PluginCompaction{Pid: os.Getpid(), Started: time.Now()}, time.Now())
			_, _ = r.Compaction(id)
			r.EndCompaction(id, os.Getpid())
		}(i)
	}
	wg.Wait()
}

func TestPluginRegistryPolledClosesSupersededDoneOnPIDChange(t *testing.T) {
	var r PluginRegistry
	now := time.Unix(1_700_000_000, 0)
	_, done1, _, _, _ := r.Polled("s1", 100, "1", "2", PluginCaps{Settings: true}, false, false, PluginEffort{}, now)
	if done1 == nil {
		t.Fatal("first poll did not return a done channel")
	}
	_, done2, _, _, _ := r.Polled("s1", 200, "1", "2", PluginCaps{Settings: true}, false, false, PluginEffort{}, now.Add(time.Second))
	if done2 == nil {
		t.Fatal("replacement poll did not return a done channel")
	}
	select {
	case <-done1:
	default:
		t.Fatal("superseded poll done channel was not closed when a new PID replaced the session")
	}
	select {
	case <-done2:
		t.Fatal("active replacement poll done channel was unexpectedly closed")
	default:
	}
}

func TestPluginRegistryStatusClosesEvictedDone(t *testing.T) {
	var r PluginRegistry
	now := time.Unix(1_700_000_000, 0)
	_, done1, _, _, _ := r.Polled("s1", 100, "1", "2", PluginCaps{}, false, false, PluginEffort{}, now)
	if done1 == nil {
		t.Fatal("poll did not return a done channel")
	}
	got := r.Status(map[string]int{})
	if len(got) != 0 {
		t.Fatalf("expected evicted session to be omitted from status, got %+v", got)
	}
	select {
	case <-done1:
	default:
		t.Fatal("evicted session done channel was not closed by Status")
	}
}

func queuedSettingsForTest(r *PluginRegistry, id string) (PluginSettings, bool) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	q, ok := r.Queued[id]
	return q.Settings, ok
}

func hasQueuedForTest(r *PluginRegistry, id string) bool {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	_, ok := r.Queued[id]
	return ok
}

func TestPluginRegistryQueueSettingsDropsExpiredEntryBeforeMerge(t *testing.T) {
	t.Run("queued partial update ignores expired model", func(t *testing.T) {
		var r PluginRegistry
		r.Queued = map[string]pluginQueuedSettings{
			"s1": {
				Settings: PluginSettings{ID: "stale", Model: "claude-opus-stale"},
				At:       time.Now().Add(-pluginQueuedTTL - time.Second),
			},
		}
		r.QueueSettings("s1", "", "high")
		got, ok := queuedSettingsForTest(&r, "s1")
		if !ok {
			t.Fatal("expected updated settings to be queued")
		}
		if got.Model != "" || got.Effort != "high" {
			t.Fatalf("expired model resurrected: got %+v, want Model=\"\" Effort=\"high\"", got)
		}
	})

	t.Run("live poll delivery ignores expired queued model", func(t *testing.T) {
		var r PluginRegistry
		now := time.Now()
		poll, _, _, _, _ := r.Polled("s1", 100, "1", "2", PluginCaps{Settings: true}, false, false, PluginEffort{}, now)
		r.Queued = map[string]pluginQueuedSettings{
			"s1": {
				Settings: PluginSettings{ID: "stale", Model: "claude-opus-stale"},
				At:       now.Add(-pluginQueuedTTL - time.Second),
			},
		}
		r.QueueSettings("s1", "", "low")
		select {
		case d := <-poll:
			if d.Settings == nil || d.Settings.Model != "" || d.Settings.Effort != "low" {
				t.Fatalf("unexpected live delivery: %+v", d.Settings)
			}
		default:
			t.Fatal("expected immediate delivery to waiting settings-capable poll")
		}
	})

	t.Run("fresh partial update preserves prior field", func(t *testing.T) {
		var r PluginRegistry
		r.Queued = map[string]pluginQueuedSettings{
			"s1": {
				Settings: PluginSettings{ID: "fresh", Model: "claude-opus-fresh"},
				At:       time.Now(),
			},
		}
		r.QueueSettings("s1", "", "high")
		got, ok := queuedSettingsForTest(&r, "s1")
		if !ok || got.Model != "claude-opus-fresh" || got.Effort != "high" {
			t.Fatalf("fresh queued setting lost during merge: got (%+v, %v)", got, ok)
		}
	})
}

func TestPluginRegistryMoveQueuedSettingsHonorsTTLMergesAndWakesPollingTarget(t *testing.T) {
	t.Run("drops expired source without clobbering fresh target", func(t *testing.T) {
		var r PluginRegistry
		now := time.Now()
		r.Queued = map[string]pluginQueuedSettings{
			"old": {
				Settings: PluginSettings{ID: "stale", Model: "claude-opus-stale"},
				At:       now.Add(-pluginQueuedTTL - time.Second),
			},
			"new": {
				Settings: PluginSettings{ID: "keep", Effort: "high"},
				At:       now,
			},
		}
		r.MoveQueuedSettings("old", "new")
		if hasQueuedForTest(&r, "old") {
			t.Fatal("expired source entry was not removed")
		}
		got, ok := queuedSettingsForTest(&r, "new")
		if !ok || got.Model != "" || got.Effort != "high" {
			t.Fatalf("expired source corrupted fresh target: got (%+v, %v)", got, ok)
		}
	})

	t.Run("merges fresh source and fresh target keeping newer field on conflict", func(t *testing.T) {
		var r PluginRegistry
		now := time.Now()
		r.Queued = map[string]pluginQueuedSettings{
			"old": {
				Settings: PluginSettings{ID: "old-id", Model: "claude-opus-old", Effort: "medium"},
				At:       now.Add(-10 * time.Second),
			},
			"new": {
				Settings: PluginSettings{ID: "new-id", Model: "claude-opus-newer"},
				At:       now,
			},
		}
		r.MoveQueuedSettings("old", "new")
		if hasQueuedForTest(&r, "old") {
			t.Fatal("source entry remained queued")
		}
		got, ok := queuedSettingsForTest(&r, "new")
		if !ok || got.Model != "claude-opus-newer" || got.Effort != "medium" {
			t.Fatalf("merged settings = (%+v, %v), want Model=\"claude-opus-newer\" Effort=\"medium\"", got, ok)
		}
	})

	t.Run("wakes already polling settings-capable target immediately", func(t *testing.T) {
		var r PluginRegistry
		now := time.Now()
		poll, _, _, _, _ := r.Polled("new", 200, "1", "2", PluginCaps{Settings: true}, false, false, PluginEffort{}, now)
		r.Queued = map[string]pluginQueuedSettings{
			"old": {
				Settings: PluginSettings{ID: "move-id", Model: "claude-opus-migrated", Effort: "high"},
				At:       now,
			},
		}
		r.MoveQueuedSettings("old", "new")
		if hasQueuedForTest(&r, "old") || hasQueuedForTest(&r, "new") {
			t.Fatal("migrated settings should be cleared from queue after immediate delivery")
		}
		select {
		case d := <-poll:
			if d.Settings == nil || d.Settings.Model != "claude-opus-migrated" || d.Settings.Effort != "high" {
				t.Fatalf("unexpected migrated delivery: %+v", d.Settings)
			}
		default:
			t.Fatal("MoveQueuedSettings did not wake already-polling target session")
		}
	})

	t.Run("keeps queued when polling target lacks settings capability", func(t *testing.T) {
		var r PluginRegistry
		now := time.Now()
		poll, _, _, _, _ := r.Polled("new", 200, "1", "2", PluginCaps{Settings: false}, false, false, PluginEffort{}, now)
		r.Queued = map[string]pluginQueuedSettings{
			"old": {
				Settings: PluginSettings{ID: "move-id", Model: "claude-opus-migrated"},
				At:       now,
			},
		}
		r.MoveQueuedSettings("old", "new")
		select {
		case d := <-poll:
			t.Fatalf("delivered settings to non-settings-capable poll: %+v", d)
		default:
		}
		got, ok := queuedSettingsForTest(&r, "new")
		if !ok || got.Model != "claude-opus-migrated" {
			t.Fatalf("expected settings to remain queued on target, got (%+v, %v)", got, ok)
		}
	})
}

func TestClipReasonPreservesUTF8Boundary(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "3-byte rune crossing byte 64",
			in:   strings.Repeat("a", 63) + "中",
			want: strings.Repeat("a", 63),
		},
		{
			name: "3-byte rune ending exactly at byte 64",
			in:   strings.Repeat("a", 61) + "中x",
			want: strings.Repeat("a", 61) + "中",
		},
		{
			name: "4-byte rune crossing byte 64",
			in:   strings.Repeat("a", 62) + "🚀tail",
			want: strings.Repeat("a", 62),
		},
		{
			name: "all multibyte runes",
			in:   strings.Repeat("中", 30),
			want: strings.Repeat("中", 21),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClipReason(tc.in)
			if !utf8.ValidString(got) {
				t.Fatalf("ClipReason(%q) produced invalid UTF-8: %q", tc.in, got)
			}
			if len(got) > 64 {
				t.Fatalf("ClipReason len = %d, want <= 64", len(got))
			}
			if got != tc.want {
				t.Fatalf("ClipReason = %q (len %d), want %q (len %d)", got, len(got), tc.want, len(tc.want))
			}
		})
	}
}

func TestPermAttemptHandlesMinIntAndSignedPIDs(t *testing.T) {
	for _, pid := range []int{0, 1, -42, math.MaxInt, math.MinInt} {
		want := "p" + strconv.Itoa(pid) + ":req-1"
		if got := PermAttempt(pid, "req-1"); got != want {
			t.Fatalf("PermAttempt(%d, req-1) = %q, want %q", pid, got, want)
		}
	}
}

func TestPluginRegistryExpectInitializesNilAcksMap(t *testing.T) {
	var r PluginRegistry
	r.Sessions = map[string]*PluginSession{
		"s1": {Pid: 42},
	}
	ch := r.Expect("s1", "mid-1")
	want := PluginAck{Submitted: true, Reason: "ok"}
	if !r.Acked("s1", 42, "mid-1", want) {
		t.Fatal("Acked returned false after Expect on session with nil Acks map")
	}
	select {
	case got := <-ch:
		if got != want {
			t.Fatalf("ack = %+v, want %+v", got, want)
		}
	default:
		t.Fatal("expected ack on channel returned by Expect")
	}
}

func TestHandOverAndTakenRespectWaitDeadline(t *testing.T) {
	oldHandOverStep, oldTakenStep := handOverStep, takenStep
	handOverStep, takenStep = 5*time.Second, 5*time.Second
	t.Cleanup(func() {
		handOverStep, takenStep = oldHandOverStep, oldTakenStep
	})

	var r PluginRegistry
	start := time.Now()
	if r.HandOver(context.Background(), "missing", 1, PluginDelivery{}, 0) {
		t.Fatal("HandOver succeeded for missing session with zero wait")
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("HandOver overslept wait=0: elapsed=%v", elapsed)
	}

	start = time.Now()
	if r.HandOver(context.Background(), "missing", 1, PluginDelivery{}, 10*time.Millisecond) {
		t.Fatal("HandOver succeeded for missing session")
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("HandOver overslept wait=10ms: elapsed=%v", elapsed)
	}

	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"summary"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	if Taken(context.Background(), func() string { return path }, 0, "never appears", 10*time.Millisecond) {
		t.Fatal("Taken returned true for missing message")
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("Taken overslept wait=10ms: elapsed=%v", elapsed)
	}
}
