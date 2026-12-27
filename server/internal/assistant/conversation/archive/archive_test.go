package archive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
)

const filedAt = `{"machine_id":"mac","at":"2026-05-06T07:08:09.00000001Z","by":"user"}`

func wantArchived(t *testing.T, a *Archive, want ...string) {
	t.Helper()
	machines, known := a.Machines()
	if got := slices.Sorted(maps.Keys(machines)); !known || !slices.Equal(got, want) {
		t.Fatalf("archived = %q (known %v), want %q", got, known, want)
	}
	for _, id := range want {
		if !a.Has(id) || machines[id] != "mac" {
			t.Fatalf("%s: archived %v, machine %q", id, a.Has(id), machines[id])
		}
	}
}

func TestEveryPathStoresTheSameBytes(t *testing.T) {
	a, p := newArchive(t)
	ctx := t.Context()
	before := time.Now().UTC()
	if changed, err := a.Set(ctx, "mac", "chat", true, "assistant"); !changed || err != nil {
		t.Fatalf("archive: %v, %v", changed, err)
	}
	var stored map[string]struct {
		At time.Time `json:"at"`
	}
	if err := json.Unmarshal([]byte(p.stored(Key)), &stored); err != nil {
		t.Fatal(err)
	}
	when := stored["chat"].At
	if when.Before(before) || when.After(time.Now()) || when.Location() != time.UTC {
		t.Fatalf("archived at %v", when)
	}
	chat := `"chat":{"machine_id":"mac","at":"` + when.Format(time.RFC3339Nano) + `","by":"assistant"}`
	if got, want := p.stored(Key), "{"+chat+","+older+"}"; got != want {
		t.Fatalf("archive stored %s, want %s", got, want)
	}
	if changed, err := a.Set(ctx, "mac", "chat", false, "user"); !changed || err != nil {
		t.Fatalf("restore: %v, %v", changed, err)
	}
	if got := p.stored(Key); got != "{"+older+"}" {
		t.Fatalf("restore stored %s", got)
	}
	if err := p.replace(ctx, a, "leader"); err != nil {
		t.Fatal(err)
	}
	if got, want := p.stored(Key), `{"leader":`+filedAt+","+older+"}"; got != want {
		t.Fatalf("replacement stored %s, want %s", got, want)
	}
	if err := p.rotate(ctx, a, "main"); err != nil {
		t.Fatal(err)
	}
	if got, want := p.stored(Key), `{"leader":`+filedAt+`,"main":`+filedAt+","+older+"}"; got != want {
		t.Fatalf("rotation stored %s, want %s", got, want)
	}
	wantArchived(t, a, "leader", "main", "older")
}

func TestAnUnreadableBookIsNotAnEmptyOne(t *testing.T) {
	a, p := newArchive(t)
	ctx := t.Context()
	p.store.FailKey(Key, errDown)
	before := p.store.RawPrefix("")
	if now, err := a.Snapshot(ctx); !errors.Is(err, ErrUnread) || now.Has("older") {
		t.Fatalf("snapshot = %v, %v", now, err)
	}
	if machines, known := a.Machines(); known || machines != nil {
		t.Fatalf("machines = %v, %v", machines, known)
	}
	if _, err := a.Set(ctx, "mac", "chat", true, "user"); !errors.Is(err, errDown) {
		t.Errorf("archive: %v", err)
	}
	if err := p.replace(ctx, a, "leader"); !errors.Is(err, errDown) {
		t.Errorf("replacement: %v", err)
	}
	if err := p.rotate(ctx, a, "main"); !errors.Is(err, ErrUnread) {
		t.Errorf("rotation: %v", err)
	}
	if !maps.EqualFunc(p.store.RawPrefix(""), before, slices.Equal) {
		t.Error("something was saved over an unreadable book")
	}
	p.wantSteps(t)
	p.store.FailKey(Key, nil)
	wantArchived(t, a, "older")

	p.store.SetRaw(Key, []byte("null"))
	empty := New(p, p, p, p, p)
	wantArchived(t, empty)
	if err := p.rotate(ctx, empty, "main"); err != nil || p.stored(Key) != `{"main":`+filedAt+"}" {
		t.Fatalf("on an empty book: %s, %v", p.stored(Key), err)
	}
}

// A failed archive leaves it unknown what is stored: the next look reads it. A failed replacement or rotation keeps the
// book in memory.
func TestAFailedSave(t *testing.T) {
	for _, tc := range []struct {
		name string
		save func(ctx context.Context, a *Archive, p *providers) error
		want string
	}{
		{"archive", func(ctx context.Context, a *Archive, _ *providers) error {
			_, err := a.Set(ctx, "mac", "chat", true, "user")
			return err
		}, "elsewhere"},
		{"archive a leader", func(ctx context.Context, a *Archive, _ *providers) error {
			_, err := a.Set(ctx, "mac", "leader", true, "user")
			return err
		}, "elsewhere"},
		{"restore", func(ctx context.Context, a *Archive, _ *providers) error {
			_, err := a.Set(ctx, "mac", "older", false, "user")
			return err
		}, "elsewhere"},
		{"replacement", func(ctx context.Context, a *Archive, p *providers) error { return p.replace(ctx, a, "leader") }, "older"},
		{"rotation", func(ctx context.Context, a *Archive, p *providers) error { return p.rotate(ctx, a, "main") }, "older"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, p := newArchive(t)
			wantArchived(t, a, "older")
			before := p.store.RawPrefix("")
			p.store.FailPuts(errDown)
			if err := tc.save(t.Context(), a, p); !errors.Is(err, errDown) {
				t.Fatal(err)
			}
			p.store.FailPuts(nil)
			if !maps.EqualFunc(p.store.RawPrefix(""), before, slices.Equal) {
				t.Fatal("a failed save left something")
			}
			p.wantSteps(t)
			p.store.SetRaw(Key, []byte(strings.Replace("{"+older+"}", "older", "elsewhere", 1)))
			wantArchived(t, a, tc.want)
		})
	}
}

func TestASnapshotNeverChanges(t *testing.T) {
	a, p := newArchive(t)
	ctx := t.Context()
	first, err := a.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	clear(first.Machines())
	for _, change := range []func() error{
		func() error { _, err := a.Set(ctx, "mac", "chat", true, "user"); return err },
		func() error { _, err := a.Set(ctx, "mac", "older", false, "user"); return err },
		func() error { return p.replace(ctx, a, "leader") },
		func() error { return p.rotate(ctx, a, "main") },
	} {
		if err := change(); err != nil {
			t.Fatal(err)
		}
	}
	if got := first.Machines(); len(got) != 1 || got["older"] != "mac" {
		t.Fatalf("the first snapshot is now %v", got)
	}
	wantArchived(t, a, "chat", "leader", "main")
}

func TestSomeConversationsAreNotArchived(t *testing.T) {
	for _, tc := range []struct {
		name, id string
		setup    func(p *providers)
		want     error
	}{
		{"main", "main", nil, ErrMain},
		{"main in the last good settings", "chat", func(p *providers) { p.main = "chat" }, ErrMain},
		{"main since the check", "main", func(p *providers) { p.main = "another" }, ErrMain},
		{"background supervisor", "background", nil, ErrBackground},
		{"not available", "unavailable", nil, errDeleted},
		{"deleted since the check", "chat", func(p *providers) { p.deleted = "chat" }, errDeleted},
		{"leads a direction outside", "outside", func(p *providers) { p.outside = "outside" }, errUnavailable},
		{"leads a direction that cannot be read", "leader", func(p *providers) { p.unknown = true }, errUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, p := newArchive(t)
			if tc.setup != nil {
				tc.setup(p)
			}
			before := p.store.RawPrefix("")
			if changed, err := a.Set(t.Context(), "mac", tc.id, true, "user"); changed || !errors.Is(err, tc.want) {
				t.Fatalf("archive = %v, %v, want %v", changed, err, tc.want)
			}
			if !maps.EqualFunc(p.store.RawPrefix(""), before, slices.Equal) {
				t.Error("a refusal saved something")
			}
			p.wantSteps(t)
			wantArchived(t, a, "older")
		})
	}
	a, p := newArchive(t)
	p.deleted = "leader"
	if err := p.replace(t.Context(), a, "leader"); !errors.Is(err, errDeleted) || a.Has("leader") {
		t.Fatalf("a deleted leader was archived: %v", err)
	}
}

func TestWhatFollowsAndInWhichOrder(t *testing.T) {
	a, p := newArchive(t)
	ctx := t.Context()
	set := func(id string, on, want bool) {
		t.Helper()
		if changed, err := a.Set(ctx, "mac", id, on, "user"); changed != want || err != nil {
			t.Fatalf("Set(%s, %v) = %v, %v", id, on, changed, err)
		}
	}
	set("chat", true, true)
	p.wantSteps(t, "end space chat", "catalog", "seen mac/chat", "clear cache mac/chat", "hand over chat", "publish")
	set("chat", true, false)
	p.wantSteps(t, "end space chat")
	set("chat", false, true)
	p.wantSteps(t, "catalog", "publish")
	set("chat", false, false)
	p.wantSteps(t)

	set("leader", true, true)
	p.wantSteps(t, "finish direction leader", "settings changed", "catalog", "seen mac/leader", "clear cache mac/leader", "hand over leader", "publish")
	if v := p.profile(t); !slices.Equal(v.Directions, []string{"outside"}) {
		t.Fatalf("directions led by %q", v.Directions)
	}

	set("pinned", true, true)
	if v := p.profile(t); len(v.Pins) != 0 {
		t.Fatalf("pins = %q", v.Pins)
	}
	p.wantSteps(t, "end space pinned", "catalog", "seen mac/pinned", "clear cache mac/pinned", "hand over pinned", "publish")

	// One archived before archiving unpinned comes back unpinned; pinning an ordinary one again is left alone.
	v := p.profile(t)
	v.Pins = []string{"older", "chat"}
	p.put(t, settings.ProfileKey, v)
	set("older", false, true)
	set("chat", false, false)
	if v := p.profile(t); !slices.Equal(v.Pins, []string{"chat"}) {
		t.Fatalf("pins = %q", v.Pins)
	}
	p.wantSteps(t, "catalog", "publish")

	a.Archived(ctx, "mac", "main")
	p.wantSteps(t, "seen mac/main", "clear cache mac/main", "hand over main")
	a.Replaced(ctx, "mac", "leader")
	p.wantSteps(t, "seen mac/leader", "clear cache mac/leader", "catalog")

	p.spaceErr = errDown
	if changed, err := a.Set(ctx, "mac", "space", true, "user"); !changed || !errors.Is(err, errDown) || !a.Has("space") {
		t.Fatalf("a space's end that failed: %v, %v", changed, err)
	}
	p.wantSteps(t, "end space space")
}

// A commit saves only over what it read, the filings that change nothing included.
func TestAChangeInBetweenIsAConflict(t *testing.T) {
	for id, on := range map[string]bool{"chat": true, "older": false, "never": false} {
		a, p := newArchive(t)
		wantArchived(t, a, "older")
		p.saving = func() { p.put(t, Key, map[string]any{"elsewhere": map[string]any{"machine_id": "mac"}}) }
		if changed, err := a.Set(t.Context(), "mac", id, on, "user"); changed || !errors.Is(err, settings.ErrProfileConflict) {
			t.Errorf("Set(%s, %v) = %v, %v", id, on, changed, err)
		}
		wantArchived(t, a, "elsewhere")
	}
}

func TestAnEditIsOneRowOfAnotherWrite(t *testing.T) {
	a, p := newArchive(t)
	ctx := t.Context()
	values := map[string]any{"handoff": "left"}
	puts := 0
	if err := a.SaveBeside(ctx, NewEntry("mac", "main", at, "user"), values, func(rows map[string]any) error {
		puts++
		if len(rows) != 2 || rows["handoff"] != "left" || rows[Key] == nil {
			t.Errorf("one write has %v", rows)
		}
		if a.Has("main") || !a.Has("older") { // and nothing holds the book's lock while the store writes
			t.Error("the edit took effect before it was saved")
		}
		return p.store.PutSettings(ctx, rows)
	}); err != nil || puts != 1 || !a.Has("main") {
		t.Fatalf("%d writes, archived %v, %v", puts, a.Has("main"), err)
	}
	if len(values) != 1 {
		t.Errorf("the caller's rows are now %v", values)
	}
	if err := (Edit{}).Save(values, func(rows map[string]any) error {
		if len(rows) != 1 {
			t.Errorf("the zero edit writes %v", rows)
		}
		return errDown
	}); !errors.Is(err, errDown) {
		t.Fatal(err)
	}
}

func TestAMessageReopensAnArchivedConversation(t *testing.T) {
	a, p := newArchive(t)
	if a.ReopenForMessage("mac", "chat") {
		t.Error("a listed conversation came back")
	}
	p.wantSteps(t)
	p.store.FailPuts(errDown)
	if a.ReopenForMessage("mac", "older") {
		t.Error("a failed save brought it back")
	}
	p.store.FailPuts(nil)
	if !a.ReopenForMessage("mac", "older") || a.Has("older") || p.stored(Key) != "{}" {
		t.Errorf("still archived: %s", p.stored(Key))
	}
}

// Archives, restores, replacements, rotations and readers at once lose nothing: memory ends as the store does.
func TestConcurrentChangesLoseNothing(t *testing.T) {
	a, p := newArchive(t)
	ctx := t.Context()
	want := []string{"older"}
	var writers, readers sync.WaitGroup
	for i := range 8 {
		chat, leader, main := fmt.Sprintf("chat-%d", i), fmt.Sprintf("leader-%d", i), fmt.Sprintf("main-%d", i)
		want = append(want, chat, leader, main)
		for _, change := range []func() error{
			func() error {
				for _, on := range []bool{true, false, true} {
					if _, err := a.Set(ctx, "mac", chat, on, "user"); err != nil {
						return err
					}
				}
				return nil
			},
			func() error { return p.replace(ctx, a, leader) },
			func() error { return p.rotate(ctx, a, main) },
		} {
			writers.Go(func() {
				if err := change(); err != nil {
					t.Error(err)
				}
			})
		}
	}
	done := make(chan struct{})
	for range 4 {
		readers.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				if now, err := a.Snapshot(ctx); err != nil || !now.Has("older") || now.Machines()["older"] != "mac" {
					t.Errorf("read %v, %v", now, err)
					return
				}
			}
		})
	}
	writers.Wait()
	close(done)
	readers.Wait()
	slices.Sort(want)
	wantArchived(t, a, want...)
	wantArchived(t, New(p, p, p, p, p), want...)
}
