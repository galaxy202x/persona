package db

import (
	"fmt"
	"slices"
)

// ManagerLayout says how a Manager database stores personal to-dos and tasks. The zero value is an unknown layout, so
// a verdict nobody reached can never admit a database.
type ManagerLayout struct{ code string }

// ManagerUnsplit is one todos table for both, the layout of every database a published release has written.
func ManagerUnsplit() ManagerLayout { return ManagerLayout{"unsplit"} }

// ManagerSplit is a tasks table and a self-contained pt_items table, recorded by the split's own receipt.
func ManagerSplit() ManagerLayout { return ManagerLayout{"split"} }

// ManagerLayoutUnknown is any receipt this build cannot explain, or receipts that disagree with the tables.
func ManagerLayoutUnknown() ManagerLayout { return ManagerLayout{} }

func (l ManagerLayout) String() string {
	if l == ManagerLayoutUnknown() {
		return "unknown"
	}
	return l.code
}

// The split's identity is fixed before the step itself is published, so every build that can meet a split database
// recognizes the same receipt. No published catalog contains the step yet.
const (
	TodosSplitReceipt          = "split-todos-storage"
	TodosSplitGeneration int64 = 4
)

// managerCutoverReceipt is a generation-2 record accepted only beneath a Health claim. No release has written it.
const managerCutoverReceipt = "manager-cutover"

// todosTables is what the catalog shows of the split, read with the ledger in one statement.
type todosTables struct{ code string }

// todosTablesSQL reads the ledger's schema n. After the rename a foreign key left on the old rows follows them to tasks,
// so the split layout requires each personal table to reference exactly the tables it should.
const todosTablesSQL = `(SELECT CASE
		WHEN NOT has.todos AND has.tasks AND has.items AND NOT has.item_type AND has.targets =
			'pt_handoff_receipts>pt_items todo_appointments>pt_items todo_imports>pt_items todo_imports>tasks' THEN 'split'
		WHEN NOT has.tasks AND (has.todos OR NOT has.items) THEN 'unsplit'
		ELSE '' END
	FROM (SELECT
		EXISTS (SELECT FROM pg_catalog.pg_class WHERE relnamespace = n.oid AND relname = 'todos') AS todos,
		EXISTS (SELECT FROM pg_catalog.pg_class WHERE relnamespace = n.oid AND relname = 'tasks') AS tasks,
		EXISTS (SELECT FROM pg_catalog.pg_class WHERE relnamespace = n.oid AND relname = 'pt_items') AS items,
		EXISTS (SELECT FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
			WHERE c.relnamespace = n.oid AND c.relname = 'tasks' AND a.attname = 'item_type' AND NOT a.attisdropped) AS item_type,
		(SELECT string_agg(DISTINCT c.relname || '>' || target.relname, ' ' ORDER BY c.relname || '>' || target.relname)
			FROM pg_catalog.pg_constraint f JOIN pg_catalog.pg_class c ON c.oid = f.conrelid
			JOIN pg_catalog.pg_class target ON target.oid = f.confrelid
			WHERE f.contype = 'f' AND c.relnamespace = n.oid
			AND c.relname IN ('pt_items', 'pt_handoff_receipts', 'todo_imports', 'todo_appointments')
			AND target.relname IN ('todos', 'tasks', 'pt_items')) AS targets
	) has)`

// ManagerLayout decides whether the Manager's to-dos are split, from the dedicated receipt together with the tables.
// The generation alone proves nothing. steps is the catalog the caller runs with: a receipt of one of its steps is
// known, as are an exact Health claim and the synthetic floor of an old fresh installation.
func (l MigrationLedger) ManagerLayout(steps []ControlledMigration) ManagerLayout {
	track := ManagerMigrationTrack()
	split := todosSplit()
	health := MigrationReceipt{track, HealthAuthorityRollbackReceipt, HealthAuthorityDataGeneration}
	receipts := l.receipts[track]
	if !l.todosMatchReceipts() {
		return ManagerLayoutUnknown()
	}
	for _, r := range receipts {
		known := r == split || r == health ||
			r == MigrationReceipt{track, managerCutoverReceipt, 2} && slices.Contains(receipts, health) ||
			r.IsFreshInstallReceipt() && r.Generation < TodosSplitGeneration ||
			slices.ContainsFunc(steps, func(m ControlledMigration) bool { return m.receipt() == r })
		if !known {
			return ManagerLayoutUnknown()
		}
	}
	if slices.Contains(receipts, split) {
		return ManagerSplit()
	}
	return ManagerUnsplit()
}

func todosSplit() MigrationReceipt {
	return MigrationReceipt{ManagerMigrationTrack(), TodosSplitReceipt, TodosSplitGeneration}
}

// todosMatchReceipts reports whether the tables are the ones the split's receipt, or its absence, calls for.
func (l MigrationLedger) todosMatchReceipts() bool {
	if slices.Contains(l.receipts[ManagerMigrationTrack()], todosSplit()) {
		return l.todos.code == "split"
	}
	return l.todos.code == "unsplit"
}

// RequireKnownManagerLayout refuses a database whose layout is unknown, leaving it as it is for a person to inspect.
func (l MigrationLedger) RequireKnownManagerLayout(steps []ControlledMigration) error {
	if l.ManagerLayout(steps) != ManagerLayoutUnknown() {
		return nil
	}
	return fmt.Errorf("%w: %w: the Manager's receipts %v do not explain its to-do tables",
		ErrUnsupportedGeneration, ErrMigrationPrerequisite, l.Receipts(ManagerMigrationTrack()))
}
