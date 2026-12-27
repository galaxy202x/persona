package codexstart

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A thread is unused only when all of its rollout was read and says so.
func TestUnusedNeedsAWholeRolloutWithoutAMessageOrATurn(t *testing.T) {
	const meta, settings = `{"type":"session_meta","payload":{"id":"t"}}`, `{"type":"event_msg","payload":{"type":"thread_settings_applied"}}`
	for _, tc := range []struct {
		name, rollout string
		want          bool
	}{
		{"just made", meta + "\n", true},
		{"its settings applied", meta + "\n" + settings + "\n", true},
		{"a turn began", meta + "\n" + `{"type":"event_msg","payload":{"type":"task_started"}}` + "\n", false},
		{"a message", meta + "\n" + `{"type":"response_item","payload":{"type":"message","role":"user"}}` + "\n", false},
		{"a turn's context alone", meta + "\n" + `{"type":"turn_context","payload":{}}` + "\n", false},
		{"a line that nobody knows", meta + "\n" + `{"type":"something_new"}` + "\n", false},
		{"cut off", meta + "\n" + `{"type":"event_`, false},
		{"not written yet", "", false},
		{"settings without a thread", settings + "\n", false},
	} {
		path := filepath.Join(t.TempDir(), "rollout.jsonl")
		if err := os.WriteFile(path, []byte(tc.rollout), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := Unused(path, nil); got != tc.want {
			t.Errorf("%s: unused %v", tc.name, got)
		}
	}
	if Unused(filepath.Join(t.TempDir(), "gone.jsonl"), nil) || Unused("", nil) {
		t.Error("a rollout that is not there tells that nobody used the thread")
	}
}

type codexSaid int

func (c codexSaid) Error() string { return "Codex answered with an error" }
func (c codexSaid) RPCCode() int  { return int(c) }

// Codex says that a thread has a turn, or that it has none to list; anything else is no word that it is unused.
func TestHasTurnUnlessCodexSaysNot(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		err         error
		want        bool
	}{
		{"a turn", `{"data":[{"id":"turn-1","status":"completed"}]}`, nil, true},
		{"none", `{"data":[]}`, nil, false},
		{"before the first message, or a Codex without the method", `{}`, codexSaid(-32600), false},
		{"a paginated thread without a turn, in an older Codex", `{}`, codexSaid(-32601), false},
		{"its history cannot be read", `{}`, codexSaid(-32603), true},
		{"any other error", `{}`, codexSaid(-32000), true},
		{"no answer", `{}`, context.DeadlineExceeded, true},
	} {
		got := HasTurn("thread-1", func(_ context.Context, method string, params, reply any) error {
			if p, err := json.Marshal(params); err != nil || method != "thread/turns/list" || string(p) != `{"threadId":"thread-1","limit":1}` {
				t.Fatalf("%s: asked %s %s, %v", tc.name, method, p, err)
			}
			return errors.Join(json.Unmarshal([]byte(tc.reply), reply), tc.err)
		})
		if got != tc.want {
			t.Errorf("%s: a turn %v", tc.name, got)
		}
	}
}
