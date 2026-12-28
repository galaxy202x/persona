package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

// storeStrp returns a pointer to a copy of s, for kernel inputs.
func storeStrp(s string) *string { return &s }

// buildRichState populates a base through the kernel edit API: two linked types, flows, relations, rollups, views, a
// status change, a derivation and a drop that unlinks a relation.
func buildRichState(b *kernel.Base, now time.Time) error {
	if _, err := b.PutSpace(kernel.SpaceInput{ID: "work", Name: storeStrp("工作"), About: storeStrp("说明")}); err != nil {
		return err
	}
	sp, err := b.Space("work")
	if err != nil {
		return err
	}
	if err := sp.PutType(kernel.Type{
		Key: "project", Name: "项目",
		Flow: []kernel.Stage{
			{Name: "计划", Phase: kernel.Todo}, {Name: "进行", Phase: kernel.Doing},
			{Name: "完成", Phase: kernel.Done}, {Name: "放弃", Phase: kernel.Dropped},
		},
		Props: []kernel.Prop{
			{Key: "summary", Name: "简介", Kind: kernel.KindText},
			{Key: "budget", Name: "预算", Kind: kernel.KindNumber, Unit: "元"},
		},
	}, now); err != nil {
		return err
	}
	if err := sp.PutType(kernel.Type{
		Key: "task", Name: "任务",
		Flow: []kernel.Stage{
			{Name: "待办", Phase: kernel.Todo}, {Name: "进行", Phase: kernel.Doing},
			{Name: "完成", Phase: kernel.Done}, {Name: "取消", Phase: kernel.Dropped},
		},
		Props: []kernel.Prop{
			{Key: "project", Name: "项目", Kind: kernel.KindRelation, Target: "project", Back: "任务"},
			{Key: "cost", Name: "花费", Kind: kernel.KindNumber, Unit: "元"},
			{Key: "due", Name: "截止", Kind: kernel.KindDate},
			{Key: "urgent", Name: "紧急", Kind: kernel.KindBoolean},
			{Key: "link", Name: "链接", Kind: kernel.KindURL},
			{Key: "note", Name: "备注", Kind: kernel.KindText},
		},
		Views: []kernel.View{{Name: "看板", Kind: "board"}},
	}, now); err != nil {
		return err
	}
	// Replace project with its full definition now that task and task.project exist.
	if err := sp.PutType(kernel.Type{
		Key: "project", Name: "项目",
		Flow: []kernel.Stage{
			{Name: "计划", Phase: kernel.Todo}, {Name: "进行", Phase: kernel.Doing},
			{Name: "完成", Phase: kernel.Done}, {Name: "放弃", Phase: kernel.Dropped},
		},
		Props: []kernel.Prop{
			{Key: "summary", Name: "简介", Kind: kernel.KindText},
			{Key: "budget", Name: "预算", Kind: kernel.KindNumber, Unit: "元"},
			{Key: "picks", Name: "挑选", Kind: kernel.KindRelation, Target: "task", Many: true, Back: "项目"},
			{Key: "task_count", Name: "任务数", Kind: kernel.KindRollup, Via: "task.project", Op: "count"},
			{Key: "done_pct", Name: "完成度", Kind: kernel.KindRollup, Via: "task.project", Op: "percent_done"},
			{Key: "cost_sum", Name: "总花费", Kind: kernel.KindRollup, Via: "task.project", Op: "sum", Of: "cost", Unit: "元"},
		},
		Card:  kernel.Card{Lead: "summary", Pills: []string{"budget"}, Progress: &kernel.Ratio{Of: "done_pct"}},
		Views: []kernel.View{{Name: "列表", Kind: "list", Lens: kernel.Lens{Group: "status"}}},
	}, now); err != nil {
		return err
	}
	p, err := sp.PutEntity(b, kernel.EntityInput{Type: "project", Title: storeStrp("项目一"),
		Values: map[string]any{"summary": "说明", "budget": 100.0}}, now)
	if err != nil {
		return err
	}
	t1, err := sp.PutEntity(b, kernel.EntityInput{Type: "task", Title: storeStrp("任务一"),
		Values: map[string]any{"project": p.ID, "cost": 30.0, "due": "2026-12-31", "urgent": true,
			"link": "https://example.com/1", "note": "备注"}}, now)
	if err != nil {
		return err
	}
	t2, err := sp.PutEntity(b, kernel.EntityInput{Type: "task", Title: storeStrp("任务二"),
		Values: map[string]any{"project": p.ID, "cost": 20.0}}, now)
	if err != nil {
		return err
	}
	if _, err := sp.PutEntity(b, kernel.EntityInput{ID: t1.ID, Status: storeStrp("进行")}, now); err != nil {
		return err
	}
	if _, err := sp.PutEntity(b, kernel.EntityInput{ID: t1.ID, Status: storeStrp("完成")}, now); err != nil {
		return err
	}
	if _, err := sp.Derive(b, t2.ID, "task", "", now); err != nil {
		return err
	}
	if _, err := sp.PutEntity(b, kernel.EntityInput{ID: p.ID, Values: map[string]any{"picks": []any{t1.ID, t2.ID}}}, now); err != nil {
		return err
	}
	if _, err := sp.Drop(t2.ID); err != nil {
		return err
	}
	return nil
}

// TestRichStatePersistenceRoundTrip saves a rich state, reopens it from a fresh store and checks that the persisted
// document matches the live state, rollups evaluate as expected, and foreign changes are detected.
func TestRichStatePersistenceRoundTrip(t *testing.T) {
	s, dir := newStore(t, false)
	if err := s.Update(buildRichState); err != nil {
		t.Fatalf("build rich state: %v", err)
	}
	raw := fileBytes(t, dir)
	if raw == nil || !bytes.HasSuffix(raw, []byte("}\n")) {
		t.Fatalf("persisted file does not end with one newline: %q", raw)
	}
	assertNoTempFiles(t, dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		switch e.Name() {
		case fileName, lockName:
		default:
			t.Fatalf("unexpected file in data directory: %s", e.Name())
		}
	}

	var captured []byte
	fresh := Open(dir)
	if err := fresh.View(func(b *kernel.Base) error {
		var err error
		captured, err = json.Marshal(b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	decoded, err := decode(filepath.Join(dir, fileName), raw, true)
	if err != nil {
		t.Fatalf("decode persisted file: %v", err)
	}
	fromFile, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(captured, fromFile) {
		t.Fatal("state read through a fresh store differs from the persisted document")
	}
	if err := fresh.View(func(b *kernel.Base) error {
		sp, err := b.Space("work")
		if err != nil {
			return err
		}
		if len(sp.Types) != 2 || len(sp.Entities) != 3 {
			return errors.New("unexpected type or entity count after reopen")
		}
		w := kernel.Open(sp)
		var project *kernel.Entity
		for _, e := range sp.Entities {
			if e.Type == "project" {
				project = e
			}
		}
		if project == nil {
			return errors.New("project entity missing")
		}
		for _, tc := range []struct {
			prop string
			want float64
		}{{"task_count", 2}, {"done_pct", 0.5}, {"cost_sum", 50}} {
			got, ok := w.Value(project, tc.prop).(float64)
			if !ok || got != tc.want {
				return errors.New("rollup " + tc.prop + " did not survive the round trip")
			}
		}
		picks, ok := project.Values["picks"].([]string)
		if !ok || len(picks) != 1 {
			return errors.New("drop did not unlink the dropped task from picks")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// A change through the reopened store is a foreign change to the original store.
	if err := fresh.Update(func(b *kernel.Base, _ time.Time) error {
		sp, err := b.Space("work")
		if err != nil {
			return err
		}
		sp.Name = "书房"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !s.Changed() {
		t.Fatal("original store did not notice the reopened store's update")
	}
	if got := spaceName(t, s); got != "书房" {
		t.Fatalf("name after foreign update = %q, want 书房", got)
	}
	assertNoTempFiles(t, dir)
}

// TestRepeatedUpdatesAndFailuresLeaveNoTempFiles interleaves successful saves with refused updates and checks that
// the data directory only ever holds the state file and the lock file.
func TestRepeatedUpdatesAndFailuresLeaveNoTempFiles(t *testing.T) {
	s, dir := newStore(t, false)
	refused := errors.New("refused")
	for i := 0; i < 16; i++ {
		if err := s.Update(func(b *kernel.Base, _ time.Time) error {
			b.Seq++
			if len(b.Spaces) == 0 {
				b.Spaces = valid("家").Spaces
			}
			return nil
		}); err != nil {
			t.Fatalf("update %d: %v", i, err)
		}
		before := fileBytes(t, dir)
		if err := s.Update(func(b *kernel.Base, _ time.Time) error {
			b.Seq = 999
			return refused
		}); !errors.Is(err, refused) {
			t.Fatalf("callback refusal = %v", err)
		}
		if err := s.Update(func(b *kernel.Base, _ time.Time) error {
			b.Format = 2
			return nil
		}); err == nil {
			t.Fatal("invariant refusal accepted")
		}
		if after := fileBytes(t, dir); !bytes.Equal(before, after) {
			t.Fatalf("refused update %d changed the file", i)
		}
		assertNoTempFiles(t, dir)
	}
	var seq uint64
	if err := s.View(func(b *kernel.Base) error { seq = b.Seq; return nil }); err != nil {
		t.Fatal(err)
	}
	if seq != 16 {
		t.Fatalf("seq = %d, want 16", seq)
	}
}

// TestWriteAtomicMtimeBumpAndFailureCleanup checks that a save bumps the stamp past the replaced version, uses mode
// 0600 on POSIX systems, and removes its temporary file when the rename fails.
func TestWriteAtomicMtimeBumpAndFailureCleanup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, fileName)
	if err := writeAtomic(path, []byte("old"), time.Time{}); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Hour)
	if err := writeAtomic(path, []byte("new"), future); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().After(future) {
		t.Fatalf("mtime %v did not move past %v", fi.ModTime(), future)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new" {
		t.Fatalf("content = %q, want new", got)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %o, want 600", fi.Mode().Perm())
	}
	assertNoTempFiles(t, dir)

	parent := t.TempDir()
	targetDir := filepath.Join(parent, "target")
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(targetDir, []byte("x"), time.Time{}); err == nil {
		t.Fatal("writeAtomic over a directory succeeded")
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "target" {
			t.Fatalf("failed writeAtomic left %s behind", e.Name())
		}
	}
	if fi, err := os.Stat(targetDir); err != nil || !fi.IsDir() {
		t.Fatalf("failed writeAtomic changed the target directory: %v %v", fi, err)
	}
}

// TestMemoryStoreFailureKeepsStateAndView checks the in-memory store's rollback and cache behavior across failed and
// successful updates.
func TestMemoryStoreFailureKeepsStateAndView(t *testing.T) {
	s := Open("")
	if err := s.View(func(b *kernel.Base) error {
		if b.Format != 1 || b.Seq != 0 || len(b.Spaces) != 0 {
			return errors.New("unexpected initial memory state")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	refused := errors.New("refused")
	if err := s.Update(func(b *kernel.Base, _ time.Time) error {
		b.Seq = 9
		return refused
	}); !errors.Is(err, refused) {
		t.Fatalf("refusal = %v", err)
	}
	if err := s.View(func(b *kernel.Base) error {
		if b.Seq != 0 {
			return errors.New("failed first update changed memory state")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(b *kernel.Base, _ time.Time) error {
		b.Seq = 5
		b.Spaces = valid("家").Spaces
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(b *kernel.Base, _ time.Time) error {
		b.Seq = 99
		b.Format = 2
		return nil
	}); err == nil {
		t.Fatal("invalid memory update accepted")
	}
	if err := s.View(func(b *kernel.Base) error {
		if b.Seq != 5 || len(b.Spaces) != 1 || b.Spaces[0].Name != "家" {
			return errors.New("failed update corrupted memory state")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(b *kernel.Base, _ time.Time) error { b.Seq = 6; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.View(func(b *kernel.Base) error {
		if b.Seq != 6 {
			return errors.New("later update not visible")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if s.Changed() {
		t.Fatal("in-memory store reported a change")
	}
}

// TestLockAndLocatorPermissions checks the POSIX permission bits of the lock file and the remembered locator.
func TestLockAndLocatorPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not enforced on Windows")
	}
	s, dir := newStore(t, false)
	if err := s.Update(func(b *kernel.Base, _ time.Time) error {
		b.Spaces = valid("家").Spaces
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, lockName)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("lock file mode: %v %v", fi, err)
	}
	loc := filepath.Join(t.TempDir(), "persona-spaces", "data-dir")
	withLocator(t, func() string { return loc })
	Remember(t.TempDir())
	if fi, err := os.Stat(loc); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("locator file mode: %v %v", fi, err)
	}
	if fi, err := os.Stat(filepath.Dir(loc)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("locator directory mode: %v %v", fi, err)
	}
}
