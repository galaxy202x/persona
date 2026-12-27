package kb

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestDocSkipPathFailsClosedOnCorruptAndSymlinkNonDocEntities(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	skip := DocSkipPath(e, DocSensitive)

	// An entity directory without meta.json remains readable (baseline contract).
	if skip("projects/absent/summary.md") {
		t.Fatal("missing project meta.json should not be blocked")
	}

	target := filepath.Join(t.TempDir(), "external.json")
	if err := os.WriteFile(target, []byte(`{"id":"ok","slug":"ok","name":"Public"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name     string
		metaRel  string
		probeRel string
	}{
		{"project", "projects/p1/meta.json", "projects/p1/summary.md"},
		{"chat", "chats/c1/meta.json", "chats/c1/summary.md"},
		{"person", "people/u1/meta.json", "people/u1/summary.md"},
		{"meeting", "meetings/m1.json", "meetings/m1.json"},
		{"event", "events/ev1.json", "events/ev1.json"},
		{"topic", "topics/t1/meta.json", "topics/t1/summary.md"},
		{"recording", "recordings/11111111-1111-4111-8111-111111111111/meta.json", "recordings/11111111-1111-4111-8111-111111111111/summary.md"},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/corrupt", func(t *testing.T) {
			metaPath := filepath.Join(st.Dir, filepath.FromSlash(tc.metaRel))
			if err := os.MkdirAll(filepath.Dir(metaPath), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(metaPath, []byte(`{"sensitive_categories":["health"`), 0o600); err != nil {
				t.Fatal(err)
			}
			if !skip(tc.probeRel) {
				t.Fatalf("DocSkipPath(%q) failed open on corrupt metadata", tc.probeRel)
			}
		})
		t.Run(tc.name+"/symlink", func(t *testing.T) {
			metaPath := filepath.Join(st.Dir, filepath.FromSlash(tc.metaRel))
			if err := os.Remove(metaPath); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if err := os.Symlink(target, metaPath); err != nil {
				t.Fatal(err)
			}
			if !skip(tc.probeRel) {
				t.Fatalf("DocSkipPath(%q) failed open on symlinked metadata", tc.probeRel)
			}
			_ = os.Remove(metaPath)
		})
	}
}

func TestFilterDetailScrubsProvenanceAndMergeMetadata(t *testing.T) {
	hiddenSet := map[string]bool{
		KindChat + "/chat-secret":       true,
		KindPerson + "/person-secret":   true,
		KindDoc + "/doc-secret":         true,
		KindProject + "/proj-secret":    true,
		KindProject + "/proj-secret-to": true,
	}
	hidden := func(kind, id string) bool { return hiddenSet[kind+"/"+id] }

	t.Run("provenance", func(t *testing.T) {
		rawMeta, err := json.Marshal(map[string]any{
			"slug": "proj-public",
			"provenance": map[string]any{
				"goal": map[string]any{
					"by": "ext:planner",
					"at": "2026-12-20T00:00:00Z",
					"evidence": []map[string]any{
						{"chat": "chat-secret", "day": "2026-12-19", "note": "secret-chat-note"},
						{"chat": "chat-public", "day": "2026-12-20", "note": "public-chat-note"},
					},
				},
				"note": map[string]any{
					"by": "ext:planner",
					"at": "2026-12-20T00:00:00Z",
					"evidence": []map[string]any{
						{"chat": "chat-secret", "day": "2026-12-19", "note": "only-secret-evidence"},
					},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		d := &Detail{Kind: KindProject, ID: "proj-public", Meta: rawMeta}
		FilterDetail(d, hidden)
		metaStr := string(d.Meta)
		for _, secret := range []string{"chat-secret", "secret-chat-note", "only-secret-evidence"} {
			if strings.Contains(metaStr, secret) {
				t.Fatalf("FilterDetail leaked %q in provenance: %s", secret, metaStr)
			}
		}
		for _, visible := range []string{"chat-public", "public-chat-note"} {
			if !strings.Contains(metaStr, visible) {
				t.Fatalf("FilterDetail dropped visible %q from provenance: %s", visible, metaStr)
			}
		}
	})

	t.Run("merge", func(t *testing.T) {
		rawMeta, err := json.Marshal(map[string]any{
			"slug": "proj-merged",
			"merge": map[string]any{
				"at":     "2026-12-20T00:00:00Z",
				"people": []string{"person-public", "person-secret"},
				"chats":  []string{"chat-public", "chat-secret"},
				"items":  []string{"docs/doc-public", "docs/doc-secret"},
				"moved":  []string{"chats/chat-public", "chats/chat-secret", "docs/doc-secret"},
				"excluded": map[string]any{
					"people": []string{"person-secret"},
					"chats":  []string{"chat-public", "chat-secret"},
					"items":  []string{"docs/doc-secret"},
				},
				"children": []map[string]any{
					{"slug": "proj-secret", "from": "proj-merged", "to": "proj-visible-parent"},
					{"slug": "proj-visible-child", "from": "proj-merged", "to": "proj-secret-to"},
					{"slug": "proj-keep-child", "from": "proj-merged", "to": "proj-visible-parent"},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		d := &Detail{Kind: KindProject, ID: "proj-merged", Meta: rawMeta}
		FilterDetail(d, hidden)
		metaStr := string(d.Meta)
		for _, secret := range []string{"chat-secret", "person-secret", "doc-secret", "proj-secret", "proj-secret-to"} {
			if strings.Contains(metaStr, secret) {
				t.Fatalf("FilterDetail leaked %q in merge: %s", secret, metaStr)
			}
		}
		for _, visible := range []string{"chat-public", "person-public", "docs/doc-public", "proj-keep-child", "proj-visible-parent", "proj-visible-child"} {
			if !strings.Contains(metaStr, visible) {
				t.Fatalf("FilterDetail dropped visible %q from merge: %s", visible, metaStr)
			}
		}
	})
}

func TestFilterMeetingDocumentBlocksUntitledCategoryAndAliasedDocs(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	if err := st.PutItem(&Item{
		Kind:      KindDoc,
		ID:        "untitledtok",
		Title:     "",
		URL:       "https://docs.example.com/docx/untitledtok",
		Sensitive: true,
		Seen:      now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutItem(&Item{
		Kind:    KindDoc,
		ID:      "catonlytok",
		Title:   "Wellness Notes",
		URL:     "https://docs.example.com/docx/catonlytok",
		Seen:    now,
		Tagging: Tagging{SensitiveCategories: []string{"health"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutItem(&Item{
		Kind:      KindDoc,
		ID:        "canondoc123",
		Title:     "Private Plan",
		URL:       "https://docs.example.com/docx/canondoc123",
		Aliases:   []string{"legacyalias9"},
		Sensitive: true,
		Seen:      now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutItem(&Item{
		Kind:  KindDoc,
		ID:    "publicdoc99",
		Title: "Public Agenda",
		URL:   "https://docs.example.com/docx/publicdoc99",
		Seen:  now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(st.Dir, KindDoc, "corrupttok.json"), []byte(`{"sensitive":true`), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		url  string
		want bool
	}{
		{"untitled sensitive doc", "https://docs.example.com/docx/untitledtok", true},
		{"sensitive categories only", "https://docs.example.com/docx/catonlytok", true},
		{"aliased canonical sensitive doc", "https://docs.example.com/docx/legacyalias9", true},
		{"corrupt direct token doc", "https://docs.example.com/docx/corrupttok", true},
		{"public doc", "https://docs.example.com/docx/publicdoc99", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, sens := e.FilterMeetingDocument("body content", tc.url)
			if sens != tc.want {
				t.Fatalf("FilterMeetingDocument(%q) sensitive=%v, want %v (body=%q)", tc.url, sens, tc.want, got)
			}
			if tc.want && got != "" {
				t.Fatalf("sensitive document returned non-empty filtered content %q", got)
			}
		})
	}
}

func TestHistoryConsentAndAssetsEnforceReadOnlyAndAtomicState(t *testing.T) {
	dir := t.TempDir()
	st, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	p := NewHistoryPlan("imchat")
	if err := p.RecordChats(dir, []connectorwire.HistoryChat{{ID: "c1", Kind: "dm"}}, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.ApproveHistory(p, now); err != nil {
		t.Fatal(err)
	}
	if err := WriteHistoryStop(dir, assistantwire.KBHistoryStop{Code: "asked", By: "tool", Source: "imchat"}); err != nil {
		t.Fatal(err)
	}

	ro, err := OpenReadOnly(dir)
	if err != nil {
		t.Fatal(err)
	}
	roEng := &Engine{Store: ro}
	roAssets := roEng.HistoryAssets(func(context.Context, string, bool) bool { return true })

	t.Run("read_only_stop", func(t *testing.T) {
		if err := roAssets.WriteStop(assistantwire.KBHistoryStop{Code: "other"}); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("read-only WriteStop = %v, want ErrReadOnly", err)
		}
		if err := roAssets.RemoveStop(); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("read-only RemoveStop = %v, want ErrReadOnly", err)
		}
		if stop, ok := ReadHistoryStop(dir); !ok || stop.Code != "asked" {
			t.Fatalf("read-only stop call altered STOP: ok=%v stop=%+v", ok, stop)
		}
	})

	t.Run("read_only_plan", func(t *testing.T) {
		unapproved := NewHistoryPlan("imchat")
		if _, _, err := roEng.ApproveHistory(unapproved, now); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("read-only ApproveHistory = %v, want ErrReadOnly", err)
		}
		if unapproved.ApprovedAt() != nil {
			t.Fatal("failed read-only ApproveHistory mutated in-memory plan")
		}
		listing, ok, err := roAssets.LoadPlan("imchat")
		if err != nil || !ok {
			t.Fatalf("LoadPlan on read-only store: ok=%v err=%v", ok, err)
		}
		if err := listing.RecordChats([]connectorwire.HistoryChat{{ID: "c2", Kind: "dm"}}, now.Add(time.Minute)); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("read-only listing.RecordChats = %v, want ErrReadOnly", err)
		}
		if _, err := listing.RevokeIfWidened(); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("read-only listing.RevokeIfWidened = %v, want ErrReadOnly", err)
		}
		if _, err := listing.Review(true); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("read-only listing.Review = %v, want ErrReadOnly", err)
		}
		if _, err := listing.Approve(now.Add(time.Minute)); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("read-only listing.Approve = %v, want ErrReadOnly", err)
		}
	})

	t.Run("save_failure_preserves_in_memory_plan", func(t *testing.T) {
		blockedDir := t.TempDir()
		blockedStore, err := NewStore(blockedDir)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(blockedDir, "history"), []byte("blocker"), 0o600); err != nil {
			t.Fatal(err)
		}
		blockedEng := &Engine{Store: blockedStore}

		planA := NewHistoryPlan("imchat")
		if _, _, err := blockedEng.ApproveHistory(planA, now); err == nil {
			t.Fatal("expected ApproveHistory to fail when history path is a regular file")
		}
		if planA.ApprovedAt() != nil {
			t.Fatal("ApproveHistory mutated in-memory plan despite save error")
		}

		planB := NewHistoryPlan("imchat")
		if err := planB.RecordChats(blockedDir, []connectorwire.HistoryChat{{ID: "c9", Kind: "dm"}}, now); err == nil {
			t.Fatal("expected RecordChats to fail when history path is a regular file")
		}
		if planB.ChatCount() != 0 {
			t.Fatalf("RecordChats mutated in-memory plan despite save error: count=%d", planB.ChatCount())
		}

		goodDir := t.TempDir()
		goodStore, err := NewStore(goodDir)
		if err != nil {
			t.Fatal(err)
		}
		goodEng := &Engine{Store: goodStore}
		planC := NewHistoryPlan("imchat")
		if err := planC.RecordChats(goodDir, []connectorwire.HistoryChat{{ID: "c1", Kind: "group"}}, now); err != nil {
			t.Fatal(err)
		}
		if _, _, err := goodEng.ApproveHistory(planC, now); err != nil {
			t.Fatal(err)
		}
		wideSel := Defaults()
		groupRule := wideSel.Messages.Rules[RuleGroup]
		groupRule.On = true
		wideSel.Messages.Rules[RuleGroup] = groupRule
		if _, err := planC.RevokeIfWidened(blockedDir, &wideSel, Retention{TextDays: 365}); err == nil {
			t.Fatal("expected RevokeIfWidened to fail when history path is blocked")
		}
		if planC.ApprovedAt() == nil {
			t.Fatal("RevokeIfWidened cleared in-memory approval despite save error")
		}
	})
}

func TestAgentPlacementReadOnlyRollbackAndSliceIsolation(t *testing.T) {
	seed := func(t *testing.T) *Engine {
		t.Helper()
		e := testEngine(t, nil)
		for _, slug := range []string{"alpha", "beta"} {
			if err := e.Store.PutProject(&Project{Slug: slug, Name: slug, Status: "active"}); err != nil {
				t.Fatal(err)
			}
		}
		return e
	}

	t.Run("slice_isolation", func(t *testing.T) {
		e := seed(t)
		slugs, err := e.PlaceAgent("box", "s1", []string{"alpha"})
		if err != nil {
			t.Fatal(err)
		}
		slugs[0] = "tampered-return"
		pl, ok := e.AgentPlacement("box", "s1")
		if !ok || !slices.Equal(pl.Projects, []string{"alpha"}) {
			t.Fatalf("PlaceAgent return mutated cache: %+v", pl)
		}
		pl.Projects[0] = "tampered-single"
		all := e.AgentPlacements()
		if len(all) != 1 || !slices.Equal(all[0].Projects, []string{"alpha"}) {
			t.Fatalf("AgentPlacement return mutated cache: %+v", all)
		}
		all[0].Projects[0] = "tampered-list"
		if again, ok := e.AgentPlacement("box", "s1"); !ok || !slices.Equal(again.Projects, []string{"alpha"}) {
			t.Fatalf("AgentPlacements return mutated cache: %+v", again)
		}
	})

	t.Run("concurrent_replace_isolation", func(t *testing.T) {
		e := seed(t)
		if _, err := e.PlaceAgent("box", "s1", []string{"alpha", "beta"}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		stop := make(chan struct{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					if got, ok := e.AgentPlacement("box", "s1"); ok {
						for _, s := range got.Projects {
							_ = len(s)
						}
					}
					for _, item := range e.AgentPlacements() {
						for _, s := range item.Projects {
							_ = len(s)
						}
					}
				}
			}
		}()
		for i := 0; i < 20; i++ {
			if _, err := e.Store.unplaceProjects([]string{"beta"}); err != nil {
				t.Error(err)
				break
			}
			if err := e.Store.replaceProjects(map[string][]string{"box~s1": {"beta"}}, time.Now().UTC().Add(time.Hour)); err != nil {
				t.Error(err)
				break
			}
		}
		close(stop)
		wg.Wait()
	})

	t.Run("read_only_sentinel", func(t *testing.T) {
		e := seed(t)
		if _, err := e.PlaceAgent("box", "s1", []string{"alpha"}); err != nil {
			t.Fatal(err)
		}
		ro, err := OpenReadOnly(e.Store.Dir)
		if err != nil {
			t.Fatal(err)
		}
		roEng := &Engine{Store: ro}
		if _, err := roEng.PlaceAgent("box", "s1", []string{"alpha"}); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("read-only PlaceAgent = %v, want ErrReadOnly", err)
		}
		if _, err := ro.unplaceProjects([]string{"alpha"}); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("read-only unplaceProjects = %v, want ErrReadOnly", err)
		}
		if err := ro.replaceProjects(map[string][]string{"box~s1": {"alpha"}}, time.Now().UTC()); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("read-only replaceProjects = %v, want ErrReadOnly", err)
		}
	})

	t.Run("rollback_on_save_error", func(t *testing.T) {
		e := seed(t)
		if _, err := e.PlaceAgent("box", "s1", []string{"alpha"}); err != nil {
			t.Fatal(err)
		}
		apPath := e.Store.agentPlacementsPath()
		if err := os.Remove(apPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(apPath, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := e.PlaceAgent("box", "s1", []string{"beta"}); err == nil {
			t.Fatal("expected PlaceAgent to fail when target path is a directory")
		}
		if got, ok := e.AgentPlacement("box", "s1"); !ok || !slices.Equal(got.Projects, []string{"alpha"}) {
			t.Fatalf("failed PlaceAgent corrupted in-memory cache: ok=%v got=%+v", ok, got)
		}
		if _, err := e.Store.unplaceProjects([]string{"alpha"}); err == nil {
			t.Fatal("expected unplaceProjects to fail when target path is a directory")
		}
		if got, ok := e.AgentPlacement("box", "s1"); !ok || !slices.Equal(got.Projects, []string{"alpha"}) {
			t.Fatalf("failed unplaceProjects corrupted in-memory cache: ok=%v got=%+v", ok, got)
		}
		if err := e.Store.replaceProjects(map[string][]string{"box~s1": {"beta"}}, time.Now().UTC().Add(time.Hour)); err == nil {
			t.Fatal("expected replaceProjects to fail when target path is a directory")
		}
		if got, ok := e.AgentPlacement("box", "s1"); !ok || !slices.Equal(got.Projects, []string{"alpha"}) {
			t.Fatalf("failed replaceProjects corrupted in-memory cache: ok=%v got=%+v", ok, got)
		}
	})
}

func TestDeleteProjectMovesTransitiveMergeChainAndRestores(t *testing.T) {
	e := testEngine(t, nil)
	for _, p := range []*Project{
		{Slug: "proj-c", Name: "Project C", Status: "active"},
		{Slug: "proj-b", Name: "Project B", Status: "merged", MergedInto: "proj-c"},
		{Slug: "proj-a", Name: "Project A", Status: "merged", MergedInto: "proj-b"},
		{Slug: "other", Name: "Other", Status: "active"},
	} {
		if err := e.Store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Store.PutPerson(&Person{ID: "alice", Name: "Alice"}); err != nil {
		t.Fatal(err)
	}
	ap := e.Store.placements()
	ap.mu.Lock()
	ap.byKey["box~s1"] = kbwire.AgentPlacement{
		MachineID: "box",
		SessionID: "s1",
		Projects:  []string{"proj-a"},
		Updated:   time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC),
	}
	if err := ap.save(e.Store.agentPlacementsPath()); err != nil {
		ap.mu.Unlock()
		t.Fatal(err)
	}
	ap.mu.Unlock()
	rel := relationForStore("people/alice", kbwire.RelationOwns, "projects/proj-a", kbwire.RelationOriginHuman)
	if err := e.Store.UpdateRelations([]kbwire.Relation{rel}, nil); err != nil {
		t.Fatal(err)
	}

	at := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	entry, err := e.DeleteProject("proj-c", at)
	if err != nil {
		t.Fatal(err)
	}
	if !sameSet(entry.Merged, []string{"proj-a", "proj-b"}) {
		t.Fatalf("DeleteProject transitive Merged = %v, want [proj-a proj-b]", entry.Merged)
	}
	for _, gone := range []string{"proj-a", "proj-b", "proj-c"} {
		if _, ok := e.Store.Project(gone); ok {
			t.Fatalf("deleted chain member %q remained readable", gone)
		}
	}
	if _, ok := e.AgentPlacement("box", "s1"); ok {
		t.Fatal("placement referencing transitively merged project survived delete")
	}
	if len(e.Store.Relations()) != 0 {
		t.Fatalf("relation touching transitively merged project survived delete: %+v", e.Store.Relations())
	}

	if _, err := e.RestoreProject(entry.ID); err != nil {
		t.Fatal(err)
	}
	if a, ok := e.Store.Project("proj-a"); !ok || a.MergedInto != "proj-b" {
		t.Fatalf("proj-a after restore = %+v, %v", a, ok)
	}
	if b, ok := e.Store.Project("proj-b"); !ok || b.MergedInto != "proj-c" {
		t.Fatalf("proj-b after restore = %+v, %v", b, ok)
	}
	if c, ok := e.Store.Project("proj-c"); !ok || !c.Live() {
		t.Fatalf("proj-c after restore = %+v, %v", c, ok)
	}
	if got := slugsOf(e.ProjectsForAgent("box", "s1", "")); !slices.Equal(got, []string{"proj-c"}) {
		t.Fatalf("restored agent placement projects = %v, want [proj-c]", got)
	}
}

func TestPutProfileReadOnlyAndUnlocksBeforeNotify(t *testing.T) {
	dir := t.TempDir()
	st, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutPerson(&Person{ID: "p1", Name: "Alex"}); err != nil {
		t.Fatal(err)
	}

	t.Run("read_only", func(t *testing.T) {
		ro, err := OpenReadOnly(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ro.putProfile("p1", UserWriter, &PersonProfile{
			Facts: []ProfileItem{{Text: "fact", Sources: []string{"user"}}},
		}, time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("read-only putProfile = %v, want ErrReadOnly", err)
		}
	})

	t.Run("unlocks_before_notify", func(t *testing.T) {
		e := &Engine{Store: st}
		notified := make(chan struct{}, 1)
		e.Changed = func(c Change) {
			if c.Kind == KindPerson && c.ID == "p1" {
				if !st.personMu.TryLock() {
					t.Errorf("putProfile invoked observer while still holding personMu")
					return
				}
				st.personMu.Unlock()
				select {
				case notified <- struct{}{}:
				default:
				}
			}
		}
		e.ObserveChanges()

		if _, err := st.putProfile("p1", UserWriter, &PersonProfile{
			Facts: []ProfileItem{{Text: "works on core", Sources: []string{"user"}}},
		}, time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		select {
		case <-notified:
		default:
			t.Fatal("observer was not notified")
		}
	})
}

func TestCatalogIndexEscapesProjectOneLineAndTopicNoteLinks(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(&Project{
		Slug:    "alpha",
		Name:    "Alpha",
		Status:  "active",
		OneLine: "See [spec](missing.md) and [escape](../outside.md)",
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(st.path(KindTopic, "topic-a", "meta.json"), &Topic{
		Slug:   "topic-a",
		Name:   "Topic A",
		Points: 3,
		Note:   "Tracks [draft](broken.md) notes",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.WriteIndex(); err != nil {
		t.Fatal(err)
	}
	dead, err := st.VerifyIndex()
	if err != nil {
		t.Fatal(err)
	}
	if len(dead) != 0 {
		t.Fatalf("VerifyIndex reported unescaped links from freshly generated INDEX.md: %v", dead)
	}
}

func TestMatchesFindsRecordingArtifactsText(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	const recID = "11111111-1111-4111-8111-111111111111"
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	if err := writeJSON(st.path(KindRecording, recID, "meta.json"), &Recording{
		ID:        recID,
		Name:      "Architecture Sync",
		StartedAt: now,
		Updated:   now,
		Complete:  true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(st.path(KindRecording, recID, artifactsText), []byte("[A1] 10:05:00 shared_doc: ArtifactUniqueMarker42\n")); err != nil {
		t.Fatal(err)
	}

	found := e.Find("ArtifactUniqueMarker42", 10)
	if len(found) != 1 || found[0].Entry.ID != recID {
		t.Fatalf("Find did not locate recording artifact: %+v", found)
	}
	matches := e.Matches(KindRecording, recID, "ArtifactUniqueMarker42", 10)
	if len(matches) != 1 || !strings.HasSuffix(matches[0].Path, "/"+artifactsText) {
		t.Fatalf("Matches missed recording artifacts.md hit: %+v", matches)
	}
}

func TestProjectMemorySkipsEmptyIDLinesAndRetireHiddenLegacyDecision(t *testing.T) {
	t.Run("empty_id_lines_skipped", func(t *testing.T) {
		e := projectMemoryEngine(t, t.TempDir())
		putMemoryProject(t, e, "persona")
		memPath := e.Store.Path(KindProject, "persona", "memory.jsonl")
		if err := os.WriteFile(memPath, []byte("{}\n{\"unexpected\":true}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := e.ProjectMemory("persona", 10); len(got) != 0 {
			t.Fatalf("ProjectMemory returned empty-ID records: %+v", got)
		}
		if got, ok := e.ProjectMemoryForDispatch("persona", 5, 5, 5); ok || len(got.Outcomes) != 0 {
			t.Fatalf("ProjectMemoryForDispatch accepted empty-ID lines: ok=%v got=%+v", ok, got)
		}
		if e.ProjectMemoryHas("persona", "") {
			t.Fatal("ProjectMemoryHas matched empty ID")
		}
	})

	t.Run("retire_hidden_legacy_decision", func(t *testing.T) {
		e := projectMemoryEngine(t, t.TempDir())
		putMemoryProject(t, e, "persona")
		memPath := e.Store.Path(KindProject, "persona", "memory.jsonl")
		if err := e.AppendProjectMemory("persona", ProjectMemoryRecord{
			ID:         "m1",
			Conclusion: "shipped feature",
			Decision:   "keep default cap",
			Reason:     "safe bound",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.RetireProjectMemory("persona", "m1", "superseded", ProjectMemoryOwner, time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		beforeRaw, err := os.ReadFile(memPath)
		if err != nil {
			t.Fatal(err)
		}
		_, status, err := e.RetireProjectMemoryDetailed("persona", "m1:legacy-decision", "duplicate retire", ProjectMemoryOwner, time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatalf("RetireProjectMemoryDetailed on hidden legacy decision: %v", err)
		}
		if status != retireStatusHidden {
			t.Fatalf("status = %q, want %q", status, retireStatusHidden)
		}
		afterRaw, err := os.ReadFile(memPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(afterRaw) != string(beforeRaw) {
			t.Fatalf("retiring already-hidden legacy decision appended to memory.jsonl:\nbefore:\n%s\nafter:\n%s", beforeRaw, afterRaw)
		}
	})
}

func TestCloneEntryIsolatesMeetingRef(t *testing.T) {
	orig := Entry{
		Kind:       KindRecording,
		ID:         "rec-1",
		MeetingRef: &kbwire.EntryRef{Kind: kbwire.EntryRefKindEvents, ID: "ev-1"},
	}
	cloned := CloneEntry(orig)
	if cloned.MeetingRef == nil || cloned.MeetingRef.ID != "ev-1" {
		t.Fatalf("cloned MeetingRef = %+v", cloned.MeetingRef)
	}
	cloned.MeetingRef.ID = "mutated"
	if orig.MeetingRef.ID != "ev-1" {
		t.Fatalf("CloneEntry aliased MeetingRef pointer: orig=%+v", orig.MeetingRef)
	}
}

func TestRezoneNilNormalizesToLocalBeforeUTC(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Rezone(shanghai); err != nil {
		t.Fatal(err)
	}
	c := &Chat{ID: "chat-z", Name: "Zone Chat"}
	if err := st.PutChat(c); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 10, 31, 17, 30, 0, 0, time.UTC) // 2026-11-01 01:30 in Asia/Shanghai
	if err := st.AppendMessages(c, []Line{{At: at, Sender: "Alice", Text: "hello"}}); err != nil {
		t.Fatal(err)
	}

	// Rezone(nil) means time.Local; it must not poison s.settled with "UTC" so a subsequent Rezone(time.UTC) runs.
	if _, err := st.Rezone(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Rezone(time.UTC); err != nil {
		t.Fatal(err)
	}
	rawZone, err := os.ReadFile(filepath.Join(st.Path(KindChat, "chat-z", "messages"), zoneFile))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(rawZone)); got != "UTC" {
		t.Fatalf("chat .zone after Rezone(nil) -> Rezone(UTC) = %q, want UTC", got)
	}
	if days := st.Days("chat-z"); !slices.Equal(days, []string{"2026-10-31"}) {
		t.Fatalf("chat days after Rezone(UTC) = %v, want [2026-10-31]", days)
	}
}

func TestRelationsCacheDetectsSameTickAtomicReplaceAndHealsRecoverNoOp(t *testing.T) {
	t.Run("same_mtime_same_size_replace", func(t *testing.T) {
		st, err := NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		edgeA := relationForStore("people/alice", kbwire.RelationOwns, "projects/alpha", kbwire.RelationOriginHuman)
		edgeB := relationForStore("people/alice", kbwire.RelationOwns, "projects/bravo", kbwire.RelationOriginHuman)
		if err := st.UpdateRelations([]kbwire.Relation{edgeA}, nil); err != nil {
			t.Fatal(err)
		}
		path := st.relationsPath()
		infoA, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		rawB, err := kbrel.Encode([]kbwire.Relation{edgeB})
		if err != nil {
			t.Fatal(err)
		}
		if int64(len(rawB)) != infoA.Size() {
			t.Fatalf("test setup expected equal-size encoded ledgers: %d vs %d", len(rawB), infoA.Size())
		}
		if err := writeFile(path, rawB); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, infoA.ModTime(), infoA.ModTime()); err != nil {
			t.Fatal(err)
		}
		got, err := st.RelationsStrict()
		if err != nil || len(got) != 1 || got[0].To != "projects/bravo" {
			t.Fatalf("relationCache missed same-mtime same-size atomic replacement: got=%+v err=%v", got, err)
		}
	})

	t.Run("recover_invalid_heals_noop_write", func(t *testing.T) {
		st, err := NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		path := st.relationsPath()
		corrupt := []byte(`{"version":1,"relations":[
			{"from":"people/alice","kind":"owns","to":"projects/alpha","origin":"human"},
			{"from":"projects/bad","kind":"owns","to":"projects/core","origin":"agent"}]}`)
		if err := os.WriteFile(path, corrupt, 0o600); err != nil {
			t.Fatal(err)
		}
		st.relations = relationCache{}
		agentSame := relationForStore("people/alice", kbwire.RelationOwns, "projects/alpha", kbwire.RelationOriginAgent)
		if err := st.updateRelations([]kbwire.Relation{agentSame}, nil, true); err != nil {
			t.Fatalf("updateRelations recoverInvalid: %v", err)
		}
		healed, err := st.RelationsStrict()
		if err != nil || len(healed) != 1 || healed[0].To != "projects/alpha" {
			t.Fatalf("recoverInvalid left corrupt ledger unhealed: got=%+v err=%v", healed, err)
		}
	})
}
