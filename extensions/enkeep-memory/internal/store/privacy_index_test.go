package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

type stubColdStore struct {
	gen     uint64
	entries []*entry.Entry
	stream  func(fn func(e *entry.Entry) error) error
}

func (c *stubColdStore) Manifest() *ColdManifest { return &ColdManifest{Generation: c.gen} }
func (c *stubColdStore) LookupEntry(id string) (*entry.Entry, bool, error) {
	for _, e := range c.entries {
		if e.ID == id {
			return e, true, nil
		}
	}
	return nil, false, nil
}
func (c *stubColdStore) LookupPersonEntries([]string, map[string]bool) ([]*entry.Entry, error) {
	return nil, nil
}
func (c *stubColdStore) StreamEntries(fn func(e *entry.Entry) error) error {
	if c.stream != nil {
		return c.stream(fn)
	}
	for _, e := range c.entries {
		if err := fn(e); err != nil {
			return err
		}
	}
	return nil
}
func (c *stubColdStore) StreamDigestBodies(func(string, []Point, []string) error) error { return nil }

func TestPrivacyIndex_GraphClosure_ThreeSources_Cycles_AndHotOverride(t *testing.T) {
	st := &State{
		DomainRelabelVersion: 1,
		Entries: map[string]*entry.Entry{
			// L1: hot work container backed by cold health member.
			"hot-cont-l1": {ID: "hot-cont-l1", Facet: entry.World, Domain: entry.Work, Members: []string{"cold-health-l1"}},
			// L3: hot container backed by cold Retired health member + depth-3 chain + missing + wrong/deleted.
			"hot-cont-l3-ret":  {ID: "hot-cont-l3-ret", Facet: entry.Workflow, Domain: entry.Work, Members: []string{"cold-ret-health"}},
			"hot-cont-l3-d3":   {ID: "hot-cont-l3-d3", Facet: entry.World, Domain: entry.Work, Members: []string{"cold-mid-1"}},
			"hot-cont-l3-miss": {ID: "hot-cont-l3-miss", Facet: entry.World, Domain: entry.Work, Members: []string{"does-not-exist"}},
			"hot-cont-l3-wrng": {ID: "hot-cont-l3-wrng", Facet: entry.World, Domain: entry.Work, Members: []string{"wrong-entry"}},
			"wrong-entry":      {ID: "wrong-entry", Facet: entry.World, Domain: entry.Work, Verdicts: []entry.Verdict{{Mark: "wrong"}}},
			"deleted-entry":    {ID: "deleted-entry", Facet: entry.World, Domain: entry.Work, Deleted: true},
			// MF-3: deleted/wrong health entry still elevates container to health (not just life!).
			"deleted-health":        {ID: "deleted-health", Facet: entry.World, Domain: entry.Health, Deleted: true},
			"wrong-health":          {ID: "wrong-health", Facet: entry.World, Domain: entry.Health, Verdicts: []entry.Verdict{{Mark: "wrong"}}},
			"hot-cont-del-health":   {ID: "hot-cont-del-health", Facet: entry.Workflow, Domain: entry.Work, Members: []string{"hot-work-leaf", "deleted-health"}},
			"hot-cont-wrong-health": {ID: "hot-cont-wrong-health", Facet: entry.Workflow, Domain: entry.Work, Members: []string{"hot-work-leaf", "wrong-health"}},
			"hot-merged-del-health": {ID: "hot-merged-del-health", Facet: entry.World, Domain: entry.Work, MergedInto: "deleted-health"},
			// Tombstone work cannot prove work alone, but with real work leaf it does not block.
			"hot-cont-tomb-plus-work": {ID: "hot-cont-tomb-plus-work", Facet: entry.Workflow, Domain: entry.Work, Members: []string{"deleted-entry", "hot-work-leaf"}},
			// L4: work entry merged into life target, and dangling merged_into.
			"hot-merged-l4":       {ID: "hot-merged-l4", Facet: entry.World, Domain: entry.Work, MergedInto: "cold-life-target"},
			"hot-merged-dangling": {ID: "hot-merged-dangling", Facet: entry.World, Domain: entry.Work, MergedInto: "missing-target"},
			// Work-method mixed work+life stays work, non-work-method mixed escalates to life, health strictly health.
			"wm-mixed-ok":      {ID: "wm-mixed-ok", Facet: entry.Workflow, Domain: entry.Work, Members: []string{"hot-work-leaf", "cold-life-target"}},
			"nonwm-mixed-life": {ID: "nonwm-mixed-life", Facet: entry.World, Domain: entry.Work, Members: []string{"hot-work-leaf", "cold-life-target"}},
			"wm-mixed-health":  {ID: "wm-mixed-health", Facet: entry.Workflow, Domain: entry.Work, Members: []string{"hot-work-leaf", "cold-health-l1"}},
			"hot-work-leaf":    {ID: "hot-work-leaf", Facet: entry.Workflow, Domain: entry.Work, Text: "deploy checklist"},
			// MF-6: member cycle A <-> B with only life leaves MUST NOT bootstrap each other as work.
			"cyc-a": {ID: "cyc-a", Facet: entry.Workflow, Domain: entry.Work, Members: []string{"cyc-b", "cold-life-target"}},
			"cyc-b": {ID: "cyc-b", Facet: entry.Workflow, Domain: entry.Work, Members: []string{"cyc-a", "cold-life-target"}},
			// MF-6 positive control: cycle C <-> D where D has a real work leaf stays work.
			"cyc-c": {ID: "cyc-c", Facet: entry.Workflow, Domain: entry.Work, Members: []string{"cyc-d", "cold-life-target"}},
			"cyc-d": {ID: "cyc-d", Facet: entry.Workflow, Domain: entry.Work, Members: []string{"cyc-c", "hot-work-leaf"}},
			// Hot entry shadows cold entry with same ID (cold was work, hot is now health).
			"shadow-id": {ID: "shadow-id", Facet: entry.World, Domain: entry.Health},
		},
		coldStore: &stubColdStore{
			gen: 7,
			entries: []*entry.Entry{
				{ID: "cold-health-l1", Facet: entry.World, Domain: entry.Health},
				{ID: "cold-ret-health", Facet: entry.World, Domain: entry.Health, Status: entry.Retired},
				{ID: "cold-mid-1", Facet: entry.World, Domain: entry.Work, Members: []string{"cold-mid-2"}},
				{ID: "cold-mid-2", Facet: entry.World, Domain: entry.Work, Members: []string{"cold-leaf-life"}},
				{ID: "cold-leaf-life", Facet: entry.World, Domain: entry.Life},
				{ID: "cold-life-target", Facet: entry.World, Domain: entry.Life},
				{ID: "cold-work-o2", Facet: entry.Workflow, Domain: entry.Work, Text: "release checklist"},
				{ID: "shadow-id", Facet: entry.World, Domain: entry.Work},
				// Cold container pointing to shadow-id must pick up hot override!
				{ID: "cold-refs-shadow", Facet: entry.World, Domain: entry.Work, Members: []string{"shadow-id"}},
			},
		},
	}

	cold, err := BuildColdPrivacyIndex(st, nil)
	if err != nil {
		t.Fatalf("BuildColdPrivacyIndex: %v", err)
	}
	dir := t.TempDir()
	if err := cold.Save(dir); err != nil {
		t.Fatalf("cold.Save: %v", err)
	}
	loadedCold, err := LoadColdPrivacyIndex(dir)
	if err != nil {
		t.Fatalf("LoadColdPrivacyIndex: %v", err)
	}
	if !loadedCold.Matches(1, 7, "") || loadedCold.Matches(2, 7, "") || loadedCold.Matches(1, 8, "") || loadedCold.Matches(1, 7, "abc") {
		t.Fatalf("ColdPrivacyIndex.Matches failed: %+v", loadedCold)
	}

	idx := BuildPrivacyIndexFromCold(st, loadedCold, nil)

	wantNormal := map[string]entry.PrivacyTier{
		"hot-cont-l1":             entry.PrivacyOwnerHealth,
		"hot-cont-l3-ret":         entry.PrivacyOwnerHealth,
		"hot-cont-l3-d3":          entry.PrivacyOwnerLife,
		"hot-cont-l3-miss":        entry.PrivacyOwnerLife,
		"hot-cont-l3-wrng":        entry.PrivacyOwnerLife,
		"hot-cont-del-health":     entry.PrivacyOwnerHealth,
		"hot-cont-wrong-health":   entry.PrivacyOwnerHealth,
		"hot-merged-del-health":   entry.PrivacyOwnerHealth,
		"hot-cont-tomb-plus-work": entry.PrivacyWorkOrGeneral,
		"hot-merged-l4":           entry.PrivacyOwnerLife,
		"hot-merged-dangling":     entry.PrivacyOwnerLife,
		"wm-mixed-ok":             entry.PrivacyWorkOrGeneral,
		"nonwm-mixed-life":        entry.PrivacyOwnerLife,
		"wm-mixed-health":         entry.PrivacyOwnerHealth,
		"hot-work-leaf":           entry.PrivacyWorkOrGeneral,
		"cold-work-o2":            entry.PrivacyWorkOrGeneral,
		"cyc-a":                   entry.PrivacyOwnerLife,
		"cyc-b":                   entry.PrivacyOwnerLife,
		"cyc-c":                   entry.PrivacyWorkOrGeneral,
		"cyc-d":                   entry.PrivacyWorkOrGeneral,
		"shadow-id":               entry.PrivacyOwnerHealth,
		"cold-refs-shadow":        entry.PrivacyOwnerHealth,
	}
	for id, wantTier := range wantNormal {
		got, kind := idx.Lookup(id)
		if kind != entry.SourceNormal || got != wantTier {
			t.Errorf("Lookup(%q) = (%q, kind=%d), want (%q, SourceNormal)", id, got, kind, wantTier)
		}
	}

	// Verify 3-source semantics: missing/nil/empty fail closed to owner_life, vs tombstone work vs tombstone health.
	if got, kind := idx.Lookup("does-not-exist"); kind != entry.SourceMissing || got != entry.PrivacyOwnerLife {
		t.Errorf("Lookup(missing) = (%q, %d), want (owner_life, SourceMissing)", got, kind)
	}
	if got, kind := (*PrivacyIndex)(nil).Lookup("any"); kind != entry.SourceMissing || got != entry.PrivacyOwnerLife {
		t.Errorf("nil PrivacyIndex.Lookup = (%q, %d), want (owner_life, SourceMissing)", got, kind)
	}
	if got, kind := (&PrivacyIndex{}).Lookup("any"); kind != entry.SourceMissing || got != entry.PrivacyOwnerLife {
		t.Errorf("empty PrivacyIndex.Lookup = (%q, %d), want (owner_life, SourceMissing)", got, kind)
	}
	if (&State{}).PrivacyLookup() != nil || (&State{privacyIdx: &PrivacyIndex{}}).PrivacyLookup() != nil {
		t.Errorf("State.PrivacyLookup() must return nil when index is nil or empty")
	}
	for _, id := range []string{"wrong-entry", "deleted-entry"} {
		if got, kind := idx.Lookup(id); kind != entry.SourceTombstone || got != entry.PrivacyWorkOrGeneral {
			t.Errorf("Lookup(%q) = (%q, %d), want (work_or_general, SourceTombstone)", id, got, kind)
		}
	}
	for _, id := range []string{"deleted-health", "wrong-health"} {
		if got, kind := idx.Lookup(id); kind != entry.SourceTombstone || got != entry.PrivacyOwnerHealth {
			t.Errorf("Lookup(%q) = (%q, %d), want (owner_health, SourceTombstone)", id, got, kind)
		}
	}
}

func TestStorePrivacyIndex_EndToEnd_Mutations_Rollback_Restart_AndSlimConsistency(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenWithOptions(dir, OpenOptions{})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	st.NoEvents = true
	st.S.DomainRelabelVersion = 0

	// 1. Add new entry -> Save -> privacy index updates immediately.
	st.PutNewEntry(&entry.Entry{
		ID: "e-1", Facet: entry.Tools, Domain: entry.Work, OriginSpace: "team-a",
		Text: "resting heart rate sensor batch fails on rate limit",
	})
	st.PutNewEntry(&entry.Entry{
		ID: "e-2", Facet: entry.World, Domain: entry.Work, OriginSpace: "team-a",
		Text: "plain work checklist",
	})
	st.PutNewEntry(&entry.Entry{
		ID: "e-cont", Facet: entry.World, Domain: entry.Work,
		Members: []string{"e-2"}, Text: "container",
	})
	if err := st.Save(); err != nil {
		t.Fatalf("Save 1: %v", err)
	}
	if got, _ := st.S.PrivacyLookup()("e-1"); got != entry.PrivacyOwnerHealth {
		t.Fatalf("v0 legacy health e-1 = %q, want owner_health", got)
	}
	if got, _ := st.S.PrivacyLookup()("e-cont"); got != entry.PrivacyWorkOrGeneral {
		t.Fatalf("initial e-cont = %q, want work_or_general", got)
	}

	// 2. SlimServeEntries vs Full mode consistency (MF-7): re-open same store in both modes and compare every entry.
	fullSt, err := OpenWithOptions(dir, OpenOptions{SlimServeEntries: false})
	if err != nil {
		t.Fatalf("Open full: %v", err)
	}
	slimSt, err := OpenWithOptions(dir, OpenOptions{SlimServeEntries: true})
	if err != nil {
		t.Fatalf("Open slim: %v", err)
	}
	for _, id := range []string{"e-1", "e-2", "e-cont"} {
		ft, fk := fullSt.S.PrivacyLookup()(id)
		smt, smk := slimSt.S.PrivacyLookup()(id)
		if ft != smt || fk != smk {
			t.Fatalf("full vs slim mismatch on %s: full=(%q,%d) slim=(%q,%d)", id, ft, fk, smt, smk)
		}
	}
	// Even after EnsurePrivacyIndex changes explicit space domains on a slim store, hints stay consistent!
	explicit := map[string]string{"team-a": entry.Life}
	if _, err := fullSt.EnsurePrivacyIndex(explicit); err != nil {
		t.Fatalf("full EnsurePrivacyIndex: %v", err)
	}
	if _, err := slimSt.EnsurePrivacyIndex(explicit); err != nil {
		t.Fatalf("slim EnsurePrivacyIndex: %v", err)
	}
	for _, id := range []string{"e-1", "e-2", "e-cont"} {
		ft, fk := fullSt.S.PrivacyLookup()(id)
		smt, smk := slimSt.S.PrivacyLookup()(id)
		if ft != smt || fk != smk {
			t.Fatalf("full vs slim mismatch after explicit change on %s: full=(%q,%d) slim=(%q,%d)", id, ft, fk, smt, smk)
		}
	}

	// 3. Change category / merge / delete -> Save -> index updates immediately without invalidating disk cache.
	e2 := st.MutateEntry("e-2")
	e2.Categories = []entry.Category{{Name: entry.CatFinance, By: entry.ByUser}}
	if err := st.Save(); err != nil {
		t.Fatalf("Save category change: %v", err)
	}
	if got, _ := st.S.PrivacyLookup()("e-cont"); got != entry.PrivacyOwnerLife {
		t.Fatalf("after e-2 categorized finance, e-cont = %q, want owner_life", got)
	}

	// 4. Failed write / rollback via ReloadFromDiskLocked restores previous tier.
	e2Dirty := st.MutateEntry("e-2")
	e2Dirty.Domain = entry.Health // uncommitted mutation
	st.S.Entries["e-uncommitted"] = &entry.Entry{ID: "e-uncommitted", Facet: entry.World, Domain: entry.Health}
	if err := st.ReloadFromDiskLocked(); err != nil {
		t.Fatalf("ReloadFromDiskLocked: %v", err)
	}
	if got, _ := st.S.PrivacyLookup()("e-cont"); got != entry.PrivacyOwnerLife {
		t.Fatalf("after rollback e-cont = %q, want owner_life (not uncommitted health)", got)
	}
	if _, kind := st.S.PrivacyLookup()("e-uncommitted"); kind != entry.SourceMissing {
		t.Fatalf("after rollback e-uncommitted should be SourceMissing, got %d", kind)
	}

	// 5. Merge + Delete + Restart.
	st.MutateEntry("e-2").MergedInto = "e-1"
	st.MutateEntry("e-1").Deleted = true
	if err := st.Save(); err != nil {
		t.Fatalf("Save merge+delete: %v", err)
	}
	restarted, err := OpenWithOptions(dir, OpenOptions{})
	if err != nil {
		t.Fatalf("Restart OpenWithOptions: %v", err)
	}
	if got, kind := restarted.S.PrivacyLookup()("e-1"); kind != entry.SourceTombstone || got != entry.PrivacyOwnerHealth {
		t.Fatalf("after restart deleted health e-1 = (%q, %d), want (owner_health, SourceTombstone)", got, kind)
	}
	if got, _ := restarted.S.PrivacyLookup()("e-2"); got != entry.PrivacyOwnerHealth {
		t.Fatalf("after restart merged e-2 = %q, want owner_health", got)
	}
	if got, _ := restarted.S.PrivacyLookup()("e-cont"); got != entry.PrivacyOwnerHealth {
		t.Fatalf("after restart container e-cont = %q, want owner_health", got)
	}

	// 6. LiveDelta overlay (mark-wrong / restore / fast-observe) updates PrivacyLookup on the overlaid State.
	base := restarted.S
	deltaSnap := &LiveDeltaSnapshot{
		Gen: 1,
		Events: []LiveDeltaEvent{
			{EventID: "ev-fast", Kind: LiveDeltaFastObserve, At: "2026-12-27T01:00:00Z", Day: "2026-12-27", Entry: &entry.Entry{
				ID: "e-delta-health", Facet: entry.World, Domain: entry.Health, Status: entry.Stable, Text: "clinic follow-up",
			}},
		},
	}
	overlaid, _, _ := ApplyLiveDeltaOverlay(base, deltaSnap)
	if got, kind := overlaid.PrivacyLookup()("e-delta-health"); kind != entry.SourceNormal || got != entry.PrivacyOwnerHealth {
		t.Fatalf("LiveDelta fast-observe e-delta-health = (%q, %d), want (owner_health, SourceNormal)", got, kind)
	}
	if _, kind := base.PrivacyLookup()("e-delta-health"); kind != entry.SourceMissing {
		t.Fatalf("LiveDelta overlay mutated base PrivacyIndex!")
	}
}

func TestPrivacyIndex_Scale83kRealColdSegmentJSONPerformanceAndMemory(t *testing.T) {
	const (
		nHot  = 32500
		nCold = 50500
	)
	dir := t.TempDir()
	coldDir := filepath.Join(dir, ColdDirName)
	if err := os.MkdirAll(coldDir, 0o700); err != nil {
		t.Fatalf("mkdir cold: %v", err)
	}
	segName := "entries-gen-36.seg"
	var buf bytes.Buffer
	h := sha256.New()
	for i := 0; i < nCold; i++ {
		e := entry.Entry{
			ID:     fmt.Sprintf("c-%06d", i),
			Facet:  entry.World,
			Domain: entry.Work,
			Text:   "cold entry payload text for realistic json unmarshal sizing",
			Evidence: []entry.Evidence{
				{Source: entry.SrcAssistant, Ref: "chat/1", Day: "2026-12-01", Who: entry.WhoSelf, Quote: "representative quote payload that coldPrivEntry skips via discardJSON"},
			},
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}, {Kind: entry.ScopeProject, Name: "service-beta"}},
		}
		if i%22 == 0 {
			e.Domain = entry.Life
		} else if i%500 == 3 {
			e.Domain = entry.Health
		}
		if i < 3900 {
			e.Members = []string{fmt.Sprintf("c-%06d", 10000+i)}
		}
		if i >= 4000 && i < 4320 {
			e.MergedInto = fmt.Sprintf("c-%06d", i-4000)
		}
		b, err := json.Marshal(&e)
		if err != nil {
			t.Fatalf("marshal cold %d: %v", i, err)
		}
		b = append(b, '\n')
		buf.Write(b)
		h.Write(b)
	}
	if err := os.WriteFile(filepath.Join(coldDir, segName), buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write seg: %v", err)
	}
	man := &ColdManifest{
		Version:    1,
		Generation: 36,
		Segments: []ColdSegment{{
			Kind:    coldKindEntries,
			File:    segName,
			Records: nCold,
			Bytes:   int64(buf.Len()),
			SHA256:  hex.EncodeToString(h.Sum(nil)),
		}},
	}
	buf.Reset()

	hot := make(map[string]*entry.Entry, nHot)
	for i := 0; i < nHot; i++ {
		id := fmt.Sprintf("h-%06d", i)
		e := &entry.Entry{ID: id, Facet: entry.Workflow, Domain: entry.Work}
		if i%20 == 0 {
			e.Domain = entry.Life
		} else if i%400 == 1 {
			e.Domain = entry.Health
		}
		if i < 3000 {
			e.Members = []string{fmt.Sprintf("c-%06d", i*2), fmt.Sprintf("c-%06d", i*2+1)}
		}
		hot[id] = e
	}
	st := &State{
		DomainRelabelVersion: 1,
		Entries:              hot,
		coldStore:            &segColdStore{dir: coldDir, man: man},
	}

	runtime.GC()
	runtime.GC()
	var mBefore, mPeak, mAfter runtime.MemStats
	runtime.ReadMemStats(&mBefore)
	t0 := time.Now()
	cold, err := BuildColdPrivacyIndex(st, nil)
	if err != nil {
		t.Fatalf("BuildColdPrivacyIndex(83k): %v", err)
	}
	idx := BuildPrivacyIndexFromCold(st, cold, nil)
	buildDur := time.Since(t0)
	runtime.ReadMemStats(&mPeak)
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&mAfter)
	runtime.KeepAlive(st)
	runtime.KeepAlive(idx)

	var buildHeapDelta int64
	if mPeak.HeapAlloc > mBefore.HeapAlloc {
		buildHeapDelta = int64(mPeak.HeapAlloc - mBefore.HeapAlloc)
	}
	if err := cold.Save(dir); err != nil {
		t.Fatalf("cold.Save(83k): %v", err)
	}

	// Measure warm load (disk gob load + hot overlay) and resident heap delta.
	cold = nil
	idx = nil
	runtime.GC()
	runtime.GC()
	var wBefore, wAfter runtime.MemStats
	runtime.ReadMemStats(&wBefore)
	t1 := time.Now()
	loadedCold, err := LoadColdPrivacyIndex(dir)
	if err != nil {
		t.Fatalf("LoadColdPrivacyIndex(83k): %v", err)
	}
	warmIdx := BuildPrivacyIndexFromCold(st, loadedCold, nil)
	warmDur := time.Since(t1)
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&wAfter)
	runtime.KeepAlive(st)
	runtime.KeepAlive(warmIdx)

	var residentDelta int64
	if wAfter.HeapAlloc > wBefore.HeapAlloc {
		residentDelta = int64(wAfter.HeapAlloc - wBefore.HeapAlloc)
	}
	t.Logf("83k real-seg JSON: coldBuild+overlay=%v peakDelta=%.2fMiB warmLoad+overlay=%v residentDelta=%.2fMiB",
		buildDur, float64(buildHeapDelta)/(1<<20), warmDur, float64(residentDelta)/(1<<20))

	if buildDur >= 3*time.Second {
		if raceEnabled {
			t.Logf("note: cold build took %v under -race (non-race limit < 3s)", buildDur)
		} else {
			t.Errorf("cold build took %v, want < 3s", buildDur)
		}
	}
	if buildHeapDelta >= 15<<20 {
		t.Errorf("cold build heap delta = %.2f MiB, want < 15 MiB", float64(buildHeapDelta)/(1<<20))
	}
	if warmDur >= 50*time.Millisecond {
		t.Logf("note: warmLoad+overlay took %v (target <50ms on Mac/prod CPU)", warmDur)
	}
	if residentDelta >= 3<<20 {
		t.Errorf("resident heap delta = %.2f MiB, want < 3 MiB", float64(residentDelta)/(1<<20))
	}
}

func TestPrivacyIndex_DiskCorruption_Staleness_RefreshFailure_AndInMemorySaves(t *testing.T) {
	dir := t.TempDir()
	coldDir := filepath.Join(dir, ColdDirName)
	if err := os.MkdirAll(coldDir, 0o700); err != nil {
		t.Fatalf("mkdir cold: %v", err)
	}
	writeColdSeg := func(gen uint64, entries []*entry.Entry) {
		var buf bytes.Buffer
		h := sha256.New()
		for _, e := range entries {
			b, err := json.Marshal(e)
			if err != nil {
				t.Fatalf("marshal cold: %v", err)
			}
			b = append(b, '\n')
			buf.Write(b)
			h.Write(b)
		}
		segName := fmt.Sprintf("entries-gen-%d.seg", gen)
		if err := os.WriteFile(filepath.Join(coldDir, segName), buf.Bytes(), 0o600); err != nil {
			t.Fatalf("write seg: %v", err)
		}
		man := &ColdManifest{
			Version:    1,
			Generation: gen,
			Segments: []ColdSegment{{
				Kind: coldKindEntries, File: segName, Records: len(entries),
				Bytes: int64(buf.Len()), SHA256: hex.EncodeToString(h.Sum(nil)),
			}},
		}
		mb, _ := json.Marshal(man)
		if err := os.WriteFile(filepath.Join(coldDir, ColdManifestName), mb, 0o600); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
	}

	writeColdSeg(1, []*entry.Entry{
		{ID: "c-health", Facet: entry.World, Domain: entry.Health, Text: "clinic record"},
		{ID: "c-work", Facet: entry.Workflow, Domain: entry.Work, OriginSpace: "sp-a", Text: "deploy checklist"},
	})
	st, err := OpenWithOptions(dir, OpenOptions{})
	if err != nil {
		t.Fatalf("OpenWithOptions initial: %v", err)
	}
	st.NoEvents = true
	st.S.DomainRelabelVersion = 1
	st.PutNewEntry(&entry.Entry{ID: "h-work", Facet: entry.Workflow, Domain: entry.Work, Text: "hot work"})
	if err := st.Save(); err != nil {
		t.Fatalf("st.Save: %v", err)
	}
	if _, err := st.EnsurePrivacyIndex(nil); err != nil {
		t.Fatalf("EnsurePrivacyIndex: %v", err)
	}
	binPath := filepath.Join(dir, PrivacyIndexFilename)
	goodRaw, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatalf("read privacy-index.bin: %v", err)
	}
	if _, err := LoadColdPrivacyIndex(dir); err != nil {
		t.Fatalf("LoadColdPrivacyIndex(good): %v", err)
	}

	// 1a. Same-length byte flip inside Special (flip T byte 3->1) MUST be rejected by checksum and recomputed on Open.
	flipped := append([]byte(nil), goodRaw...)
	flipped[len(flipped)-10] ^= 0x02 // corrupt Special T byte while preserving total file size
	if err := os.WriteFile(binPath, flipped, 0o600); err != nil {
		t.Fatalf("write flipped: %v", err)
	}
	if _, err := LoadColdPrivacyIndex(dir); err == nil {
		t.Fatalf("LoadColdPrivacyIndex accepted same-length byte-flipped file")
	}
	reopened, err := OpenWithOptions(dir, OpenOptions{})
	if err != nil {
		t.Fatalf("OpenWithOptions after flip: %v", err)
	}
	if got, _ := reopened.S.PrivacyLookup()("c-health"); got != entry.PrivacyOwnerHealth {
		t.Fatalf("after same-length corruption recovery c-health = %q, want owner_health", got)
	}

	// 1b. Out-of-range SourceKind (K=99 and K=0) WITH valid recomputed checksum MUST be rejected.
	for _, badK := range []byte{0, 99} {
		forged := append([]byte(nil), goodRaw...)
		// Special entry layout: 16B hash + 1B T + 1B K; last byte before 8-byte checksum is Special[0].K (NR==0).
		forged[len(forged)-9] = badK
		sum := sha256.Sum256(forged[:len(forged)-8])
		copy(forged[len(forged)-8:], sum[:8])
		if err := os.WriteFile(binPath, forged, 0o600); err != nil {
			t.Fatalf("write badK=%d: %v", badK, err)
		}
		if _, err := LoadColdPrivacyIndex(dir); err == nil {
			t.Fatalf("LoadColdPrivacyIndex accepted invalid SourceKind K=%d", badK)
		}
	}

	// 1c. Truncation and unknown format version MUST be rejected and recomputed.
	if err := os.WriteFile(binPath, goodRaw[:len(goodRaw)-4], 0o600); err != nil {
		t.Fatalf("write truncated: %v", err)
	}
	if _, err := LoadColdPrivacyIndex(dir); err == nil {
		t.Fatalf("LoadColdPrivacyIndex accepted truncated file")
	}
	badVer := append([]byte(nil), goodRaw...)
	badVer[4] = 99 // Ver little-endian low byte
	vsum := sha256.Sum256(badVer[:len(badVer)-8])
	copy(badVer[len(badVer)-8:], vsum[:8])
	if err := os.WriteFile(binPath, badVer, 0o600); err != nil {
		t.Fatalf("write badVer: %v", err)
	}
	if _, err := LoadColdPrivacyIndex(dir); err == nil {
		t.Fatalf("LoadColdPrivacyIndex accepted unknown version")
	}

	// 1d. Stale ColdGeneration / RelabelVersion / SpaceDomainsHash triggers recompute.
	if err := os.WriteFile(binPath, goodRaw, 0o600); err != nil {
		t.Fatalf("restore goodRaw: %v", err)
	}
	writeColdSeg(2, []*entry.Entry{
		{ID: "c-health", Facet: entry.World, Domain: entry.Health, Text: "clinic record"},
		{ID: "c-work", Facet: entry.Workflow, Domain: entry.Life, OriginSpace: "sp-a", Text: "now life"},
	})
	stGen2, err := OpenWithOptions(dir, OpenOptions{})
	if err != nil {
		t.Fatalf("OpenWithOptions gen2: %v", err)
	}
	if got, _ := stGen2.S.PrivacyLookup()("c-work"); got != entry.PrivacyOwnerLife {
		t.Fatalf("after ColdGeneration bump c-work = %q, want owner_life", got)
	}
	if _, err := stGen2.EnsurePrivacyIndex(map[string]string{"sp-a": entry.Health}); err != nil {
		t.Fatalf("EnsurePrivacyIndex explicit health: %v", err)
	}
	if got, _ := stGen2.S.PrivacyLookup()("c-work"); got != entry.PrivacyOwnerHealth {
		t.Fatalf("after SpaceDomainsHash change c-work = %q, want owner_health", got)
	}

	// 1e. Refresh failure MUST clear s.S.privacyIdx (fail-closed) instead of keeping stale index.
	stFail := &Store{
		S: &State{
			DomainRelabelVersion: 1,
			Entries:              map[string]*entry.Entry{"h-work": {ID: "h-work", Facet: entry.Workflow, Domain: entry.Work}},
			coldStore:            &stubColdStore{gen: 10, entries: []*entry.Entry{{ID: "c-1", Facet: entry.World, Domain: entry.Work}}},
		},
	}
	if err := stFail.refreshPrivacyIndexLocked(); err != nil || stFail.S.PrivacyIndex() == nil {
		t.Fatalf("initial refresh failed: err=%v idx=%v", err, stFail.S.PrivacyIndex())
	}
	stFail.S.coldStore = &stubColdStore{
		gen: 11,
		stream: func(func(*entry.Entry) error) error {
			return fmt.Errorf("injected cold read error")
		},
	}
	if err := stFail.refreshPrivacyIndexLocked(); err == nil {
		t.Fatalf("expected refreshPrivacyIndexLocked error on cold failure")
	}
	if stFail.S.PrivacyIndex() != nil || stFail.S.PrivacyLookup() != nil {
		t.Fatalf("refresh failure left stale privacyIdx non-nil (must fail closed)")
	}
	if got, kind := stFail.S.PrivacyIndex().Lookup("h-work"); got != entry.PrivacyOwnerLife || kind != entry.SourceMissing {
		t.Fatalf("nil privacyIdx Lookup = (%q, %d), want (owner_life, SourceMissing)", got, kind)
	}

	// Non-must-fix #2: In-memory store (Dir == "") refreshes privacy index on PrepareDetachedSave & SaveHotStateOnly.
	memSt, err := Open("")
	if err != nil {
		t.Fatalf("Open memory store: %v", err)
	}
	memSt.PutNewEntry(&entry.Entry{ID: "m-1", Facet: entry.Workflow, Domain: entry.Work, Text: "mem work"})
	if snap, err := memSt.PrepareDetachedSave(); err != nil || snap != nil {
		t.Fatalf("PrepareDetachedSave mem = (%v, %v), want (nil, nil)", snap, err)
	}
	if got, _ := memSt.S.PrivacyLookup()("m-1"); got != entry.PrivacyWorkOrGeneral {
		t.Fatalf("in-memory PrepareDetachedSave m-1 = %q, want work_or_general", got)
	}
	memSt.MutateEntry("m-1").Domain = entry.Health
	if saved, err := memSt.SaveHotStateOnly(); err != nil || !saved {
		t.Fatalf("SaveHotStateOnly mem = (%v, %v), want (true, nil)", saved, err)
	}
	if got, _ := memSt.S.PrivacyLookup()("m-1"); got != entry.PrivacyOwnerHealth {
		t.Fatalf("in-memory SaveHotStateOnly m-1 = %q, want owner_health", got)
	}
}

func TestStorePrivacyIndex_PostSaveDehydrateServeParity(t *testing.T) {
	dir := buildLazyTestSplitStore(t, nil)
	slimSt, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence: true, LazyLedgers: true, LazyMemberSummary: true, SlimServeEntries: true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions slim: %v", err)
	}
	slimSt.NoEvents = true
	slimSt.S.DomainRelabelVersion = 0
	slimSt.PutNewEntry(&entry.Entry{
		ID: "e-orig-health", Facet: entry.Tools, Domain: entry.Work,
		Text: "sync worker", Why: "never drop blood pressure readings",
	})
	slimSt.PutNewEntry(&entry.Entry{
		ID: "e-user-edit-health", Facet: entry.Workflow, Domain: entry.Work,
		Text: "ordinary checklist", User: &entry.UserEdit{Text: "每天记录静息心率和血氧"},
		Why: "stale sensor cache",
	})
	slimSt.PutNewEntry(&entry.Entry{
		ID: "e-guardrail-concrete", Facet: entry.Interaction, Domain: entry.Work,
		GuardrailExempt: true, Categories: []entry.Category{{Name: entry.CatFinance, By: entry.ByModel}},
		Text: "my salary mortgage figure stays private", Why: "personal finance context",
	})
	slimSt.PutNewEntry(&entry.Entry{
		ID: "e-work-plain", Facet: entry.Workflow, Domain: entry.Work,
		Text: "run unit tests before merge", Why: "catch regressions early",
	})
	if err := slimSt.Save(); err != nil {
		t.Fatalf("slimSt.Save: %v", err)
	}
	// Post-save dehydration strips Why on split-sidecar entries while preserving sealed privacy hints.
	if slimSt.S.Entries["e-orig-health"].Why != "" {
		t.Fatalf("expected post-save serve dehydration to strip Why, got %q", slimSt.S.Entries["e-orig-health"].Why)
	}
	if slimSt.S.Entries["e-user-edit-health"].Why != "" {
		t.Fatalf("expected post-save serve dehydration to strip Why on e-user-edit-health, got %q", slimSt.S.Entries["e-user-edit-health"].Why)
	}
	fullSt, err := OpenWithOptions(dir, OpenOptions{SlimServeEntries: false})
	if err != nil {
		t.Fatalf("OpenWithOptions full: %v", err)
	}
	want := map[string]entry.PrivacyTier{
		"e-orig-health":        entry.PrivacyOwnerHealth,
		"e-user-edit-health":   entry.PrivacyOwnerHealth,
		"e-guardrail-concrete": entry.PrivacyOwnerLife,
		"e-work-plain":         entry.PrivacyWorkOrGeneral,
	}
	for id, w := range want {
		stTier, stKind := slimSt.S.PrivacyLookup()(id)
		ftTier, ftKind := fullSt.S.PrivacyLookup()(id)
		if stTier != w || stTier != ftTier || stKind != ftKind {
			t.Errorf("%s: slim=(%q,%d) full=(%q,%d) want=%q", id, stTier, stKind, ftTier, ftKind, w)
		}
	}
}
