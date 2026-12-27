package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// todosTableQuery is the to-do table where SQL names one: after a keyword that takes a table, later in a FROM list, as
// a column's qualifier in an expression, or handed to a catalog function.
var todosTableQuery = regexp.MustCompile(`(?i)\b(?:from|join|into|update|table|only|using|references|truncate|lock|on)\s+(?:only\s+)?(?:public\.)?"?todos\b"?(?:[\s,;()]|$)` +
	`|\bfrom\s[^;()]*,\s*(?:public\.)?"?todos\b"?(?:[\s,;()]|$)|\b(?:to_regclass|regclass)\s*\(?\s*'(?:public\.)?todos'|'(?:public\.)?todos'::regclass`)

// todosTableSQL is what makes a string SQL rather than a sentence, a route or a message about to-dos.
var todosTableSQL = regexp.MustCompile(`\b(?:SELECT|INSERT|UPDATE|DELETE|FROM|JOIN|TABLE|TRUNCATE|MERGE|COPY|select|insert into|delete from|to_regclass)\b`)

// todosTableSeeds are the programs outside internal/db that write rows of their own throwaway database: a soak test's
// seed is a fixture, like a _test.go file's.
var todosTableSeeds = []string{"scripts/fleetsoak"}

// todosTableName is any mention of the table in a string of internal/db, SQL or not: a bare name handed to a catalog
// query and a fragment of a FROM clause count too, in any case and with the public schema in front. A longer name
// (split-todos-storage) and an alias's column (has.todos) are something else.
var todosTableName = regexp.MustCompile(`(?i)(?:^|[^\w.\-/]|\bpublic\.)todos(?:$|[^\w\-/])`)

// todosTableLiterals are the places in internal/db that must spell the name, each with the exact text it may use once.
// The split changes what todosTable says. These have to keep meaning the table as it was before the split.
var todosTableLiterals = []struct{ file, text, why string }{
	{"internal/db/todo_table.go", "todos", "the one definition"},
	{"internal/db/manager_layout.go", "relname = 'todos') AS todos", "tells an unsplit database by its old table, so it cannot follow the constant to the new one"},
	{"internal/db/manager_layout.go", "target.relname IN ('todos', 'tasks', 'pt_items')", "finds foreign keys left on either layout, so it names both tables"},
	{"internal/db/managerdb.go", "to_regclass('todos')", "recognizes the manager's data in a database of any age, before it is migrated"},
	{"internal/db/dbtest/todos_split.go", "ALTER TABLE todos RENAME TO tasks", "a fixture that turns the old layout into the split one"},
}

// inTodosDB says whether a file is under internal/db.
func inTodosDB(rel string) bool { return under(rel, "internal/db") }

// isMigrationStep says whether a file of internal/db is a controlled migration step: published history that names each
// table as it was at that generation. The .sql migrations are not Go and are not read at all.
func isMigrationStep(rel string) bool {
	return strings.HasPrefix(rel, "internal/db/step_")
}

// todosTableQueries are the lines of f where a string, joined with + or not, queries the to-do table. In internal/db it
// is every string that names the table beyond what todosTableLiterals allows; used counts the allowances met.
func todosTableQueries(fset *token.FileSet, f *ast.File, rel string, used map[string]int) []int {
	var lines []int
	ast.Inspect(f, func(n ast.Node) bool {
		if field, ok := n.(*ast.Field); ok {
			field.Tag = nil // a JSON name is no table
		}
		e, ok := n.(ast.Expr)
		if !ok {
			return true
		}
		text, ok := joinedText(e)
		if !ok {
			return true
		}
		names := todosTableSQL.MatchString(text) && todosTableQuery.MatchString(text)
		if inTodosDB(rel) {
			for _, allowed := range todosTableLiterals {
				key := allowed.file + ": " + allowed.text
				if allowed.file == rel && used[key] == 0 && strings.Contains(text, allowed.text) {
					text = strings.Replace(text, allowed.text, "", 1)
					used[key]++
				}
			}
			names = todosTableName.MatchString(text)
		}
		if names {
			lines = append(lines, fset.Position(e.Pos()).Line)
		}
		return false // its parts were read as one string
	})
	return lines
}

// joinedText is a string literal, or a + chain that holds one, with a ? for each part that is no literal: a query
// split over several literals is read whole.
func joinedText(e ast.Expr) (string, bool) {
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		text, err := strconv.Unquote(e.Value)
		return text, err == nil
	case *ast.ParenExpr:
		return joinedText(e.X)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		left, okLeft := joinedText(e.X)
		right, okRight := joinedText(e.Y)
		if !okLeft {
			left = "?"
		}
		if !okRight {
			right = "?"
		}
		return left + right, okLeft || okRight
	}
	return "", false
}

// scanTodosTable names each production string that queries the to-do table without todosTable, as path:line under the
// module, and each allowance in todosTableLiterals that nothing uses.
func scanTodosTable(root string) (found, stale []string, err error) {
	used := map[string]int{}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if d.Name() == "testdata" || slices.Contains(todosTableSeeds, rel) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || isMigrationStep(rel) {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, line := range todosTableQueries(fset, f, rel, used) {
			found = append(found, rel+":"+strconv.Itoa(line))
		}
		return nil
	})
	for _, allowed := range todosTableLiterals {
		if key := allowed.file + ": " + allowed.text; used[key] == 0 {
			stale = append(stale, key)
		}
	}
	return found, stale, err
}

// TestTodosTableStaysInDB keeps the SQL of the to-do table in internal/db, and there one constant names the table, so
// the storage split (#34278) has one layer and one name to change.
func TestTodosTableStaysInDB(t *testing.T) {
	found, stale, err := scanTodosTable(serverDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range stale {
		t.Error(guardDiagnostic(t.Name(), text+" is allowed to spell the to-do table and is not there",
			"Remove or update its line in todosTableLiterals"))
	}
	for _, at := range found {
		if inTodosDB(at) {
			t.Error(guardDiagnostic(t.Name(), at+" spells the to-do table's name",
				"Name it with todosTable (internal/db/todo_table.go)"))
			continue
		}
		t.Error(guardDiagnostic(t.Name(), at+" queries the to-do table outside internal/db",
			"Move the query into a function of internal/db that names the table with todosTable, and call it"))
	}
}

func TestTodosTableGuardCatchesPlantedQueries(t *testing.T) {
	planted := map[string]string{
		"internal/a/plain.go":       "package a\nconst q = `SELECT id FROM todos WHERE id = $1`\n",
		"internal/a/lines.go":       "package a\nconst q = `UPDATE\n\ttodos AS t SET title = ''`\n",
		"internal/a/joined.go":      "package a\nvar cols = \"id\"\nvar q = \"SELECT \" + cols + \" FROM \" +\n\t\"todos t\"\n",
		"internal/a/nested.go":      "package a\nconst q = `SELECT EXISTS (SELECT 1 FROM todo_agents a JOIN todos t ON t.id = a.todo_id)`\n",
		"internal/a/list.go":        "package a\nconst q = `SELECT 1 FROM settings s, todos t`\n",
		"internal/a/insert.go":      "package a\nconst q = `INSERT INTO public.todos(id) VALUES ($1)`\n",
		"internal/a/catalog.go":     "package a\nconst q = `SELECT to_regclass('todos') IS NOT NULL`\n",
		"cmd/tool/main.go":          "package main\nfunc main() { run(`DELETE FROM todos`) }\n",
		"internal/db/query.go":      "package db\nconst q = `SELECT id FROM todos`\n",
		"internal/db/part.go":       "package db\nconst q = `todos t`\n",
		"internal/db/bare.go":       "package db\nvar q = columns(\"todos\", \"id\")\n",
		"internal/db/upper.go":      "package db\nconst q = `SELECT id FROM TODOS`\n",
		"internal/db/schema.go":     "package db\nconst q = `SELECT id FROM public.todos`\n",
		"internal/db/column.go":     "package db\nvar q = `UPDATE ` + todosTable + ` SET title = '' WHERE todos.id = $1`\n",
		"internal/db/sub/deep.go":   "package sub\nconst q = `SELECT id FROM todos`\n",
		"internal/db/todo_table.go": "package db\nconst todosTable = \"todos\"\nconst again = \"todos\"\n",
		"internal/db/managerdb.go":  "package db\nconst q = `SELECT to_regclass('todos') IS NOT NULL, (SELECT count(*) FROM todos)`\n",
		"internal/db/step_x.go":     "package db\nconst q = `ALTER TABLE todos RENAME TO tasks`\n",
		"internal/db/fine.go": "package db\n// FROM todos\ntype r struct { T []int `json:\"todos\"` }\n" +
			"var q = `SELECT id FROM ` + todosTable + ` t WHERE has.todos AND NOT HAS.TODOS`\nconst receipt = \"split-todos-storage\"\n",
		"internal/a/a_test.go":      "package a\nconst q = `SELECT id FROM todos`\n",
		"internal/a/testdata/x.go":  "package a\nconst q = `SELECT id FROM todos`\n",
		"scripts/fleetsoak/seed.go": "package main\nconst q = `INSERT INTO todos(id) VALUES ('a')`\n",
		"internal/a/fine.go": "package a\n// SELECT id FROM todos\nvar s = []string{`todos`, `/api/v1/todos`, `cannot read from todos: %v`,\n" +
			"\t`SELECT todo_id FROM todo_agents`, `SELECT 1 FROM todos_archive`, `SELECT key, 'todos' FROM settings`}\n",
	}
	root := t.TempDir()
	for name, src := range planted {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, stale, err := scanTodosTable(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"cmd/tool/main.go:2", "internal/a/catalog.go:2", "internal/a/insert.go:2", "internal/a/joined.go:3",
		"internal/a/lines.go:2", "internal/a/list.go:2", "internal/a/nested.go:2", "internal/a/plain.go:2",
		"internal/db/bare.go:2", "internal/db/column.go:2", "internal/db/managerdb.go:2", "internal/db/part.go:2",
		"internal/db/query.go:2", "internal/db/schema.go:2", "internal/db/sub/deep.go:2", "internal/db/todo_table.go:3",
		"internal/db/upper.go:2"}
	if !slices.Equal(got, want) {
		t.Errorf("planted queries\n got %v\nwant %v", got, want)
	} // The fixture has no layout query and no split fixture, so their allowances are unused.
	if len(stale) != 3 || !strings.HasPrefix(stale[0], "internal/db/manager_layout.go: ") || !strings.HasPrefix(stale[2], "internal/db/dbtest/") {
		t.Errorf("stale allowances %v", stale)
	}
}
