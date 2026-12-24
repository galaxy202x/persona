package extension

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
)

// offersFixture is a registry of n built-ins example-notes-<i>, each declaring two read mcp_tools.
func offersFixture(t testing.TB, n int) *Registry {
	t.Helper()
	r := NewRegistry(t.TempDir(), nil, nil, 1)
	for i := range n {
		addOffersBuiltin(t, r, fmt.Sprintf("example-notes-%02d", i))
	}
	return r
}

func addOffersBuiltin(t testing.TB, r *Registry, id string) {
	t.Helper()
	prefix := MCPToolPrefix(id)
	tools := []map[string]any{
		mcpTool(func(it map[string]any) { it["id"] = prefix + "find" }),
		mcpTool(func(it map[string]any) { it["id"] = prefix + "list" }),
	}
	raw, err := json.Marshal(tools)
	if err != nil {
		t.Fatal(err)
	}
	m := &Manifest{ID: id, Version: "1.0.0", Contributes: map[string]json.RawMessage{"mcp_tools": raw}}
	if err := r.AddBuiltin(m, t.TempDir(), true); err != nil {
		t.Fatal(err)
	}
}

// offeredNames lists what MCPToolOffers yields as id/tool lines, in its order.
func offeredNames(r *Registry) []string {
	var out []string
	for p, items := range r.MCPToolOffers() {
		for _, item := range items {
			out = append(out, p.Record.ID+"/"+string(item.ID))
		}
	}
	return out
}

// uncachedOffers is what offeredTools walked before the cache: a snapshot of every entry and a fresh decode of its
// tools on every listing. The cache must answer exactly this.
func uncachedOffers(r *Registry) []string {
	var out []string
	for _, p := range r.Snapshots() {
		if !p.Record.Enabled || p.Problem != "" || p.Manifest == nil || DeclaresMemorySources(p) {
			continue
		}
		for _, item := range p.Manifest.MCPTools() {
			out = append(out, p.Record.ID+"/"+string(item.ID))
		}
	}
	return out
}

func assertOffers(t *testing.T, r *Registry, why string) {
	t.Helper()
	if got, want := offeredNames(r), uncachedOffers(r); !slices.Equal(got, want) {
		t.Fatalf("%s: cached offers\n%s\nwant\n%s", why, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A listing with no registry write in between answers the same snapshots without taking a new one.
func TestMCPToolOffersHitReusesTheSnapshots(t *testing.T) {
	r := offersFixture(t, 3)
	assertOffers(t, r, "first listing")
	first := map[string]*Extension{}
	for p := range r.MCPToolOffers() {
		first[p.Record.ID] = p
	}
	r.Snapshots() // a reader does not invalidate the cache
	_ = r.Get("example-notes-00")
	for p := range r.MCPToolOffers() {
		if first[p.Record.ID] != p {
			t.Fatalf("%s: a listing without a registry write rebuilt its snapshot", p.Record.ID)
		}
	}
	if live := r.Get("example-notes-00"); first["example-notes-00"] == live {
		t.Fatal("the cached entry must be a snapshot, not the live registry entry")
	}
}

// Every kind of registry write is seen by the very next listing: register, disable, enable, a contribution switch,
// a settings save, a problem and a removal.
func TestMCPToolOffersInvalidatedByEveryWrite(t *testing.T) {
	ctx := context.Background()
	r := offersFixture(t, 2)
	assertOffers(t, r, "start")
	before := offeredNames(r)

	addOffersBuiltin(t, r, "example-notes-new")
	assertOffers(t, r, "after register")
	if !slices.Contains(offeredNames(r), "example-notes-new/examplenotesnew_find") {
		t.Fatal("a registered extension's tools were not offered")
	}

	if err := r.SetEnabled(ctx, "example-notes-00", false, "test"); err != nil {
		t.Fatal(err)
	}
	assertOffers(t, r, "after disable")
	for _, name := range offeredNames(r) {
		if strings.HasPrefix(name, "example-notes-00/") {
			t.Fatalf("disabled extension still offers %s", name)
		}
	}
	if err := r.SetEnabled(ctx, "example-notes-00", true, "test"); err != nil {
		t.Fatal(err)
	}
	assertOffers(t, r, "after enable")

	if err := r.SetContribution(ctx, "example-notes-01", "mcp_tools", "examplenotes01_list", false, "test"); err != nil {
		t.Fatal(err)
	}
	assertOffers(t, r, "after a contribution switch")
	if slices.Contains(offeredNames(r), "example-notes-01/examplenotes01_list") {
		t.Fatal("a switched-off tool is still offered")
	}

	// A settings save and a newly found problem both go through the registry lock.
	r.mu.Lock()
	r.extensions["example-notes-01"].Record.Config = json.RawMessage(`{"changed":true}`)
	r.mu.Unlock()
	var config json.RawMessage
	for p := range r.MCPToolOffers() {
		if p.Record.ID == "example-notes-01" {
			config = p.Record.Config
		}
	}
	if string(config) != `{"changed":true}` {
		t.Fatalf("a settings save did not reach the offered snapshot: %s", config)
	}
	r.mu.Lock()
	r.extensions["example-notes-new"].Problem = "package missing"
	r.mu.Unlock()
	assertOffers(t, r, "after a problem")

	r.mu.Lock()
	delete(r.extensions, "example-notes-new")
	r.mu.Unlock()
	assertOffers(t, r, "after removal")
	if err := r.SetContribution(ctx, "example-notes-01", "mcp_tools", "examplenotes01_list", true, "test"); err != nil {
		t.Fatal(err)
	}
	if got := offeredNames(r); !slices.Equal(got, before) {
		t.Fatalf("back to the starting state, got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(before, "\n"))
	}
}

// Readers and writers race freely (run with -race); a writer's own next listing always sees its write.
func TestMCPToolOffersConcurrentReadersAndWriters(t *testing.T) {
	ctx := context.Background()
	r := offersFixture(t, 6)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				for p, items := range r.MCPToolOffers() {
					if p.Manifest == nil || len(items) == 0 || len(p.Record.Manifest) == 0 {
						t.Error("an offered snapshot lost its manifest")
						return
					}
					_ = string(items[0].InputSchema)
				}
			}
		})
	}
	for i := range 40 {
		id := fmt.Sprintf("example-notes-%02d", i%6)
		on := i%2 == 1
		if err := r.SetEnabled(ctx, id, on, "test"); err != nil {
			t.Fatal(err)
		}
		offered := false
		for p := range r.MCPToolOffers() {
			offered = offered || p.Record.ID == id
		}
		if offered != on {
			t.Fatalf("round %d: %s offered=%v right after SetEnabled(%v)", i, id, offered, on)
		}
	}
	close(stop)
	wg.Wait()
}

// The shared raw manifest is safe to read concurrently with a manifest replacement: the registry swaps the bytes and
// never writes into the slice an earlier snapshot holds.
func TestSnapshotRawManifestSurvivesReplacement(t *testing.T) {
	r := offersFixture(t, 1)
	id := "example-notes-00"
	old := r.Snapshot(id)
	held := string(old.Record.Manifest)
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 200 {
			if string(old.Record.Manifest) != held {
				t.Error("a held snapshot's raw manifest changed")
				return
			}
		}
	})
	for i := range 200 {
		r.mu.Lock()
		r.extensions[id].Record.Manifest = json.RawMessage(fmt.Sprintf(`{"id":%q,"version":"1.0.%d"}`, id, i))
		r.mu.Unlock()
	}
	wg.Wait()
	if string(r.Snapshot(id).Record.Manifest) == held {
		t.Fatal("a later snapshot did not see the replaced manifest")
	}
}

// A cached listing allocates next to nothing, where the walk it replaces snapshotted and decoded every entry.
func TestMCPToolOffersCachedListingAllocations(t *testing.T) {
	r := offersFixture(t, 24)
	walk := func() {
		n := 0
		for _, items := range r.MCPToolOffers() {
			n += len(items)
		}
		if n != 48 {
			t.Fatalf("offered %d tools, want 48", n)
		}
	}
	walk()
	cached := testing.AllocsPerRun(200, walk)
	uncached := testing.AllocsPerRun(200, func() {
		n := 0
		for _, p := range r.Snapshots() {
			n += len(p.Manifest.MCPTools())
		}
		if n != 48 {
			t.Fatalf("walked %d tools, want 48", n)
		}
	})
	if cached > 2 {
		t.Fatalf("a cached listing made %.0f allocations, want at most 2", cached)
	}
	if uncached < 20*max(cached, 1) {
		t.Fatalf("the uncached walk made %.0f allocations against %.0f cached; the cache saves too little", uncached, cached)
	}
	t.Logf("allocations per listing: cached %.0f, uncached %.0f", cached, uncached)
}

func BenchmarkMCPToolOffersCached(b *testing.B) {
	r := offersFixture(b, 24)
	b.ReportAllocs()
	for b.Loop() {
		for range r.MCPToolOffers() {
		}
	}
}

func BenchmarkMCPToolOffersUncachedWalk(b *testing.B) {
	r := offersFixture(b, 24)
	b.ReportAllocs()
	for b.Loop() {
		for _, p := range r.Snapshots() {
			_ = p.Manifest.MCPTools()
		}
	}
}
