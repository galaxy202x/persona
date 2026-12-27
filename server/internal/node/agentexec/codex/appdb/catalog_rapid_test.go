package appdb_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"pgregory.net/rapid"
)

var errCatalogBoom = errors.New("boom")

// TestRapidCatalogRefreshCadence drives appdb.Catalog with random clock,
// source-stamp, failure and expire sequences and checks every load against an
// independently written model of the cache decision. It also pins the strong
// invariant that two back-to-back Gets with no change between them never run
// the loader twice.
func TestRapidCatalogRefreshCadence(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "80")
	home := t.TempDir() // Catalog only refreshes absolute homes
	rapid.Check(t, func(rt *rapid.T) {
		ttl := time.Duration(rapid.Int64Range(1, 200).Draw(rt, "ttl-ms")) * time.Millisecond
		now := time.Unix(1_700_000_000, 0)

		var loads atomic.Int64
		var failOnce atomic.Bool
		var lastFailed atomic.Bool
		stampVal := ""
		if !rapid.Bool().Draw(rt, "start-empty-stamp") {
			stampVal = "sa"
		}
		var stampSeq int64

		cat := appdb.NewCatalog(ttl, func() time.Time { return now },
			func(context.Context, string) (appdb.Snapshot, error) {
				loads.Add(1)
				if failOnce.Swap(false) {
					lastFailed.Store(true)
					return appdb.Snapshot{}, errCatalogBoom
				}
				lastFailed.Store(false)
				return appdb.Snapshot{}, nil
			},
			func(string) string { return stampVal })

		// Independent model of the entry's last attempt.
		mLoaded := false
		mStamp := ""
		mAt := time.Time{}
		mErr := false
		var mLoads int64

		decision := func() bool {
			if !mLoaded || stampVal != mStamp {
				return true
			}
			if !mErr {
				return false
			}
			if mAt.IsZero() {
				return true
			}
			age := now.Sub(mAt)
			return age < 0 || age >= ttl
		}
		get := func() {
			wantLoad := decision()
			before := loads.Load()
			_, _ = cat.Get(context.Background(), home)
			gotLoad := loads.Load() == before+1
			if gotLoad != wantLoad {
				rt.Fatalf("load decision mismatch: got load=%v want=%v (loaded=%v stamp=%q mStamp=%q err=%v mAt=%v age=%v ttl=%v)",
					gotLoad, wantLoad, mLoaded, stampVal, mStamp, mErr, mAt, now.Sub(mAt), ttl)
			}
			if wantLoad {
				mLoaded = true
				mLoads++
				mStamp = stampVal
				mAt = now
				mErr = lastFailed.Load()
			}
			if loads.Load() != mLoads {
				rt.Fatalf("load count %d != model %d", loads.Load(), mLoads)
			}
		}

		steps := rapid.IntRange(20, 80).Draw(rt, "steps")
		for range steps {
			switch rapid.IntRange(0, 7).Draw(rt, "action") {
			case 0:
				now = now.Add(time.Duration(rapid.Int64Range(1, ttl.Milliseconds()*4+5).Draw(rt, "jump-ms")) * time.Millisecond)
			case 1:
				stampSeq++
				if rapid.Bool().Draw(rt, "empty-stamp") {
					stampVal = ""
				} else {
					stampVal = "s" + string(rune('a'+stampSeq%26))
				}
			case 2:
				failOnce.Store(true)
			case 3:
				cat.Expire(home)
				// Expire clears the attempt timestamp but keeps the error
				// verdict: a healthy entry still serves its snapshot, a failed
				// entry retries.
				mAt = time.Time{}
			case 4:
				get()
				// Back-to-back read with zero change must not load again.
				before := loads.Load()
				_, _ = cat.Get(context.Background(), home)
				if loads.Load() != before {
					rt.Fatal("back-to-back Get loaded twice with no change")
				}
				continue
			case 5:
				now = now.Add(time.Duration(rapid.Int64Range(0, 50).Draw(rt, "tiny-ms")) * time.Millisecond)
			case 6:
				// Backward wall-clock step (NTP / VM resume).
				now = now.Add(-time.Duration(rapid.Int64Range(1, ttl.Milliseconds()*3+5).Draw(rt, "back-ms")) * time.Millisecond)
			case 7:
				// Exact TTL boundary step (ttl-1ms, ttl, or ttl+1ms from last attempt when non-zero).
				if !mAt.IsZero() {
					delta := rapid.SampledFrom([]time.Duration{ttl - time.Millisecond, ttl, ttl + time.Millisecond}).Draw(rt, "boundary-delta")
					now = mAt.Add(delta)
				}
			}
			get()
		}
		if loads.Load() == 0 {
			rt.Fatal("catalog never loaded")
		}
	})
}
