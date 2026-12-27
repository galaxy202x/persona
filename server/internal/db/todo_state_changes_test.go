package db

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// stateChangesFixture is three to-dos with reviews, and their ids.
func stateChangesFixture(t *testing.T) (*DB, []string) {
	t.Helper()
	d, at := open(t), time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	ids := []string{"one", "two", "three"}
	for _, id := range ids {
		if err := d.CreateTodo(t.Context(), TodoRow{ID: id, Title: id, ItemType: ItemTypeTask, CreatedAt: at, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
		if err := d.PutTodoSupervision(t.Context(), TodoSupervisionRow{TodoID: id, Supervisor: "main", DoneWhen: []string{"It works"}, State: "accepted",
			Reviews: json.RawMessage(`[{"verdict":"rework"},{"verdict":"accepted"}]`), UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	return d, ids
}

// planStep is a step of a plan that ran, as EXPLAIN tells it.
type planStep struct {
	Condition string  `json:"One-Time Filter"`
	Rows      float64 `json:"Actual Rows"`
	Loops     float64 `json:"Actual Loops"`
	Plans     []planStep
}

// lastReviews is how many ledgers the plan took the last review of; none is no such step.
func (p planStep) lastReviews() (rows float64, found bool) {
	if strings.Contains(p.Condition, "k.id IS NULL") {
		return p.Rows * p.Loops, true
	}
	for _, child := range p.Plans {
		if rows, found = child.lastReviews(); found {
			return rows, true
		}
	}
	return 0, false
}

// The ledger of a to-do whose version is the known one is left alone, both by a plan made for the call and by the
// generic one a cached statement may switch to.
func TestKnownTodosReviewLedgersAreNotRead(t *testing.T) {
	d, ids := stateChangesFixture(t)
	ctx := t.Context()
	_, versions, err := d.ListTodoStateChanges(ctx, ids, nil)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `PREPARE todo_state_changes(text[], text[], text[]) AS `+todoStateChanges); err != nil {
		t.Fatal(err)
	}
	// A prepared statement outlives the transaction; the connection goes back to the pool.
	defer func() { _, _ = tx.Exec(ctx, `DEALLOCATE todo_state_changes`) }()
	list := func(values []string) string { return "'{\"" + strings.Join(values, `","`) + "\"}'" }
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = `+mode); err != nil {
			t.Fatal(err)
		}
		for known := range len(ids) + 1 {
			at := make([]string, len(ids))
			for i, id := range ids {
				at[i] = "changed since"
				if i < known {
					at[i] = versions[id]
				}
			}
			var raw []byte
			if err := tx.QueryRow(ctx, fmt.Sprintf(`EXPLAIN (ANALYZE, TIMING OFF, FORMAT JSON) EXECUTE todo_state_changes(%s, %s, %s)`, list(ids), list(ids), list(at)), pgx.QueryExecModeSimpleProtocol).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var plan []struct{ Plan planStep }
			if err := json.Unmarshal(raw, &plan); err != nil || len(plan) != 1 {
				t.Fatalf("%v: %s", err, raw)
			}
			if rows, found := plan[0].Plan.lastReviews(); !found || int(rows+0.5) != len(ids)-known {
				t.Errorf("%s with %d of %d known: %v ledgers read (step found: %v)\n%s", mode, known, len(ids), rows, found, raw)
			}
		}
	}
}

// A version names the write and the place of each of the three rows. A role that cannot see when the server's processes
// started could miss a crash that lost commits, so it gets none.
func TestTodoStateVersion(t *testing.T) {
	d, ids := stateChangesFixture(t)
	ctx := t.Context()
	if _, err := d.pool.Exec(ctx, `INSERT INTO todo_repository_sets (todo_id, revision) VALUES ($1, 1)`, ids[0]); err != nil {
		t.Fatal(err)
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	version := func() (version string) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT version FROM (`+todoStateChanges+`) AS changes(id, version)`, ids[:1], []string{}, []string{}).Scan(&version); err != nil {
			t.Fatal(err)
		}
		return version
	}
	var todo, supervision, repositories string
	if err := tx.QueryRow(ctx, `SELECT concat(t.xmin, t.ctid), concat(s.xmin, s.ctid), concat(r.xmin, r.ctid)
		FROM todos t, todo_supervision s, todo_repository_sets r WHERE t.id = $1 AND s.todo_id = $1 AND r.todo_id = $1`, ids[0]).Scan(&todo, &supervision, &repositories); err != nil {
		t.Fatal(err)
	}
	server, rows, _ := strings.Cut(version(), ";")
	if first, checkpointer, _ := strings.Cut(server, ","); first == "" || checkpointer == "" || rows != todo+";"+supervision+";"+repositories {
		t.Errorf("version %q;%q, want two starts and %q, %q, %q", server, rows, todo, supervision, repositories)
	}
	if _, err := tx.Exec(ctx, `SET LOCAL ROLE pg_read_all_data`); err != nil {
		t.Fatal(err)
	}
	if v := version(); v != "" {
		t.Errorf("a role that sees no server process got version %q", v)
	}
}

// EXPLAIN may repeat a child's expressions in the parent output. Check
// for a single basis projection below the comparisons, not text occurrences.
func TestTodoStateBasisProjectedOnce(t *testing.T) {
	d, ids := stateChangesFixture(t)
	type node struct {
		Kind   string `json:"Node Type"`
		Output []string
		Plans  []node
	}
	var projections func(node) int
	projections = func(n node) int {
		count := 0
		if n.Kind == "Result" && len(n.Output) == 1 && strings.HasPrefix(strings.TrimLeft(n.Output[0], "("), "jsonb_build_array(") {
			count++
		}
		for _, child := range n.Plans {
			count += projections(child)
		}
		return count
	}
	for name, query := range map[string]string{
		"list":   todoStateChanges,
		"direct": todoStateSelect + " WHERE t.id = ANY($1)",
	} {
		args := []any{ids}
		if name == "list" {
			args = append(args, []string{}, []string{})
		}
		var plan []struct{ Plan node }
		if err := d.pool.QueryRow(t.Context(), "EXPLAIN (VERBOSE, FORMAT JSON) "+query, args...).Scan(&plan); err != nil {
			t.Fatal(err)
		}
		if len(plan) != 1 || projections(plan[0].Plan) != 1 {
			t.Errorf("%s: expected one independent basis projection", name)
		}
	}
}
