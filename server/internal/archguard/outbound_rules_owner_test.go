package archguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// What may leave a conversation is decided by outboundonce.Gate, and whether a hand-off stays inside its caller's custody
// by custody/delegation (#43445). The assistant root package only tells them facts. These checks keep the decisions from
// coming back to it, by name and by shape.

// outboundRulesMoved are the root's own functions the two packages replaced: none may be declared there again.
var outboundRulesMoved = map[string]string{
	"custodyBoundaryInside":      "custody/delegation Boundary.Inside",
	"outboundVerdict":            "outboundonce Gate.screen",
	"privacyDecide":              "outboundonce Gate.decide",
	"confirmOutbound":            "outboundonce Gate.Confirm",
	"confirmOutboundTo":          "outboundonce Gate.ConfirmTo",
	"confirmOutboundHandoff":     "outboundonce Gate.ConfirmDesktop",
	"internalAgentSendSafe":      "outboundonce Gate.workspaceAgent",
	"ownedAgentFollowUp":         "outboundonce Gate.OwnFollowUp",
	"sameOwnerInternalAgentSend": "outboundonce Gate.WorkspaceSend",
	"targetSpaceAllowed":         "outboundonce Gate.SpaceAllowed",
	"planTargetsInternal":        "outboundonce Gate.Plan",
	"internalTodoCallerSafe":     "outboundonce Gate.taskCaller",
	"internalTodoOwned":          "outboundonce Gate.ownTask",
	"callerPorts":                "outboundonce Gate.caller",
}

// outboundFactsHome are the facts the root still reads for them, with the file of the side that owns each. They answer
// for spaces and to-dos, so none belongs with health or the guests.
var outboundFactsHome = map[string]string{
	"selfPolicy": "track_registry.go", "ixSpace": "track_registry.go", "ixPolicy": "track_registry.go",
	"redactedNotice": "track_registry.go", "sessionSpacePolicyBlocked": "track_registry.go",
	"spaceCwd": "track_space.go", "spaceOf": "conversation_space.go", "runSpace": "conversation_space.go",
	"todoPolicy": "todo_scope.go", "todoSourceSpace": "todo_scope.go", "todoPolicyBlocked": "todo_scope.go",
	"openTaskRestricted": "todo_scope.go", "followsOpenTask": "todo_scope.go", "taskForCaller": "todo_scope.go",
	"taskRestricted": "todo_scope.go",
}

// outboundForeignImports are the packages the two files must do without: health.go decides nothing about spaces or
// hand-offs, and guest.go names no channel, so the Lark adapter (larkx_dm.go) can go as one block.
var outboundForeignImports = map[string][]string{
	"health.go": {"outboundonce", "custody", "custody/delegation", "sceneuse", "privacy", "spacework"},
	"guest.go":  {"larkxdm", "channelroute", "outboundonce", "custody", "custody/delegation", "sceneuse", "privacy"},
}

const (
	outboundAdapterFile = "info_use.go"
	outboundAdapter     = "outboundHost"
	outboundBuilder     = "outboundGate"
)

// outboundRuleFindings lists what a root file does that belongs to the two packages.
func outboundRuleFindings(name string, f *ast.File) []string {
	var out []string
	for _, imp := range f.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		rel, ok := strings.CutPrefix(path, "github.com/nwverse/persona/server/internal/assistant/")
		if ok && slices.Contains(outboundForeignImports[name], rel) {
			out = append(out, name+" imports "+rel)
		}
	}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		if owner := outboundRulesMoved[fn.Name.Name]; owner != "" {
			out = append(out, fmt.Sprintf("%s declares %s, which is %s", name, fn.Name.Name, owner))
		}
		if home := outboundFactsHome[fn.Name.Name]; home != "" && home != name && receiverName(fn) != outboundAdapter {
			out = append(out, fmt.Sprintf("%s declares %s, which lives in %s", name, fn.Name.Name, home))
		}
		adapter := receiverName(fn) == outboundAdapter
		if adapter && name != outboundAdapterFile {
			out = append(out, fmt.Sprintf("%s gives %s the method %s away from %s", name, outboundAdapter, fn.Name.Name, outboundAdapterFile))
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				sel, ok := x.Fun.(*ast.SelectorExpr)
				if !ok {
					break
				}
				pkg, _ := sel.X.(*ast.Ident)
				if pkg == nil {
					break
				}
				call := pkg.Name + "." + sel.Sel.Name
				if (call == "outboundonce.New" || call == "delegation.New") && (name != outboundAdapterFile || fn.Name.Name != outboundBuilder) {
					out = append(out, fmt.Sprintf("%s builds %s in %s, apart from the one the Service keeps", name, call, fn.Name.Name))
				}
				if call == "privacy.Decide" {
					out = append(out, name+" decides with privacy.Decide in "+fn.Name.Name)
				}
			case *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt, *ast.FuncLit:
				if adapter {
					out = append(out, fmt.Sprintf("%s.%s branches: it only passes one provider's answer on", outboundAdapter, fn.Name.Name))
				}
			case *ast.BinaryExpr:
				if adapter && (x.Op == token.LAND || x.Op == token.LOR || x.Op == token.EQL || x.Op == token.NEQ) {
					out = append(out, fmt.Sprintf("%s.%s judges with %s: it only passes one provider's answer on", outboundAdapter, fn.Name.Name, x.Op))
				}
			case *ast.UnaryExpr:
				if adapter && x.Op == token.NOT {
					out = append(out, fmt.Sprintf("%s.%s judges with !: it only passes one provider's answer on", outboundAdapter, fn.Name.Name))
				}
			}
			return true
		})
	}
	return out
}

func receiverName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	t := fn.Recv.List[0].Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	id, _ := t.(*ast.Ident)
	if id == nil {
		return ""
	}
	return id.Name
}

func TestOutboundRulesStayWithTheirOwners(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(serverDir, "internal", "assistant", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no files in internal/assistant: %v", err)
	}
	found := map[string]bool{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(path)
		for _, finding := range outboundRuleFindings(name, f) {
			t.Errorf("%s: decide it in internal/assistant/outboundonce or internal/assistant/custody/delegation, and give them only facts from the root (docs/server/architecture.md \"What may leave a conversation\")", finding)
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok {
				found[name+" "+fn.Name.Name] = true
			}
		}
	}
	for fn, home := range outboundFactsHome {
		if !found[home+" "+fn] {
			t.Errorf("outboundFactsHome lists %s in %s, which does not declare it any more: update the list", fn, home)
		}
	}
	if !found[outboundAdapterFile+" "+outboundBuilder] {
		t.Errorf("%s does not declare %s any more: update this check", outboundAdapterFile, outboundBuilder)
	}
}

func TestOutboundRulesComingBackAreFound(t *testing.T) {
	const internal = `"github.com/nwverse/persona/server/internal/assistant/`
	for _, tc := range []struct{ name, src, want string }{
		{"health.go", `func (s *Service) custodyBoundaryInside() bool { return true }`, "declares custodyBoundaryInside"},
		{"another.go", `func confirmOutbound() {}`, "declares confirmOutbound"},
		{"health.go", `func (s *Service) todoPolicyBlocked() bool { return false }`, "declares todoPolicyBlocked, which lives in todo_scope.go"},
		{"guest.go", `func (s *Service) selfPolicy() {}`, "declares selfPolicy, which lives in track_registry.go"},
		{"health.go", `import ` + internal + `sceneuse"`, "health.go imports sceneuse"},
		{"guest.go", `import ` + internal + `larkxdm"`, "guest.go imports larkxdm"},
		{"another.go", `func (s *Service) gate() { outboundonce.New(h, h, h, h, nil, h, t) }`, "builds outboundonce.New in gate"},
		{"info_use.go", `func (s *Service) perCall() { delegation.New(h, h, h, h, h) }`, "builds delegation.New in perCall"},
		{"another.go", `func (s *Service) f() { privacy.Decide(a, b, c) }`, "decides with privacy.Decide in f"},
		{"info_use.go", `func (h outboundHost) Guest() bool { _, g, err := h.s.guestOf(); return err != nil || g }`, "outboundHost.Guest judges with ||"},
		{"info_use.go", `func (h outboundHost) Session() bool { if h.s == nil { return false }; return true }`, "outboundHost.Session branches"},
		{"info_use.go", `func (h outboundHost) Device() bool { return func() bool { return true }() }`, "outboundHost.Device branches"},
		{"info_use.go", `func (h outboundHost) JustMe() bool { return !h.s.on() }`, "outboundHost.JustMe judges with !"},
		{"another.go", `func (h outboundHost) Extra() {}`, "gives outboundHost the method Extra away from info_use.go"},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), tc.name, "package assistant\n"+tc.src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		if got := outboundRuleFindings(tc.name, f); !strings.Contains(strings.Join(got, "\n"), tc.want) {
			t.Errorf("%s with %q: found %q, want %q", tc.name, tc.src, got, tc.want)
		}
	}
	for name, src := range map[string]string{
		"health.go":         `import ` + internal + `healthtell"` + "\nfunc (s *Service) healthTell() { s.outboundGate().Confirm() }",
		"guest.go":          `import ` + internal + `requestrole"` + "\nfunc (s *Service) isGuest() bool { if err != nil { return false }; return true }",
		"larkx_dm.go":       `import ` + internal + `larkxdm"` + "\nfunc (h larkxDMHost) Store() {}",
		"todo_scope.go":     `func (s *Service) todoPolicyBlocked() bool { return a && b }`,
		"track_registry.go": `func (s *Service) selfPolicy() { if x { return } }`,
		"info_use.go": `func (s *Service) outboundGate() { if g := s.outbound.Load(); g != nil { return }; outboundonce.New(h, h, h, h, delegation.New(h, h, h, h, h), h, t) }
func (h outboundHost) Guest() (bool, error) { _, guest, err := h.s.guestOf(); return guest, err }`,
		"tools.go": `func (s *Service) send() { if ok := s.outboundGate().Confirm(); !ok { outboundonce.NotDone() } }`,
	} {
		f, err := parser.ParseFile(token.NewFileSet(), name, "package assistant\n"+src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		if got := outboundRuleFindings(name, f); len(got) != 0 {
			t.Errorf("%s with %q: found %q, want nothing", name, src, got)
		}
	}
}
