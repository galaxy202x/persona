package settings_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"pgregory.net/rapid"
)

type countingStore struct {
	*platformtest.MemStore
	reads   atomic.Int64
	entered chan struct{}
	once    sync.Once
	gate    chan struct{}
}

func (s *countingStore) Setting(ctx context.Context, key string, dst any) (bool, error) {
	if key == settings.ProfileKey {
		s.reads.Add(1)
		if s.entered != nil {
			s.once.Do(func() { close(s.entered) })
		}
		if s.gate != nil {
			select {
			case <-s.gate:
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
	}
	return s.MemStore.Setting(ctx, key, dst)
}

func TestProfileCacheCoalescesConcurrentLoads(t *testing.T) {
	mem := new(platformtest.MemStore)
	if err := mem.PutSetting(t.Context(), settings.ProfileKey, "shared"); err != nil {
		t.Fatal(err)
	}
	st := &countingStore{MemStore: mem, entered: make(chan struct{}), gate: make(chan struct{})}
	cache := new(settings.ProfileCache[string])
	identity := func(v string, _ *int) string { return v }

	const n = 16
	var wg sync.WaitGroup
	results := make([]string, n)
	launch := func(idx int) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, ok := cache.Load(t.Context(), func() platform.Store { return st }, identity, t.Logf)
			if !ok || got == nil {
				t.Errorf("caller %d got no profile", idx)
				return
			}
			results[idx] = *got
		}()
	}
	launch(0)
	<-st.entered
	for i := 1; i < n; i++ {
		launch(i)
	}
	close(st.gate)
	wg.Wait()
	for i, got := range results {
		if got != "shared" {
			t.Fatalf("caller %d got %q, want shared", i, got)
		}
	}
	if got := st.reads.Load(); got != 1 {
		t.Fatalf("concurrent loads issued %d store reads, want 1", got)
	}
}

func TestReviewReloadReadsPastAFreshProfile(t *testing.T) {
	cache := new(settings.ProfileCache[string])
	old := "before"
	cache.Replace(&old, time.Now())
	mem := new(platformtest.MemStore)
	if err := mem.PutSetting(t.Context(), settings.ProfileKey, "after"); err != nil {
		t.Fatal(err)
	}
	identity := func(v string, _ *int) string { return v }
	got, ok := cache.Reload(t.Context(), func() platform.Store { return mem }, identity, t.Logf)
	if !ok || got == nil || *got != "after" {
		t.Fatal("review used an earlier profile")
	}
	retained, ok := cache.Reload(t.Context(), func() platform.Store { return nil }, identity, t.Logf)
	if !ok || retained != got {
		t.Fatal("storeless reload lost the authoritative profile")
	}
}

func TestProfileSourceRefreshKeepsThePairAndSeesPhoneEdits(t *testing.T) {
	st := &platformtest.MemStore{}
	const paris = "Europe/Paris"
	st.SetRaw(settings.ProfileKey, []byte(`"Europe/Paris"`))
	cache := new(settings.ProfileCache[string])
	_, _, _, publish := cache.PairedRead(false)
	first := paris
	if _, ok := publish(&first); !ok {
		t.Fatal("could not seed the joint read")
	}
	read := func() settings.SourceChanges {
		return cache.RefreshSources(t.Context(), settings.DomainInputs{}, settings.DomainInputs{},
			func() platform.Store { return st }, func(zone string, _ *int) string { return zone }, t.Logf,
			func(zone string) settings.SavedDefaults { return settings.SavedDefaults{}.WithMain("", "", zone) })
	}
	if c := read(); c.View() || c.Profile() || c.Context() {
		t.Fatal("unchanged row invalidated a consumer")
	}
	if pair, fresh, _, _ := cache.PairedRead(false); pair != &first || !fresh {
		t.Fatal("a source check broke the joint read")
	}
	st.SetRaw(settings.ProfileKey, []byte(`"Asia/Tokyo"`))
	if c := read(); !c.Profile() || !c.Context() || !c.View() || c.Inventory() || c.Language() || c.Extensions() || len(c.Launchers()) != 0 {
		t.Fatalf("phone edit reached the wrong consumers: %+v", c)
	}
	st.FailSettings(context.DeadlineExceeded)
	if c := read(); c.View() || c.Profile() || c.Context() {
		t.Fatal("a read failure looked like an empty saved zone")
	}
}

func TestSnapshotProfileResolution(t *testing.T) {
	st := &countingStore{MemStore: new(platformtest.MemStore)}
	var b settings.ProfileCache[string]
	identity := func(v string, _ *int) string { return v }
	preload := func() settings.ProfileSnapshotLoad[string] {
		return b.Preload(t.Context(), func() platform.Store { return st }, identity, t.Logf)
	}
	check := func(pre settings.ProfileSnapshotLoad[string], want string, ok bool) {
		t.Helper()
		before := st.reads.Load()
		saved, valid, last, has := b.ResolveForSnapshot(pre)
		if valid != ok || (saved != nil) != ok || ok && saved != last ||
			has != (want != "") || (last != nil) != has || has && *last != want || st.reads.Load() != before {
			t.Fatalf("want %q valid=%v, got saved=%v valid=%v last=%v has=%v reads=%d", want, ok, saved, valid, last, has, st.reads.Load()-before)
		}
	}
	st.FailSettings(context.DeadlineExceeded)
	cold := preload()
	check(cold, "", false)
	st.FailSettings(nil)
	st.SetRaw(settings.ProfileKey, []byte(`"first"`))
	pre := preload()
	// A failed cold preload must honor a newer confirmed read in the same generation.
	check(cold, "first", true)
	b.Expire() // Waiting for the build lock outlived the read's lease.
	check(pre, "first", true)
	check(cold, "first", true)
	st.SetRaw(settings.ProfileKey, []byte(`"first-refreshed"`))
	preload() // Same generation, fresher read landed after expiry: older pre must not roll it back.
	check(pre, "first-refreshed", true)
	st.FailSettings(context.DeadlineExceeded)
	b.Expire()
	failed := preload()
	// Expiry alone without a newer confirmed read keeps a failed preload partial.
	b.Expire()
	check(failed, "first-refreshed", false)
	// A newer concurrent paired read in the same generation confirms the cache even if expired before resolve.
	_, _, _, publishPaired := b.PairedRead(true)
	if p, ok := publishPaired(new("first-paired")); !ok || p == nil || *p != "first-paired" {
		t.Fatalf("PairedRead publish failed: p=%v ok=%v", p, ok)
	}
	b.Expire()
	check(failed, "first-paired", true)
	b.Replace(new("second"), time.Now())
	check(pre, "second", true)
	check(failed, "second", true)
	b.InstallGroup(new("third"), nil, nil, nil, identity)
	check(pre, "third", true)
	b.Invalidate(nil)
	check(pre, "third", false)
	st.FailSettings(nil)
	st.SetRaw(settings.ProfileKey, []byte(`"fourth"`))
	preload()
	b.Expire() // Expiry after post-invalidation confirmed read does not unconfirm the new generation.
	check(pre, "fourth", true)
	b.Invalidate(new(int64(4)))
	check(pre, "fourth", false)
}

func TestSnapshotProfileInterleavings(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		st := &countingStore{MemStore: new(platformtest.MemStore)}
		var b settings.ProfileCache[int]
		identity := func(v int, _ *int) int { return v }
		type recordedLoad struct {
			load          settings.ProfileSnapshotLoad[int]
			gen           uint64
			confirmedAtOp uint64
			succeeded     bool
		}
		var loads []recordedLoad
		var revision int
		var curGen, curConfirmed, curConfirmedGen uint64
		var hasCached bool
		var cachedVal int
		for step := range rapid.IntRange(1, 80).Draw(t, "steps") {
			op := rapid.SampledFrom([]string{"read", "paired_read", "fail", "replace", "group", "invalidate", "expire", "resolve"}).Draw(t, "op")
			switch op {
			case "read", "fail":
				beforeConfirmed := curConfirmed
				readsBefore := st.reads.Load()
				if op == "fail" {
					b.Expire()
					st.FailSettings(context.DeadlineExceeded)
				}
				load := b.Preload(context.Background(), func() platform.Store { return st }, identity, t.Logf)
				st.FailSettings(nil)
				succeeded := op == "read"
				if succeeded && st.reads.Load() > readsBefore {
					curConfirmed++
					curConfirmedGen = curGen
					hasCached, cachedVal = true, revision
				}
				loads = append(loads, recordedLoad{load: load, gen: curGen, confirmedAtOp: beforeConfirmed, succeeded: succeeded})
			case "paired_read":
				_, _, _, publish := b.PairedRead(true)
				if _, ok := publish(new(revision)); ok {
					curConfirmed++
					curConfirmedGen = curGen
					hasCached, cachedVal = true, revision
				}
			case "replace", "group":
				revision++
				if err := st.PutSetting(context.Background(), settings.ProfileKey, revision); err != nil {
					t.Fatal(err)
				}
				if op == "group" {
					b.InstallGroup(new(revision), nil, nil, nil, identity)
				} else {
					b.Replace(new(revision), time.Now())
				}
				curGen++
				curConfirmed++
				curConfirmedGen = curGen
				hasCached, cachedVal = true, revision
			case "invalidate":
				b.Invalidate(nil)
				curGen++
			case "expire":
				b.Expire()
			case "resolve":
				if len(loads) == 0 {
					continue
				}
				entry := rapid.SampledFrom(loads).Draw(t, "publisher")
				before := st.reads.Load()
				saved, ok, last, has := b.ResolveForSnapshot(entry.load)
				if st.reads.Load() != before || ok != (saved != nil) || has != (last != nil) ||
					ok && saved != last || hasCached && (!has || *last != cachedVal) {
					t.Fatalf("step %d lost confirmed value %d (has=%v last=%v) or read store", step, cachedVal, has, last)
				}
				wantOK := false
				if entry.gen != curGen {
					wantOK = hasCached && curConfirmed > 0 && curConfirmedGen == curGen
				} else if entry.succeeded {
					wantOK = true
				} else {
					wantOK = hasCached && curConfirmed > entry.confirmedAtOp
				}
				if ok != wantOK {
					t.Fatalf("step %d savedOK=%v want=%v (entryGen=%d curGen=%d succeeded=%v entryConf=%d curConf=%d curConfGen=%d hasCached=%v)",
						step, ok, wantOK, entry.gen, curGen, entry.succeeded, entry.confirmedAtOp, curConfirmed, curConfirmedGen, hasCached)
				}
			}
		}
	})
}
