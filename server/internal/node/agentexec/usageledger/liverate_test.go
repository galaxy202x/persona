package usageledger

import (
	"context"
	"encoding/json"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tokenuse"
	"pgregory.net/rapid"
)

// A fixed five-second-aligned clock.
var liveBase = time.Unix(1_800_000_000, 0) // divisible by 5

func liveNanos(sec int64) int64 { return sec * int64(time.Second) }

func newTestLive(t *testing.T, now time.Time) (*LiveRate, *time.Time) {
	t.Helper()
	clock := now
	l := newLiveRateAt(func() time.Time { return clock })
	return l, &clock
}

func TestLiveRateBucketAlignment(t *testing.T) {
	now := liveBase
	l, _ := newTestLive(t, now)
	// T-4 and T-5 both land in the bucket starting T-5; T-6 lands in T-10.
	l.observe(liveNanos(now.Unix()-4), "m", "claude", "s1", 10, true)
	l.observe(liveNanos(now.Unix()-5), "m", "claude", "s1", 20, true)
	l.observe(liveNanos(now.Unix()-6), "m", "claude", "s2", 7, false)

	if got := l.buckets[now.Unix()-5]; got == nil {
		t.Fatalf("missing bucket %d", now.Unix()-5)
	} else if got.out != 30 || got.req != 2 || len(got.sessions) != 1 {
		t.Fatalf("unexpected T-5 bucket %+v", got)
	}
	older := l.buckets[now.Unix()-10]
	if older == nil || older.out != 7 || older.req != 0 || len(older.sessions) != 1 {
		t.Fatalf("unexpected T-10 bucket %+v", older)
	}
}

func TestLiveRateSnapshotMetrics(t *testing.T) {
	now := liveBase
	l, _ := newTestLive(t, now)
	// Latest complete bucket T-5: 100 output tokens, 2 requests, 2 sessions.
	l.observe(liveNanos(now.Unix()-4), "claude", "claude", "s1", 60, true)
	l.observe(liveNanos(now.Unix()-3), "codex", "codex", "s2", 40, true)
	// Bucket T-10 (also inside the 180s window): 50 tokens, 1 request.
	l.observe(liveNanos(now.Unix()-9), "claude", "claude", "s1", 50, true)

	rep := l.Snapshot(now, proto.LiveRateWindowDefaultSeconds)
	if rep.WindowSeconds != 180 || rep.BucketSeconds != 5 {
		t.Fatalf("bad window meta %+v", rep)
	}
	if rep.SeriesStartedAt != now.Unix()-180 || rep.SeriesEndedAt != now.Unix() {
		t.Fatalf("bad series span %d..%d", rep.SeriesStartedAt, rep.SeriesEndedAt)
	}
	if len(rep.Points) != 36 || len(rep.RPMPoints) != 36 || len(rep.Sessions) != 36 {
		t.Fatalf("series must have 36 points, got %d/%d/%d", len(rep.Points), len(rep.RPMPoints), len(rep.Sessions))
	}
	// Latest bucket: 100/5 = 20 TPS.
	if rep.LatestTPS != 20 {
		t.Fatalf("latest_tps = %v, want 20", rep.LatestTPS)
	}
	// Window output 150 over 180s => 0.8333 TPS; TPM = 50.
	if abs(rep.AvgTPS-150.0/180.0) > 1e-9 {
		t.Fatalf("avg_tps = %v", rep.AvgTPS)
	}
	if abs(rep.TPM-50.0) > 1e-9 {
		t.Fatalf("tpm = %v, want 50", rep.TPM)
	}
	// Trailing 60s = buckets T-60..T-5 (12 buckets): requests at T-10 and T-5 = 3.
	if rep.LatestRPM != 3 {
		t.Fatalf("latest_rpm = %v, want 3", rep.LatestRPM)
	}
	// Window requests 3 over 3 minutes => 1 RPM.
	if abs(rep.AvgRPM-1) > 1e-9 {
		t.Fatalf("avg_rpm = %v, want 1", rep.AvgRPM)
	}
	if rep.ActiveSessions != 2 {
		t.Fatalf("active_sessions = %d, want 2", rep.ActiveSessions)
	}
	if rep.State != "live" || rep.Basis != "output" {
		t.Fatalf("state/basis = %q/%q", rep.State, rep.Basis)
	}
	// The last series point is the T-5 bucket: 20 TPS, 24 RPM (2 req / 5s * 60).
	if rep.Points[35] != 20 || rep.RPMPoints[35] != 24 || rep.Sessions[35] != 2 {
		t.Fatalf("last series point %v/%v/%v", rep.Points[35], rep.RPMPoints[35], rep.Sessions[35])
	}
	// Model breakdown: claude 110 out / 2 req (60 at T-5 + 50 at T-10); codex 40 / 1.
	var models map[string]proto.LiveRateBreakdown
	for _, b := range rep.Models {
		if models == nil {
			models = map[string]proto.LiveRateBreakdown{}
		}
		models[b.Name] = b
	}
	if models["claude"].Output != 110 || models["claude"].Requests != 2 {
		t.Fatalf("claude breakdown %+v", models["claude"])
	}
	if models["codex"].Output != 40 || models["codex"].Requests != 1 {
		t.Fatalf("codex breakdown %+v", models["codex"])
	}
	// Empty launcher is named "-".
	var launchers map[string]proto.LiveRateBreakdown
	for _, b := range rep.Launchers {
		if launchers == nil {
			launchers = map[string]proto.LiveRateBreakdown{}
		}
		launchers[b.Name] = b
	}
	if launchers["claude"].Output != 110 {
		t.Fatalf("claude launcher breakdown %+v", launchers["claude"])
	}
}

func TestLiveRateWindowValidation(t *testing.T) {
	cases := []struct {
		in   int
		want int
		ok   bool
	}{
		{0, 180, true},
		{180, 180, true},
		{300, 300, true}, // any 5s multiple in range
		{1800, 1800, true},
		{175, 0, false}, // off grid
		{170, 0, false}, // below min
		{1805, 0, false},
		{1801, 0, false}, // off grid above max? 1801 > max anyway
		{2000, 0, false},
	}
	for _, c := range cases {
		got, ok := liveWindow(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Fatalf("liveWindow(%d) = %d,%v want %d,%v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestLiveRateIdleExpiry(t *testing.T) {
	now := liveBase
	l, clock := newTestLive(t, now)
	l.observe(liveNanos(now.Unix()-4), "m", "claude", "s1", 10, true)

	// Within the fresh window: live.
	if rep := l.Snapshot(now.Add(10*time.Second), 180); rep.State != "live" {
		t.Fatalf("expected live after 10s, got %q", rep.State)
	}
	// Past the 15s freshness threshold: idle.
	if rep := l.Snapshot(now.Add(20*time.Second), 180); rep.State != "idle" {
		t.Fatalf("expected idle after 20s, got %q", rep.State)
	}
	// Advance beyond retention: the bucket is pruned and the ring empties.
	*clock = now.Add(31 * time.Minute)
	frame := l.drain(*clock)
	if frame != nil {
		t.Fatalf("expected no frame after retention, got %d buckets", len(frame.Buckets))
	}
	l.mu.Lock()
	if len(l.buckets) != 0 {
		l.mu.Unlock()
		t.Fatalf("buckets should be pruned, got %d", len(l.buckets))
	}
	l.mu.Unlock()
}

func TestLiveRateDrainFullThenDeltaAndSilence(t *testing.T) {
	now := liveBase
	l, _ := newTestLive(t, now)
	l.observe(liveNanos(now.Unix()-4), "m", "claude", "s1", 10, true)

	first := l.drain(now)
	if first == nil || !first.Full || len(first.Buckets) != 1 {
		t.Fatalf("first drain must be full with 1 bucket, got %+v", first)
	}
	if first.Buckets[0].Start != now.Unix()-5 || first.Buckets[0].Out != 10 || first.Buckets[0].Req != 1 {
		t.Fatalf("bad full bucket %+v", first.Buckets[0])
	}
	// No change: silent.
	if f := l.drain(now.Add(time.Second)); f != nil {
		t.Fatalf("expected silence with no changes, got %+v", f)
	}
	// New change: delta only, not full.
	l.observe(liveNanos(now.Unix()-3), "m", "claude", "s1", 5, false)
	second := l.drain(now.Add(2 * time.Second))
	if second == nil || second.Full || len(second.Buckets) != 1 {
		t.Fatalf("second drain must be one delta bucket, got %+v", second)
	}
	if second.Buckets[0].Out != 15 || second.Buckets[0].Req != 1 {
		t.Fatalf("delta bucket should carry whole value 15/1, got %+v", second.Buckets[0])
	}
}

func TestLiveRateOldRecordIgnored(t *testing.T) {
	now := liveBase
	l, _ := newTestLive(t, now)
	// A record 31 minutes old is outside retention and must not create a bucket.
	l.observe(liveNanos(now.Unix()-1860), "m", "claude", "s1", 100, true)
	l.mu.Lock()
	n := len(l.buckets)
	l.mu.Unlock()
	if n != 0 {
		t.Fatalf("old record created %d buckets", n)
	}
}

func TestMeterLiveDedupForkAndMore(t *testing.T) {
	now := liveBase
	m := NewMeter()
	m.Live = newLiveRate()
	cutoff := now.Add(-26 * time.Hour)
	uf := &File{}

	rec := func(key string, more bool, out int64, session string, at time.Time) tokenuse.Record {
		// Build through the documented zero value: tokenuse values are core
		// records, and the domain rule forbids composite literals outside core.
		var r tokenuse.Record
		r.TimeNanos = liveNanos(at.Unix())
		r.Agent = "claude"
		r.Session = session
		r.Model = "claude-opus"
		r.Key = key
		r.More = more
		r.Tokens.Output = out
		return r
	}
	// First request counted once.
	m.Add(uf, rec("k1", false, 10, "sess", now.Add(-4*time.Second)), cutoff)
	// A fork copy with the same key in another file is dropped.
	uf2 := &File{}
	m.Add(uf2, rec("k1", false, 999, "sess", now.Add(-4*time.Second)), cutoff)
	// More chunks of the same request add output but no request.
	m.Add(uf, rec("k1", true, 5, "sess", now.Add(-3*time.Second)), cutoff)
	m.Add(uf, rec("k1", true, 7, "sess", now.Add(-2*time.Second)), cutoff)

	rep := m.Live.Snapshot(now, 180)
	if rep.LatestTPS != 22/5.0 { // 10+5+7 = 22 output in the T-5 bucket
		t.Fatalf("latest_tps = %v, want 4.4", rep.LatestTPS)
	}
	if rep.LatestRPM != 1 {
		t.Fatalf("latest_rpm = %v, want 1 request after fork/More dedupe", rep.LatestRPM)
	}
	if rep.ActiveSessions != 1 {
		t.Fatalf("active_sessions = %d, want 1", rep.ActiveSessions)
	}
	// The minute ledger agrees: one request, 22 output.
	var bucket *proto.UsageReportBucket
	for _, b := range m.Buckets {
		bucket = b
	}
	if bucket == nil || bucket.Requests != 1 || bucket.Output != 22 {
		t.Fatalf("minute ledger mismatch: %+v", bucket)
	}
}

func TestMeterLiveTimestamplessMoreAttributedToRequest(t *testing.T) {
	now := liveBase
	m := NewMeter()
	m.Live = newLiveRate()
	cutoff := now.Add(-26 * time.Hour)
	uf := &File{}

	var req tokenuse.Record
	req.TimeNanos = liveNanos(now.Unix() - 4)
	req.Agent, req.Session, req.Model, req.Key = "claude", "sess", "claude-opus", "k1"
	req.Tokens.Output = 10
	m.Add(uf, req, cutoff)

	// A later More chunk that carries no timestamp (TimeNanos == 0) must still
	// land in the request's live bucket rather than be dropped as time zero.
	var more tokenuse.Record
	more.More = true
	more.Agent, more.Session, more.Model, more.Key = "claude", "sess", "claude-opus", "k1"
	more.Tokens.Output = 7
	m.Add(uf, more, cutoff)

	frame := m.Live.drain(now)
	if frame == nil || len(frame.Buckets) != 1 {
		t.Fatalf("want one full bucket, got %+v", frame)
	}
	b := frame.Buckets[0]
	if b.Start != now.Unix()-5 || b.Out != 17 || b.Req != 1 {
		t.Fatalf("timestamp-less More lost or mis-bucketed: %+v", b)
	}
}

func TestLiveRateConcurrentRace(t *testing.T) {
	now := liveBase
	l := newLiveRate()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				l.observe(liveNanos(now.Unix()-int64(i%300)), "m", "claude", "s", int64(i), i%3 == 0)
			}
		}(g)
	}
	wg.Wait()
	_ = l.Snapshot(now, 1800)
	_ = l.drain(now)
}

func abs(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

func TestLiveRateSnapshotInvalidWindowFallsBackWithoutNaN(t *testing.T) {
	now := liveBase
	l, _ := newTestLive(t, now)
	l.observe(liveNanos(now.Unix()-4), "claude", "claude", "s1", 50, true)

	for _, bad := range []int{-10, 5, 60, 175, 181, 1805, 9999} {
		rep := l.Snapshot(now, bad)
		if rep.WindowSeconds != proto.LiveRateWindowDefaultSeconds {
			t.Fatalf("Snapshot(%d).WindowSeconds = %d, want default %d", bad, rep.WindowSeconds, proto.LiveRateWindowDefaultSeconds)
		}
		if math.IsNaN(rep.AvgTPS) || math.IsInf(rep.AvgTPS, 0) ||
			math.IsNaN(rep.TPM) || math.IsInf(rep.TPM, 0) ||
			math.IsNaN(rep.AvgRPM) || math.IsInf(rep.AvgRPM, 0) {
			t.Fatalf("Snapshot(%d) produced non-finite rate: %+v", bad, rep)
		}
		if _, err := json.Marshal(rep); err != nil {
			t.Fatalf("Snapshot(%d) failed JSON marshal: %v", bad, err)
		}
	}
}

func TestLiveRateStateEmptyEarlyClockAndBackwardStep(t *testing.T) {
	// Empty ring at early Unix epoch must be idle, not live.
	empty := newLiveRate()
	if rep := empty.Snapshot(time.Unix(5, 0), 180); rep.State != proto.LiveRateStateIdle {
		t.Fatalf("empty ring at t=5 state = %q, want idle", rep.State)
	}

	// Backward wall-clock step before lastActiveStart must report idle, not stay stuck live.
	now := liveBase
	l, _ := newTestLive(t, now)
	l.observe(liveNanos(now.Unix()-4), "m", "claude", "s1", 10, true)
	if rep := l.Snapshot(now.Add(-time.Hour), 180); rep.State != proto.LiveRateStateIdle {
		t.Fatalf("backward clock step state = %q, want idle", rep.State)
	}
}

func TestAlignStartFloorsNegativeTimestamps(t *testing.T) {
	for _, tc := range []struct {
		sec  int64
		want int64
	}{
		{0, 0},
		{4, 0},
		{5, 5},
		{-1, -5},
		{-5, -5},
		{-6, -10},
	} {
		if got := alignStart(tc.sec); got != tc.want {
			t.Fatalf("alignStart(%d) = %d, want %d", tc.sec, got, tc.want)
		}
	}
}

func TestRapidLiveRateSnapshotAndAlignOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		sec := rapid.Int64Range(-1000, 1000).Draw(rt, "sec")
		a := alignStart(sec)
		if a%liveBucketSeconds != 0 || a > sec || sec-a >= liveBucketSeconds {
			rt.Fatalf("alignStart(%d) = %d violates floor invariant", sec, a)
		}

		now := liveBase
		l, _ := newTestLive(t, now)
		observed := rapid.Bool().Draw(rt, "observed")
		if observed {
			l.observe(liveNanos(now.Unix()-4), "m", "claude", "s1", rapid.Int64Range(0, 500).Draw(rt, "out"), true)
		}
		win := rapid.IntRange(-50, 2000).Draw(rt, "win")
		deltaSec := rapid.Int64Range(-3600, 3600).Draw(rt, "deltaSec")
		snapAt := now.Add(time.Duration(deltaSec) * time.Second)
		rep := l.Snapshot(snapAt, win)

		wantWin, ok := liveWindow(win)
		if !ok {
			wantWin = proto.LiveRateWindowDefaultSeconds
		}
		if rep.WindowSeconds != wantWin {
			rt.Fatalf("WindowSeconds = %d, want %d (in=%d)", rep.WindowSeconds, wantWin, win)
		}
		if math.IsNaN(rep.AvgTPS) || math.IsInf(rep.AvgTPS, 0) ||
			math.IsNaN(rep.TPM) || math.IsInf(rep.TPM, 0) ||
			math.IsNaN(rep.AvgRPM) || math.IsInf(rep.AvgRPM, 0) {
			rt.Fatalf("non-finite rates in snapshot: %+v", rep)
		}
		wantState := proto.LiveRateStateIdle
		if observed {
			lastStart := alignStart(now.Unix() - 4)
			age := snapAt.Unix() - lastStart
			if age >= 0 && age <= proto.LiveRateStateFreshSeconds {
				wantState = proto.LiveRateStateLive
			}
		}
		if rep.State != wantState {
			rt.Fatalf("State = %q, want %q (observed=%v delta=%d)", rep.State, wantState, observed, deltaSec)
		}
	})
}

func TestLiveRateBackwardClockRecoveryAndZeroValue(t *testing.T) {
	now := liveBase
	l, clock := newTestLive(t, now)
	l.observe(liveNanos(now.Unix()-4), "m", "claude", "s1", 10, true)

	// Clock jumps backward by 1 hour: without a new event it reports idle.
	*clock = now.Add(-time.Hour)
	if rep := l.Snapshot(*clock, 180); rep.State != proto.LiveRateStateIdle {
		t.Fatalf("before new event after backward step state = %q, want idle", rep.State)
	}
	// A fresh observation at the stepped-back time must recover State to live.
	l.observe(liveNanos(clock.Unix()-2), "m", "claude", "s1", 15, true)
	if rep := l.Snapshot(*clock, 180); rep.State != proto.LiveRateStateLive {
		t.Fatalf("after fresh event on backward clock state = %q, want live", rep.State)
	}

	// Zero-value and nil receivers must not panic.
	var zero LiveRate
	zero.observe(liveNanos(time.Now().Unix()-2), "m", "claude", "s1", 10, true)
	if f := zero.drain(time.Now()); f == nil || !f.Full {
		t.Fatalf("zero-value drain = %+v, want full frame", f)
	}
	if rep := zero.Snapshot(time.Now(), 180); rep.WindowSeconds != 180 {
		t.Fatalf("zero-value Snapshot window = %d, want 180", rep.WindowSeconds)
	}

	var nilLR *LiveRate
	nilLR.observe(liveNanos(now.Unix()), "m", "claude", "s1", 10, true)
	if f := nilLR.drain(now); f != nil {
		t.Fatalf("nil drain = %+v, want nil", f)
	}
	if rep := nilLR.Snapshot(now, 180); rep.State != proto.LiveRateStateIdle || rep.WindowSeconds != 180 {
		t.Fatalf("nil Snapshot = %+v, want idle/180", rep)
	}
}

func TestLimiterWaitEdgeCases(t *testing.T) {
	var nilLim *Limiter
	if err := nilLim.Wait(context.Background(), 100); err != nil {
		t.Fatalf("nil Limiter.Wait = %v", err)
	}
	for _, rate := range []float64{0, -1, math.NaN(), math.Inf(1), math.Inf(-1)} {
		l := &Limiter{Rate: rate, Start: time.Now()}
		if err := l.Wait(context.Background(), 1024); err != nil {
			t.Fatalf("Limiter(rate=%v).Wait = %v", rate, err)
		}
	}
	l := &Limiter{Rate: 1 << 20, Start: time.Now(), Read: 50}
	if err := l.Wait(nil, -100); err != nil {
		t.Fatalf("Limiter.Wait(nil ctx, -100) = %v", err)
	}
	if l.Read != 50 {
		t.Fatalf("negative n modified Read to %d, want 50", l.Read)
	}
}

func TestRapidLiveRateBackwardClockRecovery(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		jumpSec := rapid.Int64Range(60, 7200).Draw(rt, "jumpSec")
		ageSec := rapid.Int64Range(0, proto.LiveRateStateFreshSeconds).Draw(rt, "ageSec")
		now := liveBase
		l, clock := newTestLive(t, now)
		l.observe(liveNanos(now.Unix()-2), "m", "claude", "s1", 10, true)

		*clock = now.Add(-time.Duration(jumpSec) * time.Second)
		if rep := l.Snapshot(*clock, 180); rep.State != proto.LiveRateStateIdle {
			rt.Fatalf("before recovery expected idle, got %q", rep.State)
		}
		l.observe(liveNanos(clock.Unix()-ageSec), "m", "claude", "s1", 20, true)
		snapAt := *clock
		want := proto.LiveRateStateIdle
		if snapAt.Unix()-alignStart(clock.Unix()-ageSec) <= proto.LiveRateStateFreshSeconds {
			want = proto.LiveRateStateLive
		}
		if rep := l.Snapshot(snapAt, 180); rep.State != want {
			rt.Fatalf("after backward-clock observe state = %q, want %q (jump=%d age=%d)", rep.State, want, jumpSec, ageSec)
		}
	})
}
