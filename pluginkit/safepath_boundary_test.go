package pluginkit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mustSymlink creates a symbolic link or skips the test when the platform or
// environment does not allow links.
func mustSymlink(t *testing.T, oldname, newname string) {
	t.Helper()
	if err := os.Symlink(oldname, newname); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
}

// TestJoinUnderSymlinkChainEscape exercises a multi-level link chain whose
// final link points outside the root, both through JoinUnder and ResolveUnder.
func TestJoinUnderSymlinkChainEscape(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	inside := filepath.Join(root, "real")
	outside := filepath.Join(base, "outside")
	mustMkdir(t, root)
	mustMkdir(t, inside)
	mustMkdir(t, outside)
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	// root/link-a -> root/real (an internal first hop), then root/real/link-b
	// -> outside: two links are needed to reach the escaping directory.
	mustSymlink(t, inside, filepath.Join(root, "link-a"))
	mustSymlink(t, outside, filepath.Join(inside, "link-b"))

	for _, elems := range [][]string{
		{"link-a", "link-b", "secret.txt"},
		{"link-a", "link-b", "missing", "deep", "file.txt"},
	} {
		if _, err := JoinUnder(root, elems...); err == nil {
			t.Fatalf("JoinUnder(%v) through escaping chain accepted", elems)
		} else {
			requireEscape(t, err)
		}
	}

	abs := filepath.Join(root, "link-a", "link-b", "secret.txt")
	if _, err := ResolveUnder(root, abs); err == nil {
		t.Fatal("ResolveUnder through escaping chain accepted")
	} else {
		requireEscape(t, err)
	}

	// A relative link that climbs out of the root is resolved too.
	mustSymlink(t, filepath.Join("..", "outside"), filepath.Join(root, "relative-out"))
	if _, err := JoinUnder(root, "relative-out", "secret.txt"); err == nil {
		t.Fatal("relative escaping symlink accepted")
	} else {
		requireEscape(t, err)
	}

	// A chain that stays inside the root remains usable and keeps its lexical
	// (not physically resolved) spelling.
	inner2 := filepath.Join(inside, "sub")
	mustMkdir(t, inner2)
	mustSymlink(t, inner2, filepath.Join(inside, "inner-link"))
	got, err := JoinUnder(root, "link-a", "inner-link", "new.txt")
	if err != nil {
		t.Fatalf("internal symlink chain rejected: %v", err)
	}
	if want := filepath.Join(root, "link-a", "inner-link", "new.txt"); got != want {
		t.Fatalf("got %q, want lexical %q", got, want)
	}
}

// TestJoinUnderIntermediateSymlinkDeepMissing confirms that a link sitting in
// the middle of a longer path is evaluated even when every component after it
// does not exist yet.
func TestJoinUnderIntermediateSymlinkDeepMissing(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	mustMkdir(t, root)
	mustMkdir(t, outside)
	mustSymlink(t, outside, filepath.Join(root, "escape-dir"))

	for _, elems := range [][]string{
		{"escape-dir", "a", "b", "c", "new.txt"},
		{"escape-dir", "x"},
	} {
		if _, err := JoinUnder(root, elems...); err == nil {
			t.Fatalf("JoinUnder(%v) through intermediate link accepted", elems)
		} else {
			requireEscape(t, err)
		}
	}

	target := filepath.Join(root, "escape-dir", "deep", "missing", "file")
	if _, err := ResolveUnder(root, target); err == nil {
		t.Fatal("ResolveUnder through intermediate link accepted")
	} else {
		requireEscape(t, err)
	}
}

// TestJoinUnderRepeatedDotDotBounds covers repeated and mixed-separator ".."
// sequences: those that clean back inside the root are allowed, those that
// climb above it are rejected.
func TestJoinUnderRepeatedDotDotBounds(t *testing.T) {
	root := t.TempDir()

	allowed := []struct {
		name    string
		elems   []string
		wantRel string
	}{
		{"up twice back", []string{"a", "b", "..", "..", "c"}, "c"},
		{"alternating", []string{"a", "..", "a", "..", "b"}, "b"},
		{"dot segments", []string{".", "a", ".", "..", "b"}, "b"},
		{"three ups from depth three", []string{"a", "b", "c", "..", "..", "..", "d"}, "d"},
		{"combined fragment", []string{"a/b", "..", "..", "c"}, "c"},
		{"backslash separators", []string{"a\\b", "..", "..", "c"}, "c"},
	}
	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			got, err := JoinUnder(root, tc.elems...)
			if err != nil {
				t.Fatalf("JoinUnder(%v): %v", tc.elems, err)
			}
			if want := filepath.Join(root, tc.wantRel); got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}

	escapes := [][]string{
		{"a", "b", "..", "..", ".."},
		{"a", "..", "..", "outside"},
		{"..", "..", "etc", "passwd"},
		{"a/b/../../../x"},
		{"..\\..\\x"},
		{"a", "b", "..", "..", "..", "etc"},
	}
	for _, elems := range escapes {
		t.Run("reject/"+strings.Join(elems, "/"), func(t *testing.T) {
			if _, err := JoinUnder(root, elems...); err == nil {
				t.Fatalf("JoinUnder(%v) escaped root", elems)
			} else {
				requireEscape(t, err)
			}
		})
	}
}

// TestResolveUnderRootBoundary exercises the root itself and paths that
// clean back to it, including a trailing separator.
func TestResolveUnderRootBoundary(t *testing.T) {
	root := filepath.Clean(t.TempDir())

	for _, target := range []string{".", root, root + string(os.PathSeparator), filepath.Join(root, "a", "..")} {
		got, err := ResolveUnder(root, target)
		if err != nil {
			t.Fatalf("ResolveUnder(%q): %v", target, err)
		}
		if got != root {
			t.Fatalf("ResolveUnder(%q) = %q, want root %q", target, got, root)
		}
	}

	// JoinUnder with no fragments and with a dot segment returns the root.
	if got, err := JoinUnder(root); err != nil || got != root {
		t.Fatalf("JoinUnder() = %q, %v; want root", got, err)
	}
	if got, err := JoinUnder(root, "."); err != nil || got != root {
		t.Fatalf("JoinUnder(.) = %q, %v; want root", got, err)
	}
}

// TestControlAndBiDiBytesStayConfined checks that non-NUL control bytes and
// Unicode bidirectional formatting marks are treated as literal filename
// bytes rather than separators or traversal operators. NUL remains rejected.
//
// The BiDi characters are written as escapes so this source file contains no
// raw bidirectional formatting bytes.
func TestControlAndBiDiBytesStayConfined(t *testing.T) {
	root := t.TempDir()
	const (
		rlo = "\u202e" // RIGHT-TO-LEFT OVERRIDE
		alm = "\u061c" // ARABIC LETTER MARK
	)

	// Literal control characters inside a file name are valid on Unix and must
	// be preserved and confined.
	for _, name := range []string{
		"tab\tname.txt",
		"newline\nname.txt",
		"cr\rname.txt",
		"esc\x1bname.txt",
		"bidi-rlo" + rlo + ".txt",
		"bidi-alm" + alm + ".txt",
	} {
		got, err := JoinUnder(root, name)
		if err != nil {
			t.Fatalf("JoinUnder(%q): %v", name, err)
		}
		if !spPathWithin(root, got) {
			t.Fatalf("result %q outside root %q", got, root)
		}
		if !strings.Contains(got, name) {
			t.Fatalf("literal bytes not preserved: got %q", got)
		}
	}

	// BiDi/control marks glued to ".." must not turn the segment into a
	// traversal operator: it is one literal directory name beneath root.
	tricky := []string{
		rlo + "../outside",
		".." + rlo + "/x",
		alm + "..\\..\\outside",
		"a/" + rlo + "../b/../../outside",
	}
	for _, target := range tricky {
		got, err := ResolveUnder(root, target)
		if err != nil {
			t.Fatalf("ResolveUnder(%q) unexpectedly rejected a literal segment: %v", target, err)
		}
		if !spPathWithin(root, got) {
			t.Fatalf("BiDi-obfuscated path %q escaped root", got)
		}
	}

	// NUL is the one byte that is never a legal name and must still fail closed.
	if _, err := JoinUnder(root, "a\x00b"); err == nil {
		t.Fatal("NUL fragment accepted")
	} else {
		requireEscape(t, err)
	}
	if _, err := ResolveUnder(root, "a\x00b"); err == nil {
		t.Fatal("NUL target accepted")
	} else {
		requireEscape(t, err)
	}
}

// spPathWithin is an independent containment oracle: it uses filepath.Rel
// rather than strings.HasPrefix so a same-prefix sibling cannot pass.
func spPathWithin(root, p string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(p))
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}
