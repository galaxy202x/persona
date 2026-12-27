package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type parkedRequest struct {
	slug     string
	kind     string // "md" or "launchers"
	version  int
	release  chan struct{}
	canceled chan struct{}
	done     chan struct{}
	outcome  int // 200, 404, 502
	mu       sync.Mutex
}

func (p *parkedRequest) setOutcomeAndRelease(code int) {
	p.mu.Lock()
	p.outcome = code
	p.mu.Unlock()
	close(p.release)
}

func (p *parkedRequest) getOutcome() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.outcome
}

// TestPageCacheGenerationPropertyModel runs a bounded seeded state-machine property test over pageCache
// exercising interleaved slow in-flight reads, saves, invalidations, track revision/category/policy changes,
// deletions, archives, TTL advances, and full resets against an explicit generation reference model,
// gated by anti-vacuity counters proving every modeled transition actually fired.
func TestPageCacheGenerationPropertyModel(t *testing.T) {
	prevMD, prevL, prevAll, prevConv, prevSib, prevBG := spaceMDWait, launchersWait, allSpaceMDBudget, conversationsWait, siblingWait, bgWarmWait
	spaceMDWait = 15 * time.Millisecond
	launchersWait = 15 * time.Millisecond
	bgWarmWait = 5 * time.Second
	t.Cleanup(func() {
		spaceMDWait, launchersWait, allSpaceMDBudget, conversationsWait, siblingWait, bgWarmWait = prevMD, prevL, prevAll, prevConv, prevSib, prevBG
	})

	var (
		clockMu sync.Mutex
		now     = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	)
	prevClock := clock
	clock = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	t.Cleanup(func() { clock = prevClock })

	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advanceNow := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	// Anti-vacuity counters across all seeds.
	var (
		staleMDBlocked           int
		staleLaunchersBlocked    int
		staleCountBlocked        int
		flightCanceledEarly      int
		reconcileEvictions       int
		freshMDCommits           int
		freshLauncherCommits     int
		freshCountCommits        int
		ttlExpiries              int
		resetClears              int
		crossSpaceIsolatedChecks int
	)

	slugs := []string{"alpha", "beta", "gamma", "delta"}

	const (
		numSeeds       = 12
		stepsPerSeed   = 90
		maxParkedFls   = 8
		maxPendingCnts = 8
	)

	for seed := range uint64(numSeeds) {
		rng := rand.New(rand.NewPCG(seed+1, (seed+1)*0x9e3779b97f4a7c15))

		var (
			srvMu    sync.Mutex
			nextVer  = 1
			parked   []*parkedRequest
			waitingQ = make(chan *parkedRequest, 32)
		)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			var kind, slug string
			switch {
			case strings.HasSuffix(r.URL.Path, "/space-md"):
				kind = "md"
				slug = strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/assistant/tracks/"), "/space-md")
			case r.URL.Path == "/api/v1/assistant/tracks/launchers":
				kind = "launchers"
				slug = r.URL.Query().Get("space")
			default:
				http.NotFound(w, r)
				return
			}

			srvMu.Lock()
			ver := nextVer
			nextVer++
			pr := &parkedRequest{
				slug:     slug,
				kind:     kind,
				version:  ver,
				release:  make(chan struct{}),
				canceled: make(chan struct{}),
				done:     make(chan struct{}),
				outcome:  http.StatusOK,
			}
			srvMu.Unlock()

			waitingQ <- pr
			defer close(pr.done)

			select {
			case <-pr.release:
			case <-r.Context().Done():
				close(pr.canceled)
				return
			}

			code := pr.getOutcome()
			if code != http.StatusOK {
				w.WriteHeader(code)
				if code == http.StatusNotFound {
					_ = json.NewEncoder(w).Encode(map[string]any{"error": fmt.Sprintf("track %q is not a space", slug)})
				} else {
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "transient"})
				}
				return
			}
			if kind == "md" {
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: fmt.Sprintf("md:%s:v%d", slug, ver), Digest: fmt.Sprintf("d%d", ver)})
				return
			}
			_ = json.NewEncoder(w).Encode(TrackLaunchers{
				Default:   TrackLauncherDefault{Launcher: fmt.Sprintf("l-%s-v%d", slug, ver)},
				Launchers: []TrackLauncher{{Name: fmt.Sprintf("l-%s-v%d", slug, ver)}},
			})
		}))

		client := NewClient(srv.URL, "prop-token")
		var cache pageCache

		type modelTrack struct {
			active   bool
			archived bool
			rev      int64
			cats     []string
			dispatch string
		}
		tracks := make(map[string]*modelTrack, len(slugs))
		for _, s := range slugs {
			tracks[s] = &modelTrack{active: true, rev: 1}
		}

		// Reference model minimum acceptable version / epoch for each slug.
		mdMinEpoch := make(map[string]int, len(slugs))
		launcherMinEpoch := make(map[string]int, len(slugs))
		countMinEpoch := make(map[string]int, len(slugs))
		modelEpoch := 0

		type trackedFlight struct {
			pr         *parkedRequest
			flDone     chan struct{}
			startEpoch int
			callDone   chan struct{}
			gotVal     string
			gotErr     error
			gotL       TrackLaunchers
		}
		var activeFlights []*trackedFlight

		type pendingCount struct {
			slug       string
			token      uint64
			startEpoch int
		}
		var pendingCounts []pendingCount

		buildTracks := func() []Track {
			out := make([]Track, 0, len(slugs))
			for _, s := range slugs {
				mt := tracks[s]
				if !mt.active {
					continue
				}
				var tr Track
				tr.Slug = s
				tr.Kind = "space"
				tr.Title = s
				tr.Archived = mt.archived
				tr.Revision = mt.rev
				tr.DefaultCategories = append([]string(nil), mt.cats...)
				tr.Config.Sidebar.Group = "spaces"
				if mt.dispatch != "" {
					tr.Config.Dispatch = json.RawMessage(mt.dispatch)
				}
				out = append(out, tr)
			}
			return out
		}

		cache.reconcileTracks(buildTracks())

		assertInvariants := func(step int) {
			t.Helper()
			cur := getNow()
			cache.mu.Lock()
			if len(cache.spaceMD) > cacheMaxEntries || len(cache.counts) > cacheMaxEntries ||
				len(cache.launchers) > cacheMaxEntries || len(cache.spaceMDFlights) > cacheMaxEntries ||
				len(cache.launchersFlights) > cacheMaxEntries || len(cache.trackState) > trackStateMaxEntries {
				cache.mu.Unlock()
				t.Fatalf("seed=%d step=%d: cache map exceeded cap", seed, step)
			}
			if len(cache.mdGen.perKey) > cacheMaxEntries*2 || len(cache.countGen.perKey) > cacheMaxEntries*2 || len(cache.launchersGen.perKey) > cacheMaxEntries*2 {
				cache.mu.Unlock()
				t.Fatalf("seed=%d step=%d: genTracker map exceeded cap", seed, step)
			}
			// Cross-space isolation: every cached spaceMD and launcher entry MUST carry its own slug tag.
			liveLaunchers := 0
			for slug, entry := range cache.launchers {
				if !cur.After(entry.expires) {
					liveLaunchers++
					if !strings.HasPrefix(entry.value.Default.Launcher, "l-"+slug+"-") {
						cache.mu.Unlock()
						t.Fatalf("seed=%d step=%d: cross-space launcher bleed in slug %q: got %q", seed, step, slug, entry.value.Default.Launcher)
					}
				}
			}
			for slug, entry := range cache.spaceMD {
				if !cur.After(entry.expires) {
					if !strings.HasPrefix(entry.content, "md:"+slug+":") && !strings.HasPrefix(entry.content, "saved:"+slug+":") {
						cache.mu.Unlock()
						t.Fatalf("seed=%d step=%d: cross-space MD bleed in slug %q: got %q", seed, step, slug, entry.content)
					}
				}
			}
			cache.mu.Unlock()
			if liveLaunchers >= 2 {
				crossSpaceIsolatedChecks++
			}
		}

		drainNewParked := func() *parkedRequest {
			select {
			case pr := <-waitingQ:
				return pr
			case <-time.After(time.Second):
				return nil
			}
		}

		for step := range stepsPerSeed {
			slug := slugs[rng.IntN(len(slugs))]
			op := rng.IntN(12)

			switch op {
			case 0: // Start a parked SPACE.md flight if slug not currently cached or in flight.
				if len(activeFlights) < maxParkedFls {
					if _, hit := cache.getSpaceMD(slug, getNow()); !hit {
						cache.mu.Lock()
						_, inFlight := cache.spaceMDFlights[slug]
						cache.mu.Unlock()
						if !inFlight {
							startEp := modelEpoch
							callDone := make(chan struct{})
							tf := &trackedFlight{startEpoch: startEp, callDone: callDone}
							go func() {
								tf.gotVal, tf.gotErr = cache.fetchSpaceMDBounded(context.Background(), client, slug, spaceMDWait)
								close(callDone)
							}()
							if pr := drainNewParked(); pr != nil {
								cache.mu.Lock()
								if fl := cache.spaceMDFlights[slug]; fl != nil {
									tf.flDone = fl.done
								}
								cache.mu.Unlock()
								tf.pr = pr
								activeFlights = append(activeFlights, tf)
								parked = append(parked, pr)
							} else {
								<-callDone
							}
						}
					}
				}

			case 1: // Start a parked Launchers flight.
				if len(activeFlights) < maxParkedFls {
					if _, hit := cache.getLaunchers(slug, getNow()); !hit {
						cache.mu.Lock()
						_, inFlight := cache.launchersFlights[slug]
						cache.mu.Unlock()
						if !inFlight {
							startEp := modelEpoch
							callDone := make(chan struct{})
							tf := &trackedFlight{startEpoch: startEp, callDone: callDone}
							go func() {
								tf.gotL = cache.fetchLaunchersBounded(context.Background(), client, slug)
								close(callDone)
							}()
							if pr := drainNewParked(); pr != nil {
								cache.mu.Lock()
								if fl := cache.launchersFlights[slug]; fl != nil {
									tf.flDone = fl.done
								}
								cache.mu.Unlock()
								tf.pr = pr
								activeFlights = append(activeFlights, tf)
								parked = append(parked, pr)
							} else {
								<-callDone
							}
						}
					}
				}

			case 2, 3: // Complete a parked flight and assert fencing / commit semantics.
				if len(activeFlights) > 0 {
					idx := rng.IntN(len(activeFlights))
					tf := activeFlights[idx]
					activeFlights = append(activeFlights[:idx], activeFlights[idx+1:]...)

					code := http.StatusOK
					switch rng.IntN(6) {
					case 0:
						code = http.StatusNotFound
					case 1:
						code = http.StatusBadGateway
					}

					// Check whether the flight was already canceled early by an invalidation/save/reconcile/reset.
					wasCanceled := false
					select {
					case <-tf.pr.canceled:
						wasCanceled = true
						flightCanceledEarly++
					default:
						tf.pr.setOutcomeAndRelease(code)
					}
					<-tf.pr.done
					if tf.flDone != nil {
						<-tf.flDone
					}
					<-tf.callDone

					if tf.pr.kind == "md" {
						stale := tf.startEpoch < mdMinEpoch[tf.pr.slug]
						val, hit := cache.getSpaceMD(tf.pr.slug, getNow())
						wantVal := fmt.Sprintf("md:%s:v%d", tf.pr.slug, tf.pr.version)
						if stale {
							staleMDBlocked++
							if hit && val == wantVal {
								t.Fatalf("seed=%d step=%d: stale MD flight %q committed after newer epoch (start=%d min=%d)", seed, step, wantVal, tf.startEpoch, mdMinEpoch[tf.pr.slug])
							}
							if tf.gotErr == nil && tf.gotVal == wantVal {
								t.Fatalf("seed=%d step=%d: foreground waiter received stale MD %q after newer epoch", seed, step, wantVal)
							}
						} else if code == http.StatusOK && !wasCanceled {
							if hit && val == wantVal {
								freshMDCommits++
							}
						} else if code == http.StatusNotFound && !wasCanceled {
							modelEpoch++
							mdMinEpoch[tf.pr.slug] = modelEpoch
							launcherMinEpoch[tf.pr.slug] = modelEpoch
							countMinEpoch[tf.pr.slug] = modelEpoch
						}
					} else {
						stale := tf.startEpoch < launcherMinEpoch[tf.pr.slug]
						val, hit := cache.getLaunchers(tf.pr.slug, getNow())
						wantL := fmt.Sprintf("l-%s-v%d", tf.pr.slug, tf.pr.version)
						if stale {
							staleLaunchersBlocked++
							if hit && val.Default.Launcher == wantL {
								t.Fatalf("seed=%d step=%d: stale launchers flight %q committed after newer epoch", seed, step, wantL)
							}
							if tf.gotL.Default.Launcher == wantL {
								t.Fatalf("seed=%d step=%d: foreground waiter received stale launcher %q after newer epoch", seed, step, wantL)
							}
						} else if code == http.StatusOK && !wasCanceled {
							if hit && val.Default.Launcher == wantL {
								freshLauncherCommits++
							}
						} else if code == http.StatusNotFound && !wasCanceled {
							modelEpoch++
							mdMinEpoch[tf.pr.slug] = modelEpoch
							launcherMinEpoch[tf.pr.slug] = modelEpoch
							countMinEpoch[tf.pr.slug] = modelEpoch
						}
					}
				}

			case 4: // Save SPACE.md (must fence any older MD flight and become immediately visible).
				modelEpoch++
				mdMinEpoch[slug] = modelEpoch
				saved := fmt.Sprintf("saved:%s:e%d", slug, modelEpoch)
				cache.setSpaceMD(slug, saved, getNow())
				got, ok := cache.getSpaceMD(slug, getNow())
				if !ok || got != saved {
					t.Fatalf("seed=%d step=%d: setSpaceMD not immediately readable: got %q ok=%v", seed, step, got, ok)
				}

			case 5: // Begin a count read.
				if len(pendingCounts) < maxPendingCnts {
					tok := cache.beginCountRead(slug)
					pendingCounts = append(pendingCounts, pendingCount{slug: slug, token: tok, startEpoch: modelEpoch})
				}

			case 6: // Attempt to commit a pending count read.
				if len(pendingCounts) > 0 {
					idx := rng.IntN(len(pendingCounts))
					pc := pendingCounts[idx]
					pendingCounts = append(pendingCounts[:idx], pendingCounts[idx+1:]...)
					stale := pc.startEpoch < countMinEpoch[pc.slug]
					committed := cache.setCountIfGen(pc.slug, pc.startEpoch+1, getNow(), pc.token)
					if stale {
						if committed {
							t.Fatalf("seed=%d step=%d: stale count read for %q committed (start=%d min=%d)", seed, step, pc.slug, pc.startEpoch, countMinEpoch[pc.slug])
						}
						staleCountBlocked++
					} else if committed {
						freshCountCommits++
					}
				}

			case 7: // Invalidate count or spaceMD or whole space.
				modelEpoch++
				switch rng.IntN(3) {
				case 0:
					countMinEpoch[slug] = modelEpoch
					cache.invalidateCount(slug)
				case 1:
					mdMinEpoch[slug] = modelEpoch
					cache.invalidateSpaceMD(slug)
				default:
					mdMinEpoch[slug] = modelEpoch
					launcherMinEpoch[slug] = modelEpoch
					countMinEpoch[slug] = modelEpoch
					cache.invalidateSpace(slug)
				}

			case 8, 9: // Mutate track state (revision / categories / dispatch / archive / delete / recreate) and reconcile.
				mt := tracks[slug]
				hadCached := false
				if _, ok := cache.getSpaceMD(slug, getNow()); ok {
					hadCached = true
				}
				if _, ok := cache.getCount(slug, getNow()); ok {
					hadCached = true
				}
				if _, ok := cache.getLaunchers(slug, getNow()); ok {
					hadCached = true
				}

				evicted := false
				switch rng.IntN(5) {
				case 0: // Bump revision
					if mt.active && !mt.archived {
						mt.rev++
						evicted = true
					}
				case 1: // Toggle sensitive category
					if mt.active && !mt.archived {
						if len(mt.cats) == 0 {
							mt.cats = []string{"finance"}
						} else {
							mt.cats = nil
						}
						evicted = true
					}
				case 2: // Change dispatch external_adapters policy without bumping revision (kind tightening)
					if mt.active && !mt.archived {
						if mt.dispatch == "" {
							mt.dispatch = `{"external_adapters":"deny"}`
						} else {
							mt.dispatch = ""
						}
						evicted = true
					}
				case 3: // Archive / unarchive
					if mt.active {
						mt.archived = !mt.archived
						if mt.archived {
							evicted = true
						}
					}
				case 4: // Delete / recreate
					mt.active = !mt.active
					mt.archived = false
					if !mt.active {
						evicted = true
					} else {
						mt.rev++
					}
				}

				if evicted {
					modelEpoch++
					mdMinEpoch[slug] = modelEpoch
					launcherMinEpoch[slug] = modelEpoch
					countMinEpoch[slug] = modelEpoch
				}
				curTracks := buildTracks()
				cache.reconcileTracks(curTracks)
				for _, tr := range curTracks {
					cache.trackTrack(tr)
				}
				if evicted {
					if _, ok := cache.getSpaceMD(slug, getNow()); ok {
						t.Fatalf("seed=%d step=%d: reconcileTracks left stale spaceMD for %q", seed, step, slug)
					}
					if _, ok := cache.getCount(slug, getNow()); ok {
						t.Fatalf("seed=%d step=%d: reconcileTracks left stale count for %q", seed, step, slug)
					}
					if _, ok := cache.getLaunchers(slug, getNow()); ok {
						t.Fatalf("seed=%d step=%d: reconcileTracks left stale launchers for %q", seed, step, slug)
					}
					if hadCached {
						reconcileEvictions++
					}
				}

			case 10: // Advance clock past TTLs and verify expiry.
				hadAny := false
				for _, s := range slugs {
					if _, ok := cache.getSpaceMD(s, getNow()); ok {
						hadAny = true
					}
					if _, ok := cache.getCount(s, getNow()); ok {
						hadAny = true
					}
				}
				advanceNow(launchersCacheTTL + time.Second)
				if hadAny {
					for _, s := range slugs {
						if _, ok := cache.getSpaceMD(s, getNow()); ok {
							t.Fatalf("seed=%d step=%d: spaceMD for %q did not expire after TTL", seed, step, s)
						}
						if _, ok := cache.getCount(s, getNow()); ok {
							t.Fatalf("seed=%d step=%d: count for %q did not expire after TTL", seed, step, s)
						}
						if _, ok := cache.getLaunchers(s, getNow()); ok {
							t.Fatalf("seed=%d step=%d: launchers for %q did not expire after TTL", seed, step, s)
						}
					}
					ttlExpiries++
				}

			case 11: // Global reset (e.g. Init re-initialization).
				hadState := len(activeFlights) > 0
				for _, s := range slugs {
					if _, ok := cache.getSpaceMD(s, getNow()); ok {
						hadState = true
					}
					if _, ok := cache.getCount(s, getNow()); ok {
						hadState = true
					}
					if _, ok := cache.getLaunchers(s, getNow()); ok {
						hadState = true
					}
				}
				modelEpoch++
				for _, s := range slugs {
					mdMinEpoch[s] = modelEpoch
					launcherMinEpoch[s] = modelEpoch
					countMinEpoch[s] = modelEpoch
				}
				cache.reset()
				if hadState {
					resetClears++
				}
				for _, s := range slugs {
					if _, ok := cache.getSpaceMD(s, getNow()); ok {
						t.Fatalf("seed=%d step=%d: reset left spaceMD for %q", seed, step, s)
					}
					if _, ok := cache.getCount(s, getNow()); ok {
						t.Fatalf("seed=%d step=%d: reset left count for %q", seed, step, s)
					}
					if _, ok := cache.getLaunchers(s, getNow()); ok {
						t.Fatalf("seed=%d step=%d: reset left launchers for %q", seed, step, s)
					}
				}
				cache.reconcileTracks(buildTracks())
			}

			assertInvariants(step)
		}

		// Cleanly release/cancel any remaining parked flights before closing server.
		cache.reset()
		for _, tf := range activeFlights {
			select {
			case <-tf.pr.canceled:
			default:
				select {
				case <-tf.pr.release:
				default:
					tf.pr.setOutcomeAndRelease(http.StatusOK)
				}
			}
			<-tf.pr.done
			if tf.flDone != nil {
				<-tf.flDone
			}
			<-tf.callDone
		}
		srv.Close()
	}

	// Anti-vacuity gates: every modeled fence, eviction, expiry, cancellation, and isolation path must fire.
	gates := []struct {
		name  string
		count int
	}{
		{"staleMDBlocked", staleMDBlocked},
		{"staleLaunchersBlocked", staleLaunchersBlocked},
		{"staleCountBlocked", staleCountBlocked},
		{"flightCanceledEarly", flightCanceledEarly},
		{"reconcileEvictions", reconcileEvictions},
		{"freshMDCommits", freshMDCommits},
		{"freshLauncherCommits", freshLauncherCommits},
		{"freshCountCommits", freshCountCommits},
		{"ttlExpiries", ttlExpiries},
		{"resetClears", resetClears},
		{"crossSpaceIsolatedChecks", crossSpaceIsolatedChecks},
	}
	for _, g := range gates {
		if g.count == 0 {
			t.Errorf("anti-vacuity gate %s fired 0 times (property test did not exercise this transition)", g.name)
		}
	}
}

func TestPageCacheCapacityAndGenFoldInvariant(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var cache pageCache

	// 1. Capture a count read token on slug-0, then trigger genTracker fold (> cacheMaxEntries*2 unique bumps).
	tok0 := cache.beginCountRead("slug-0")
	for i := 1; i <= cacheMaxEntries*3; i++ {
		cache.invalidateCount(fmt.Sprintf("slug-%d", i))
	}
	if cache.setCountIfGen("slug-0", 99, now, tok0) {
		t.Fatal("genTracker fold lost conservative fencing for earlier token")
	}

	// 2. Populate > trackStateMaxEntries active spaces and verify space #270 tracked via trackTrack
	// still gets evicted when its revision changes while all maps remain strictly bounded.
	const totalSpaces = trackStateMaxEntries + 20
	tracks := make([]Track, totalSpaces)
	for i := range totalSpaces {
		tracks[i] = Track{
			Slug:     fmt.Sprintf("space-%d", i),
			Kind:     "space",
			Title:    fmt.Sprintf("Space %d", i),
			Revision: 1,
		}
		tracks[i].Config.Sidebar.Group = "spaces"
	}
	cache.reconcileTracks(tracks)

	targetIdx := totalSpaces - 1
	targetSlug := tracks[targetIdx].Slug
	cache.trackTrack(tracks[targetIdx])
	cache.setSpaceMD(targetSlug, "rev1-secret", now)
	cache.setCount(targetSlug, 7, now)

	if got, ok := cache.getSpaceMD(targetSlug, now); !ok || got != "rev1-secret" {
		t.Fatalf("expected cached MD for %q, got %q ok=%v", targetSlug, got, ok)
	}

	// Bump revision on space beyond trackStateMaxEntries and reconcile.
	tracks[targetIdx].Revision = 2
	cache.reconcileTracks(tracks)

	if _, ok := cache.getSpaceMD(targetSlug, now); ok {
		t.Fatalf("reconcileTracks failed to evict %q after revision bump beyond trackStateMaxEntries", targetSlug)
	}
	if _, ok := cache.getCount(targetSlug, now); ok {
		t.Fatalf("reconcileTracks failed to evict count for %q after revision bump", targetSlug)
	}

	// Fill all cache maps past cacheMaxEntries and verify hard caps hold.
	for i := range cacheMaxEntries * 2 {
		s := fmt.Sprintf("fill-%d", i)
		cache.setSpaceMD(s, "body", now)
		cache.setCount(s, i, now)
		cache.mu.Lock()
		cache.setLaunchersLocked(s, TrackLaunchers{Default: TrackLauncherDefault{Launcher: "claude"}}, now)
		cache.mu.Unlock()
	}

	cache.mu.Lock()
	defer cache.mu.Unlock()
	if len(cache.spaceMD) > cacheMaxEntries {
		t.Fatalf("spaceMD len=%d > cap=%d", len(cache.spaceMD), cacheMaxEntries)
	}
	if len(cache.counts) > cacheMaxEntries {
		t.Fatalf("counts len=%d > cap=%d", len(cache.counts), cacheMaxEntries)
	}
	if len(cache.launchers) > cacheMaxEntries {
		t.Fatalf("launchers len=%d > cap=%d", len(cache.launchers), cacheMaxEntries)
	}
	if len(cache.trackState) > trackStateMaxEntries {
		t.Fatalf("trackState len=%d > cap=%d", len(cache.trackState), trackStateMaxEntries)
	}
	if len(cache.countGen.perKey) > cacheMaxEntries*2 {
		t.Fatalf("countGen.perKey len=%d > cap=%d", len(cache.countGen.perKey), cacheMaxEntries*2)
	}
}
