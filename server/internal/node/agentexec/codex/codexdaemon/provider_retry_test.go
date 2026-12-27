package codexdaemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sqlitecli"
)

func sqlite3WithJSON(t *testing.T) string {
	t.Helper()
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("no sqlite3 here (macOS has one): run these on a Mac")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, sqlite, "-json", ":memory:", "SELECT 1 AS n").CombinedOutput()
	if err != nil || !strings.Contains(string(out), `"n"`) {
		t.Skipf("sqlite3 at %s has no -json (SQLite 3.33 or newer; macOS's own has it): %s", sqlite, strings.TrimSpace(string(out)))
	}
	return sqlite
}

// TestProviderRetryIsScopedToTheOpenTurnAndSupersededByProgress moved from
// server/internal/node/codex_provider_retry_test.go (#41307, #33387, W13-5A).
// It drives the real SQLite logs database, real numbered-DB discovery, real
// file-stamp caching, and real session-ID validation through
// codexdaemon.RetryReader.Apply with unchanged assertions.
func TestProviderRetryIsScopedToTheOpenTurnAndSupersededByProgress(t *testing.T) {
	sqlite := sqlite3WithJSON(t)
	home := t.TempDir()
	db := filepath.Join(home, "logs_2.sqlite")
	t0 := time.Now().UTC().Truncate(time.Second)
	run := func(q string) {
		t.Helper()
		if out, err := exec.Command(sqlite, db, q).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	run("CREATE TABLE logs(id INTEGER PRIMARY KEY,ts INTEGER,ts_nanos INTEGER,target TEXT,level TEXT,thread_id TEXT,feedback_log_body TEXT);CREATE INDEX scoped_time ON logs(thread_id,ts DESC,ts_nanos DESC,id DESC);")
	const thread, turn = "12345678-abcd", "abcdef13"
	insert := func(thread, turn, target string, at time.Time, n int) {
		t.Helper()
		run(fmt.Sprintf("INSERT INTO logs(ts,ts_nanos,target,level,thread_id,feedback_log_body) VALUES(%d,%d,'%s','WARN','%s','span{turn_id=%s model=example}: stream disconnected - retrying request retries=%d max_retries=5 sampling_error=private')", at.Unix(), at.Nanosecond(), target, thread, turn, n))
	}
	insert(thread, turn, "codex_core::responses_retry", t0, 1)
	insert("eeeeeeee", turn, "codex_core::responses_retry", t0, 4)
	insert(thread, "badbad00", "codex_core::responses_retry", t0, 4)
	insert(thread, turn, "hub_websocket", t0, 4)
	ports := codexdaemon.RetryPorts{
		NumberedDB: func(dir, prefix string) string {
			return codexdesktop.LatestDatabase(dir, prefix, filepath.Glob)
		},
		FileStamp: codexdesktop.FileStamp,
		Query: func(ctx context.Context, db, query string, into any) error {
			return sqlitecli.ReadJSON(ctx, sqlite, db, nil, into, query)
		},
		ValidID: nodeclient.ValidSessionID,
	}
	r := codexdaemon.RetryReader{}
	pos := codexdaemon.ActivityPosition{Thread: thread, Turn: turn, After: t0.Add(-time.Second)}
	check := func(now time.Time, want int, active bool) {
		t.Helper()
		state := proto.LiveToolState{Active: active}
		r.Apply(context.Background(), ports, home, pos, now, &state)
		if state.RetryAttempt != want || state.RetryMax != 0 && state.RetryMax != 5 {
			t.Fatalf("got %+v; want attempt %d", state, want)
		}
	}
	check(t0, 1, true)
	insert(thread, turn, "codex_core::responses_retry", t0.Add(30*time.Second), 2)
	check(t0.Add(31*time.Second), 2, true)
	pos.After = t0.Add(32 * time.Second)
	check(t0.Add(32*time.Second), 0, true)
	check(t0.Add(32*time.Second), 0, false)
	pos.After = t0.Add(-time.Second)
	pos.Turn = "0000abcd"
	check(t0.Add(32*time.Second), 0, true)
	pos.Turn = turn
	check(t0.Add(30*time.Second+codexdaemon.RetryTTL), 0, true)
}

func TestRetryReaderStampThrottleAndBounds(t *testing.T) {
	home := t.TempDir()
	dbPath := filepath.Join(home, "logs_2.sqlite")
	if err := os.WriteFile(dbPath, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	t0 := time.Unix(1_700_000_000, 0).UTC()
	const thread, turn = "12345678-abcd", "abcdef13"

	var queries int
	var nextPayload string
	var nextErr error
	var lastSQL string
	ports := codexdaemon.RetryPorts{
		NumberedDB: func(dir, prefix string) string {
			return codexdesktop.LatestDatabase(dir, prefix, filepath.Glob)
		},
		FileStamp: codexdesktop.FileStamp,
		Query: func(_ context.Context, _ string, query string, into any) error {
			queries++
			lastSQL = query
			if nextErr != nil {
				return nextErr
			}
			if nextPayload == "" {
				return nil
			}
			return json.Unmarshal([]byte(nextPayload), into)
		},
		ValidID: nodeclient.ValidSessionID,
	}
	row := func(at time.Time, attempt, maximum int) string {
		return fmt.Sprintf(`[{"seconds":%d,"nanos":%d,"attempt":%d,"maximum":%d}]`, at.Unix(), at.Nanosecond(), attempt, maximum)
	}

	var r codexdaemon.RetryReader
	pos := codexdaemon.ActivityPosition{Thread: thread, Turn: turn, After: t0.Add(-time.Second)}

	// Initial read hits SQLite and projects the retry sample.
	nextPayload = row(t0, 1, 5)
	state := proto.LiveToolState{Active: true}
	r.Apply(context.Background(), ports, home, pos, t0, &state)
	if queries != 1 || state.RetryAttempt != 1 || state.RetryMax != 5 {
		t.Fatalf("initial apply: queries=%d state=%+v", queries, state)
	}
	if !strings.Contains(lastSQL, "thread_id='"+thread+"'") || !strings.Contains(lastSQL, "turn_id="+turn+" ") {
		t.Fatalf("query did not scope thread/turn: %s", lastSQL)
	}

	// Within the 3-second poll throttle, Apply reuses the cached sample without re-querying.
	state = proto.LiveToolState{Active: true}
	r.Apply(context.Background(), ports, home, pos, t0.Add(2*time.Second), &state)
	if queries != 1 || state.RetryAttempt != 1 || state.RetryMax != 5 {
		t.Fatalf("throttled apply: queries=%d state=%+v", queries, state)
	}

	// Past 3 seconds with an unchanged DB and WAL file stamp, Apply still avoids re-querying.
	state = proto.LiveToolState{Active: true}
	r.Apply(context.Background(), ports, home, pos, t0.Add(4*time.Second), &state)
	if queries != 1 || state.RetryAttempt != 1 || state.RetryMax != 5 {
		t.Fatalf("unchanged stamp: queries=%d state=%+v", queries, state)
	}

	// A WAL file change updates the stamp and triggers a fresh query once due.
	if err := os.WriteFile(dbPath+"-wal", []byte("wal-frame-1"), 0o600); err != nil {
		t.Fatal(err)
	}
	nextPayload = row(t0.Add(7*time.Second), 2, 5)
	state = proto.LiveToolState{Active: true}
	r.Apply(context.Background(), ports, home, pos, t0.Add(8*time.Second), &state)
	if queries != 2 || state.RetryAttempt != 2 || state.RetryMax != 5 {
		t.Fatalf("wal stamp update: queries=%d state=%+v", queries, state)
	}

	// A query error must not cache the new stamp, so the next eligible poll retries.
	if err := os.WriteFile(dbPath+"-wal", []byte("wal-frame-2-longer"), 0o600); err != nil {
		t.Fatal(err)
	}
	nextErr = errors.New("database is locked")
	state = proto.LiveToolState{Active: true}
	r.Apply(context.Background(), ports, home, pos, t0.Add(12*time.Second), &state)
	if queries != 3 || state.RetryAttempt != 2 || state.RetryMax != 5 {
		t.Fatalf("transient query error: queries=%d state=%+v", queries, state)
	}
	nextErr = nil
	nextPayload = row(t0.Add(15*time.Second), 3, 5)
	state = proto.LiveToolState{Active: true}
	r.Apply(context.Background(), ports, home, pos, t0.Add(16*time.Second), &state)
	if queries != 4 || state.RetryAttempt != 3 || state.RetryMax != 5 {
		t.Fatalf("recovery after query error: queries=%d state=%+v", queries, state)
	}

	// Boundary checks: superseded by later model activity, TTL expiry, and invalid counters.
	superseded := pos
	superseded.After = t0.Add(15 * time.Second)
	state = proto.LiveToolState{Active: true}
	r.Apply(context.Background(), ports, home, superseded, t0.Add(17*time.Second), &state)
	if state.RetryAttempt != 0 || state.RetryMax != 0 {
		t.Fatalf("equal activity timestamp must supersede retry: %+v", state)
	}

	state = proto.LiveToolState{Active: true}
	r.Apply(context.Background(), ports, home, pos, t0.Add(15*time.Second+codexdaemon.RetryTTL), &state)
	if state.RetryAttempt != 0 || state.RetryMax != 0 {
		t.Fatalf("expired retry must not project: %+v", state)
	}

	// Invalid IDs, empty home, or inactive state reset the reader and skip DB lookups.
	for _, tc := range []struct {
		name   string
		home   string
		pos    codexdaemon.ActivityPosition
		active bool
	}{
		{name: "inactive", home: home, pos: pos, active: false},
		{name: "empty home", home: "", pos: pos, active: true},
		{name: "invalid thread", home: home, pos: codexdaemon.ActivityPosition{Thread: "bad'id", Turn: turn, After: pos.After}, active: true},
		{name: "invalid turn", home: home, pos: codexdaemon.ActivityPosition{Thread: thread, Turn: "bad'id", After: pos.After}, active: true},
	} {
		before := queries
		state = proto.LiveToolState{Active: tc.active}
		r.Apply(context.Background(), ports, tc.home, tc.pos, t0.Add(20*time.Second), &state)
		if queries != before || state.RetryAttempt != 0 || state.RetryMax != 0 {
			t.Fatalf("%s: queries %d->%d state=%+v", tc.name, before, queries, state)
		}
	}

	// Out-of-range attempt (> maximum) and future sample timestamp must be rejected.
	nextPayload = row(t0.Add(21*time.Second), 6, 5)
	state = proto.LiveToolState{Active: true}
	r.Apply(context.Background(), ports, home, pos, t0.Add(22*time.Second), &state)
	if state.RetryAttempt != 0 || state.RetryMax != 0 {
		t.Fatalf("attempt > maximum must not project: %+v", state)
	}

	// Target turn switch resets stamp/next and queries immediately; missing DB clears sample.
	if err := os.Remove(dbPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dbPath + "-wal"); err != nil {
		t.Fatal(err)
	}
	switched := pos
	switched.Turn = "0000abcd"
	state = proto.LiveToolState{Active: true}
	r.Apply(context.Background(), ports, home, switched, t0.Add(22*time.Second), &state)
	if state.RetryAttempt != 0 || state.RetryMax != 0 {
		t.Fatalf("missing db must clear sample: %+v", state)
	}
}

func TestRetryReaderBackwardClockAndNilGuards(t *testing.T) {
	var nilReader *codexdaemon.RetryReader
	state := proto.LiveToolState{Active: true}
	nilReader.Apply(context.Background(), codexdaemon.RetryPorts{}, "/h", codexdaemon.ActivityPosition{Thread: "t", Turn: "u"}, time.Now(), &state)

	var r codexdaemon.RetryReader
	r.Apply(context.Background(), codexdaemon.RetryPorts{}, "/h", codexdaemon.ActivityPosition{Thread: "t", Turn: "u"}, time.Now(), nil)
	r.Apply(context.Background(), codexdaemon.RetryPorts{}, "/h", codexdaemon.ActivityPosition{Thread: "t", Turn: "u"}, time.Now(), &state)

	home := t.TempDir()
	dbPath := filepath.Join(home, "logs_2.sqlite")
	if err := os.WriteFile(dbPath, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	t0 := time.Unix(1_700_000_000, 0).UTC()
	const thread, turn = "12345678-abcd", "abcdef13"
	var queries int
	var nextPayload string
	ports := codexdaemon.RetryPorts{
		NumberedDB: func(dir, prefix string) string {
			return codexdesktop.LatestDatabase(dir, prefix, filepath.Glob)
		},
		FileStamp: codexdesktop.FileStamp,
		Query: func(_ context.Context, _ string, _ string, into any) error {
			queries++
			if nextPayload == "" {
				return nil
			}
			return json.Unmarshal([]byte(nextPayload), into)
		},
		ValidID: nodeclient.ValidSessionID,
	}
	row := func(at time.Time, attempt, maximum int) string {
		return fmt.Sprintf(`[{"seconds":%d,"nanos":%d,"attempt":%d,"maximum":%d}]`, at.Unix(), at.Nanosecond(), attempt, maximum)
	}
	pos := codexdaemon.ActivityPosition{Thread: thread, Turn: turn, After: t0.Add(-2 * time.Hour)}
	nextPayload = row(t0, 1, 5)
	state = proto.LiveToolState{Active: true}
	r.Apply(context.Background(), ports, home, pos, t0, &state)
	if queries != 1 || state.RetryAttempt != 1 {
		t.Fatalf("initial apply: queries=%d state=%+v", queries, state)
	}

	// Simulate WAL update + backward wall-clock jump by 1 hour: Apply must not stall until old r.next.
	if err := os.WriteFile(dbPath+"-wal", []byte("wal-backstep"), 0o600); err != nil {
		t.Fatal(err)
	}
	back := t0.Add(-time.Hour)
	nextPayload = row(back, 2, 5)
	state = proto.LiveToolState{Active: true}
	r.Apply(context.Background(), ports, home, pos, back, &state)
	if queries != 2 || state.RetryAttempt != 2 {
		t.Fatalf("backward clock step stalled refresh: queries=%d state=%+v", queries, state)
	}
}
