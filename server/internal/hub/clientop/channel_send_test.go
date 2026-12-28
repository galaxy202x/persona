package clientop

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestChannelOutcomeOnlyExplicitRefusalCanRelease(t *testing.T) {
	unknown := &rpc.Error{Code: "echo_unconfirmed", Data: json.RawMessage(`{"delivered":"unknown"}`)}
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"ack", nil, db.SendStateDelivered},
		{"offline", &rpc.Error{Code: "machine_offline"}, ""},
		{"busy", &rpc.Error{Code: "busy"}, ""},
		{"busy_in_flight", &rpc.Error{Code: "busy", Data: json.RawMessage(`{"delivered":"yes"}`)}, db.SendStateUnknown},
		{"not_sent", rpc.NotSent(context.DeadlineExceeded), ""},
		{"not_written", rpc.ErrNotWritten, ""},
		{"refused", &rpc.Error{Code: "not_delivered", Data: json.RawMessage(`{"delivered":"none"}`)}, ""},
		{"dialog", &rpc.Error{Code: "dialog_open"}, ""},
		{"node_restarting_bare", &rpc.Error{Code: nodeproto.CodeRestarting, Message: nodeproto.CodeRestarting}, ""},
		{"node_restarting_none", &rpc.Error{Code: nodeproto.CodeRestarting, Data: json.RawMessage(`{"delivered":"none"}`)}, ""},
		{"node_restarting_unknown", &rpc.Error{Code: nodeproto.CodeRestarting, Data: json.RawMessage(`{"delivered":"unknown"}`)}, db.SendStateUnknown},
		{"node_restarting_yes", &rpc.Error{Code: nodeproto.CodeRestarting, Data: json.RawMessage(`{"delivered":"yes"}`)}, db.SendStateUnknown},
		{"node_restarting_ok", &rpc.Error{Code: nodeproto.CodeRestarting, Data: json.RawMessage(`{"ok":true}`)}, db.SendStateUnknown},
		{"node_restarting_queued", &rpc.Error{Code: nodeproto.CodeRestarting, Data: json.RawMessage(`{"queued":true}`)}, db.SendStateUnknown},
		{"node_restarting_dropped", errors.Join(&rpc.Error{Code: nodeproto.CodeRestarting}, rpc.ErrDropped), db.SendStateUnknown},
		{"limit_inbound_not_dispatched", rpc.NotSent(&rpc.Error{Code: rpc.CodeLimitExceeded, Data: json.RawMessage(`{"delivered":"none","not_dispatched":true}`)}), ""},
		{"limit_oversized_reply", &rpc.Error{Code: rpc.CodeLimitExceeded, Message: "rpc: outgoing reply is too large"}, db.SendStateUnknown},
		{"connection", errors.New("connection ended"), db.SendStateUnknown},
		{"deadline", context.DeadlineExceeded, db.SendStateUnknown},
		{"dropped", rpc.NotSent(rpc.ErrDropped), db.SendStateUnknown},
		{"lost_reply", unknown, db.SendStateUnknown},
		{"ambiguous", rpc.NotSent(unknown), db.SendStateUnknown},
		{"no_evidence", &rpc.Error{Code: "echo_unconfirmed"}, db.SendStateUnknown},
		{"bad_receipt", &rpc.Error{Data: json.RawMessage(`{"delivered":false}`)}, db.SendStateUnknown},
		{"accepted", &rpc.Error{Data: json.RawMessage(`{"delivered":"later"}`)}, db.SendStateUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := channelOutcome(tc.err); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
