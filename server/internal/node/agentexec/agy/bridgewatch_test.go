package agy

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestChangeSettlesOnTwoProbes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agy")
	if err := os.WriteFile(path, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := StatBinary(path)
	var c Change
	if c.See(bin, StatBinary(path)) || c.Seen != nil {
		t.Fatalf("same file is a change: %+v", c)
	}
	if err := os.WriteFile(path, []byte("v2-longer"), 0o644); err != nil {
		t.Fatal(err)
	}
	if c.See(bin, StatBinary(path)) {
		t.Fatal("one probe's change restarted")
	}
	if !c.See(bin, StatBinary(path)) {
		t.Fatal("same change on the next probe did not confirm")
	}
	if c.See(bin, StatBinary(path+"-gone")) || c.See(bin, StatBinary("")) {
		t.Fatal("a different change must be seen twice of its own")
	}
	if !c.See(bin, StatBinary("")) || c.Describe(bin) != "agy at "+path+" is gone" {
		t.Fatalf("agy gone description mismatch: %q", c.Describe(bin))
	}
	if c.See(bin, bin) || c.Seen != nil {
		t.Fatal("back to the companion's own agy is no change")
	}
}

func TestBinarySameUsesSameFileAndModTime(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "agy")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := StatBinary(p)
	if !b.Same(StatBinary(p)) {
		t.Fatal("same stat must be equal")
	}
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(p, future, future); err != nil {
		t.Fatal(err)
	}
	if b.Same(StatBinary(p)) {
		t.Fatal("changed mtime must differ")
	}
}

func TestProxyChangeDebounces(t *testing.T) {
	var c ProxyChange
	if c.See("a", "a") {
		t.Fatal("unchanged must not confirm")
	}
	if c.See("a", "b") {
		t.Fatal("first change must not confirm")
	}
	if !c.See("a", "b") {
		t.Fatal("second identical change must confirm")
	}
	if c.See("a", "a") {
		t.Fatal("return to initial resets")
	}
}

func TestChangeLogWaitNilSafe(t *testing.T) {
	bin := Binary{Path: "/usr/local/bin/agy"}
	var nilChange *Change
	nilChange.LogWait(nil, bin)

	var c Change
	c.LogWait(nil, bin)
	if !c.Logged {
		t.Fatal("LogWait(nil, bin) did not mark Logged")
	}
}
