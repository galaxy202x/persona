//go:build !node_shard || node_assistant

package node

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A refused turn ends on a model_refusal_no_fallback row plus Claude Code's synthetic refusal reply; Persona never replays it automatically.
const (
	refusalStopPrompt = `{"type":"user","uuid":"u1","timestamp":"2026-01-01T12:00:00Z","isSidechain":false,"message":{"role":"user","content":"Sample request"}}`
	refusalStopRow    = `{"type":"system","subtype":"model_refusal_no_fallback","uuid":"r1","parentUuid":"u1","timestamp":"2026-01-01T12:00:01Z","isSidechain":false,"trigger":"refusal","originalModel":"primary-model","apiRefusalCategory":"synthetic-policy","apiRefusalExplanation":"Upstream refused the request","refusedUserMessageUuid":"u1"}`
	refusalStopText   = "API Error: Opus 5.5's safeguards flagged this message"
	// The newer frontier refusal banner names no safeguard and asks for a new session; its synthetic reply says refusal in stop_details instead of stop_reason.
	refusalFrontierText = "API Error: Opus 5.5 can't help with this. Start a new session to continue."
)

func refusalStopReply(extra string) string {
	return refusalReplyLine(extra, refusalStopText, `"stop_reason":"refusal",`)
}

func refusalFrontierReply(extra string) string {
	return refusalReplyLine(extra, refusalFrontierText,
		`"stop_reason":"end_turn","stop_details":{"type":"refusal","category":"frontier_llm","explanation":"Upstream refused the request"},`)
}

func refusalReplyLine(extra, text, stop string) string {
	return `{"type":"assistant","uuid":"e","parentUuid":"r1","timestamp":"2026-01-01T12:00:02Z","isSidechain":false,` + extra +
		`"message":{"id":"m-e","model":"<synthetic>","role":"assistant",` + stop +
		`"usage":{"input_tokens":0,"output_tokens":0},"content":[{"type":"text","text":"` + text + `"}]}}`
}

func TestAssistantDoesNotRecoverARefusalStopWithoutFallback(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, tc := range []struct {
		name, extra, text string
		reply             func(string) string
		recorded          bool
	}{
		{"an API error record without a code", `"isApiErrorMessage":true,`, refusalStopText, refusalStopReply, true},
		{"an API error record with a request error", `"isApiErrorMessage":true,"error":"invalid_request","apiErrorStatus":400,`, refusalStopText, refusalStopReply, true},
		{"a plain synthetic reply", ``, refusalStopText, refusalStopReply, false},
		{"the frontier banner", `"isApiErrorMessage":true,"error":"invalid_request","apiErrorStatus":400,`, refusalFrontierText, refusalFrontierReply, true},
		{"the frontier banner, no record", ``, refusalFrontierText, refusalFrontierReply, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := assistantNode(t)
			path := writeRefusalTranscript(t, n, id, refusalStopPrompt, refusalStopRow, tc.reply(tc.extra))
			st, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			m := readQuickMeta(path, st)
			if m.modelFallback != nil || m.turnErr.code == proto.TurnErrorModelFallbackUnavailable {
				t.Fatalf("a stop without fallback read as a fallback: %+v, code %q", m.modelFallback, m.turnErr.code)
			}
			kinds := n.claudeResultKinds(id)
			if slices.Contains(kinds, assistantRecordKind) != tc.recorded || len(kinds) > 0 && kinds[0] == proto.TurnErrorUsageLimit {
				t.Fatalf("the refusal's record read as %v", kinds)
			}
			if assistantRecoverable(true, tc.text, kinds) {
				t.Fatalf("a safeguards refusal must not be recovered (kinds %v)", kinds)
			}
		})
	}
}

// Claude Code's own fallback to a model the gateway does not serve ends in a 404 that stays the user's to fix (model_fallback_unavailable, #2203).
func TestAssistantLeavesAnUnservedFallbackToTheUser(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	const missing = "API Error: 404 fallback-model is not available"
	n := assistantNode(t)
	fallback := strings.ReplaceAll(refusalStopRow, "model_refusal_no_fallback", "model_refusal_fallback")
	fallback = strings.ReplaceAll(fallback, `"originalModel"`, `"scope":"session","fallbackModel":"fallback-model","originalModel"`)
	notFound := `{"type":"assistant","uuid":"e","parentUuid":"r1","timestamp":"2026-01-01T12:00:02Z","isSidechain":false,"isApiErrorMessage":true,` +
		`"error":"model_not_found","apiErrorStatus":404,"message":{"id":"m-e","model":"<synthetic>","role":"assistant",` +
		`"content":[{"type":"text","text":"` + missing + `"}]}}`
	path := writeRefusalTranscript(t, n, id, refusalStopPrompt, fallback, notFound)
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if m := readQuickMeta(path, st); m.turnErr.code != proto.TurnErrorModelFallbackUnavailable {
		t.Fatalf("the unserved fallback's 404: code %q", m.turnErr.code)
	}
	if kinds := n.claudeResultKinds(id); assistantRecoverable(true, missing, kinds) {
		t.Fatalf("the unserved fallback's 404 is replayed (kinds %v)", kinds)
	}
}

func writeFakeClaudeBash(t *testing.T, script string) *cliFixture {
	t.Helper()
	f := cliTestBash(t)
	replaceFakeClaude(t, fakeCLIAuthStatus+script)
	return f
}

// Real result handler + fake CLI: a safeguards refusal makes no resend or model switch, goes idle once, and lets the owner switch models with refusal pruning intact.
func TestAssistantSafeguardsRefusalStopsWithoutResendAndAllowsOwnerSwitch(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		reply      func(string) string
	}{
		{"safeguards", refusalStopText, refusalStopReply},
		{"frontier", refusalFrontierText, refusalFrontierReply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shText := strings.ReplaceAll(tc.text, "'", `'\''`)
			f := writeFakeClaudeBash(t, `case "$*" in *--include-partial-messages*) printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv" ;; esac
echo '{"type":"system","subtype":"init"}'
echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'
model=claude-opus-5-5; case "$*" in *'--model claude-sonnet-5'*) model=claude-sonnet-5 ;; esac
while IFS= read -r line; do case "$line" in
  *'"subtype":"initialize"'*) echo '{"type":"control_response","response":{"subtype":"success","request_id":"persona-models","response":{"models":[{"value":"default","resolvedModel":"claude-opus-5-5[1m]"},{"value":"opus","resolvedModel":"claude-opus-5-5[1m]"},{"value":"opus[1m]","resolvedModel":"claude-opus-5-5[1m]"},{"value":"sonnet","resolvedModel":"claude-opus-5-5[1m]"},{"value":"sonnet[1m]","resolvedModel":"claude-opus-5-5[1m]"},{"value":"haiku","resolvedModel":"claude-opus-5-5[1m]"},{"value":"opusplan"},{"value":"claude-sonnet-5","resolvedModel":"claude-sonnet-5"}]}}}' ;;
  *'"type":"user"'*)
    printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
    printf '{"type":"stream_event","event":{"type":"message_start","message":{"model":"%s","usage":{"input_tokens":5}}},"parent_tool_use_id":null}\n' "$model"
    if [ "$model" = claude-sonnet-5 ]; then
      echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"answered by sonnet"}},"parent_tool_use_id":null}'
      echo '{"type":"result","subtype":"success","is_error":false,"result":"answered by sonnet"}'
    else
      echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"`+shText+`"}'
    fi ;;
esac; done`)
			id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "original request", nil, "", "")
			if err != nil {
				t.Fatal(err)
			}
			f.idle(t, id)
			if got := strings.Count(f.file("user.jsonl"), `"type":"user"`); got != 1 {
				t.Fatalf("refusal triggered %d requests, want 1 (argv:\n%s)", got, f.file("cli-argv"))
			}
			if got := len(strings.Split(strings.TrimSpace(f.file("cli-argv")), "\n")); got != 1 {
				t.Fatalf("refusal restarted CLI %d times, want 1", got)
			}
			if p := f.proc(id); p == nil || p.busy || !strings.Contains(p.turnError, tc.text) || f.n.recoveryReg().Lookup(id) != nil {
				t.Fatalf("idle state after refusal: proc=%+v recovery=%v", p, f.n.recoveryReg().Lookup(id))
			}
			path := filepath.Join(f.dir, id+".jsonl")
			kept := []string{
				`{"type":"user","uuid":"u0","timestamp":"2026-01-01T11:59:00Z","isSidechain":false,"message":{"role":"user","content":"kept"}}`,
				`{"type":"assistant","uuid":"a0","parentUuid":"u0","timestamp":"2026-01-01T11:59:01Z","isSidechain":false,"message":{"id":"m0","model":"claude-opus-5-5","role":"assistant","content":[{"type":"text","text":"ok"}]}}`,
			}
			lines := append(append([]string{}, kept...), refusalStopPrompt, refusalStopRow, tc.reply(`"isApiErrorMessage":true,`))
			if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			f.n.setPath(id, path)
			if _, err := f.n.assistantSend(context.Background(), id, "", "claude", "try sonnet", nil, "", "", modelExecution{Model: "claude-sonnet-5", Fingerprint: "fp-sonnet"}); err != nil {
				t.Fatal(err)
			}
			f.idle(t, id)
			if got, err := os.ReadFile(path); err != nil || string(got) != strings.Join(kept, "\n")+"\n" {
				t.Fatalf("refused tail was not pruned before owner switch (err=%v):\n%s", err, got)
			}
			if p2 := f.proc(id); !strings.Contains(f.file("cli-argv"), "--model claude-sonnet-5") || p2 == nil || p2.model.Model != "claude-sonnet-5" || p2.turnError != "" {
				t.Fatalf("owner switch failed: proc=%+v argv=%s", p2, f.file("cli-argv"))
			}
		})
	}
}

// A safeguards refusal arriving mid-chain (started for a transient 404) ends the chain immediately without trying another model.
func TestAssistantMidChainSafeguardsRefusalStopsImmediately(t *testing.T) {
	f := writeFakeClaudeBash(t, `case "$*" in *--include-partial-messages*) printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv" ;; esac
echo '{"type":"system","subtype":"init"}'
echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'
model=primary-model; case "$*" in *'--model fallback-model'*) model=fallback-model ;; *'--model third-model'*) model=third-model ;; esac
while IFS= read -r line; do case "$line" in
  *'"subtype":"initialize"'*) echo '{"type":"control_response","response":{"subtype":"success","request_id":"persona-models","response":{"models":[{"value":"default"},{"value":"primary-model","resolvedModel":"primary-model"},{"value":"fallback-model","resolvedModel":"fallback-model"},{"value":"third-model","resolvedModel":"third-model"}]}}}' ;;
  *'"type":"user"'*)
    printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
    printf '{"type":"stream_event","event":{"type":"message_start","message":{"model":"%s","usage":{"input_tokens":5}}},"parent_tool_use_id":null}\n' "$model"
    if [ "$model" = primary-model ]; then echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"There is an issue with the selected model (primary-model). It may not exist or you may not have access to it."}'
    elif [ "$model" = fallback-model ]; then echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: Opus 5.5'\''s safeguards flagged this message"}'
    else echo '{"type":"result","subtype":"success","is_error":false,"result":"should not run third-model"}'; fi ;;
esac; done`)
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "start", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if got := strings.Count(f.file("user.jsonl"), `"type":"user"`); got != 3 || strings.Contains(f.file("cli-argv"), "--model third-model") {
		t.Fatalf("mid-chain refusal: attempts=%d argv=\n%s", got, f.file("cli-argv"))
	}
	if p := f.proc(id); p == nil || p.busy || !strings.Contains(p.turnError, "safeguards flagged") || f.n.recoveryReg().Lookup(id) != nil {
		t.Fatalf("mid-chain refusal state: proc=%+v recovery=%v", p, f.n.recoveryReg().Lookup(id))
	}
}
