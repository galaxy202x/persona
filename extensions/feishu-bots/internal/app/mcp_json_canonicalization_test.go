package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func newMCPContractTestService(t *testing.T) (*Service, ext.Handler, context.Context) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	svc := New("0.1.22", nil)
	prog := svc.Program()
	if _, err := prog.Init(ctx, &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: ExtensionID, Version: "0.1.22", DataDir: t.TempDir()},
			Secrets:   map[string]string{store.SecretKeyName: testRegHexKey},
		},
	}, nil); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	return svc, prog.Namespaces[ext.MCPToolsNamespace], ctx
}

func mcpCall(t *testing.T, ctx context.Context, h ext.Handler, method string, params any) (any, error) {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	return h(ctx, method, raw)
}

func assertInvalidToolError(t *testing.T, err error, context string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected invalid error, got nil", context)
	}
	var extErr *ext.Error
	if !asExtError(err, &extErr) || extErr.Code != "invalid" {
		t.Fatalf("%s: expected invalid error code, got %v", context, err)
	}
}

func asExtError(err error, target **ext.Error) bool {
	e, ok := err.(*ext.Error)
	if ok {
		*target = e
	}
	return ok
}

func TestMCPRequestKeyAlignsWithJSONCaseAndUnicodeFolding(t *testing.T) {
	svc, h, ctx := newMCPContractTestService(t)

	// ASCII case variants of the same arguments must share one request_key so an idempotent
	// retry replays the cached result instead of returning conflict.
	first := wire.MCPToolDoParams{
		Contribution: "feishubots_upsert_bot",
		RequestID:    "fold-ascii",
		Args:         wire.MCPToolArguments(`{"bot_id":"fold-ascii-bot","name":"Fold Bot"}`),
	}
	res1, err := mcpCall(t, ctx, h, "do", first)
	if err != nil {
		t.Fatalf("first folded do failed: %v", err)
	}
	retry := wire.MCPToolDoParams{
		Contribution: "feishubots_upsert_bot",
		RequestID:    "fold-ascii",
		Args:         wire.MCPToolArguments(`{"BOT_ID":"fold-ascii-bot","NAME":"Fold Bot"}`),
	}
	res2, err := mcpCall(t, ctx, h, "do", retry)
	if err != nil {
		t.Fatalf("case-variant replay should reuse the receipt, got %v", err)
	}
	if res1.(wire.MCPToolCallResult).Text != res2.(wire.MCPToolCallResult).Text {
		t.Fatalf("replay result changed: %q vs %q", res1.(wire.MCPToolCallResult).Text, res2.(wire.MCPToolCallResult).Text)
	}

	// Unicode simple case folding (long s U+017F folds to s in encoding/json) must normalize
	// the same way for the idempotency key.
	firstUnicode := wire.MCPToolDoParams{
		Contribution: "feishubots_upsert_bot",
		RequestID:    "fold-unicode",
		Args:         wire.MCPToolArguments(`{"bot_id":"fold-unicode-bot","system_prompt":"alpha"}`),
	}
	if _, err := mcpCall(t, ctx, h, "do", firstUnicode); err != nil {
		t.Fatalf("first unicode-fold do failed: %v", err)
	}
	retryUnicode := wire.MCPToolDoParams{
		Contribution: "feishubots_upsert_bot",
		RequestID:    "fold-unicode",
		Args:         wire.MCPToolArguments(`{"bot_id":"fold-unicode-bot","\u017fystem_prompt":"alpha"}`),
	}
	if _, err := mcpCall(t, ctx, h, "do", retryUnicode); err != nil {
		t.Fatalf("unicode-fold replay should reuse the receipt, got %v", err)
	}
	cfg, ok := svc.store.GetBot("fold-unicode-bot")
	if !ok || cfg.SystemPrompt != "alpha" {
		t.Fatalf("unicode-fold bot not stored correctly: ok=%v cfg=%+v", ok, cfg)
	}
}

func TestMCPRejectsDuplicateFoldedJSONKeys(t *testing.T) {
	svc, h, ctx := newMCPContractTestService(t)

	duplicateCases := []struct {
		name string
		args string
	}{
		{"ascii case duplicate", `{"bot_id":"dup-ascii-bot","name":"First","NAME":"Second"}`},
		{"unicode simple-fold duplicate", `{"bot_id":"dup-unicode-bot","system_prompt":"a","\u017fystem_prompt":"b"}`},
		{"reversed order collision", `{"NAME":"B","bot_id":"collide-bot","name":"A"}`},
	}
	for _, tc := range duplicateCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := mcpCall(t, ctx, h, "do", wire.MCPToolDoParams{
				Contribution: "feishubots_upsert_bot",
				RequestID:    wire.MCPToolRequestID("dup-" + tc.name),
				Args:         wire.MCPToolArguments(tc.args),
			})
			assertInvalidToolError(t, err, tc.name)
		})
	}
	for _, botID := range []string{"dup-ascii-bot", "dup-unicode-bot", "collide-bot"} {
		if _, exists := svc.store.GetBot(botID); exists {
			t.Fatalf("duplicate-key write must not create bot %q", botID)
		}
	}

	// Read and describe paths must also reject ambiguous duplicate folded keys.
	_, err := mcpCall(t, ctx, h, "call", wire.MCPToolCallParams{
		Contribution: "feishubots_list",
		Args:         wire.MCPToolArguments(`{"bot_id":"a","BOT_ID":"b"}`),
	})
	assertInvalidToolError(t, err, "read duplicate folded key")

	_, err = mcpCall(t, ctx, h, "describe", wire.MCPToolCallParams{
		Contribution: "feishubots_upsert_bot",
		Args:         wire.MCPToolArguments(`{"bot_id":"b1","system_prompt":"a","\u017fystem_prompt":"b"}`),
	})
	assertInvalidToolError(t, err, "describe duplicate folded key")

	// Exact duplicate keys are equally ambiguous and must be rejected.
	_, err = mcpCall(t, ctx, h, "call", wire.MCPToolCallParams{
		Contribution: "feishubots_list",
		Args:         wire.MCPToolArguments(`{"bot_id":"a","bot_id":"b"}`),
	})
	assertInvalidToolError(t, err, "exact duplicate key")
}

func TestStrictJSONDecodePreservesIntegerPrecision(t *testing.T) {
	var in meetingTranscriptToolInput
	if err := decodeStrictJSON(json.RawMessage(`{"offset":9007199254740993}`), &in, false); err != nil {
		t.Fatalf("decodeStrictJSON failed: %v", err)
	}
	if in.Offset == nil || *in.Offset != 9007199254740993 {
		t.Fatalf("offset precision lost: %v", in.Offset)
	}
	canonical, err := canonicalizeJSONArgs([]byte(`{"offset":9007199254740993}`))
	if err != nil {
		t.Fatalf("canonicalizeJSONArgs failed: %v", err)
	}
	if !strings.Contains(string(canonical), "9007199254740993") {
		t.Fatalf("canonical JSON lost integer precision: %s", canonical)
	}
	k1, err := requestKey("feishubots_meeting_transcript", json.RawMessage(`{"offset":9007199254740992}`))
	if err != nil {
		t.Fatal(err)
	}
	k2, err := requestKey("feishubots_meeting_transcript", json.RawMessage(`{"offset":9007199254740993}`))
	if err != nil {
		t.Fatal(err)
	}
	if k1 == k2 {
		t.Fatal("distinct large integers collapsed to the same request key")
	}
}

func TestStrictJSONDecodeRejectsOversizedAndDeeplyNestedArguments(t *testing.T) {
	_, h, ctx := newMCPContractTestService(t)

	oversized := `{"bot_id":"` + strings.Repeat("a", maxToolArgsBytes+64) + `"}`
	_, err := mcpCall(t, ctx, h, "call", wire.MCPToolCallParams{
		Contribution: "feishubots_list",
		Args:         wire.MCPToolArguments(oversized),
	})
	assertInvalidToolError(t, err, "oversized arguments")

	deep := `{"bot_id":` + strings.Repeat("[", 200) + strings.Repeat("]", 200) + `}`
	_, err = mcpCall(t, ctx, h, "call", wire.MCPToolCallParams{
		Contribution: "feishubots_list",
		Args:         wire.MCPToolArguments(deep),
	})
	assertInvalidToolError(t, err, "deeply nested arguments")

	// Root object is depth 1; each nested array adds one level.
	atLimit := `{"x":` + strings.Repeat("[", 62) + `1` + strings.Repeat("]", 62) + `}`
	if _, err := canonicalizeJSONArgs([]byte(atLimit)); err != nil {
		t.Fatalf("depth %d should be accepted: %v", maxToolArgsDepth, err)
	}
	overLimit := `{"x":` + strings.Repeat("[", 63) + `1` + strings.Repeat("]", 63) + `}`
	if _, err := canonicalizeJSONArgs([]byte(overLimit)); !errors.Is(err, errJSONTooDeep) {
		t.Fatalf("depth %d error = %v, want errJSONTooDeep", maxToolArgsDepth+1, err)
	}
}

func TestHTTPAutoJoinRejectsDuplicateFoldedJSONKeys(t *testing.T) {
	_, h, _ := newTestHTTPService(t, "http://127.0.0.1:1")
	for _, body := range []string{
		`{"meeting_no":"258206453","MEETING_NO":"369258147"}`,
		`{"meeting_no":"258206453","meeting_no":"369258147"}`,
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/meetings/auto-join", strings.NewReader(body))
		req.Header.Set("X-Persona-Role", "extension")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("duplicate-key body %s status = %d, want 400 (body=%s)", body, rec.Code, rec.Body.String())
		}
	}
}
