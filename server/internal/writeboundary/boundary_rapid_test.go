//go:build darwin || linux

package writeboundary

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
	"pgregory.net/rapid"
)

func rapidOracleIntersectRoots(a, b []string) []string {
	var out []string
	add := func(root string) {
		if !slices.Contains(out, root) {
			out = append(out, root)
		}
	}
	for _, ra := range a {
		for _, rb := range b {
			switch {
			case rapidOracleContained(rb, ra, true):
				add(ra)
			case rapidOracleContained(ra, rb, true):
				add(rb)
			}
		}
	}
	return out
}

type rapidTarget struct {
	name string
	cwd  string
	path string
}

type rapidRootConfig struct {
	name  string
	wide  []string
	tight []string
}

// TestRapidBoundaryTighteningAndIntersectionNeverWiden exercises monotonic tightening on real
// directories: dropping roots, narrowing to nested roots, replacing a root with a canonical alias,
// adding unresolvable or volume roots, and an empty read-only / no_file_writes boundary must never
// allow a write that a wider boundary refuses, and intersecting two boundaries must allow exactly
// the paths both allow.
func TestRapidBoundaryTighteningAndIntersectionNeverWiden(t *testing.T) {
	f := rapidNewPathFixture(t)
	aliasRoot := filepath.Join(f.base, "alias-root")
	rapidMustSymlink(t, f.root, aliasRoot)
	aliasSub := filepath.Join(f.base, "alias-sub")
	rapidMustSymlink(t, filepath.Join(f.root, "a"), aliasSub)
	rapidMustMkdirAll(t, filepath.Join(f.home, "extra"))
	fileRoot := filepath.Join(f.root, "existing.txt")
	loopRoot := filepath.Join(f.root, "loop")
	messyRoot := f.root + "/./a/.."
	missingRoot := filepath.Join(f.base, "newroot", "nested")
	homeRoot := "~/extra"

	candidates := []struct {
		name  string
		input string
	}{
		{"root", f.root},
		{"alias-root", aliasRoot},
		{"nested", filepath.Join(f.root, "a")},
		{"alias-sub", aliasSub},
		{"sibling-root", f.root2},
		{"messy-root", messyRoot},
		{"missing-root", missingRoot},
		{"home-root", homeRoot},
		{"file-root", fileRoot},
		{"loop-root", loopRoot},
		{"volume-root", "/"},
	}

	configs := []rapidRootConfig{
		{name: "drop-root", wide: []string{f.root, f.root2}, tight: []string{f.root}},
		{name: "alias-narrow", wide: []string{f.root, aliasRoot, filepath.Join(f.root, "a")}, tight: []string{aliasSub}},
		{name: "alias-equal", wide: []string{f.root, aliasRoot}, tight: []string{aliasRoot}},
		{name: "messy-nested", wide: []string{messyRoot, f.root2}, tight: []string{filepath.Join(f.root, "a")}},
		{name: "filter-unusable", wide: []string{fileRoot, loopRoot, "/", f.root}, tight: []string{f.root}},
		{name: "empty-readonly", wide: []string{f.root, filepath.Join(f.root, "a")}, tight: nil},
	}

	hits := map[string]int{}
	var required []string
	required = append(required, "mode:"+ModeEnforce, "mode:"+ModeConfirm, "readonly-nil", "readonly-volume", "candidates-random", "random-config")
	for _, cfg := range configs {
		required = append(required, "config:"+cfg.name)
	}
	targetNames := []string{"inside", "inside-missing", "root-itself", "outside", "sibling", "escape-link", "dangling-in", "dangling-out", "credential", "relative"}
	for _, name := range targetNames {
		required = append(required, "target:"+name)
	}

	rapid.Check(t, func(t *rapid.T) {
		targets := []rapidTarget{
			{name: "inside", cwd: f.root, path: rapidMessyAbs(t, f.root, "a", "b", "notes.md")},
			{name: "inside-missing", cwd: f.root, path: rapidMessyAbs(t, f.root, "new", "file.txt")},
			{name: "root-itself", cwd: f.root, path: f.root},
			{name: "outside", cwd: f.root, path: rapidMessyAbs(t, f.outside, "notes.md")},
			{name: "sibling", cwd: f.root, path: rapidMessyAbs(t, f.root2, "trap.txt")},
			{name: "escape-link", cwd: f.root, path: rapidMessyAbs(t, f.root, "a", "escape", "notes.md")},
			{name: "dangling-in", cwd: f.root, path: rapidMessyAbs(t, f.root, "dangling-in")},
			{name: "dangling-out", cwd: f.root, path: rapidMessyAbs(t, f.root, "dangling-out")},
			{name: "credential", cwd: f.root, path: rapidMessyAbs(t, f.root, "cred", "id_rsa")},
			{name: "relative", cwd: f.root, path: rapidMessyJoin(t, "a", "b", "notes.md")},
		}

		// Every candidate root kind is canonicalized against the independent oracle.
		for _, cand := range candidates {
			input := []string{cand.input, f.root}
			want := rapidOracleCanonicalRoots(f.home, input)
			got := New(ModeEnforce, f.home, input).roots
			if !slices.Equal(got, want) {
				t.Fatalf("CanonicalRoots for candidate %s (%q) = %v, oracle %v", cand.name, cand.input, got, want)
			}
		}

		checkPair := func(t *rapid.T, cfg rapidRootConfig) {
			hits["config:"+cfg.name]++
			wideCanon := rapidOracleCanonicalRoots(f.home, cfg.wide)
			tightCanon := rapidOracleCanonicalRoots(f.home, cfg.tight)
			wide := New(ModeEnforce, f.home, cfg.wide)
			tight := New(ModeEnforce, f.home, cfg.tight)
			if !slices.Equal(wide.roots, wideCanon) {
				t.Fatalf("%s wide roots = %v, oracle %v", cfg.name, wide.roots, wideCanon)
			}
			if !slices.Equal(tight.roots, tightCanon) {
				t.Fatalf("%s tight roots = %v, oracle %v", cfg.name, tight.roots, tightCanon)
			}
			for _, canonical := range [][]string{wideCanon, tightCanon} {
				for _, root := range canonical {
					if root == "/" {
						t.Fatalf("%s canonicalized volume root", cfg.name)
					}
				}
			}
			intersectionCanon := rapidOracleIntersectRoots(wideCanon, tightCanon)
			narrow := New(ModeEnforce, f.home, intersectionCanon)
			if !slices.Equal(narrow.roots, rapidOracleCanonicalRoots(f.home, intersectionCanon)) {
				t.Fatalf("%s intersection roots = %v", cfg.name, narrow.roots)
			}
			for _, mode := range []string{ModeEnforce, ModeConfirm} {
				hits["mode:"+mode]++
				wideMode := wide
				tightMode := tight
				narrowMode := narrow
				if mode == ModeConfirm {
					wideMode = New(ModeConfirm, f.home, cfg.wide)
					tightMode = New(ModeConfirm, f.home, cfg.tight)
					narrowMode = New(ModeConfirm, f.home, intersectionCanon)
				}
				for _, target := range targets {
					hits["target:"+target.name]++
					wantWide := rapidOracleCheckPaths(f.home, wideCanon, target.cwd, []string{target.path})
					wantTight := rapidOracleCheckPaths(f.home, tightCanon, target.cwd, []string{target.path})
					dWide := wideMode.CheckPaths(target.cwd, []string{target.path})
					dTight := tightMode.CheckPaths(target.cwd, []string{target.path})
					dNarrow := narrowMode.CheckPaths(target.cwd, []string{target.path})
					if (dWide.Action() == Allow) != wantWide {
						t.Fatalf("%s/%s wide decision for %s path=%q = %+v, oracle says allow=%v", cfg.name, mode, target.name, target.path, dWide, wantWide)
					}
					if (dTight.Action() == Allow) != wantTight {
						t.Fatalf("%s/%s tight decision for %s path=%q = %+v, oracle says allow=%v", cfg.name, mode, target.name, target.path, dTight, wantTight)
					}
					if dTight.Action() == Allow && dWide.Action() != Allow {
						t.Fatalf("%s/%s tightening widened write for %s path=%q: tight=%+v wide=%+v", cfg.name, mode, target.name, target.path, dTight, dWide)
					}
					if (dNarrow.Action() == Allow) != (dWide.Action() == Allow && dTight.Action() == Allow) {
						t.Fatalf("%s/%s intersection mismatch for %s path=%q: narrow=%+v wide=%+v tight=%+v", cfg.name, mode, target.name, target.path, dNarrow, dWide, dTight)
					}
					if len(tightCanon) == 0 && dTight.Action() == Allow {
						t.Fatalf("%s/%s empty read-only boundary allowed %s path=%q", cfg.name, mode, target.name, target.path)
					}
				}
			}
			if len(cfg.tight) == 0 {
				for _, mode := range []string{ModeEnforce, ModeConfirm} {
					for _, target := range targets {
						b := New(mode, f.home, nil)
						if got := b.CheckPaths(target.cwd, []string{target.path}); got.Action() == Allow {
							t.Fatalf("nil-roots boundary (%s) allowed %q: %+v", mode, target.path, got)
						}
					}
					bVolume := New(mode, f.home, []string{"/"})
					for _, target := range targets {
						if got := bVolume.CheckPaths(target.cwd, []string{target.path}); got.Action() == Allow {
							t.Fatalf("volume-root boundary (%s) allowed %q: %+v", mode, target.path, got)
						}
						hits["readonly-volume"]++
					}
					hits["readonly-nil"]++
				}
			}
		}
		for _, cfg := range configs {
			checkPair(t, cfg)
		}

		// A randomized subset pair: tightening is always a subset of the wider roots.
		var wideInputs []string
		for _, cand := range candidates {
			if rapid.Bool().Draw(t, "include_"+cand.name) {
				wideInputs = append(wideInputs, cand.input)
			}
		}
		if len(wideInputs) == 0 {
			wideInputs = []string{f.root}
		}
		var tightInputs []string
		for _, input := range wideInputs {
			if rapid.Bool().Draw(t, "tighten") {
				tightInputs = append(tightInputs, input)
			}
		}
		hits["candidates-random"]++
		hits["random-config"]++
		wideCanon := rapidOracleCanonicalRoots(f.home, wideInputs)
		tightCanon := rapidOracleCanonicalRoots(f.home, tightInputs)
		if !slices.Equal(New(ModeEnforce, f.home, wideInputs).roots, wideCanon) ||
			!slices.Equal(New(ModeEnforce, f.home, tightInputs).roots, tightCanon) {
			t.Fatalf("random pair canonical roots mismatch: wide=%v tight=%v", wideCanon, tightCanon)
		}
		// Every tight canonical root must be contained in a wide canonical root, so the tight
		// allow set is a subset of the wide allow set for every generated path.
		for _, root := range tightCanon {
			inWide := false
			for _, wideRoot := range wideCanon {
				if rapidOracleContained(wideRoot, root, true) {
					inWide = true
					break
				}
			}
			if !inWide {
				t.Fatalf("generated tight root %q is not inside wide roots %v", root, wideCanon)
			}
		}
		tight := New(ModeEnforce, f.home, tightInputs)
		wide := New(ModeEnforce, f.home, wideInputs)
		for _, target := range targets {
			dTight := tight.CheckPaths(target.cwd, []string{target.path})
			dWide := wide.CheckPaths(target.cwd, []string{target.path})
			wantTight := rapidOracleCheckPaths(f.home, tightCanon, target.cwd, []string{target.path})
			wantWide := rapidOracleCheckPaths(f.home, wideCanon, target.cwd, []string{target.path})
			if (dTight.Action() == Allow) != wantTight || (dWide.Action() == Allow) != wantWide {
				t.Fatalf("random pair decision mismatch for %q: tight=%+v want=%v wide=%+v want=%v", target.path, dTight, wantTight, dWide, wantWide)
			}
			if dTight.Action() == Allow && dWide.Action() != Allow {
				t.Fatalf("random tightening widened %q: tight=%+v wide=%+v", target.path, dTight, dWide)
			}
		}
	})
	rapidRequireBranchHits(t, hits, required)
}

func rapidRunWithSupported(supported bool, body func()) {
	restore := ossandbox.SetSupportedForTest(func() bool { return supported })
	defer restore()
	body()
}

// TestRapidModesAndConfinementNeverWiden checks mode ordering, OS confinement gating and shell
// versus file tool decisions across every mode, support and confinement combination.
func TestRapidModesAndConfinementNeverWiden(t *testing.T) {
	f := rapidNewPathFixture(t)
	roots := []string{f.root}
	canonicalRoots := rapidOracleCanonicalRoots(f.home, roots)
	insidePath := filepath.Join(f.root, "existing.txt")
	outsidePath := filepath.Join(f.outside, "notes.md")
	tools := []struct {
		name string
		kind string
	}{
		{"Bash", "shell"},
		{"run_command", "shell"},
		{"PowerShell", "shell"},
		{"terminal", "shell"},
		{"Write", "file"},
		{"MultiEdit", "file"},
		{"Read", "other"},
		{"mcp__x__bash", "other"},
		{"larkx_send", "other"},
	}
	type modeCase struct {
		name      string
		mode      string
		active    bool
		violation Action
	}
	modes := []modeCase{
		{name: "off-empty", mode: "", violation: Pass},
		{name: "off-literal", mode: ModeOff, violation: Pass},
		{name: "confirm", mode: ModeConfirm, active: true, violation: Confirm},
		{name: "enforce", mode: ModeEnforce, active: true, violation: Deny},
		{name: "other-active", mode: "audit", active: true, violation: Deny},
	}
	baseBoundaries := make([]Boundary, len(modes))
	for i, mc := range modes {
		baseBoundaries[i] = New(mc.mode, f.home, roots)
	}
	insideRaw, _ := json.Marshal(map[string]string{"file_path": insidePath})
	outsideRaw, _ := json.Marshal(map[string]string{"file_path": outsidePath})
	shellRaw := []byte(`{"command":"echo hi > outside.txt"}`)
	otherRaw := []byte(`{"arbitrary":[1,2,3]}`)
	if !slices.Equal(baseBoundaries[len(modes)-1].roots, canonicalRoots) {
		t.Fatalf("active boundary roots = %v, want %v", baseBoundaries[len(modes)-1].roots, canonicalRoots)
	}

	hits := map[string]int{}
	var required []string
	for _, name := range []string{"supported-true", "supported-false", "confined-true", "confined-false", "file-inside", "file-outside", "shell", "other", "allow", "violation", "pass"} {
		required = append(required, name)
	}
	for _, mc := range modes {
		required = append(required, "mode:"+mc.name)
	}

	rapid.Check(t, func(t *rapid.T) {
		// Randomize tool spelling while keeping the known kind.
		toolPick := tools[rapid.IntRange(0, len(tools)-1).Draw(t, "tool_index")]
		nameCase := rapid.SampledFrom([]string{"lower", "upper", "mixed", "hyphen"}).Draw(t, "name_case")
		toolName := toolPick.name
		switch nameCase {
		case "lower":
			toolName = strings.ToLower(toolName)
		case "upper":
			toolName = strings.ToUpper(toolName)
		case "mixed":
			if len(toolName) > 1 {
				toolName = toolName[:1] + strings.ToLower(toolName[1:])
			}
		case "hyphen":
			toolName = strings.ReplaceAll(strings.ToUpper(toolName), "_", "-")
		}
		raw := shellRaw
		switch toolPick.kind {
		case "file":
			if rapid.Bool().Draw(t, "file_outside") {
				raw = outsideRaw
			} else {
				raw = insideRaw
			}
		case "other":
			raw = otherRaw
		}

		for _, supported := range []bool{false, true} {
			if supported {
				hits["supported-true"]++
			} else {
				hits["supported-false"]++
			}
			rapidRunWithSupported(supported, func() {
				for boundaryIdx, mc := range modes {
					hits["mode:"+mc.name]++
					for _, confined := range []bool{false, true} {
						if confined {
							hits["confined-true"]++
						} else {
							hits["confined-false"]++
						}
						b := baseBoundaries[boundaryIdx].WithOSConfinement(confined)
						// File decisions never depend on OS confinement.
						for _, fileRaw := range [][]byte{insideRaw, outsideRaw} {
							d := b.CheckTool("Write", f.root, fileRaw)
							if !mc.active {
								if d != (Decision{}) {
									t.Fatalf("inactive mode %s changed file decision: %+v", mc.name, d)
								}
								hits["pass"]++
								continue
							}
							var path string
							var input map[string]string
							if err := json.Unmarshal(fileRaw, &input); err != nil {
								t.Fatalf("decode test payload: %v", err)
							}
							path = input["file_path"]
							wantAllow := rapidOracleCheckPaths(f.home, canonicalRoots, f.root, []string{path})
							if wantAllow {
								hits["file-inside"]++
								if d.Action() != Allow {
									t.Fatalf("mode=%s supported=%v confined=%v inside file denied: %+v", mc.name, supported, confined, d)
								}
								hits["allow"]++
							} else {
								hits["file-outside"]++
								if d.Action() != mc.violation {
									t.Fatalf("mode=%s supported=%v confined=%v outside file got %+v want action %d", mc.name, supported, confined, d, mc.violation)
								}
								if d.Kind() != "file write outside writable roots" {
									t.Fatalf("unexpected file violation kind: %+v", d)
								}
								hits["violation"]++
							}
						}
						d := b.CheckTool(toolName, f.root, raw)
						switch toolPick.kind {
						case "shell":
							hits["shell"]++
							if !mc.active {
								if d != (Decision{}) {
									t.Fatalf("inactive mode %s shell decision = %+v", mc.name, d)
								}
								hits["pass"]++
								continue
							}
							if supported && confined {
								if d != (Decision{}) {
									t.Fatalf("confined shell in %s got %+v, want pass", mc.name, d)
								}
								hits["pass"]++
								continue
							}
							if d.Action() != mc.violation || d.Kind() != "shell write boundary requires OS sandbox confinement" {
								t.Fatalf("mode=%s supported=%v confined=%v shell got %+v want action %d", mc.name, supported, confined, d, mc.violation)
							}
							hits["violation"]++
						case "file":
							if strings.EqualFold(strings.TrimSpace(strings.ReplaceAll(toolName, "-", "_")), "write") ||
								strings.EqualFold(strings.TrimSpace(strings.ReplaceAll(toolName, "-", "_")), "multiedit") {
								if mc.active && raw[0] == '{' {
									if bytesContainsAny(raw, []byte(outsidePath)) {
										if d.Action() != mc.violation {
											t.Fatalf("file tool %q mode=%s got %+v want %d", toolName, mc.name, d, mc.violation)
										}
									} else if d.Action() != Allow {
										t.Fatalf("file tool %q mode=%s inside got %+v", toolName, mc.name, d)
									}
								} else if !mc.active && d != (Decision{}) {
									t.Fatalf("inactive file decision = %+v", d)
								}
							}
						default:
							hits["other"]++
							if d != (Decision{}) {
								t.Fatalf("non-write tool %q got %+v", toolName, d)
							}
							hits["pass"]++
						}
					}
				}
			})
		}
	})
	rapidRequireBranchHits(t, hits, required)
}

func bytesContainsAny(raw []byte, needles []byte) bool {
	return strings.Contains(string(raw), string(needles))
}

// TestRapidToolKindNormalization checks shell and file tool-name normalization across case,
// separators, surrounding whitespace and MCP namespaces.
func TestRapidToolKindNormalization(t *testing.T) {
	shellNames := []string{"bash", "powershell", "run_command", "execute_command", "exec_command", "shell", "send_command_input", "terminal"}
	fileNames := []string{"edit", "write", "multiedit", "notebookedit", "edit_file", "write_file", "write_to_file", "replace_file_content", "multi_replace_file_content", "notebook_edit", "apply_patch"}
	otherNames := []string{"", "read", "mcp__lark__larkx_send", "larkx_send", "bashx", "edit2", "run-commandx", "apply_patch_all"}
	hits := map[string]int{}
	required := []string{"shell", "file", "other", "case-upper", "case-mixed", "hyphen", "underscore", "trim"}
	rapid.Check(t, func(t *rapid.T) {
		for _, name := range shellNames {
			hits["shell"]++
			if strings.Contains(name, "_") {
				hits["underscore"]++
			}
			if got := ToolKind(name); got != "shell" {
				t.Fatalf("ToolKind(%q) = %q, want shell", name, got)
			}
			upper := strings.ToUpper(name)
			hits["case-upper"]++
			if got := ToolKind(upper); got != "shell" {
				t.Fatalf("ToolKind(%q) = %q, want shell", upper, got)
			}
			hyphen := strings.ReplaceAll(name, "_", "-")
			hits["hyphen"]++
			if got := ToolKind(hyphen); got != "shell" {
				t.Fatalf("ToolKind(%q) = %q, want shell", hyphen, got)
			}
			padded := " \t" + strings.ToUpper(name) + "\n"
			hits["trim"]++
			if got := ToolKind(padded); got != "shell" {
				t.Fatalf("ToolKind(%q) = %q, want shell", padded, got)
			}
		}
		for _, name := range fileNames {
			hits["file"]++
			if strings.Contains(name, "_") {
				hits["underscore"]++
			}
			if got := ToolKind(name); got != "file" {
				t.Fatalf("ToolKind(%q) = %q, want file", name, got)
			}
			if len(name) > 0 {
				mixed := name[:1] + strings.ToUpper(name[1:])
				hits["case-mixed"]++
				if got := ToolKind(mixed); got != "file" {
					t.Fatalf("ToolKind(%q) = %q, want file", mixed, got)
				}
			}
			hyphen := strings.ReplaceAll(name, "_", "-")
			hits["hyphen"]++
			if got := ToolKind(hyphen); got != "file" {
				t.Fatalf("ToolKind(%q) = %q, want file", hyphen, got)
			}
		}
		for _, name := range otherNames {
			hits["other"]++
			if got := ToolKind(name); got != "" {
				t.Fatalf("ToolKind(%q) = %q, want empty", name, got)
			}
		}
		randomName := rapid.StringMatching(`[A-Za-z][A-Za-z0-9_]{0,12}`).Draw(t, "random_tool")
		_ = ToolKind(randomName)
	})
	rapidRequireBranchHits(t, hits, required)
}

type rapidJSONCase struct {
	name     string
	raw      []byte
	allow    bool
	wantKind string
}

func rapidNestedJSON(depth int, fileValue string) map[string]any {
	if depth == 0 {
		return map[string]any{"file_path": fileValue}
	}
	return map[string]any{"files": []any{rapidNestedJSON(depth-1, fileValue)}}
}

// TestRapidCheckToolJSONFailClosed exercises every recognized path field, nested array/object
// input, recursion depth bound, malformed payload and non-write tool, asserting that only
// verified in-root targets are allowed.
func TestRapidCheckToolJSONFailClosed(t *testing.T) {
	f := rapidNewPathFixture(t)
	roots := []string{f.root}
	canonicalRoots := rapidOracleCanonicalRoots(f.home, roots)
	enforce := New(ModeEnforce, f.home, roots)
	confirm := New(ModeConfirm, f.home, roots)
	fields := []string{"file_path", "filePath", "FilePath", "path", "Path", "notebook_path", "notebookPath", "NotebookPath", "absolute_path", "absolutePath", "AbsolutePath", "target_file", "targetFile", "TargetFile"}
	collections := []string{"paths", "files", "edits", "changes"}
	malformed := []struct {
		name string
		raw  string
	}{
		{"broken-object", "{"},
		{"broken-array", "["},
		{"truncated", `{"file_path":`},
		{"null", "null"},
		{"number-field", `{"file_path":123}`},
		{"nonstring-array", `{"paths":[1,2]}`},
		{"empty-array-object", `{"files":[{"file_path":""}]}`},
		{"empty-object", `{}`},
		{"empty-array", `{"paths":[]}`},
		{"unrecognized-field", `{"command":"rm -rf /"}`},
		{"null-field", `{"file_path":null}`},
	}
	hits := map[string]int{}
	var required []string
	for _, field := range fields {
		required = append(required, "field:"+field)
	}
	for _, collection := range collections {
		required = append(required, "collection:"+collection)
	}
	for _, mc := range malformed {
		required = append(required, "malformed:"+mc.name)
	}
	for _, name := range []string{"multi-conflict", "nested-allowed", "nested-too-deep", "inactive-pass", "mode:" + ModeEnforce, "mode:" + ModeConfirm} {
		required = append(required, name)
	}

	checkCase := func(t *rapid.T, b Boundary, raw []byte, wantAllow bool, wantKind string, mode string) {
		d := b.CheckTool("Write", f.root, raw)
		if wantAllow {
			if d.Action() != Allow || d.Kind() != "" || d.Target() != "" || d.Reason() != "" {
				t.Fatalf("%s %s raw=%s got %+v, want Allow", mode, wantKind, raw, d)
			}
			return
		}
		wantAction := Deny
		if mode == ModeConfirm {
			wantAction = Confirm
		}
		if d.Action() != wantAction {
			t.Fatalf("%s raw=%s got action %d (%+v), want %d", mode, raw, d.Action(), d, wantAction)
		}
		if wantKind != "" && d.Kind() != wantKind {
			t.Fatalf("%s raw=%s kind=%q, want %q", mode, raw, d.Kind(), wantKind)
		}
		if !utf8.ValidString(d.Reason()) || !strings.Contains(d.Reason(), "Use agent_send") {
			t.Fatalf("%s raw=%s invalid reason %q", mode, raw, d.Reason())
		}
	}

	rapid.Check(t, func(t *rapid.T) {
		inside := rapidMessyAbs(t, f.root, "a", "b", "notes.md")
		outside := rapidMessyAbs(t, f.outside, "notes.md")
		sibling := rapidMessyAbs(t, f.root2, "trap.txt")
		escape := rapidMessyAbs(t, f.root, "a", "escape", "notes.md")
		credential := rapidMessyAbs(t, f.root, "cred", "id_rsa")
		for _, mode := range []string{ModeEnforce, ModeConfirm} {
			hits["mode:"+mode]++
			b := enforce
			if mode == ModeConfirm {
				b = confirm
			}
			for _, field := range fields {
				for _, path := range []string{inside, outside, sibling, escape, credential} {
					raw, err := json.Marshal(map[string]string{field: path})
					if err != nil {
						t.Fatalf("marshal field %s: %v", field, err)
					}
					hits["field:"+field]++
					wantAllow := rapidOracleCheckPaths(f.home, canonicalRoots, f.root, []string{path})
					wantKind := "file write outside writable roots"
					checkCase(t, b, raw, wantAllow, wantKind, mode)
				}
			}
			// Inside plus outside in a second field, in both orders, must fail closed.
			for _, pair := range [][2]string{{inside, outside}, {outside, inside}, {inside, sibling}} {
				raw, err := json.Marshal(map[string]string{"file_path": pair[0], "path": pair[1]})
				if err != nil {
					t.Fatalf("marshal conflict: %v", err)
				}
				hits["multi-conflict"]++
				checkCase(t, b, raw, false, "file write outside writable roots", mode)
			}
			for _, collection := range collections {
				insideRaw, _ := json.Marshal(map[string]any{collection: []string{inside, inside}})
				hits["collection:"+collection]++
				checkCase(t, b, insideRaw, true, "", mode)
				outsideRaw, _ := json.Marshal(map[string]any{collection: []any{inside, map[string]string{"path": outside}}})
				checkCase(t, b, outsideRaw, false, "file write outside writable roots", mode)
				if collection == "edits" || collection == "changes" {
					editRaw, _ := json.Marshal(map[string]any{collection: []any{map[string]string{"path": inside}}})
					checkCase(t, b, editRaw, true, "", mode)
				}
			}
			// Recursion depth: depth 0..8 is accepted (the path is read), depth 9 and above fails closed.
			for depth := 0; depth <= 10; depth++ {
				raw, err := json.Marshal(rapidNestedJSON(depth, inside))
				if err != nil {
					t.Fatalf("marshal nested %d: %v", depth, err)
				}
				if depth <= 8 {
					hits["nested-allowed"]++
					checkCase(t, b, raw, true, "", mode)
				} else {
					hits["nested-too-deep"]++
					checkCase(t, b, raw, false, "unverified file path", mode)
				}
			}
			for _, mc := range malformed {
				hits["malformed:"+mc.name]++
				checkCase(t, b, []byte(mc.raw), false, "unverified file path", mode)
			}
		}
		// An inactive boundary passes every payload unchanged.
		var inactive Boundary
		for _, raw := range [][]byte{[]byte(`{broken`), []byte(`{"file_path":` + string(mustJSONString(t, outside)) + `}`)} {
			if got := inactive.CheckTool("Write", f.root, raw); got != (Decision{}) {
				t.Fatalf("inactive boundary returned %+v for %s", got, raw)
			}
			hits["inactive-pass"]++
		}
	})
	rapidRequireBranchHits(t, hits, required)
}

func mustJSONString(t *rapid.T, s string) []byte {
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal string: %v", err)
	}
	return raw
}

// TestRapidDecisionAndReasonBounds checks refusal truncation, UTF-8 validity and writable-root
// list bounds for arbitrary path and root strings.
func TestRapidDecisionAndReasonBounds(t *testing.T) {
	f := rapidNewPathFixture(t)
	hits := map[string]int{}
	required := []string{"empty", "short", "exact-256", "over-256", "invalid-utf8", "roots-0", "roots-1", "roots-8", "roots-9", "roots-12", "long-root"}
	rapid.Check(t, func(t *rapid.T) {
		tail := rapid.StringMatching(`[a-z0-9/._-]{1,20}`).Draw(t, "tail")
		base := f.root + "/" + tail
		paths := []struct {
			name string
			path string
		}{
			{name: "empty", path: ""},
			{name: "short", path: base},
			{name: "exact-256", path: "/" + strings.Repeat("a", 255)},
			{name: "over-256", path: "/" + strings.Repeat("b", 300)},
			{name: "invalid-utf8", path: base + string([]byte{0xff, 0xfe, 'x'})},
		}
		for _, pc := range paths {
			hits[pc.name]++
			// Force the violation path regardless of the filesystem: the truncation contract
			// applies to every refused target.
			b := Boundary{mode: ModeEnforce, home: f.home}
			d := b.CheckPaths(f.root, []string{pc.path})
			if d.Action() != Deny {
				t.Fatalf("%s path length %d was not denied: %+v", pc.name, len(pc.path), d)
			}
			wantTarget := pc.path
			switch {
			case pc.path == "":
				wantTarget = "an unspecified write target"
			case len(pc.path) > 256:
				wantTarget = strings.ToValidUTF8(pc.path[:256], "") + "\u2026"
				if !utf8.ValidString(d.Target()) || !strings.HasSuffix(d.Target(), "\u2026") || len(d.Target()) > 259 {
					t.Fatalf("overlong target not bounded/valid: %q", d.Target())
				}
			}
			if d.Target() != wantTarget {
				t.Fatalf("%s target = %q, want %q", pc.name, d.Target(), wantTarget)
			}
			if !utf8.ValidString(d.Reason()) || !strings.Contains(d.Reason(), "Use agent_send") {
				t.Fatalf("%s reason invalid: %q", pc.name, d.Reason())
			}
			denied := d.AsDenied()
			if denied.Action() != Deny || denied.Kind() != d.Kind() || denied.Target() != d.Target() || denied.Reason() != d.Reason() {
				t.Fatalf("%s AsDenied = %+v, want copy of %+v with Deny", pc.name, denied, d)
			}
			reworded := d.WithReason("r")
			if reworded.Action() != d.Action() || reworded.Kind() != d.Kind() || reworded.Target() != d.Target() || reworded.Reason() != "r" {
				t.Fatalf("%s WithReason = %+v", pc.name, reworded)
			}
		}
		outside := filepath.Join(f.base, "outside", "notes.md")
		for _, rootCount := range []int{0, 1, 8, 9, 12} {
			key := map[int]string{0: "roots-0", 1: "roots-1", 8: "roots-8", 9: "roots-9", 12: "roots-12"}[rootCount]
			hits[key]++
			var roots []string
			for i := 0; i < rootCount; i++ {
				root := filepath.Join(f.base, "r"+rapid.StringMatching(`[a-z]{1,3}`).Draw(t, "root_seg"), string(rune('a'+i%26)))
				if i == 0 {
					root = filepath.Join(f.base, "long", strings.Repeat("\u957f", 120), "r0")
					hits["long-root"]++
				}
				roots = append(roots, root)
			}
			b := New(ModeEnforce, f.home, []string{f.root})
			b.roots = roots
			d := b.CheckPaths(f.base, []string{outside})
			if d.Action() != Deny {
				t.Fatalf("roots=%d not denied: %+v", rootCount, d)
			}
			reason := d.Reason()
			if !utf8.ValidString(reason) {
				t.Fatalf("roots=%d reason invalid UTF-8: %q", rootCount, reason)
			}
			if rootCount == 0 {
				if strings.Contains(reason, "Writable directories") {
					t.Fatalf("roots=0 reason lists directories: %q", reason)
				}
				continue
			}
			const marker = "Writable directories: "
			_, after, ok := strings.Cut(reason, marker)
			if !ok {
				t.Fatalf("roots=%d missing directory list: %q", rootCount, reason)
			}
			if rootCount > 8 {
				suffix := " and " + strconv.Itoa(rootCount-8) + " more."
				if !strings.HasSuffix(after, suffix) {
					t.Fatalf("roots=%d list does not end with %q: %q", rootCount, suffix, after)
				}
				after = strings.TrimSuffix(after, suffix)
			} else if !strings.HasSuffix(after, ".") {
				t.Fatalf("roots=%d list missing final period: %q", rootCount, after)
			}
			after = strings.TrimSuffix(after, ".")
			parts := strings.Split(after, ", ")
			wantCount := rootCount
			if wantCount > 8 {
				wantCount = 8
			}
			if len(parts) != wantCount {
				t.Fatalf("roots=%d listed %d entries, want %d: %q", rootCount, len(parts), wantCount, reason)
			}
			for _, item := range parts {
				if !utf8.ValidString(item) {
					t.Fatalf("roots=%d listed invalid UTF-8 entry %q", rootCount, item)
				}
				if len(item) > 203 {
					t.Fatalf("roots=%d listed overlong entry (%d bytes): %q", rootCount, len(item), item)
				}
			}
		}
	})
	rapidRequireBranchHits(t, hits, required)
}
