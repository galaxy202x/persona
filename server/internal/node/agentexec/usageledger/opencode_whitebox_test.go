package usageledger

// White-box opencode SQLite query tests migrated verbatim from
// internal/node/usage_pi_opencode_test.go (#41307, W13-2D).

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/sqlitecli"
	"github.com/nwverse/persona/server/internal/tokenuse"
)

type ledgerOpencodeEnv struct {
	sqlite string
	db     string
}

func (e ledgerOpencodeEnv) DBPath() string { return e.db }

func (e ledgerOpencodeEnv) SQL(ctx context.Context, query string, into any) error {
	return sqlitecli.ReadJSON(ctx, e.sqlite, e.db, nil, into, query)
}

func (ledgerOpencodeEnv) FileStamp(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d", st.Size(), st.ModTime().UnixNano())
}

func (ledgerOpencodeEnv) Loggerf(string, ...any) {}

// opencode's steps are read from its database: the finished ones since the cutoff, then only the rows added since and
// the unfinished ones again; nothing while the database has not changed. The backfill reads a span by the steps' times.
func TestUsageOpencode(t *testing.T) {
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("no sqlite3:", err)
	}
	db := filepath.Join(t.TempDir(), "opencode.db")
	env := ledgerOpencodeEnv{sqlite: sqlite, db: db}
	sql := func(stmts ...string) {
		t.Helper()
		if out, err := exec.Command(sqlite, db, strings.Join(stmts, ";\n")).CombinedOutput(); err != nil {
			t.Fatalf("sqlite3: %v %s", err, out)
		}
	}
	now := time.Now().Truncate(time.Second)
	ms := func(t time.Time) int64 { return t.UnixMilli() }
	step := func(id string, at time.Time, done bool, in, out, reasoning int) string {
		completed := "null"
		if done {
			completed = fmt.Sprint(ms(at) + 500)
		}
		// SQL string literals stay single-quoted: sqlite3 builds with DQS disabled read Go's %q as an identifier.
		return fmt.Sprintf(`INSERT INTO session_message VALUES ('%s', 'ses_1', 'assistant', 0, %d, %d, json_object('model', json_object('id', 'model-o', 'providerID', 'p'), `+
			`'time', json_object('created', %d, 'completed', %s), 'tokens', json_object('input', %d, 'output', %d, 'reasoning', %d, 'cache', json_object('read', 100, 'write', 0))))`,
			id, ms(at), ms(at), ms(at), completed, in, out, reasoning)
	}
	sql(`CREATE TABLE session_message (id text PRIMARY KEY, session_id text NOT NULL, type text NOT NULL, seq integer NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL)`,
		`CREATE INDEX session_message_time_created_idx ON session_message (time_created)`,
		step("msg_old", now.Add(-30*time.Hour), true, 1, 1, 0), // before the window
		step("msg_1", now.Add(-time.Minute), true, 10, 20, 5),
		step("msg_2", now, false, 7, 0, 0), // under way
		`INSERT INTO session_message VALUES ('msg_u', 'ses_1', 'user', 1, `+fmt.Sprint(ms(now))+`, 0, '{}')`)
	ctx, cutoff := context.Background(), now.Add(-Window)
	q := NewOpencodeQuery()
	recs := q.Poll(ctx, env, cutoff)
	if len(recs) != 1 || recs[0].Key != "opencode:msg_1" || recs[0].Output != 25 || recs[0].CacheRead != 100 || recs[0].Session != "ses_1" {
		t.Fatalf("first poll = %+v", recs)
	}
	if recs := q.Poll(ctx, env, cutoff); recs != nil {
		t.Fatalf("unchanged database = %+v", recs)
	}
	sql(`UPDATE session_message SET data = json_set(data, '$.time.completed', `+fmt.Sprint(ms(now)+900)+`, '$.tokens.output', 3) WHERE id = 'msg_2'`,
		step("msg_3", now, true, 1, 2, 0))
	later := time.Now().Add(time.Minute) // the change as the file's time says it, whatever the clock's resolution
	if err := os.Chtimes(db, later, later); err != nil {
		t.Fatal(err)
	}
	recs = q.Poll(ctx, env, cutoff)
	if len(recs) != 2 || recs[0].Key != "opencode:msg_2" || recs[0].Output != 3 || recs[1].Key != "opencode:msg_3" {
		t.Fatalf("second poll = %+v", recs)
	}
	// Through the meter: the session's launcher, the agent.
	m := NewLiveMeter()
	m.LauncherOf = func(s string) string { return "launcher-of-" + s }
	for _, r := range NewOpencodeQuery().Poll(ctx, env, cutoff) {
		m.Add(&File{}, r, cutoff)
	}
	var total int64
	for k, b := range m.Buckets {
		if k.Agent != tokenuse.Opencode || k.Launcher != "launcher-of-ses_1" || k.Model != "model-o" {
			t.Fatalf("bucket %+v", k)
		}
		total += int64(b.Requests)
	}
	if total != 3 {
		t.Fatalf("requests %d, want 3", total)
	}
	// Each session's directory (#16530): none without a session table, while its usage is read all the same; with
	// one, read once for the sessions the rows name.
	if q.Dir("ses_1") != "" {
		t.Fatalf("dir without a session table = %q", q.Dir("ses_1"))
	}
	sql(`CREATE TABLE session (id text PRIMARY KEY, directory text NOT NULL)`, `INSERT INTO session VALUES ('ses_1', '/work/shop')`)
	withDirs := NewOpencodeQuery()
	if recs := withDirs.Poll(ctx, env, cutoff); len(recs) != 3 || withDirs.Dir("ses_1") != "/work/shop" {
		t.Fatalf("poll = %d records, dir %q", len(recs), withDirs.Dir("ses_1"))
	}
	// The backfill: a span by the steps' times; the earliest step.
	old, err := q.Between(ctx, env, now.Add(-31*time.Hour), now.Add(-29*time.Hour))
	if err != nil || len(old) != 1 || old[0].Key != "opencode:msg_old" {
		t.Fatalf("between = %+v, %v", old, err)
	}
	if first := q.First(ctx, env); first.UnixMilli() != ms(now.Add(-30*time.Hour)) {
		t.Fatalf("first = %v", first)
	}
	// No database: nothing, quietly.
	missing := ledgerOpencodeEnv{sqlite: sqlite, db: filepath.Join(t.TempDir(), "none.db")}
	if recs := NewOpencodeQuery().Poll(ctx, missing, cutoff); recs != nil || !NewOpencodeQuery().First(ctx, missing).IsZero() {
		t.Fatalf("without a database = %+v", recs)
	}
}

type fakeOpencodeEnv struct {
	db    string
	stamp string
	sqlFn func(ctx context.Context, query string, into any) error
}

func (e *fakeOpencodeEnv) DBPath() string { return e.db }
func (e *fakeOpencodeEnv) SQL(ctx context.Context, query string, into any) error {
	return e.sqlFn(ctx, query, into)
}
func (e *fakeOpencodeEnv) FileStamp(path string) string {
	if path == e.db {
		return e.stamp
	}
	return ""
}
func (*fakeOpencodeEnv) Loggerf(string, ...any) {}

// TestUsageOpencodeStateMachine exercises OpencodeQuery's stamp caching, pending-row re-polling,
// session directory lookup (including session -> session_v2 fallback), Between, First, and failure
// backoff without requiring an external sqlite3 binary.
func TestUsageOpencodeStateMachine(t *testing.T) {
	db := filepath.Join(t.TempDir(), "opencode.db")
	if err := os.WriteFile(db, []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	ms := now.UnixMilli()
	completed1 := ms + 500
	completed2 := ms + 900

	mkRow := func(rowID int64, id, sess string, created int64, completed *int64, in, out, reasoning, cacheRead int64) opencodeRow {
		var r opencodeRow
		r.RowID = rowID
		r.ID = id
		r.Session = sess
		r.Type = "assistant"
		r.Created = created
		r.Completed = completed
		r.Model = "model-o"
		r.Input = in
		r.Output = out
		r.Reasoning = reasoning
		r.CacheRead = cacheRead
		return r
	}

	var phase int
	var sqlCalls int
	env := &fakeOpencodeEnv{
		db:    db,
		stamp: "v1",
		sqlFn: func(_ context.Context, query string, into any) error {
			sqlCalls++
			switch {
			case strings.Contains(query, "FROM session WHERE"):
				return os.ErrNotExist // force fallback to session_v2
			case strings.Contains(query, "FROM session_v2 WHERE"):
				rows := into.(*[]struct {
					ID        string `json:"id"`
					Directory string `json:"directory"`
				})
				*rows = append(*rows, struct {
					ID        string `json:"id"`
					Directory string `json:"directory"`
				}{ID: "ses_1", Directory: "/work/shop"})
				return nil
			case strings.Contains(query, "min(time_created)"):
				rows := into.(*[]struct {
					First *int64 `json:"first"`
				})
				first := ms - 30*int64(time.Hour/time.Millisecond)
				*rows = append(*rows, struct {
					First *int64 `json:"first"`
				}{First: &first})
				return nil
			case strings.Contains(query, "time_created < "):
				rows := into.(*[]opencodeRow)
				*rows = append(*rows, mkRow(1, "msg_old", "ses_1", ms-30*int64(time.Hour/time.Millisecond), &completed1, 1, 1, 0, 0))
				return nil
			case phase == 0:
				rows := into.(*[]opencodeRow)
				*rows = append(*rows,
					mkRow(2, "msg_1", "ses_1", ms-60_000, &completed1, 10, 20, 5, 100),
					mkRow(3, "msg_2", "ses_1", ms, nil, 7, 0, 0, 0),
				)
				return nil
			case phase == 1:
				if !strings.Contains(query, "rowid IN (3)") || !strings.Contains(query, "rowid > 3") {
					t.Fatalf("second poll query did not re-check pending row 3 and advance past 3: %s", query)
				}
				rows := into.(*[]opencodeRow)
				*rows = append(*rows,
					mkRow(3, "msg_2", "ses_1", ms, &completed2, 7, 3, 0, 0),
					mkRow(4, "msg_3", "ses_1", ms, &completed2, 1, 2, 0, 0),
				)
				return nil
			default:
				return os.ErrInvalid
			}
		},
	}

	ctx, cutoff := context.Background(), now.Add(-Window)
	q := NewOpencodeQuery()
	recs := q.Poll(ctx, env, cutoff)
	if len(recs) != 1 || recs[0].Key != "opencode:msg_1" || recs[0].Output != 25 || recs[0].CacheRead != 100 || q.Dir("ses_1") != "/work/shop" {
		t.Fatalf("first poll = %+v dir=%q", recs, q.Dir("ses_1"))
	}
	callsAfterFirst := sqlCalls
	if recs := q.Poll(ctx, env, cutoff); recs != nil || sqlCalls != callsAfterFirst {
		t.Fatalf("unchanged stamp ran SQL (%d -> %d) or returned %+v", callsAfterFirst, sqlCalls, recs)
	}

	phase = 1
	env.stamp = "v2"
	recs = q.Poll(ctx, env, cutoff)
	if len(recs) != 2 || recs[0].Key != "opencode:msg_2" || recs[0].Output != 3 || recs[1].Key != "opencode:msg_3" {
		t.Fatalf("second poll = %+v", recs)
	}

	old, err := q.Between(ctx, env, now.Add(-31*time.Hour), now.Add(-29*time.Hour))
	if err != nil || len(old) != 1 || old[0].Key != "opencode:msg_old" {
		t.Fatalf("between = %+v, %v", old, err)
	}
	if first := q.First(ctx, env); first.UnixMilli() != ms-30*int64(time.Hour/time.Millisecond) {
		t.Fatalf("first = %v", first)
	}

	// Query failure triggers backoff so immediate retries do not hammer SQLite.
	phase = 2
	env.stamp = "v3"
	if recs := q.Poll(ctx, env, cutoff); recs != nil {
		t.Fatalf("failing poll returned %+v", recs)
	}
	callsAfterFail := sqlCalls
	env.stamp = "v4"
	if recs := q.Poll(ctx, env, cutoff); recs != nil || sqlCalls != callsAfterFail {
		t.Fatalf("backoff did not suppress immediate retry: calls %d -> %d", callsAfterFail, sqlCalls)
	}
}

func TestUsageOpencodeReadDirsRetriesAfterTransientSQLErrorAndNilGuards(t *testing.T) {
	var nilQ *opencodeQuery
	if nilQ.Dir("ses_1") != "" {
		t.Fatal("nil Dir must return empty")
	}
	if nilQ.Poll(context.Background(), nil, time.Now()) != nil {
		t.Fatal("nil Poll must return nil")
	}
	if recs, err := nilQ.Between(context.Background(), nil, time.Now().Add(-time.Hour), time.Now()); recs != nil || err != nil {
		t.Fatalf("nil Between = (%v, %v)", recs, err)
	}
	if !nilQ.First(context.Background(), nil).IsZero() {
		t.Fatal("nil First must return zero time")
	}
	qNilEnv := NewOpencodeQuery()
	if qNilEnv.Poll(context.Background(), nil, time.Now()) != nil {
		t.Fatal("Poll(nil env) must return nil")
	}
	if recs, err := qNilEnv.Between(context.Background(), nil, time.Now().Add(-time.Hour), time.Now()); recs != nil || err != nil {
		t.Fatalf("Between(nil env) = (%v, %v)", recs, err)
	}
	if !qNilEnv.First(context.Background(), nil).IsZero() {
		t.Fatal("First(nil env) must return zero time")
	}

	db := filepath.Join(t.TempDir(), "opencode.db")
	if err := os.WriteFile(db, []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	ms := now.UnixMilli()
	completed := ms + 500
	dirFail := true
	env := &fakeOpencodeEnv{
		db:    db,
		stamp: "v1",
		sqlFn: func(_ context.Context, query string, into any) error {
			switch {
			case strings.Contains(query, "FROM session WHERE"), strings.Contains(query, "FROM session_v2 WHERE"):
				if dirFail {
					return os.ErrDeadlineExceeded
				}
				rows := into.(*[]struct {
					ID        string `json:"id"`
					Directory string `json:"directory"`
				})
				*rows = append(*rows, struct {
					ID        string `json:"id"`
					Directory string `json:"directory"`
				}{ID: "ses_retry", Directory: "/work/recovered"})
				return nil
			default:
				rows := into.(*[]opencodeRow)
				var r opencodeRow
				r.RowID = 10
				r.ID = "msg_retry"
				r.Session = "ses_retry"
				r.Type = "assistant"
				r.Created = ms
				r.Completed = &completed
				r.Model = "model-o"
				r.Output = 12
				*rows = append(*rows, r)
				return nil
			}
		},
	}

	q := &opencodeQuery{}
	recs := q.Poll(context.Background(), env, now.Add(-Window))
	if len(recs) != 1 {
		t.Fatalf("first poll recs = %+v, want 1", recs)
	}
	if got := q.Dir("ses_retry"); got != "" {
		t.Fatalf("dir after transient SQL failure = %q, want empty", got)
	}

	// Next lookup after transient SQL error clears must retry and recover the directory.
	dirFail = false
	env.stamp = "v2"
	if _, err := q.Between(context.Background(), env, now.Add(-time.Hour), now.Add(time.Hour)); err != nil {
		t.Fatalf("Between failed: %v", err)
	}
	if got := q.Dir("ses_retry"); got != "/work/recovered" {
		t.Fatalf("dir after retry = %q, want /work/recovered", got)
	}

	// Wall-clock backward step leaving RetryAfter beyond max backoff must not stall Poll.
	q.FailCount = 1
	q.RetryAfter = time.Now().Add(2 * time.Hour)
	env.stamp = "v3"
	if got := q.Poll(context.Background(), env, now.Add(-Window)); len(got) != 1 {
		t.Fatalf("Poll after backward-clock RetryAfter returned %d recs, want 1", len(got))
	}
}
