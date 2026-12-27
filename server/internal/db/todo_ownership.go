package db

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// todoOwnershipSQL decides, for every row of todos, whether the storage split keeps it as a task or moves it to the
// personal to-dos (#34278, D1). It is the only implementation: the controlled migration can create its table AS this
// query, and its precheck reads the same rows. It takes no parameters and writes nothing.
//
// Evidence is collected in the order it is judged, by rank:
//
//	 1-9   special   questions, outside decisions and concerns: always tasks
//	10-29  existing  what taskapp.ClassifyTodo and todoExecutionIDs already call a task
//	30-    extended  what only the split has to respect: another to-do depends on the row, a kernel table holds a record
//	                 of it, or it fills a todos column that personal to-dos will not have
//
// A row with evidence is a task even when item_type says personal, and a row without any is personal. Only two
// contradictions block: a kind no release defines, and an appointment linked to a task.
//
// These are deliberately no evidence, because an ordinary personal to-do has them too:
//   - images, categories, Reminders imports, personal details, and links that are unconfirmed or point at the row itself
//   - generated views, freshness signals, reconcile proposals and closed matter contracts, which the split drops
//   - an empty supervision, repository set or repository link receipt
//   - lifecycle, close_reason, state_legacy_basis and direction_stored, which every to-do gets
//   - logs of a past dispatch, which outlive the Agent a to-do had, and notes that only mention it
//   - dismissed plans, which start nothing any more
const todoOwnershipSQL = `WITH evidence(todo_id, rank, reason) AS (
	SELECT t.id, field.rank, field.reason
	FROM ` + todosTable + ` t CROSS JOIN LATERAL (VALUES
		(1, 'question', starts_with(t.id, 'todo_ask_') OR starts_with(t.id, 'ask:')),
		(2, 'outside_decision', starts_with(t.id, 'todo_od_')),
		(3, 'concern', t.kind = 'concern'),

		(10, 'item_type', t.item_type = 'task'),
		(11, 'task_kind', t.kind = 'task'),
		(12, 'origin', t.origin <> ''),
		(13, 'plan', t.plan_id <> ''),
		(14, 'external_run', t.external_run IS NOT NULL),
		(15, 'parent', t.part_of <> ''),
		(16, 'prerequisite', cardinality(t.after_ids) > 0),
		(17, 'waiting', t.waiting_kind <> ''),

		(70, 'start_error', t.start_error <> ''),
		(71, 'execution_state', t.execution_state <> 'idle' OR t.run_epoch <> 0),
		(72, 'responsible', t.responsible IS NOT NULL),
		(73, 'chat_thread', t.thread IS NOT NULL),
		(74, 'accepted_prerequisites', t.require_accepted_after),
		(75, 'split_from', t.split_from <> ''),
		(76, 'merged_into', t.merged_into <> ''),
		(77, 'covered_by', t.covered_by <> '')
	) AS field(rank, reason, found)
	WHERE field.found

	UNION SELECT todo_id, 20, 'agent' FROM todo_agents
	UNION SELECT todo_id, 21, 'brief' FROM task_brief_todos
	UNION SELECT todo_id, 22, 'supervision' FROM todo_supervision WHERE btrim(supervisor) <> '' OR done_when <> '[]'
	UNION SELECT todo_id, 23, 'repository' FROM todo_repository_sets WHERE repositories <> '[]'
	UNION SELECT task_id, 24, 'confirmed_link' FROM task_links WHERE state = 'confirmed'
		AND NOT (kind = 'personal_todo' AND external_ref = task_id)

	UNION SELECT part_of, 30, 'parent_of_task' FROM ` + todosTable + ` WHERE part_of <> id
	UNION SELECT target.id, 31, 'prerequisite_of_task' FROM ` + todosTable + ` t CROSS JOIN LATERAL unnest(t.after_ids) AS target(id)
		WHERE target.id <> t.id
	UNION SELECT target_ref, 31, 'prerequisite_of_task' FROM todo_blockers
		WHERE kind = 'todo_done' AND state <> 'cancelled' AND target_ref <> todo_id
	UNION SELECT merged_into, 32, 'merge_target' FROM ` + todosTable + ` WHERE merged_into <> id
	UNION SELECT covered_by, 33, 'cover_target' FROM ` + todosTable + ` WHERE covered_by <> id

	UNION SELECT i.todo_id, 34, 'project_integration' FROM project_todo_instances i
		JOIN ` + todosTable + ` t ON t.id = i.todo_id AND t.created_at = i.todo_created_at WHERE NOT i.closed
	UNION SELECT todo_target, 35, 'external_source' FROM assistant_external_bindings WHERE todo_target IS NOT NULL

	UNION SELECT todo_id, 40, 'decision' FROM todo_decisions
	UNION SELECT todo_id, 40, 'decision' FROM decision_images
	UNION SELECT todo_id, 41, 'blocker' FROM todo_blockers
	UNION SELECT todo_id, 42, 'recovery' FROM todo_recovery_state
	UNION SELECT todo_id, 42, 'recovery' FROM todo_recovery_session_state
	UNION SELECT todo_id, 43, 'report' FROM todo_reports
	UNION SELECT todo_id, 44, 'review' FROM todo_supervision WHERE state <> '' OR round <> 0 OR reviews <> '[]'
	UNION SELECT todo_id, 44, 'review' FROM todo_history_segments WHERE todo_id IS NOT NULL
	UNION SELECT todo_id, 45, 'space' FROM todo_spaces
	UNION SELECT todo_id, 46, 'workspace' FROM todo_workspace_rules
	UNION SELECT todo_id, 46, 'workspace' FROM workspace_naming_plans
	UNION SELECT todo_id, 46, 'workspace' FROM task_workspace_operations
	UNION SELECT todo_id, 46, 'workspace' FROM task_workspace_heads
	UNION SELECT todo_id, 47, 'estimate' FROM task_estimate_rounds
	UNION SELECT todo_id, 48, 'repository_history' FROM todo_repository_link_receipts WHERE cardinality(seen_urls) > 0
	UNION SELECT todo_id, 49, 'pr_followup' FROM todo_pr_followups
	UNION SELECT todo_id, 50, 'handoff' FROM todo_context_handoffs
	UNION SELECT todo_id, 50, 'handoff' FROM matter_handoffs
	UNION SELECT todo_id, 51, 'watch' FROM park_watches
	UNION SELECT todo_id, 52, 'condition' FROM todo_conditions
	UNION SELECT todo_id, 53, 'open_contract' FROM matter_contracts WHERE invariant_state <> 'closed'

	-- These have no foreign key. The manager keeps acting on the to-do through each of them.
	UNION SELECT todo_id, 54, 'role_pipeline' FROM todo_role_pipelines
	UNION SELECT todo_id, 55, 'supervised_job' FROM supervised_jobs
	UNION SELECT todo_id, 56, 'dispatch_wait' FROM dispatch_wait_records
	UNION SELECT root_todo_id, 57, 'workflow_budget' FROM workflow_budgets
	UNION SELECT parent_todo_id, 58, 'checkpoint_fork' FROM checkpoint_forks
	UNION SELECT task_id, 59, 'workspace_progress' FROM task_workspace_tasks
	UNION SELECT task_id, 60, 'owner_words' FROM task_workspace_utterances

	-- A plan names to-dos only inside its JSON. A reused to-do carries nothing else until the plan starts, and none while
	-- its own task of a started plan waits for a permission.
	UNION SELECT ref.id, 61, 'plan_reference' FROM task_plans p
		CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(p.tasks) = 'array' THEN p.tasks ELSE '[]' END) AS task
		CROSS JOIN LATERAL (
			SELECT task->>key FROM unnest(ARRAY['todo_id', 'reuse_todo', 'reserved_todo_id', 'continues', 'parent', 'part_of']) AS key
			UNION ALL
			SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof(task->'after') = 'array' THEN task->'after' ELSE '[]' END)
		) AS ref(id)
		WHERE p.state IN ('open', 'started')
), judged AS (
	SELECT t.id, COALESCE(t.item_type, '') AS item_type, e.rank, COALESCE(e.reasons, '{}') AS reasons,
		CASE
			WHEN t.kind NOT IN ('', 'concern', 'task') THEN 'unknown_kind'
			WHEN e.rank IS NOT NULL AND EXISTS (SELECT FROM todo_appointments a WHERE a.todo_id = t.id) THEN 'appointment_on_task'
		END AS conflict
	FROM ` + todosTable + ` t LEFT JOIN (
		SELECT todo_id, min(rank) AS rank, array_agg(reason ORDER BY rank) AS reasons FROM evidence GROUP BY todo_id
	) e ON e.todo_id = t.id
)
SELECT id AS todo_id, item_type,
	CASE WHEN conflict IS NOT NULL THEN 'blocked' WHEN rank IS NULL THEN 'personal' ELSE 'task' END AS owner,
	CASE WHEN conflict IS NOT NULL THEN 'conflict' WHEN rank IS NULL THEN 'none' WHEN rank < 10 THEN 'special'
		WHEN rank < 30 THEN 'existing' ELSE 'extended' END AS category,
	COALESCE(conflict, reasons[1], 'no_task_evidence') AS reason,
	reasons AS evidence
FROM judged`

// What todoOwnershipSQL answers in owner and, for the rows a report counts apart, in category.
const (
	TodoOwnerTask     = "task"
	TodoOwnerPersonal = "personal"
	TodoOwnerBlocked  = "blocked"

	// TodoEvidenceExtended is a row only the extended evidence makes a task: it can be edited as a personal to-do today.
	TodoEvidenceExtended = "extended"
)

// TodoOwnership is the verdict on one to-do. It carries ids and reasons only, never a title or notes.
type TodoOwnership struct {
	TodoID   string
	ItemType string // as stored, "" for unset
	Owner    string
	Category string // special, existing, extended, none or conflict
	Reason   string // the first reason in the order judged, or what blocks the row
	Evidence []string
}

// ReadTodoOwnership judges every to-do in one read-only snapshot, blocked rows first, then by owner, reason and id.
func ReadTodoOwnership(ctx context.Context, d *DB) ([]TodoOwnership, error) {
	var out []TodoOwnership
	err := ReadSnapshot(ctx, d, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT todo_id, item_type, owner, category, reason, evidence FROM (`+todoOwnershipSQL+`) o
			ORDER BY owner, category, reason, todo_id COLLATE "C"`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowToStructByPos[TodoOwnership])
		return err
	})
	return out, err
}
