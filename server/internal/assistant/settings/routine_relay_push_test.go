package settings

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/settingshape"
)

type testRelayProfile struct {
	Timezone                string `json:"timezone,omitempty"`
	MainBackgroundFolded    *bool  `json:"main_background_folded,omitempty"`
	FoldRoutineRelayReplies *bool  `json:"fold_routine_relay_replies,omitempty"`
	RoutineRelayPushQuiet   *bool  `json:"routine_relay_push_quiet,omitempty"`
}

type testRelayRevisionStore struct {
	*platformtest.MemStore
	mu           sync.Mutex
	injected     bool
	onFirstWrite func()
}

var _ RevisionStore = (*testRelayRevisionStore)(nil)

func (s *testRelayRevisionStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	revs, err := s.MemStore.SettingsWithRevisions(ctx, map[string]any{key: out})
	if err != nil {
		return 0, false, err
	}
	_, found := s.MemStore.Raw(key)
	return revs[key], found, nil
}

func (s *testRelayRevisionStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	s.mu.Lock()
	shouldInject := !s.injected && values != nil && values[ProfileKey] != nil
	if shouldInject {
		s.injected = true
	}
	hook := s.onFirstWrite
	s.mu.Unlock()
	if shouldInject && hook != nil {
		hook()
	}
	return s.MemStore.CompareSettingsRevisions(ctx, expected, values)
}

func runTestRelayMigration(ctx context.Context, cache *ProfileCache[settingshape.Preserving[testRelayProfile]], st RevisionStore, logf func(string, ...any)) {
	MigrateRoutineRelayPushQuiet(ctx, cache, st,
		func(r settingshape.Preserving[testRelayProfile], _ *int) settingshape.Preserving[testRelayProfile] {
			return r
		},
		func(v testRelayProfile) (*bool, *bool, *bool) {
			return v.RoutineRelayPushQuiet, v.FoldRoutineRelayReplies, v.MainBackgroundFolded
		},
		func(v *testRelayProfile, quiet bool) { v.RoutineRelayPushQuiet = new(quiet) },
		errors.New("unread"), logf,
	)
}

func TestRoutineRelayPushQuietEffectiveMatrix(t *testing.T) {
	states := []*bool{nil, new(false), new(true)}
	for _, relay := range states {
		for _, folded := range states {
			wantLegacy := (relay != nil && *relay) && (folded == nil || *folded)
			if got := RoutineRelayPushQuietEffective(nil, relay, folded); got != wantLegacy {
				t.Fatalf("nil pushQuiet (relay=%v folded=%v) = %v, want %v", relay, folded, got, wantLegacy)
			}
			for _, pushQuiet := range []bool{false, true} {
				want := (relay != nil && *relay) && pushQuiet
				if got := RoutineRelayPushQuietEffective(new(pushQuiet), relay, folded); got != want {
					t.Fatalf("explicit pushQuiet=%v (relay=%v folded=%v) = %v, want %v", pushQuiet, relay, folded, got, want)
				}
			}
		}
	}
}

func TestSetFoldRoutineRelayRepliesSameValuePreservesPushQuiet(t *testing.T) {
	fold, push := new(true), new(false)
	// Same effective value (true -> true): keep migrated pushQuiet=false intact.
	SetFoldRoutineRelayReplies(&fold, &push, true)
	if fold == nil || !*fold || push == nil || *push {
		t.Fatalf("same-value true mutated pushQuiet: fold=%v push=%v", fold, push)
	}
	// Changing effective value (true -> false -> true) synchronizes pushQuiet.
	SetFoldRoutineRelayReplies(&fold, &push, false)
	if fold == nil || *fold || push == nil || *push {
		t.Fatalf("toggle false did not sync: fold=%v push=%v", fold, push)
	}
	SetFoldRoutineRelayReplies(&fold, &push, true)
	if fold == nil || !*fold || push == nil || !*push {
		t.Fatalf("toggle true did not sync: fold=%v push=%v", fold, push)
	}
	// Nil fold (effective false) written as false is a same-value write and leaves pushQuiet untouched.
	var nilFold *bool
	keepQuiet := new(true)
	SetFoldRoutineRelayReplies(&nilFold, &keepQuiet, false)
	if nilFold == nil || *nilFold || keepQuiet == nil || !*keepQuiet {
		t.Fatalf("same-value false on nil fold mutated pushQuiet: fold=%v push=%v", nilFold, keepQuiet)
	}
}

func TestMigrateRoutineRelayPushQuietIdempotentAndConcurrentSafe(t *testing.T) {
	ctx := context.Background()

	t.Run("preserves_unknown_fields_and_runs_once", func(t *testing.T) {
		st := &testRelayRevisionStore{MemStore: &platformtest.MemStore{}}
		st.SetRaw(ProfileKey, []byte(`{"fold_routine_relay_replies":true,"main_background_folded":false,"future_key":42}`))
		var cache ProfileCache[settingshape.Preserving[testRelayProfile]]

		runTestRelayMigration(ctx, &cache, st, t.Logf)
		puts := st.Puts()
		raw, _ := st.Raw(ProfileKey)
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		if string(doc["routine_relay_push_quiet"]) != "false" || string(doc["fold_routine_relay_replies"]) != "true" || string(doc["future_key"]) != "42" {
			t.Fatalf("migrated doc = %s", raw)
		}

		// Repeated call performs zero writes.
		runTestRelayMigration(ctx, &cache, st, t.Logf)
		if st.Puts() != puts {
			t.Fatalf("repeated migration wrote %d times", st.Puts()-puts)
		}
	})

	t.Run("retries_on_concurrent_edit_without_overwriting", func(t *testing.T) {
		base := &platformtest.MemStore{}
		if err := base.PutSetting(ctx, ProfileKey, testRelayProfile{
			FoldRoutineRelayReplies: new(true),
			MainBackgroundFolded:    new(true),
		}); err != nil {
			t.Fatal(err)
		}
		st := &testRelayRevisionStore{
			MemStore: base,
			onFirstWrite: func() {
				_ = base.PutSetting(ctx, ProfileKey, testRelayProfile{
					Timezone:                "Asia/Tokyo",
					FoldRoutineRelayReplies: new(true),
					MainBackgroundFolded:    new(true),
				})
			},
		}
		var cache ProfileCache[settingshape.Preserving[testRelayProfile]]
		runTestRelayMigration(ctx, &cache, st, t.Logf)

		var saved testRelayProfile
		if _, err := base.Setting(ctx, ProfileKey, &saved); err != nil {
			t.Fatal(err)
		}
		if saved.Timezone != "Asia/Tokyo" || saved.RoutineRelayPushQuiet == nil || !*saved.RoutineRelayPushQuiet {
			t.Fatalf("saved after conflict retry = %+v", saved)
		}
	})
}
