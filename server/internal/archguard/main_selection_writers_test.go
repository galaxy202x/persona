package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The settings store which conversation is the main one; assistant/conversation/mainchat decides it (#42495). A field
// assigned anywhere else is a change its lock, revision and flows do not see. The places below are every one that sets
// a selection field, or hands mainchat's answer to the settings (setMain), by file and function.
var mainSelectionWriters = map[string]string{
	"main_chat.go setMain":                           "the one conversion of mainchat's selection to the stored fields",
	"main_chat.go changeMain":                        "a flow's change, inside its settings commit",
	"profile.go updateProfile":                       "the settings commit gives a changed selection its own revision",
	"profile_write.go putSettings":                   "the user's choice in the settings, as mainchat's rule has it",
	"profile.go viewWithSettingsAndTopics":           "the copy the apps read: nothing here is saved",
	"decision.go decisionBackground":                 "another type's Main",
	"modules_personal_todo_handoff.go HandoffOffers": "another type's Main",
	"conversations.go availabilityQueued":            "another type's Main",
}

// mainSelectionFields are Settings' fields of the selection.
var mainSelectionFields = []string{"Main", "MainMachineID", "MainSelection", "MainRotatedFrom", "Former"}

// mainConversationKeys are the rows only mainchat reads and writes.
var mainConversationKeys = []string{"assistant.main_handoff", "assistant.main_execution"}

// mainSelectionWrites lists the functions of a root file that assign a selection field, take its address or call
// setMain.
func mainSelectionWrites(name string, f *ast.File) []string {
	var out []string
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		note := func(x ast.Expr) {
			sel, ok := ast.Unparen(x).(*ast.SelectorExpr)
			if site := name + " " + fn.Name.Name; ok && slices.Contains(mainSelectionFields, sel.Sel.Name) && !slices.Contains(out, site) {
				out = append(out, site)
			}
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				for _, l := range x.Lhs {
					note(l)
				}
			case *ast.UnaryExpr:
				if x.Op == token.AND {
					note(x.X)
				}
			case *ast.CallExpr:
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "setMain" {
					note(&ast.SelectorExpr{X: sel.X, Sel: ast.NewIdent("Main")})
				}
			}
			return true
		})
	}
	return out
}

// mainConversationKeyUses lists the main conversation's keys a file names.
func mainConversationKeyUses(f *ast.File) []string {
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if value, err := strconv.Unquote(lit.Value); err == nil && slices.Contains(mainConversationKeys, value) {
				out = append(out, value)
			}
		}
		return true
	})
	return out
}

func TestMainSelectionHasOneWriter(t *testing.T) {
	seen := map[string]bool{}
	keyed := map[string]bool{}
	root := filepath.Join(serverDir, "internal", "assistant")
	owner := filepath.Join(root, "conversation", "mainchat")
	err := filepath.WalkDir(serverDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "testdata" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		inRoot := filepath.Dir(path) == root
		if !inRoot && !slices.ContainsFunc(mainConversationKeys, func(k string) bool { return strings.Contains(string(src), k) }) {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		if inRoot {
			for _, site := range mainSelectionWrites(filepath.Base(path), f) {
				seen[site] = true
				if mainSelectionWriters[site] == "" {
					t.Errorf("%s changes which conversation is the main one: give the change a rule in internal/assistant/conversation/mainchat and commit it through Settings.setMain", site)
				}
			}
		}
		for _, key := range mainConversationKeyUses(f) {
			keyed[key] = true
			if filepath.Dir(path) != owner {
				t.Errorf("%s names %q: only internal/assistant/conversation/mainchat reads and writes that row", path, key)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for site := range mainSelectionWriters {
		if !seen[site] {
			t.Errorf("mainSelectionWriters lists %s, which writes no selection field any more: take it off", site)
		}
	}
	for _, key := range mainConversationKeys {
		if !keyed[key] {
			t.Errorf("mainchat does not name %q any more: update mainConversationKeys", key)
		}
	}
}

func TestMainSelectionWritesAreFound(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "planted.go", `package assistant
func assigns(v *Settings) { v.Main, v.Notes = "", nil }
func inAClosure(s *Service) { s.updateSettings(ctx, func(v *Settings) error { v.MainSelection = "x"; return nil }) }
func appends(v *Settings) { v.Former = append(v.Former, f) }
func nested(h holder) { h.cfg.MainRotatedFrom = nil }
func byAddress(v *Settings) { clear(&v.MainMachineID) }
func converts(v *Settings) { v.setMain(selection) }
func (v *Settings) method() { (v.Main) = "" }
func reads(v Settings) string { main := v.Main; if v.Former == nil { return v.MainMachineID }; return main }
func another(v *Settings) { v.Notes = &v.Main2 }
func key() { put("assistant.main_handoff", x); put("assistant.main_handoff_skips_background", x) }
`, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"p assigns", "p inAClosure", "p appends", "p nested", "p byAddress", "p converts", "p method"}
	if got := mainSelectionWrites("p", f); !slices.Equal(got, want) {
		t.Errorf("writes = %v, want %v", got, want)
	}
	if got := mainConversationKeyUses(f); !slices.Equal(got, []string{"assistant.main_handoff"}) {
		t.Errorf("keys = %v", got)
	}
}
