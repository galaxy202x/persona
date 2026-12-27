package runtimereg

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func hex8(i int) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[i>>12&15], digits[i>>8&15], digits[i>>4&15], digits[i&15]})
}

// TestUnlistedSetValidationAndCap is the pure validation, deduplication and
// latest-wins cap rule moved from server/internal/node/runtimeunlisted_test.go.
func TestUnlistedSetValidationAndCap(t *testing.T) {
	const a, b = "5d510000-0000-4000-8000-00000000000a", "5d510000-0000-4000-8000-00000000000b"
	valid := func(s string) bool {
		return s != "" && !strings.ContainsAny(s, "/\\ ") && !strings.HasPrefix(s, ".")
	}
	if got := UnlistedSet(nil, valid); got != nil {
		t.Fatalf("none named: %v", got)
	}
	if got := UnlistedSet([]string{"", "../x", "has space"}, valid); got != nil {
		t.Fatalf("no id among them: %v", got)
	}
	if got := UnlistedSet([]string{a, "../x", a, b}, valid); len(got) != 2 || !got[a] || !got[b] {
		t.Fatalf("named %v", got)
	}
	many := make([]string, 0, unlistedMax+50)
	for i := range unlistedMax + 50 {
		many = append(many, "5d51"+hex8(i)+"-0000-4000-8000-000000000000")
	}
	// Too many: the last ones named are kept (a runtime names its latest last).
	if got := UnlistedSet(many, valid); len(got) != unlistedMax || got[many[0]] || !got[many[len(many)-1]] {
		t.Fatalf("kept %d of %d, the first %v, the last %v", len(got), len(many), got[many[0]], got[many[len(many)-1]])
	}
}

func TestUnlistedParseChangeAndRetention(t *testing.T) {
	valid := func(s string) bool { return s != "" && s != "bad" }

	for _, tc := range []struct {
		raw  string
		said bool
		want int
	}{
		{`{"unlisted_transcripts":[]}`, true, 0},
		{`{"unlisted_transcripts":["a","bad","b"]}`, true, 2},
		{`{}`, false, 0},
		{`{"unlisted_transcripts":null}`, false, 0},
		{`{"unlisted_transcripts":"x"}`, false, 0},
	} {
		set, said := ParseUnlistedTranscripts(json.RawMessage(tc.raw), valid)
		if said != tc.said || len(set) != tc.want {
			t.Fatalf("%s: got (len=%d, said=%v), want (len=%d, said=%v)", tc.raw, len(set), said, tc.want, tc.said)
		}
	}

	if SetChanged(map[string]bool{"a": true}, map[string]bool{"a": true}) {
		t.Fatal("identical sets reported changed")
	}
	if !SetChanged(map[string]bool{"a": true}, map[string]bool{"b": true}) {
		t.Fatal("different same-size sets reported unchanged")
	}
	if !SetChanged(map[string]bool{"a": true}, map[string]bool{"a": true, "b": true}) {
		t.Fatal("grown set reported unchanged")
	}

	now := time.Unix(1_700_000_000, 0).UTC()
	book := map[string]Unlisted{
		"live":    {Set: map[string]bool{"t1": true}},
		"recent":  {Set: map[string]bool{"t2": true}, Gone: now.Add(-UnlistedKeep + time.Minute)},
		"expired": {Set: map[string]bool{"t3": true}, Gone: now.Add(-UnlistedKeep - time.Second)},
	}
	if !Retained(book["live"], "t1", now) || !Retained(book["recent"], "t2", now) || Retained(book["expired"], "t3", now) {
		t.Fatal("unexpected Retained window behavior")
	}
	all := AllTranscripts(book, now)
	if len(all) != 2 || !all["t1"] || !all["t2"] || all["t3"] {
		t.Fatalf("AllTranscripts = %v, want {t1,t2}", all)
	}
	if _, still := book["expired"]; still {
		t.Fatal("AllTranscripts did not prune expired entry")
	}
}

func TestUnlistedBackwardClockStepExpires(t *testing.T) {
	gone := time.Unix(1_700_000_000, 0).UTC()
	earlierNow := gone.Add(-time.Second)

	live := Unlisted{Set: map[string]bool{"t-live": true}}
	future := Unlisted{Set: map[string]bool{"t-future": true}, Gone: gone}

	if !Retained(live, "t-live", earlierNow) {
		t.Fatal("connected runtime entry should remain retained")
	}
	if Retained(future, "t-future", earlierNow) {
		t.Fatal("Retained returned true on backward clock step")
	}

	book := map[string]Unlisted{
		"live":   live,
		"future": future,
	}
	all := AllTranscripts(book, earlierNow)
	if len(all) != 1 || !all["t-live"] || all["t-future"] {
		t.Fatalf("AllTranscripts on backward clock = %v, want {t-live}", all)
	}
	if _, still := book["future"]; still {
		t.Fatal("AllTranscripts did not prune future-Gone entry")
	}
}

func TestUnlistedAndCodexThreadsNilCallbackGuards(t *testing.T) {
	if got := UnlistedSet([]string{"a", "b"}, nil); got != nil {
		t.Fatalf("UnlistedSet(nil) = %v, want nil", got)
	}
	if got, said := ParseUnlistedTranscripts(json.RawMessage(`{"unlisted_transcripts":["a"]}`), nil); !said || got != nil {
		t.Fatalf("ParseUnlistedTranscripts(nil) = (%v, %v), want (nil, true)", got, said)
	}
	if got := ParseCodexThreads(json.RawMessage(`{"sessions":[{"session_id":"s1","codex_thread":"th1"}]}`), nil); got != nil {
		t.Fatalf("ParseCodexThreads(nil) = %v, want nil", got)
	}
}
