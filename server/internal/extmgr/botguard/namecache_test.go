package botguard

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
)

// legacyUserNameClient implements only UserNameReader (not ClientIdentity) to verify
// backward-compatible default-scope fallback.
type legacyUserNameClient struct {
	mu    sync.Mutex
	calls []string
	fn    func(ctx context.Context, openID string) (string, error)
}

func (l *legacyUserNameClient) UserName(ctx context.Context, openID string) (string, error) {
	l.mu.Lock()
	l.calls = append(l.calls, openID)
	fn := l.fn
	l.mu.Unlock()
	if fn != nil {
		return fn(ctx, openID)
	}
	return "", nil
}

func (l *legacyUserNameClient) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.calls)
}

func TestNameCacheScopeBreaker99991672(t *testing.T) {
	t.Run("short-circuits same app, emits one log per 30m window, isolates other apps, and re-probes after TTL", func(t *testing.T) {
		now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
		clock := func() time.Time { return now }

		appADenied := true
		appA := &fakeClient{
			appID:  "cli_app_a",
			domain: "https://open.feishu.cn",
			userNameFn: func(_ context.Context, openID string) (string, error) {
				if appADenied {
					return "", &botcard.APIError{Op: "user", Code: ContactScopeDeniedCode, Msg: "Access denied. One of the following scopes is required: [contact:user.base:readonly]"}
				}
				return "Recovered-" + openID, nil
			},
		}
		appB := &fakeClient{
			appID:  "cli_app_b",
			domain: "https://open.feishu.cn",
			userNameFn: func(_ context.Context, openID string) (string, error) {
				return "AppB-" + openID, nil
			},
		}
		appALark := &fakeClient{
			appID:  "cli_app_a",
			domain: "https://open.larksuite.com",
			userNameFn: func(_ context.Context, openID string) (string, error) {
				return "Lark-" + openID, nil
			},
		}

		var cache NameCache
		var logMu sync.Mutex
		var logs []string
		logf := func(format string, args ...any) {
			logMu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			logMu.Unlock()
		}
		cache.SetLogf(logf)

		// First lookup on appA trips the 30-minute scope breaker.
		if got := cache.Resolve(context.Background(), appA, "ou_user_1", clock, func() string { return "" }); got != "" {
			t.Fatalf("first appA Resolve = %q, want empty fallback", got)
		}
		if got := appA.userNameCount(); got != 1 {
			t.Fatalf("appA calls = %d, want 1", got)
		}
		logMu.Lock()
		logCount := len(logs)
		logMu.Unlock()
		if logCount != 1 {
			t.Fatalf("warning logs = %d, want 1 (%v)", logCount, logs)
		}

		// Subsequent lookups for different openIDs in appA within TTL short-circuit without calling Contact API.
		now = now.Add(NameScopeBreakerTTL - time.Second)
		for _, uid := range []string{"ou_user_1", "ou_user_2", "ou_user_3"} {
			if got := cache.Resolve(context.Background(), appA, uid, clock, func() string { return "Someone" }); got != "Someone" {
				t.Fatalf("breaker-suppressed Resolve(%s) = %q, want %q", uid, got, "Someone")
			}
		}
		if got := appA.userNameCount(); got != 1 {
			t.Fatalf("appA calls inside breaker TTL = %d, want 1", got)
		}
		logMu.Lock()
		logCount = len(logs)
		logMu.Unlock()
		if logCount != 1 {
			t.Fatalf("warning logs inside breaker TTL = %d, want 1", logCount)
		}

		// Different app and different domain are unaffected by appA's breaker.
		if got := cache.Resolve(context.Background(), appB, "ou_user_2", clock, func() string { return "" }); got != "AppB-ou_user_2" {
			t.Fatalf("appB Resolve = %q, want %q", got, "AppB-ou_user_2")
		}
		if got := cache.Resolve(context.Background(), appALark, "ou_user_2", clock, func() string { return "" }); got != "Lark-ou_user_2" {
			t.Fatalf("appALark Resolve = %q, want %q", got, "Lark-ou_user_2")
		}
		if appB.userNameCount() != 1 || appALark.userNameCount() != 1 {
			t.Fatalf("other scopes calls = (%d, %d), want (1, 1)", appB.userNameCount(), appALark.userNameCount())
		}

		// Advance past 30m TTL while permission is still missing: re-probes once and emits 1 new log for the new window.
		now = now.Add(time.Second)
		if got := cache.Resolve(context.Background(), appA, "ou_user_4", clock, func() string { return "" }); got != "" {
			t.Fatalf("re-probe denied Resolve = %q, want empty", got)
		}
		if got := appA.userNameCount(); got != 2 {
			t.Fatalf("appA calls after first TTL expiry = %d, want 2", got)
		}
		logMu.Lock()
		logCount = len(logs)
		logMu.Unlock()
		if logCount != 2 {
			t.Fatalf("warning logs after second window trip = %d, want 2", logCount)
		}

		// Suppressed again inside the second 30m window.
		if got := cache.Resolve(context.Background(), appA, "ou_user_5", clock, func() string { return "" }); got != "" {
			t.Fatalf("second window suppressed Resolve = %q, want empty", got)
		}
		if got := appA.userNameCount(); got != 2 {
			t.Fatalf("appA calls inside second window = %d, want 2", got)
		}

		// Advance past second 30m TTL with permission granted: re-probe succeeds and caches normally.
		appADenied = false
		now = now.Add(NameScopeBreakerTTL)
		if got := cache.Resolve(context.Background(), appA, "ou_user_5", clock, func() string { return "" }); got != "Recovered-ou_user_5" {
			t.Fatalf("recovered Resolve = %q, want %q", got, "Recovered-ou_user_5")
		}
		if got := appA.userNameCount(); got != 3 {
			t.Fatalf("appA calls after recovery = %d, want 3", got)
		}
		// Next different openID also probes normally now that breaker cleared.
		if got := cache.Resolve(context.Background(), appA, "ou_user_6", clock, func() string { return "" }); got != "Recovered-ou_user_6" {
			t.Fatalf("post-recovery Resolve = %q, want %q", got, "Recovered-ou_user_6")
		}
		if got := appA.userNameCount(); got != 4 {
			t.Fatalf("appA calls post-recovery = %d, want 4", got)
		}
	})

	t.Run("recognizes canonical text-wrapped 99991672 error", func(t *testing.T) {
		now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
		clock := func() time.Time { return now }
		client := &fakeClient{
			appID:  "cli_text_err",
			domain: "https://open.feishu.cn",
			userNameFn: func(_ context.Context, _ string) (string, error) {
				return "", errors.New("feishu user: 99991672 Access denied")
			},
		}
		var cache NameCache
		var logCount atomic.Int32
		logf := func(string, ...any) { logCount.Add(1) }

		_ = cache.ResolveWithLog(context.Background(), client, "ou_1", clock, logf, func() string { return "" })
		_ = cache.ResolveWithLog(context.Background(), client, "ou_2", clock, logf, func() string { return "" })
		if client.userNameCount() != 1 || logCount.Load() != 1 {
			t.Fatalf("calls=%d logs=%d, want (1, 1)", client.userNameCount(), logCount.Load())
		}
	})

	t.Run("concurrent 99991672 failures across distinct openIDs emit at most one log", func(t *testing.T) {
		now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
		clock := func() time.Time { return now }

		const workers = 4
		entered := make(chan struct{}, workers)
		release := make(chan struct{})
		client := &fakeClient{
			appID:  "cli_concurrent_99991672",
			domain: "https://open.feishu.cn",
			userNameFn: func(_ context.Context, _ string) (string, error) {
				entered <- struct{}{}
				<-release
				return "", &botcard.APIError{Op: "user", Code: ContactScopeDeniedCode, Msg: "no scope"}
			},
		}

		var cache NameCache
		var logCount atomic.Int32
		cache.SetLogf(func(string, ...any) { logCount.Add(1) })

		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			uid := fmt.Sprintf("ou_conc_%d", i)
			go func() {
				defer wg.Done()
				_ = cache.Resolve(context.Background(), client, uid, clock, func() string { return "" })
			}()
		}
		for i := 0; i < workers; i++ {
			<-entered
		}
		close(release)
		wg.Wait()

		if got := logCount.Load(); got != 1 {
			t.Fatalf("concurrent 99991672 logs = %d, want 1", got)
		}
	})
}

func TestNameCacheCrossAppAndDomainIsolation(t *testing.T) {
	now := time.Date(2026, 12, 28, 11, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	var cache NameCache

	appAFeishu := &fakeClient{
		appID:  "cli_app_a",
		domain: "https://open.feishu.cn",
		userNameFn: func(_ context.Context, openID string) (string, error) {
			if openID == "ou_neg" {
				return "", &botcard.APIError{Op: "user", Code: 41050, Msg: "not visible in A"}
			}
			return "Alice-A-Feishu", nil
		},
	}
	appAFeishuReconnect := &fakeClient{
		appID:  "cli_app_a",
		domain: "https://open.feishu.cn",
		userNameFn: func(_ context.Context, _ string) (string, error) {
			return "ShouldNotBeCalled", nil
		},
	}
	appBFeishu := &fakeClient{
		appID:  "cli_app_b",
		domain: "https://open.feishu.cn",
		userNameFn: func(_ context.Context, openID string) (string, error) {
			if openID == "ou_neg" {
				return "Visible-In-B", nil
			}
			return "Alice-B-Feishu", nil
		},
	}
	appALark := &fakeClient{
		appID:  "cli_app_a",
		domain: "https://open.larksuite.com",
		userNameFn: func(_ context.Context, _ string) (string, error) {
			return "Alice-A-Lark", nil
		},
	}
	legacy := &legacyUserNameClient{
		fn: func(_ context.Context, _ string) (string, error) {
			return "Alice-Default", nil
		},
	}

	// Positive entries are isolated by (AppID, Domain) and default scope.
	if got := cache.Resolve(context.Background(), appAFeishu, "ou_shared", clock, func() string { return "" }); got != "Alice-A-Feishu" {
		t.Fatalf("appAFeishu = %q", got)
	}
	if got := cache.Resolve(context.Background(), appBFeishu, "ou_shared", clock, func() string { return "" }); got != "Alice-B-Feishu" {
		t.Fatalf("appBFeishu = %q", got)
	}
	if got := cache.Resolve(context.Background(), appALark, "ou_shared", clock, func() string { return "" }); got != "Alice-A-Lark" {
		t.Fatalf("appALark = %q", got)
	}
	if got := cache.Resolve(context.Background(), legacy, "ou_shared", clock, func() string { return "" }); got != "Alice-Default" {
		t.Fatalf("legacy = %q", got)
	}

	// Same (AppID, Domain) on a fresh client instance hits cache with 0 API calls.
	if got := cache.Resolve(context.Background(), appAFeishuReconnect, "ou_shared", clock, func() string { return "" }); got != "Alice-A-Feishu" {
		t.Fatalf("reconnected appAFeishu = %q, want %q", got, "Alice-A-Feishu")
	}
	if appAFeishuReconnect.userNameCount() != 0 {
		t.Fatalf("reconnected same-scope client made %d calls, want 0", appAFeishuReconnect.userNameCount())
	}

	// Negative cache entry in appA does NOT poison appB for the same openID.
	if got := cache.Resolve(context.Background(), appAFeishu, "ou_neg", clock, func() string { return "Fallback" }); got != "Fallback" {
		t.Fatalf("appAFeishu neg = %q, want Fallback", got)
	}
	if got := cache.Resolve(context.Background(), appBFeishu, "ou_neg", clock, func() string { return "Fallback" }); got != "Visible-In-B" {
		t.Fatalf("appBFeishu neg = %q, want Visible-In-B", got)
	}
	if legacy.count() != 1 {
		t.Fatalf("legacy count = %d, want 1", legacy.count())
	}
}

func TestNameCacheSingleflightCoalescesAndDoesNotBlockOtherKeys(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	enteredHot := make(chan struct{})
	releaseHot := make(chan struct{})
	var hotOnce sync.Once

	client := &fakeClient{
		appID:  "cli_sf",
		domain: "https://open.feishu.cn",
		userNameFn: func(_ context.Context, openID string) (string, error) {
			if openID == "ou_hot" {
				hotOnce.Do(func() { close(enteredHot) })
				<-releaseHot
				return "Alice", nil
			}
			return "Other-" + openID, nil
		},
	}

	var cache NameCache
	const callers = 12
	results := make([]string, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = cache.Resolve(context.Background(), client, "ou_hot", clock, func() string { return "" })
		}(i)
	}

	// Wait until the single upstream call for ou_hot is in flight.
	<-enteredHot

	// A lookup for a different key in the same scope must complete immediately without blocking on ou_hot.
	if got := cache.Resolve(context.Background(), client, "ou_other", clock, func() string { return "" }); got != "Other-ou_other" {
		t.Fatalf("unrelated key Resolve = %q, want %q", got, "Other-ou_other")
	}

	close(releaseHot)
	wg.Wait()

	for i, got := range results {
		if got != "Alice" {
			t.Fatalf("caller %d got %q, want %q", i, got, "Alice")
		}
	}
	client.mu.Lock()
	hotCalls := 0
	for _, id := range client.userNameCalls {
		if id == "ou_hot" {
			hotCalls++
		}
	}
	client.mu.Unlock()
	if hotCalls != 1 {
		t.Fatalf("ou_hot upstream calls = %d, want 1", hotCalls)
	}
}

func TestNameCacheGenerationFencePreventsStaleOverwriteAndFalseBreaker(t *testing.T) {
	t.Run("abandoned slow call cannot overwrite newer positive entry or trip breaker", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			lateRes string
			lateErr error
		}{
			{name: "late_99991672", lateErr: &botcard.APIError{Op: "user", Code: ContactScopeDeniedCode, Msg: "stale denied"}},
			{name: "late_41050", lateErr: &botcard.APIError{Op: "user", Code: 41050, Msg: "stale miss"}},
			{name: "late_stale_name", lateRes: "AliceStale"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				now := time.Date(2026, 12, 28, 13, 0, 0, 0, time.UTC)
				clock := func() time.Time { return now }

				firstEntered := make(chan struct{})
				releaseFirst := make(chan struct{})
				firstDone := make(chan struct{})
				var callNum atomic.Int32

				client := &fakeClient{
					appID:  "cli_fence_" + tc.name,
					domain: "https://open.feishu.cn",
					userNameFn: func(_ context.Context, openID string) (string, error) {
						n := callNum.Add(1)
						if openID == "ou_target" && n == 1 {
							close(firstEntered)
							// Deliberately ignore ctx cancel to simulate a slow RPC finishing late.
							<-releaseFirst
							defer close(firstDone)
							return tc.lateRes, tc.lateErr
						}
						return "Fresh-" + openID, nil
					},
				}

				var cache NameCache
				var logCount atomic.Int32
				cache.SetLogf(func(string, ...any) { logCount.Add(1) })

				ctx1, cancel1 := context.WithCancel(context.Background())
				caller1Done := make(chan string, 1)
				go func() {
					caller1Done <- cache.Resolve(ctx1, client, "ou_target", clock, func() string { return "Canceled" })
				}()

				<-firstEntered
				cancel1()
				if got := <-caller1Done; got != "Canceled" {
					t.Fatalf("canceled caller1 = %q, want Canceled", got)
				}

				// Newer caller succeeds and populates cache with gen=2.
				if got := cache.Resolve(context.Background(), client, "ou_target", clock, func() string { return "" }); got != "Fresh-ou_target" {
					t.Fatalf("caller2 = %q, want Fresh-ou_target", got)
				}

				// Now let the slow abandoned gen=1 flight finish.
				close(releaseFirst)
				<-firstDone

				// Wait until the abandoned runFlight goroutine completes post-return cleanup.
				// Perform an unrelated lookup on another key to confirm breaker was NOT tripped.
				if got := cache.Resolve(context.Background(), client, "ou_probe", clock, func() string { return "" }); got != "Fresh-ou_probe" {
					t.Fatalf("post-stale probe = %q, want Fresh-ou_probe (breaker falsely tripped?)", got)
				}
				// Positive entry must still be Fresh-ou_target (cached, zero extra API calls).
				before := client.userNameCount()
				if got := cache.Resolve(context.Background(), client, "ou_target", clock, func() string { return "" }); got != "Fresh-ou_target" {
					t.Fatalf("cached target after late call = %q, want Fresh-ou_target", got)
				}
				if client.userNameCount() != before {
					t.Fatalf("positive cache entry was overwritten or evicted by late call")
				}
				if logCount.Load() != 0 {
					t.Fatalf("late stale call emitted %d breaker logs, want 0", logCount.Load())
				}
			})
		}
	})

	t.Run("older in-flight 99991672 on another key is fenced by newer scope success", func(t *testing.T) {
		now := time.Date(2026, 12, 28, 13, 30, 0, 0, time.UTC)
		clock := func() time.Time { return now }

		slowEntered := make(chan struct{})
		releaseSlow := make(chan struct{})

		client := &fakeClient{
			appID:  "cli_cross_key_fence",
			domain: "https://open.feishu.cn",
			userNameFn: func(_ context.Context, openID string) (string, error) {
				if openID == "ou_slow" {
					close(slowEntered)
					<-releaseSlow
					return "", &botcard.APIError{Op: "user", Code: ContactScopeDeniedCode, Msg: "stale 99991672"}
				}
				return "OK-" + openID, nil
			},
		}

		var cache NameCache
		var logCount atomic.Int32
		cache.SetLogf(func(string, ...any) { logCount.Add(1) })

		slowDone := make(chan string, 1)
		go func() {
			slowDone <- cache.Resolve(context.Background(), client, "ou_slow", clock, func() string { return "" })
		}()
		<-slowEntered

		// Newer request (gen=2) in the same scope succeeds.
		if got := cache.Resolve(context.Background(), client, "ou_fast", clock, func() string { return "" }); got != "OK-ou_fast" {
			t.Fatalf("fast Resolve = %q, want OK-ou_fast", got)
		}

		// Older request (gen=1) now returns 99991672 and must NOT trip the scope breaker.
		close(releaseSlow)
		if got := <-slowDone; got != "" {
			t.Fatalf("slow Resolve = %q, want empty fallback", got)
		}

		if got := cache.Resolve(context.Background(), client, "ou_after", clock, func() string { return "" }); got != "OK-ou_after" {
			t.Fatalf("post-fence Resolve = %q, want OK-ou_after", got)
		}
		if logCount.Load() != 0 {
			t.Fatalf("fenced 99991672 emitted %d logs, want 0", logCount.Load())
		}
	})

	t.Run("newer concurrent success clears breaker tripped by older flight", func(t *testing.T) {
		now := time.Date(2026, 12, 28, 13, 45, 0, 0, time.UTC)
		clock := func() time.Time { return now }

		f1Entered := make(chan struct{})
		f2Entered := make(chan struct{})
		releaseF1 := make(chan struct{})
		releaseF2 := make(chan struct{})

		client := &fakeClient{
			appID:  "cli_heal_breaker",
			domain: "https://open.feishu.cn",
			userNameFn: func(_ context.Context, openID string) (string, error) {
				switch openID {
				case "ou_f1":
					close(f1Entered)
					<-releaseF1
					return "", &botcard.APIError{Op: "user", Code: ContactScopeDeniedCode, Msg: "denied"}
				case "ou_f2":
					close(f2Entered)
					<-releaseF2
					return "Healed", nil
				default:
					return "OK-" + openID, nil
				}
			},
		}

		var cache NameCache
		cache.SetLogf(func(string, ...any) {})

		f1Done := make(chan struct{})
		go func() {
			defer close(f1Done)
			_ = cache.Resolve(context.Background(), client, "ou_f1", clock, func() string { return "" })
		}()
		<-f1Entered

		f2Done := make(chan string, 1)
		go func() {
			f2Done <- cache.Resolve(context.Background(), client, "ou_f2", clock, func() string { return "" })
		}()
		<-f2Entered

		// F1 (gen=1) trips breaker first; then newer F2 (gen=2) succeeds and heals the breaker.
		close(releaseF1)
		<-f1Done
		close(releaseF2)
		if got := <-f2Done; got != "Healed" {
			t.Fatalf("f2 Resolve = %q, want Healed", got)
		}

		if got := cache.Resolve(context.Background(), client, "ou_f3", clock, func() string { return "" }); got != "OK-ou_f3" {
			t.Fatalf("post-heal Resolve = %q, want OK-ou_f3", got)
		}
	})
}

func TestNameCacheEmptyFallbackNeverCached(t *testing.T) {
	now := time.Date(2026, 12, 28, 14, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	mode := "empty"
	client := &fakeClient{
		appID:  "cli_empty_fb",
		domain: "https://open.feishu.cn",
		userNameFn: func(_ context.Context, openID string) (string, error) {
			switch mode {
			case "empty":
				return "   ", nil
			case "denied":
				return "", &botcard.APIError{Op: "user", Code: ContactScopeDeniedCode, Msg: "no scope"}
			default:
				return "Carol", nil
			}
		},
	}

	var cache NameCache
	cache.SetLogf(func(string, ...any) {})

	// Guest path returns "" fallback on empty name; never cached.
	if got := cache.Resolve(context.Background(), client, "ou_guest", clock, func() string { return "" }); got != "" {
		t.Fatalf("empty response Resolve = %q, want empty", got)
	}
	// Owner path returns its own fallback on next probe when still empty (not cached "").
	if got := cache.Resolve(context.Background(), client, "ou_guest", clock, func() string { return "Someone" }); got != "Someone" {
		t.Fatalf("second empty response Resolve = %q, want Someone", got)
	}
	if client.userNameCount() != 2 {
		t.Fatalf("calls = %d, want 2 (empty fallback must never be cached)", client.userNameCount())
	}

	// Guest path hits 99991672 with "" fallback -> owner path must still get "Someone" (not cached "").
	mode = "denied"
	if got := cache.Resolve(context.Background(), client, "ou_guest", clock, func() string { return "" }); got != "" {
		t.Fatalf("denied guest Resolve = %q, want empty", got)
	}
	if got := cache.Resolve(context.Background(), client, "ou_guest", clock, func() string { return "Someone" }); got != "Someone" {
		t.Fatalf("denied owner Resolve = %q, want Someone", got)
	}
	if client.userNameCount() != 3 {
		t.Fatalf("calls after breaker = %d, want 3", client.userNameCount())
	}

	// After TTL and recovery, real name is returned and cached for both guest and owner paths.
	mode = "ok"
	now = now.Add(NameScopeBreakerTTL)
	if got := cache.Resolve(context.Background(), client, "ou_guest", clock, func() string { return "" }); got != "Carol" {
		t.Fatalf("recovered Resolve = %q, want Carol", got)
	}
	if got := cache.Resolve(context.Background(), client, "ou_guest", clock, func() string { return "Someone" }); got != "Carol" {
		t.Fatalf("cached Resolve = %q, want Carol", got)
	}
	if client.userNameCount() != 4 {
		t.Fatalf("calls after cache hit = %d, want 4", client.userNameCount())
	}
}

func TestNameCacheContextCancellationUnblocksCleanly(t *testing.T) {
	t.Run("single canceled caller unblocks and cancels upstream flight", func(t *testing.T) {
		now := time.Date(2026, 12, 28, 15, 0, 0, 0, time.UTC)
		clock := func() time.Time { return now }

		entered := make(chan struct{})
		upstreamCanceled := make(chan struct{})
		client := &fakeClient{
			appID:  "cli_cancel_single",
			domain: "https://open.feishu.cn",
			userNameFn: func(ctx context.Context, _ string) (string, error) {
				close(entered)
				<-ctx.Done()
				close(upstreamCanceled)
				return "", ctx.Err()
			},
		}

		var cache NameCache
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan string, 1)
		go func() {
			done <- cache.Resolve(ctx, client, "ou_cancel", clock, func() string { return "Fallback" })
		}()

		<-entered
		cancel()

		if got := <-done; got != "Fallback" {
			t.Fatalf("canceled Resolve = %q, want Fallback", got)
		}
		<-upstreamCanceled

		cache.mu.Lock()
		nPos, nNeg, nInflight := len(cache.scopedNames), len(cache.scopedMisses), len(cache.inflight)
		cache.mu.Unlock()
		if nPos != 0 || nNeg != 0 || nInflight != 0 {
			t.Fatalf("cache polluted after cancel: pos=%d neg=%d inflight=%d", nPos, nNeg, nInflight)
		}
	})

	t.Run("one canceled waiter unblocks while coalesced peer still succeeds", func(t *testing.T) {
		now := time.Date(2026, 12, 28, 15, 10, 0, 0, time.UTC)
		clock := func() time.Time { return now }

		entered := make(chan struct{})
		release := make(chan struct{})
		client := &fakeClient{
			appID:  "cli_cancel_peer",
			domain: "https://open.feishu.cn",
			userNameFn: func(ctx context.Context, _ string) (string, error) {
				close(entered)
				select {
				case <-release:
					return "Bob", nil
				case <-ctx.Done():
					return "", ctx.Err()
				}
			},
		}

		var cache NameCache
		ctx1, cancel1 := context.WithCancel(context.Background())
		res1 := make(chan string, 1)
		go func() {
			res1 <- cache.Resolve(ctx1, client, "ou_shared_wait", clock, func() string { return "Canceled1" })
		}()
		<-entered

		// Second caller joins the in-flight request.
		res2 := make(chan string, 1)
		go func() {
			res2 <- cache.Resolve(context.Background(), client, "ou_shared_wait", clock, func() string { return "Fallback2" })
		}()

		// Wait until waiter count reaches 2 before canceling waiter 1.
		key := nameCacheKey{scope: nameScope{appID: "cli_cancel_peer", domain: "https://open.feishu.cn"}, openID: "ou_shared_wait"}
		for {
			cache.mu.Lock()
			fl := cache.inflight[key]
			joined := fl != nil && fl.waiters == 2
			cache.mu.Unlock()
			if joined {
				break
			}
			runtime.Gosched()
		}

		cancel1()
		if got := <-res1; got != "Canceled1" {
			t.Fatalf("waiter1 = %q, want Canceled1", got)
		}

		close(release)
		if got := <-res2; got != "Bob" {
			t.Fatalf("waiter2 = %q, want Bob", got)
		}
		if client.userNameCount() != 1 {
			t.Fatalf("upstream calls = %d, want 1", client.userNameCount())
		}
	})

	t.Run("already canceled context skips upstream on miss but serves cache hit", func(t *testing.T) {
		now := time.Date(2026, 12, 28, 15, 20, 0, 0, time.UTC)
		clock := func() time.Time { return now }
		client := &fakeClient{
			appID:  "cli_precanceled",
			domain: "https://open.feishu.cn",
			userNameFn: func(_ context.Context, openID string) (string, error) {
				return "Name-" + openID, nil
			},
		}
		var cache NameCache

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		if got := cache.Resolve(canceledCtx, client, "ou_miss", clock, func() string { return "FB" }); got != "FB" {
			t.Fatalf("pre-canceled miss = %q, want FB", got)
		}
		if client.userNameCount() != 0 {
			t.Fatalf("pre-canceled miss called upstream %d times, want 0", client.userNameCount())
		}

		// Populate cache with live ctx, then read with canceled ctx -> cache hit succeeds.
		if got := cache.Resolve(context.Background(), client, "ou_hit", clock, func() string { return "FB" }); got != "Name-ou_hit" {
			t.Fatalf("populate = %q", got)
		}
		if got := cache.Resolve(canceledCtx, client, "ou_hit", clock, func() string { return "FB" }); got != "Name-ou_hit" {
			t.Fatalf("pre-canceled cache hit = %q, want Name-ou_hit", got)
		}
		if client.userNameCount() != 1 {
			t.Fatalf("cache hit called upstream %d times, want 1", client.userNameCount())
		}
	})
}

func TestNameCacheScopeBreakerWarningMessageHasNoUserPII(t *testing.T) {
	now := time.Date(2026, 12, 28, 16, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	client := &fakeClient{
		appID:  "cli_log_check",
		domain: "https://open.feishu.cn",
		userNameFn: func(_ context.Context, _ string) (string, error) {
			return "", &botcard.APIError{Op: "user", Code: ContactScopeDeniedCode, Msg: "denied"}
		},
	}

	var cache NameCache
	var msg string
	_ = cache.ResolveWithLog(context.Background(), client, "ou_secret_user_id", clock, func(format string, args ...any) {
		msg = fmt.Sprintf(format, args...)
	}, func() string { return "" })

	if !strings.Contains(msg, "99991672") || !strings.Contains(msg, "cli_log_check") {
		t.Fatalf("unexpected breaker log message: %q", msg)
	}
	if strings.Contains(msg, "ou_secret_user_id") {
		t.Fatalf("breaker log leaked open_id: %q", msg)
	}
}
