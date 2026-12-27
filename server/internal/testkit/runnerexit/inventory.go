package runnerexit

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/sessionspatch"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// inventory replays the same wire events through each consumer, including a
// sibling finishing on the next list and a sibling that stays in its turn.
func inventory(t *testing.T, consume func(json.RawMessage, []proto.Session)) {
	t.Helper()
	rows := []proto.Session{
		{SessionID: "steady", Status: proto.StatusWorking, Assistant: true, Rev: 3},
		{SessionID: "failed", Status: proto.StatusWorking, Assistant: true, Rev: 4},
		{SessionID: "finishing", Status: proto.StatusWorking, Assistant: true, Rev: 5},
	}
	var sent nodekit.SentList
	var buf bytes.Buffer
	peer := rpc.New("fixture", &buf)
	sent.Send(peer, rows, false, false, false, nil, 0)
	sent.SendExit(peer, func() []proto.Session { return rows }, "failed", "process ended", proto.TurnErrorUser)
	rows[1].Status, rows[1].TurnError = proto.StatusUnknown, "process ended"
	rows[2].Status, rows[2].LastText, rows[2].Rev = proto.StatusDone, "Finished", 6
	sent.Send(peer, rows, false, false, false, nil, 0)
	var history sessionspatch.History
	generation := new(byte)
	dec := json.NewDecoder(&buf)
	for step := range 3 {
		var event struct {
			Event  string
			Params json.RawMessage
		}
		if err := dec.Decode(&event); err != nil || event.Event != "sessions.changed" {
			t.Fatalf("event %d: %s, %v", step, event.Event, err)
		}
		var body struct {
			Sessions   []proto.Session
			Incomplete bool
		}
		if err := json.Unmarshal(event.Params, &body); err != nil {
			t.Fatal(err)
		}
		if _, ok := history.DeliveryState("fixture", generation, true, !body.Incomplete, nil, false); !ok {
			t.Fatalf("legacy hub rejected list %d", step)
		}
		if len(body.Sessions) != len(rows) || step == 1 && body.Sessions[1].TurnError != "process ended" {
			t.Fatalf("unexpected list %d: %s", step, event.Params)
		}
		consume(event.Params, body.Sessions)
	}
}

// CheckMachine checks the actual cache after Machine.onEvent installs each list.
func CheckMachine(t *testing.T, apply func(json.RawMessage) ([]proto.Session, bool)) {
	t.Helper()
	inventory(t, func(raw json.RawMessage, want []proto.Session) {
		got, complete := apply(raw)
		if !complete || len(got) != len(want) {
			t.Fatalf("device cache has %d rows, complete=%v", len(got), complete)
		}
		for i := range want {
			if got[i].SessionID != want[i].SessionID || got[i].Status != want[i].Status || got[i].Rev != want[i].Rev || got[i].TurnError != want[i].TurnError {
				t.Fatalf("device cache changed row %d", i)
			}
		}
	})
}

// CheckFleet checks the full previous-turn records retained by the assistant.
func CheckFleet[P any](t *testing.T, apply func(string, []proto.Session), previous func(string) map[string]P, status func(P) string) {
	t.Helper()
	var before map[string]P
	inventory(t, func(_ json.RawMessage, rows []proto.Session) {
		apply("fixture", rows)
		next := previous("fixture")
		if len(next) != len(rows) {
			t.Fatalf("previous-turn map has %d rows", len(next))
		}
		for _, row := range rows {
			got, ok := next[row.SessionID]
			if !ok || status(got) != row.Status {
				t.Fatalf("missing or stale previous state for %s", row.SessionID)
			}
			if before != nil && row.Status == proto.StatusWorking && !reflect.DeepEqual(before[row.SessionID], got) {
				t.Fatalf("lost running turn for %s", row.SessionID)
			}
			if row.Status == proto.StatusDone && status(before[row.SessionID]) != proto.StatusWorking {
				t.Fatal("lost sibling turn-end edge")
			}
		}
		before = next
	})
}

// ChangingRow encodes consecutive complete lists with a single changed row per step.
func ChangingRow(rows [][2][]byte) func(int) json.RawMessage {
	var params []byte
	return func(n int) json.RawMessage {
		params = append(params[:0], `{"sessions":[`...)
		for i := range rows {
			if i > 0 {
				params = append(params, ',')
			}
			v := n / len(rows)
			if i < n%len(rows) {
				v++
			}
			params = append(params, rows[i][v%2]...)
		}
		return append(params, `]}`...)
	}
}

// ReconnectItems models a transcript with or without its closing duration.
func ReconnectItems(closed bool) []proto.Item {
	items := []proto.Item{
		{ID: "1@abc#0", Kind: proto.KindText, Role: "user", Text: "run"},
		{ID: "2@abc#0", Kind: proto.KindText, Role: "assistant", Text: "reply"},
	}
	if closed {
		items = append(items, proto.Item{
			ID: "2@abc#turn_duration", Kind: "turn_duration", Role: "system",
			TurnDuration: &proto.TurnDuration{DurationMS: 0, Source: "agy_turn_end", ParentUUID: "2@abc", UserItemID: "1@abc#0"},
		})
	}
	return items
}
