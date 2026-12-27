package db_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
)

// ownershipCase is one to-do, {id}, and what the split decides about it. rows may add records and other to-dos.
type ownershipCase struct {
	id, rows string // id is "" for one made from the case's number
	owner    string
	category string
	evidence string // comma-separated, in the order judged
	reason   string // "" for the first evidence
}

const (
	ownershipScope = "pts_0123456789abcdef"
	ownershipLink  = `INSERT INTO task_links (id, task_id, kind, external_ref, created_at, updated_at, state, rejected_at) VALUES `
	ownershipDue   = `INSERT INTO todo_appointments (installation, installed_at, external_ref, binding, approval_id, todo_id, projected_todo_id, title, due_at, updated_at)
		VALUES ('slot', 'epoch', '{id}', '{id}', '{id}', '{id}', '{id}', 'Visit', 'epoch', 'epoch') ON CONFLICT DO NOTHING`
	ownershipInstance = `INSERT INTO project_todo_instances (todo_id, instance_id, scope_id, closed, tracked_digest, tracked_project, todo_created_at)
		VALUES ('{id}', 'pti_' || md5('{id}'), '` + ownershipScope + `', `
)

func ownershipPlan(state, tasks string) string {
	return `INSERT INTO task_plans (id, conversation, state, tasks) VALUES ('{id}', 'chat', '` + state + `', '[` + tasks + `]') ON CONFLICT DO NOTHING`
}

func setTodo(columns string) string { return `UPDATE todos SET ` + columns + ` WHERE id = '{id}'` }

// existingOwnership is the evidence taskapp.ClassifyTodo and its execution query know today.
var existingOwnership = []ownershipCase{
	{rows: setTodo(`item_type = 'task'`), evidence: "item_type"},
	{rows: setTodo(`item_type = 'task', due_date = 'epoch', priority = 'high'`), evidence: "item_type"},
	{rows: setTodo(`kind = 'task'`), evidence: "task_kind"},
	{rows: setTodo(`origin = 'conversation'`), evidence: "origin"},
	{rows: setTodo(`plan_id = 'plan', item_type = 'personal'`), evidence: "plan"},
	{rows: setTodo(`external_run = '{"source":"ci","run_id":"{id}"}'`), evidence: "external_run"},
	{rows: setTodo(`part_of = 'elsewhere'`), evidence: "parent"},
	{rows: setTodo(`after_ids = '{elsewhere}'`), evidence: "prerequisite"},
	{rows: setTodo(`waiting_kind = 'external', waiting_on = 'the vendor'`), evidence: "waiting"},
	{rows: `INSERT INTO todo_agents (todo_id, machine_id, session_id) VALUES ('{id}', 'box', '{id}') ON CONFLICT DO NOTHING`, evidence: "agent"},
	{rows: `INSERT INTO todo_agents (todo_id, machine_id, session_id, released_at) VALUES ('{id}', 'box', '{id}', 'epoch') ON CONFLICT DO NOTHING`, evidence: "agent"},
	{rows: `INSERT INTO task_brief_todos (todo_id, brief_id) VALUES ('{id}', 'brief') ON CONFLICT DO NOTHING`, evidence: "brief"},
	{rows: `INSERT INTO todo_supervision (todo_id, supervisor) VALUES ('{id}', 'main') ON CONFLICT DO NOTHING`, evidence: "supervision"},
	{rows: `INSERT INTO todo_supervision (todo_id, supervisor, done_when) VALUES ('{id}', ' ', '["Sent"]') ON CONFLICT DO NOTHING`, evidence: "supervision"},
	{rows: `INSERT INTO todo_repository_sets (todo_id, revision, repositories) VALUES ('{id}', 1, '[{"repo_id":"repo_example"}]') ON CONFLICT DO NOTHING`, evidence: "repository"},
	{rows: ownershipLink + `('{id}/issue', '{id}', 'issue', 'issue-1', 'epoch', 'epoch', 'confirmed', NULL)`, evidence: "confirmed_link"},
	{rows: ownershipLink + `('{id}/self', '{id}', 'issue', '{id}', 'epoch', 'epoch', 'confirmed', NULL)`, evidence: "confirmed_link"},
	{rows: ownershipLink + `('{id}/other', '{id}', 'personal_todo', 'elsewhere', 'epoch', 'epoch', 'confirmed', NULL)`, evidence: "confirmed_link"},
}

// extendedOwnership lists, one by one, where the split differs from today's rules: Go calls each a personal to-do.
var extendedOwnership = []ownershipCase{
	{rows: `INSERT INTO todos (id, title, part_of) VALUES ('{id}/child', 'Child', '{id}')`, evidence: "parent_of_task"},
	{rows: `INSERT INTO todos (id, title, after_ids) VALUES ('{id}/next', 'Next', ARRAY['{id}'])`, evidence: "prerequisite_of_task"},
	{rows: `INSERT INTO todos (id, title) VALUES ('{id}/blocked', 'Blocked');
		INSERT INTO todo_blockers (id, todo_id, kind, target_ref) VALUES ('{id}/blocked', '{id}/blocked', 'todo_done', '{id}')`, evidence: "prerequisite_of_task"},
	{rows: `INSERT INTO todos (id, title, merged_into) VALUES ('{id}/merged', 'Merged', '{id}')`, evidence: "merge_target"},
	{rows: `INSERT INTO todos (id, title, covered_by) VALUES ('{id}/covered', 'Covered', '{id}')`, evidence: "cover_target"},
	{rows: ownershipInstance + `false, repeat('0', 64), '', 'epoch') ON CONFLICT DO NOTHING`, evidence: "project_integration"},
	{rows: `INSERT INTO assistant_external_bindings (external_ref, target_kind, target_id) VALUES ('{"provider":"example"}', 'todo', '{id}')`, evidence: "external_source"},
	{rows: `INSERT INTO todo_decisions (id, todo_id, question, choice, created_at) VALUES ('{id}', '{id}', 'Which?', 'This', 'epoch')`, evidence: "decision"},
	{rows: `INSERT INTO decision_images (todo_id, evidence_id, mime, data) VALUES ('{id}', 'e', 'image/png', 'abc')`, evidence: "decision"},
	{rows: `INSERT INTO todo_blockers (id, todo_id, kind, target_ref) VALUES ('{id}/hold', '{id}', 'manual_wait', 'owner')`, evidence: "blocker"},
	{rows: `INSERT INTO todo_recovery_state (todo_id, machine_id, session_id, last_active_boot_epoch) VALUES ('{id}', 'box', 's', 'b')`, evidence: "recovery"},
	{rows: `INSERT INTO todo_recovery_session_state (todo_id, machine_id, session_id, last_active_boot_epoch) VALUES ('{id}', 'box', 's', 'b')`, evidence: "recovery"},
	{rows: `INSERT INTO todo_reports (todo_id, id, mime, data, size) VALUES ('{id}', 'r', 'text/html', 'abc', 3)`, evidence: "report"},
	{rows: `INSERT INTO todo_supervision (todo_id, supervisor, state) VALUES ('{id}', '', 'cancelled') ON CONFLICT DO NOTHING`, evidence: "review"},
	{rows: `INSERT INTO todo_history_segments (kind, todo_id, version, seq, position, payload, digest)
		VALUES ('review', '{id}', 1, 0, 1, '{}', sha256(convert_to('{}', 'UTF8')))`, evidence: "review"},
	{rows: `INSERT INTO todo_spaces (todo_id, machine_id, space) VALUES ('{id}', 'box', '{id}')`, evidence: "space"},
	{rows: `INSERT INTO todo_workspace_rules (todo_id, revision, rules) VALUES ('{id}', 1, '{}')`, evidence: "workspace"},
	{rows: `INSERT INTO workspace_naming_plans (operation_id, todo_id, plan) VALUES ('{id}', '{id}', '{}')`, evidence: "workspace"},
	{rows: `INSERT INTO task_workspace_operations (operation_id, todo_id, workspace_id, revision, record) VALUES ('{id}', '{id}', 'w', 1, '{}') ON CONFLICT DO NOTHING`, evidence: "workspace"},
	{rows: `INSERT INTO todos (id, title) VALUES ('{id}/op', 'Owns the operation');
		INSERT INTO task_workspace_operations (operation_id, todo_id, workspace_id, revision, record) VALUES ('{id}/op', '{id}/op', 'w', 1, '{}');
		INSERT INTO task_workspace_heads (todo_id, operation_id) VALUES ('{id}', '{id}/op')`, evidence: "workspace"},
	{rows: `INSERT INTO task_estimate_rounds (round_id, todo_id, brief_id, plan_id, dispatched_at, kind, read_only, role, tier, machine_id, repository)
		VALUES ('{id}', '{id}', 'brief', 'p', 'epoch', 'code', false, 'worker', 't', 'box', '')`, evidence: "estimate"},
	{rows: `INSERT INTO todo_repository_link_receipts (todo_id, seen_urls) VALUES ('{id}', '{https://example.com/pull/1}') ON CONFLICT DO NOTHING`, evidence: "repository_history"},
	{rows: `INSERT INTO todo_pr_followups (followup_id, todo_id, pr_url, supervisor, created_at) VALUES ('{id}', '{id}', 'https://example.com/pull/1', 'main', 'epoch')`, evidence: "pr_followup"},
	{rows: `INSERT INTO todo_context_handoffs (id, operation_id, todo_id) VALUES ('{id}', 'op', '{id}')`, evidence: "handoff"},
	{rows: `INSERT INTO matter_handoffs (todo_id) VALUES ('{id}')`, evidence: "handoff"},
	{rows: `INSERT INTO park_watches (todo_id, park_at, machine, command, condition, until_at, next_at) VALUES ('{id}', 'epoch', 'box', 'true', '{}', '1970-01-02', 'epoch')`, evidence: "watch"},
	{rows: `INSERT INTO todo_conditions (todo_id, condition, checked_at) VALUES ('{id}', '{"kind":"machine_disk"}', 'epoch')`, evidence: "condition"},
	{rows: `INSERT INTO matter_contracts (todo_id) VALUES ('{id}') ON CONFLICT DO NOTHING`, evidence: "open_contract"},
	{rows: `INSERT INTO todo_role_pipelines (todo_id, pipeline, updated_at) VALUES ('{id}', '{}', 'epoch')`, evidence: "role_pipeline"},
	{rows: `INSERT INTO supervised_jobs (id, supervisor_id, todo_id, title, probe_kind, probe_target, dedup_key) VALUES ('{id}', 'main', '{id}', 'Job', 'builtin', 't', '{id}')`, evidence: "supervised_job"},
	{rows: `INSERT INTO dispatch_wait_records (key, wait_id, todo_id, deadline, registered_at, updated_at, body) VALUES ('{id}', '{id}', '{id}', 'epoch', 'epoch', 'epoch', '{}')`, evidence: "dispatch_wait"},
	{rows: `INSERT INTO workflow_budgets (workflow_id, root_todo_id, scope_kind) VALUES ('todo:{id}', '{id}', 'todo_tree')`, evidence: "workflow_budget"},
	{rows: `INSERT INTO checkpoint_forks (id, machine_id, source_session_id, source_turn, candidate_session_id, state, parent_todo_id, record, updated_at)
		VALUES ('{id}', 'box', '{id}', 1, '{id}/fork', 'active', '{id}', '{}', 'epoch')`, evidence: "checkpoint_fork"},
	{rows: `INSERT INTO task_workspace_tasks (task_id, progress_summary, progress_state, progress_at) VALUES ('{id}', 'Half done', 'working', 'epoch')`, evidence: "workspace_progress"},
	{rows: `WITH line AS (INSERT INTO owner_utterances (at, channel, machine_id, session_id, item_id, text, source)
			VALUES ('epoch', 'persona', 'box', '{id}', '{id}', 'Do it', 'owner_app') RETURNING id)
		INSERT INTO task_workspace_utterances (utterance_id, task_id, attached_by, at) SELECT id, '{id}', 'owner', 'epoch' FROM line`, evidence: "owner_words"},
	// An owner or an extension proposes a plan on a plain to-do: only the plan names it until the plan starts.
	{rows: ownershipPlan("open", `{"reuse_todo":"{id}"}`), evidence: "plan_reference"},
	{rows: ownershipPlan("open", `{"reserved_todo_id":"{id}"}`), evidence: "plan_reference"},
	{rows: ownershipPlan("open", `{"title":"Other"},{"continues":"{id}"}`), evidence: "plan_reference"},
	{rows: ownershipPlan("open", `{"parent":"{id}"}`), evidence: "plan_reference"},
	{rows: ownershipPlan("open", `{"part_of":"{id}"}`), evidence: "plan_reference"},
	{rows: ownershipPlan("open", `{"after":["elsewhere","{id}"]}`), evidence: "plan_reference"},
	// The plan started its other tasks, and this one still waits for its permission.
	{rows: ownershipPlan("started", `{"todo_id":"elsewhere"},{"reuse_todo":"{id}","permission_deferred":true}`), evidence: "plan_reference"},
	{rows: ownershipPlan("started", `{"todo_id":"{id}","queue":{"key":"k"}}`), evidence: "plan_reference"},
	{rows: setTodo(`start_error = 'offline'`), evidence: "start_error"},
	{rows: setTodo(`execution_state = 'queued'`), evidence: "execution_state"},
	{rows: setTodo(`run_epoch = 1`), evidence: "execution_state"},
	{rows: setTodo(`responsible = '{"kind":"person","name":"Someone"}'`), evidence: "responsible"},
	{rows: setTodo(`thread = '{"channel":"c","chat_id":"g","thread_id":"{id}"}'`), evidence: "chat_thread"},
	{rows: setTodo(`require_accepted_after = true`), evidence: "accepted_prerequisites"},
	{rows: setTodo(`split_from = 'elsewhere'`), evidence: "split_from"},
	{rows: setTodo(`merged_into = 'elsewhere'`), evidence: "merged_into"},
	{rows: setTodo(`covered_by = 'elsewhere'`), evidence: "covered_by"},
}

// personalOwnership are records an ordinary personal to-do has, and empty ones: no evidence.
var personalOwnership = []ownershipCase{
	{},
	{rows: setTodo(`item_type = 'personal', due_at = 'epoch', remind_at = 'epoch', priority = 'high', someday_until = 'epoch'`)},
	{rows: setTodo(`source = '{"channel":"c","chat_id":"g","message_id":"m"}', inbox_item = 'inbox', conversation_id = 'chat', direction_id = 'd', direction_stored = true`)},
	{rows: setTodo(`done_at = 'epoch', lifecycle = 'closed', close_reason = 'user_done', execution_state = 'idle', reopen_epoch = 2`)},
	{rows: setTodo(`part_of = ''`) + `; INSERT INTO todo_supervision (todo_id, supervisor) VALUES ('{id}', '  ') ON CONFLICT DO NOTHING`},
	{rows: `INSERT INTO todo_repository_sets (todo_id, revision) VALUES ('{id}', 1) ON CONFLICT DO NOTHING;
		INSERT INTO todo_repository_link_receipts (todo_id, legacy_imported) VALUES ('{id}', true) ON CONFLICT DO NOTHING`},
	{rows: ownershipLink + `('{id}/offer', '{id}', 'issue', 'issue-2', 'epoch', 'epoch', 'suggested', NULL),
		('{id}/no', '{id}', 'issue', 'issue-3', 'epoch', 'epoch', 'rejected', 'epoch'),
		('{id}/me', '{id}', 'personal_todo', '{id}', 'epoch', 'epoch', 'confirmed', NULL)`},
	{rows: `INSERT INTO pt_items (todo_id, section) VALUES ('{id}', 'Reading') ON CONFLICT DO NOTHING;
		INSERT INTO todo_category_assignments (todo_id, category_source) VALUES ('{id}', 'manual');
		INSERT INTO todo_images (todo_id, id, position, mime, width, height, data) VALUES ('{id}', 'i', 0, 'image/png', 1, 1, 'abc')`},
	{rows: `INSERT INTO matter_contracts (todo_id, invariant_state) VALUES ('{id}', 'closed') ON CONFLICT DO NOTHING`},
	{rows: ownershipPlan("dismissed", `{"todo_id":"{id}","reuse_todo":"{id}","part_of":"{id}","after":["{id}"]}`)},
	{rows: ownershipPlan("open", `{"todo_id":"","after":[],"part_of":null},{"title":"{id}","distinct_from":[{"todo_id":"{id}"}]}`)},
	{rows: ownershipInstance + `true, NULL, '', 'epoch') ON CONFLICT DO NOTHING`},
	// The integration's to-do was deleted and another made with its id.
	{rows: ownershipInstance + `false, repeat('0', 64), '', '1999-01-01') ON CONFLICT DO NOTHING`},
	{rows: `INSERT INTO todos (id, title) VALUES ('{id}/was', 'Was blocked');
		INSERT INTO todo_blockers (id, todo_id, kind, target_ref, state) VALUES ('{id}/was', '{id}/was', 'todo_done', '{id}', 'cancelled')`},
	{rows: setTodo(`item_type = 'personal', due_at = 'epoch'`) + `;` + ownershipDue},
	// Logs of a past dispatch: an Agent taken off a to-do leaves these, and the to-do is personal again today.
	{rows: `INSERT INTO agent_placements (id, task_id, machine, session_id, started_at, decision) VALUES ('{id}', '{id}', 'box', 's', 'epoch', '{}');
		INSERT INTO model_routing (at, todo_id, profile_id, active, tier, candidate, of, launcher, reason) VALUES ('epoch', '{id}', 'p', true, 't', 0, 1, 'l', 'r');
		INSERT INTO supervision_triage (id, todo_id, recipient, signal, signal_key, title, detail, decision, reason, at)
			VALUES ('{id}', '{id}', 'main', 's', '{id}', 't', 'd', 'defer', 'r', 'epoch')`},
}

// specialOwnership are the system's own rows and the contradictions that block a split.
var specialOwnership = []ownershipCase{
	{id: "todo_ask_one", rows: setTodo(`item_type = 'personal'`), owner: db.TodoOwnerTask, category: "special", evidence: "question"},
	{id: "ask:one", owner: db.TodoOwnerTask, category: "special", evidence: "question"},
	{id: "todo_od_one", rows: setTodo(`origin = 'chat', part_of = 'elsewhere'`), owner: db.TodoOwnerTask, category: "special", evidence: "outside_decision,origin,parent"},
	{id: "todo_od_two", owner: db.TodoOwnerTask, category: "special", evidence: "outside_decision"},
	{rows: setTodo(`kind = 'concern', origin = 'chat'`), owner: db.TodoOwnerTask, category: "special", evidence: "concern,origin"},
	{rows: setTodo(`kind = 'goal'`), owner: db.TodoOwnerBlocked, category: "conflict", reason: "unknown_kind"},
	{rows: setTodo(`kind = 'goal', plan_id = 'plan'`), owner: db.TodoOwnerBlocked, category: "conflict", evidence: "plan", reason: "unknown_kind"},
	{rows: setTodo(`item_type = 'task'`) + `;` + ownershipDue, owner: db.TodoOwnerBlocked, category: "conflict", evidence: "item_type", reason: "appointment_on_task"},
	{rows: setTodo(`start_error = 'offline'`) + `;` + ownershipDue, owner: db.TodoOwnerBlocked, category: "conflict", evidence: "start_error", reason: "appointment_on_task"},
	{rows: setTodo(`item_type = 'personal', part_of = 'elsewhere'`) + `; INSERT INTO matter_contracts (todo_id) VALUES ('{id}')`,
		owner: db.TodoOwnerTask, category: "existing", evidence: "parent,open_contract"},
}

func writeOwnershipCase(b *strings.Builder, id string, rows ...string) {
	fmt.Fprintf(b, "INSERT INTO todos (id, title, created_at, updated_at) VALUES ('%s', 'Private title', 'epoch', 'epoch');\n", id)
	for _, r := range rows {
		if r != "" {
			b.WriteString(strings.ReplaceAll(r, "{id}", id) + ";\n")
		}
	}
}

// readOwnership runs the split's SQL and today's Go rules over the same rows and compares them row by row. The kind
// check is dropped first: it is NOT VALID, so an old database can hold what it refuses now.
func readOwnership(t *testing.T, fixture string) (map[string]db.TodoOwnership, map[string]taskapp.TodoClass) {
	t.Helper()
	d := db.TodoInventoryReader(t, `ALTER TABLE todos DROP CONSTRAINT todos_kind_check;
		INSERT INTO task_briefs (id, brief) VALUES ('brief', '{}');
		INSERT INTO project_todo_scopes (scope_id, project, namespace, active_binding_id, manager_id, scope_digest)
			VALUES ('`+ownershipScope+`', 'p', 'n', 'ptb_0123456789abcdef', 'm', repeat('0', 64));`+fixture)
	ctx := t.Context()
	verdicts, err := db.ReadTodoOwnership(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := d.ListTodos(ctx)
	if err != nil || len(rows) != len(verdicts) {
		t.Fatalf("%d verdicts for %d to-dos, %v", len(verdicts), len(rows), err)
	}
	var ids []string
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	captured, err := d.PersonalTodoDetails(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	execution, err := taskapp.PersonalTodoExecution(ctx, d, ids)
	if err != nil {
		t.Fatal(err)
	}
	byID, classes := map[string]db.TodoOwnership{}, map[string]taskapp.TodoClass{}
	for _, v := range verdicts {
		byID[v.TodoID] = v
	}
	has := func(v db.TodoOwnership, reasons ...string) bool {
		return slices.ContainsFunc(v.Evidence, func(r string) bool { return slices.Contains(reasons, r) })
	}
	for _, row := range rows {
		v, ok := byID[row.ID]
		if !ok {
			t.Fatalf("no verdict for %s", row.ID)
		}
		_, kept := captured[row.ID]
		class := taskapp.ClassifyTodo(row, kept, execution[row.ID])
		classes[row.ID] = class
		related := has(v, "agent", "brief", "supervision", "repository", "confirmed_link")
		if related != execution[row.ID] {
			t.Errorf("%s: related evidence %v, todoExecutionIDs %t", row.ID, v.Evidence, execution[row.ID])
		}
		system := has(v, "question", "concern")
		if system != (!class.HasTask() && !class.HasPersonal()) {
			t.Errorf("%s: evidence %v, ClassifyTodo %+v disagree on a system row", row.ID, v.Evidence, class)
		}
		existing := related || has(v, "item_type", "task_kind", "origin", "plan", "external_run", "parent", "prerequisite", "waiting")
		if !system && existing != class.HasTask() {
			t.Errorf("%s: existing evidence %v, ClassifyTodo %+v", row.ID, v.Evidence, class)
		}
	}
	return byID, classes
}

func TestTodoOwnershipMatchesTheGoRules(t *testing.T) {
	var all []ownershipCase
	add := func(list []ownershipCase, owner, category string) {
		for _, c := range list {
			if c.owner == "" {
				c.owner, c.category = owner, category
			}
			if c.id == "" {
				c.id = fmt.Sprintf("case-%02d", len(all))
			}
			if c.reason == "" {
				c.reason, _, _ = strings.Cut(c.evidence, ",")
			}
			if c.reason == "" {
				c.reason = "no_task_evidence"
			}
			all = append(all, c)
		}
	}
	add(existingOwnership, db.TodoOwnerTask, "existing")
	add(extendedOwnership, db.TodoOwnerTask, db.TodoEvidenceExtended)
	add(personalOwnership, db.TodoOwnerPersonal, "none")
	add(specialOwnership, "", "")
	var fixture strings.Builder
	for _, c := range all {
		writeOwnershipCase(&fixture, c.id, c.rows)
	}
	verdicts, classes := readOwnership(t, fixture.String())
	for _, c := range all {
		v := verdicts[c.id]
		if v.Owner != c.owner || v.Category != c.category || v.Reason != c.reason || strings.Join(v.Evidence, ",") != c.evidence {
			t.Errorf("%s: got %+v, want %s %s %s [%s]\n%s", c.id, v, c.owner, c.category, c.reason, c.evidence, c.rows)
		}
		if c.category == db.TodoEvidenceExtended {
			if classes[c.id].HasTask() || !classes[c.id].HasPersonal() {
				t.Errorf("%s: %s is no difference from the Go rules any more", c.id, c.evidence)
			}
			t.Logf("differs from the Go rules: %s", c.evidence)
		}
	}
}

// Many kinds of evidence on one row: the comparison in readOwnership holds for every mix, and the first one judged wins.
func TestTodoOwnershipMatchesTheGoRulesOnMixedRows(t *testing.T) {
	parts := slices.Concat(existingOwnership, extendedOwnership, personalOwnership)
	random := rand.New(rand.NewPCG(34278, 1))
	var fixture strings.Builder
	const rows = 400
	for i := range rows {
		id := fmt.Sprintf("%smix-%03d", []string{"", "", "", "", "", "todo_ask_", "ask:", "todo_od_"}[random.IntN(8)], i)
		var picked []string
		for _, p := range random.Perm(len(parts))[:random.IntN(5)] {
			picked = append(picked, parts[p].rows)
		}
		if random.IntN(12) == 0 {
			picked = append(picked, setTodo(`kind = 'concern'`))
		}
		writeOwnershipCase(&fixture, id, picked...)
	}
	verdicts, _ := readOwnership(t, fixture.String())
	owners := map[string]int{}
	for id, v := range verdicts {
		owners[v.Owner]++
		if (v.Owner == db.TodoOwnerPersonal) != (len(v.Evidence) == 0) {
			t.Errorf("%s: %+v", id, v)
		}
		if v.Owner == db.TodoOwnerTask && v.Reason != v.Evidence[0] {
			t.Errorf("%s: reason %s is not the first of %v", id, v.Reason, v.Evidence)
		}
	}
	if owners[db.TodoOwnerTask] == 0 || owners[db.TodoOwnerPersonal] == 0 || owners[db.TodoOwnerBlocked] == 0 {
		t.Errorf("the mix does not cover every owner: %v", owners)
	}
}
