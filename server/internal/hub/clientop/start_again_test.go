package clientop

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func startResult(t *testing.T, status int, body string, reconcile bool) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(struct {
		Status         int    `json:"status"`
		Body           []byte `json:"body"`
		ReconcileStart bool   `json:"reconcile_start,omitempty"`
	}{status, []byte(body), reconcile})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// #42570: the claim's mark is stored beside the target, never in the digest, and only for a deduplicating manager.
func TestClaimTargetMarksOnlyADeduplicatingStart(t *testing.T) {
	plain := devicewire.ClientOpTarget("/api/v1/assistant/conversations", "manager=assistant")
	marked := ClaimTarget("assistant_start", plain, true)
	var fields map[string]any
	if err := json.Unmarshal(marked, &fields); err != nil || len(fields) != 3 || fields["start_dedup"] != true ||
		fields["path"] != "/api/v1/assistant/conversations" || fields["query"] != "manager=assistant" {
		t.Fatalf("marked target %s, %v", marked, err)
	}
	for name, got := range map[string]json.RawMessage{
		"manager without the capability": ClaimTarget("assistant_start", plain, false),
		"another kind":                   ClaimTarget("message", plain, true),
	} {
		if string(got) != string(plain) || startDedup(got) {
			t.Errorf("%s: target %s, want %s", name, got, plain)
		}
	}
	if got := ClaimTarget("assistant_start", json.RawMessage(`[]`), true); string(got) != `[]` {
		t.Errorf("a target that is no object became %s", got)
	}
	if !startDedup(marked) || startDedup(json.RawMessage(`{"start_dedup":"true"}`)) || startDedup(nil) {
		t.Error("the mark is read only as the boolean the claim wrote")
	}
}

func TestStartInDoubt(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	plain := devicewire.ClientOpTarget("/api/v1/assistant/conversations", "manager=assistant")
	marked := ClaimTarget("assistant_start", plain, true)
	recent, old := now.Add(-LateFinish+time.Second), now.Add(-LateFinish)
	const doubt, lost, timedOut, refused, started = `{"code":"node_unreachable","delivered":"unknown","retryable":false}`,
		`{"code":"assistant_in_doubt","delivered":"unknown"}`, `{"code":"op_timed_out","delivered":"unknown"}`,
		`{"code":"internal"}`, `{"code":"deadline","delivered":"yes"}`
	for _, tc := range []struct {
		name string
		op   db.ClientOp
		want bool
	}{
		{"the computer dropped out", db.ClientOp{State: "unknown", Target: marked, Result: startResult(t, 502, doubt, false)}, true},
		{"reply lost", db.ClientOp{State: "unknown", Target: marked, Result: startResult(t, 502, lost, true)}, true},
		{"timed out", db.ClientOp{State: "unknown", Target: marked, Result: timeoutResultJSON()}, true},
		{"hub restarted", db.ClientOp{State: "unknown", Target: marked, RecoveredAt: &old}, true},
		{"restored without a result", db.ClientOp{State: "unknown", Target: marked}, true},
		{"the slot switched away from may still finish", db.ClientOp{State: "unknown", Target: marked, RecoveredAt: &recent}, false},
		{"an older hub's lost reply", db.ClientOp{State: "unknown", Target: plain, Result: startResult(t, 502, lost, true)}, true},
		{"legacy lost reply", db.ClientOp{State: "unknown", Target: plain, Result: startResult(t, 502, lost, false)}, false},
		{"legacy doubt", db.ClientOp{State: "unknown", Target: plain, Result: startResult(t, 502, doubt, false)}, false},
		{"legacy timeout", db.ClientOp{State: "unknown", Target: plain, Result: timeoutResultJSON()}, false},
		{"legacy restart", db.ClientOp{State: "unknown", Target: plain, RecoveredAt: &old}, false},
		{"a refusal that says nothing of delivery", db.ClientOp{State: "unknown", Target: marked, Result: startResult(t, 500, refused, false)}, false},
		{"accepted and then failed", db.ClientOp{State: "unknown", Target: marked, Result: startResult(t, 504, started, false)}, false},
		{"unreadable result", db.ClientOp{State: "unknown", Target: marked, Result: json.RawMessage(`[]`)}, false},
		{"pending", db.ClientOp{State: "pending", Target: marked}, false},
		{"done", db.ClientOp{State: "done", Target: marked, Result: startResult(t, 200, `{}`, false)}, false},
		{"failed", db.ClientOp{State: "failed", Target: marked, Result: startResult(t, 503, `{"delivered":"none"}`, false)}, false},
	} {
		tc.op.Kind = "assistant_start"
		if got := StartInDoubt(&tc.op, now); got != tc.want {
			t.Errorf("%s: StartInDoubt = %v, want %v", tc.name, got, tc.want)
		}
		tc.op.Kind = "start"
		if StartInDoubt(&tc.op, now) {
			t.Errorf("%s: another kind may be asked about again", tc.name)
		}
	}
	if StartInDoubt(nil, now) {
		t.Error("no receipt is in doubt")
	}
}

func TestStartSettled(t *testing.T) {
	for _, tc := range []struct {
		name        string
		fromManager bool
		status      int
		body        string
		want        bool
	}{
		{"the conversation", true, 200, `{"session":{"session_id":"s1"}}`, true},
		{"nothing was started", true, 503, `{"code":"launcher_missing","delivered":"none","retryable":false}`, true},
		{"nothing was started, no word on a retry", true, 400, `{"delivered":"none"}`, true},
		{"nothing delivered this time", true, 503, `{"code":"node_unreachable","delivered":"none","retryable":true}`, false},
		{"still in doubt", true, 502, `{"code":"assistant_in_doubt","delivered":"unknown"}`, false},
		{"a success that doubts itself", true, 200, `{"delivered":"unknown"}`, false},
		{"operation id refused", true, 409, `{"code":"op_id_reused"}`, false},
		{"refused before the record was read", true, 400, `{"error":"space is not registered"}`, false},
		{"manager failed", true, 500, `{"error":"internal"}`, false},
		{"the hub's own success", false, 200, `{}`, false},
		{"the hub's own refusal", false, 503, `{"code":"assistant_offline","delivered":"none","retryable":false}`, false},
	} {
		if got := StartSettled(tc.fromManager, tc.status, []byte(tc.body)); got != tc.want {
			t.Errorf("%s: StartSettled = %v, want %v", tc.name, got, tc.want)
		}
	}
}

type takeBackStore struct {
	taken bool
	err   error
	id    string
	state string
}

func (s *takeBackStore) ReopenClientOp(_ context.Context, id, state string) (bool, error) {
	s.id, s.state = id, state
	return s.taken, s.err
}

func TestTakeBackNeedsTheStoreToTakeTheReceipt(t *testing.T) {
	op := &db.ClientOp{ID: "op-1", State: "unknown"}
	store := &takeBackStore{taken: true}
	if !TakeBack(store, op) || store.id != "op-1" || store.state != "unknown" {
		t.Fatalf("taken with %+v", store)
	}
	if TakeBack(&takeBackStore{}, op) || TakeBack(&takeBackStore{taken: true, err: errors.New("down")}, op) || TakeBack(struct{}{}, op) {
		t.Fatal("a receipt another retry took, a failed store or a store that cannot reopen gave the receipt away")
	}
}

// The mark belongs to the stored receipt: the apps read the target they sent.
func TestReadViewStripsTheClaimMark(t *testing.T) {
	plain := devicewire.ClientOpTarget("/api/v1/assistant/conversations", "manager=assistant")
	op := &db.ClientOp{ID: "op-1", Kind: "assistant_start", State: "unknown", Target: ClaimTarget("assistant_start", plain, true),
		Result: startResult(t, 502, `{"delivered":"unknown"}`, false)}
	raw, err := json.Marshal(ReadView(context.Background(), nil, op, i18n.En, time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Target map[string]any `json:"target"`
	}
	if err := json.Unmarshal(raw, &got); err != nil || len(got.Target) != 2 || got.Target["query"] != "manager=assistant" {
		t.Fatalf("view %s, %v", raw, err)
	}
	if !startDedup(op.Target) {
		t.Fatal("reading the receipt changed the stored target")
	}
	unmarked := &db.ClientOp{Kind: "assistant_start", State: "done", Target: plain}
	if stripStartDedup(unmarked) != unmarked {
		t.Fatal("an unmarked receipt was copied")
	}
}
