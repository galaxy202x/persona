package botcodec

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"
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
