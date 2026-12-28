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

// Upgrade compatibility and recovery each have one decision home:
//   - client protocol/build admission: internal/upgrade HubPolicy.CheckClientIdentity;
//   - recovery/admission over the upgrade journals: internal/hub/updateprogram (decideRecovery, AdmitEdgeStart).
//
// This guard rejects a second, syntax-visible implementation: a comparison naming a client protocol/build floor,
// or a read of the four upgrade state files. The two decision packages are the allowed homes. Every other hit is
// either registered in upgradeRuleAllow (file, function, reason) or fails; a registration that no longer matches a
// hit also fails, so the list cannot rot.
//
// Boundaries (syntax only, no data-flow analysis): a bare numeric literal (`if proto < 2`) is not recognizable as a
// floor and is not reported; a named floor relayed through locals/constants in the same function IS followed, but a
// value crossing a function boundary is not. State files match an exact path segment or a call to the canonical
// path constructor; a filename split across concatenation/fmt, or a path supplied as an argument (the update-watch
// CLI takes <pending.json>), is not attributed. Equality checks (`== 0`) are reported too, so a presence short-circuit
// must be registered rather than hiding another decision.

const (
	upgradeRuleCompare = "compare"
	upgradeRuleState   = "state"
)

// upgradeThresholdNames denote a client protocol/build floor or a client-self-reported protocol. Bare
// Protocol/Build are absent: they name unrelated versions (extension ranges, Windows builds, package selection);
// a real floor comparison still matches through the floor side or the named self-report side.
var upgradeThresholdNames = map[string]bool{
	"MinClientProtocol": true, "MinAppBuild": true, "MinHubProtocol": true, "MinClientBuild": true,
	"ClientProtocol": true, "clientProtocol": true, "minHubProtocol": true, "minClientProtocol": true,
	"minAppBuild": true, "minClientBuild": true, "BuildFloor": true, "buildFloor": true, "BuildFloors": true,
}

// upgradeStateBasenames are the upgrade journals. Exact segment matching keeps coordination-pending.json and
// *.node-update-pending.json out.
var upgradeStateBasenames = map[string]bool{
	"pending.json": true, "attempt.json": true, "adopting.json": true, "rolledback.json": true,
}

// upgradeStatePathFuncs name the journal paths; the last three answer from the journals without exposing a path.
var upgradeStatePathFuncs = map[string]bool{
	"PendingPath": true, "AttemptPath": true, "DevelopmentAdoptionPath": true, "RolledBackPath": true,
	"HasPendingRecovery": true, "AdoptionUnresolved": true, "OwnsAdoption": true,
}

// upgradeRuleAllow is every hit outside the two decision packages that is a reasonable existing site. Keep it
// small: if new hits are mostly noise, narrow the detector rather than growing this list.
var upgradeRuleAllow = []struct{ file, fn, rule, why string }{
	// Comparisons outside the decision packages.
	{"cmd/personad/release.go", "runRelease", upgradeRuleCompare, "release verify checks the manifest floors against the compiled proto floors; a build-time consistency check, not client admission"},
	{"internal/hub/clientmeta.go", "(Hub).helloProtocolRejection", upgradeRuleCompare, "zero-value presence short-circuit only; the verdict delegates to requestClient.incompatibility -> updateprogram.ClientIncompatibility -> upgrade.CheckClientIdentity"},
	{"internal/hubclient/client.go", "(Client).Hello", upgradeRuleCompare, "the CLI reverse-checks the hub hello against its own compiled protocol constants before the handshake; hub admission stays in upgrade.CheckClientIdentity"},
	{"internal/update/manifest.go", "ParseReleaseManifest", upgradeRuleCompare, "validates that a release manifest has a present, non-negative compatibility declaration; artifact format validation, not a client-versus-floor decision"},

	// State-file access. internal/update owns the path constructors and journal primitives; each entry is the
	// canonical mechanic or a presence/liveness probe, not a recovery-admission decision.
	{"internal/update/install.go", "PendingPath", upgradeRuleState, "canonical pending.json constructor; the literal is its single definition"},
	{"internal/update/install.go", "RolledBackPath", upgradeRuleState, "canonical rolledback.json constructor"},
	{"internal/update/install.go", "HasPendingRecovery", upgradeRuleState, "presence probe for pending.json and its .watch claim that protects saved preimages; reads existence only"},
	{"internal/update/development.go", "DevelopmentAdoptionPath", upgradeRuleState, "canonical development/adopting.json constructor"},
	{"internal/update/development.go", "AdoptionUnresolved", upgradeRuleState, "existence probe for the development adoption journal"},
	{"internal/update/development.go", "BeginDevelopmentAdoption", upgradeRuleState, "creates adopting.json when a development adoption begins"},
	{"internal/update/development.go", "PrepareDevelopmentAdoption", upgradeRuleState, "writes adopting.json after recovery preimages are prepared"},
	{"internal/update/development.go", "DetachDevelopmentWeb", upgradeRuleState, "updates the adoption/pending journals while detaching a development Web build"},
	{"internal/update/development.go", "ClaimConfirmation", upgradeRuleState, "moves pending into the adopting journal so a controlled confirmation survives a restart"},
	{"internal/update/development.go", "OwnsAdoption", upgradeRuleState, "loads adopting.json to test whether the record belongs to this installation's build"},
	{"internal/update/development.go", "ClearAdoption", upgradeRuleState, "removes adopting.json only after OwnsAdoption confirms ownership"},
	{"internal/update/watch.go", "Watch", upgradeRuleState, "old-binary watchdog stats the injected pending marker for liveness and writes rolledback.json via the canonical helper after restoring; no compatibility decision"},
	{"internal/extmgr/extensions.go", "hasHubRollbackMarker", upgradeRuleState, "directory-layout check: rolledback.json presence means rollback shutdown already removed pending.json, so restored legacy links are not migrated back"},
	{"internal/extmgr/extensions.go", "hasHubUpgradeMarker", upgradeRuleState, "directory-layout check: an unconfirmed Hub upgrade keeps the legacy tool layout so a rollback stays usable"},
	{"internal/manager/builtin_service.go", "(binaryWatch).confirmedReplacement", upgradeRuleState, "holds the built-in service on its current program while a Hub update is unconfirmed; it never confirms or rolls back"},
	{"internal/node/assistant/tuisubmit/tuisubmittest/owner_input.go", "CheckReplacement", upgradeRuleState, "test-support input-journal fixture whose scratch file is named pending.json; unrelated to upgrade state"},
}

type upgradeRuleFinding struct {
	file string
	line int
	fn   string
	rule string
}

func (f upgradeRuleFinding) key() string { return f.file + "|" + f.fn + "|" + f.rule }

// scanUpgradeRules walks production Go files and returns threshold comparisons and upgrade-state access outside
// the two decision packages.
func scanUpgradeRules(root string) ([]upgradeRuleFinding, error) {
	var findings []upgradeRuleFinding
	err := (sourceScan{
		root: root,
		mode: parser.SkipObjectResolution,
		skip: func(path string, d fs.DirEntry) bool {
			return path != root && skipUpgradeRuleDir(d) // the real root "../.." starts with a dot
		},
	}).each(func(f scannedFile) error {
		rel, err := filepath.Rel(root, f.path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		scanUpgradeRuleFile(f.fset, f.ast, rel, filepath.ToSlash(filepath.Dir(rel)), &findings)
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(findings, func(a, b upgradeRuleFinding) int {
		if a.file != b.file {
			return strings.Compare(a.file, b.file)
		}
		if a.line != b.line {
			return a.line - b.line
		}
		if a.rule != b.rule {
			return strings.Compare(a.rule, b.rule)
		}
		return strings.Compare(a.fn, b.fn)
	})
	return slices.CompactFunc(findings, func(a, b upgradeRuleFinding) bool {
		return a.file == b.file && a.line == b.line && a.rule == b.rule
	}), nil
}

func skipUpgradeRuleDir(d fs.DirEntry) bool {
	if !d.IsDir() {
		return false
	}
	name := d.Name()
	return name == "testdata" || name == "vendor" || name == "node_modules" ||
		strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}

func scanUpgradeRuleFile(fset *token.FileSet, file *ast.File, rel, pkg string, out *[]upgradeRuleFinding) {
	allowed := upgradeRuleDecisionPackage(pkg)
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body == nil || allowed {
				continue
			}
			fn := upgradeFuncLabel(d)
			taint := upgradeComputeTaint(upgradeCollectDefs(d.Body))
			ast.Inspect(d.Body, func(n ast.Node) bool {
				bx, ok := n.(*ast.BinaryExpr)
				if !ok || !upgradeIsCompare(bx.Op) {
					return true
				}
				if upgradeExprTainted(bx.X, taint) || upgradeExprTainted(bx.Y, taint) {
					*out = append(*out, upgradeRuleFinding{rel, fset.Position(bx.Pos()).Line, fn, upgradeRuleCompare})
				}
				return true
			})
		case *ast.GenDecl:
			if allowed {
				continue
			}
			for _, spec := range d.Specs { // package-level var/const initializers
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, val := range vs.Values {
					ast.Inspect(val, func(n ast.Node) bool {
						bx, ok := n.(*ast.BinaryExpr)
						if ok && upgradeIsCompare(bx.Op) &&
							(upgradeExprTainted(bx.X, nil) || upgradeExprTainted(bx.Y, nil)) {
							*out = append(*out, upgradeRuleFinding{rel, fset.Position(bx.Pos()).Line, "", upgradeRuleCompare})
						}
						return true
					})
				}
			}
		}
	}
	if allowed {
		return
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BasicLit:
			if x.Kind != token.STRING {
				return true
			}
			text, err := strconv.Unquote(x.Value)
			if err != nil {
				return true
			}
			for _, seg := range strings.FieldsFunc(text, func(r rune) bool { return r == '/' || r == '\\' }) {
				if upgradeStateBasenames[seg] {
					*out = append(*out, upgradeRuleFinding{rel, fset.Position(x.Pos()).Line, upgradeEnclosingFunc(file, x.Pos()), upgradeRuleState})
					break
				}
			}
		case *ast.CallExpr:
			if upgradeStatePathFuncs[upgradeStateCallName(x.Fun, pkg)] {
				*out = append(*out, upgradeRuleFinding{rel, fset.Position(x.Pos()).Line, upgradeEnclosingFunc(file, x.Pos()), upgradeRuleState})
			}
		}
		return true
	})
}

func upgradeRuleDecisionPackage(pkg string) bool {
	return under(pkg, "internal/upgrade") || under(pkg, "internal/hub/updateprogram")
}

func upgradeIsCompare(op token.Token) bool {
	return op == token.LSS || op == token.LEQ || op == token.GTR || op == token.GEQ || op == token.EQL || op == token.NEQ
}

// upgradeStateCallName names a call into internal/update: update.X, or a bare X inside that package. Other packages
// reuse these names for unrelated work, such as rolepipeline.HasPendingRecovery.
func upgradeStateCallName(e ast.Expr, pkg string) string {
	switch x := e.(type) {
	case *ast.Ident:
		if pkg == "internal/update" {
			return x.Name
		}
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok && id.Name == "update" {
			return x.Sel.Name
		}
	}
	return ""
}

func upgradeFuncLabel(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	t := fd.Recv.List[0].Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	switch t := t.(type) {
	case *ast.Ident:
		return "(" + t.Name + ")." + fd.Name.Name
	case *ast.IndexExpr:
		if id, ok := t.X.(*ast.Ident); ok {
			return "(" + id.Name + ")." + fd.Name.Name
		}
	case *ast.IndexListExpr:
		if id, ok := t.X.(*ast.Ident); ok {
			return "(" + id.Name + ")." + fd.Name.Name
		}
	}
	return fd.Name.Name
}

func upgradeEnclosingFunc(file *ast.File, pos token.Pos) string {
	label := ""
	for _, decl := range file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if ok && fd.Body != nil && fd.Pos() <= pos && pos <= fd.End() {
			label = upgradeFuncLabel(fd)
		}
	}
	return label
}

// upgradeCollectDefs maps a local name to every expression assigned to it, so a later override hides nothing.
func upgradeCollectDefs(body *ast.BlockStmt) map[string][]ast.Expr {
	defs := map[string][]ast.Expr{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range x.Lhs {
				id, ok := lhs.(*ast.Ident)
				if ok && id.Name != "_" && i < len(x.Rhs) {
					defs[id.Name] = append(defs[id.Name], x.Rhs[i])
				}
			}
		case *ast.DeclStmt:
			gd, ok := x.Decl.(*ast.GenDecl)
			if !ok {
				return true
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, id := range vs.Names {
					if id.Name != "_" && i < len(vs.Values) {
						defs[id.Name] = append(defs[id.Name], vs.Values[i])
					}
				}
			}
		}
		return true
	})
	return defs
}

// upgradeComputeTaint marks locals with any assigned expression that is a threshold reference. Only a root reference is
// followed, so a struct literal listing MinAppBuild as a key does not taint the whole variable.
func upgradeComputeTaint(defs map[string][]ast.Expr) map[string]bool {
	taint := map[string]bool{}
	var visit func(name string, stack map[string]bool) bool
	visit = func(name string, stack map[string]bool) bool {
		if v, ok := taint[name]; ok {
			return v
		}
		if stack[name] {
			return false
		}
		stack[name] = true
		v := slices.ContainsFunc(defs[name], func(rhs ast.Expr) bool {
			return upgradeThresholdRoot(rhs, func(n string) bool { return visit(n, stack) })
		})
		taint[name] = v
		delete(stack, name)
		return v
	}
	for name := range defs {
		visit(name, map[string]bool{})
	}
	return taint
}

func upgradeThresholdRoot(e ast.Expr, resolve func(string) bool) bool {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return upgradeThresholdRoot(x.X, resolve)
	case *ast.StarExpr:
		return upgradeThresholdRoot(x.X, resolve)
	case *ast.Ident:
		return upgradeThresholdNames[x.Name] || resolve(x.Name)
	case *ast.SelectorExpr:
		return upgradeThresholdNames[x.Sel.Name]
	}
	return false
}

// upgradeExprTainted reports whether a comparison operand names a threshold token or references a tainted local.
func upgradeExprTainted(e ast.Expr, taint map[string]bool) bool {
	hit := false
	ast.Inspect(e, func(n ast.Node) bool {
		if hit {
			return false
		}
		switch x := n.(type) {
		case *ast.Ident:
			if upgradeThresholdNames[x.Name] || taint[x.Name] {
				hit = true
				return false
			}
		case *ast.SelectorExpr:
			if upgradeThresholdNames[x.Sel.Name] {
				hit = true
				return false
			}
		}
		return true
	})
	return hit
}

// upgradeRuleViolations splits findings into unregistered hits and registry entries nothing uses.
func upgradeRuleViolations(findings []upgradeRuleFinding, allow []struct{ file, fn, rule, why string }) (unregistered, stale []string) {
	allowed := map[string]struct{}{}
	for _, a := range allow {
		allowed[a.file+"|"+a.fn+"|"+a.rule] = struct{}{}
	}
	used := map[string]struct{}{}
	for _, f := range findings {
		used[f.key()] = struct{}{}
		if _, ok := allowed[f.key()]; !ok {
			unregistered = append(unregistered, f.file+":"+strconv.Itoa(f.line)+" ["+f.rule+"] in "+f.fn)
		}
	}
	for _, a := range allow {
		if _, ok := used[a.file+"|"+a.fn+"|"+a.rule]; !ok {
			stale = append(stale, a.file+" "+a.fn+" ["+a.rule+"]: "+a.why)
		}
	}
	return unregistered, stale
}

func TestUpgradeRulesStayInOnePlace(t *testing.T) {
	t.Parallel()
	findings, err := scanUpgradeRules(serverDir)
	if err != nil {
		t.Fatal(err)
	}
	unregistered, stale := upgradeRuleViolations(findings, upgradeRuleAllow)
	for _, entry := range stale {
		t.Error(guardDiagnostic(t.Name(), entry+" is registered but the scan no longer finds it",
			"Remove or update its entry in upgradeRuleAllow"))
	}
	for _, at := range unregistered {
		t.Error(guardDiagnostic(t.Name(), at+" compares a client protocol/build floor or reads an upgrade state file outside the unified packages",
			"Use internal/upgrade.CheckClientIdentity or internal/hub/updateprogram for recovery state; otherwise register the genuine non-decision site in upgradeRuleAllow with file, function and reason"))
	}
}

func TestUpgradeRulesAllowlistEvaluation(t *testing.T) {
	allow := []struct{ file, fn, rule, why string }{
		{"internal/a/a.go", "f", upgradeRuleCompare, "registered"},
		{"internal/a/a.go", "gone", upgradeRuleState, "stale entry"},
	}
	findings := []upgradeRuleFinding{
		{file: "internal/a/a.go", line: 3, fn: "f", rule: upgradeRuleCompare},
		{file: "internal/a/a.go", line: 9, fn: "g", rule: upgradeRuleState},
	}
	unregistered, stale := upgradeRuleViolations(findings, allow)
	if len(unregistered) != 1 || !strings.Contains(unregistered[0], "internal/a/a.go:9") {
		t.Errorf("unregistered = %v, want only a.go:9 state in g", unregistered)
	}
	if len(stale) != 1 || !strings.Contains(stale[0], "gone") {
		t.Errorf("stale = %v, want only the gone entry", stale)
	}
}

func TestUpgradeRulesGuardCatchesPlanted(t *testing.T) {
	planted := map[string]string{
		"internal/a/direct.go": `package a
import "example.com/proto"
func direct(cp int) bool { return cp < proto.MinClientProtocol }
`,
		"internal/a/rename.go": `package a
import "example.com/proto"
func renamed(cp int) bool {
	floor := proto.MinClientProtocol
	return cp < floor
}
`,
		"internal/a/override.go": `package a
import "example.com/proto"
func overridden(cp int, strict bool) bool {
	floor := proto.MinClientProtocol
	if strict {
		floor = 9
	}
	return cp < floor
}
`,
		"internal/a/probe.go": `package a
import "example.com/update"
func HasPendingRecovery(string) bool { return false }
func probe(dir string) bool { return HasPendingRecovery(dir) || update.HasPendingRecovery(dir) }
func unrelated(dir string) bool { return HasPendingRecovery(dir) }
`,
		"internal/a/constrelay.go": `package a
import "example.com/proto"
func constRelay(cp int) bool {
	const floor = proto.MinClientProtocol
	return cp < floor
}
`,
		"internal/a/namedconst.go": `package a
const minClientProtocol = 2
func namedConst(cp int) bool { return cp < minClientProtocol }
`,
		"internal/a/selfreport.go": `package a
type meta struct{ ClientProtocol int }
func selfReport(m meta) bool { return m.ClientProtocol == 0 }
`,
		"internal/a/pending.go": `package a
import "os"
func readPending() { b, _ := os.ReadFile("pending.json"); _ = b }
`,
		"internal/a/attempt.go": `package a
import (
	"os"
	"path/filepath"
)
func readAttempt(dir string) { os.ReadFile(filepath.Join(dir, "attempt.json")) }
`,
		"internal/a/helper.go": `package a
import "example.com/update"
func helper(dir string) string { return update.PendingPath(dir) }
`,
		// The two unified packages are exempt.
		"internal/upgrade/allowed.go": `package upgrade
func decision(cp int) bool { return cp < MinClientProtocol }
func state() { _ = "pending.json" }
`,
		"internal/hub/updateprogram/allowed.go": `package updateprogram
func decision(cp int) bool { return cp < MinClientProtocol }
`,
		// Same-suffix names, unrelated builds and an unnamed literal floor are not hits.
		"internal/a/fine.go": `package a
func fine() {
	_ = "coordination-pending.json"
	_ = ".node-update-pending.json"
	build := 22000
	_ = build >= 22000
	floor := 42
	cp := 1
	_ = cp < floor
}
`,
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
	got, err := scanUpgradeRules(root)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, f := range got {
		lines = append(lines, f.file+":"+strconv.Itoa(f.line)+":"+f.rule)
	}
	want := []string{
		"internal/a/attempt.go:6:state",
		"internal/a/constrelay.go:5:compare",
		"internal/a/direct.go:3:compare",
		"internal/a/helper.go:3:state",
		"internal/a/namedconst.go:3:compare",
		"internal/a/override.go:8:compare",
		"internal/a/pending.go:3:state",
		"internal/a/probe.go:4:state",
		"internal/a/rename.go:5:compare",
		"internal/a/selfreport.go:3:compare",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("planted upgrade-rule findings\n got %v\nwant %v", lines, want)
	}
}
