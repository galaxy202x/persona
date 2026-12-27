package db

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const previousPointSQL = `SELECT c.machine_id,c.session_id,c.epoch,c.history,c.projection_version,c.revision,c.deleted_at IS NOT NULL,
	 coalesce(clear_floor.ordinal,0),clear_floor.seq_offset,clear_floor.updated_at,
	 root_item.ts,root_hist.updated_at,root_ns.updated_at,root_sv.seen_at,root_sv.last_user_msg_at
	 FROM logical_conversations c ` + logicalClearFloorJoin + logicalRootActivityJoins + ` WHERE (c.machine_id=$1 AND c.session_id=$2) OR EXISTS
	 (SELECT 1 FROM conversation_segments s WHERE s.logical_machine=c.machine_id AND s.logical_session=c.session_id AND s.machine_id=$1 AND s.session_id=$2)`

const previousWakeSQL = `SELECT DISTINCT ON (todo_id) ` + TodoBlockerColumns + `
		FROM todo_blockers WHERE wake_pending
		ORDER BY todo_id, resolved_at DESC, id DESC`

func TestPointAndWakeEquivalence(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	prepareLogicalSwitch(t, d)
	if err := d.AdoptConversation(ctx, "target-machine", "target-chat", "third", "test", "other"); !errors.Is(err, ErrConversationEpoch) {
		t.Fatalf("adoption through an existing alias returned %v", err)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := d.pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	// Compare all projected values and multiplicities, including the overlapping root and first segment.
	compare := func(before, after string, want int, args ...any) {
		t.Helper()
		var count, delta int
		err := d.pool.QueryRow(ctx, "WITH old_rows AS ("+before+"), new_rows AS ("+after+`),
			diff AS ((TABLE old_rows EXCEPT ALL TABLE new_rows) UNION ALL (TABLE new_rows EXCEPT ALL TABLE old_rows))
			SELECT (SELECT count(*) FROM new_rows), (SELECT count(*) FROM diff)`, args...).Scan(&count, &delta)
		if err != nil || delta != 0 || count != want {
			t.Fatalf("keys %v: got %d rows, want %d, differences %d, error %v", args, count, want, delta, err)
		}
	}
	exec(`UPDATE conversation_switches SET phase='accepted', request='{"direction_clear":{}}' WHERE operation_id='switch-one';
		INSERT INTO logical_conversations (machine_id,session_id,history) VALUES ('other','root-chat','other')`)
	compare(previousPointSQL, logicalPointSQL, 0, "absent", "root-chat")
	compare(previousPointSQL, logicalPointSQL, 1, "other", "root-chat")
	for _, deleted := range []bool{false, true} {
		if deleted {
			exec("UPDATE logical_conversations SET deleted_at=now() WHERE machine_id='root-machine'")
		}
		compare(previousPointSQL, logicalPointSQL, 1, "root-machine", "root-chat")
		compare(previousPointSQL, logicalPointSQL, 1, "target-machine", "target-chat")
		c, err := d.LogicalConversation(ctx, "target-machine", "target-chat")
		if err != nil || c == nil || c.MachineID != "root-machine" || c.Deleted != deleted || c.ClearFloorOrdinal != 2 ||
			c.ClearFloorSeq == nil || *c.ClearFloorSeq != 100 || c.ClearFloorAt == nil || len(c.Segments) != 2 {
			t.Fatalf("alias read: %+v, %v", c, err)
		}
	}
	// Even a conflicting pair inserted outside the adoption path must not acquire a new precedence rule.
	exec(`INSERT INTO logical_conversations (machine_id,session_id,history) VALUES ('target-machine','target-chat','conflict')`)
	compare(previousPointSQL, logicalPointSQL, 2, "target-machine", "target-chat")

	exec(`INSERT INTO todos(id,title) VALUES ('a','First'),('b','Second');
		INSERT INTO todo_blockers(id,todo_id,kind,target_ref,state,resolved_at,observed_at,wake_pending) VALUES
		('old','a','manual_wait','one','resolved',now()-interval '1 minute',NULL,true),
		('tie-a','a','manual_wait','two','satisfied',now(),now(),true),
		('tie-b','a','manual_wait','three','resolved',now(),NULL,true),
		('active','a','manual_wait','four','active',NULL,NULL,false),
		('retired','b','manual_wait','five','cancelled',now(),NULL,true),
		('acked','b','manual_wait','six','resolved',now()+interval '1 minute',NULL,false)`)
	compare(previousWakeSQL, pendingWakeSQL, 2)
	wakes, err := d.PendingTodoBlockerWakes(ctx)
	if err != nil || len(wakes) != 2 || wakes[0].ID != "tie-b" || wakes[0].State != TodoBlockerStateSatisfied || wakes[1].ID != "retired" {
		t.Fatalf("latest receipts: %+v, %v", wakes, err)
	}
	if err := d.AckTodoBlockerWake(ctx, wakes[0]); err != nil {
		t.Fatal(err)
	}
	compare(previousWakeSQL, pendingWakeSQL, 1)
}

func TestPointAndWakePlans(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO logical_conversations(machine_id,session_id,history)
			SELECT 'root', 'chat-'||n, 'history' FROM generate_series(1,4096) n;
		INSERT INTO conversation_segments(id,logical_machine,logical_session,ordinal,machine_id,session_id,engine,source_history,seq_offset,state)
			SELECT session_id,'root',session_id,1,'alias',session_id,'test','history',0,'active' FROM logical_conversations;
		INSERT INTO todos(id,title) VALUES ('task','Example');
		INSERT INTO todo_blockers(id,todo_id,kind,target_ref)
			SELECT 'edge-'||n,'task','manual_wait','target-'||n FROM generate_series(1,4096) n;
		UPDATE todo_blockers SET state='resolved',resolved_at=now(),wake_pending=true WHERE id='edge-1';
		ANALYZE logical_conversations;
		ANALYZE conversation_segments;
		ANALYZE todo_blockers`)
	exec("PREPARE old_point AS " + previousPointSQL)
	exec("PREPARE new_point AS " + logicalPointSQL)
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		exec("SET LOCAL plan_cache_mode = " + mode)
		for _, test := range []struct{ name, query, index string }{
			{"old point", "EXECUTE old_point('alias','chat-1')", ""},
			{"new point", "EXECUTE new_point('alias','chat-1')", "logical_conversations_pkey"},
			{"old wake", previousWakeSQL, ""},
			{"new wake", pendingWakeSQL, "todo_blockers_pending_wake_idx"},
		} {
			rows, err := tx.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+test.query)
			if err != nil {
				t.Fatal(err)
			}
			lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s %s: %s", mode, test.name, strings.Join(lines[:min(2, len(lines))], " "))
			if !strings.Contains(strings.Join(lines, "\n"), test.index) {
				t.Fatalf("missing %s in %v", test.index, lines)
			}
		}
	}
}
