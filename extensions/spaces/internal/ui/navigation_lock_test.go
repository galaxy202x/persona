package ui

import (
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

type countingStorage struct {
	kernel.Storage
	views, updates int
}

func (s *countingStorage) View(f func(b *kernel.Base) error) error {
	s.views++
	return s.Storage.View(f)
}

func (s *countingStorage) Update(f func(b *kernel.Base, now time.Time) error) error {
	s.updates++
	return s.Storage.Update(f)
}

// Moving between pages only changes page state. It must read the cached
// snapshot instead of taking the cross-process write lock and rewriting or
// re-encoding the whole base.
func TestNavigationActionsReadWithoutWriteLock(t *testing.T) {
	st := storeWith(t, false, "project")
	spID := firstSpace(t, st)
	var typeKey string
	if err := st.View(func(b *kernel.Base) error {
		sp, err := b.Space(spID)
		if err != nil {
			return err
		}
		if len(sp.Types) > 0 {
			typeKey = sp.Types[0].Key
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if typeKey == "" {
		t.Fatal("fixture has no type")
	}
	counted := &countingStorage{Storage: st}
	app := newApp(counted)
	actions := []struct {
		name   string
		state  state
		action string
		values map[string]string
	}{
		{"tab", state{S: spID}, "tab:" + typeKey, nil},
		{"view", state{S: spID, T: typeKey}, "view:0", nil},
		{"search", state{S: spID, T: typeKey}, "search", map[string]string{"q": "alpha"}},
		{"more", state{S: spID, T: typeKey}, "more", nil},
		{"fold", state{S: spID}, "fold:space", nil},
		{"space", state{S: spID}, "space:" + spID, nil},
		{"new", state{S: spID}, "new", nil},
		{"new template", state{S: spID}, "new:travel", nil},
		{"cancel", state{S: spID, C: pickSlot}, "cancel", nil},
		{"back", state{S: spID}, "back", nil},
	}
	for _, tc := range actions {
		before := counted.updates
		res := act(t, app, tc.state, tc.action, tc.values)
		if counted.updates != before {
			t.Fatalf("%s took the write lock: updates %d -> %d", tc.name, before, counted.updates)
		}
		if tc.name == "back" {
			if !res.Pop {
				t.Fatalf("back did not pop: %+v", res)
			}
		} else if res.View == nil {
			t.Fatalf("%s returned no view: %+v", tc.name, res)
		}
	}
	if counted.updates != 0 || counted.views < len(actions) {
		t.Fatalf("read-only actions: views=%d updates=%d", counted.views, counted.updates)
	}
	// A real mutation still uses Update.
	res := act(t, app, state{S: spID}, "save", map[string]string{"name": "Renamed", "about": "About"})
	if counted.updates != 1 || res.Toast != "已保存" {
		t.Fatalf("save: updates=%d toast=%q", counted.updates, res.Toast)
	}
	if err := st.View(func(b *kernel.Base) error {
		sp, err := b.Space(spID)
		if err != nil {
			return err
		}
		if sp.Name != "Renamed" || sp.About != "About" {
			t.Fatalf("space not saved: %+v", sp)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("actions=%d views=%d updates=%d", len(actions), counted.views, counted.updates)
}
