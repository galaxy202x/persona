package kbhistory

import (
	"context"
	"errors"
	"fmt"
	mrand "math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// TestShutdownDuringAnchorSearchAndMediaDoesNotStopImport verifies that when the manager shuts
// down (canceling runOnce's ctx) while an in-flight anchor search, local anchor seed, searching
// positional read, or media download fails (e.g. ErrConnectionClosed or not_found as connector
// RPCs tear down), the run exits cleanly with context.Canceled without writing history/STOP,
// notifying a stop alert, or losing progress.
func TestShutdownDuringAnchorSearchAndMediaDoesNotStopImport(t *testing.T) {
	t.Run("remote_anchor_search", func(t *testing.T) {
		const n = 40
		msgs := historyConv("g", n, recentStart(n, time.Hour), time.Hour, 20)
		src := positionalSource("g", msgs, 20)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		src.anchorHook = func(history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
			cancel()
			return history.HistoryAnchors{}, ErrConnectionClosed, true
		}

		ht := newHistoryTest(t, src)
		ht.plan(true, nil)
		err := ht.d.runOnce(ctx)
		endedWithoutStop(t, ht, err)

		// Next start searches cleanly and completes without any STOP file or partial year.
		src.anchorHook = nil
		ht.d.instance = "test-2"
		ht.run()
		if got := ht.kept("g"); !slices.Equal(got, span(0, n-1)) {
			t.Fatalf("kept=%v, want all %d messages", got, n)
		}
		if st := ht.state("g"); st.State != history.HistoryDone {
			t.Fatalf("state=%+v, want done", st)
		}
	})

	t.Run("local_anchor_seed", func(t *testing.T) {
		const n = 40
		msgs := historyConv("g", n, recentStart(n, time.Hour), time.Hour, 20)
		src := positionalSource("g", msgs, 20)
		src.info.HistoryLocalAnchors = true
		src.info.HistoryFill = "local"
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		localCalls := 0
		src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
			if q.Fill != "local" {
				return history.HistoryAnchors{}, nil, false
			}
			localCalls++
			if localCalls == 1 {
				return history.HistoryAnchors{Fill: "local", More: true, Next: "cur-1"}, nil, true
			}
			cancel()
			return history.HistoryAnchors{}, ErrConnectionClosed, true
		}

		ht := newHistoryTest(t, src)
		ht.plan(true, nil)
		err := ht.d.runOnce(ctx)
		endedWithoutStop(t, ht, err)

		// Saved local seed cursor must remain intact for the next run rather than being wiped.
		cache, lerr := loadHistoryAnchors(ht.data, testSource)
		if lerr != nil || cache.LocalSeed == nil || cache.LocalSeed.Cursor != "cur-1" {
			t.Fatalf("local seed cursor lost on shutdown: cache=%+v err=%v", cache, lerr)
		}
	})

	t.Run("searching_unreadable_shutdown", func(t *testing.T) {
		ht, w, st := proofFixture(t)
		ht.d.unreadableDuringSearch = map[string]bool{}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		ht.src.hook = func(_ int, _ history.HistoryQuery) (history.HistoryPage, error, bool) {
			cancel()
			return history.HistoryPage{}, &testWireError{Code: "not_found"}, true
		}

		done, err := ht.d.stepPositionalMode(ctx, ht.e, w, st, true)
		if !errors.Is(err, context.Canceled) || done {
			t.Fatalf("stepPositionalMode(searching=true) = (done=%v, err=%v), want (false, context.Canceled)", done, err)
		}
		if ht.d.unreadableDuringSearch["g"] {
			t.Fatal("shutdown error must not mark chat unreadableDuringSearch")
		}
		if _, stopped := readStop(ht.e); stopped {
			t.Fatal("shutdown error must not write STOP")
		}
	})

	t.Run("media_download", func(t *testing.T) {
		const n = 10
		msgs := historyConv("a", n, recentStart(n, time.Hour), time.Hour)
		msgs[9].Media = []string{"img-1", "img-2"}
		src := &fakeHistory{
			info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
			chats: []history.HistoryChat{{ID: "a", Kind: "dm"}},
			convs: map[string][]history.SourceMessage{"a": msgs},
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		mediaCalls := map[string]int{}
		src.media = func(ref string) (history.Media, error) {
			mediaCalls[ref]++
			if ref == "img-2" && mediaCalls[ref] == 1 {
				cancel()
				return history.Media{}, ErrConnectionClosed
			}
			return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
		}

		ht := newHistoryTest(t, src)
		ht.plan(true, nil)
		err := ht.d.runOnce(ctx)
		endedWithoutStop(t, ht, err)

		// Page was aborted cleanly without STOP; img-1 stayed staged so resume does not re-fetch it.
		ht.d.instance = "test-2"
		ht.run()
		if mediaCalls["img-1"] != 1 {
			t.Fatalf("img-1 fetched %d times, want 1 (staged across shutdown)", mediaCalls["img-1"])
		}
		if mediaCalls["img-2"] != 2 {
			t.Fatalf("img-2 fetched %d times, want 2", mediaCalls["img-2"])
		}
		if st := ht.state("a"); st.State != history.HistoryDone {
			t.Fatalf("state=%+v, want done", st)
		}
	})
}

// TestMediaTransientPauseStillHonorsSlowRest verifies that when an image download fails with a
// transient error AND exceeds the VerySlow threshold (earning a slow-call rest), download()
// honors BOTH the transient pause and the slow-call rest before retrying the image.
func TestMediaTransientPauseStillHonorsSlowRest(t *testing.T) {
	const n = 5
	msgs := historyConv("a", n, recentStart(n, time.Hour), time.Hour)
	msgs[4].Media = []string{"img-slow"}
	src := &fakeHistory{
		info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
		chats: []history.HistoryChat{{ID: "a", Kind: "dm"}},
		convs: map[string][]history.SourceMessage{"a": msgs},
	}

	var firstDoneAt, secondAt time.Time
	attempts := 0
	ht := newHistoryTest(t, src)
	src.media = func(ref string) (history.Media, error) {
		attempts++
		if attempts == 1 {
			ht.clock.Advance(VerySlow + time.Second) // triggers 30m very_slow rest
			firstDoneAt = ht.clock.Now()
			return history.Media{}, &testWireError{Code: "rate_limited"}
		}
		secondAt = ht.clock.Now()
		return history.Media{Mime: "image/png", Data: []byte("png")}, nil
	}

	ht.plan(true, nil)
	ht.run()
	if attempts != 2 {
		t.Fatalf("media attempts = %d, want 2", attempts)
	}
	if st := ht.state("a"); st.State != history.HistoryDone {
		t.Fatalf("state=%+v, want done", st)
	}
	if txt := ht.text("a"); !strings.Contains(txt, "[image](fetched:img-slow)") {
		t.Fatalf("expected fetched image in archive, got:\n%s", txt)
	}
	// Minimum total delay after attempt 1 must include transient pause (>=5m) PLUS very_slow rest (30m).
	wantMin := historyTransientWait + historyVerySlowRest
	if gap := secondAt.Sub(firstDoneAt); gap < wantMin {
		t.Fatalf("retry happened after %v, want >= %v (transient pause + very_slow rest)", gap, wantMin)
	}
	logs := readAllLogs(t, ht.data)
	if !strings.Contains(logs, `"event":"pause"`) || !strings.Contains(logs, `"code":"slow_rest"`) {
		t.Fatalf("expected both pause and slow_rest events in logs, got:\n%s", logs)
	}
}

// TestAnchorTransientPauseStillHonorsSlowRest verifies parity in gatherAnchorPage: when an
// anchor-search call fails transiently AND exceeds VerySlow, both the transient pause and the
// slow-call rest are honored before the retry call.
func TestAnchorTransientPauseStillHonorsSlowRest(t *testing.T) {
	const n = 20
	msgs := historyConv("g", n, recentStart(n, time.Hour), time.Hour, 10)
	src := positionalSource("g", msgs, 10)
	ht := newHistoryTest(t, src)

	var firstDoneAt, secondAt time.Time
	attempts := 0
	src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
		attempts++
		if attempts == 1 {
			ht.clock.Advance(VerySlow + time.Second)
			firstDoneAt = ht.clock.Now()
			return history.HistoryAnchors{}, &testWireError{Code: "rate_limited"}, true
		}
		if attempts == 2 {
			secondAt = ht.clock.Now()
		}
		return history.HistoryAnchors{}, nil, false
	}

	ht.plan(true, nil)
	ht.run()
	if attempts < 2 {
		t.Fatalf("anchor attempts = %d, want >= 2", attempts)
	}
	wantMin := historyTransientWait + historyVerySlowRest
	if gap := secondAt.Sub(firstDoneAt); gap < wantMin {
		t.Fatalf("anchor retry happened after %v, want >= %v (transient pause + very_slow rest)", gap, wantMin)
	}
	if st := ht.state("g"); st.State != history.HistoryDone {
		t.Fatalf("state=%+v, want done", st)
	}
}

type wrappedReadChangedAssets struct {
	Assets
	wrapOnce atomic.Bool
}

func (a *wrappedReadChangedAssets) Authorize(ctx context.Context, r history.KBHistoryRead) (time.Time, error) {
	if a.wrapOnce.CompareAndSwap(true, false) {
		return time.Time{}, fmt.Errorf("selection narrowed: %w", history.ErrHistoryReadChanged)
	}
	return a.Assets.Authorize(ctx, r)
}

// TestWrappedReadChangedReschedulesWithoutStop verifies that a wrapped ErrHistoryReadChanged
// returned by Assets.Authorize reschedules the page without writing history/STOP.
func TestWrappedReadChangedReschedulesWithoutStop(t *testing.T) {
	src := directChat(15)
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	wrapped := &wrappedReadChangedAssets{Assets: ht.e}
	wrapped.wrapOnce.Store(true)
	ht.d.assets = func(context.Context) (Assets, error) { return wrapped, nil }

	ht.run()
	if stop, stopped := readStop(ht.e); stopped {
		t.Fatalf("wrapped ErrHistoryReadChanged wrote STOP: %+v", stop)
	}
	if st := ht.state("a"); st.State != history.HistoryDone {
		t.Fatalf("state=%+v, want done", st)
	}
}

type backupHookAssets struct {
	Assets
	readOnly atomic.Bool
	onBackup func()
}

func (a *backupHookAssets) ReadOnly() bool {
	return a.readOnly.Load() || a.Assets.ReadOnly()
}

func (a *backupHookAssets) Backup(now time.Time) (string, error) {
	p, err := a.Assets.Backup(now)
	if err == nil && a.onBackup != nil {
		a.onBackup()
	}
	return p, err
}

// TestRunOnceRechecksStopAndConfigAfterBackup verifies that STOP files, disabled settings,
// read-only transitions, cancellation, or removed sources observed after Backup() (or after a
// preceding source finishes) prevent post-backup Archives RPCs and prevent runSource from
// starting, mutating status/checkpoints, or consuming RequeueDeferred.
func TestRunOnceRechecksStopAndConfigAfterBackup(t *testing.T) {
	seedDeferred := func(t *testing.T, ht *historyTest) {
		t.Helper()
		w := historyWork{chat: planChat{ID: "a", Kind: "dm", FiledAs: testSource}, id: archiveID(testSource, "a")}
		w.need = Need(ht.e.Selection(), testSource, w.chat)
		st := history.HistoryState{
			Source: testSource, Connector: testSource, SourceID: "a",
			Mode: history.HistoryFull, State: history.HistoryDeferred,
			DeferredReason: "local_gap", Plan: &w.need,
		}
		if err := ht.e.PutHistoryState(w.id, st); err != nil {
			t.Fatal(err)
		}
		if err := updateStatus(ht.data, testSource, func(ss *sourceStatus) {
			ss.State = "deferred"
			ss.requestRequeue()
		}); err != nil {
			t.Fatal(err)
		}
	}

	assertUntouched := func(t *testing.T, ht *historyTest, src *fakeHistory) {
		t.Helper()
		if src.count("page") != 0 {
			t.Fatalf("expected 0 page calls, got %d", src.count("page"))
		}
		if src.archives != 1 {
			t.Fatalf("expected 1 Archives call (no post-backup refresh), got %d", src.archives)
		}
		if got := ht.state("a"); got.State != history.HistoryDeferred {
			t.Fatalf("deferred checkpoint mutated: %+v", got)
		}
		if ss := readStatus(ht.data)[testSource]; !ss.RequeueDeferred || ss.State != "deferred" {
			t.Fatalf("status mutated or RequeueDeferred consumed: %+v", ss)
		}
	}

	t.Run("stop_written_during_backup", func(t *testing.T) {
		src := directChat(15)
		ht := newHistoryTest(t, src)
		ht.plan(true, nil)
		seedDeferred(t, ht)

		hooked := &backupHookAssets{
			Assets: ht.e,
			onBackup: func() {
				if err := writeStop(ht.e, stopRecord{At: ht.clock.Now().UTC(), historyReason: NewReason("asked"), By: "tool"}); err != nil {
					t.Errorf("writeStop: %v", err)
				}
			},
		}
		ht.d.assets = func(context.Context) (Assets, error) { return hooked, nil }

		if err := ht.d.runOnce(context.Background()); err != nil {
			t.Fatalf("runOnce: %v", err)
		}
		assertUntouched(t, ht, src)
	})

	t.Run("disabled_during_backup", func(t *testing.T) {
		src := directChat(15)
		ht := newHistoryTest(t, src)
		ht.plan(true, nil)
		seedDeferred(t, ht)

		var cfgPtr atomic.Pointer[history.KBHistory]
		cfgPtr.Store(ht.cfg)
		ht.d.cfg = func(context.Context) *history.KBHistory { return cfgPtr.Load() }

		hooked := &backupHookAssets{
			Assets: ht.e,
			onBackup: func() {
				off := *ht.cfg
				off.Enabled = false
				cfgPtr.Store(&off)
			},
		}
		ht.d.assets = func(context.Context) (Assets, error) { return hooked, nil }

		if err := ht.d.runOnce(context.Background()); err != nil {
			t.Fatalf("runOnce: %v", err)
		}
		assertUntouched(t, ht, src)
	})

	t.Run("readonly_during_backup", func(t *testing.T) {
		src := directChat(15)
		ht := newHistoryTest(t, src)
		ht.plan(true, nil)
		seedDeferred(t, ht)

		hooked := &backupHookAssets{Assets: ht.e}
		hooked.onBackup = func() { hooked.readOnly.Store(true) }
		ht.d.assets = func(context.Context) (Assets, error) { return hooked, nil }

		if err := ht.d.runOnce(context.Background()); err != nil {
			t.Fatalf("runOnce: %v", err)
		}
		assertUntouched(t, ht, src)
	})

	t.Run("canceled_during_backup", func(t *testing.T) {
		src := directChat(15)
		ht := newHistoryTest(t, src)
		ht.plan(true, nil)
		seedDeferred(t, ht)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		hooked := &backupHookAssets{Assets: ht.e, onBackup: cancel}
		ht.d.assets = func(context.Context) (Assets, error) { return hooked, nil }

		err := ht.d.runOnce(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("runOnce err=%v, want context.Canceled", err)
		}
		assertUntouched(t, ht, src)
	})

	t.Run("second_source_removed_while_first_runs", func(t *testing.T) {
		const src1Name, src2Name = "s1", "s2"
		f := false
		clock := &historyClock{t: time.Now().UTC().Truncate(time.Second)}
		src := &multiSourceFake{
			infos: []history.ArchiveSource{
				{ID: src1Name, History: true},
				{ID: src2Name, History: true},
			},
			chats: map[string][]history.HistoryChat{
				src1Name: {{ID: "a", Kind: "dm"}},
				src2Name: {{ID: "b", Kind: "dm"}},
			},
			convs: map[string]map[string][]history.SourceMessage{
				src1Name: {"a": historyConv("a", 5, recentStart(5, time.Hour), time.Hour)},
				src2Name: {"b": historyConv("b", 5, recentStart(5, time.Hour), time.Hour)},
			},
		}
		data := filepath.Join(t.TempDir(), "data")
		sel := testDefaults()
		e := &testAssets{dir: data, chats: map[string]*testChat{}, rules: func() *testSelection { return &sel }}
		var cfgPtr atomic.Pointer[history.KBHistory]
		cfgPtr.Store(&history.KBHistory{
			Enabled: true,
			Sources: []history.KBHistorySource{
				{Name: src1Name, Profile: "standard", NeedsSearchIndex: &f, PageLimit: 10},
				{Name: src2Name, Profile: "standard", NeedsSearchIndex: &f, PageLimit: 10},
			},
		})
		for _, name := range []string{src1Name, src2Name} {
			p, _, err := e.LoadPlan(name)
			if err != nil {
				t.Fatal(err)
			}
			mustRegenerate(t, p, src.chats[name], clock.Now())
			if _, err := p.Approve(clock.Now()); err != nil {
				t.Fatal(err)
			}
		}

		// Remove s2 from kb.history.sources while s1 is reading.
		src.onPage = func(sourceID string) {
			if sourceID == src1Name {
				cfgPtr.Store(&history.KBHistory{
					Enabled: true,
					Sources: []history.KBHistorySource{
						{Name: src1Name, Profile: "standard", NeedsSearchIndex: &f, PageLimit: 10},
					},
				})
			}
		}

		d := &historyDriver{
			data:             data,
			src:              src,
			assets:           func(context.Context) (Assets, error) { return e, nil },
			cfg:              func(context.Context) *history.KBHistory { return cfgPtr.Load() },
			connected:        func() bool { return true },
			now:              clock.Now,
			sleep:            clock.Sleep,
			rng:              mrand.New(mrand.NewPCG(1, 2)),
			logf:             func(string, ...any) {},
			alerts:           &historyAlerts{},
			calls:            &sync.Mutex{},
			instance:         "test-multi",
			running:          &atomic.Pointer[string]{},
			timeout:          time.Minute,
			pressure:         newPressureController(defaultPressurePolicy()),
			cursorBatchLimit: defaultCursorBatchLimit,
		}
		if err := d.runOnce(context.Background()); err != nil {
			t.Fatalf("runOnce: %v", err)
		}
		if src.pageCount(src1Name) == 0 {
			t.Fatal("expected s1 to run")
		}
		if src.pageCount(src2Name) != 0 {
			t.Fatalf("removed source s2 ran %d pages", src.pageCount(src2Name))
		}
		if ss := readStatus(data)[src2Name]; ss.State != "" || !ss.Since.IsZero() {
			t.Fatalf("removed source s2 started runSource and mutated status: %+v", ss)
		}
	})
}

// TestMediaStagingFailureLogOmitsRawRef verifies that a media staging write failure logs only the
// hashed chat reference and error class, never the raw connector media reference or local data path.
func TestMediaStagingFailureLogOmitsRawRef(t *testing.T) {
	const secretRef = "private/user-alice/secret-attachment-99182.png"
	msgs := historyConv("a", 5, recentStart(5, time.Hour), time.Hour)
	msgs[4].Media = []string{secretRef}
	src := &fakeHistory{
		info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
		chats: []history.HistoryChat{{ID: "a", Kind: "dm"}},
		convs: map[string][]history.SourceMessage{"a": msgs},
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)

	// Block the media-staging destination path with a directory so os.Rename in
	// storeMediaStaging fails deterministically across Unix and Windows.
	restore := blockFile(t, mediaStagingPath(ht.data, testSource, "a", secretRef))
	defer restore()

	var mu sync.Mutex
	var logged []string
	ht.d.logf = func(format string, args ...any) {
		mu.Lock()
		logged = append(logged, fmt.Sprintf(format, args...))
		mu.Unlock()
	}
	ht.run()

	mu.Lock()
	lines := slices.Clone(logged)
	mu.Unlock()

	sawStageErr := false
	for _, line := range lines {
		if strings.Contains(line, "kbhistory: stage media for ") {
			sawStageErr = true
		}
		if strings.Contains(line, secretRef) {
			t.Fatalf("staging failure log leaked raw media reference: %q", line)
		}
		if strings.Contains(line, ht.data) {
			t.Fatalf("staging failure log leaked raw data path: %q", line)
		}
	}
	if !sawStageErr {
		t.Fatalf("expected staging failure log line, got %v", lines)
	}
}

type multiSourceFake struct {
	mu            sync.Mutex
	infos         []history.ArchiveSource
	chats         map[string][]history.HistoryChat
	convs         map[string]map[string][]history.SourceMessage
	onPage        func(sourceID string)
	pagesBySource map[string]int
}

func (m *multiSourceFake) Archives(context.Context) ([]history.ArchiveSource, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.infos), nil
}

func (m *multiSourceFake) Chats(_ context.Context, id string) ([]history.HistoryChat, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.chats[id]), nil
}

func (m *multiSourceFake) Page(_ context.Context, id string, q history.HistoryQuery) (history.HistoryPage, error) {
	m.mu.Lock()
	if m.pagesBySource == nil {
		m.pagesBySource = map[string]int{}
	}
	m.pagesBySource[id]++
	onPage := m.onPage
	msgs := slices.Clone(m.convs[id][q.Chat])
	m.mu.Unlock()
	if onPage != nil {
		onPage(id)
	}
	return history.HistoryPage{Messages: msgs}, nil
}

func (m *multiSourceFake) pageCount(id string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pagesBySource[id]
}

func (m *multiSourceFake) Anchors(context.Context, string, history.HistoryAnchorsQuery) (history.HistoryAnchors, error) {
	return history.HistoryAnchors{}, nil
}

func (m *multiSourceFake) Media(context.Context, string, string) (history.Media, error) {
	return history.Media{}, errors.New("unused")
}
