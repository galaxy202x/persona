//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type recoveryStore struct {
	platformtest.ChannelStore
	settled         chan db.ChannelAdmission
	checkpointSaved chan db.ChannelAdmission
	checkCtx        func(context.Context, db.ChannelAdmission)
}

func (s *recoveryStore) UpdateChannelAdmission(ctx context.Context, row db.ChannelAdmission, settings map[string]any, expected map[string]int64) (bool, error) {
	if s.checkCtx != nil {
		s.checkCtx(ctx, row)
	}
	ok, err := s.ChannelStore.UpdateChannelAdmission(ctx, row, settings, expected)
	if ok {
		if row.State != assistantwire.ChannelAccepted {
			s.settled <- row
		} else if s.checkpointSaved != nil && len(row.Checkpoint) > 0 {
			select {
			case s.checkpointSaved <- row:
			default:
			}
		}
	}
	return ok, err
}

func TestAcceptedChannelMessageSurvivesRestartRefusal(t *testing.T) {
	store := &recoveryStore{settled: make(chan db.ChannelAdmission, 1)}
	run := channel.Run{ID: "examplechat_one", Channel: "examplechat", ReplyTo: "one", MachineID: machine, SessionID: session, MsgIDs: []string{"examplechat-one"}, Started: time.Now()}
	checkpoint, err := json.Marshal(map[string]any{"turn": map[string]any{"run": run, "send": map[string]string{"session_id": session, "client_msg_id": run.MsgIDs[0], "text": "Continue"}}})
	if err != nil {
		t.Fatal(err)
	}
	seq, err := store.InsertChannelAdmission(t.Context(), db.ChannelAdmission{ChannelAdmissionRef: db.ChannelAdmissionRef{Channel: run.Channel}, MessageID: run.ReplyTo, Checkpoint: checkpoint, Payload: []byte(`{"Message":{"id":"one","text":"Continue"}}`)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := &conversationHub{sent: map[string][]string{}, sending: func(n int) error {
		if n == 1 {
			return &rpc.Error{Code: "node_restarting"}
		}
		return nil
	}}
	waiting := make(chan struct{}, 1)
	s := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return store }, Logf: func(format string, args ...any) {
		if strings.HasPrefix(format, "channels: deliver admission") {
			select {
			case waiting <- struct{}{}:
			default:
			}
		}
	}})
	t.Cleanup(s.Close)
	// A provider redelivery loads the existing queue before deduplication.
	if err := s.ChannelReceive(t.Context(), assistant.ChannelReceive{Channel: run.Channel, Message: json.RawMessage(`{"id":"one","text":"Continue"}`)}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-waiting:
	case row := <-store.settled:
		t.Fatalf("premature settlement: %s", row.State)
	case <-time.After(5 * time.Second):
		t.Fatal("no refusal")
	}
	row, err := store.ChannelAdmission(t.Context(), seq)
	if err != nil || row.State != assistantwire.ChannelAccepted || len(row.Payload) == 0 || len(row.Checkpoint) == 0 || row.Notice != "" {
		t.Fatalf("lost pending receipt: state=%s err=%v", row.State, err)
	}
	s.NodeConnected(t.Context(), machine)
	select {
	case row = <-store.settled:
		asks, sent := h.seen()
		if row.State != assistantwire.ChannelDelivered || len(asks) != 1 || asks[0]["client_msg_id"] != run.MsgIDs[0] || len(sent) != 0 {
			t.Fatalf("state=%s sends=%d notices=%d", row.State, len(asks), len(sent))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("recovery missed the pending message")
	}
}

type timeoutRecoveryHub struct {
	conversationHub
	mu            sync.Mutex
	sendCalls     int
	echoCalls     int
	echoDeadlines []time.Duration
}

func (h *timeoutRecoveryHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistantwire.DeviceSessionSendOnce:
		h.mu.Lock()
		h.sendCalls++
		h.mu.Unlock()
		return nil, context.DeadlineExceeded
	case proto.MethodSessionEchoStatus:
		h.mu.Lock()
		h.echoCalls++
		n := h.echoCalls
		if dl, ok := ctx.Deadline(); ok {
			h.echoDeadlines = append(h.echoDeadlines, time.Until(dl))
		}
		h.mu.Unlock()
		if n >= 3 {
			return json.Marshal(proto.SessionEchoStatus{State: proto.EchoSeen})
		}
		return json.Marshal(proto.SessionEchoStatus{State: proto.EchoUnknown})
	}
	return h.conversationHub.DeviceCall(ctx, call)
}

func TestDispatchSendTimeoutCheckpointsWithFreshContextAndOnlyProbesEcho(t *testing.T) {
	var saveCtxDeadlines []time.Duration
	var mu sync.Mutex
	store := &recoveryStore{
		settled:         make(chan db.ChannelAdmission, 1),
		checkpointSaved: make(chan db.ChannelAdmission, 4),
		checkCtx: func(ctx context.Context, row db.ChannelAdmission) {
			if row.State == assistantwire.ChannelAccepted && strings.Contains(string(row.Checkpoint), `"check_since"`) {
				if ctx.Err() != nil {
					t.Errorf("checkpoint save received expired ctx: %v", ctx.Err())
				}
				if dl, ok := ctx.Deadline(); ok {
					mu.Lock()
					saveCtxDeadlines = append(saveCtxDeadlines, time.Until(dl))
					mu.Unlock()
				}
			}
		},
	}
	run := channel.Run{ID: "examplechat_timeout", Channel: "examplechat", ReplyTo: "timeout", MachineID: machine, SessionID: session, MsgIDs: []string{"examplechat-timeout"}, Started: time.Now()}
	checkpoint, err := json.Marshal(map[string]any{"turn": map[string]any{"run": run, "send": map[string]string{"session_id": session, "client_msg_id": run.MsgIDs[0], "text": "Timeout check"}}})
	if err != nil {
		t.Fatal(err)
	}
	seq, err := store.InsertChannelAdmission(t.Context(), db.ChannelAdmission{ChannelAdmissionRef: db.ChannelAdmissionRef{Channel: run.Channel}, MessageID: run.ReplyTo, Checkpoint: checkpoint, Payload: []byte(`{"Message":{"id":"timeout","text":"Timeout check"}}`)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := &timeoutRecoveryHub{conversationHub: conversationHub{sent: map[string][]string{}}}
	s := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
	t.Cleanup(s.Close)
	if err := s.ChannelReceive(t.Context(), assistant.ChannelReceive{Channel: run.Channel, Message: json.RawMessage(`{"id":"timeout","text":"Timeout check"}`)}); err != nil {
		t.Fatal(err)
	}
	select {
	case cpRow := <-store.checkpointSaved:
		if !strings.Contains(string(cpRow.Checkpoint), `"check_since"`) {
			t.Fatalf("checkpoint missing check_since: %s", cpRow.Checkpoint)
		}
	case row := <-store.settled:
		t.Fatalf("premature settlement before echo confirmation: %s", row.State)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for check_since checkpoint")
	}
	// Wake via NodeConnected; retry must only call echo_status and never resend.
	s.NodeConnected(t.Context(), machine)
	select {
	case row := <-store.settled:
		if row.State != assistantwire.ChannelDelivered {
			t.Fatalf("settled state = %s, want delivered", row.State)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for echo-confirmed delivery")
	}
	h.mu.Lock()
	sends, echoes, echoDeadlines := h.sendCalls, h.echoCalls, append([]time.Duration(nil), h.echoDeadlines...)
	h.mu.Unlock()
	if sends != 1 || echoes != 3 {
		t.Fatalf("sends=%d echoes=%d, want sends=1 echoes=3", sends, echoes)
	}
	mu.Lock()
	gotSaveDeadlines := append([]time.Duration(nil), saveCtxDeadlines...)
	mu.Unlock()
	if len(gotSaveDeadlines) == 0 || gotSaveDeadlines[0] > 15*time.Second {
		t.Fatalf("checkpoint save did not use independent short timeout: %v", gotSaveDeadlines)
	}
	if len(echoDeadlines) == 0 || echoDeadlines[0] > 15*time.Second {
		t.Fatalf("echo probe did not use independent short timeout: %v", echoDeadlines)
	}
	if row, err := store.ChannelAdmission(t.Context(), seq); err != nil || row.State != assistantwire.ChannelDelivered {
		t.Fatalf("final row state=%s err=%v", row.State, err)
	}
}

type prepRestartHub struct {
	conversationHub
	startCalls atomic.Int32
	sends      atomic.Int32
}

func (h *prepRestartHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{
			"complete": true,
			"devices":  []assistantwire.Device{{ID: machine, Name: "Worker", Online: true, Reachable: true}},
		})
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{
			"sessions": []proto.Session{{SessionID: session, MachineID: machine, Assistant: true, Status: proto.StatusIdle}},
		})
	case assistantwire.DeviceChannelStart:
		var req assistantwire.ChannelStartRequest
		_ = json.Unmarshal(call.Params, &req)
		if req.ID == "" {
			if h.startCalls.Add(1) == 1 {
				return nil, &rpc.Error{Code: "node_restarting"}
			}
			return json.Marshal(assistantwire.ChannelStartResult{Epoch: "ep-1"})
		}
		h.sends.Add(1)
		return json.Marshal(proto.Session{SessionID: "s-new", MachineID: machine, Assistant: true})
	}
	return h.conversationHub.DeviceCall(ctx, call)
}

func TestChannelReceivePreparationRestartQueuesAndDrainsOnReconnect(t *testing.T) {
	store := &recoveryStore{
		settled:         make(chan db.ChannelAdmission, 1),
		checkpointSaved: make(chan db.ChannelAdmission, 4),
	}
	// Set channel target to "new" so preparation exercises prepareChannelFirstTurn.
	rawPrefs, _ := json.Marshal(map[string]any{"examplechat": map[string]any{"target": map[string]any{"kind": "new"}}})
	store.SetRaw("channels", rawPrefs)
	h := &prepRestartHub{conversationHub: conversationHub{sent: map[string][]string{}}}
	waiting := make(chan struct{}, 1)
	s := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return store }, Logf: func(format string, args ...any) {
		if strings.HasPrefix(format, "channels: deliver admission") {
			select {
			case waiting <- struct{}{}:
			default:
			}
		}
	}})
	t.Cleanup(s.Close)
	if err := s.ChannelReceive(t.Context(), assistant.ChannelReceive{Channel: "examplechat", Message: json.RawMessage(`{"id":"prep-1","text":"Start after restart"}`)}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-waiting:
	case row := <-store.settled:
		t.Fatalf("preparation refusal settled prematurely: %s", row.State)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for preparation retry")
	}
	rows, err := store.PendingChannelAdmissions(t.Context())
	if err != nil || len(rows) != 1 {
		t.Fatalf("pending rows = %v err=%v, want 1", rows, err)
	}
	s.NodeConnected(t.Context(), machine)
	select {
	case row := <-store.settled:
		_, sent := h.seen()
		if row.State != assistantwire.ChannelDelivered || h.sends.Load() != 1 || len(sent) != 0 {
			t.Fatalf("state=%s sends=%d notices=%d", row.State, h.sends.Load(), len(sent))
		}
		select {
		case cpRow := <-store.checkpointSaved:
			var cp struct {
				LeaseIssuedAt time.Time `json:"lease_issued_at"`
			}
			if err := json.Unmarshal(cpRow.Checkpoint, &cp); err != nil || cp.LeaseIssuedAt.IsZero() {
				t.Fatalf("initial lease checkpoint missing lease_issued_at: %s err=%v", cpRow.Checkpoint, err)
			}
		default:
			t.Fatal("expected initial lease checkpoint to be saved")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("NodeConnected did not wake preparation-queued admission")
	}
}
