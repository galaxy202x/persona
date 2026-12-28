package remoteimage

import (
	"context"
	"net/http"
	"runtime"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestDoHPartialFailureFailsClosedAndServiceChangeInvalidatesCache(t *testing.T) {
	t.Run("AAAAFailureAfterPublicAMustRefuse", func(t *testing.T) {
		r, _ := dohRig(t, func(_ string, kind int) (int, any) {
			if kind == 1 {
				return http.StatusOK, dohAnswer(1, publicIP)
			}
			// AAAA query fails (503): must fail closed instead of trusting partial A answer.
			return http.StatusServiceUnavailable, map[string]any{}
		})
		if _, err := r.f.Get(t.Context(), "phone", "http://img.test/a.png", 256); code(err) != CodeNotAllowed {
			t.Fatalf("partial AAAA 503 err = %v, want %s", err, CodeNotAllowed)
		}
		if r.hits.Load() != 0 || len(r.dialed) != 0 {
			t.Fatalf("partial AAAA failure still dialed %v (hits=%d)", r.dialed, r.hits.Load())
		}
	})

	t.Run("AFailureAfterPublicAAAAMustRefuse", func(t *testing.T) {
		r, _ := dohRig(t, func(_ string, kind int) (int, any) {
			if kind == 1 {
				return http.StatusOK, map[string]any{"Status": 2} // SERVFAIL
			}
			return http.StatusOK, dohAnswer(28, "2606:4700:4700::1111")
		})
		if _, err := r.f.Get(t.Context(), "phone", "http://img.test/a.png", 256); code(err) != CodeNotAllowed {
			t.Fatalf("partial A SERVFAIL err = %v, want %s", err, CodeNotAllowed)
		}
		if r.hits.Load() != 0 || len(r.dialed) != 0 {
			t.Fatalf("partial A failure still dialed %v (hits=%d)", r.dialed, r.hits.Load())
		}
	})

	t.Run("DoHServiceChangeDoesNotReusePreviousResolverCache", func(t *testing.T) {
		now := time.Unix(1_700_000_000, 0)
		r1, asked1 := dohRig(t, func(_ string, kind int) (int, any) {
			if kind == 1 {
				return http.StatusOK, dohAnswer(1, publicIP)
			}
			return http.StatusOK, map[string]any{"Status": 0}
		})
		r1.f.o.now = func() time.Time { return now }

		// Second DoH resolver answers a private address for the same host.
		r2, asked2 := dohRig(t, func(_ string, kind int) (int, any) {
			if kind == 1 {
				return http.StatusOK, dohAnswer(1, privateIP)
			}
			return http.StatusOK, map[string]any{"Status": 0}
		})
		service2 := r2.f.o.DoH()

		if _, err := r1.f.realAddrs(t.Context(), "Img.Test"); err != nil {
			t.Fatalf("first resolver realAddrs: %v", err)
		}
		if asked1.Load() != 2 {
			t.Fatalf("resolver1 asked = %d, want 2", asked1.Load())
		}
		// Case-normalized host hits cache on same resolver.
		if _, err := r1.f.realAddrs(t.Context(), "img.test."); err != nil {
			t.Fatalf("cached lowercase realAddrs: %v", err)
		}
		if asked1.Load() != 2 {
			t.Fatalf("case/trailing-dot variant triggered extra DoH query: %d", asked1.Load())
		}
		// Switching resolver must consult service2 rather than reusing service1's cached answer.
		r1.f.o.DoH = func() string { return service2 }
		ips, err := r1.f.realAddrs(t.Context(), "img.test")
		if err != nil {
			t.Fatalf("second resolver realAddrs: %v", err)
		}
		if asked2.Load() != 2 || len(ips) != 1 || ips[0].IP.String() != privateIP {
			t.Fatalf("resolver switch reused stale cache: asked2=%d ips=%v", asked2.Load(), ips)
		}
	})
}

func TestRateLimitedCallerDoesNotPoisonHealthySingleflightWaiter(t *testing.T) {
	t.Run("SameSizeSingleflight", func(t *testing.T) {
		r := newRig(t, map[string]string{"img.test": publicIP}, serve(pngBytes(t, 8, 8, false), "image/png"))
		now := time.Unix(1_700_000_000, 0)
		r.f.o.now = func() time.Time { return now }
		r.f.limits = newLimiter(1, time.Minute, r.f.o.now)

		// Exhaust callerA's rate limit.
		if _, ok := r.f.limits.take("callerA"); !ok {
			t.Fatal("initial callerA token should succeed")
		}

		// Pre-seed an in-flight call owned by callerA, wait until callerB joins, then fail it with CodeRateLimited.
		out := inSub("", key(r.f.version(), "out", "256", "http://img.test/shared.png"))
		c := &call{done: make(chan struct{}), caller: "callerA"}
		r.f.mu.Lock()
		r.f.calls[out] = c
		r.f.mu.Unlock()

		var wg sync.WaitGroup
		var imgB *Image
		var errB error
		entered := make(chan struct{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			close(entered)
			imgB, errB = r.f.Get(t.Context(), "callerB", "http://img.test/shared.png", 256)
		}()
		<-entered
		for range 100 {
			runtime.Gosched()
		}
		c.err = &Error{Code: CodeRateLimited, Status: http.StatusTooManyRequests, Detail: "too many images fetched", RetryAfter: time.Second}
		r.f.mu.Lock()
		delete(r.f.calls, out)
		r.f.mu.Unlock()
		close(c.done)
		wg.Wait()

		if errB != nil || imgB == nil {
			t.Fatalf("healthy callerB was poisoned by callerA's rate limit: img=%v err=%v", imgB, errB)
		}
	})

	t.Run("DifferentSizeSharedSourceSingleflight", func(t *testing.T) {
		r := newRig(t, map[string]string{"img.test": publicIP}, serve(pngBytes(t, 8, 8, false), "image/png"))
		now := time.Unix(1_700_000_000, 0)
		r.f.o.now = func() time.Time { return now }
		r.f.limits = newLimiter(1, time.Minute, r.f.o.now)

		outB := inSub("", key(r.f.version(), "out", "512", "http://img.test/multi-size.png"))
		srcKey := inSub("", key(r.f.version(), "src", "http://img.test/multi-size.png"))
		sc := &call{done: make(chan struct{}), caller: "callerA"}
		r.f.mu.Lock()
		r.f.sources[srcKey] = sc
		r.f.mu.Unlock()

		var wg sync.WaitGroup
		var imgB *Image
		var errB error
		wg.Add(1)
		go func() {
			defer wg.Done()
			imgB, errB = r.f.Get(t.Context(), "callerB", "http://img.test/multi-size.png", 512)
		}()
		// Wait deterministically until callerB has entered f.calls[outB].
		for {
			r.f.mu.Lock()
			_, registered := r.f.calls[outB]
			r.f.mu.Unlock()
			if registered {
				break
			}
			runtime.Gosched()
		}
		sc.err = &Error{Code: CodeRateLimited, Status: http.StatusTooManyRequests, Detail: "too many images fetched", RetryAfter: time.Second}
		r.f.mu.Lock()
		delete(r.f.sources, srcKey)
		r.f.mu.Unlock()
		close(sc.done)
		wg.Wait()

		if errB != nil || imgB == nil {
			t.Fatalf("healthy callerB joining source singleflight was poisoned by callerA's rate limit: img=%v err=%v", imgB, errB)
		}
	})
}

func TestDoHFailClosedAndRateLimitIsolationProperty(t *testing.T) {
	png := pngBytes(t, 4, 4, false)
	rapid.Check(t, func(rt *rapid.T) {
		aFail := rapid.Bool().Draw(rt, "aFail")
		aaaaFail := rapid.Bool().Draw(rt, "aaaaFail")
		aHasIP := rapid.Bool().Draw(rt, "aHasIP")
		aaaaHasIP := rapid.Bool().Draw(rt, "aaaaHasIP")

		r, _ := dohRig(t, func(_ string, kind int) (int, any) {
			if kind == 1 {
				if aFail {
					return http.StatusBadGateway, map[string]any{}
				}
				if aHasIP {
					return http.StatusOK, dohAnswer(1, publicIP)
				}
				return http.StatusOK, map[string]any{"Status": 0}
			}
			if aaaaFail {
				return http.StatusOK, map[string]any{"Status": 2}
			}
			if aaaaHasIP {
				return http.StatusOK, dohAnswer(28, "2606:4700:4700::1111")
			}
			return http.StatusOK, map[string]any{"Status": 0}
		})
		_, err := r.f.realAddrs(context.Background(), "prop.test")
		wantOK := !aFail && !aaaaFail && (aHasIP || aaaaHasIP)
		if (err == nil) != wantOK {
			rt.Fatalf("realAddrs(aFail=%v aaaaFail=%v aHasIP=%v aaaaHasIP=%v) err=%v wantOK=%v", aFail, aaaaFail, aHasIP, aaaaHasIP, err, wantOK)
		}

		// Rate-limited leader failing on singleflight (calls or sources) must never fail a distinct healthy waiter.
		r2 := newRig(t, map[string]string{"img.test": publicIP}, serve(png, "image/png"))
		now := time.Unix(1_700_000_000, 0)
		r2.f.o.now = func() time.Time { return now }
		r2.f.limits = newLimiter(1, time.Minute, r2.f.o.now)
		_, _ = r2.f.limits.take("limited")

		sameCaller := rapid.Bool().Draw(rt, "sameCaller")
		waiter := "healthy"
		if sameCaller {
			waiter = "limited"
		}
		atSource := rapid.Bool().Draw(rt, "atSource")
		rawURL := "http://img.test/prop.png"
		size := rapid.SampledFrom([]int{256, 512}).Draw(rt, "size")
		outKey := inSub("", key(r2.f.version(), "out", "256", rawURL))
		if size == 512 {
			outKey = inSub("", key(r2.f.version(), "out", "512", rawURL))
		}
		srcKey := inSub("", key(r2.f.version(), "src", rawURL))

		leader := &call{done: make(chan struct{}), caller: "limited"}
		r2.f.mu.Lock()
		if atSource {
			r2.f.sources[srcKey] = leader
		} else {
			r2.f.calls[outKey] = leader
		}
		r2.f.mu.Unlock()

		var wg sync.WaitGroup
		var gotErr error
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, gotErr = r2.f.Get(context.Background(), waiter, rawURL, size)
		}()
		for range 100 {
			runtime.Gosched()
		}
		leader.err = &Error{Code: CodeRateLimited, Status: http.StatusTooManyRequests, Detail: "too many images fetched", RetryAfter: time.Second}
		r2.f.mu.Lock()
		if atSource {
			delete(r2.f.sources, srcKey)
		} else {
			delete(r2.f.calls, outKey)
		}
		r2.f.mu.Unlock()
		close(leader.done)
		wg.Wait()

		if sameCaller {
			if code(gotErr) != CodeRateLimited {
				rt.Fatalf("same limited caller err = %v, want %s", gotErr, CodeRateLimited)
			}
		} else if gotErr != nil {
			rt.Fatalf("healthy waiter failed after limited leader (atSource=%v): %v", atSource, gotErr)
		}
	})
}
