package store

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

// raceGate releases every worker at once. Its channel is closed through sync.Once and t.Cleanup, so a failed test
// cannot leave a goroutine blocked on it.
type raceGate struct {
	once sync.Once
	ch   chan struct{}
}

func newRaceGate(t *testing.T) *raceGate {
	t.Helper()
	g := &raceGate{ch: make(chan struct{})}
	t.Cleanup(g.release)
	return g
}

func (g *raceGate) release() { g.once.Do(func() { close(g.ch) }) }

func (g *raceGate) wait() { <-g.ch }

// seedVersioned writes an initial state whose space name matches its sequence number.
func seedVersioned(t *testing.T, s *Store) {
	t.Helper()
	if err := s.Update(func(b *kernel.Base, _ time.Time) error {
		b.Seq = 0
		b.Spaces = valid("v0").Spaces
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// bumpVersion increments the sequence and renames the space in one atomic update.
func bumpVersion(s *Store) error {
	return s.Update(func(b *kernel.Base, _ time.Time) error {
		if len(b.Spaces) != 1 {
			return fmt.Errorf("want one space, got %d", len(b.Spaces))
		}
		b.Seq++
		b.Spaces[0].Name = fmt.Sprintf("v%d", b.Seq)
		return nil
	})
}

// checkVersioned verifies that a snapshot carries a name consistent with its sequence number.
func checkVersioned(b *kernel.Base) error {
	if len(b.Spaces) != 1 {
		return fmt.Errorf("want one space, got %d", len(b.Spaces))
	}
	want := fmt.Sprintf("v%d", b.Seq)
	if b.Spaces[0].Name != want {
		return fmt.Errorf("torn snapshot: seq %d has name %q, want %q", b.Seq, b.Spaces[0].Name, want)
	}
	return nil
}

// collectRaceErrors drains a buffered error channel after all workers finished.
func collectRaceErrors(t *testing.T, errs chan error) {
	t.Helper()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// assertNoTempFiles fails when a save left a temporary file behind.
func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
}

// TestConcurrentReadWriteSnapshots runs concurrent readers and writers on one file store behind a barrier. Every
// reader must see a complete, internally consistent snapshot; no update may be lost or corrupt the file.
func TestConcurrentReadWriteSnapshots(t *testing.T) {
	s, dir := newStore(t, false)
	seedVersioned(t, s)
	const writers, eachWrite = 4, 20
	const readers, eachRead = 6, 150
	gate := newRaceGate(t)
	errs := make(chan error, writers*eachWrite+readers*eachRead+writers+readers)
	var ready, done sync.WaitGroup
	ready.Add(writers + readers)
	done.Add(writers + readers)
	for w := 0; w < writers; w++ {
		go func() {
			defer done.Done()
			ready.Done()
			gate.wait()
			for i := 0; i < eachWrite; i++ {
				if err := bumpVersion(s); err != nil {
					errs <- err
				}
			}
		}()
	}
	for r := 0; r < readers; r++ {
		go func() {
			defer done.Done()
			ready.Done()
			gate.wait()
			for i := 0; i < eachRead; i++ {
				if err := s.View(func(b *kernel.Base) error { return checkVersioned(b) }); err != nil {
					errs <- err
				}
			}
		}()
	}
	ready.Wait()
	gate.release()
	done.Wait()
	collectRaceErrors(t, errs)

	var seq uint64
	if err := s.View(func(b *kernel.Base) error {
		seq = b.Seq
		return checkVersioned(b)
	}); err != nil {
		t.Fatal(err)
	}
	if want := uint64(writers * eachWrite); seq != want {
		t.Fatalf("seq = %d, want %d: updates were lost", seq, want)
	}
	fresh := Open(dir)
	if err := fresh.View(func(b *kernel.Base) error {
		if b.Seq != seq {
			return fmt.Errorf("fresh store seq = %d, want %d", b.Seq, seq)
		}
		return checkVersioned(b)
	}); err != nil {
		t.Fatal(err)
	}
	assertNoTempFiles(t, dir)
}

// TestConcurrentMultiStoreSnapshots repeats the barrier test across several Store instances sharing one directory,
// exercising the file lock, atomic replacement and cache invalidation under -race.
func TestConcurrentMultiStoreSnapshots(t *testing.T) {
	first, dir := newStore(t, false)
	seedVersioned(t, first)
	writers := []*Store{first, Open(dir), Open(dir)}
	readerA, readerB := Open(dir), Open(dir)
	const eachWrite, readersEach, eachRead = 15, 2, 100
	gate := newRaceGate(t)
	errs := make(chan error, len(writers)*eachWrite+2*readersEach*eachRead+len(writers)+2*readersEach)
	var ready, done sync.WaitGroup
	ready.Add(len(writers) + 2*readersEach)
	done.Add(len(writers) + 2*readersEach)
	for _, ws := range writers {
		go func(s *Store) {
			defer done.Done()
			ready.Done()
			gate.wait()
			for i := 0; i < eachWrite; i++ {
				if err := bumpVersion(s); err != nil {
					errs <- err
				}
			}
		}(ws)
	}
	for _, rs := range []*Store{readerA, readerB} {
		for i := 0; i < readersEach; i++ {
			go func(s *Store) {
				defer done.Done()
				ready.Done()
				gate.wait()
				for j := 0; j < eachRead; j++ {
					if err := s.View(func(b *kernel.Base) error { return checkVersioned(b) }); err != nil {
						errs <- err
					}
				}
			}(rs)
		}
	}
	ready.Wait()
	gate.release()
	done.Wait()
	collectRaceErrors(t, errs)

	want := uint64(len(writers) * eachWrite)
	for _, s := range []*Store{first, readerA, readerB} {
		if err := s.View(func(b *kernel.Base) error {
			if b.Seq != want {
				return fmt.Errorf("seq = %d, want %d", b.Seq, want)
			}
			return checkVersioned(b)
		}); err != nil {
			t.Fatal(err)
		}
	}
	assertNoTempFiles(t, dir)
}

// TestMemoryStoreConcurrentSnapshots runs the same barrier test against an in-memory store.
func TestMemoryStoreConcurrentSnapshots(t *testing.T) {
	s := Open("")
	seedVersioned(t, s)
	const writers, eachWrite = 4, 25
	const readers, eachRead = 4, 150
	gate := newRaceGate(t)
	errs := make(chan error, writers*eachWrite+readers*eachRead+writers+readers)
	var ready, done sync.WaitGroup
	ready.Add(writers + readers)
	done.Add(writers + readers)
	for w := 0; w < writers; w++ {
		go func() {
			defer done.Done()
			ready.Done()
			gate.wait()
			for i := 0; i < eachWrite; i++ {
				if err := bumpVersion(s); err != nil {
					errs <- err
				}
			}
		}()
	}
	for r := 0; r < readers; r++ {
		go func() {
			defer done.Done()
			ready.Done()
			gate.wait()
			for i := 0; i < eachRead; i++ {
				if err := s.View(func(b *kernel.Base) error { return checkVersioned(b) }); err != nil {
					errs <- err
				}
			}
		}()
	}
	ready.Wait()
	gate.release()
	done.Wait()
	collectRaceErrors(t, errs)

	if err := s.View(func(b *kernel.Base) error {
		if want := uint64(writers * eachWrite); b.Seq != want {
			return fmt.Errorf("seq = %d, want %d", b.Seq, want)
		}
		return checkVersioned(b)
	}); err != nil {
		t.Fatal(err)
	}
	if s.Changed() {
		t.Fatal("in-memory store reported a change")
	}
}
