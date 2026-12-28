package pluginkit

import (
	"errors"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"
)

// spPropertySeeds bounds the deterministic combination space. Every seed is
// fixed so a failure reproduces byte-for-byte.
const spPropertySeeds = 16

// spPathWithin is also used by the boundary tests; this file keeps its own
// lexical oracle so the property is checked independently of the primitive.

func spIsAbsoluteRef(ref string) bool {
	if ref == "" {
		return false
	}
	if ref[0] == '/' || ref[0] == '\\' {
		return true
	}
	if len(ref) >= 2 && spIsLetter(ref[0]) && ref[1] == ':' {
		return true
	}
	return filepath.IsAbs(ref)
}

func spIsLetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// spJoinedPath mirrors the lexical segment normalization independently.
func spJoinedPath(root string, elems []string) string {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		rootAbs = root
	}
	segments := make([]string, 0, len(elems))
	for _, elem := range elems {
		for _, seg := range strings.Split(strings.ReplaceAll(elem, `\`, `/`), "/") {
			if seg == "" {
				continue
			}
			segments = append(segments, seg)
		}
	}
	return filepath.Clean(filepath.Join(append([]string{filepath.Clean(rootAbs)}, segments...)...))
}

// spOracleJoin decides whether JoinUnder must reject, and why.
func spOracleJoin(root string, elems []string) (reject bool, reason string) {
	for _, elem := range elems {
		if strings.ContainsRune(elem, 0) {
			return true, "nul"
		}
		if spIsAbsoluteRef(elem) {
			return true, "absolute"
		}
	}
	p := spJoinedPath(root, elems)
	if !spPathWithin(root, p) {
		return true, "escape"
	}
	return false, "ok"
}

// spOracleResolve decides whether ResolveUnder must reject a single target.
func spOracleResolve(root, target string) (reject bool, reason string, path string) {
	rootAbs, _ := filepath.Abs(root)
	rootAbs = filepath.Clean(rootAbs)
	if strings.TrimSpace(target) == "" {
		return true, "empty", rootAbs
	}
	if strings.ContainsRune(target, 0) {
		return true, "nul", rootAbs
	}
	if filepath.Separator != '\\' && (spIsDriveRef(target) || (len(target) > 0 && target[0] == '\\')) {
		return true, "windows-absolute", rootAbs
	}
	normalized := strings.ReplaceAll(target, `\`, `/`)
	var abs string
	if spIsAbsoluteRef(normalized) {
		abs = filepath.Clean(filepath.FromSlash(normalized))
	} else {
		abs = filepath.Clean(filepath.Join(rootAbs, filepath.FromSlash(normalized)))
	}
	if !spPathWithin(rootAbs, abs) {
		return true, "escape", abs
	}
	return false, "ok", abs
}

func spIsDriveRef(ref string) bool {
	return len(ref) >= 2 && spIsLetter(ref[0]) && ref[1] == ':'
}

// TestJoinUnderSeededPathCombinations generates bounded, seeded element
// combinations and compares the primitive against an independent lexical
// oracle. It also proves the generator really covers each rejection class and
// the accepted in-root dotdot branch (anti-vacuity).
func TestJoinUnderSeededPathCombinations(t *testing.T) {
	root := t.TempDir()

	tokens := []string{
		"a", "b", "c", "note.md", "sub", ".", "",
		"..", "../..", "a/..", "b/../c", "a/b/../../c",
		"../../outside", "a/b/../../../x",
		"/etc/passwd", `/etc/hosts`, `\etc\passwd`, "C:/Windows/x", `\\srv\share\x`,
		"ok\x00evil",
		"tab\tname",
		"\u202e../x",
		"\u061c..\\y",
	}

	var cases, accepted, rejNUL, rejAbsolute, rejEscape, inRootDotDot int
	for seed := 0; seed < spPropertySeeds; seed++ {
		rng := rand.New(rand.NewSource(int64(seed + 1)))
		for i := 0; i < 64; i++ {
			n := 1 + rng.Intn(5)
			elems := make([]string, n)
			for j := range elems {
				elems[j] = tokens[rng.Intn(len(tokens))]
			}
			cases++
			wantReject, reason := spOracleJoin(root, elems)
			got, err := JoinUnder(root, elems...)
			if wantReject {
				if err == nil {
					t.Fatalf("seed=%d case=%d elems=%v: oracle rejects (%s) but JoinUnder accepted %q", seed, i, elems, reason, got)
				}
				if !errors.Is(err, ErrPathEscape) {
					t.Fatalf("seed=%d elems=%v: error %v does not wrap ErrPathEscape", seed, elems, err)
				}
				switch reason {
				case "nul":
					rejNUL++
				case "absolute":
					rejAbsolute++
				case "escape":
					rejEscape++
				}
				continue
			}
			if err != nil {
				t.Fatalf("seed=%d elems=%v: oracle accepts but JoinUnder errored: %v", seed, elems, err)
			}
			if want := spJoinedPath(root, elems); got != want {
				t.Fatalf("seed=%d elems=%v: got %q, want %q", seed, elems, got, want)
			}
			accepted++
			if spContainsDotDot(elems) {
				inRootDotDot++
			}
		}
	}

	// Anti-vacuity: the generator must actually reach every security class;
	// otherwise the property could pass by only ever generating safe input.
	if cases == 0 || accepted == 0 {
		t.Fatalf("anti-vacuity: no cases ran (cases=%d accepted=%d)", cases, accepted)
	}
	for name, n := range map[string]int{
		"nul": rejNUL, "absolute": rejAbsolute, "escape": rejEscape, "accepted": accepted,
	} {
		if n == 0 {
			t.Fatalf("anti-vacuity: rejection/accept class %q was never exercised", name)
		}
	}
	if inRootDotDot == 0 {
		t.Fatal("anti-vacuity: no accepted in-root dotdot combination was exercised")
	}
}

// TestResolveUnderSeededTargets checks the single-target API over seeded
// relative and absolute target strings with the same oracle discipline.
func TestResolveUnderSeededTargets(t *testing.T) {
	root := t.TempDir()

	parts := []string{
		"a", "b", "c", "sub", ".", "note.txt", "..", "../..", "a/..",
		"../../outside", "a/b/../../../x", "/etc/passwd", `\etc\passwd`,
		"C:/Windows/x", "ok\x00evil", "\u202e../x", "\u061c../y",
	}

	var cases, accepted, rejEmpty, rejNUL, rejWindows, rejEscape int
	for seed := 0; seed < spPropertySeeds; seed++ {
		rng := rand.New(rand.NewSource(int64(seed + 101)))
		for i := 0; i < 64; i++ {
			n := 1 + rng.Intn(4)
			chosen := make([]string, n)
			for j := range chosen {
				chosen[j] = parts[rng.Intn(len(parts))]
			}
			target := strings.Join(chosen, "/")
			if rng.Intn(4) == 0 {
				target = "/" + target
			}
			cases++
			wantReject, reason, wantPath := spOracleResolve(root, target)
			got, err := ResolveUnder(root, target)
			if wantReject {
				if err == nil {
					t.Fatalf("seed=%d case=%d target=%q: oracle rejects (%s) but ResolveUnder accepted %q", seed, i, target, reason, got)
				}
				if !errors.Is(err, ErrPathEscape) {
					t.Fatalf("seed=%d target=%q: error %v does not wrap ErrPathEscape", seed, target, err)
				}
				switch reason {
				case "empty":
					rejEmpty++
				case "nul":
					rejNUL++
				case "windows-absolute":
					rejWindows++
				case "escape":
					rejEscape++
				}
				continue
			}
			if err != nil {
				t.Fatalf("seed=%d target=%q: oracle accepts but ResolveUnder errored: %v", seed, target, err)
			}
			if got != wantPath {
				t.Fatalf("seed=%d target=%q: got %q, want %q", seed, target, got, wantPath)
			}
			accepted++
		}
	}

	if cases == 0 || accepted == 0 {
		t.Fatalf("anti-vacuity: no cases ran (cases=%d accepted=%d)", cases, accepted)
	}
	requiredClasses := map[string]int{
		"nul": rejNUL, "escape": rejEscape, "accepted": accepted,
	}
	// The Windows-style absolute-reference branch in the oracle is host-only:
	// on Windows a drive/leading-backslash target is classified as an ordinary
	// absolute path and rejected via the escape class instead.
	if filepath.Separator != '\\' {
		requiredClasses["windows"] = rejWindows
	}
	for name, n := range requiredClasses {
		if n == 0 {
			t.Fatalf("anti-vacuity: class %q was never exercised (empty=%d)", name, rejEmpty)
		}
	}
}

func spContainsDotDot(elems []string) bool {
	for _, e := range elems {
		if strings.Contains(e, "..") {
			return true
		}
	}
	return false
}

// TestPathOracleHasTeeth proves the test oracle itself is not vacuous: it must
// flag a canonical escape and the classic same-prefix sibling confusion.
func TestPathOracleHasTeeth(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "app")
	sibling := filepath.Join(base, "app-evil")

	if reject, _ := spOracleJoin(root, []string{"..", "app-evil", "secret"}); !reject {
		t.Fatal("oracle failed to flag sibling traversal")
	}
	if spPathWithin(root, filepath.Join(sibling, "secret")) {
		t.Fatal("spPathWithin accepted same-prefix sibling")
	}
	if !spPathWithin(root, root) {
		t.Fatal("oracle rejected root itself")
	}
	if got, err := JoinUnder(root, "a", "..", "b"); err != nil || got != filepath.Join(root, "b") {
		t.Fatalf("in-root dotdot rejected: %q %v", got, err)
	}
}
