package archive

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
)

var (
	errDown        = errors.New("store down")
	errDeleted     = errors.New("deleted")
	errUnavailable = errors.New("directions unavailable")
)

type profile struct {
	Main       string   `json:"main"`
	Background string   `json:"background"`
	Directions []string `json:"directions"` // the conversations that lead one
	Pins       []string `json:"pins"`
}

// providers are the archive's in memory, over a store with row revisions. steps is what they were asked to do, in order.
type providers struct {
	store *grouptest.Store
	// profiles is settings' lock: one commit at a time.
	profiles sync.Mutex
	main     string // the last good settings' main conversation, when it is not the stored one
	saving   func() // runs between a commit's decision and its write

	mu       sync.Mutex
	steps    []string
	deleted  string
	outside  string
	unknown  bool // the directions' records cannot be read
	spaceErr error
}

func (p *providers) note(format string, args ...any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.steps = append(p.steps, fmt.Sprintf(format, args...))
}

func (p *providers) wantSteps(t *testing.T, want ...string) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if !slices.Equal(p.steps, want) {
		t.Fatalf("steps = %q, want %q", p.steps, want)
	}
	p.steps = nil
}

func (p *providers) Store() platform.Store { return p.store }
func (p *providers) Logf(string, ...any)   {}

func (p *providers) Main(ctx context.Context) string {
	var v profile
	_, _ = p.store.Setting(ctx, settings.ProfileKey, &v)
	if p.main != "" {
		return p.main
	}
	return v.Main
}

// commit is one settings commit: change decides on the stored profile, save writes.
func (p *providers) commit(ctx context.Context, change func(*profile, settings.ProfileEdit) error, save func(settings.ProfileEdit, profile) error) error {
	p.profiles.Lock()
	defer p.profiles.Unlock()
	var v profile
	w, _, err := settings.ReadForEdit(ctx, p.store, &v)
	if err != nil {
		return err
	}
	if err := change(&v, w); err != nil {
		return err
	}
	if p.saving != nil {
		p.saving()
	}
	return save(w, v)
}

func (p *providers) Commit(ctx context.Context, id string, f *Filing) error {
	return p.commit(ctx, func(v *profile, w settings.ProfileEdit) error { return f.Change(ctx, seat{v, id}, w) },
		func(w settings.ProfileEdit, v profile) error { return f.Save(ctx, w, v) })
}

func (p *providers) Changed(context.Context) { p.note("settings changed") }
func (p *providers) Publish(context.Context) { p.note("publish") }

func (p *providers) Available(_ context.Context, _, id string) error {
	if id == "unavailable" {
		return errDeleted
	}
	return nil
}

func (p *providers) CheckDeleted(_ context.Context, _ Write, _, id string) error {
	if id == p.deleted {
		return errDeleted
	}
	return nil
}

func (p *providers) MarkSeen(_ context.Context, machine, id string) {
	p.note("seen %s/%s", machine, id)
}
func (p *providers) ClearCache(_ context.Context, machine, id string) {
	p.note("clear cache %s/%s", machine, id)
}
func (p *providers) HandOver(_ context.Context, id string) { p.note("hand over %s", id) }

func (p *providers) Direction(_ context.Context, id string) (outside, known bool) {
	return id == p.outside, !p.unknown
}
func (p *providers) Unavailable() error                  { return errUnavailable }
func (p *providers) Finish(_ context.Context, id string) { p.note("finish direction %s", id) }

func (p *providers) EndSpaceConversation(_ context.Context, id string) error {
	p.note("end space %s", id)
	return p.spaceErr
}
func (p *providers) CatalogChanged() { p.note("catalog") }

type seat struct {
	v  *profile
	id string
}

func drop(ids *[]string, id string) bool {
	n := len(*ids)
	*ids = slices.DeleteFunc(slices.Clone(*ids), func(x string) bool { return x == id })
	return len(*ids) != n
}

func (s seat) IsMain() bool         { return s.v.Main == s.id }
func (s seat) IsBackground() bool   { return s.v.Background == s.id }
func (s seat) LeadsDirection() bool { return slices.Contains(s.v.Directions, s.id) }
func (s seat) StepDown()            { drop(&s.v.Directions, s.id) }
func (s seat) Unpin() bool          { return drop(&s.v.Pins, s.id) }

// The rows every test starts from: one conversation archived long ago.
const older = `"older":{"machine_id":"mac","at":"2026-01-02T03:04:05Z","by":"assistant"}`

var at = time.Date(2026, 5, 6, 7, 8, 9, 10, time.UTC)

func newArchive(t *testing.T) (*Archive, *providers) {
	t.Helper()
	p := &providers{store: new(grouptest.Store)}
	p.put(t, settings.ProfileKey, profile{Main: "main", Background: "background", Directions: []string{"leader", "outside"}, Pins: []string{"pinned"}})
	p.store.SetRaw(Key, []byte("{"+older+"}"))
	return New(p, p, p, p, p), p
}

func (p *providers) put(t *testing.T, key string, v any) {
	t.Helper()
	if err := p.store.PutSetting(t.Context(), key, v); err != nil {
		t.Fatal(err)
	}
}

func (p *providers) stored(key string) string {
	raw, _ := p.store.Raw(key)
	return string(raw)
}

func (p *providers) profile(t *testing.T) profile {
	t.Helper()
	return grouptest.Read[profile](t, p.store, settings.ProfileKey)
}

// rotate is the main conversation's rotation, and replace a direction's: commits of others that archive beside their own
// row.
func (p *providers) rotate(ctx context.Context, a *Archive, id string) error {
	return p.commit(ctx, func(v *profile, _ settings.ProfileEdit) error { v.Main = ""; return nil },
		func(w settings.ProfileEdit, v profile) error {
			return a.SaveBeside(ctx, NewEntry("mac", id, at, "user"), map[string]any{settings.ProfileKey: v, "handoff": "left"},
				func(rows map[string]any) error { return w.Put(ctx, rows) })
		})
}

func (p *providers) replace(ctx context.Context, a *Archive, id string) error {
	var e Edit
	return p.commit(ctx, func(_ *profile, w settings.ProfileEdit) (err error) {
		e, err = a.StageEntry(ctx, w, NewEntry("mac", id, at, "user"))
		return err
	}, func(w settings.ProfileEdit, v profile) error {
		return e.Save(map[string]any{settings.ProfileKey: v}, func(rows map[string]any) error { return w.Put(ctx, rows) })
	})
}
