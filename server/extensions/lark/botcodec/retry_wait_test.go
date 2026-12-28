package botcodec

import (
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestRetryWait(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
		status  int
		code    int
		window  time.Duration
		want    time.Duration
	}{
		{
			name:    "429 uses x-ogw-ratelimit-reset",
			headers: map[string]string{"X-Ogw-Ratelimit-Reset": "4"},
			status:  http.StatusTooManyRequests,
			want:    4 * time.Second,
		},
		{
			name:    "legacy 400 with 99991400 uses reset",
			headers: map[string]string{"X-Ogw-Ratelimit-Reset": "3"},
			status:  http.StatusBadRequest,
			code:    CodeRateLimited,
			want:    3 * time.Second,
		},
		{
			name:    "longer Retry-After wins over reset",
			headers: map[string]string{"Retry-After": "7", "X-Ogw-Ratelimit-Reset": "2"},
			status:  http.StatusTooManyRequests,
			want:    7 * time.Second,
		},
		{
			name:    "non-throttle 503 ignores reset",
			headers: map[string]string{"X-Ogw-Ratelimit-Reset": "20"},
			status:  http.StatusServiceUnavailable,
			want:    0,
		},
		{
			name:   "230020 enforces chat limit window",
			status: http.StatusBadRequest,
			code:   CodeChatRateLimited,
			window: time.Second,
			want:   time.Second,
		},
		{
			name:   "230049 does not force chat limit window",
			status: http.StatusBadRequest,
			code:   CodeMessageBeingSent,
			window: time.Second,
			want:   0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			for k, v := range tc.headers {
				h.Set(k, v)
			}
			if got := RetryWait(h, tc.status, tc.code, tc.window); got != tc.want {
				t.Fatalf("RetryWait = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRetryAfterDelayAt(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	future := now.Add(9 * time.Second).Format(http.TimeFormat)
	past := now.Add(-5 * time.Second).Format(http.TimeFormat)
	for _, tc := range []struct {
		in   string
		want time.Duration
	}{
		{" 5 ", 5 * time.Second},
		{"0", 0},
		{"-3", 0},
		{"9223372036", time.Duration(math.MaxInt64)},
		{"9223372037", time.Duration(math.MaxInt64)},
		{"99999999999999999999999999", time.Duration(math.MaxInt64)},
		{"-99999999999999999999999999", 0},
		{future, 9 * time.Second},
		{past, 0},
		{"not-a-date", 0},
	} {
		if got := RetryAfterDelayAt(tc.in, now); got != tc.want {
			t.Errorf("RetryAfterDelayAt(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestSafeTopLevelKeys(t *testing.T) {
	raw := json.RawMessage(`{"z":1,"a_key":2,"bad/key":3,"https://secret.example/token":4,"ok-key.1":5,"":6}`)
	got := SafeTopLevelKeys(raw)
	want := []string{"a_key", "ok-key.1", "z"}
	if !slices.Equal(got, want) {
		t.Fatalf("SafeTopLevelKeys = %v, want %v", got, want)
	}
	if SafeTopLevelKeys(json.RawMessage(`not json`)) != nil {
		t.Fatal("invalid JSON should return nil")
	}
}

func TestFlexJSONTypes(t *testing.T) {
	var out struct {
		Num    FlexInt64  `json:"num"`
		StrNum FlexInt64  `json:"str_num"`
		Float  FlexInt64  `json:"flt"`
		NullI  FlexInt64  `json:"null_i"`
		Str    FlexString `json:"str"`
		IntStr FlexString `json:"int_str"`
		IDStr  FlexID     `json:"id_str"`
		IDObj  FlexID     `json:"id_obj"`
	}
	raw := `{"num":42,"str_num":" 99 ","flt":7.9,"null_i":null,"str":" ok ","int_str":12,"id_str":" ou_1 ","id_obj":{"open_id":"ou_2"}}`
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	if out.Num.Int64() != 42 || out.StrNum.Int64() != 99 || out.Float.Int64() != 7 || out.NullI.Int64() != 0 {
		t.Fatalf("ints = (%d, %d, %d, %d)", out.Num.Int64(), out.StrNum.Int64(), out.Float.Int64(), out.NullI.Int64())
	}
	if out.Str.String() != "ok" || out.IntStr.String() != "12" {
		t.Fatalf("strings = (%q, %q)", out.Str.String(), out.IntStr.String())
	}
	if out.IDStr.String() != "ou_1" || out.IDObj.String() != "ou_2" {
		t.Fatalf("ids = (%q, %q)", out.IDStr.String(), out.IDObj.String())
	}
}

func TestWSEndpointAuthRejected(t *testing.T) {
	for _, code := range []int{1000040345, 10003, 10014, 99991660, 99991665} {
		if !WSEndpointAuthRejected(code) {
			t.Errorf("WSEndpointAuthRejected(%d) = false, want true", code)
		}
	}
	for _, code := range []int{math.MinInt, -1, 0, 200, 1000040343, CodeRateLimited, CodeMonthlyQuotaExceeded, math.MaxInt} {
		if WSEndpointAuthRejected(code) {
			t.Errorf("WSEndpointAuthRejected(%d) = true, want false", code)
		}
	}
}

func TestClampWSReconnectPolicy(t *testing.T) {
	cases := []struct {
		intervalSec, nonceSec int
		wantInterval          time.Duration
		wantNonce             time.Duration
	}{
		{math.MinInt, math.MinInt, 0, 0},
		{-10, -5, 0, 0},
		{0, 0, 0, 0},
		{1, 1, WSMinReconnectInterval, time.Second},
		{4, 30, WSMinReconnectInterval, 30 * time.Second},
		{5, 60, 5 * time.Second, WSMaxReconnectNonce},
		{120, 61, 120 * time.Second, WSMaxReconnectNonce},
		{600, 9999, WSMaxReconnectInterval, WSMaxReconnectNonce},
		{601, math.MaxInt, WSMaxReconnectInterval, WSMaxReconnectNonce},
		{math.MaxInt32, math.MaxInt32, WSMaxReconnectInterval, WSMaxReconnectNonce},
		{math.MaxInt, math.MaxInt, WSMaxReconnectInterval, WSMaxReconnectNonce},
	}
	for _, tc := range cases {
		gotInterval, gotNonce := ClampWSReconnectPolicy(tc.intervalSec, tc.nonceSec)
		if gotInterval != tc.wantInterval || gotNonce != tc.wantNonce {
			t.Errorf("ClampWSReconnectPolicy(%d, %d) = (%s, %s), want (%s, %s)",
				tc.intervalSec, tc.nonceSec, gotInterval, gotNonce, tc.wantInterval, tc.wantNonce)
		}
	}
}

func TestWSReconnectDelay(t *testing.T) {
	half := func(n int64) int64 { return n / 2 }
	t.Run("default local backoff uses 1s jitter window", func(t *testing.T) {
		var gotN int64
		got := WSReconnectDelay(2*time.Second, 0, 0, 0, 0, func(n int64) int64 {
			gotN = n
			return n / 2
		})
		if gotN != int64(time.Second) {
			t.Fatalf("jitter window = %v, want 1s", time.Duration(gotN))
		}
		if got != 2500*time.Millisecond {
			t.Fatalf("WSReconnectDelay = %s, want 2.5s", got)
		}
	})

	t.Run("server reconnect policy overrides short backoff", func(t *testing.T) {
		got := WSReconnectDelay(2*time.Second, 30*time.Second, 20*time.Second, 0, 0, half)
		if got != 40*time.Second {
			t.Fatalf("WSReconnectDelay = %s, want 40s", got)
		}
	})

	t.Run("server interval with zero nonce adds no default jitter", func(t *testing.T) {
		got := WSReconnectDelay(2*time.Second, 30*time.Second, 0, 0, 0, half)
		if got != 30*time.Second {
			t.Fatalf("WSReconnectDelay = %s, want 30s", got)
		}
	})

	t.Run("429 Retry-After and X-Ogw-Ratelimit-Reset win and cap cleanly", func(t *testing.T) {
		h := http.Header{}
		h.Set("Retry-After", "45")
		h.Set("X-Ogw-Ratelimit-Reset", "20")
		wait := RetryWait(h, http.StatusTooManyRequests, 0, 0)
		if got := WSReconnectDelay(2*time.Second, 10*time.Second, 0, wait, 0, nil); got != 45*time.Second {
			t.Fatalf("WSReconnectDelay(429) = %s, want 45s", got)
		}

		huge := http.Header{}
		huge.Set("X-Ogw-Ratelimit-Reset", strconv.FormatInt(math.MaxInt64, 10))
		hugeWait := RetryWait(huge, http.StatusTooManyRequests, 0, 0)
		if hugeWait <= 0 {
			t.Fatalf("RetryWait overflowed on huge reset header: %s", hugeWait)
		}
		if got := WSReconnectDelay(2*time.Second, 0, 0, hugeWait, 0, nil); got != WSMaxRetryAfterWait {
			t.Fatalf("WSReconnectDelay(huge 429) = %s, want %s", got, WSMaxRetryAfterWait)
		}
	})

	t.Run("auth rejection enforces bounded 10m cooldown", func(t *testing.T) {
		for _, code := range []int{1000040345, 10003, 10014, 99991660, 99991665} {
			got := WSReconnectDelay(2*time.Second, 0, 0, 0, code, nil)
			if got != WSAuthRejectionCooldown {
				t.Fatalf("code %d: WSReconnectDelay = %s, want %s", code, got, WSAuthRejectionCooldown)
			}
		}
	})

	t.Run("extreme durations and adversarial randN never overflow or go negative", func(t *testing.T) {
		for _, rn := range []func(int64) int64{
			nil,
			func(int64) int64 { return math.MinInt64 },
			func(int64) int64 { return -1 },
			func(int64) int64 { return math.MaxInt64 },
		} {
			got := WSReconnectDelay(math.MaxInt64, math.MaxInt64, math.MaxInt64, math.MaxInt64, 1000040345, rn)
			if got < WSAuthRejectionCooldown || got > WSMaxReconnectDelay {
				t.Fatalf("WSReconnectDelay(max) = %s, outside [%s, %s]", got, WSAuthRejectionCooldown, WSMaxReconnectDelay)
			}
			gotMin := WSReconnectDelay(math.MinInt64, math.MinInt64, math.MinInt64, math.MinInt64, 0, rn)
			if gotMin < 0 || gotMin > time.Second {
				t.Fatalf("WSReconnectDelay(min) = %s, outside [0, 1s]", gotMin)
			}
		}
	})
}

func TestRapidClampWSReconnectPolicy(t *testing.T) {
	boundaries := []int{
		math.MinInt, -3600, -1, 0, 1,
		wsMinReconnectIntervalSec - 1, wsMinReconnectIntervalSec,
		wsMaxReconnectNonceSec, wsMaxReconnectNonceSec + 1,
		wsMaxReconnectIntervalSec, wsMaxReconnectIntervalSec + 1,
		math.MaxInt32, math.MaxInt,
		int(maxDurationSeconds), int(maxDurationSeconds) + 1,
	}
	rapid.Check(t, func(t *rapid.T) {
		drawSec := func(label string) int {
			switch rapid.IntRange(0, 2).Draw(t, label+"_kind") {
			case 0:
				return rapid.SampledFrom(boundaries).Draw(t, label+"_boundary")
			case 1:
				return rapid.IntRange(-120, 1200).Draw(t, label+"_small")
			default:
				return rapid.Int().Draw(t, label+"_any")
			}
		}
		intervalSec := drawSec("interval")
		nonceSec := drawSec("nonce")

		interval, nonce := ClampWSReconnectPolicy(intervalSec, nonceSec)
		if interval < 0 || nonce < 0 {
			t.Fatalf("negative clamped policy (%s, %s) for (%d, %d)", interval, nonce, intervalSec, nonceSec)
		}
		if intervalSec <= 0 {
			if interval != 0 {
				t.Fatalf("non-positive intervalSec %d gave %s, want 0", intervalSec, interval)
			}
		} else {
			if interval < WSMinReconnectInterval || interval > WSMaxReconnectInterval {
				t.Fatalf("intervalSec %d gave %s outside [%s, %s]", intervalSec, interval, WSMinReconnectInterval, WSMaxReconnectInterval)
			}
			if interval%time.Second != 0 {
				t.Fatalf("interval %s not whole seconds", interval)
			}
		}
		if nonceSec <= 0 {
			if nonce != 0 {
				t.Fatalf("non-positive nonceSec %d gave %s, want 0", nonceSec, nonce)
			}
		} else {
			if nonce < time.Second || nonce > WSMaxReconnectNonce {
				t.Fatalf("nonceSec %d gave %s outside [1s, %s]", nonceSec, nonce, WSMaxReconnectNonce)
			}
			if nonce%time.Second != 0 {
				t.Fatalf("nonce %s not whole seconds", nonce)
			}
		}
		if interval+nonce < 0 || interval+nonce > WSMaxReconnectDelay {
			t.Fatalf("sum %s out of bounds for (%d, %d)", interval+nonce, intervalSec, nonceSec)
		}
	})
}

func TestRapidWSReconnectDelay(t *testing.T) {
	durBoundaries := []time.Duration{
		math.MinInt64, -time.Hour, -1, 0, time.Millisecond, time.Second,
		5 * time.Second, time.Minute, 10 * time.Minute, time.Hour, math.MaxInt64,
	}
	authCodes := []int{1000040345, 10003, 10014, 99991660, 99991665}

	rapid.Check(t, func(t *rapid.T) {
		drawDur := func(label string) time.Duration {
			if rapid.Bool().Draw(t, label+"_boundary") {
				return rapid.SampledFrom(durBoundaries).Draw(t, label+"_b")
			}
			return time.Duration(rapid.Int64().Draw(t, label+"_i64"))
		}
		localBackoff := drawDur("localBackoff")
		serverInterval := drawDur("serverInterval")
		serverNonce := drawDur("serverNonce")

		var retryAfter time.Duration
		if rapid.Bool().Draw(t, "fromHeaders") {
			h := http.Header{}
			if rapid.Bool().Draw(t, "hasRetryAfter") {
				h.Set("Retry-After", strconv.FormatInt(rapid.Int64().Draw(t, "raSec"), 10))
			}
			if rapid.Bool().Draw(t, "hasReset") {
				h.Set("X-Ogw-Ratelimit-Reset", strconv.FormatInt(rapid.Int64().Draw(t, "resetSec"), 10))
			}
			status := rapid.SampledFrom([]int{http.StatusOK, http.StatusBadRequest, http.StatusTooManyRequests, http.StatusServiceUnavailable}).Draw(t, "status")
			retryAfter = RetryWait(h, status, 0, 0)
			if retryAfter < 0 {
				t.Fatalf("RetryWait returned negative duration %s", retryAfter)
			}
		} else {
			retryAfter = drawDur("retryAfter")
		}

		var code int
		switch rapid.IntRange(0, 2).Draw(t, "codeKind") {
		case 0:
			code = rapid.SampledFrom(authCodes).Draw(t, "authCode")
		case 1:
			code = rapid.SampledFrom([]int{0, CodeRateLimited, CodeMonthlyQuotaExceeded, 1000040343}).Draw(t, "knownCode")
		default:
			code = rapid.Int().Draw(t, "anyCode")
		}

		var randN func(int64) int64
		if rapid.Bool().Draw(t, "withRand") {
			raw := rapid.Int64().Draw(t, "randRaw")
			randN = func(int64) int64 { return raw }
		}

		got := WSReconnectDelay(localBackoff, serverInterval, serverNonce, retryAfter, code, randN)
		if got < 0 || got > WSMaxReconnectDelay {
			t.Fatalf("WSReconnectDelay = %s, outside [0, %s]", got, WSMaxReconnectDelay)
		}
		if WSEndpointAuthRejected(code) && got < WSAuthRejectionCooldown {
			t.Fatalf("auth rejection code %d returned %s < %s", code, got, WSAuthRejectionCooldown)
		}
		wantMin := max(
			clampDuration(localBackoff, 0, WSMaxReconnectInterval),
			clampDuration(serverInterval, 0, WSMaxReconnectInterval),
			clampDuration(retryAfter, 0, WSMaxRetryAfterWait),
		)
		if got < wantMin {
			t.Fatalf("WSReconnectDelay = %s < expected lower bound %s", got, wantMin)
		}
	})
}
