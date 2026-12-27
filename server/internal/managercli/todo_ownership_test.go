package managercli

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
)

// tableVersions is every table's row count and a digest of its rows with their versions: any write changes it, one that
// stores the same values too.
func tableVersions(t *testing.T, d *db.DB) map[string]string {
	t.Helper()
	tables, err := d.Tables(t.Context())
	if err != nil || len(tables) == 0 {
		t.Fatalf("tables %v, %v", tables, err)
	}
	out := map[string]string{}
	for _, table := range tables {
		var version string
		if err := d.QueryRow(t.Context(), fmt.Sprintf(`SELECT count(*) || ' ' || COALESCE(md5(string_agg(r.xmin::text || r.ctid::text || r::text, ',' ORDER BY r.ctid)), '')
			FROM %q r`, table)).Scan(&version); err != nil {
			t.Fatal(table, err)
		}
		out[table] = version
	}
	return out
}

func TestTodoOwnershipCommandOnlyReads(t *testing.T) {
	ctx := context.Background()
	url := commandDatabase(t, db.ManagerSet)
	d, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, insert := range []string{
		`INSERT INTO todos (id, title, notes, item_type, origin) VALUES
			('todo_plain', 'SECRET title', 'SECRET notes', NULL, ''), ('todo_marked', 'SECRET', 'SECRET', 'personal', 'SECRET-chat'),
			('todo_task', 'SECRET', '', 'task', ''), ('todo_held', 'SECRET', '', NULL, ''), ('todo_booked', 'SECRET', '', 'task', '')`,
		`INSERT INTO todo_decisions (id, todo_id, question, choice, created_at) VALUES ('d', 'todo_held', 'SECRET?', 'SECRET', now())`,
		`INSERT INTO todo_appointments (installation, installed_at, external_ref, binding, approval_id, todo_id, title)
			VALUES ('SECRET', now(), 'SECRET', 'SECRET', 'SECRET', 'todo_booked', 'SECRET')`,
	} {
		if err := d.Transaction(ctx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, insert)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	commandHome(t, url)
	before := tableVersions(t, d)
	var out, stderr strings.Builder
	if err := todoOwnershipCommand(ctx, nil, &out, &stderr); err != nil {
		t.Fatal(err)
	}
	const counts = `to-dos 5: task 3, personal 1, blocked 1
marked personal but kept as a task: 1
a task by extended evidence only: 1

owner	category	reason	item_type	count
blocked	conflict	appointment_on_task	task	1
personal	none	no_task_evidence	unset	1
task	existing	item_type	task	1
task	existing	origin	personal	1
task	extended	decision	unset	1
`
	const items = `
owner	category	reason	item_type	todo_id	evidence
blocked	conflict	appointment_on_task	task	todo_booked	item_type
personal	none	no_task_evidence	unset	todo_plain	
task	existing	item_type	task	todo_task	item_type
task	existing	origin	personal	todo_marked	origin
task	extended	decision	unset	todo_held	decision
`
	if out.String() != counts+items || stderr.Len() != 0 {
		t.Errorf("printed:\n%s%s\nwant:\n%s", out.String(), stderr.String(), counts+items)
	}
	out.Reset()
	if err := todoOwnershipCommand(ctx, []string{"--summary"}, &out, &stderr); err != nil || out.String() != counts {
		t.Errorf("summary, %v:\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "SECRET") {
		t.Error("the report shows content")
	}
	if after := tableVersions(t, d); !maps.Equal(before, after) {
		t.Errorf("the check changed the database: %v, then %v", before, after)
	}
}

func TestAssistantTodoOwnershipIsACommand(t *testing.T) {
	assertAssistantCommandTakesNoArguments(t, "todo-ownership", "todo-ownership takes no arguments")
}
