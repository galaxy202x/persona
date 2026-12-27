package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The archived conversations have one owner, assistant/conversation/archive (#43445): its lock, its book and the settings
// row they are stored in. The compiler keeps the first two; the row is one string and a commit takes any map, so this
// lists who else may name it, and who may put an archive in a commit of its own.
const (
	conversationArchivePkg = "internal/assistant/conversation/archive"
	conversationArchiveKey = "assistant.archived"
)

// conversationArchiveReaders name the row outside the owner, by file. None of them writes it.
var conversationArchiveReaders = map[string]string{
	"internal/db/conversation_spaces.go":                       "the spaces' catalog marks its rows in SQL",
	"internal/assistant/supervisors/supervisionstore/store.go": "names the lock a settings write of the row takes",
	"internal/devices/sharing_assistant.go":                    "the hub reads whether a shared conversation is archived",
}

// conversationArchiveEditors are the functions whose own commit archives a conversation, by file and function.
var conversationArchiveEditors = map[string]string{
	"internal/assistant/route.go CommitSwap":         "a direction's replacement archives the old leader",
	"internal/assistant/main_chat.go CommitArchived": "the idle rotation archives the main conversation",
}

// conversationArchiveEdits are the owner's operations that archive inside another commit.
var conversationArchiveEdits = []string{"StageEntry", "SaveBeside"}

// conversationArchiveUses finds in f the row named by its string or by the owner's Key, and the functions that archive
// inside a commit, each once (a use outside every function has no name).
func conversationArchiveUses(f *ast.File) (names bool, editors []string) {
	owner := ""
	for _, spec := range f.Imports {
		if at, _ := strconv.Unquote(spec.Path.Value); strings.HasSuffix(at, "/"+conversationArchivePkg) {
			owner = path.Base(at)
			if spec.Name != nil {
				owner = spec.Name.Name
			}
		}
	}
	for _, d := range f.Decls {
		fn := ""
		if d, ok := d.(*ast.FuncDecl); ok {
			fn = d.Name.Name
		}
		ast.Inspect(d, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BasicLit:
				value, err := strconv.Unquote(x.Value)
				names = names || x.Kind == token.STRING && err == nil && value == conversationArchiveKey
			case *ast.SelectorExpr:
				if id, ok := x.X.(*ast.Ident); ok && owner != "" && id.Name == owner && x.Sel.Name == "Key" {
					names = true
				}
				if slices.Contains(conversationArchiveEdits, x.Sel.Name) && !slices.Contains(editors, fn) {
					editors = append(editors, fn)
				}
			}
			return true
		})
	}
	return names, editors
}

func TestConversationArchiveHasOneOwner(t *testing.T) {
	readers, editors, owned := map[string]bool{}, map[string]bool{}, false
	err := filepath.WalkDir(serverDir, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "testdata" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		if text := string(src); !strings.Contains(text, conversationArchiveKey) && !strings.Contains(text, conversationArchivePkg) &&
			!slices.ContainsFunc(conversationArchiveEdits, func(op string) bool { return strings.Contains(text, op) }) {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(serverDir, file)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		names, sites := conversationArchiveUses(f)
		if path.Dir(rel) == conversationArchivePkg {
			owned = owned || names
			return nil
		}
		if names {
			readers[rel] = true
			if conversationArchiveReaders[rel] == "" {
				t.Errorf("%s names the row %q: ask %s for a Snapshot, or archive through its operations", rel, conversationArchiveKey, conversationArchivePkg)
			}
		}
		for _, fn := range sites {
			site := rel + " " + fn
			editors[site] = true
			if conversationArchiveEditors[site] == "" {
				t.Errorf("%s archives a conversation inside its own commit: use %s's Archive.Set, or list it here with why its commit has to hold the archive's row", site, conversationArchivePkg)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !owned {
		t.Errorf("%s does not name %q any more: update conversationArchiveKey", conversationArchivePkg, conversationArchiveKey)
	}
	for file := range conversationArchiveReaders {
		if !readers[file] {
			t.Errorf("conversationArchiveReaders lists %s, which does not name the row any more: take it off", file)
		}
	}
	for site := range conversationArchiveEditors {
		if !editors[site] {
			t.Errorf("conversationArchiveEditors lists %s, which archives nothing any more: take it off", site)
		}
	}
}

func TestConversationArchiveUsesAreFound(t *testing.T) {
	const owner = `import "github.com/nwverse/persona/server/` + conversationArchivePkg + `"` + "\n"
	const renamed = `import arch "github.com/nwverse/persona/server/` + conversationArchivePkg + `"` + "\n"
	for _, tc := range []struct {
		name, src string
		names     bool
		editors   []string
	}{
		{"a write by the string", `func f() { w.Put(ctx, map[string]any{"assistant.archived": rows}) }`, true, nil},
		{"a constant of its own", `const archivedKey = "assistant.archived"`, true, nil},
		{"a raw string", "var key = `assistant.archived`", true, nil},
		{"the owner's key", owner + `func f() { rows[archive.Key] = next }`, true, nil},
		{"the owner's key under another name", renamed + `func f() { st.PutSetting(ctx, arch.Key, next) }`, true, nil},
		{"an archive in a commit", owner + `func swap() { e, _ = s.archive().StageEntry(ctx, w, entry) }`, false, []string{"swap"}},
		{"in a closure, through a variable", owner + `func (h host) commit() { save(func() error { return a.SaveBeside(ctx, e, rows, put) }) }`, false, []string{"commit"}},
		{"as a value, twice", owner + `func f() { stage, save := a.StageEntry, a.SaveBeside }`, false, []string{"f"}},
		{"reads and the owner's own commit", owner + `func f() { s.archive().Has(id); s.archive().Set(ctx, m, id, true, by); archive.Read(ctx, w.ReadGuarded) }`, false, nil},
		{"another package's Key", `func f() { rows[tags.Key] = next }`, false, nil},
		{"other rows and words", `func f() { get("sessions.archived"); get("assistant.archived_at"); say("the assistant.archived row") }`, false, nil},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "planted.go", "package assistant\n"+tc.src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if names, editors := conversationArchiveUses(f); names != tc.names || !slices.Equal(editors, tc.editors) {
			t.Errorf("%s: names the row %v, editors %q; want %v, %q", tc.name, names, editors, tc.names, tc.editors)
		}
	}
}
