package subscriptions

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

var phone = Actor{ID: "device:phone", Name: "Test iPhone"}

func (e *env) push(by Actor, items ...PushItem) PushResult {
	e.t.Helper()
	out, err := e.svc.Push(e.ctx, by, PushRequest{Items: items})
	if err != nil {
		e.t.Fatalf("push: %v", err)
	}
	return out
}

func TestAPushMakesTheDevicesSourceOffAndKeepsWhatIsNew(t *testing.T) {
	e := newEnv(t)
	a := PushItem{Key: "k1", Title: "Parcel arrives today", Body: "Between 2 and 4 pm.", App: "Example Post"}
	b := PushItem{Key: "k2", Title: "Bus delayed", Body: "Line 7 runs 10 minutes late.", App: "Example Transit"}
	out := e.push(phone, a, b)
	sub := out.Subscription
	if out.New != 2 || out.Count != 2 || !IsPush(sub) || sub.Source != phone.ID || sub.State != StateOff || sub.ToInbox || sub.ToKB {
		t.Fatalf("first push: %+v", out)
	}
	if sub.Label != "Shortcuts on Test iPhone" || sub.SourceName != "Test iPhone" || sub.RecipeOrigin != OriginPush || sub.NextRunAt != nil {
		t.Fatalf("the source: %+v", sub)
	}
	if items := e.store.Items(); len(items) != 2 || items[0].Sender != "Example Post" || items[0].Kind != "sub_notice" || items[0].UID != "push:k1" {
		t.Fatalf("held items: %+v", items)
	}
	// The same items again add nothing; a new one does. Each push is a run.
	if again := e.push(phone, a, b, PushItem{Key: "k3", Title: "Library book due"}); again.New != 1 || again.Count != 3 || again.Subscription.ID != sub.ID {
		t.Fatalf("second push: %+v", again)
	}
	_, runs, err := e.svc.Get(e.ctx, sub.ID)
	if err != nil || len(runs) != 2 || runs[0].Trigger != TriggerPush || runs[0].New != 1 || runs[1].New != 2 {
		t.Fatalf("runs: %+v %v", runs, err)
	}
	if len(e.audit) != 1 || e.audit[0] != "-shortcuts subscription_created device:phone" {
		t.Fatalf("audit: %v", e.audit)
	}
	// Another device has its own source.
	if other := e.push(Actor{ID: "device:pad", Name: "Test iPad"}, a); other.Subscription.ID == sub.ID || other.New != 1 {
		t.Fatalf("another device's push: %+v", other)
	}
	// No items: only the source, added by hand; again it is the same one.
	if hand := e.push(phone); hand.Subscription.ID != sub.ID || hand.Count != 0 {
		t.Fatalf("adding by hand: %+v", hand)
	}
	if src, err := e.svc.PushSource(e.ctx, phone.ID); err != nil || src == nil || src.ID != sub.ID {
		t.Fatalf("PushSource: %+v %v", src, err)
	}
	if none, _ := e.svc.PushSource(e.ctx, "device:watch"); none != nil {
		t.Fatalf("a device that never pushed has a source: %+v", none)
	}
}

func TestAnItemWithoutAKeyIsDedupedByItsContentWithinAMinute(t *testing.T) {
	e := newEnv(t)
	it := PushItem{Title: "Door opened", App: "Example Home"}
	if out := e.push(phone, it); out.New != 1 {
		t.Fatalf("first: %+v", out)
	}
	if out := e.push(phone, it); out.New != 0 {
		t.Fatalf("a shortcut that fired twice added it twice: %+v", out)
	}
	e.clock.advance(2 * time.Minute)
	if out := e.push(phone, it); out.New != 1 {
		t.Fatalf("the same words later are a new item: %+v", out)
	}
}

func TestPushedItemsAreCheckedAndCut(t *testing.T) {
	e := newEnv(t)
	future := e.clock.Now().Add(time.Hour)
	past := e.clock.Now().Add(-time.Hour)
	e.push(phone,
		PushItem{Key: "a", Body: "First line of the body\nSecond line", App: "  Example   Mail  ", Link: "javascript:alert(1)", Time: &future},
		PushItem{Key: "b", Title: strings.Repeat("t", 900), Body: strings.Repeat("b", 9000), Link: "https://example.com/item/1", Time: &past})
	items := e.store.Items()
	if a := items[0]; a.Title != "First line of the body" || a.Sender != "Example Mail" || a.Link != "" || !a.Time.Equal(e.clock.Now()) {
		t.Fatalf("a: %+v", a)
	}
	if b := items[1]; len([]rune(b.Title)) > titleMax || len([]rune(b.Body)) > bodyMax || b.Link != "https://example.com/item/1" || !b.Time.Equal(past) {
		t.Fatalf("b: title %d body %d link %q time %v", len(b.Title), len(b.Body), b.Link, b.Time)
	}
	if _, err := e.svc.Push(e.ctx, phone, PushRequest{Items: []PushItem{{App: "Example", Body: "  "}}}); codeOf(err) != CodeBadRequest {
		t.Fatalf("an item with no words: %v", err)
	}
	many := make([]PushItem, pushItemsMost+1)
	for i := range many {
		many[i] = PushItem{Key: fmt.Sprint(i), Title: "x"}
	}
	if _, err := e.svc.Push(e.ctx, phone, PushRequest{Items: many}); codeOf(err) != CodeBadRequest {
		t.Fatalf("too many items a push: %v", err)
	}
	if _, err := e.svc.Push(e.ctx, Actor{}, PushRequest{}); codeOf(err) != CodeBadRequest {
		t.Fatalf("a push without a device: %v", err)
	}
}

func TestADeviceHasAnHourlyLimit(t *testing.T) {
	e := newEnv(t)
	n := 0
	for range pushPerHourMost / pushItemsMost {
		batch := make([]PushItem, pushItemsMost)
		for i := range batch {
			n++
			batch[i] = PushItem{Key: fmt.Sprint(n), Title: "x"}
		}
		e.push(phone, batch...)
	}
	_, err := e.svc.Push(e.ctx, phone, PushRequest{Items: []PushItem{{Key: "over", Title: "x"}}})
	var se *Error
	if !errors.As(err, &se) || se.Code != CodeRateLimited || se.RetryAfter <= 0 {
		t.Fatalf("over the hourly limit: %v", err)
	}
	e.clock.advance(time.Hour)
	e.push(phone, PushItem{Key: "later", Title: "x"})
}

func TestPushedItemsReachTheInboxOnceItIsOn(t *testing.T) {
	e := newEnv(t)
	sub := e.push(phone, PushItem{Key: "a", Title: "Alex", Body: "Lunch at noon?", App: "Example Chat"},
		PushItem{Key: "b", Title: "Alex", Body: "Or one o'clock.", App: "Example Chat"},
		PushItem{Key: "c", Title: "Parcel arrives today", App: "Example Post"}).Subscription
	if len(e.delivered) != 0 {
		t.Fatal("told the destinations while both are off")
	}
	e.clock.advance(time.Minute)
	e.patch(sub.ID, Patch{ToInbox: ptr(true)})
	if len(e.delivered) != 1 {
		t.Fatal("the Inbox was not told what the source holds")
	}
	// What came in the day before comes in now, one row a thread (the app and the title), with no pull.
	rows := e.rows(sub.ID)
	if len(rows) != 2 {
		t.Fatalf("rows: %+v", rows)
	}
	for _, r := range rows {
		if r.Label != sub.Label || r.Kind != "sub_notice" {
			t.Fatalf("row: %+v", r)
		}
	}
	e.clock.advance(time.Minute)
	e.push(phone, PushItem{Key: "d", Title: "Bus delayed", App: "Example Transit"})
	if len(e.delivered) != 2 || len(e.rows(sub.ID)) != 3 {
		t.Fatalf("a push while it is on: told %d, rows %+v", len(e.delivered), e.rows(sub.ID))
	}
	if calls := len(e.conn.calls); calls != 0 {
		t.Fatalf("a connector was called %d times", calls)
	}
}

func TestAPushSourceHasNoRecipeScheduleOrPull(t *testing.T) {
	e := newEnv(t)
	sub := e.push(phone, PushItem{Key: "a", Title: "x"}).Subscription
	sub = e.patch(sub.ID, Patch{ToKB: ptr(true), TriageRules: ptr("Everything is FYI."), FallbackTier: ptr("fyi"), Label: ptr("My phone")})
	if sub.Label != "My phone" || !sub.ToKB || sub.NextRunAt != nil || sub.State != StateOK {
		t.Fatalf("its switches, rules and label: %+v", sub)
	}
	r := pushRecipe
	for name, p := range map[string]Patch{"recipe": {Recipe: &r}, "interval": {IntervalSeconds: ptr(3600)}, "daily_at": {DailyAt: ptr("08:00")}} {
		p.Revision = sub.Revision
		if _, err := e.svc.Update(e.ctx, sub.ID, p, phone); codeOf(err) != CodePushSource {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := e.svc.RunNow(e.ctx, sub.ID, phone); codeOf(err) != CodePushSource {
		t.Fatalf("run now: %v", err)
	}
	if _, err := e.svc.DryRun(e.ctx, DryRunRequest{ID: sub.ID}); codeOf(err) != CodePushSource {
		t.Fatalf("dry run: %v", err)
	}
	if _, err := e.svc.Generate(e.ctx, GenerateRequest{ID: sub.ID}, phone); codeOf(err) != CodePushSource {
		t.Fatalf("drafting: %v", err)
	}
	e.clock.advance(24 * time.Hour)
	e.svc.RunDue(e.ctx)
	if got := e.get(sub.ID); len(got.Runs) != 1 || got.State != StateOK {
		t.Fatalf("the scheduler ran a push source: %+v", got.Runs)
	}
	// Deleting it with its data has the destinations forget it, as any subscription.
	if err := e.svc.Delete(e.ctx, sub.ID, true, phone); err != nil || len(e.forgot) != 1 || len(e.store.Items()) != 0 {
		t.Fatalf("delete: %v, forgot %d, items %d", err, len(e.forgot), len(e.store.Items()))
	}
}

type failingPushStore struct {
	*MemStore
	failSeen   error
	failCommit error
}

func (f *failingPushStore) SeenKeys(ctx context.Context, id string, uids []string) (map[string]bool, error) {
	if f.failSeen != nil {
		return nil, f.failSeen
	}
	return f.MemStore.SeenKeys(ctx, id, uids)
}

func (f *failingPushStore) CommitRun(ctx context.Context, c RunCommit) (RunCommit, error) {
	if f.failCommit != nil {
		return RunCommit{}, f.failCommit
	}
	return f.MemStore.CommitRun(ctx, c)
}

type lockCheckClock struct {
	mu       sync.Mutex
	pushMu   *sync.Mutex
	t        time.Time
	step     time.Duration
	unlocked int
}

func (c *lockCheckClock) Now() time.Time {
	if c.pushMu != nil && c.pushMu.TryLock() {
		c.pushMu.Unlock()
		c.mu.Lock()
		c.unlocked++
		c.mu.Unlock()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.t
	c.t = c.t.Add(c.step)
	return out
}

func (c *lockCheckClock) Sleep(context.Context, time.Duration) error { return nil }

func TestPushConcurrentCallsPreserveQuotaCharges(t *testing.T) {
	t0 := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	clock := &lockCheckClock{t: t0, step: time.Second}
	svc := New(Options{Store: NewMemStore(), Connectors: &fakeConns{}, Clock: clock})
	clock.pushMu = &svc.pushMu

	const workers = 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for w := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			items := make([]PushItem, pushItemsMost)
			for i := range items {
				items[i] = PushItem{Key: fmt.Sprintf("w%d-%d", worker, i), Title: "x"}
			}
			_, err := svc.Push(context.Background(), phone, PushRequest{Items: items})
			errs <- err
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent push failed: %v", err)
		}
	}

	clock.mu.Lock()
	unlocked := clock.unlocked
	clock.mu.Unlock()
	if unlocked != 0 {
		t.Fatalf("Service.Push sampled clock %d time(s) without holding pushMu", unlocked)
	}

	svc.pushMu.Lock()
	got := len(svc.pushed[phone.ID])
	svc.pushMu.Unlock()
	if want := workers * pushItemsMost; got != want {
		t.Fatalf("concurrent pushes retained %d quota charges, want %d", got, want)
	}
}

func TestPushRateLimitClampsFutureTimestampsOnBackwardClockStep(t *testing.T) {
	e := newEnv(t)
	n := 0
	for range pushPerHourMost / pushItemsMost {
		batch := make([]PushItem, pushItemsMost)
		for i := range batch {
			n++
			batch[i] = PushItem{Key: fmt.Sprint(n), Title: "x"}
		}
		e.push(phone, batch...)
	}

	// Step wall clock backward by 2 hours: existing charges must stay enforced (clamped to now),
	// with RetryAfter bounded to at most 1 hour instead of 3 hours.
	e.clock.advance(-2 * time.Hour)
	_, err := e.svc.Push(e.ctx, phone, PushRequest{Items: []PushItem{{Key: "immediately-after-step-back", Title: "x"}}})
	var se *Error
	if !errors.As(err, &se) || se.Code != CodeRateLimited {
		t.Fatalf("immediate push after backward step = %v, want CodeRateLimited", err)
	}
	if se.RetryAfter <= 0 || se.RetryAfter > time.Hour.Seconds() {
		t.Fatalf("RetryAfter after backward step = %v, want in (0, 3600]", se.RetryAfter)
	}

	// Once 1 hour elapses from the stepped-back clock, clamped entries expire cleanly (no multi-hour lockout).
	e.clock.advance(time.Hour)
	out, err := e.svc.Push(e.ctx, phone, PushRequest{Items: []PushItem{{Key: "after-hour-expiry", Title: "x"}}})
	if err != nil || out.New != 1 {
		t.Fatalf("push 1h after backward step = (%+v, %v), want 1 new item and nil err", out, err)
	}

	// After the hour passes, an empty push prunes and deletes the device's empty map entry.
	e.clock.advance(time.Hour)
	if _, err := e.svc.Push(e.ctx, phone, PushRequest{}); err != nil {
		t.Fatalf("empty push after expiry: %v", err)
	}
	e.svc.pushMu.Lock()
	_, kept := e.svc.pushed[phone.ID]
	e.svc.pushMu.Unlock()
	if kept {
		t.Fatal("expected empty pushed entry to be deleted after pruning")
	}
}

func TestPushFailedStoreDoesNotChargeHourlyQuota(t *testing.T) {
	base := NewMemStore()
	fs := &failingPushStore{MemStore: base}
	clock := &fakeClock{t: time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)}
	svc := New(Options{Store: fs, Connectors: &fakeConns{}, Clock: clock})

	// Fill 290 of 300 hourly slots.
	n := 0
	for range 14 {
		batch := make([]PushItem, 20)
		for i := range batch {
			n++
			batch[i] = PushItem{Key: fmt.Sprint(n), Title: "x"}
		}
		if _, err := svc.Push(context.Background(), phone, PushRequest{Items: batch}); err != nil {
			t.Fatalf("seed batch: %v", err)
		}
	}
	ten := make([]PushItem, 10)
	for i := range ten {
		n++
		ten[i] = PushItem{Key: fmt.Sprint(n), Title: "x"}
	}
	if _, err := svc.Push(context.Background(), phone, PushRequest{Items: ten}); err != nil {
		t.Fatalf("seed 10: %v", err)
	}

	// Failing SeenKeys and failing CommitRun must not consume the remaining 10 slots.
	fs.failSeen = errors.New("db temporarily unavailable")
	if _, err := svc.Push(context.Background(), phone, PushRequest{Items: ten}); err == nil {
		t.Fatal("expected SeenKeys error")
	}
	fs.failSeen = nil
	fs.failCommit = errors.New("commit failed")
	if _, err := svc.Push(context.Background(), phone, PushRequest{Items: ten}); err == nil {
		t.Fatal("expected CommitRun error")
	}
	fs.failCommit = nil

	// The remaining 10 slots must still be available once storage recovers.
	final := make([]PushItem, 10)
	for i := range final {
		n++
		final[i] = PushItem{Key: fmt.Sprint(n), Title: "x"}
	}
	out, err := svc.Push(context.Background(), phone, PushRequest{Items: final})
	if err != nil || out.New != 10 {
		t.Fatalf("push after transient store failures = (%+v, %v), want 10 new items", out, err)
	}
}

func TestRapidPushHourlyQuotaInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		fs := &failingPushStore{MemStore: NewMemStore()}
		clock := &fakeClock{t: time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)}
		svc := New(Options{Store: fs, Connectors: &fakeConns{}, Clock: clock})

		var expected []time.Time
		seq := 0
		steps := rapid.IntRange(5, 35).Draw(rt, "steps")
		for range steps {
			delta := time.Duration(rapid.IntRange(-7200, 3900).Draw(rt, "delta_sec")) * time.Second
			clock.advance(delta)
			now := clock.Now().UTC()

			count := rapid.IntRange(0, pushItemsMost).Draw(rt, "count")
			failCommit := rapid.Bool().Draw(rt, "fail_commit")
			if failCommit {
				fs.failCommit = errors.New("commit failed")
			} else {
				fs.failCommit = nil
			}
			items := make([]PushItem, count)
			for i := range items {
				seq++
				items[i] = PushItem{Key: fmt.Sprintf("k-%d", seq), Title: "x"}
			}

			// Independent oracle: expire entries older than 1h and clamp future entries to now.
			kept := expected[:0]
			for _, ts := range expected {
				if now.Sub(ts) >= time.Hour {
					continue
				}
				if ts.After(now) {
					ts = now
				}
				kept = append(kept, ts)
			}
			expected = kept

			_, err := svc.Push(context.Background(), phone, PushRequest{Items: items})
			if len(expected)+count > pushPerHourMost {
				var se *Error
				if !errors.As(err, &se) || se.Code != CodeRateLimited {
					rt.Fatalf("expected rate limit (have=%d, add=%d), got err=%v", len(expected), count, err)
				}
				if se.RetryAfter <= 0 || se.RetryAfter > time.Hour.Seconds() {
					rt.Fatalf("RetryAfter=%v out of (0, 3600]", se.RetryAfter)
				}
			} else if count > 0 && failCommit {
				if err == nil {
					rt.Fatal("expected commit failure")
				}
			} else {
				if err != nil {
					rt.Fatalf("unexpected push error: %v", err)
				}
				for range count {
					expected = append(expected, now)
				}
			}

			svc.pushMu.Lock()
			got, exists := svc.pushed[phone.ID]
			gotCopy := append([]time.Time(nil), got...)
			svc.pushMu.Unlock()
			if len(expected) == 0 && exists {
				rt.Fatalf("expected empty pushed entry to be deleted, got len=%d", len(gotCopy))
			}
			if len(gotCopy) != len(expected) {
				rt.Fatalf("pushed count = %d, oracle wants %d", len(gotCopy), len(expected))
			}
			for i, ts := range gotCopy {
				if ts.After(now) || now.Sub(ts) >= time.Hour {
					rt.Fatalf("pushed[%d]=%v out of (now-1h, now] (now=%v)", i, ts, now)
				}
				if i > 0 && ts.Before(gotCopy[i-1]) {
					rt.Fatalf("pushed timestamps not monotonic at %d: %v < %v", i, ts, gotCopy[i-1])
				}
			}
		}
	})
}
