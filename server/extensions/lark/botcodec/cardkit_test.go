package botcodec

import (
	"math"
	"net/http"
	"testing"

	"pgregory.net/rapid"
)

// Frozen from the pre-migration client's HTTP bodies. The inner card has
// literal HTML characters, the outer request escapes them. Use a sequence
// above the exact integer range of a JSON number decoded as float64.
func TestCardKitBytes(t *testing.T) {
	const id = "id/<&"
	const card = `{"schema":"2.0","config":{"streaming_config":{"print_frequency_ms":{"default":50},"print_step":{"default":2},"print_strategy":"fast"},"streaming_mode":true,"summary":{"content":"Working"},"update_multi":true},"body":{"elements":[{"content":"x < y & z","element_id":"live","tag":"markdown"}]}}`
	const create = `{"data":"{\"schema\":\"2.0\",\"config\":{\"streaming_config\":{\"print_frequency_ms\":{\"default\":50},\"print_step\":{\"default\":2},\"print_strategy\":\"fast\"},\"streaming_mode\":true,\"summary\":{\"content\":\"Working\"},\"update_multi\":true},\"body\":{\"elements\":[{\"content\":\"x \u003c y \u0026 z\",\"element_id\":\"live\",\"tag\":\"markdown\"}]}}","type":"card_json"}`
	if got, want := CardEntityContent(id), `{"data":{"card_id":"id/\u003c\u0026"},"type":"card"}`; got != want {
		t.Fatalf("entity = %s, want %s", got, want)
	}
	if got := string(CardCreate(card)); got != create {
		t.Fatalf("create = %s, want %s", got, create)
	}
	for _, tc := range []struct {
		name       string
		write      CardWrite
		path, body string
	}{
		{"update", CardUpdate(id, card, 9007199254740993), "/id%2F%3C&", `{"card":` + create + `,"sequence":9007199254740993,"uuid":"ck-id/\u003c\u0026-9007199254740993"}`},
		{"stream", CardStream(id, "el/1", "a\n\"<&", 8), "/id%2F%3C&/elements/el%2F1/content", `{"content":"a\n\"\u003c\u0026","sequence":8,"uuid":"ck-id/\u003c\u0026-8"}`},
		{"disable", CardSettings(id, false, 9), "/id%2F%3C&/settings", `{"sequence":9,"settings":"{\"config\":{\"streaming_mode\":false}}","uuid":"ck-id/\u003c\u0026-9"}`},
		{"enable", CardSettings(id, true, 10), "/id%2F%3C&/settings", `{"sequence":10,"settings":"{\"config\":{\"streaming_mode\":true}}","uuid":"ck-id/\u003c\u0026-10"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.write.Path != tc.path || string(tc.write.Body) != tc.body {
				t.Fatalf("got %s %s\nwant %s %s", tc.write.Path, tc.write.Body, tc.path, tc.body)
			}
		})
	}
}

func TestCardKitErrorClassification(t *testing.T) {
	t.Run("CardKitShouldDisableGlobally", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			code       int
			isNotFound bool
			want       bool
		}{
			{"missing_app_scope_99991672", 99991672, false, true},
			{"missing_scope_99991679", 99991679, false, true},
			{"http_404_code", http.StatusNotFound, false, true},
			{"method_not_found_flag", 0, true, true},
			{"transport_zero", 0, false, false},
			{"transport_negative", -1, false, false},
			{"http_429", http.StatusTooManyRequests, false, false},
			{"http_429_even_with_not_found", http.StatusTooManyRequests, true, false},
			{"chat_rate_limit_230020", CodeChatRateLimited, false, false},
			{"op_rate_limit_230429", 230429, false, false},
			{"app_rate_limit_99991400", CodeRateLimited, false, false},
			{"server_busy_99991500", 99991500, false, false},
			{"http_500", http.StatusInternalServerError, false, false},
			{"http_502", http.StatusBadGateway, false, false},
			{"http_503", http.StatusServiceUnavailable, false, false},
			{"http_599", 599, false, false},
			{"http_500_even_with_not_found", http.StatusInternalServerError, true, false},
			{"sequence_200810", 200810, false, false},
			{"sequence_300317", 300317, false, false},
			{"card_error_300500", 300500, false, false},
			{"validation_99992402", 99992402, false, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := CardKitShouldDisableGlobally(tc.code, tc.isNotFound); got != tc.want {
					t.Fatalf("CardKitShouldDisableGlobally(%d, %v) = %v, want %v", tc.code, tc.isNotFound, got, tc.want)
				}
			})
		}
	})

	t.Run("CardKitTransientCode", func(t *testing.T) {
		for _, code := range []int{http.StatusTooManyRequests, CodeChatRateLimited, 230429, CodeRateLimited, 99991500, 500, 502, 503, 504, 599} {
			if !CardKitTransientCode(code) {
				t.Errorf("CardKitTransientCode(%d) = false, want true", code)
			}
		}
		for _, code := range []int{-1, 0, 200, 400, 403, 404, 499, 600, 200810, 300309, 300317, 300500, 230031, 99991672, 99991679, 99992402} {
			if CardKitTransientCode(code) {
				t.Errorf("CardKitTransientCode(%d) = true, want false", code)
			}
		}
	})

	t.Run("CardKitSequenceCode", func(t *testing.T) {
		for _, code := range []int{200810, 300317} {
			if !CardKitSequenceCode(code) {
				t.Errorf("CardKitSequenceCode(%d) = false, want true", code)
			}
		}
		for _, code := range []int{0, -1, 300309, 230031, 99991400, 99991672} {
			if CardKitSequenceCode(code) {
				t.Errorf("CardKitSequenceCode(%d) = true, want false", code)
			}
		}
	})

	t.Run("CardUpdateUneditableCode", func(t *testing.T) {
		if !CardUpdateUneditableCode(230031) {
			t.Fatal("CardUpdateUneditableCode(230031) = false, want true")
		}
		for _, code := range []int{0, -1, 230001, 230011, 230110, 230020, 200810} {
			if CardUpdateUneditableCode(code) {
				t.Errorf("CardUpdateUneditableCode(%d) = true, want false", code)
			}
		}
	})
}

func TestNextCardKitSeqEdges(t *testing.T) {
	for _, tc := range []struct {
		name           string
		current, nowMS int64
		want           int64
	}{
		{"zero_inputs", 0, 0, 1},
		{"negative_inputs", -10, -5, 1},
		{"min_int64_inputs", math.MinInt64, math.MinInt64, 1},
		{"clock_ahead", 0, 1000, 1000},
		{"same_millisecond", 1000, 1000, 1001},
		{"clock_rollback", 1001, 500, 1002},
		{"clock_recovers_ahead", 1002, 2000, 2000},
		{"near_max_int64", math.MaxInt64 - 1, 0, math.MaxInt64},
		{"max_int64_saturates_without_overflow", math.MaxInt64, 0, math.MaxInt64},
		{"max_int64_both", math.MaxInt64, math.MaxInt64, math.MaxInt64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := NextCardKitSeq(tc.current, tc.nowMS); got != tc.want {
				t.Fatalf("NextCardKitSeq(%d, %d) = %d, want %d", tc.current, tc.nowMS, got, tc.want)
			}
		})
	}
}

func TestNextCardKitSeqRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		seq := rapid.OneOf(
			rapid.SampledFrom([]int64{math.MinInt64, -100, -1, 0, 1, 1000, math.MaxInt64 - 2, math.MaxInt64 - 1, math.MaxInt64}),
			rapid.Int64(),
		).Draw(rt, "initial_seq")

		steps := rapid.IntRange(1, 32).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			nowMS := rapid.OneOf(
				rapid.SampledFrom([]int64{math.MinInt64, -1000, 0, 1, seq - 1, seq, seq + 1, math.MaxInt64}),
				rapid.Int64(),
			).Draw(rt, "now_ms")

			next := NextCardKitSeq(seq, nowMS)
			if next < 1 {
				rt.Fatalf("NextCardKitSeq(%d, %d) = %d, must be positive", seq, nowMS, next)
			}
			if seq < math.MaxInt64 && next <= seq {
				rt.Fatalf("NextCardKitSeq(%d, %d) = %d, must be strictly greater than %d", seq, nowMS, next, seq)
			}
			if seq == math.MaxInt64 && next != math.MaxInt64 {
				rt.Fatalf("NextCardKitSeq(MaxInt64, %d) = %d, must saturate at MaxInt64", nowMS, next)
			}
			if nowMS > 0 && seq < math.MaxInt64 && next < nowMS {
				rt.Fatalf("NextCardKitSeq(%d, %d) = %d, must be >= nowMS", seq, nowMS, next)
			}
			seq = next
		}
	})
}

func TestCardKitErrorClassificationRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		code := rapid.OneOf(
			rapid.SampledFrom([]int{
				-1, 0, 200, 400, 403, 404, 429, 499, 500, 502, 503, 504, 599, 600,
				200810, 230001, 230011, 230020, 230031, 230110, 230429,
				300309, 300317, 300500, 99991400, 99991500, 99991672, 99991679, 99992402,
			}),
			rapid.IntRange(490, 610),
			rapid.Int(),
		).Draw(rt, "code")
		isNotFound := rapid.Bool().Draw(rt, "is_not_found")

		transient := CardKitTransientCode(code)
		disable := CardKitShouldDisableGlobally(code, isNotFound)
		disableByCode := CardKitShouldDisableGlobally(code, false)
		seqErr := CardKitSequenceCode(code)
		uneditable := CardUpdateUneditableCode(code)

		if transient && disable {
			rt.Fatalf("transient code %d (isNotFound=%v) must never trigger global disable", code, isNotFound)
		}
		if disableByCode && transient {
			rt.Fatalf("permanent code %d must never be classified as transient", code)
		}
		if seqErr && (transient || disableByCode || uneditable) {
			rt.Fatalf("sequence code %d overlapped another class: transient=%v disable=%v uneditable=%v", code, transient, disableByCode, uneditable)
		}
		if uneditable && (transient || disableByCode || seqErr) {
			rt.Fatalf("uneditable code %d overlapped another class: transient=%v disable=%v seq=%v", code, transient, disableByCode, seqErr)
		}
	})
}
