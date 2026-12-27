package t3code

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"testing"
)

// t3codeProviderThreadsTable is the table of T3 Code 0.1.11's state database the bridge reads.
const t3codeProviderThreadsTable = `CREATE TABLE orchestration_v2_projection_provider_threads (
  provider_thread_id TEXT PRIMARY KEY, thread_id TEXT, owner_node_id TEXT, provider TEXT NOT NULL,
  provider_session_id TEXT, status TEXT NOT NULL, first_run_ordinal INTEGER, last_run_ordinal INTEGER,
  updated_at TEXT NOT NULL, payload_json TEXT NOT NULL, driver TEXT, provider_instance_id TEXT);`

// t3codeStateDBIn writes an empty T3 Code state database in dir and returns its path.
func t3codeStateDBIn(t *testing.T, dir string) string {
	t.Helper()
	db := filepath.Join(dir, StateDB)
	sqliteWrite(t, db, t3codeProviderThreadsTable)
	return db
}

// t3codeProviderThread adds a provider thread of app thread thread to db: run by driver (instance), running native
// session native ("" while T3 Code does not know it yet), over runs first to last.
func t3codeProviderThread(t *testing.T, db, thread, driver, instance, native string, first, last int) {
	t.Helper()
	ref := map[string]any{"driver": driver, "nativeId": nil, "strength": nil}
	if native != "" {
		ref["nativeId"], ref["strength"] = native, "strong"
	}
	payload, _ := json.Marshal(map[string]any{"driver": driver, "providerInstanceId": instance, "appThreadId": thread,
		"nativeThreadRef": ref, "status": "idle", "firstRunOrdinal": first, "lastRunOrdinal": last})
	id := fmt.Sprintf("provider-thread:%s:%s:%d", driver, thread, first)
	sqliteWrite(t, db, fmt.Sprintf(`INSERT INTO orchestration_v2_projection_provider_threads
  (provider_thread_id, thread_id, provider, status, first_run_ordinal, last_run_ordinal, updated_at, payload_json, driver, provider_instance_id)
  VALUES ('%s', '%s', '%s', 'idle', %d, %d, '2026-12-04T10:00:00.000Z', '%s', '%s', '%s');`,
		id, thread, driver, first, last, payload, driver, instance))
}

// The bridge reads which Claude session each thread runs from T3 Code's state database: the latest provider thread of
// each, when it is Claude's (a Claude instance of any name) and knows its session, and the sessions of its earlier Claude
// provider threads, newest first (#26214); when it is Codex's and names a Codex thread, that thread. It reads the database again only when a thread's latest run or status
// changes; one it cannot read names none, said once in the log.
func TestT3CodeClaudeSessionsFromTheStateDatabase(t *testing.T) {
	const a, b, d, e, s = "aaaaaaaa-0000-4000-8000-000000000001", "bbbbbbbb-0000-4000-8000-000000000002",
		"dddddddd-0000-4000-8000-000000000004", "eeeeeeee-0000-4000-8000-000000000005", "ffffffff-0000-4000-8000-000000000006"
	sqlite3WithJSON(t)
	dir := t.TempDir()
	db := t3codeStateDBIn(t, dir)
	t3codeProviderThread(t, db, "thr-1", "claudeAgent", "claudeAgent", a, 1, 2)
	t3codeProviderThread(t, db, "thr-2", "codex", "codex", "019ae000-0000-7000-8000-000000000002", 1, 1)
	t3codeProviderThread(t, db, "thr-3", "claudeAgent", "claudeAgent", s, 1, 1) // then moved to Codex: none
	t3codeProviderThread(t, db, "thr-3", "codex", "codex", "019ae000-0000-7000-8000-000000000003", 2, 4)
	t3codeProviderThread(t, db, "thr-4", "claudeAgent", "claudeAgent", "", 1, 1) // its first run: no session yet
	t3codeProviderThread(t, db, "thr-5", "claudeAgent", "work", e, 1, 1)         // a Claude instance of the user's own
	t3codeProviderThread(t, db, "thr-6", "claudeAgent", "claudeAgent", "not a session id", 1, 1)
	t3codeProviderThread(t, db, "thr-8", "codex", "work-codex", "019ae000-0000-7000-8000-000000000008", 1, 1) // a Codex instance of the user's own
	t3codeProviderThread(t, db, "thr-9", "codex", "codex", "", 1, 1)                                          // its first run: no thread yet
	t3codeProviderThread(t, db, "thr-10", "codex", "codex", "not a thread id", 1, 1)
	// thr-7 ran three Claude sessions (its first run rolled back, later a Codex run between them, one of them twice):
	// the latest is its conversation, the others earlier, newest first, each once.
	const x, y, z = "0a000000-0000-4000-8000-00000000000a", "0b000000-0000-4000-8000-00000000000b", "0c000000-0000-4000-8000-00000000000c"
	t3codeProviderThread(t, db, "thr-7", "claudeAgent", "claudeAgent", x, 1, 1)
	t3codeProviderThread(t, db, "thr-7", "claudeAgent", "claudeAgent", y, 2, 3)
	t3codeProviderThread(t, db, "thr-7", "codex", "codex", "019ae000-0000-7000-8000-000000000007", 4, 4)
	t3codeProviderThread(t, db, "thr-7", "claudeAgent", "claudeAgent", x, 5, 5)
	t3codeProviderThread(t, db, "thr-7", "claudeAgent", "claudeAgent", z, 6, 8)
	t3codeProviderThread(t, db, "thr-7", "claudeAgent", "claudeAgent", "", 0, 0) // never ran: no session

	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	newBridge := func(stateDB string) *t3codeBridge {
		br := newT3CodeBridge(nil, nil, logf)
		br.stateDB = stateDB
		return br
	}
	br := newBridge(db)
	threads := []t3codeThreadListed{
		{ThreadID: "thr-1", ProviderInstanceID: "claudeAgent", LatestRunID: "r2", Status: "completed"},
		{ThreadID: "thr-2", ProviderInstanceID: "codex", LatestRunID: "r1", Status: "completed"},
		{ThreadID: "thr-3", ProviderInstanceID: "codex", LatestRunID: "r4", Status: "completed"},
		{ThreadID: "thr-4", ProviderInstanceID: "claudeAgent", LatestRunID: "r1", Status: "starting"},
		{ThreadID: "thr-5", ProviderInstanceID: "work", LatestRunID: "r1", Status: "completed"},
		{ThreadID: "thr-6", ProviderInstanceID: "claudeAgent", LatestRunID: "r1", Status: "completed"},
		{ThreadID: "thr-7", ProviderInstanceID: "claudeAgent", LatestRunID: "r8", Status: "completed"},
		{ThreadID: "thr-8", ProviderInstanceID: "work-codex", LatestRunID: "r1", Status: "completed"},
		{ThreadID: "thr-9", ProviderInstanceID: "codex", LatestRunID: "r1", Status: "starting"},
		{ThreadID: "thr-10", ProviderInstanceID: "codex", LatestRunID: "r1", Status: "completed"},
	}
	ctx := context.Background()
	want := func(step string, got map[string]t3codeClaude, w map[string]t3codeClaude) {
		t.Helper()
		if !reflect.DeepEqual(got, w) {
			t.Fatalf("%s: %+v, want %+v", step, got, w)
		}
	}
	thr7 := t3codeClaude{session: z, earlier: []string{x, y}}
	// The Codex threads: thr-2's, thr-3's latest (it moved from Claude), thr-8's.
	codex := map[string]t3codeClaude{
		"thr-2": {codex: "019ae000-0000-7000-8000-000000000002"},
		"thr-3": {codex: "019ae000-0000-7000-8000-000000000003"},
		"thr-8": {codex: "019ae000-0000-7000-8000-000000000008"},
	}
	with := func(m map[string]t3codeClaude) map[string]t3codeClaude {
		maps.Copy(m, codex)
		return m
	}
	want("first read", br.claudeSessions(ctx, threads), with(map[string]t3codeClaude{"thr-1": {session: a}, "thr-5": {session: e}, "thr-7": thr7}))

	// A new run of thr-1 on a new Claude session, and thr-4's session known: not read again while the list is the same…
	t3codeProviderThread(t, db, "thr-1", "claudeAgent", "claudeAgent", b, 3, 3)
	sqliteWrite(t, db, `UPDATE orchestration_v2_projection_provider_threads SET payload_json =
  json_set(payload_json, '$.nativeThreadRef.nativeId', '`+d+`') WHERE thread_id = 'thr-4';`)
	want("the same list", br.claudeSessions(ctx, threads), with(map[string]t3codeClaude{"thr-1": {session: a}, "thr-5": {session: e}, "thr-7": thr7}))
	// …and read again once it says so: thr-1's latest run (its earlier session now named), thr-4's status.
	threads[0].LatestRunID, threads[0].Status = "r3", "running"
	threads[3].Status = "running"
	want("a new run", br.claudeSessions(ctx, threads), with(map[string]t3codeClaude{
		"thr-1": {session: b, earlier: []string{a}},
		"thr-4": {session: d},
		"thr-5": {session: e},
		"thr-7": thr7,
	}))

	// No thread listed: nothing read, none named.
	if got := br.claudeSessions(ctx, nil); got != nil {
		t.Fatalf("no thread: %v", got)
	}

	// A database it cannot read (gone, another schema): none named, and said once until a read works again.
	gone := newBridge(filepath.Join(dir, "missing", StateDB))
	if got := gone.claudeSessions(ctx, threads); got != nil {
		t.Fatalf("no database: %v", got)
	}
	threads[0].Status = "completed"
	if got := gone.claudeSessions(ctx, threads); got != nil || len(logs) != 1 {
		t.Fatalf("no database, again: %v, logs %q", got, logs)
	}
	other := filepath.Join(t.TempDir(), StateDB)
	sqliteWrite(t, other, `CREATE TABLE something_else (a TEXT);`)
	if got := newBridge(other).claudeSessions(ctx, threads); got != nil || len(logs) != 2 {
		t.Fatalf("another schema: %v, logs %q", got, logs)
	}
	if got := newBridge("").claudeSessions(ctx, threads); got != nil {
		t.Fatalf("no database known: %v", got)
	}
}

// A custom-named provider instance running the Codex driver (even one whose name mentions another agent)
// is still stamped agent="codex" once the state database reports its Codex provider thread.
func TestT3CodeCustomCodexProviderStampsCodexAgent(t *testing.T) {
	sqlite3WithJSON(t)
	const codexThread = "019ae000-0000-7000-8000-0000000000c1"
	f := newFakeT3Code(t)
	f.threads = []map[string]any{{
		"threadId": "thr-custom", "projectId": "proj-1", "title": "Custom Codex",
		"providerInstanceId": "claude-relay", "status": "idle", "latestRunId": "r1",
		"itemCount": 2, "updatedAt": "2026-12-04T10:00:00.000Z",
	}}
	h := startBridgeHost(t, f, nil)
	waitFor(t, "initial thread listed", func() bool {
		_, ok := h.sessions()["t3code-thr-custom"]
		return ok
	})
	st, ok := t3codeServerOf(t3codeHome())
	if !ok {
		t.Fatal("fake T3 Code server state not found")
	}
	sqliteWrite(t, st.stateDB, t3codeProviderThreadsTable)
	t3codeProviderThread(t, st.stateDB, "thr-custom", "codex", "claude-relay", codexThread, 1, 1)
	f.mu.Lock()
	f.threads[0]["latestRunId"] = "r2"
	f.mu.Unlock()
	waitFor(t, "custom Codex provider row stamped as codex", func() bool {
		return h.sessions()["t3code-thr-custom"].Agent == "codex"
	})
}
