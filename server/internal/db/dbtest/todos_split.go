package dbtest

// SplitTodosSQL moves an empty Manager database to the split to-do layout: todos becomes tasks and pt_items stands on
// its own. It is a fixture for the upgrade tests. The published step, which also moves the rows, does not exist yet.
const SplitTodosSQL = `
	ALTER TABLE todos RENAME TO tasks;
	ALTER TABLE tasks DROP COLUMN item_type;
	ALTER TABLE pt_items DROP CONSTRAINT pt_items_todo_id_fkey;
	ALTER TABLE pt_items RENAME COLUMN todo_id TO id;
	ALTER TABLE pt_handoff_receipts DROP CONSTRAINT pt_handoff_receipts_todo_id_fkey,
		ADD FOREIGN KEY (todo_id) REFERENCES pt_items ON DELETE CASCADE;
	ALTER TABLE todo_appointments DROP CONSTRAINT todo_appointments_todo_id_fkey,
		ADD FOREIGN KEY (todo_id) REFERENCES pt_items ON DELETE SET NULL;
	ALTER TABLE todo_imports RENAME COLUMN todo_id TO task_id;
	ALTER TABLE todo_imports ADD COLUMN item_id text REFERENCES pt_items ON DELETE SET NULL`
