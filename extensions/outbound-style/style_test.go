package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/outbound-style/engine"
)

func TestNormalizeMessage(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"trims", "  hello  ", "hello"},
		{"collapses spaces", "hello   world", "hello world"},
		{"collapses tabs", "a\t\tb", "a b"},
		{"keeps newlines", "line1\n\nline2", "line1\n\nline2"},
		{"empty", "   \t ", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizeMessage(tc.in); got != tc.want {
				t.Fatalf("normalizeMessage(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestPrepareMessagePassThroughWhenCanonical(t *testing.T) {
	h := &styleHandler{stats: newStats()}
	res, err := h.Prepare(context.Background(), wire.OutboundPrepareParams{
		Surface: "message", Purpose: "inform", Text: "Hello world",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "" || len(res.Annotations) != 0 {
		t.Fatalf("canonical text must produce no candidate, got %+v", res)
	}
	snap := h.stats.snapshot()
	if snap.PrepareCalls != 1 || snap.Rewrites != 0 || snap.Invalid != 0 {
		t.Fatalf("stats = %+v", snap)
	}
}

func TestPrepareMessageNormalizesAndAnnotates(t *testing.T) {
	h := &styleHandler{stats: newStats()}
	res, err := h.Prepare(context.Background(), wire.OutboundPrepareParams{
		Surface: "message", Purpose: "ask", Text: "  Could you   review this?  ",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "Could you review this?" {
		t.Fatalf("candidate text = %q", res.Text)
	}
	if len(res.Annotations) != 1 || res.Annotations[0].Code != "style.spacing" ||
		res.Annotations[0].Severity != "soft" {
		t.Fatalf("annotations = %+v", res.Annotations)
	}
	if len(res.GuardCodes) != 1 || res.GuardCodes[0] != "style.whitespace" {
		t.Fatalf("guard codes = %v", res.GuardCodes)
	}
	if got := h.stats.snapshot(); got.Rewrites != 1 {
		t.Fatalf("rewrites = %d, want 1", got.Rewrites)
	}
}

func TestPrepareRejectsEmptyTextAndUnknownPurpose(t *testing.T) {
	for _, tc := range []struct {
		name   string
		params wire.OutboundPrepareParams
	}{
		{"empty text", wire.OutboundPrepareParams{Surface: "message", Purpose: "inform", Text: "   "}},
		{"unknown purpose", wire.OutboundPrepareParams{Surface: "message", Purpose: "shout", Text: "hi"}},
		{"missing purpose", wire.OutboundPrepareParams{Surface: "message", Text: "hi"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &styleHandler{stats: newStats()}
			_, err := h.Prepare(context.Background(), tc.params)
			var coded *ext.Error
			if !errors.As(err, &coded) || coded.Code != "invalid_params" {
				t.Fatalf("want invalid_params ext.Error, got %v", err)
			}
			if got := h.stats.snapshot(); got.Invalid != 1 {
				t.Fatalf("invalid count = %d, want 1", got.Invalid)
			}
		})
	}
}

func TestPrepareIgnoresOtherSurfaces(t *testing.T) {
	h := &styleHandler{stats: newStats()}
	res, err := h.Prepare(context.Background(), wire.OutboundPrepareParams{
		Surface: "document", Purpose: "inform", Text: "Draft",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "" {
		t.Fatalf("a document call must not be rewritten by the message extension: %+v", res)
	}
	if got := h.stats.snapshot(); got.PrepareCalls != 1 || got.Invalid != 0 {
		t.Fatalf("stats = %+v", got)
	}
}

func TestObserveCountsSentMessagesBounded(t *testing.T) {
	h := &styleHandler{stats: newStats()}
	ev := func(surface, kind, channel string) wire.OutboundObserveParams {
		return wire.OutboundObserveParams{Surface: surface, Kind: kind, Channel: channel, Timestamp: time.Now()}
	}
	if err := h.Observe(context.Background(), ev("message", "sent", "im")); err != nil {
		t.Fatal(err)
	}
	if err := h.Observe(context.Background(), ev("message", "sent", "im")); err != nil {
		t.Fatal(err)
	}
	// Non-matching events are ignored.
	if err := h.Observe(context.Background(), ev("document", "doc_write", "doc")); err != nil {
		t.Fatal(err)
	}
	if err := h.Observe(context.Background(), ev("message", "delivered", "im")); err != nil {
		t.Fatal(err)
	}
	got := h.stats.snapshot()
	if got.SentTotal != 2 || got.SentByChannel["im"] != 2 {
		t.Fatalf("sent ledger = %+v", got)
	}
}

func TestObserveLedgerBoundsDistinctChannels(t *testing.T) {
	h := &styleHandler{stats: newStats()}
	for i := 0; i < maxCountedChannels+20; i++ {
		if err := h.Observe(context.Background(), wire.OutboundObserveParams{
			Surface: "message", Kind: "sent", Channel: "channel-" + string(rune('a'+i%26)) + "-" + itoa(i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	got := h.stats.snapshot()
	if len(got.SentByChannel) > maxCountedChannels {
		t.Fatalf("ledger keys = %d, bound %d", len(got.SentByChannel), maxCountedChannels)
	}
	if got.SentTotal != maxCountedChannels+20 {
		t.Fatalf("total = %d, want every event counted", got.SentTotal)
	}
}

func TestStatsConcurrent(t *testing.T) {
	h := &styleHandler{stats: newStats()}
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.stats.recordSent("im")
			h.stats.recordPrepare()
		}()
	}
	wg.Wait()
	got := h.stats.snapshot()
	if got.SentTotal != 32 || got.PrepareCalls != 32 {
		t.Fatalf("concurrent stats = %+v", got)
	}
}

func TestPrepareNormalizesPurposeAndSanitizesErrorMessage(t *testing.T) {
	h := &styleHandler{stats: newStats()}

	// Mixed case and surrounding whitespace in known purpose are normalized.
	res, err := h.Prepare(context.Background(), wire.OutboundPrepareParams{
		Surface: "message", Purpose: "  Review  ", Text: "Hello   world",
	})
	if err != nil {
		t.Fatalf("normalized purpose should succeed, got %v", err)
	}
	if res.Text != "Hello world" {
		t.Fatalf("text = %q, want Hello world", res.Text)
	}

	// Malformed/injected/oversized unknown purposes must not be reflected verbatim into ext.Error.Message.
	for _, badPurpose := range []string{
		"bad\nFAKE_LOG=1",
		"bad\u202e\x1b[31m",
		strings.Repeat("x", 500),
		"with space",
	} {
		_, err := h.Prepare(context.Background(), wire.OutboundPrepareParams{
			Surface: "message", Purpose: badPurpose, Text: "Hello world",
		})
		var coded *ext.Error
		if !errors.As(err, &coded) || coded.Code != "invalid_params" {
			t.Fatalf("purpose %q: want invalid_params, got %v", badPurpose, err)
		}
		if strings.ContainsAny(coded.Message, "\n\r\x1b") || strings.ContainsRune(coded.Message, '\u202e') || strings.Contains(coded.Message, "FAKE_LOG") {
			t.Fatalf("error message reflected unsanitized purpose %q: %q", badPurpose, coded.Message)
		}
		if utf8.RuneCountInString(coded.Message) > 128 {
			t.Fatalf("error message exceeded bound: len=%d", utf8.RuneCountInString(coded.Message))
		}
	}
}

func TestPrepareRespectsWireSchemaTextBoundsAndNilSafety(t *testing.T) {
	// Zero-value styleHandler with nil stats and nil ctx must not panic.
	var zero styleHandler
	res, err := zero.Prepare(nil, wire.OutboundPrepareParams{
		Surface: "message", Purpose: "inform", Text: "Hello   world",
	})
	if err != nil || res.Text != "Hello world" {
		t.Fatalf("zero handler with nil ctx: res=%+v err=%v", res, err)
	}

	// Oversized baseline (> 100,000 runes) must fail open with empty candidate rather than violating schema.
	oversized := "  " + strings.Repeat("a", wirePrepareTextMaxRunes+5)
	res, err = zero.Prepare(context.Background(), wire.OutboundPrepareParams{
		Surface: "message", Purpose: "inform", Text: oversized,
	})
	if err != nil {
		t.Fatalf("oversized prepare returned error: %v", err)
	}
	if res.Text != "" {
		t.Fatalf("oversized normalized text must not emit schema-invalid candidate, got %d runes", utf8.RuneCountInString(res.Text))
	}

	// Observe normalizes whitespace/casing/injected channels cleanly onto bounded keys.
	h := &styleHandler{stats: newStats()}
	for _, ch := range []string{"  IM  ", "im", "", "   ", "bad\nchannel", strings.Repeat("c", 200)} {
		if err := h.Observe(context.Background(), wire.OutboundObserveParams{
			Surface: "message", Kind: "sent", Channel: ch,
		}); err != nil {
			t.Fatalf("observe %q: %v", ch, err)
		}
	}
	snap := h.stats.snapshot()
	if snap.SentTotal != 6 {
		t.Fatalf("sentTotal = %d, want 6", snap.SentTotal)
	}
	if snap.SentByChannel["im"] != 2 || snap.SentByChannel["generic"] != 4 {
		t.Fatalf("unexpected channel breakdown: %+v", snap.SentByChannel)
	}

	// Ensure wireComposeResult caps model id length to schema bound.
	longModel := strings.Repeat("m", wirePrepareModelMaxRunes+20)
	comp := engine.NewComposer(fakeCompleter{fn: func(ctx context.Context, req engine.CompletionRequest) (engine.CompletionResponse, error) {
		return engine.NewCompletionResponse("Please confirm the rollout window.", longModel, 5, 5), nil
	}})
	h2 := &styleHandler{stats: newStats(), composer: comp}
	out, err := h2.Prepare(context.Background(), wire.OutboundPrepareParams{
		Surface:      "message",
		Purpose:      "inform",
		PrivacyScope: "external_shared",
		Text:         "Please confirm rollout window.",
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if utf8.RuneCountInString(out.Model) > wirePrepareModelMaxRunes {
		t.Fatalf("model length = %d exceeds schema bound %d", utf8.RuneCountInString(out.Model), wirePrepareModelMaxRunes)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b [20]byte
	pos := len(b)
	for i > 0 {
		pos--
		b[pos] = byte('0' + i%10)
		i /= 10
	}
	return string(b[pos:])
}
