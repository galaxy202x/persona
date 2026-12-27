package pluginkit

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %q: %v", path, err)
	}
	return b
}

func filePerm(t *testing.T, path string) fs.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %q: %v", path, err)
	}
	return info.Mode().Perm()
}

func temporaryFiles(t *testing.T, dir string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, ".*.tmp"))
	if err != nil {
		t.Fatalf("glob temps in %q: %v", dir, err)
	}
	return matches
}

func assertNoTemporaryFiles(t *testing.T, dir string) {
	t.Helper()
	if leftovers := temporaryFiles(t, dir); len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}
}

func TestWriteFileAtomicCreatesNewFileWithDefaultMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	data := []byte(`{"version":1}`)

	if err := WriteFileAtomic(path, data, 0); err != nil {
		t.Fatalf("WriteFileAtomic: %v", err)
	}
	if got := mustReadFile(t, path); !bytes.Equal(got, data) {
		t.Fatalf("content = %q, want %q", got, data)
	}
	if got := filePerm(t, path); got != 0o600 {
		t.Fatalf("perm = %o, want 0600", got)
	}
	assertNoTemporaryFiles(t, dir)
}

func TestWriteFileAtomicOverwritesExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("old-content-long-enough"), 0o644); err != nil {
		t.Fatal(err)
	}

	newData := []byte("new")
	if err := WriteFileAtomic(path, newData, 0o640); err != nil {
		t.Fatalf("WriteFileAtomic: %v", err)
	}
	if got := mustReadFile(t, path); !bytes.Equal(got, newData) {
		t.Fatalf("content = %q, want %q", got, newData)
	}
	if got := filePerm(t, path); got != 0o640 {
		t.Fatalf("perm = %o, want 0640", got)
	}
	assertNoTemporaryFiles(t, dir)
}

func TestWriteFileAtomicPermissions(t *testing.T) {
	cases := []struct {
		name string
		perm fs.FileMode
		want fs.FileMode
	}{
		{"zero defaults to 0600", 0, 0o600},
		{"explicit 0600", 0o600, 0o600},
		{"read only 0400", 0o400, 0o400},
		{"group readable 0640", 0o640, 0o640},
		{"world readable 0644", 0o644, 0o644},
		{"full 0666", 0o666, 0o666},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "state.json")
			if err := WriteFileAtomic(path, []byte("x"), tc.perm); err != nil {
				t.Fatalf("WriteFileAtomic: %v", err)
			}
			if got := filePerm(t, path); got != tc.want {
				t.Fatalf("perm = %o, want %o", got, tc.want)
			}
		})
	}
}

func TestWriteFileAtomicRejectsSpecialBits(t *testing.T) {
	special := []fs.FileMode{
		fs.ModeSetuid | 0o600,
		fs.ModeSetgid | 0o600,
		fs.ModeSticky | 0o600,
		fs.ModeAppend | 0o600,
		fs.ModeDir | 0o600,
	}
	for _, perm := range special {
		t.Run(fmt.Sprintf("%#o", perm), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "state.json")
			if err := WriteFileAtomic(path, []byte("x"), perm); err == nil {
				t.Fatalf("perm %#o was accepted", perm)
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("destination should not exist after invalid perm, stat err=%v", err)
			}
			assertNoTemporaryFiles(t, dir)
		})
	}
}

func TestWriteFileAtomicEmptyData(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "empty.json")

	if err := WriteFileAtomic(path, nil, 0o600); err != nil {
		t.Fatalf("nil data: %v", err)
	}
	if got := mustReadFile(t, path); len(got) != 0 {
		t.Fatalf("nil data wrote %d bytes: %q", len(got), got)
	}

	if err := WriteFileAtomic(path, []byte{}, 0o600); err != nil {
		t.Fatalf("empty data: %v", err)
	}
	if got := mustReadFile(t, path); len(got) != 0 {
		t.Fatalf("empty data wrote %d bytes", len(got))
	}
	if got := filePerm(t, path); got != 0o600 {
		t.Fatalf("perm = %o, want 0600", got)
	}
	assertNoTemporaryFiles(t, dir)
}

func TestWriteFileAtomicLongFileNameBoundary(t *testing.T) {
	dir := t.TempDir()

	// A 255-byte base is the Linux/macOS NAME_MAX boundary. The temporary
	// name must be truncated while the rename still targets the full name.
	longBase := strings.Repeat("a", 255)
	path := filepath.Join(dir, longBase)
	data := []byte("long-name-content")
	if err := WriteFileAtomic(path, data, 0o600); err != nil {
		t.Fatalf("255-byte base: %v", err)
	}
	if got := mustReadFile(t, path); !bytes.Equal(got, data) {
		t.Fatalf("content = %q, want %q", got, data)
	}
	assertNoTemporaryFiles(t, dir)

	// A name beyond NAME_MAX cannot be renamed into place. The truncated
	// temporary file must still be created and then removed without residue.
	tooLong := filepath.Join(dir, strings.Repeat("b", 300))
	if err := WriteFileAtomic(tooLong, data, 0o600); err == nil {
		t.Fatal("300-byte base should fail at rename")
	}
	// Stat on an over-long name fails with ENAMETOOLONG rather than
	// ErrNotExist; either way the destination cannot have been created.
	if _, err := os.Stat(tooLong); err == nil {
		t.Fatal("over-long destination should not exist")
	}
	assertNoTemporaryFiles(t, dir)
}

func TestTruncateBaseNameKeepsUTF8Boundary(t *testing.T) {
	// 80 Chinese characters are 240 bytes: over the 230-byte temp cap but
	// still under the 255-byte NAME_MAX for the final destination.
	base := strings.Repeat("中", 80)
	if len(base) <= maxTempBaseBytes {
		t.Fatalf("setup: %d bytes should exceed %d", len(base), maxTempBaseBytes)
	}
	got := truncateBaseName(base)
	if len(got) > maxTempBaseBytes {
		t.Fatalf("truncated length %d exceeds %d", len(got), maxTempBaseBytes)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("truncated base splits a UTF-8 rune: %q", got)
	}
	if !strings.HasPrefix(base, got) {
		t.Fatal("truncated base is not a byte prefix of the original")
	}
	if pattern := temporaryPattern(base); !utf8.ValidString(pattern) {
		t.Fatalf("temporary pattern is not valid UTF-8: %q", pattern)
	}

	// Short names are untouched.
	short := "state.json"
	if truncateBaseName(short) != short {
		t.Fatalf("short base %q was modified", short)
	}

	// An all-invalid byte name yields no complete rune and falls back.
	if got := truncateBaseName(strings.Repeat("\xff", maxTempBaseBytes+50)); got != "tmp" {
		t.Fatalf("invalid base fallback = %q, want tmp", got)
	}
}

func TestWriteFileAtomicLongMultibyteUTF8Name(t *testing.T) {
	dir := t.TempDir()
	// 240 bytes of valid multibyte UTF-8: past the temp-name cap but within
	// NAME_MAX, so the rename to the full destination name must succeed.
	base := strings.Repeat("中", 80)
	path := filepath.Join(dir, base)
	data := []byte("multibyte-long-name-content")

	if err := WriteFileAtomic(path, data, 0o600); err != nil {
		t.Fatalf("WriteFileAtomic with 240-byte UTF-8 base: %v", err)
	}
	if got := mustReadFile(t, path); !bytes.Equal(got, data) {
		t.Fatalf("content = %q, want %q", got, data)
	}
	if got := filePerm(t, path); got != 0o600 {
		t.Fatalf("perm = %o, want 0600", got)
	}
	assertNoTemporaryFiles(t, dir)
}

func TestWriteFileAtomicRejectsInvalidPaths(t *testing.T) {
	dir := t.TempDir()
	existingDir := filepath.Join(dir, "subdir")
	if err := os.Mkdir(existingDir, 0o700); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		path string
	}{
		{"empty", ""},
		{"trailing separator", filepath.Join(dir, "missing") + string(os.PathSeparator)},
		{"separator only", string(os.PathSeparator)},
		{"existing directory", existingDir},
		{"temp dir itself", dir},
		{"dot base under missing parent", dir + string(os.PathSeparator) + "missing" + string(os.PathSeparator) + "."},
		{"dotdot base under missing parent", dir + string(os.PathSeparator) + "missing" + string(os.PathSeparator) + ".."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := WriteFileAtomic(tc.path, []byte("x"), 0o600); err == nil {
				t.Fatalf("path %q was accepted", tc.path)
			}
		})
	}
	assertNoTemporaryFiles(t, dir)
}

func TestWriteFileAtomicMissingParentDirectoryLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "does-not-exist", "state.json")

	if err := WriteFileAtomic(path, []byte("x"), 0o600); err == nil {
		t.Fatal("expected error for missing parent directory")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("destination should not exist, stat err=%v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("missing parent was created or temp residue exists: %v", entries)
	}
}

func TestWriteFileAtomicFailurePreservesExistingContent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permissions")
	}
	dir := t.TempDir()
	locked := filepath.Join(dir, "locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(locked, "state.json")
	original := []byte("keep-me-complete")
	if err := WriteFileAtomic(path, original, 0o600); err != nil {
		t.Fatal(err)
	}

	// Make the directory unwritable so CreateTemp fails after the original
	// file is in place. Restore permissions before TempDir cleanup.
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	if err := WriteFileAtomic(path, []byte("replacement"), 0o600); err == nil {
		t.Fatal("expected write to fail in read-only directory")
	}
	if got := mustReadFile(t, path); !bytes.Equal(got, original) {
		t.Fatalf("original content changed to %q", got)
	}
	if got := filePerm(t, path); got != 0o600 {
		t.Fatalf("perm changed to %o, want 0600", got)
	}
	assertNoTemporaryFiles(t, locked)
}

func TestWriteFileAtomicReplacesSymlinkInsteadOfTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.txt")
	link := filepath.Join(dir, "link.json")
	if err := os.WriteFile(target, []byte("target-original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	if err := WriteFileAtomic(link, []byte("through-link-path"), 0o600); err != nil {
		t.Fatalf("WriteFileAtomic over symlink: %v", err)
	}

	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		t.Fatal("symlink itself should have been replaced by a regular file")
	}
	if got := mustReadFile(t, link); string(got) != "through-link-path" {
		t.Fatalf("link path content = %q", got)
	}
	if got := mustReadFile(t, target); string(got) != "target-original" {
		t.Fatalf("symlink target was modified: %q", got)
	}
	assertNoTemporaryFiles(t, dir)
}

func TestWriteFileAtomicConcurrentReadersSeeOnlyCompleteVersions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	const versionCount = 32
	versions := make([][]byte, versionCount)
	valid := make(map[string]bool, versionCount)
	for i := range versions {
		versions[i] = []byte(fmt.Sprintf("version-%03d-", i) + strings.Repeat("x", 4096))
		valid[string(versions[i])] = true
	}
	if err := WriteFileAtomic(path, versions[0], 0o600); err != nil {
		t.Fatal(err)
	}

	const writers = 8
	const writesPerWriter = 40
	const readers = 8

	var writerWG, readerWG sync.WaitGroup
	stop := make(chan struct{})

	for w := 0; w < writers; w++ {
		writerWG.Add(1)
		go func(seed int) {
			defer writerWG.Done()
			for i := 0; i < writesPerWriter; i++ {
				v := versions[(seed+i)%versionCount]
				if err := WriteFileAtomic(path, v, 0o600); err != nil {
					t.Errorf("concurrent write: %v", err)
					return
				}
			}
		}(w)
	}

	for r := 0; r < readers; r++ {
		readerWG.Add(1)
		go func() {
			defer readerWG.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				b, err := os.ReadFile(path)
				if err != nil {
					t.Errorf("concurrent read: %v", err)
					return
				}
				if len(b) == 0 || !valid[string(b)] {
					t.Errorf("reader observed torn or unexpected content of %d bytes", len(b))
					return
				}
			}
		}()
	}

	writerWG.Wait()
	close(stop)
	readerWG.Wait()

	final := mustReadFile(t, path)
	if !valid[string(final)] {
		t.Fatalf("final content is not a complete known version (%d bytes)", len(final))
	}
	if got := filePerm(t, path); got != 0o600 {
		t.Fatalf("perm = %o, want 0600", got)
	}
	assertNoTemporaryFiles(t, dir)
}
