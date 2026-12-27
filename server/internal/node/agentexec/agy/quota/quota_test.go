package quota

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestMinutes(t *testing.T) {
	for window, want := range map[string]int{"daily": 1440, "30m": 30, "1w": 10080, "7d": 10080, "1.5h": 90, "90s": 0, "5 h": 0, "99999999999999999999h": 0} {
		if got := minutes(window, ""); got != want {
			t.Errorf("%q = %d minutes, want %d", window, got, want)
		}
	}
	for id, want := range map[string]int{"gemini-5h": 300, "five_hour": 300, "3p-weekly": 10080, "x-7d": 10080, "other": 0} {
		if got := minutes("", id); got != want {
			t.Errorf("bucket %q = %d minutes, want %d", id, got, want)
		}
	}
}

// usageObjects are the candidates that decode as an object naming the usage command.
func usageObjects(out string) []string {
	var found []string
	for c := range candidates([]byte(out)) {
		var v struct{ Command *struct{ Name string } }
		if json.Unmarshal(c, &v) == nil && v.Command != nil && v.Command.Name == "usage" {
			found = append(found, string(c))
		}
	}
	return found
}

func TestCandidates(t *testing.T) {
	usage := `{"command":{"name":"usage","data":{"buckets":[]}}}`
	// A trailing status line of agy's own is a candidate of its own; the usage line before it is still found.
	if got := usageObjects(usage + "\n" + `{"status":"ERROR","event":"telemetry"}` + "\n"); !slices.Equal(got, []string{usage}) {
		t.Fatalf("trailing line: %q", got)
	}
	// Shell startup output before pretty-printed multi-line JSON, and output after it on its own line.
	pretty := "{\n  \"status\": \"SUCCESS\",\n  \"command\": {\n    \"name\": \"usage\",\n    \"data\": {\"buckets\": []}\n  }\n}"
	if got := usageObjects("welcome to zsh\n" + pretty + "\ngoodbye\n"); len(got) != 1 {
		t.Fatalf("banner: %q", got)
	}
	// Output on the same line as the closing brace rejects that object.
	if got := usageObjects("welcome to zsh\n" + pretty + "garbage\n"); len(got) != 0 {
		t.Fatalf("trailing garbage: %q", got)
	}
	if got := usageObjects("  \n"); len(got) != 0 {
		t.Fatalf("empty: %q", got)
	}
	// Indented multi-line JSON preceded by shell startup output is decoded.
	indented := "  {\n    \"status\": \"SUCCESS\",\n    \"command\": {\n      \"name\": \"usage\",\n      \"data\": {\"buckets\": []}\n    }\n  }"
	if got := usageObjects("welcome to zsh\n" + indented + "\ngoodbye\n"); len(got) != 1 {
		t.Fatalf("indented multi-line: %q", got)
	}
	// Multi-line JSON whose opening line ends with '}' (not itself complete JSON) is still decoded.
	braceEndOpen := "{\"meta\": {}\n  ,\"status\": \"SUCCESS\",\n  \"command\": {\"name\": \"usage\", \"data\": {\"buckets\": []}}\n}"
	if got := usageObjects("welcome to zsh\n" + braceEndOpen + "\n"); len(got) != 1 {
		t.Fatalf("brace-ending first line: %q", got)
	}
}

func TestMinutesExactDecimalAndSeconds(t *testing.T) {
	cases := map[string]int{
		"1740s":  29,
		"2940s":  49,
		"3300s":  55,
		"3480s":  58,
		"18000s": 300,
		"1.15h":  69,
		"2.05h":  123,
		"2.3h":   138,
		"4.1h":   246,
		"0.15h":  9,
		"0s":     0,
		"90s":    0,
		"0.1m":   0,
	}
	for window, want := range cases {
		if got := minutes(window, ""); got != want {
			t.Errorf("minutes(%q) = %d, want %d", window, got, want)
		}
	}
}

func TestDecodeCLIBucketResetTimeFallbackAndPaddedNull(t *testing.T) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	reset := "2026-12-28T00:00:00Z"
	stdout := []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"buckets":[{"id":"b1","window":"1740s","remaining_fraction":0.5,"reset_time":"","resetTime":"` + reset + `"}]}}}`)
	wins, status := ParseCLIUsage(stdout, nil, true, now)
	if status != CLIStatusRead || len(wins) != 1 {
		t.Fatalf("ParseCLIUsage = (%+v, %d), want 1 window with CLIStatusRead", wins, status)
	}
	if wins[0].WindowMinutes != 29 {
		t.Fatalf("WindowMinutes = %d, want 29", wins[0].WindowMinutes)
	}
	if wins[0].ResetsAt == nil || wins[0].ResetsAt.Format(time.RFC3339) != reset {
		t.Fatalf("ResetsAt = %v, want %s", wins[0].ResetsAt, reset)
	}

	var l list[json.RawMessage]
	if err := l.UnmarshalJSON([]byte("  null  ")); err == nil {
		t.Fatal("expected padded null to be rejected by list.UnmarshalJSON")
	}
}

func TestRapidMinutesExactWholeMinutes(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		whole := rapid.IntRange(1, 100000).Draw(rt, "whole")
		if got := minutes(fmt.Sprintf("%ds", whole*60), ""); got != whole {
			rt.Fatalf("minutes(%ds) = %d, want %d", whole*60, got, whole)
		}
		rem := rapid.IntRange(1, 59).Draw(rt, "rem")
		if got := minutes(fmt.Sprintf("%ds", whole*60+rem), ""); got != 0 {
			rt.Fatalf("minutes(%ds) = %d, want 0", whole*60+rem, got)
		}
		hours := rapid.IntRange(0, 1000).Draw(rt, "hours")
		q := rapid.IntRange(1, 19).Draw(rt, "twentieths")
		if got := minutes(fmt.Sprintf("%d.%02dh", hours, q*5), ""); got != hours*60+q*3 {
			rt.Fatalf("minutes(%d.%02dh) = %d, want %d", hours, q*5, got, hours*60+q*3)
		}
	})
}

func TestRapidDecodeCLIBucketResetTimeFallback(t *testing.T) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	tsSnake := "2026-12-28T01:02:03Z"
	tsCamel := "2026-12-29T04:05:06Z"
	type fieldSpec struct {
		present bool
		raw     string
		validTS string
	}
	drawField := func(rt *rapid.T, name, ts string) fieldSpec {
		kind := rapid.SampledFrom([]string{"missing", "null", "empty", "blank", "zero", "valid"}).Draw(rt, name)
		switch kind {
		case "missing":
			return fieldSpec{}
		case "null":
			return fieldSpec{present: true, raw: "null"}
		case "empty":
			return fieldSpec{present: true, raw: `""`}
		case "blank":
			ws := rapid.SampledFrom([]string{" ", "  ", "\t", " \n "}).Draw(rt, name+"_ws")
			b, _ := json.Marshal(ws)
			return fieldSpec{present: true, raw: string(b)}
		case "zero":
			return fieldSpec{present: true, raw: "0"}
		default:
			b, _ := json.Marshal(ts)
			return fieldSpec{present: true, raw: string(b), validTS: ts}
		}
	}
	rapid.Check(t, func(rt *rapid.T) {
		snake := drawField(rt, "reset_time", tsSnake)
		camel := drawField(rt, "resetTime", tsCamel)

		fields := []string{`"id":"b1"`, `"window":"1h"`, `"remaining_fraction":0.5`}
		if snake.present {
			fields = append(fields, `"reset_time":`+snake.raw)
		}
		if camel.present {
			fields = append(fields, `"resetTime":`+camel.raw)
		}
		raw := json.RawMessage("{" + joinComma(fields) + "}")
		b, ok := decodeCLIBucket(raw)
		if !ok {
			rt.Fatalf("decodeCLIBucket(%s) failed", raw)
		}
		wantTS := snake.validTS
		if wantTS == "" {
			wantTS = camel.validTS
		}
		gotStr, _ := b.ResetTime.(string)
		if wantTS != "" {
			if gotStr != wantTS {
				rt.Fatalf("ResetTime = %#v, want %q for %s", b.ResetTime, wantTS, raw)
			}
		} else if gotStr != "" && gotStr != " " && gotStr != "  " && gotStr != "\t" && gotStr != " \n " {
			rt.Fatalf("ResetTime = %#v, want non-valid fallback for %s", b.ResetTime, raw)
		}

		stdout := []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"buckets":[` + string(raw) + `]}}}`)
		wins, status := ParseCLIUsage(stdout, nil, true, now)
		if status != CLIStatusRead || len(wins) != 1 {
			rt.Fatalf("ParseCLIUsage = (%+v, %d) for %s", wins, status, raw)
		}
		if wantTS != "" {
			if wins[0].ResetsAt == nil || wins[0].ResetsAt.Format(time.RFC3339) != wantTS {
				rt.Fatalf("ResetsAt = %v, want %s for %s", wins[0].ResetsAt, wantTS, raw)
			}
		} else if wins[0].ResetsAt != nil {
			rt.Fatalf("ResetsAt = %v, want nil for %s", wins[0].ResetsAt, raw)
		}

		// Padded null in list[T].UnmarshalJSON must always be rejected.
		pre := rapid.SampledFrom([]string{"", " ", "\t", "\n"}).Draw(rt, "pre")
		post := rapid.SampledFrom([]string{"", " ", "\t", "\n"}).Draw(rt, "post")
		var l list[json.RawMessage]
		if err := l.UnmarshalJSON([]byte(pre + "null" + post)); err == nil {
			rt.Fatalf("expected padded null %q to be rejected", pre+"null"+post)
		}
	})
}

func TestWhitespacePaddedResetTimeAndBlankPrimaryFallbacks(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	future := "2026-12-27T18:00:00Z"
	past := "2026-12-27T06:00:00Z"

	t.Run("CLI active padded reset_time preserves ResetsAt and elapsed padded reset_time is dropped", func(t *testing.T) {
		stdout := []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"buckets":[` +
			`{"id":"  ","bucketId":"gemini-5h","remaining_fraction":0.4,"reset_time":"  ` + future + `\t","model_id":" \n ","modelId":"gemini-4-pro"},` +
			`{"id":"expired-7d","window":"7d","remaining_fraction":0.1,"reset_time":" ` + past + ` ","model_id":"expired-model"}` +
			`],"groups":[{"name":"   ","displayName":"Fallback Group","buckets":[` +
			`{"id":"g1","window":"1d","remaining_fraction":0.25,"resetTime":"\t` + future + ` "}` +
			`]}]}}}`)
		wins, status := ParseCLIUsage(stdout, nil, true, now)
		if status != CLIStatusRead {
			t.Fatalf("status = %d, want CLIStatusRead", status)
		}
		if len(wins) != 2 {
			t.Fatalf("got %d windows (%+v), want 2 (elapsed padded window must be dropped)", len(wins), wins)
		}
		if wins[0].WindowMinutes != 300 || wins[0].Model != "gemini-4-pro" {
			t.Fatalf("wins[0] = %+v, want 300m model gemini-4-pro", wins[0])
		}
		if wins[0].ResetsAt == nil || wins[0].ResetsAt.Format(time.RFC3339) != future {
			t.Fatalf("wins[0].ResetsAt = %v, want %s", wins[0].ResetsAt, future)
		}
		if wins[1].WindowMinutes != 1440 || wins[1].Model != "Fallback Group" {
			t.Fatalf("wins[1] = %+v, want 1440m model Fallback Group", wins[1])
		}
		if wins[1].ResetsAt == nil || wins[1].ResetsAt.Format(time.RFC3339) != future {
			t.Fatalf("wins[1].ResetsAt = %v, want %s", wins[1].ResetsAt, future)
		}
	})

	t.Run("native ParseQuotaWindows trims padded resetTime for both active and elapsed windows", func(t *testing.T) {
		payload := []byte(`{"response":{"buckets":[` +
			`{"bucketId":"gemini-5h","remainingFraction":0.5,"resetTime":" ` + future + ` ","modelId":"m-live"},` +
			`{"bucketId":"gemini-7d","remainingFraction":0.2,"resetTime":"\n ` + past + `\t","modelId":"m-expired"}` +
			`]}}`)
		wins := ParseQuotaWindows(payload, now)
		if len(wins) != 1 {
			t.Fatalf("got %d windows (%+v), want 1 (expired padded window must be dropped)", len(wins), wins)
		}
		if wins[0].Model != "m-live" || wins[0].ResetsAt == nil || wins[0].ResetsAt.Format(time.RFC3339) != future {
			t.Fatalf("wins[0] = %+v, want m-live with ResetsAt=%s", wins[0], future)
		}
	})
}

func TestRapidPaddedResetTimeAndBlankFallbacks(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	rapid.Check(t, func(rt *rapid.T) {
		pad := func(name string) string {
			return rapid.SampledFrom([]string{"", " ", "  ", "\t", "\n", " \t "}).Draw(rt, name)
		}
		deltaSec := rapid.IntRange(-7200, 7200).Draw(rt, "deltaSec")
		ts := now.Add(time.Duration(deltaSec) * time.Second).UTC().Format(time.RFC3339)
		paddedTS, _ := json.Marshal(pad("pre") + ts + pad("post"))
		blankID, _ := json.Marshal(pad("blankID"))
		blankModel, _ := json.Marshal(pad("blankModel"))
		blankGroup, _ := json.Marshal(pad("blankGroup"))

		stdout := []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":` + string(blankGroup) + `,"displayName":"GroupA","buckets":[` +
			`{"id":` + string(blankID) + `,"bucketId":"gemini-5h","remaining_fraction":0.5,"reset_time":` + string(paddedTS) + `,"model_id":` + string(blankModel) + `,"modelId":"ModelA"}` +
			`]}]}}}`)
		wins, status := ParseCLIUsage(stdout, nil, true, now)
		if status != CLIStatusRead {
			rt.Fatalf("status = %d, want CLIStatusRead", status)
		}
		if deltaSec <= 0 {
			if len(wins) != 0 {
				rt.Fatalf("elapsed padded reset %s (delta=%ds) leaked window: %+v", paddedTS, deltaSec, wins)
			}
			return
		}
		if len(wins) != 1 {
			rt.Fatalf("active padded reset %s (delta=%ds) got %d windows", paddedTS, deltaSec, len(wins))
		}
		if wins[0].WindowMinutes != 300 || wins[0].Model != "ModelA" {
			rt.Fatalf("got window=%+v, want 300m ModelA", wins[0])
		}
		if wins[0].ResetsAt == nil || wins[0].ResetsAt.Format(time.RFC3339) != ts {
			rt.Fatalf("ResetsAt = %v, want %s", wins[0].ResetsAt, ts)
		}
	})
}

func joinComma(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += ","
		}
		out += p
	}
	return out
}
