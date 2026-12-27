package claude

import (
	"context"
	"runtime"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// heldReads stands in for the login shell: a read ends when the test answers it, or with its own context.
type heldReads struct {
	started atomic.Int32
	answers chan string
}

func holdReads(t *testing.T) *heldReads {
	r := &heldReads{answers: make(chan string)}
	t.Cleanup(func() { close(r.answers) }) // a failed test leaves no read behind
	return r
}

func (r *heldReads) read(ctx context.Context) string {
	r.started.Add(1)
	select {
	case v := <-r.answers:
		return v
	case <-ctx.Done():
		return ""
	}
}

// answer ends the read under way with v and waits until it is kept.
func (r *heldReads) answer(v string) {
	r.answers <- v
	synctest.Wait()
}

// wantReads waits until every goroutine is idle, then counts the reads started so far.
func (r *heldReads) wantReads(t *testing.T, want int32, when string) {
	t.Helper()
	synctest.Wait()
	if got := r.started.Load(); got != want {
		t.Fatalf("%s: %d reads started, want %d", when, got, want)
	}
}

func pass(d time.Duration) {
	time.Sleep(d) // sleep-ok: advances only the synctest virtual clock
}

func wantVersion(t *testing.T, got, want, when string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: version %q, want %q", when, got, want)
	}
}

// With a version known no call waits: up to 10 minutes nothing is read, then one read runs behind all the callers,
// and the end of the call that started it does not stop it.
func TestVersionCacheReturnsAStaleVersionWhileOneReadRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c VersionCache
		r := holdReads(t)
		c.Set("2.1.300")
		pass(10 * time.Minute)
		wantVersion(t, c.Get(t.Context(), r.read), "2.1.300", "at 10 minutes")
		r.wantReads(t, 0, "at 10 minutes")

		pass(time.Nanosecond)
		start, end := context.WithCancel(t.Context())
		wantVersion(t, c.Get(start, r.read), "2.1.300", "out of date") // a call that waited would never return
		end()
		for range 20 {
			wantVersion(t, c.Get(t.Context(), r.read), "2.1.300", "while it is read")
		}
		r.wantReads(t, 1, "after 21 calls")

		r.answer("2.1.322")
		wantVersion(t, c.Get(t.Context(), r.read), "2.1.322", "after the read")
		pass(versionFor)
		wantVersion(t, c.Get(t.Context(), r.read), "2.1.322", "10 minutes after the read")
		r.wantReads(t, 1, "10 minutes after the read")
		pass(time.Nanosecond)
		wantVersion(t, c.Get(t.Context(), r.read), "2.1.322", "out of date again")
		r.wantReads(t, 2, "out of date again")
	})
}

// A read that finds nothing says nothing about the version known: it stays, and is read again after a minute.
func TestVersionCacheKeepsTheVersionOverAFailedRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c VersionCache
		r := holdReads(t)
		c.Set("2.1.300")
		pass(versionFor + time.Nanosecond)
		c.Get(t.Context(), r.read)
		synctest.Wait()
		r.answer("")
		wantVersion(t, c.Cached(), "2.1.300", "after a failed read")
		pass(time.Minute)
		wantVersion(t, c.Get(t.Context(), r.read), "2.1.300", "a minute later")
		r.wantReads(t, 1, "a minute later")
		pass(time.Nanosecond)
		wantVersion(t, c.Get(t.Context(), r.read), "2.1.300", "after the minute")
		r.wantReads(t, 2, "after the minute")
		r.answer("2.1.322")
		wantVersion(t, c.Cached(), "2.1.322", "after the retry")
	})
}

// Callers with no version known wait for one read together. One that gives up, here the one that started it, gets
// nothing and takes nothing from the others.
func TestVersionCacheFirstReadIsShared(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c VersionCache
		r := holdReads(t)
		first, giveUp := context.WithCancel(t.Context())
		gone, got := make(chan string, 1), make(chan string, 9)
		go func() { gone <- c.Get(first, r.read) }()
		r.wantReads(t, 1, "the first call")
		for range cap(got) {
			go func() { got <- c.Get(t.Context(), r.read) }()
		}
		r.wantReads(t, 1, "ten calls")
		giveUp()
		wantVersion(t, <-gone, "", "the call that gave up")
		synctest.Wait()
		if len(got) != 0 {
			t.Fatalf("%d calls did not wait for the read", len(got))
		}
		r.answer("2.1.322")
		for range cap(got) {
			wantVersion(t, <-got, "2.1.322", "the calls that waited")
		}
		wantVersion(t, c.Get(t.Context(), r.read), "2.1.322", "the next call")
		r.wantReads(t, 1, "the next call")
	})
}

// A failed first read is not repeated by the calls of the same start, and not kept for 10 minutes either.
func TestVersionCacheRetriesAFailedFirstReadAfterAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c VersionCache
		r := holdReads(t)
		got := make(chan string, 1)
		go func() { got <- c.Get(t.Context(), r.read) }()
		synctest.Wait()
		r.answer("")
		wantVersion(t, <-got, "", "a failed first read")
		pass(versionRetry)
		wantVersion(t, c.Get(t.Context(), r.read), "", "a minute later")
		r.wantReads(t, 1, "a minute later")
		pass(time.Nanosecond)
		go func() { got <- c.Get(t.Context(), r.read) }()
		r.wantReads(t, 2, "after the minute")
		r.answer("2.1.322")
		wantVersion(t, <-got, "2.1.322", "after the retry")
	})
}

// node.info reads the version itself and sets it. What it found stands over a read that began before and ends after.
func TestVersionCacheSetStandsOverAnOlderRead(t *testing.T) {
	for _, late := range []string{"2.1.300", ""} {
		synctest.Test(t, func(t *testing.T) {
			var c VersionCache
			r := holdReads(t)
			c.Set("2.1.300")
			pass(versionFor + time.Nanosecond)
			c.Get(t.Context(), r.read)
			r.wantReads(t, 1, "out of date")
			wantVersion(t, c.Set("2.1.322"), "2.1.322", "what Set returns")
			r.answer(late)
			wantVersion(t, c.Cached(), "2.1.322", "after the older read")
			pass(versionFor)
			wantVersion(t, c.Get(t.Context(), r.read), "2.1.322", "10 minutes after Set")
			r.wantReads(t, 1, "10 minutes after Set")
		})
	}
}

// A node.info that could not read the version reports that, but the version known stays for the starts. It is read
// again after a minute, and a read already under way still counts.
func TestVersionCacheSetNothingKeepsTheVersion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c VersionCache
		r := holdReads(t)
		c.Set("2.1.300")
		wantVersion(t, c.Set(""), "", "what Set returns")
		pass(versionRetry)
		wantVersion(t, c.Get(t.Context(), r.read), "2.1.300", "a minute later")
		r.wantReads(t, 0, "a minute later")
		pass(time.Nanosecond)
		wantVersion(t, c.Get(t.Context(), r.read), "2.1.300", "after the minute")
		r.wantReads(t, 1, "after the minute")
		c.Set("")
		r.answer("2.1.322")
		wantVersion(t, c.Cached(), "2.1.322", "after the read under way")
	})
}

// Cached and Set do not wait for a read, a first one included.
func TestVersionCacheIsNotLockedWhileAReadRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c VersionCache
		r := holdReads(t)
		got := make(chan string, 1)
		go func() { got <- c.Get(t.Context(), r.read) }()
		r.wantReads(t, 1, "the first call")
		if !c.mu.TryLock() { // Cached would hang here
			t.Fatal("the lock is held while the version is read")
		}
		c.mu.Unlock()
		wantVersion(t, c.Cached(), "", "while the first read runs")
		c.Set("2.1.322")
		wantVersion(t, c.Cached(), "2.1.322", "set while the first read runs")
		r.answer("")
		wantVersion(t, <-got, "2.1.322", "the call that waited")
	})
}

// A node.info that could not read the version does not send the next caller past the first read, which is still under
// way: it would start without a version although one is about to be known.
func TestVersionCacheFirstReadIsSharedAfterSetNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c VersionCache
		r := holdReads(t)
		got := make(chan string, 2)
		go func() { got <- c.Get(t.Context(), r.read) }()
		r.wantReads(t, 1, "the first call")
		c.Set("")
		go func() { got <- c.Get(t.Context(), r.read) }()
		r.wantReads(t, 1, "the second call")
		if len(got) != 0 {
			t.Fatalf("a call got %q while the first read runs", <-got)
		}
		r.answer("2.1.322")
		wantVersion(t, <-got, "2.1.322", "one call")
		wantVersion(t, <-got, "2.1.322", "the other call")
	})
}

// Fresh returns a current version at once and waits for the read of one that is out of date, the one a Get started
// included. A caller that gives up gets nothing.
func TestVersionCacheFreshWaitsForAVersionOutOfDate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c VersionCache
		r := holdReads(t)
		c.Set("2.1.322")
		pass(versionFor)
		wantVersion(t, c.Fresh(t.Context(), r.read), "2.1.322", "at 10 minutes")
		pass(time.Nanosecond)
		wantVersion(t, c.Get(t.Context(), r.read), "2.1.322", "Get, out of date")
		got := make(chan string, 1)
		go func() { got <- c.Fresh(t.Context(), r.read) }()
		gone, giveUp := context.WithCancel(t.Context())
		giveUp()
		wantVersion(t, c.Fresh(gone, r.read), "", "a call that gave up")
		r.wantReads(t, 1, "Get and Fresh")
		if len(got) != 0 {
			t.Fatalf("Fresh returned %q before the read ended", <-got)
		}
		r.answer("2.0.9")
		wantVersion(t, <-got, "2.0.9", "Fresh")
	})
}

// A read that failed a moment ago does not make an old version current: Fresh reads again, Get waits out the minute.
// When Fresh's read finds none either, the version known is all there is.
func TestVersionCacheFreshReadsAgainAfterAFailedRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c VersionCache
		r := holdReads(t)
		c.Set("2.1.322")
		pass(versionFor + time.Nanosecond)
		got := make(chan string, 1)
		for i, answer := range []string{"", "2.0.9"} {
			go func() { got <- c.Fresh(t.Context(), r.read) }()
			r.wantReads(t, int32(i+1), "Fresh")
			r.answer(answer)
			wantVersion(t, <-got, []string{"2.1.322", "2.0.9"}[i], "Fresh")
			wantVersion(t, c.Get(t.Context(), r.read), c.Cached(), "Get")
			r.wantReads(t, int32(i+1), "Get")
		}
	})
}

// A read under way may find another version than the one that is still current: Fresh waits for it, Get does not.
func TestVersionCacheFreshJoinsAReadUnderWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c VersionCache
		r := holdReads(t)
		c.Set("2.1.322")
		c.Set("") // a node.info that could not read it: read again after a minute
		pass(versionRetry + time.Nanosecond)
		wantVersion(t, c.Get(t.Context(), r.read), "2.1.322", "Get, which starts the read")
		got := make(chan string, 1)
		go func() { got <- c.Fresh(t.Context(), r.read) }()
		r.wantReads(t, 1, "Get and Fresh")
		if len(got) != 0 {
			t.Fatalf("Fresh returned %q before the read ended", <-got)
		}
		wantVersion(t, c.Get(t.Context(), r.read), "2.1.322", "Get, while it is read")
		r.answer("2.0.9")
		wantVersion(t, <-got, "2.0.9", "Fresh")
	})
}

// A node.info that asked before a downgrade and answers after it is kept, but Fresh returns what its own read found.
func TestVersionCacheFreshReturnsWhatItsReadFound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c VersionCache
		r := holdReads(t)
		c.Set("2.1.322")
		pass(versionFor + time.Nanosecond)
		got := make(chan string, 1)
		go func() { got <- c.Fresh(t.Context(), r.read) }()
		r.wantReads(t, 1, "Fresh")
		c.Set("2.1.322")
		r.answer("2.0.9")
		wantVersion(t, <-got, "2.0.9", "Fresh")
		wantVersion(t, c.Cached(), "2.1.322", "after the overtaken read")
	})
}

func TestVersionCacheAbnormalExitDoesNotWedge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c VersionCache
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		wantVersion(t, c.Fresh(ctx, func(context.Context) string {
			runtime.Goexit()
			return ""
		}), "", "abnormally exited read")

		// A subsequent Fresh call must not be wedged behind the exited read.
		ctx2, cancel2 := context.WithTimeout(t.Context(), time.Second)
		defer cancel2()
		wantVersion(t, c.Fresh(ctx2, func(context.Context) string {
			return "2.1.400"
		}), "2.1.400", "recovery after abnormal exit")
	})
}

func TestVersionCacheNilReaderDoesNotSpawnOrPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c VersionCache
		wantVersion(t, c.Get(t.Context(), nil), "", "empty cache with nil reader")
		c.Set("2.1.300")
		pass(versionFor + time.Nanosecond)
		wantVersion(t, c.Get(t.Context(), nil), "2.1.300", "stale cache Get with nil reader")
		wantVersion(t, c.Fresh(t.Context(), nil), "2.1.300", "stale cache Fresh with nil reader")
	})
}
