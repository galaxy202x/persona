package archguard

import (
	"bufio"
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

// TestSpendingCapSeamGuard enforces issue #22316's architectural invariant:
//  1. internal/ai/ai.go gates both CLI (c.run) and HTTP model executions inside
//     (*Client).chat through spendcap.BeginModelCall.
//  2. internal/devices/devices.go gates Agent start/turn RPCs in both callNode
//     and CallNode through d.admitAgentRun, and internal/devices/usage.go
//     accounts node usage deltas through d.recordAgentUsageDeltas.
//  3. Every production file under server/internal/ that constructs an *ai.Client
//     directly or sends model RPC / raw model API requests is listed in
//     testdata/model_entry_points_allowed.txt, preventing new callers from
//     silently bypassing the global spending cap seam.
func TestSpendingCapSeamGuard(t *testing.T) {
	t.Run("ai client leaf enforces spendcap", func(t *testing.T) {
		fset := token.NewFileSet()
		path := filepath.Join(serverDir, "internal", "ai", "ai.go")
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		var beginCalls int
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "chat" || fn.Recv == nil || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "spendcap" && sel.Sel.Name == "BeginModelCall" {
					beginCalls++
				}
				return true
			})
		}
		if beginCalls < 2 {
			t.Fatalf("internal/ai/ai.go (*Client).chat has %d spendcap.BeginModelCall call(s), want at least 2 (CLI run + HTTP paths)", beginCalls)
		}
	})

	t.Run("devices agent run and usage seams enforce spendcap", func(t *testing.T) {
		fset := token.NewFileSet()
		devFile, err := parser.ParseFile(fset, filepath.Join(serverDir, "internal", "devices", "devices.go"), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		checked := map[string]bool{}
		for _, decl := range devFile.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Body == nil {
				continue
			}
			if fn.Name.Name != "callNode" && fn.Name.Name != "CallNode" {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "admitAgentRun" {
					checked[fn.Name.Name] = true
				}
				return true
			})
		}
		for _, name := range []string{"callNode", "CallNode"} {
			if !checked[name] {
				t.Errorf("internal/devices/devices.go (%s) must call d.admitAgentRun to enforce global spending cap on Agent runs", name)
			}
		}

		usageFile, err := parser.ParseFile(fset, filepath.Join(serverDir, "internal", "devices", "usage.go"), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		var recordsUsage bool
		for _, decl := range usageFile.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "onUsage" || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "recordAgentUsageDeltas" {
					recordsUsage = true
				}
				return true
			})
		}
		if !recordsUsage {
			t.Error("internal/devices/usage.go onUsage must call d.recordAgentUsageDeltas so Agent token usage counts toward the global spending cap")
		}
	})

	t.Run("every model-calling entry point is accounted for", func(t *testing.T) {
		allowed := readSpendingCapAllowlist(t, filepath.Join("testdata", "model_entry_points_allowed.txt"))
		found := map[string]string{}

		internalRoot := filepath.Join(serverDir, "internal")
		fset := token.NewFileSet()
		err := filepath.WalkDir(internalRoot, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				name := d.Name()
				if name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(serverDir, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)

			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			if reason := detectModelEntryPoint(rel, f); reason != "" {
				found[rel] = reason
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}

		for _, rel := range sortedMapKeys(found) {
			if !allowed[rel] {
				t.Errorf("untracked model-calling entry point %s (%s): route it through internal/assistant/models or internal/ai.Client so it passes spendcap, or explicitly list it in testdata/model_entry_points_allowed.txt", rel, found[rel])
			}
		}
		for _, rel := range sortedMapKeys(allowed) {
			if _, ok := found[rel]; !ok {
				t.Errorf("stale entry %q in testdata/model_entry_points_allowed.txt: remove it", rel)
			}
		}
	})
}

func detectModelEntryPoint(rel string, f *ast.File) string {
	// Track local import aliases for internal/ai and internal/proto.
	aiNames := map[string]bool{}
	protoNames := map[string]bool{}
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		name := filepath.Base(p)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		switch p {
		case "github.com/nwverse/persona/server/internal/ai":
			aiNames[name] = true
		case "github.com/nwverse/persona/server/internal/proto":
			protoNames[name] = true
		}
	}

	var reason string
	ast.Inspect(f, func(n ast.Node) bool {
		if reason != "" {
			return false
		}
		switch x := n.(type) {
		case *ast.CallExpr:
			sel, ok := x.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			// Direct *ai.Client constructors outside internal/ai.
			if id, ok := sel.X.(*ast.Ident); ok && aiNames[id.Name] {
				switch sel.Sel.Name {
				case "New", "NewWith", "NewRun", "NewResolved":
					reason = "constructs ai.Client via ai." + sel.Sel.Name
					return false
				}
			}
			// Direct CallNode invocations of proto.MethodModelRun / proto.MethodModelHTTP.
			if sel.Sel.Name == "CallNode" {
				for _, arg := range x.Args {
					if aSel, ok := arg.(*ast.SelectorExpr); ok {
						if id, ok := aSel.X.(*ast.Ident); ok && protoNames[id.Name] {
							if aSel.Sel.Name == "MethodModelRun" || aSel.Sel.Name == "MethodModelHTTP" {
								reason = "invokes CallNode with proto." + aSel.Sel.Name
								return false
							}
						}
					}
				}
			}
			// Raw http.NewRequest* calls to model API paths outside internal/ai.
			if sel.Sel.Name == "NewRequestWithContext" || sel.Sel.Name == "NewRequest" {
				for _, arg := range x.Args {
					if lit := findModelEndpointLiteral(arg); lit != "" {
						reason = "raw HTTP request to model endpoint " + lit
						return false
					}
				}
			}
		}
		return true
	})
	if reason != "" {
		return reason
	}
	// internal/ai/ai.go is the leaf client itself; include it explicitly so the allowlist names it.
	if rel == "internal/ai/ai.go" {
		return "leaf ai.Client implementation"
	}
	// internal/cachewarm/cloud_code.go builds a generateContent URL directly.
	if rel == "internal/cachewarm/cloud_code.go" {
		return "cache warm generateContent request"
	}
	return ""
}

func findModelEndpointLiteral(n ast.Node) string {
	var hit string
	ast.Inspect(n, func(cur ast.Node) bool {
		if hit != "" {
			return false
		}
		lit, ok := cur.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		s, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		// Exclude Feishu/Lark IM REST API paths (/open-apis/im/v1/messages).
		if strings.Contains(s, "/open-apis/") {
			return true
		}
		for _, needle := range []string{"/v1/messages", "/chat/completions", ":generateContent", "/v1/responses"} {
			if strings.Contains(s, needle) {
				hit = needle
				return false
			}
		}
		return true
	})
	return hit
}

func readSpendingCapAllowlist(t *testing.T, path string) map[string]bool {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line != "" {
			out[line] = true
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
