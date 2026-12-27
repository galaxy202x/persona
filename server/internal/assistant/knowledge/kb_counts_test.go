package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/heavydisk"
)

// A slow first count scan must not block stats requests, must coalesce concurrent requests into one scan, and must
// leave the response explicitly pending until a real count snapshot exists.
func TestKBStatsCountsPendingSingleflightAndLatency(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	// Keep the unrelated disk walk out of this test's heavy-disk lock.
	s.kbDisk.mu.Lock()
	s.kbDisk.dir = e.Store.Dir
	s.kbDisk.at = time.Now()
	s.kbDisk.mu.Unlock()

	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	var calls atomic.Int32
	s.kbCounts.measureFn = func(ctx context.Context, _ *kb.Engine, _ func(context.Context) error) (map[string]int, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			return map[string]int{}, nil // a real empty archive: ready zero, distinct from pending zero
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	first, err := s.kbStats(context.Background(), e, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if first.CountsReady || !first.CountsPending || first.Entries.Total != 0 {
		t.Fatalf("cold counts = ready %v pending %v total %d", first.CountsReady, first.CountsPending, first.Entries.Total)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("background count scan did not start")
	}

	const readers = 12
	var wg sync.WaitGroup
	errs := make(chan error, readers)
	maxLatency := make(chan time.Duration, readers)
	barrier := make(chan struct{})
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-barrier
			at := time.Now()
			out, err := s.kbStats(context.Background(), e, time.Now())
			maxLatency <- time.Since(at)
			if err != nil {
				errs <- err
				return
			}
			if out.CountsReady || !out.CountsPending {
				errs <- fmt.Errorf("in-flight response ready=%v pending=%v", out.CountsReady, out.CountsPending)
			}
		}()
	}
	close(barrier)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stats requests blocked behind the in-flight count scan")
	}
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent stats: %v", err)
		}
	}
	close(maxLatency)
	var slowest time.Duration
	for d := range maxLatency {
		if d > slowest {
			slowest = d
		}
	}
	if slowest > 20*time.Millisecond {
		t.Fatalf("slowest O(1) stats request took %v, want <= 20ms", slowest)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("concurrent count scans = %d, want 1", got)
	}

	unblock()
	waitKBCountsRefresh(t, s)
	ready, err := s.kbStats(context.Background(), e, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !ready.CountsReady || ready.CountsPending {
		t.Fatalf("completed counts = ready %v pending %v", ready.CountsReady, ready.CountsPending)
	}
	if ready.Entries.Total != 0 {
		t.Fatalf("a genuine empty archive counted %d, want 0", ready.Entries.Total)
	}
}

// Steady-state polls past kbStatsCountsEvery skip full entry scans when no count-affecting mutation occurred,
// while writes, status changes, deletions, and external directory changes trigger an accurate recount.
func TestKBCountsRefreshSkipsSteadyStateAndUpdatesOnMutation(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	// Keep the unrelated disk walk out of this test's heavy-disk lock.
	s.kbDisk.mu.Lock()
	s.kbDisk.dir = e.Store.Dir
	s.kbDisk.at = time.Now().Add(24 * time.Hour)
	s.kbDisk.mu.Unlock()

	if err := e.Store.PutProject(&kb.Project{Slug: "alpha", Name: "Alpha"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutChat(&kb.Chat{ID: "src-c1", Source: "src", SourceID: "c1", Kind: "group", Name: "Team"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutPerson(&kb.Person{ID: "src-u1", Source: "src", Name: "Alex"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutItem(&kb.Item{Kind: kb.KindDoc, Source: "src", ID: "d1", Title: "Plan"}); err != nil {
		t.Fatal(err)
	}

	var clock atomic.Int64
	setNow := func(when time.Time) time.Time {
		clock.Store(when.UnixNano())
		return when
	}
	base := setNow(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	s.kbCounts.nowFn = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	s.kbCounts.maxYield = time.Millisecond

	var scans atomic.Int32
	s.kbCounts.measureFn = func(ctx context.Context, eng *kb.Engine, yield func(context.Context) error) (map[string]int, error) {
		scans.Add(1)
		return eng.EntryCountsWithYield(ctx, yield)
	}

	// Cold start runs exactly one initial scan.
	if _, err := s.kbStats(context.Background(), e, base); err != nil {
		t.Fatal(err)
	}
	waitKBCountsRefresh(t, s)
	st, err := s.kbStats(context.Background(), e, base.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if !st.CountsReady || st.Entries.Total != 4 || st.Entries.Projects != 1 || st.Entries.Chats != 1 || st.Entries.People != 1 || st.Entries.Docs != 1 {
		t.Fatalf("initial counts = %+v (ready=%v), want total=4", st.Entries, st.CountsReady)
	}
	if got := scans.Load(); got != 1 {
		t.Fatalf("initial scans = %d, want 1", got)
	}

	// Repeated steady-state ticks past kbStatsCountsEvery (but under kbStatsCountsMaxAge) must skip full rescans.
	for _, offset := range []time.Duration{2 * time.Minute, 5 * time.Minute, 15 * time.Minute, 25 * time.Minute} {
		at := setNow(base.Add(offset))
		if done := s.maybeRefreshKBCounts(context.Background(), e, at); done != nil {
			t.Fatalf("steady state at +%v unexpectedly scheduled count refresh", offset)
		}
		out, err := s.kbStats(context.Background(), e, at)
		if err != nil {
			t.Fatal(err)
		}
		if !out.CountsReady || out.Entries.Total != 4 {
			t.Fatalf("steady state at +%v counts = %+v", offset, out.Entries)
		}
	}
	if got := scans.Load(); got != 1 {
		t.Fatalf("steady-state rescans occurred: scans = %d, want 1", got)
	}

	// Non-count-affecting updates (existing chat metadata, project note/summary) must not trigger a rescan.
	if err := e.Store.PutChat(&kb.Chat{ID: "src-c1", Source: "src", SourceID: "c1", Kind: "group", Name: "Team Updated"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutSummary(kb.KindProject, "alpha", "# Alpha\n\nUpdated summary.\n"); err != nil {
		t.Fatal(err)
	}
	atNoop := setNow(base.Add(27 * time.Minute))
	if done := s.maybeRefreshKBCounts(context.Background(), e, atNoop); done != nil {
		t.Fatal("non-count-affecting updates unexpectedly scheduled count refresh")
	}
	if got := scans.Load(); got != 1 {
		t.Fatalf("non-count-affecting updates triggered rescan: scans = %d, want 1", got)
	}

	// External in-place edit to a nested meta.json does not change top-level projects/ mtime on POSIX,
	// so the bounded kbStatsCountsMaxAge fallback must catch it once the max age elapses.
	alphaMetaPath := e.Store.Path(kb.KindProject, "alpha", "meta.json")
	rawMeta, err := os.ReadFile(alphaMetaPath)
	if err != nil {
		t.Fatal(err)
	}
	var metaDoc map[string]any
	if err := json.Unmarshal(rawMeta, &metaDoc); err != nil {
		t.Fatal(err)
	}
	metaDoc["status"] = "merged"
	mergedMeta, err := json.MarshalIndent(metaDoc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(alphaMetaPath, mergedMeta, 0o600); err != nil {
		t.Fatal(err)
	}
	atMaxAge := setNow(base.Add(kbStatsCountsMaxAge + time.Minute))
	if _, err := s.kbStats(context.Background(), e, atMaxAge); err != nil {
		t.Fatal(err)
	}
	waitKBCountsRefresh(t, s)
	st, err = s.kbStats(context.Background(), e, atMaxAge.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if st.Entries.Projects != 0 || st.Entries.Total != 3 {
		t.Fatalf("after max-age fallback on nested meta edit counts = %+v, want projects=0 total=3", st.Entries)
	}
	if got := scans.Load(); got != 2 {
		t.Fatalf("scans after max-age fallback = %d, want 2", got)
	}

	// Adding a new project triggers an accurate refresh.
	if err := e.Store.PutProject(&kb.Project{Slug: "beta", Name: "Beta"}); err != nil {
		t.Fatal(err)
	}
	atAdd := setNow(atMaxAge.Add(2 * time.Minute))
	if _, err := s.kbStats(context.Background(), e, atAdd); err != nil {
		t.Fatal(err)
	}
	waitKBCountsRefresh(t, s)
	st, err = s.kbStats(context.Background(), e, atAdd.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if st.Entries.Projects != 1 || st.Entries.Total != 4 {
		t.Fatalf("after PutProject counts = %+v, want projects=1 total=4", st.Entries)
	}
	if got := scans.Load(); got != 3 {
		t.Fatalf("scans after PutProject = %d, want 3", got)
	}

	// Merging a project (status flip) refreshes and decreases live project count.
	if err := e.Store.PutProject(&kb.Project{Slug: "beta", Name: "Beta", Status: "merged"}); err != nil {
		t.Fatal(err)
	}
	atMerge := setNow(atMaxAge.Add(3 * time.Minute))
	if _, err := s.kbStats(context.Background(), e, atMerge); err != nil {
		t.Fatal(err)
	}
	waitKBCountsRefresh(t, s)
	st, err = s.kbStats(context.Background(), e, atMerge.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if st.Entries.Projects != 0 || st.Entries.Total != 3 {
		t.Fatalf("after project merge counts = %+v, want projects=0 total=3", st.Entries)
	}
	if got := scans.Load(); got != 4 {
		t.Fatalf("scans after merge = %d, want 4", got)
	}

	// Forgetting a source removes its chat, person, and doc and refreshes accurately.
	if _, err := e.ForgetSource("src"); err != nil {
		t.Fatal(err)
	}
	atForget := setNow(atMaxAge.Add(4 * time.Minute))
	if _, err := s.kbStats(context.Background(), e, atForget); err != nil {
		t.Fatal(err)
	}
	waitKBCountsRefresh(t, s)
	st, err = s.kbStats(context.Background(), e, atForget.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if st.Entries.Chats != 0 || st.Entries.People != 0 || st.Entries.Docs != 0 || st.Entries.Projects != 0 || st.Entries.Total != 0 {
		t.Fatalf("after ForgetSource counts = %+v, want all zero", st.Entries)
	}
	if got := scans.Load(); got != 5 {
		t.Fatalf("scans after ForgetSource = %d, want 5", got)
	}

	// External direct-child addition behind Store's back is detected at the next periodic 8-dir stat check.
	extDoc := filepath.Join(e.Store.Dir, kb.KindDoc, "ext-doc.json")
	if err := os.WriteFile(extDoc, []byte(`{"kind":"docs","id":"ext-doc","title":"External Doc"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	futureMtime := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(filepath.Join(e.Store.Dir, kb.KindDoc), futureMtime, futureMtime); err != nil {
		t.Fatal(err)
	}
	atExt := setNow(atMaxAge.Add(6 * time.Minute))
	if _, err := s.kbStats(context.Background(), e, atExt); err != nil {
		t.Fatal(err)
	}
	waitKBCountsRefresh(t, s)
	st, err = s.kbStats(context.Background(), e, atExt.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if st.Entries.Docs != 1 || st.Entries.Total != 1 {
		t.Fatalf("after external doc write counts = %+v, want docs=1 total=1", st.Entries)
	}
	if got := scans.Load(); got != 6 {
		t.Fatalf("scans after external write = %d, want 6", got)
	}
}

// Busy and failed count scans must preserve the previous snapshot without advancing version or checkedAt,
// respect their retry cooldowns, and converge once the retry succeeds.
func TestKBCountsRefreshBusyAndErrorDoNotAdvanceVersionOrCheckedAt(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	s.kbDisk.mu.Lock()
	s.kbDisk.dir = e.Store.Dir
	s.kbDisk.at = time.Now().Add(24 * time.Hour)
	s.kbDisk.mu.Unlock()

	if err := e.Store.PutProject(&kb.Project{Slug: "p1", Name: "P1"}); err != nil {
		t.Fatal(err)
	}

	var clock atomic.Int64
	setNow := func(when time.Time) time.Time {
		clock.Store(when.UnixNano())
		return when
	}
	base := setNow(time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC))
	s.kbCounts.nowFn = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	s.kbCounts.maxYield = time.Millisecond

	var mode atomic.Int32 // 0 = normal, 1 = ErrBusy, 2 = synthetic error
	var scans atomic.Int32
	s.kbCounts.measureFn = func(ctx context.Context, eng *kb.Engine, yield func(context.Context) error) (map[string]int, error) {
		scans.Add(1)
		switch mode.Load() {
		case 1:
			return nil, heavydisk.ErrBusy
		case 2:
			return nil, errors.New("synthetic count failure")
		default:
			return eng.EntryCountsWithYield(ctx, yield)
		}
	}

	// Establish initial snapshot.
	if _, err := s.kbStats(context.Background(), e, base); err != nil {
		t.Fatal(err)
	}
	waitKBCountsRefresh(t, s)
	s.kbCounts.mu.Lock()
	v0, checked0 := s.kbCounts.version, s.kbCounts.checkedAt
	s.kbCounts.mu.Unlock()
	if scans.Load() != 1 {
		t.Fatalf("initial scans = %d, want 1", scans.Load())
	}

	// Mutate store, then return heavydisk.ErrBusy: version and checkedAt must remain at v0/checked0.
	if err := e.Store.PutProject(&kb.Project{Slug: "p2", Name: "P2"}); err != nil {
		t.Fatal(err)
	}
	mode.Store(1)
	tBusy := setNow(base.Add(2 * time.Minute))
	if _, err := s.kbStats(context.Background(), e, tBusy); err != nil {
		t.Fatal(err)
	}
	waitKBCountsRefresh(t, s)
	s.kbCounts.mu.Lock()
	if s.kbCounts.version != v0 || !s.kbCounts.checkedAt.Equal(checked0) || s.kbCounts.lastBusy.IsZero() {
		s.kbCounts.mu.Unlock()
		t.Fatalf("ErrBusy mutated snapshot version/checkedAt: ver=%d (want %d) checkedAt=%v (want %v)", s.kbCounts.version, v0, s.kbCounts.checkedAt, checked0)
	}
	s.kbCounts.mu.Unlock()
	// Within kbStatsCountsBusyRetry cooldown, no duplicate retry starts.
	if done := s.maybeRefreshKBCounts(context.Background(), e, setNow(tBusy.Add(200*time.Millisecond))); done != nil {
		t.Fatal("ErrBusy cooldown did not suppress immediate retry")
	}
	// After busy cooldown expires, retry succeeds and updates counts and version.
	mode.Store(0)
	tAfterBusy := setNow(tBusy.Add(kbStatsCountsBusyRetry + time.Second))
	if _, err := s.kbStats(context.Background(), e, tAfterBusy); err != nil {
		t.Fatal(err)
	}
	waitKBCountsRefresh(t, s)
	st, err := s.kbStats(context.Background(), e, tAfterBusy.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if st.Entries.Projects != 2 {
		t.Fatalf("after busy recovery projects = %d, want 2", st.Entries.Projects)
	}
	s.kbCounts.mu.Lock()
	v1, checked1 := s.kbCounts.version, s.kbCounts.checkedAt
	s.kbCounts.mu.Unlock()

	// Mutate store again, then return a generic error: version and checkedAt must remain at v1/checked1.
	if err := e.Store.PutProject(&kb.Project{Slug: "p3", Name: "P3"}); err != nil {
		t.Fatal(err)
	}
	mode.Store(2)
	tErr := setNow(tAfterBusy.Add(2 * time.Minute))
	if _, err := s.kbStats(context.Background(), e, tErr); err != nil {
		t.Fatal(err)
	}
	waitKBCountsRefresh(t, s)
	s.kbCounts.mu.Lock()
	if s.kbCounts.version != v1 || !s.kbCounts.checkedAt.Equal(checked1) || s.kbCounts.lastFailed.IsZero() {
		s.kbCounts.mu.Unlock()
		t.Fatalf("scan error mutated snapshot version/checkedAt: ver=%d (want %d) checkedAt=%v (want %v)", s.kbCounts.version, v1, s.kbCounts.checkedAt, checked1)
	}
	s.kbCounts.mu.Unlock()
	// Within kbStatsCountsRetry (30s) cooldown, retry is suppressed.
	if done := s.maybeRefreshKBCounts(context.Background(), e, setNow(tErr.Add(10*time.Second))); done != nil {
		t.Fatal("error cooldown did not suppress retry within 30s")
	}
	// After error cooldown expires, retry succeeds and updates counts to 3.
	mode.Store(0)
	tAfterErr := setNow(tErr.Add(kbStatsCountsRetry + time.Second))
	if _, err := s.kbStats(context.Background(), e, tAfterErr); err != nil {
		t.Fatal(err)
	}
	waitKBCountsRefresh(t, s)
	st, err = s.kbStats(context.Background(), e, tAfterErr.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if st.Entries.Projects != 3 {
		t.Fatalf("after error recovery projects = %d, want 3", st.Entries.Projects)
	}
}

// Concurrent stats readers and entity mutations must be race-free and converge to the final count.
func TestKBCountsRefreshConcurrentReadsAndMutationsRace(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	s.kbDisk.mu.Lock()
	s.kbDisk.dir = e.Store.Dir
	s.kbDisk.at = time.Now().Add(24 * time.Hour)
	s.kbDisk.mu.Unlock()
	s.kbCounts.maxYield = time.Millisecond

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_, _ = s.kbStats(context.Background(), e, time.Now())
			}
		}()
	}

	for i := range 8 {
		slug := fmt.Sprintf("proj-%d", i)
		if err := e.Store.PutProject(&kb.Project{Slug: slug, Name: slug}); err != nil {
			close(stop)
			wg.Wait()
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()

	// Drain any in-flight scan and trigger one final check to converge after concurrent mutations.
	for range 4 {
		waitKBCountsRefresh(t, s)
		st, err := s.kbStats(context.Background(), e, time.Now().Add(2*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if st.CountsReady && st.Entries.Projects == 8 {
			return
		}
	}
	waitKBCountsRefresh(t, s)
	st, err := s.kbStats(context.Background(), e, time.Now().Add(4*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if !st.CountsReady || st.Entries.Projects != 8 {
		t.Fatalf("final concurrent counts = %+v (ready=%v), want projects=8", st.Entries, st.CountsReady)
	}
}
