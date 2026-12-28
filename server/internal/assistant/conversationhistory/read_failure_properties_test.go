package conversationhistory

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func TestPermanentReadRetryAfterProperties(t *testing.T) {
	const first = 5 * time.Minute
	const ceiling = 6 * time.Hour
	sawFirst, sawDouble, sawCeiling := false, false, false
	if got := PermanentReadRetryAfter(0); got != first {
		t.Fatalf("first retry = %s, want %s", got, first)
	}
	if got := PermanentReadRetryAfter(first + 5*time.Minute); got != 2*(first+5*time.Minute) {
		t.Fatalf("doubling retry = %s, want %s", got, 2*(first+5*time.Minute))
	}
	if got := PermanentReadRetryAfter(ceiling); got != ceiling {
		t.Fatalf("ceiling retry = %s, want %s", got, ceiling)
	}
	sawFirst, sawDouble, sawCeiling = true, true, true

	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.IntRange(0, 2).Draw(rt, "kind")
		var previous time.Duration
		switch kind {
		case 0:
			previous = time.Duration(rapid.Int64Range(-int64(time.Hour), int64(first)-1).Draw(rt, "first_previous"))
		case 1:
			previous = first + time.Duration(rapid.Int64Range(0, int64(ceiling/2-first)-1).Draw(rt, "double_previous"))
		default:
			previous = ceiling/2 + time.Duration(rapid.Int64Range(0, int64(6*time.Hour)).Draw(rt, "ceiling_previous"))
		}
		got := PermanentReadRetryAfter(previous)
		var want time.Duration
		switch {
		case previous < first:
			want = first
			sawFirst = true
		case previous >= ceiling/2:
			want = ceiling
			sawCeiling = true
		default:
			want = previous * 2
			sawDouble = true
		}
		if got != want {
			rt.Fatalf("PermanentReadRetryAfter(%s) = %s, want %s", previous, got, want)
		}
		if got < first || got > ceiling {
			rt.Fatalf("PermanentReadRetryAfter(%s) = %s outside [%s, %s]", previous, got, first, ceiling)
		}
		// A sequence starting from any value is nondecreasing.
		next := PermanentReadRetryAfter(got)
		if next < got {
			rt.Fatalf("retry sequence went backwards: %s -> %s", got, next)
		}
	})
	if !sawFirst || !sawDouble || !sawCeiling {
		t.Fatalf("coverage missing: first=%v double=%v ceiling=%v", sawFirst, sawDouble, sawCeiling)
	}

	if got := PermanentReadRetryAfter(-time.Hour); got != first {
		t.Fatalf("negative previous = %s, want %s", got, first)
	}
	previous := time.Duration(0)
	for steps := 0; steps < 20; steps++ {
		next := PermanentReadRetryAfter(previous)
		if next < previous || next > ceiling {
			t.Fatalf("retry sequence %s -> %s outside bounds", previous, next)
		}
		previous = next
		if previous == ceiling {
			break
		}
	}
	if previous != ceiling {
		t.Fatalf("retry sequence never reached ceiling: ended at %s", previous)
	}
	if got := PermanentReadRetryAfter(ceiling); got != ceiling {
		t.Fatalf("at ceiling = %s, want %s", got, ceiling)
	}
}

func TestPermanentReadLogDueProperties(t *testing.T) {
	const window = time.Hour
	base := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	sawFirst, sawDue, sawThrottled, sawBefore := false, false, false, false
	if !PermanentReadLogDue(time.Time{}, base) || !PermanentReadLogDue(base, base.Add(window)) ||
		PermanentReadLogDue(base, base.Add(window-time.Nanosecond)) || PermanentReadLogDue(base, base.Add(-time.Nanosecond)) {
		t.Fatal("PermanentReadLogDue deterministic boundaries failed")
	}
	sawFirst, sawDue, sawThrottled, sawBefore = true, true, true, true

	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.IntRange(0, 3).Draw(rt, "kind")
		var last, now time.Time
		switch kind {
		case 0:
			last = time.Time{}
			now = base.Add(time.Duration(rapid.Int64Range(-int64(window), int64(window)).Draw(rt, "zero_now")))
		case 1:
			last = base
			now = last.Add(window + time.Duration(rapid.Int64Range(0, int64(2*window)).Draw(rt, "due_extra")))
		case 2:
			last = base
			now = last.Add(time.Duration(rapid.Int64Range(0, int64(window)-1).Draw(rt, "throttled_offset")))
		default:
			last = base
			now = last.Add(-time.Duration(rapid.Int64Range(1, int64(2*window)).Draw(rt, "before_offset")))
		}
		got := PermanentReadLogDue(last, now)
		want := last.IsZero() || now.Sub(last) >= window
		if got != want {
			rt.Fatalf("PermanentReadLogDue(%v, %v) = %v, want %v", last, now, got, want)
		}
		switch {
		case last.IsZero():
			sawFirst = true
		case now.Sub(last) >= window:
			sawDue = true
		case now.Sub(last) < 0:
			sawBefore = true
		default:
			sawThrottled = true
		}
	})
	if !sawFirst || !sawDue || !sawThrottled || !sawBefore {
		t.Fatalf("coverage missing: first=%v due=%v throttled=%v before=%v", sawFirst, sawDue, sawThrottled, sawBefore)
	}
	if !PermanentReadLogDue(time.Time{}, base) || PermanentReadLogDue(base, base.Add(window-time.Nanosecond)) ||
		!PermanentReadLogDue(base, base.Add(window)) || PermanentReadLogDue(base, base.Add(-window)) {
		t.Fatal("PermanentReadLogDue boundary mismatch")
	}
}

func TestClassifyReadFailureWrappingProperties(t *testing.T) {
	otherData := json.RawMessage(`{"reason":"` + devicewire.RefusalOtherManager + `"}`)
	invalidData := json.RawMessage(`{`)
	otherReasonData := json.RawMessage(`{"reason":"something_else"}`)
	sawTransient, sawMissing, sawPermanent := false, false, false
	{
		if class, _ := ClassifyReadFailure(errors.New("transport down")); class != ReadFailureTransient {
			t.Fatalf("transient class = %d", class)
		}
		missingErr := fmt.Errorf("layer: %w", &rpc.Error{Code: "not_found", Message: "missing"})
		if class, key := ClassifyReadFailure(missingErr); class != ReadFailureMissing || key != "missing" {
			t.Fatalf("missing class = %d, %q", class, key)
		}
		permErr := fmt.Errorf("layer: %w", &rpc.Error{Code: "private_segment", Message: "private"})
		if class, key := ClassifyReadFailure(permErr); class != ReadFailurePermanent || key != "private_segment" {
			t.Fatalf("permanent class = %d, %q", class, key)
		}
		sawTransient, sawMissing, sawPermanent = true, true, true
	}

	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.IntRange(0, 13).Draw(rt, "kind")
		var err error
		var wantClass int
		var wantKey string
		switch kind {
		case 0:
			err = nil
		case 1:
			err = errors.New("transport down")
		case 2:
			err = &rpc.Error{Code: "not_found", Message: "missing"}
			wantClass, wantKey = ReadFailureMissing, "missing"
		case 3:
			err = &rpc.Error{Code: "private_segment", Message: "private"}
			wantClass, wantKey = ReadFailurePermanent, "private_segment"
		case 4:
			err = &rpc.Error{Code: "retired", Message: "retired"}
			wantClass, wantKey = ReadFailurePermanent, "retired"
		case 5:
			err = &rpc.Error{Code: assistantwire.CodeNoDevice, Message: "other", Data: otherData}
			wantClass, wantKey = ReadFailurePermanent, devicewire.RefusalOtherManager
		case 6:
			err = &rpc.Error{Code: assistantwire.CodeNoDevice, Message: "no device"}
		case 7:
			err = &rpc.Error{Code: assistantwire.CodeNoDevice, Message: "bad data", Data: invalidData}
		case 8:
			err = &rpc.Error{Code: assistantwire.CodeNoDevice, Message: "other reason", Data: otherReasonData}
		case 9:
			err = &classifiedRefusal{code: "private_segment"}
			wantClass, wantKey = ReadFailurePermanent, "private_segment"
		case 10:
			err = &classifiedRefusal{code: "retired"}
			wantClass, wantKey = ReadFailurePermanent, "retired"
		case 11:
			err = &classifiedRefusal{code: devicewire.RefusalOtherManager}
			wantClass, wantKey = ReadFailurePermanent, devicewire.RefusalOtherManager
		case 12:
			err = &classifiedRefusal{code: "unknown_refusal"}
		case 13:
			err = &rpc.Error{Code: "bad_request", Message: "invalid"}
		}
		wraps := rapid.IntRange(0, 3).Draw(rt, "wraps")
		wrapped := err
		for i := range wraps {
			if err == nil {
				break
			}
			wrapped = fmt.Errorf("layer %d: %w", i, wrapped)
		}
		class, key := ClassifyReadFailure(wrapped)
		if class != wantClass || key != wantKey {
			rt.Fatalf("kind %d wraps %d: ClassifyReadFailure = %d, %q; want %d, %q", kind, wraps, class, key, wantClass, wantKey)
		}
		if Missing(wrapped) != (class == ReadFailureMissing) {
			rt.Fatalf("kind %d wraps %d: Missing disagrees with class %d", kind, wraps, class)
		}
		switch class {
		case ReadFailureTransient:
			sawTransient = true
		case ReadFailureMissing:
			sawMissing = true
		case ReadFailurePermanent:
			sawPermanent = true
		}
	})
	if !sawTransient || !sawMissing || !sawPermanent {
		t.Fatalf("coverage missing: transient=%v missing=%v permanent=%v", sawTransient, sawMissing, sawPermanent)
	}
}
