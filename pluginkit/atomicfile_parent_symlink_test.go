package pluginkit

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// TestWriteFileAtomicThroughParentSymlink documents the documented trust
// boundary: the parent directory is not canonicalized, so a symlinked parent
// is followed. The write must land in the real directory atomically and leave
// no temporary file in either the link path or the physical directory.
func TestWriteFileAtomicThroughParentSymlink(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	mustMkdir(t, real)
	link := filepath.Join(base, "parent-link")
	mustSymlink(t, real, link)

	target := filepath.Join(link, "state.json")
	data := []byte("written-through-parent-link")
	if err := WriteFileAtomic(target, data, 0o600); err != nil {
		t.Fatalf("WriteFileAtomic through parent symlink: %v", err)
	}

	// The lexical path and the physical location observe the same content.
	if got := mustReadFile(t, target); !bytes.Equal(got, data) {
		t.Fatalf("lexical path content = %q, want %q", got, data)
	}
	physical := filepath.Join(real, "state.json")
	if got := mustReadFile(t, physical); !bytes.Equal(got, data) {
		t.Fatalf("physical content = %q, want %q", got, data)
	}
	// POSIX permission bits are not meaningful on Windows, where the mode
	// reports 0666 regardless of the requested perm.
	if runtime.GOOS != "windows" {
		if got := filePerm(t, physical); got != 0o600 {
			t.Fatalf("perm = %o, want 0600", got)
		}
	}

	// The parent link is still a link; only its contents changed.
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		t.Fatal("parent symlink itself was replaced")
	}

	assertNoTemporaryFiles(t, link)
	assertNoTemporaryFiles(t, real)
	entries, err := os.ReadDir(real)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "state.json" {
		t.Fatalf("physical directory entries = %v, want only state.json", entries)
	}
}

// TestWriteFileAtomicReplacesSymlinkToDirectory verifies that rename replaces
// the final symlink entry itself and never follows it into the target
// directory, even when the link points at a directory.
func TestWriteFileAtomicReplacesSymlinkToDirectory(t *testing.T) {
	dir := t.TempDir()
	targetDir := filepath.Join(dir, "realdir")
	mustMkdir(t, targetDir)
	marker := filepath.Join(targetDir, "marker.txt")
	if err := os.WriteFile(marker, []byte("keep-me"), 0o600); err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(dir, "linkdir")
	mustSymlink(t, targetDir, link)

	if err := WriteFileAtomic(link, []byte("regular-file"), 0o600); err != nil {
		t.Fatalf("WriteFileAtomic over symlink-to-directory: %v", err)
	}

	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		t.Fatal("symlink to directory was not replaced by a regular file")
	}
	if got := mustReadFile(t, link); string(got) != "regular-file" {
		t.Fatalf("link path content = %q", got)
	}

	// The directory behind the old link and its contents survive untouched.
	dirInfo, err := os.Stat(targetDir)
	if err != nil || !dirInfo.IsDir() {
		t.Fatalf("target directory was altered: stat err=%v", err)
	}
	if got := mustReadFile(t, marker); string(got) != "keep-me" {
		t.Fatalf("marker inside target directory changed to %q", got)
	}
	assertNoTemporaryFiles(t, dir)
}

// TestWriteFileAtomicConcurrentDistinctTargets proves concurrent writers in
// one directory get unique temporary names and never corrupt a sibling
// target. A barrier releases every goroutine at the same instant.
func TestWriteFileAtomicConcurrentDistinctTargets(t *testing.T) {
	dir := t.TempDir()

	const (
		fileCount = 12
		writes    = 25
	)
	paths := make([]string, fileCount)
	valid := make([]map[string]bool, fileCount)
	for f := range fileCount {
		paths[f] = filepath.Join(dir, fmt.Sprintf("file-%02d.dat", f))
		valid[f] = make(map[string]bool, writes)
		for w := range writes {
			valid[f][afPayload(f, w)] = true
		}
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	var validated atomic.Int64

	for f := range fileCount {
		wg.Add(1)
		go func(f int) {
			defer wg.Done()
			<-start
			for w := range writes {
				payload := []byte(afPayload(f, w))
				if err := WriteFileAtomic(paths[f], payload, 0o640); err != nil {
					t.Errorf("write file %d version %d: %v", f, w, err)
					return
				}
				got, err := os.ReadFile(paths[f])
				if err != nil {
					t.Errorf("read file %d: %v", f, err)
					return
				}
				if !valid[f][string(got)] {
					t.Errorf("file %d observed cross-file/torn content %q", f, got)
					return
				}
				validated.Add(1)
			}
		}(f)
	}

	close(start)
	wg.Wait()

	if got := validated.Load(); got != int64(fileCount*writes) {
		t.Fatalf("validated %d writes, want %d", got, fileCount*writes)
	}

	for f := range fileCount {
		got, err := os.ReadFile(paths[f])
		if err != nil {
			t.Fatalf("final read file %d: %v", f, err)
		}
		if !valid[f][string(got)] {
			t.Fatalf("file %d final content is not one of its versions", f)
		}
		if runtime.GOOS != "windows" {
			if perm := filePerm(t, paths[f]); perm != 0o640 {
				t.Fatalf("file %d perm = %o, want 0640", f, perm)
			}
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != fileCount {
		t.Fatalf("directory has %d entries, want %d (no temp residue)", len(entries), fileCount)
	}
	assertNoTemporaryFiles(t, dir)
}

// TestWriteFileAtomicNonDirectoryParentLeavesNoTemp covers ENOTDIR: a regular
// file used as a parent component fails before any temporary file is created
// and must not modify that file.
func TestWriteFileAtomicNonDirectoryParentLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	original := []byte("i-am-a-regular-file")
	if err := os.WriteFile(blocker, original, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := WriteFileAtomic(filepath.Join(blocker, "state.json"), []byte("x"), 0o600); err == nil {
		t.Fatal("expected error when a parent component is not a directory")
	}

	if got := mustReadFile(t, blocker); !bytes.Equal(got, original) {
		t.Fatalf("blocker file changed to %q", got)
	}
	assertNoTemporaryFiles(t, dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "blocker" {
		t.Fatalf("directory entries = %v, want only blocker", entries)
	}
}

func afPayload(file, version int) string {
	return fmt.Sprintf("file=%02d version=%03d ", file, version) + strings.Repeat("p", 256)
}
