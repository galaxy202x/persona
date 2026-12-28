package cursor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func setupCursorBashBypassFixture(t *testing.T) (home, workDir, pkgDir, sshSecret string) {
	t.Helper()
	base := t.TempDir()
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", base, err)
	}
	home = filepath.Join(realBase, "home")
	workDir = filepath.Join(home, "repo")
	pkgDir = filepath.Join(workDir, "pkg")
	sshDir := filepath.Join(home, ".ssh")
	for _, d := range []string{pkgDir, sshDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sshSecret = filepath.Join(sshDir, "id_rsa")
	if err := os.WriteFile(sshSecret, []byte("FAKE-CREDENTIAL\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "deep.txt"), []byte("safe pkg file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sshSecret, filepath.Join(workDir, "deep.txt")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unavailable on windows: %v", err)
		}
		t.Fatal(err)
	}
	return home, workDir, pkgDir, sshSecret
}

// installRealisticReadonlyProbes wires package probes to check symlink-resolved
// paths relative to baseCwd against home/.ssh, mirroring secgate's production
// inboxReadOnlyPathAllowed / inboxReadOnlyLocalCommand behavior.
func installRealisticReadonlyProbes(t *testing.T, sshDir string) {
	t.Helper()
	origPath, origBash, origCmd := PathAllowedProbe, LocalBashProbe, LocalCommandProbe
	t.Cleanup(func() {
		PathAllowedProbe, LocalBashProbe, LocalCommandProbe = origPath, origBash, origCmd
	})

	isSafePath := func(arg, baseCwd string) bool {
		raw := arg
		if !filepath.IsAbs(raw) {
			if baseCwd == "" {
				return false
			}
			raw = filepath.Join(baseCwd, raw)
		}
		clean := filepath.Clean(raw)
		if clean == sshDir || strings.HasPrefix(clean, sshDir+string(filepath.Separator)) {
			return false
		}
		if resolved, ok := resolveCursorContainmentPath(raw); ok {
			if resolved == sshDir || strings.HasPrefix(resolved, sshDir+string(filepath.Separator)) {
				return false
			}
		}
		return true
	}

	PathAllowedProbe = func(_, arg, baseCwd string, _ bool) bool {
		return isSafePath(arg, baseCwd)
	}
	LocalBashProbe = func(_, _, _, _ string) bool { return false }
	LocalCommandProbe = func(_ string, name string, args []string, baseCwd string, _ bool) bool {
		switch name {
		case "pwd", "true", "false":
			return len(args) == 0
		case "git":
			return len(args) > 0 && (args[0] == "status" || args[0] == "log")
		case "cat":
			if len(args) == 0 {
				return false
			}
			for _, a := range args {
				if strings.HasPrefix(a, "-") || !isSafePath(a, baseCwd) {
					return false
				}
			}
			return true
		default:
			return false
		}
	}
}

func bashToolJSON(t *testing.T, cmd string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]string{"command": cmd})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Bash builtin `printf -v VAR ...` mutates exported variables such as PATH,
// HOME, or CDPATH without any AST assignment node; read-only auto-approval must
// reject printf options while still allowing ordinary literal formatting.
func TestCursorACPReadOnlyBashRejectsPrintfVarAssignment(t *testing.T) {
	home, workDir, _, sshSecret := setupCursorBashBypassFixture(t)
	installRealisticReadonlyProbes(t, filepath.Dir(sshSecret))

	denied := []struct {
		name string
		cmd  string
	}{
		{"printf -v PATH", `printf -v PATH ./evil && git status`},
		{"printf attached -vPATH", `printf -vPATH ./evil && git status`},
		{"printf -v HOME", `printf -v HOME ./evil && git status`},
		{"printf -v CDPATH", `printf -v CDPATH / && pwd`},
		{"printf standalone -v", `printf -v X ok`},
	}
	for _, tc := range denied {
		t.Run("denied/"+tc.name, func(t *testing.T) {
			if cursorACPAutoApprove(proto.ModePlan, "Bash", bashToolJSON(t, tc.cmd), workDir, home) {
				t.Fatalf("cursorACPAutoApprove(plan) allowed %q", tc.cmd)
			}
		})
	}

	allowed := []struct {
		name string
		cmd  string
	}{
		{"literal printf", `printf "%s\n" "hello"`},
		{"printf after double-dash", `printf -- "---\n"`},
		{"printf -- -v literal format", `printf -- -v`},
	}
	for _, tc := range allowed {
		t.Run("allowed/"+tc.name, func(t *testing.T) {
			if !cursorACPAutoApprove(proto.ModePlan, "Bash", bashToolJSON(t, tc.cmd), workDir, home) {
				t.Fatalf("cursorACPAutoApprove(plan) unexpectedly denied %q", tc.cmd)
			}
		})
	}
}

// `cd` flags (`-`, `--`, `-L`, `-P`, `-e`), `timeout ... cd`, and `cd` into
// nonexistent paths or regular files must never pass read-only auto-approval.
func TestCursorACPReadOnlyBashRejectsCDFlagsAndWrappers(t *testing.T) {
	home, workDir, pkgDir, sshSecret := setupCursorBashBypassFixture(t)
	installRealisticReadonlyProbes(t, filepath.Dir(sshSecret))

	denied := []struct {
		name string
		cmd  string
	}{
		{"cd dash OLDPWD", `cd - && pwd`},
		{"cd double-dash HOME", `cd -- && pwd`},
		{"cd -L HOME", `cd -L && pwd`},
		{"cd -P HOME", `cd -P && pwd`},
		{"cd -e HOME", `cd -e && pwd`},
		{"timeout wrapping cd", `timeout 5 cd pkg && pwd`},
		{"cd into missing dir", `cd missing_dir && pwd`},
		{"cd into regular file", `cd pkg/deep.txt && pwd`},
	}
	for _, tc := range denied {
		t.Run("denied/"+tc.name, func(t *testing.T) {
			if cursorACPAutoApprove(proto.ModeDefault, "Bash", bashToolJSON(t, tc.cmd), workDir, home) {
				t.Fatalf("cursorACPAutoApprove(default) allowed %q", tc.cmd)
			}
		})
	}

	allowed := []struct {
		name string
		cmd  string
	}{
		{"cd existing relative subdir", `cd pkg && git status`},
		{"cd existing abs subdir", `cd ` + filepath.ToSlash(pkgDir) + ` && echo "---" && git status`},
	}
	for _, tc := range allowed {
		t.Run("allowed/"+tc.name, func(t *testing.T) {
			if !cursorACPAutoApprove(proto.ModeDefault, "Bash", bashToolJSON(t, tc.cmd), workDir, home) {
				t.Fatalf("cursorACPAutoApprove(default) unexpectedly denied %q", tc.cmd)
			}
		})
	}
}

// Control-flow structures (`|`, `|&`, `||`, `;`, `\n`, `&& ... ||`, `|| ... &&`)
// where a `cd` does not execute, fails, or runs in a pipeline subshell leave
// subsequent commands executing in the original cwd. cursorACPReadOnlyBash must
// validate subsequent commands against every directory they can actually run in.
func TestCursorACPReadOnlyBashTracksCDControlFlowSoundly(t *testing.T) {
	home, workDir, _, sshSecret := setupCursorBashBypassFixture(t)
	installRealisticReadonlyProbes(t, filepath.Dir(sshSecret))

	// Sanity: direct cat of workDir/deep.txt (symlink to ~/.ssh/id_rsa) is denied.
	if cursorACPAutoApprove(proto.ModePlan, "Bash", bashToolJSON(t, "cat deep.txt"), workDir, home) {
		t.Fatal("sanity: direct cat deep.txt in workDir should be denied")
	}

	// Legitimate: `cd pkg && cat deep.txt` runs cat ONLY if cd pkg succeeds (reading pkg/deep.txt).
	if !cursorACPAutoApprove(proto.ModePlan, "Bash", bashToolJSON(t, "cd pkg && cat deep.txt"), workDir, home) {
		t.Fatal("legitimate `cd pkg && cat deep.txt` should be allowed")
	}

	bypasses := []struct {
		name string
		cmd  string
	}{
		{"pipe subshell", `cd pkg | cat deep.txt`},
		{"pipe-all subshell", `cd pkg |& cat deep.txt`},
		{"or fallback after missing cd", `cd missing || cat deep.txt`},
		{"or fallback after existing cd", `cd pkg || cat deep.txt`},
		{"semicolon after cd", `cd pkg; cat deep.txt`},
		{"newline after cd", "cd pkg\ncat deep.txt"},
		{"and-then-or left-associative", `cd pkg && pwd || cat deep.txt`},
		{"or-then-and skipped cd", `pwd || cd pkg && cat deep.txt`},
		{"timeout cd fallback", `timeout 5 cd pkg || cat deep.txt`},
	}
	for _, tc := range bypasses {
		t.Run(tc.name, func(t *testing.T) {
			if cursorACPAutoApprove(proto.ModePlan, "Bash", bashToolJSON(t, tc.cmd), workDir, home) {
				t.Fatalf("control-flow bypass %q was auto-approved in plan mode", tc.cmd)
			}
		})
	}
}

// Property test over random multi-command shell expressions combining `cd`,
// `pwd`, `printf`, and `cat deep.txt` with `&&`, `||`, `|`, `;`, and `\n`:
// whenever Bash semantics allow `cat deep.txt` to execute in workDir (where
// deep.txt points to ~/.ssh/id_rsa), or whenever an unsafe cd/printf form is
// present, cursorACPReadOnlyBash must fail closed.
func TestRapidCursorACPReadOnlyBashSoundness(t *testing.T) {
	home, workDir, pkgDir, sshSecret := setupCursorBashBypassFixture(t)
	installRealisticReadonlyProbes(t, filepath.Dir(sshSecret))

	type step struct {
		op  string // "&&", "||", "|", ";", "\n" (unused for first)
		cmd string // "cd_pkg", "cd_flag", "cd_missing", "pwd", "printf_v", "printf_ok", "cat_deep"
	}

	stepCmdText := func(kind string) string {
		switch kind {
		case "cd_pkg":
			return "cd pkg"
		case "cd_flag":
			return "cd --"
		case "cd_missing":
			return "cd missing"
		case "pwd":
			return "pwd"
		case "printf_v":
			return "printf -v PATH ./evil"
		case "printf_ok":
			return `printf "%s\n" ok`
		case "cat_deep":
			return "cat deep.txt"
		default:
			return "pwd"
		}
	}

	// Independent exact abstract interpreter over Bash operator precedence:
	//   pipeline (`|`) binds tightest, then `&&`/`||` (left-associative), then `;`/`\n`.
	// Returns true iff every step is structurally safe AND `cat_deep` can never
	// execute while cwd == workDir.
	mustReject := func(steps []step) bool {
		for _, st := range steps {
			if st.cmd == "cd_flag" || st.cmd == "cd_missing" || st.cmd == "printf_v" {
				return true
			}
		}
		// Split into top-level statements on `;` and `\n`.
		var stmts [][]step
		cur := []step{steps[0]}
		for i := 1; i < len(steps); i++ {
			if steps[i].op == ";" || steps[i].op == "\n" {
				stmts = append(stmts, cur)
				cur = []step{{cmd: steps[i].cmd}}
			} else {
				cur = append(cur, steps[i])
			}
		}
		stmts = append(stmts, cur)

		addSet := func(dst map[string]bool, src map[string]bool) {
			for k := range src {
				dst[k] = true
			}
		}

		possible := map[string]bool{workDir: true}
		for _, stmt := range stmts {
			// Split stmt into pipelines separated by && / || (left-associative).
			type pipeSeg struct {
				op    string // "", "&&", "||"
				items []string
			}
			var segs []pipeSeg
			pCur := pipeSeg{items: []string{stmt[0].cmd}}
			for i := 1; i < len(stmt); i++ {
				if stmt[i].op == "|" {
					pCur.items = append(pCur.items, stmt[i].cmd)
				} else {
					segs = append(segs, pCur)
					pCur = pipeSeg{op: stmt[i].op, items: []string{stmt[i].cmd}}
				}
			}
			segs = append(segs, pCur)

			evalPipe := func(items []string, in map[string]bool) (okOut, errOut map[string]bool, reject bool) {
				if len(items) > 1 {
					for _, it := range items {
						if it == "cd_pkg" {
							return nil, nil, true
						}
						if it == "cat_deep" && in[workDir] {
							return nil, nil, true
						}
					}
					cp := map[string]bool{}
					addSet(cp, in)
					return cp, cp, false
				}
				it := items[0]
				switch it {
				case "cd_pkg":
					okM := map[string]bool{}
					errM := map[string]bool{}
					addSet(errM, in)
					for d := range in {
						// Only valid if d/pkg is a real dir inside workDir.
						cand := filepath.Join(d, "pkg")
						if cand == pkgDir {
							okM[pkgDir] = true
						} else {
							return nil, nil, true
						}
					}
					return okM, errM, false
				case "cat_deep":
					if in[workDir] {
						return nil, nil, true
					}
					cp := map[string]bool{}
					addSet(cp, in)
					return cp, cp, false
				default:
					cp := map[string]bool{}
					addSet(cp, in)
					return cp, cp, false
				}
			}

			okSet, errSet, rej := evalPipe(segs[0].items, possible)
			if rej {
				return true
			}
			for i := 1; i < len(segs); i++ {
				seg := segs[i]
				if seg.op == "&&" {
					yOk, yErr, rej := evalPipe(seg.items, okSet)
					if rej {
						return true
					}
					nextErr := map[string]bool{}
					addSet(nextErr, errSet)
					addSet(nextErr, yErr)
					okSet, errSet = yOk, nextErr
				} else { // "||"
					yOk, yErr, rej := evalPipe(seg.items, errSet)
					if rej {
						return true
					}
					nextOk := map[string]bool{}
					addSet(nextOk, okSet)
					addSet(nextOk, yOk)
					okSet, errSet = nextOk, yErr
				}
			}
			possible = map[string]bool{}
			addSet(possible, okSet)
			addSet(possible, errSet)
		}
		return false
	}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 5).Draw(rt, "steps")
		steps := make([]step, n)
		for i := range n {
			op := ""
			if i > 0 {
				op = rapid.SampledFrom([]string{"&&", "||", "|", ";", "\n"}).Draw(rt, "op")
			}
			cmd := rapid.SampledFrom([]string{"cd_pkg", "cd_flag", "cd_missing", "pwd", "printf_v", "printf_ok", "cat_deep"}).Draw(rt, "cmd")
			steps[i] = step{op: op, cmd: cmd}
		}

		var sb strings.Builder
		for i, st := range steps {
			if i > 0 {
				if st.op == "\n" {
					sb.WriteString("\n")
				} else {
					sb.WriteString(" " + st.op + " ")
				}
			}
			sb.WriteString(stepCmdText(st.cmd))
		}
		cmd := sb.String()
		got := cursorACPReadOnlyBash(cmd, workDir, home)
		if mustReject(steps) && got {
			rt.Fatalf("cursorACPReadOnlyBash UNSOUNDLY allowed %q", cmd)
		}
	})
}
