package db

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A table that references todos, by a foreign key or only by a column's name, or a todos column, added later must be
// judged by todoOwnershipSQL or named here with why it is no evidence. Otherwise the storage split would drop it, or
// leave it pointing at a personal to-do, without a word.
//
// This test cannot see an id inside a JSON document. Such a reference has to be registered by hand: judge it in
// todoOwnershipSQL with a case in extendedOwnership, as task_plans.tasks is, when nothing else marks the to-do as a task.
func TestTodoOwnershipCoversTheSchema(t *testing.T) {
	personalTables := strings.Fields(`pt_items pt_handoff_receipts todo_imports todo_images todo_category_assignments
		todo_visuals todo_freshness_signals todo_reconcile_proposals`)
	personalColumns := strings.Fields(`id title notes project source inbox_item created_at updated_at
		done_at done_by done_reason reopened_at due_at due_date remind_at reminded_at priority someday_until restored_at
		owner_requested owner_priority_override direction_id conversation_id audience quiet seen_at auto_seen_undone
		review_at expires_at review_interval_sec lifecycle_state last_reviewed_at review_count state_revision reopen_epoch`)
	// Every to-do gets the first four. Checks allow the others only beside waiting_kind and execution_state.
	derivedColumns := strings.Fields(`direction_stored lifecycle close_reason state_legacy_basis
		waiting_on execution_ask_id execution_wait_actor execution_can_wait execution_wait_source execution_wait_ref execution_wake execution_wake_at`)

	// These name a to-do without a foreign key and drive no execution of it: logs, records kept beside one that is judged
	// (dispatch_wait_wake_outbox, project_todo_*), and notes of a conversation or a direction that mention it. A mention
	// may name a plain personal to-do, so it cannot make one a task. Where it is read only while its to-do exists, as
	// assistant_conversation_topics is, the split has to look in both tables. State that only a task has is no mention.
	mentions := strings.Fields(`agent_placements assistant_custody interactions model_routing supervision_triage todo_instance_events
		dispatch_wait_wake_outbox project_todo_adopt_evidence project_todo_followups project_todo_mappings project_todo_projections
		assistant_conversation_topics overview_outline_nodes todo_source_keys`)

	d := TodoInventoryReader(t, "")
	var tables, columns, named []string
	if err := d.QueryRow(t.Context(), `SELECT
		ARRAY(SELECT DISTINCT conrelid::regclass::text FROM pg_constraint WHERE contype = 'f' AND confrelid = 'todos'::regclass),
		ARRAY(SELECT attname::text FROM pg_attribute WHERE attrelid = 'todos'::regclass AND attnum > 0 AND NOT attisdropped),
		ARRAY(SELECT DISTINCT c.relname::text FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid
			WHERE c.relnamespace = current_schema()::regnamespace AND c.relkind IN ('r','p') AND a.attname ~ '(^|_)todo_id$|^task_id$'
			AND NOT EXISTS (SELECT FROM pg_constraint WHERE contype = 'f' AND conrelid = c.oid AND confrelid = 'todos'::regclass))`).
		Scan(&tables, &columns, &named); err != nil {
		t.Fatal(err)
	}
	if len(tables) == 0 || len(columns) == 0 || len(named) == 0 {
		t.Fatal("the schema has no to-dos")
	}
	judged := func(pattern string) bool { return regexp.MustCompile(pattern).MatchString(todoOwnershipSQL) }
	for _, table := range tables {
		if judged(`(FROM|JOIN) `+table+`\b`) == slices.Contains(personalTables, table) && table != "todo_appointments" {
			t.Errorf("%s must be either ownership evidence or a table personal to-dos have", table)
		}
	}
	for _, table := range named {
		if judged(`(FROM|JOIN) `+table+`\b`) == slices.Contains(mentions, table) {
			t.Errorf("%s names a to-do without a foreign key: judge it as ownership evidence or list it as a mention", table)
		}
	}
	for _, column := range columns {
		if !judged(`\bt\.`+column+`\b`) && !slices.Contains(personalColumns, column) && !slices.Contains(derivedColumns, column) {
			t.Errorf("todos.%s must be ownership evidence, a column personal to-dos keep, or a derived one", column)
		}
	}
}

// The integration stores no item_type: "task" would move its new to-dos from the personal list to the task list today.
// The split keeps them as tasks all the same, by the integration's own record.
func TestProjectTodoIsATaskForTheSplitOnly(t *testing.T) {
	f := ptDelivering(t)
	made := f.create(t, ptOpID(), 12, "synthetic twelve")
	if made.Created == nil || made.Created.ItemType != "" {
		t.Fatalf("created %+v", made.Created)
	}
	verdicts, err := ReadTodoOwnership(t.Context(), f.d)
	if err != nil || len(verdicts) != 1 {
		t.Fatalf("verdicts %+v, %v", verdicts, err)
	}
	if v := verdicts[0]; v.Owner != TodoOwnerTask || v.Category != TodoEvidenceExtended || v.Reason != "project_integration" {
		t.Errorf("verdict %+v", v)
	}
}
