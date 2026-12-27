package lark

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The tables in the migration guide are the inventory. Keep just the
// vocabulary here. Neither an unsplit B-L12 nor the B-L14 deletion step
// can own live behavior. The last three own files that have no move scheduled here.
var migrationDomains = map[string]string{
	"A-L02":  "Command classification",
	"A-L03":  "CLI execution",
	"A-L04":  "Identity and login",
	"A-L05":  "Connector formats",
	"A-L06":  "Bot codecs",
	"A-L07":  "Sync algorithms",
	"B-L01":  "Inbox visibility",
	"B-L02":  "Addressed delivery",
	"B-L03":  "Incremental sync",
	"B-L04":  "Content and search",
	"B-L05":  "Sync bindings",
	"B-L06":  "Bot transport",
	"B-L07":  "Interaction receipts",
	"B-L08":  "Meeting sessions",
	"B-L09":  "Meeting records",
	"B-L10":  "Thread bindings",
	"B-L11":  "Workbench projections",
	"B-L12a": "Chat dispatch",
	"B-L12b": "Turn streaming",
	"B-L12c": "Push delivery",
	"B-L13":  "Provider activation",
	"CORE":   "Core policy and contracts",
	"ROOT":   "Root package direction",
	"LARKX":  "larkx direction",
}

var (
	// The bot and CLI ports are Lark's as well, though their packages are not named after it.
	larkName = regexp.MustCompile(`(?i)lark|feishu|botport|cliport`)
	// A table keeps its rows after its code moves, so each one needs an owner as well.
	larkTable = regexp.MustCompile(`(?i)create\s+table\s+(?:if\s+not\s+exists\s+)?"?(\w*(?:lark|feishu)\w*)`)
)

func declaredLarkOwners(t *testing.T) map[string]string {
	t.Helper()
	doc, err := os.ReadFile("../../../../docs/extensions/lark-migration-inventory.md")
	if err != nil {
		t.Fatal(err)
	}
	owners := map[string]string{}
	for i, line := range strings.Split(string(doc), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "| ") || strings.HasPrefix(line, "| Step ") || strings.HasPrefix(line, "| -") {
			continue
		}
		cols := strings.Split(strings.Trim(line, "| "), " | ")
		if len(cols) != 4 || migrationDomains[cols[0]] == "" {
			t.Fatalf("invalid inventory row or step at line %d: %s", i+1, line)
		}
		step, scope, items := cols[0], cols[1], cols[2]
		prefix := ""
		if strings.HasSuffix(scope, ".go") || strings.HasSuffix(scope, ".sql") {
			prefix = scope + "#"
		} else if scope != migrationDomains[step] {
			t.Errorf("line %d: %s must own %q, got %q", i+1, step, migrationDomains[step], scope)
		}
		for _, item := range strings.Split(items, ", ") {
			key := prefix + item
			if prev := owners[key]; prev != "" {
				t.Errorf("duplicate ownership of %s: %s and %s", key, prev, step)
			}
			owners[key] = step
		}
	}

	return owners
}

func TestLarkMigrationInventory(t *testing.T) {
	owners := declaredLarkOwners(t)
	// A row may name a directory's files by pattern. Its files still have exactly one owner each.
	patterns := map[string]bool{}
	for key := range owners {
		if strings.Contains(key, "*") && !strings.Contains(key, "#") {
			patterns[key] = false
			delete(owners, key)
		}
	}
	// Consume exactly once. A second registration fails even if it is identical.
	seen := map[string]bool{}
	check := func(key string) {
		listed := owners[key] != ""
		for p := range patterns {
			if ok, err := path.Match(p, key); err != nil {
				t.Fatalf("bad pattern %s: %v", p, err)
			} else if ok {
				if listed {
					t.Errorf("duplicate ownership of %s: pattern %s and another row", key, p)
				}
				listed, patterns[p] = true, true
			}
		}
		if seen[key] {
			t.Errorf("duplicate Lark registration: %s", key)
		} else if !listed {
			t.Errorf("missing Lark owner for %s in lark-migration-inventory.md", key)
		}
		seen[key] = true
		delete(owners, key)
	}
	// Walk source, including files excluded by build tags on this machine.
	for _, root := range []string{"internal", "extensions/lark"} {
		err := fs.WalkDir(os.DirFS("../../.."), root, func(src string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "testdata" {
				return fs.SkipDir
			}
			file := strings.TrimPrefix(strings.TrimPrefix(src, "internal/"), "modules/")
			if strings.HasPrefix(file, "db/migrations/") && strings.HasSuffix(src, ".sql") {
				return larkTables(src, func(table string) { check(file + "#" + table) })
			}
			if d.IsDir() || !strings.HasSuffix(src, ".go") || strings.HasSuffix(src, "_test.go") {
				return nil
			}
			composition := strings.HasPrefix(src, "internal/modules/all/")
			manager := strings.HasPrefix(src, "internal/extmgr/")
			module := strings.HasPrefix(src, "internal/modules/lark/") || root == "extensions/lark"
			if !composition && !manager && !module {
				// Elsewhere the file's name decides: Core code that only calls a Lark port is not listed.
				if larkName.MatchString(file) || strings.HasPrefix(file, "assistant/bot_") {
					check(file)
				}
				return nil
			}
			f, err := parser.ParseFile(token.NewFileSet(), "../../../"+src, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			switch {
			case composition && file != "all/lark.go" && file != "all/node/lark.go":
				if importsLark(f) || strings.HasPrefix(d.Name(), "lark") {
					t.Errorf("unexpected Lark composition root %s: keep one registration per port", src)
				}
				return nil
			case manager && !managerServesLark(file, f):
				return nil
			}
			file = strings.TrimPrefix(file, "lark/")
			check(file)
			larkEntries(f, file, func(name string) { check(file + "#" + name) })
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for key, step := range owners {
		t.Errorf("stale Lark ownership: %s has no source for %s", step, key)
	}
	for p, used := range patterns {
		if !used {
			t.Errorf("stale Lark ownership: no source matches %s", p)
		}
	}
}

// larkTables reports the Lark tables a migration creates.
func larkTables(src string, add func(string)) error {
	sql, err := os.ReadFile("../../../" + src)
	if err != nil {
		return err
	}
	for _, m := range larkTable.FindAllStringSubmatch(string(sql), -1) {
		add(m[1])
	}
	return nil
}

// managerServesLark says whether a file of the extension manager holds a part of Lark, whatever the file is called:
// by its name, by importing a Lark port or contract, by declaring something named after Lark or with a parameter,
// result or field of a type that is, or by taking part in the takeover of the hub's old "lark" ID. Types are matched as
// written, and those only used inside a function body do not count.
func managerServesLark(file string, f *ast.File) bool {
	if larkName.MatchString(file) || strings.HasPrefix(path.Base(file), "bots") || strings.HasPrefix(path.Base(file), "bot_") {
		return true
	}
	for _, imp := range f.Imports {
		pkg := strings.Trim(imp.Path.Value, "\"`")
		if strings.Contains(pkg, "/persona/server/") && larkName.MatchString(path.Base(pkg)) {
			return true
		}
	}
	found := false
	for _, decl := range f.Decls {
		ast.PreorderStack(decl, nil, func(n ast.Node, parents []ast.Node) bool {
			switch x := n.(type) {
			case *ast.Field:
				inBody := slices.ContainsFunc(parents, func(p ast.Node) bool { _, ok := p.(*ast.BlockStmt); return ok })
				found = found || !inBody && larkName.MatchString(types.ExprString(x.Type))
			case *ast.FuncDecl:
				found = found || larkName.MatchString(x.Name.Name)
			case *ast.TypeSpec:
				found = found || larkName.MatchString(x.Name.Name)
			case *ast.ValueSpec:
				_, top := decl.(*ast.GenDecl)
				found = found || top && slices.ContainsFunc(x.Names, func(id *ast.Ident) bool { return larkName.MatchString(id.Name) })
				found = found || top && slices.ContainsFunc(x.Values, listsLarkID)
			case *ast.Ident:
				found = found || x.Name == "MigratableConnectors"
			}
			return !found
		})
	}
	return found
}

// listsLarkID says whether a package-level value names the old ID, as the lists of IDs a plugin may take over do.
func listsLarkID(v ast.Expr) bool {
	found := false
	ast.Inspect(v, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Value == `"lark"` {
			found = true
		}
		return !found
	})
	return found
}

// A manager file counts by what it holds, so one with a neutral name cannot slip past the inventory.
func TestLarkInventorySeesManagerFiles(t *testing.T) {
	for _, c := range []struct {
		file, body string
		want       bool
	}{
		{"extmgr/bots_new.go", ``, true},
		{"extmgr/bot_new.go", ``, true},
		{"extmgr/collab_lark_new.go", ``, true},
		{"extmgr/larkxdm/new.go", ``, true},
		{"extmgr/new.go", `import _ "github.com/nwverse/persona/server/internal/botport"`, true},
		{"extmgr/new.go", `import _ "github.com/nwverse/persona/server/internal/larksyncwire"`, true},
		{"extmgr/new.go", `func (m *Manager) sendFeishu() {}`, true},
		{"extmgr/new.go", `type larkState struct{}`, true},
		{"extmgr/new.go", `var takenOver = []string{"lark"}`, true},
		{"extmgr/new.go", `func f() { use(connector.MigratableConnectors) }`, true},
		{"extmgr/new.go", `func rules(raw []byte) ([]proto.LarkRule, error) { return nil, nil }`, true},
		{"extmgr/new.go", `func (m *Manager) take(turn assistantwire.LarkxDMGuestTurn) {}`, true},
		{"extmgr/new.go", `type host interface { Call(assistantwire.LarkxDMGuestTurn) error }`, true},
		{"extmgr/new.go", `type state struct { rules map[string][]proto.LarkRule }`, true},
		{"extmgr/robots.go", `func f() { larkLocal := g("lark"); use(larkLocal) }`, false},
		{"extmgr/new.go", `func f() { var r proto.LarkRule; g := func(proto.LarkRule) {}; type local struct{ r proto.LarkRule }; g(r) }`, false},
		{"extmgr/new.go", `import _ "example.com/larkspur"`, false},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), c.file, "package extmgr\n"+c.body, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		if got := managerServesLark(c.file, f); got != c.want {
			t.Errorf("%s with %q: listed = %v, want %v", c.file, c.body, got, c.want)
		}
	}
}

func importsLark(f *ast.File) bool {
	for _, imp := range f.Imports {
		pkg := strings.Trim(imp.Path.Value, "\"`")
		if strings.Contains(pkg, "/modules/lark/") {
			return true
		}
		switch path.Base(pkg) {
		case "lark", "larkhost", "larkgateport", "cliport", "botport":
			return true
		}
	}
	return false
}

func larkEntries(f *ast.File, file string, add func(string)) {
	root := strings.HasPrefix(file, "all/")
	// Every function of a lark* host adapter is an entry. The manager's other files are owned whole, and only their
	// Lark routes are listed one by one.
	adapter := strings.HasPrefix(file, "extmgr/lark") && path.Dir(file) == "extmgr"
	shared := strings.HasPrefix(file, "extmgr/") && !adapter
	// Only the event switch in bots_chat.go belongs to this inventory.
	dispatch := map[string]string{
		"extmgr/bots_chat.go":          "botEventFrom",
		"card_actions.go":              "botCardAction",
		"connector/larkcli/larkcli.go": "Call",
	}
	ast.PreorderStack(f, nil, func(n ast.Node, parents []ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncDecl:
			if x.Name.Name == dispatch[file] {
				larkDispatchCases(x, add)
			}
			if shared {
				return true
			}
			if adapter || x.Name.IsExported() || x.Name.Name == "init" {
				name := x.Name.Name
				if x.Recv != nil {
					name = strings.TrimPrefix(types.ExprString(x.Recv.List[0].Type), "*") + "." + name
				}
				add(name)
			}
		case *ast.CallExpr:
			name := types.ExprString(x.Fun)
			switch {
			case shared && (!strings.HasSuffix(name, ".HandleFunc") || !larkName.MatchString(types.ExprString(x.Args[0]))):
			case len(x.Args) > 0 && (strings.HasSuffix(name, ".HandleFunc") || strings.HasSuffix(name, ".Handle")):
				add(name + "(" + types.ExprString(x.Args[0]) + ")")
			case strings.HasSuffix(name, ".Provide"), strings.HasSuffix(name, ".AddHubRoute"), strings.HasSuffix(name, ".Register"):
				add(name)
			case root && !strings.HasSuffix(name, ".Info"):
				// Factory bodies can call the same constructor in alternative branches.
				inFactory := slices.ContainsFunc(parents, func(p ast.Node) bool {
					_, ok := p.(*ast.FuncLit)
					return ok
				})
				if !inFactory {
					add(name)
				}
			}
		case *ast.CompositeLit:
			if root {
				for _, field := range x.Elts {
					if pair, ok := field.(*ast.KeyValueExpr); ok {
						add(types.ExprString(x.Type) + "." + types.ExprString(pair.Key))
					}
				}
			}
			// Module.Register installs one hub route per element of its dispatch table.
			if file == "module.go" && x.Type == nil && len(x.Elts) == 2 {
				add(types.ExprString(x.Elts[0]) + "=" + types.ExprString(x.Elts[1]))
			}
		}
		return true
	})
}

// The outer switches select distinct entry points behind one method.
func larkDispatchCases(fn *ast.FuncDecl, add func(string)) {
	for _, stmt := range fn.Body.List {
		sw, ok := stmt.(*ast.SwitchStmt)
		if !ok {
			continue
		}
		for _, clause := range sw.Body.List {
			for _, label := range clause.(*ast.CaseClause).List {
				add(fn.Name.Name + "/" + strings.Trim(types.ExprString(label), "\""))
			}
		}
	}
}
