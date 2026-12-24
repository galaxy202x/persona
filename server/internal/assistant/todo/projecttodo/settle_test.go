package projecttodo

// What follows a committed write (memory, its registration, the refresh) when the request is cancelled in between, the
// database fails or it does not answer. Synthetic data on isolated databases.

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
)

// cancelInside serves next with a request that is cancelled right after the write it makes was committed and put into
// memory, before that is registered.
func cancelInside(h *fakeHost, next http.Handler) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		h.arm(cancel)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
	return mux
}

// listed fails unless the list answers with n members, and nothing of a write is left open.
func (e ptEnv) listed(t *testing.T, n int) {
	t.Helper()
	code, out := e.do(t, &e.reader, "GET", "/todos", nil)
	if code != 200 {
		t.Fatalf("list: %d %v", code, dig(out, "error", "code"))
	}
	if members := out["members"].([]any); len(members) != n {
		t.Fatalf("list: %d members, want %d", len(members), n)
	}
	if open := e.count(t, `SELECT count(*) FROM project_todo_followups WHERE state = 'pending'`); open != 0 {
		t.Fatalf("%d follow-up(s) left pending", open)
	}
}

func TestProjectTodoRequestCancelledAfterCommit(t *testing.T) {
	const op = "00000000-0000-4000-8000-000000000201"
	create := func(e ptEnv) map[string]any {
		return map[string]any{"op_id": op, "generation": e.scope.Generation, "source_type": "ledger-issue", "source_id": "91",
			"origin_ref": db.Sha256Hex([]byte("biz-91")), "title": "ninety-one"}
	}
	t.Run("create", func(t *testing.T) {
		e := ptSetup(t)
		cut := e
		cut.mux = cancelInside(e.h, e.mux)
		cut.do(t, &e.writer, "POST", "/todos", create(e))
		e.listed(t, 1)
	})
	for name, set := range map[string]map[string]any{"update": {"title": "changed"}, "complete": {"status": "done"}} {
		t.Run(name, func(t *testing.T) {
			e := ptSetup(t)
			id, inst := e.r2(t, op, "91", "ninety-one")
			cut := e
			cut.mux = cancelInside(e.h, e.mux)
			cut.do(t, &e.writer, "PATCH", "/todos/"+id, map[string]any{"op_id": "00000000-0000-4000-8000-000000000202", "generation": e.scope.Generation,
				"source_key": "ledger-issue:91", "instance_id": inst, "base_version": 1, "set": set})
			e.listed(t, 1)
			if e.h.effects != nil {
				t.Fatalf("the write's after-effects ran on a dead context: %v", e.h.effects)
			}
		})
	}
	t.Run("operation query", func(t *testing.T) {
		e := ptSetup(t)
		breakRegistration(t, e.h, e.d)
		e.do(t, &e.writer, "POST", "/todos", create(e))
		repairRegistration(t, e.d)
		cut := e
		cut.mux = cancelInside(e.h, e.mux)
		cut.do(t, &e.writer, "GET", "/ops/"+op+"?identity="+e.identity(t, op), nil)
		e.listed(t, 1)
	})
	t.Run("adopt", func(t *testing.T) {
		a := adoptSetup(t)
		a.adopt(t, cancelInside(a.h, a.mux))
		if code, out := a.do(t, &a.reader, "GET", "/preview", nil); code != 200 {
			t.Fatalf("preview: %d %v", code, dig(out, "error", "code"))
		}
		a.enable(t)
		a.listed(t, 1)
	})
}

// A registration the database refuses loses nothing: the to-do, its mapping and its operation are there, the list
// refuses rather than show a partial state, and asking for the operation completes it.
func TestProjectTodoRegistrationFails(t *testing.T) {
	const op = "00000000-0000-4000-8000-000000000211"
	e := ptSetup(t)
	breakRegistration(t, e.h, e.d)
	id, _ := e.r2(t, op, "92", "ninety-two")
	repairRegistration(t, e.d)
	e.pending(t, id)
	if code, out := e.do(t, &e.writer, "GET", "/ops/"+op+"?identity="+e.identity(t, op), nil); code != 200 || out["outcome"] != "created" {
		t.Fatalf("op query: %d %v", code, out)
	}
	e.listed(t, 1)
}

// An adopt has no operation to ask for and its rerun is a plain replay: only the next start completes it.
func TestProjectTodoAdoptRegistrationFails(t *testing.T) {
	a := adoptSetup(t)
	breakRegistration(t, a.h, a.d)
	id := a.adopt(t, a.mux)
	repairRegistration(t, a.d)
	if !slices.ContainsFunc(a.h.logs, func(l string) bool {
		return strings.HasPrefix(l, "project todo: projection ") && strings.Contains(l, "/adopt:ledger-issue:1: ")
	}) {
		t.Fatalf("the failed registration of an adopt is not logged: %q", a.h.logs)
	}
	if again := a.adopt(t, a.mux); again != id {
		t.Fatalf("adopt rerun: %s, want %s", again, id)
	}
	if code, out := a.do(t, &a.reader, "GET", "/preview", nil); code != 503 || dig(out, "error", "code") != "projection_pending" {
		t.Fatalf("preview before the restart: %d %v", code, out)
	}
	restarted := &fakeHost{d: a.d, rows: map[string]db.TodoRow{}}
	for _, r := range a.h.rows {
		restarted.rows[r.ID] = r
	}
	Recover(context.Background(), restarted)
	a.enable(t)
	a.listed(t, 1)
}

// A registration that gets no answer gives up by itself: the writer every to-do write needs is not held for long, and
// the operation query completes it once the database answers.
func TestProjectTodoRegistrationIsBounded(t *testing.T) {
	const op = "00000000-0000-4000-8000-000000000221"
	e := ptSetup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	var release func()
	e.h.arm(func() { release = holdRows(t, e.d, `SELECT 1 FROM project_todo_projections FOR UPDATE`) })
	timed := e
	timed.mux = http.NewServeMux()
	timed.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { e.mux.ServeHTTP(w, r.WithContext(ctx)) })
	start := time.Now()
	id, _ := timed.r2(t, op, "93", "ninety-three")
	took := time.Since(start)
	release()
	if took > 20*time.Second {
		t.Fatalf("the write held the to-do writer for %v", took)
	}
	e.pending(t, id)
	e.do(t, &e.writer, "GET", "/ops/"+op+"?identity="+e.identity(t, op), nil)
	e.listed(t, 1)
}

// pastLimit is longer than any single step after a commit may take on the database.
const pastLimit = 5500 * time.Millisecond

func wait(d time.Duration) { <-time.After(d) }

// A step before a registration that is slow by itself takes nothing from the registration's own time: with the database
// healthy, a write that answered 200 is listed.
func TestProjectTodoSlowStepsLeaveTheRegistrationItsTime(t *testing.T) {
	const op = "00000000-0000-4000-8000-000000000231"
	t.Run("refresh after a create", func(t *testing.T) {
		t.Parallel()
		e := ptSetup(t)
		e.h.refresh = func() { wait(pastLimit) }
		e.r2(t, op, "94", "ninety-four")
		e.listed(t, 1)
	})
	t.Run("memory of a create", func(t *testing.T) {
		t.Parallel()
		e := ptSetup(t)
		e.h.arm(func() { wait(pastLimit) })
		e.r2(t, op, "94", "ninety-four")
		e.listed(t, 1)
	})
	t.Run("memory of an adopt", func(t *testing.T) {
		t.Parallel()
		a := adoptSetup(t)
		a.h.arm(func() { wait(pastLimit) })
		a.adopt(t, a.mux)
		if code, out := a.do(t, &a.reader, "GET", "/preview", nil); code != 200 {
			t.Fatalf("preview: %d %v", code, dig(out, "error", "code"))
		}
	})
	t.Run("one follow-up of a completion", func(t *testing.T) { // it stays open; the others are recorded
		t.Parallel()
		e := ptSetup(t)
		id, inst := e.r2(t, op, "94", "ninety-four")
		var release func()
		e.h.refresh = func() {
			release = holdRows(t, e.d, `SELECT 1 FROM project_todo_followups WHERE kind = 'category_refresh' FOR UPDATE`)
		}
		e.do(t, &e.writer, "PATCH", "/todos/"+id, map[string]any{"op_id": "00000000-0000-4000-8000-000000000232", "generation": e.scope.Generation,
			"source_key": "ledger-issue:94", "instance_id": inst, "base_version": 1, "set": map[string]any{"status": "done"}})
		release()
		if n := e.count(t, `SELECT count(*) FROM project_todo_followups WHERE state = 'pending' AND kind <> 'category_refresh'`); n != 0 {
			t.Fatalf("%d other follow-up(s) left pending", n)
		}
	})
	t.Run("read of a recovery", func(t *testing.T) { // the row is read late, and then registered late
		t.Parallel()
		e := ptSetup(t)
		breakRegistration(t, e.h, e.d)
		id, _ := e.r2(t, op, "94", "ninety-four")
		repairRegistration(t, e.d)
		release := holdRows(t, e.d, `SELECT 1 FROM todos WHERE id = '`+id+`' FOR UPDATE`)
		time.AfterFunc(pastLimit*3/5, release)
		e.h.arm(func() {
			time.AfterFunc(pastLimit*3/5, holdRows(t, e.d, `SELECT 1 FROM project_todo_projections FOR UPDATE`))
		})
		e.do(t, &e.writer, "GET", "/ops/"+op+"?identity="+e.identity(t, op), nil)
		e.listed(t, 1)
	})
}

// At the start, one registration that gets no answer does not keep the ones after it from being completed.
func TestProjectTodoRecoverGoesOnPastOneThatHangs(t *testing.T) {
	const op = "00000000-0000-4000-8000-000000000241"
	e := ptSetup(t)
	breakRegistration(t, e.h, e.d)
	first, _ := e.r2(t, op, "95", "ninety-five")
	repairRegistration(t, e.d)
	breakRegistration(t, e.h, e.d)
	second, _ := e.r2(t, "00000000-0000-4000-8000-000000000242", "96", "ninety-six")
	repairRegistration(t, e.d)
	state := func(id string) (s string) {
		t.Helper()
		if err := e.d.QueryRow(context.Background(), `SELECT state FROM project_todo_projections WHERE todo_id = $1`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	release := holdRows(t, e.d, `SELECT 1 FROM todos WHERE id = '`+first+`' FOR UPDATE`)
	Recover(context.Background(), e.h)
	got := state(first) + ", " + state(second)
	release()
	if got != "pending, refresh_scheduled" {
		t.Fatalf("after the start: %s", got)
	}
	e.do(t, &e.writer, "GET", "/ops/"+op+"?identity="+e.identity(t, op), nil)
	e.listed(t, 2)
}

// A completion whose reply was lost before anything followed it: asking for the operation puts it into memory, runs its
// after-effects and records what each of them came to, as the write itself would have.
func TestProjectTodoOperationQueryRecoversACompletion(t *testing.T) {
	const op = "00000000-0000-4000-8000-000000000252"
	e := ptSetup(t)
	id, inst := e.r2(t, "00000000-0000-4000-8000-000000000251", "97", "ninety-seven")
	open, _ := e.h.row(id)
	marks := func() (s string) {
		t.Helper()
		if err := e.d.QueryRow(context.Background(), `SELECT string_agg(kind || '=' || state, ' ' ORDER BY kind) FROM project_todo_followups`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if code, out := e.do(t, &e.writer, "PATCH", "/todos/"+id, map[string]any{"op_id": op, "generation": e.scope.Generation, "source_key": "ledger-issue:97",
		"instance_id": inst, "base_version": 1, "set": map[string]any{"status": "done"}}); code != 200 {
		t.Fatalf("done: %d %v", code, out)
	}
	want := marks()
	if !strings.Contains(want, "todo_row_set=fulfilled") || !strings.Contains(want, "=manual") {
		t.Fatalf("follow-ups of a completion: %s", want)
	}
	// Back to the moment after the commit.
	execSQL(t, e.d, `UPDATE project_todo_followups SET state = 'pending'`)
	execSQL(t, e.d, `UPDATE project_todo_projections SET state = 'pending' WHERE op_key LIKE '%`+op+`'`)
	e.h.mu.Lock()
	e.h.rows[id] = open
	e.h.mu.Unlock()
	if code, out := e.do(t, &e.writer, "GET", "/ops/"+op+"?identity="+e.identity(t, op), nil); code != 200 {
		t.Fatalf("op query: %d %v", code, out)
	}
	if r, _ := e.h.row(id); r.DoneAt == nil {
		t.Fatal("the completion is not in memory")
	}
	if got := marks(); got != want {
		t.Fatalf("follow-ups after the query: %s, want %s", got, want)
	}
	e.listed(t, 1)
}

// holdRows keeps the rows query locks in a transaction of its own until release.
func holdRows(t *testing.T, d *db.DB, query string) (release func()) {
	t.Helper()
	held, stop, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- d.Transaction(context.Background(), func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), query)
			close(held)
			if err == nil {
				<-stop
			}
			return err
		})
	}()
	<-held
	return func() {
		close(stop)
		if err := <-ended; err != nil {
			t.Error(err)
		}
	}
}

// pending fails unless the created to-do is stored whole and only its registration is open.
func (e ptEnv) pending(t *testing.T, id string) {
	t.Helper()
	if n := e.count(t, `SELECT count(*) FROM todos t JOIN project_todo_mappings m ON m.todo_id = t.id JOIN project_todo_ops o ON o.source_key = m.source_key
		JOIN project_todo_projections p ON p.todo_id = t.id WHERE t.id = $1 AND o.outcome = 'created' AND p.state = 'pending'`, id); n != 1 {
		t.Fatalf("the committed write is not whole and pending: %d", n)
	}
	if code, out := e.do(t, &e.reader, "GET", "/todos", nil); code != 503 || dig(out, "error", "code") != "projection_pending" {
		t.Fatalf("list while pending: %d %v", code, out)
	}
}

func (e ptEnv) identity(t *testing.T, op string) (identity string) {
	t.Helper()
	if err := e.d.QueryRow(context.Background(), `SELECT op_identity FROM project_todo_ops WHERE op_id = $1`, op).Scan(&identity); err != nil {
		t.Fatal(err)
	}
	return identity
}

// breakRegistration makes the database refuse to register the next committed write; repairRegistration undoes it.
func breakRegistration(t *testing.T, h *fakeHost, d *db.DB) {
	t.Helper()
	h.arm(func() { execSQL(t, d, `ALTER TABLE project_todo_projections RENAME TO project_todo_projections_away`) })
}

func repairRegistration(t *testing.T, d *db.DB) {
	t.Helper()
	execSQL(t, d, `ALTER TABLE project_todo_projections_away RENAME TO project_todo_projections`)
}

func execSQL(t *testing.T, d *db.DB, q string) {
	t.Helper()
	if err := d.Transaction(context.Background(), func(tx pgx.Tx) error { _, err := tx.Exec(context.Background(), q); return err }); err != nil {
		t.Fatal(err)
	}
}

// adoptEnv is a frozen scope with one entry to adopt.
type adoptEnv struct {
	ptEnv
	freeze   db.FreezeRecord
	evidence string
}

func adoptSetup(t *testing.T) *adoptEnv {
	t.Helper()
	ctx := context.Background()
	h, mux, d := adminEnv(t)
	sc, err := d.CreateProjectTodoScope(ctx, "proj-synth", "ns-synth", ptTestManager, "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := d.IssueProjectTodoCredential(ctx, sc.ID, db.ProjectTodoReader, "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	reader, _, err := d.LookupProjectTodoCredential(ctx, db.Sha256Hex([]byte(token)), ptTestManager)
	if err != nil {
		t.Fatal(err)
	}
	f := db.FreezeRecord{FSha: db.Sha256Hex([]byte("ledger")), Entries: map[string]db.FreezeEntry{"1": {Sha: db.Sha256Hex([]byte("e1")), State: "open"}},
		A: []int{1}, X: []int{}, O: []int{}}
	if _, err := d.FreezeProjectTodoScope(ctx, sc.ID, f, db.ScopeSplitDigest(f.A, f.X, f.O), "owner-synth"); err != nil {
		t.Fatal(err)
	}
	return &adoptEnv{ptEnv: ptEnv{h: h, mux: mux, d: d, scope: sc, reader: reader}, freeze: f}
}

func (a *adoptEnv) adopt(t *testing.T, mux *http.ServeMux) string {
	t.Helper()
	code, out := adminDo(t, mux, "full", "POST", "/"+a.scope.ID+"/adopt", map[string]any{"key": "ledger-issue:1", "title": "entry one",
		"f_sha": a.freeze.FSha, "s_sha": db.ScopeSplitDigest(a.freeze.A, a.freeze.X, a.freeze.O)})
	if code != 200 {
		t.Fatalf("adopt: %d %v", code, out)
	}
	a.evidence = out["evidence_id"].(string)
	return dig(out, "result", "todo_id").(string)
}

func (a *adoptEnv) enable(t *testing.T) {
	t.Helper()
	ledger := map[string]any{"1": map[string]any{"ledger_entry_sha256": a.freeze.Entries["1"].Sha, "title": "entry one", "status": "open"}}
	seal := testSeal([]string{a.evidence}, 1)
	for _, step := range []struct {
		path string
		body map[string]any
	}{
		{"/verify", map[string]any{"ledger": ledger, "seal": seal}},
		{"/verify/1/approve", map[string]any{"report_sha": db.Sha256Hex([]byte("report"))}},
		{"/enable", map[string]any{"ledger": ledger, "f_sha": a.freeze.FSha, "seal": seal}},
	} {
		if code, out := adminDo(t, a.mux, "full", "POST", "/"+a.scope.ID+step.path, step.body); code != 200 {
			t.Fatalf("%s: %d %v", step.path, code, out)
		}
	}
}
