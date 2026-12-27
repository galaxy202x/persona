package updateprogram

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"
)

func TestCheckIntervalPolicy(t *testing.T) {
	for _, tc := range []struct {
		stored int
		want   time.Duration
	}{
		{0, 60 * time.Minute}, {4, 60 * time.Minute}, {1441, 60 * time.Minute},
		{5, 5 * time.Minute}, {15, 15 * time.Minute}, {1440, 24 * time.Hour},
	} {
		if got := CheckInterval(tc.stored); got != tc.want {
			t.Errorf("CheckInterval(%d) = %v, want %v", tc.stored, got, tc.want)
		}
	}
	if !ValidCheckInterval(5) || !ValidCheckInterval(1440) || ValidCheckInterval(0) || ValidCheckInterval(1441) {
		t.Fatal("validity bounds are not the closed [5, 1440] interval")
	}
	if got := EffectiveCheckIntervalMinutes(0); got != DefaultCheckIntervalMinutes {
		t.Fatalf("effective default = %d", got)
	}
}

func TestNextCheckDelay(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	last := now.Add(-10 * time.Minute)
	for _, tc := range []struct {
		name      string
		last      time.Time
		first     bool
		wantDelay time.Duration
		wantReset bool
	}{
		{name: "startup pending", first: true, wantReset: false},
		{name: "no completed check", last: time.Time{}, wantDelay: 15 * time.Minute, wantReset: true},
		{name: "remaining after last check", last: last, wantDelay: 5 * time.Minute, wantReset: true},
		{name: "overdue checks now", last: now.Add(-20 * time.Minute), wantDelay: 0, wantReset: true},
		{name: "backward clock step bounded to interval", last: now.Add(2 * time.Hour), wantDelay: 15 * time.Minute, wantReset: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, reset := NextCheckDelay(15*time.Minute, tc.last, tc.first, now)
			if got != tc.wantDelay || reset != tc.wantReset {
				t.Fatalf("NextCheckDelay = %v, %v; want %v, %v", got, reset, tc.wantDelay, tc.wantReset)
			}
		})
	}
	if got, reset := NextCheckDelay(-5*time.Minute, time.Time{}, false, now); got != 0 || !reset {
		t.Fatalf("NextCheckDelay(negative interval) = %v, %v; want 0, true", got, reset)
	}
}

func TestRapidNextCheckDelayBounds(t *testing.T) {
	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	rapid.Check(t, func(rt *rapid.T) {
		interval := time.Duration(rapid.IntRange(-600, 86400).Draw(rt, "interval_sec")) * time.Second
		firstCheck := rapid.Bool().Draw(rt, "first_check")
		hasLast := rapid.Bool().Draw(rt, "has_last")
		var lastCheck time.Time
		if hasLast {
			offset := time.Duration(rapid.IntRange(-7200, 7200).Draw(rt, "last_offset_sec")) * time.Second
			lastCheck = base.Add(offset)
		}

		delay, reset := NextCheckDelay(interval, lastCheck, firstCheck, base)
		if firstCheck && lastCheck.IsZero() {
			if delay != 0 || reset {
				rt.Fatalf("startup pending: got (%v, %v), want (0, false)", delay, reset)
			}
			return
		}
		if !reset {
			rt.Fatalf("expected reset=true when first=%v last=%v", firstCheck, lastCheck)
		}
		maxDelay := max(interval, time.Duration(0))
		if delay < 0 || delay > maxDelay {
			rt.Fatalf("delay=%v out of [0, %v] (interval=%v last=%v now=%v)", delay, maxDelay, interval, lastCheck, base)
		}
		if lastCheck.IsZero() || base.Before(lastCheck) {
			if delay != maxDelay {
				rt.Fatalf("expected full bounded interval %v, got %v", maxDelay, delay)
			}
			return
		}
		want := max(interval-base.Sub(lastCheck), time.Duration(0))
		if delay != want {
			rt.Fatalf("delay=%v, want %v", delay, want)
		}
	})
}

func TestCheckIntervalJSONContract(t *testing.T) {
	var body SettingsBody
	if err := json.Unmarshal([]byte(`{"check_interval_minutes":15}`), &body); err != nil {
		t.Fatal(err)
	}
	if body.CheckIntervalMinutes == nil || *body.CheckIntervalMinutes != 15 {
		t.Fatalf("decoded body: %+v", body.CheckIntervalMinutes)
	}
	raw, err := json.Marshal(Settings{CheckIntervalMinutes: 15})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) == "" || !json.Valid(raw) || !containsJSONKey(raw, "check_interval_minutes") {
		t.Fatalf("settings JSON lacks the interval: %s", raw)
	}
	raw, err = json.Marshal(StatusView{CheckIntervalMinutes: 60})
	if err != nil {
		t.Fatal(err)
	}
	if !containsJSONKey(raw, "check_interval_minutes") {
		t.Fatalf("status JSON lacks the effective interval: %s", raw)
	}
}

func containsJSONKey(raw []byte, key string) bool {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return false
	}
	_, ok := object[key]
	return ok
}

func TestCheckTimerWakeReschedules(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var mu sync.Mutex
		interval, lastCheck := time.Hour, time.Time{}
		state := func() (time.Duration, time.Time) {
			mu.Lock()
			defer mu.Unlock()
			return interval, lastCheck
		}
		timer, wake := NewCheckTimer(), make(chan struct{}, 1)
		start := time.Now()
		if !timer.Wait(ctx, wake, time.Minute, state) || !time.Now().Equal(start.Add(time.Minute)) {
			t.Fatalf("first wait did not last one minute: %v", time.Now())
		}
		checkedAt := time.Now()
		mu.Lock()
		lastCheck = checkedAt
		mu.Unlock()

		returned := make(chan bool, 1)
		go func() { returned <- timer.Wait(ctx, wake, time.Minute, state) }()
		synctest.Wait()
		mu.Lock()
		interval = 5 * time.Minute
		mu.Unlock()
		wake <- struct{}{}

		select {
		case ok := <-returned:
			if !ok {
				t.Fatal("wait ended with context canceled")
			}
			if want := checkedAt.Add(5 * time.Minute); !time.Now().Equal(want) {
				t.Fatalf("woke at %v, want the recomputed deadline %v", time.Now(), want)
			}
		case <-time.After(10 * time.Minute):
			t.Fatal("interval wake did not reschedule the timer")
		}
	})
}
