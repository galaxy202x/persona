package scriptnotify

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func identityFit(in extwire.NotifyRequest, _ string) string { return in.Body }

func TestDecodeScriptLocalizesDeadLetterByTargetLanguage(t *testing.T) {
	raw := json.RawMessage(`{
		"title":"The task report didn't reach the supervisor",
		"body":"English fallback body",
		"level":"active",
		"silent":true,
		"push_level":"P2",
		"dead_letter":{"class":"other","todo_id":"todo_1","report_id":"rep_1"}
	}`)
	in, loc, err := DecodeScript(raw, "box1", "Studio", identityFit)
	if err != nil {
		t.Fatal(err)
	}
	if loc == nil {
		t.Fatal("expected localizer for valid dead_letter template")
	}
	if in.PushLevel != "P2" || !in.Silent || in.Level != extwire.LevelActive {
		t.Fatalf("unexpected urgency metadata: %+v", in)
	}

	zh := RenderFor(in, "Studio", i18n.ZhHans, loc, identityFit)
	if zh.Title != "任务汇报未送达主管" || !strings.Contains(zh.Body, "todo_1") || !strings.Contains(zh.Body, "rep_1") ||
		!strings.Contains(zh.Body, "汇报内容未通过校验，已停止自动重试") {
		t.Fatalf("zh-Hans render mismatch: %+v", zh)
	}
	ja := RenderFor(in, "Studio", i18n.Ja, loc, identityFit)
	if ja.Title != "タスクの報告が監督者に届きませんでした" ||
		!strings.Contains(ja.Body, "報告内容を確認できなかったため、自動再送を停止しました") {
		t.Fatalf("ja render mismatch: %+v", ja)
	}
	en := RenderFor(in, "Studio", i18n.En, loc, identityFit)
	if en.Title != "The task report didn't reach the supervisor" ||
		!strings.Contains(en.Body, "We couldn't verify the report details. Automatic retries have stopped.") {
		t.Fatalf("en render mismatch: %+v", en)
	}
}

func TestDecodeScriptTimeSensitivePreservesWarningPrefix(t *testing.T) {
	raw := json.RawMessage(`{
		"title":"⚠️ The task report didn't reach the supervisor",
		"body":"English fallback body",
		"level":"time-sensitive",
		"push_level":"P1",
		"dead_letter":{"class":"delivery_pr","todo_id":"todo_2","report_id":"rep_2"}
	}`)
	in, loc, err := DecodeScript(raw, "box1", "Studio", identityFit)
	if err != nil {
		t.Fatal(err)
	}
	if got := RenderFor(in, "Studio", i18n.ZhHans, loc, identityFit).Title; got != "⚠️ 任务汇报未送达主管" {
		t.Fatalf("zh time-sensitive title = %q", got)
	}
	if got := RenderFor(in, "Studio", i18n.Ja, loc, identityFit).Title; got != "⚠️ タスクの報告が監督者に届きませんでした" {
		t.Fatalf("ja time-sensitive title = %q", got)
	}
	if got := RenderFor(in, "Studio", i18n.En, loc, identityFit).Title; got != "⚠️ The task report didn't reach the supervisor" {
		t.Fatalf("en time-sensitive title = %q", got)
	}
}

func TestDecodeScriptFallbackOnLegacyAndInvalidDeadLetter(t *testing.T) {
	for _, raw := range []string{
		`{"title":"Legacy title","body":"Legacy body","level":"active"}`,
		`{"title":"Invalid class title","body":"Fallback body","level":"active","dead_letter":{"class":"unknown"}}`,
		`{"title":"Bad id title","body":"Fallback body","level":"active","dead_letter":{"class":"other","todo_id":"bad id"}}`,
	} {
		in, loc, err := DecodeScript(json.RawMessage(raw), "box1", "Studio", identityFit)
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if loc != nil {
			t.Fatalf("%s: expected nil localizer fallback", raw)
		}
		if !strings.Contains(in.Title, "title") || !strings.Contains(strings.ToLower(in.Body), "body") {
			t.Fatalf("%s: fallback altered: %+v", raw, in)
		}
	}
}

func TestFitBodyAndCutRunes(t *testing.T) {
	payload := func(in extwire.NotifyRequest, machine, _ string) map[string]any {
		return map[string]any{"title": in.Title, "body": in.Body, "machine": machine}
	}
	in := extwire.NotifyRequest{Title: "t", Body: strings.Repeat("字", 2000)}
	got := FitBody(in, "Studio", 300, payload)
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("expected truncated body ending with ellipsis, got len=%d", len(got))
	}
	if b, _ := json.Marshal(payload(extwire.NotifyRequest{Title: "t", Body: got}, "Studio", "")); len(b) > 300 {
		t.Fatalf("fitted payload exceeds budget: %d bytes", len(b))
	}
	if CutRunes("hello", 5) != "hello" || CutRunes("hello world", 6) != "hello…" {
		t.Fatal("CutRunes mismatch")
	}
}

func TestCutRunesNonPositiveLimit(t *testing.T) {
	for _, n := range []int{0, -1, -100} {
		if got := CutRunes("hello", n); got != "" {
			t.Fatalf("CutRunes(\"hello\", %d) = %q, want empty", n, got)
		}
		if got := CutRunes("", n); got != "" {
			t.Fatalf("CutRunes(\"\", %d) = %q, want empty", n, got)
		}
	}
	if got := CutRunes("hello", 1); got != "…" {
		t.Fatalf("CutRunes(\"hello\", 1) = %q, want ellipsis", got)
	}
	if got := CutRunes("a", 1); got != "a" {
		t.Fatalf("CutRunes(\"a\", 1) = %q, want \"a\"", got)
	}
}

func TestNilCallbacksAndMarshalError(t *testing.T) {
	raw := json.RawMessage(`{"title":"Build failed","body":"Full error details","level":"active"}`)
	in, loc, err := DecodeScript(raw, "box1", "Studio", nil)
	if err != nil || loc != nil || in.Body != "Full error details" {
		t.Fatalf("DecodeScript with nil fit = (%+v, %v, %v)", in, loc, err)
	}
	rendered := RenderFor(in, "Studio", i18n.En, func(i18n.Lang) (string, string) {
		return " Localized Title ", " Localized Body "
	}, nil)
	if rendered.Title != "Localized Title" || rendered.Body != "Localized Body" {
		t.Fatalf("RenderFor with nil fit = %+v", rendered)
	}
	if got := FitBody(in, "Studio", 100, nil); got != in.Body {
		t.Fatalf("FitBody with nil payload = %q, want %q", got, in.Body)
	}
	if got := FitBody(in, "Studio", -1, func(in extwire.NotifyRequest, _, _ string) map[string]any {
		return map[string]any{"body": in.Body}
	}); got != in.Body {
		t.Fatalf("FitBody with negative budget = %q, want %q", got, in.Body)
	}

	// An unmarshalable payload must not be treated as a zero-byte fit.
	longIn := extwire.NotifyRequest{Title: "t", Body: "abcdefghijklmnopqrstuvwxyz"}
	flakyPayload := func(req extwire.NotifyRequest, _, _ string) map[string]any {
		if utf8.RuneCountInString(req.Body) > 10 {
			return map[string]any{"bad": func() {}}
		}
		return map[string]any{"body": req.Body}
	}
	got := FitBody(longIn, "Studio", 64, flakyPayload)
	if got == longIn.Body || utf8.RuneCountInString(got) > 10 || !strings.HasSuffix(got, "…") {
		t.Fatalf("FitBody did not reject marshal error: got %q", got)
	}
}

func TestCutRunesAndFitBodyRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := rapid.String().Draw(t, "s")
		n := rapid.IntRange(-5, 32).Draw(t, "n")
		got := CutRunes(s, n)
		if n <= 0 {
			if got != "" {
				t.Fatalf("CutRunes(%q, %d) = %q, want empty", s, n, got)
			}
			return
		}
		if utf8.RuneCountInString(got) > n {
			t.Fatalf("CutRunes(%q, %d) exceeded limit: %d runes", s, n, utf8.RuneCountInString(got))
		}
		if utf8.RuneCountInString(s) <= n && got != s {
			t.Fatalf("CutRunes(%q, %d) altered short string: %q", s, n, got)
		}
		if utf8.ValidString(s) && !utf8.ValidString(got) {
			t.Fatalf("CutRunes produced invalid UTF-8: %q", got)
		}
	})

	rapid.Check(t, func(t *rapid.T) {
		body := rapid.StringN(0, 600, -1).Draw(t, "body")
		budget := rapid.IntRange(-10, 400).Draw(t, "budget")
		payload := func(in extwire.NotifyRequest, machine, _ string) map[string]any {
			return map[string]any{"title": in.Title, "body": in.Body, "machine": machine}
		}
		in := extwire.NotifyRequest{Title: "t", Body: body}
		got := FitBody(in, "Studio", budget, payload)
		if got != body {
			if utf8.RuneCountInString(got) > extwire.NotifyBodyMost {
				t.Fatalf("FitBody exceeded NotifyBodyMost: %d", utf8.RuneCountInString(got))
			}
			raw, err := json.Marshal(payload(extwire.NotifyRequest{Title: "t", Body: got}, "Studio", ""))
			if err != nil || len(raw) > budget {
				t.Fatalf("FitBody truncated result %q does not fit budget %d (len=%d err=%v)", got, budget, len(raw), err)
			}
		}
	})
}
