package modelpool

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestCodexErrorInfoCodeDeterministicAndTrimmedFallback(t *testing.T) {
	// Whitespace-only code must fall back to typ.
	if got := CodexErrorInfoCode("   \t ", " rate_limit_exceeded ", nil); got != "rate_limit_exceeded" {
		t.Fatalf("CodexErrorInfoCode(blank code, typ) = %q, want %q", got, "rate_limit_exceeded")
	}

	// Multi-key codex_error_info objects must never depend on randomized Go map iteration
	// and must prioritize recognized quota/rate-limit codes over ancillary metadata keys.
	quotaRaw := json.RawMessage(`{"http_status_code":429,"detail":"limit hit","usage_limit_exceeded":{},"alpha":"meta"}`)
	for i := range 32 {
		got := CodexErrorInfoCode("", "", quotaRaw)
		if got != "usage_limit_exceeded" {
			t.Fatalf("iter %d: CodexErrorInfoCode(quotaRaw) = %q, want %q", i, got, "usage_limit_exceeded")
		}
		if lim := CodexLimitCode(got, ""); lim != proto.CodeModelRunQuota {
			t.Fatalf("iter %d: CodexLimitCode(%q) = %q, want %q", i, got, lim, proto.CodeModelRunQuota)
		}
	}

	rateRaw := json.RawMessage(`{"http_status_code":429,"detail":"slow down","rate_limit_exceeded":{},"alpha":"meta"}`)
	for i := range 32 {
		got := CodexErrorInfoCode("", "", rateRaw)
		if got != "rate_limit_exceeded" {
			t.Fatalf("iter %d: CodexErrorInfoCode(rateRaw) = %q, want %q", i, got, "rate_limit_exceeded")
		}
		if lim := CodexLimitCode(got, ""); lim != proto.CodeModelRunRateLimit {
			t.Fatalf("iter %d: CodexLimitCode(%q) = %q, want %q", i, got, lim, proto.CodeModelRunRateLimit)
		}
	}

	// Non-limit multi-key objects must still select deterministically (lexicographically first non-empty trimmed key).
	otherRaw := json.RawMessage(`{"zeta":1,"alpha":2,"middle":3,"   ":4}`)
	first := CodexErrorInfoCode("", "", otherRaw)
	if first != "alpha" {
		t.Fatalf("CodexErrorInfoCode(otherRaw) = %q, want %q", first, "alpha")
	}
	for i := range 32 {
		if got := CodexErrorInfoCode("", "", otherRaw); got != first {
			t.Fatalf("iter %d: non-deterministic CodexErrorInfoCode = %q, want %q", i, got, first)
		}
	}
}

func TestParseCodexExecOutputWithBracedPrefixes(t *testing.T) {
	out := strings.Join([]string{
		`banner {env=prod} {"type":"item.completed","item":{"type":"agent_message","text":"hello world"}}`,
		`note {retry=1} {bad {"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":20,"output_tokens":15}}`,
	}, "\n")
	res := ParseCodexExecOutput(out)
	if !res.Completed() || res.Failed() {
		t.Fatalf("completed=%v failed=%v, want completed=true failed=false", res.Completed(), res.Failed())
	}
	if res.Text() != "hello world" {
		t.Fatalf("Text() = %q, want %q", res.Text(), "hello world")
	}
	if res.Usage().InputTokens != 80 || res.Usage().CacheReadInputTokens != 20 || res.Usage().OutputTokens != 15 {
		t.Fatalf("Usage() = %+v, want input=80 cache_read=20 output=15", res.Usage())
	}

	failedOut := `warn {ctx} {"type":"turn.failed","error":{"code":"   ","message":"over limit","codex_error_info":{"alpha":1,"usage_limit_exceeded":{}}}}`
	fres := ParseCodexExecOutput(failedOut)
	if !fres.Failed() || fres.ErrCode() != "usage_limit_exceeded" || fres.ErrMsg() != "over limit" {
		t.Fatalf("failed parse = (failed=%v code=%q msg=%q)", fres.Failed(), fres.ErrCode(), fres.ErrMsg())
	}
}

func TestOutputParsingProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		prefix := rapid.SampledFrom([]string{
			"",
			"banner ",
			"warn {retry} ",
			"{a} {b} ",
			"\x1b]1337;Note={x}\x07",
		}).Draw(rt, "prefix")
		msg := rapid.StringMatching(`[a-zA-Z0-9 _-]{1,20}`).Draw(rt, "msg")
		evBytes, err := json.Marshal(map[string]any{
			"type": "item.completed",
			"item": map[string]any{"type": "agent_message", "text": msg},
		})
		if err != nil {
			rt.Fatal(err)
		}
		doneLine := `{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":5}}`
		out := prefix + string(evBytes) + "\n" + prefix + doneLine
		res := ParseCodexExecOutput(out)
		if !res.Completed() || res.Text() != msg {
			rt.Fatalf("ParseCodexExecOutput(%q) = (completed=%v text=%q), want (true, %q)", out, res.Completed(), res.Text(), msg)
		}

		// Deterministic multi-key CodexErrorInfoCode property.
		limitKey := rapid.SampledFrom([]string{"usage_limit_exceeded", "rate_limit_exceeded"}).Draw(rt, "limitKey")
		extraKey := "aa_" + rapid.StringMatching(`[a-z]{1,6}`).Draw(rt, "extraKey")
		rawObj, err := json.Marshal(map[string]any{
			extraKey: 1,
			limitKey: map[string]any{},
		})
		if err != nil {
			rt.Fatal(err)
		}
		for range 8 {
			if got := CodexErrorInfoCode("  ", "", rawObj); got != limitKey {
				rt.Fatalf("CodexErrorInfoCode(%s) = %q, want %q", rawObj, got, limitKey)
			}
		}

		// Claude spaced verbose event array property.
		ws := rapid.StringMatching(`[ \t]{0,4}`).Draw(rt, "ws")
		claudeLine := prefix + "[" + ws + `{"type":"system","subtype":"init"},` + ws +
			`{"type":"result","subtype":"success","is_error":false,"duration_ms":42,"result":` +
			mustJSONString(rt, msg) + `}` + ws + "]"
		cr, ok := ParseClaudeResult(claudeLine)
		if !ok || cr.IsError() || cr.Result() != msg || cr.Millis() != 42 {
			rt.Fatalf("ParseClaudeResult(%q) = (%+v, %v), want result=%q", claudeLine, cr, ok, msg)
		}
	})
}

func mustJSONString(rt *rapid.T, s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		rt.Fatal(err)
	}
	return string(b)
}
