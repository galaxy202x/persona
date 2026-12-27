package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type terminalInventory struct {
	ports.Devices
	row         atomic.Pointer[proto.Session]
	placeholder atomic.Bool
}

func (d *terminalInventory) Sessions(string) ([]proto.Session, bool) {
	return []proto.Session{*d.row.Load()}, true
}
func (d *terminalInventory) AppendSessions(dst []proto.Session, _ string) ([]proto.Session, bool) {
	return append(dst, *d.row.Load()), true
}
func (d *terminalInventory) SessionsWhere(_ string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	row := *d.row.Load()
	if keep(&row) {
		return []proto.Session{row}, true
	}
	return nil, true
}
func (d *terminalInventory) Session(_, id string) (proto.Session, bool) {
	row := *d.row.Load()
	return row, row.SessionID == id
}
func (d *terminalInventory) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	if method == "session.screen" {
		if d.placeholder.Load() {
			return json.Marshal(map[string]string{"text": "Waiting for the terminal"})
		}
		text := "Bash command\n\n   ls\n   List files\n\n Do you want to proceed?\n ❯ 1. Yes\n   2. No"
		return json.Marshal(map[string]string{"text": text, "dialog_rev": "rev1"})
	}
	return d.Devices.CallNode(ctx, machine, method, raw)
}

type terminalHub struct {
	*grouptest.Node
	shown chan proto.Interaction
	ended chan assistantwire.FleetResolved
}

func (h *terminalHub) Tell(event string, payload any) error {
	switch event {
	case assistantwire.EventFleetInteraction:
		if p := payload.(assistantwire.FleetInteraction).Interaction; p.Kind == proto.IxScreen {
			h.shown <- p
		}
	case assistantwire.EventFleetResolved:
		h.ended <- payload.(assistantwire.FleetResolved)
	}
	return nil
}

func nextValue[T any](t *testing.T, values <-chan T) T {
	t.Helper()
	select {
	case value := <-values:
		return value
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for a fleet event")
		var zero T
		return zero
	}
}

func TestEndedTerminalWithdrawsOnlyItsCurrentScreen(t *testing.T) {
	for _, mode := range []string{"process exit", "archive before next inventory"} {
		t.Run(mode, func(t *testing.T) {
			node := grouptest.Inventory("computer")
			d := &terminalInventory{Devices: node.Fleet()}
			row := proto.Session{MachineID: "computer", SessionID: "session", Agent: "claude", PaneID: "pane", Status: proto.StatusBlocked}
			d.row.Store(&row)
			h := &terminalHub{Node: node, shown: make(chan proto.Interaction, 8), ended: make(chan assistantwire.FleetResolved, 8)}
			st := &platformtest.MemStore{}
			svc := assistant.New(assistant.Options{ID: "assistant", Hub: h, Devices: d, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf})
			t.Cleanup(svc.Close)
			report := func() { svc.NodeEvent("computer", "sessions.changed", json.RawMessage(`{}`)) }
			report()
			card := nextValue(t, h.shown)
			closed := row
			if mode == "process exit" {
				// The shell remains and the engine's blocked status has not caught up with the exit.
				closed.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopExit}
				d.row.Store(&closed)
				report()
			} else {
				closed.Status, closed.PaneID = proto.StatusOffline, ""
				d.row.Store(&closed)
				r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/computer/session/archive", nil)
				r.Header.Set(assistant.RoleHeader, "full")
				w := httptest.NewRecorder()
				svc.ServeHTTP(w, r)
				if w.Code != http.StatusOK {
					t.Fatalf("archive got %d: %s", w.Code, w.Body)
				}
			}
			resolved := nextValue(t, h.ended)
			if string(resolved.ID) != card.ID || !resolved.CreatedAt.Equal(card.CreatedAt) || resolved.AnsweredBy != "" {
				t.Fatalf("withdrawal = %+v, want canceled occurrence %s at %s", resolved, card.ID, card.CreatedAt)
			}
		})
	}
}

func TestEndedTerminalWithdrawsUnreadablePlaceholder(t *testing.T) {
	node := grouptest.Inventory("computer")
	d := &terminalInventory{Devices: node.Fleet()}
	d.placeholder.Store(true)
	row := proto.Session{MachineID: "computer", SessionID: "session", Agent: "claude", PaneID: "pane", Status: proto.StatusBlocked}
	d.row.Store(&row)
	h := &terminalHub{Node: node, shown: make(chan proto.Interaction, 8), ended: make(chan assistantwire.FleetResolved, 8)}
	st := &platformtest.MemStore{}
	svc := assistant.New(assistant.Options{ID: "assistant", Hub: h, Devices: d, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf})
	t.Cleanup(svc.Close)
	svc.NodeEvent("computer", "sessions.changed", json.RawMessage(`{}`))
	card := nextValue(t, h.shown)
	if card.Dialog != nil {
		t.Fatalf("expected an unreadable placeholder, got %+v", card.Dialog)
	}
	closed := row
	closed.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopExit}
	d.row.Store(&closed) // the polling loop sees the exit without another inventory notification
	resolved := nextValue(t, h.ended)
	if string(resolved.ID) != card.ID || !resolved.CreatedAt.Equal(card.CreatedAt) || resolved.AnsweredBy != "" {
		t.Fatalf("withdrawal = %+v, want canceled occurrence %s at %s", resolved, card.ID, card.CreatedAt)
	}
}

type slowNotifyHub struct {
	*terminalHub
	release  chan struct{}
	entered  chan assistantwire.Notification
	finished atomic.Bool
}

func (h *slowNotifyHub) NotifyRequest(ctx context.Context, req assistantwire.NotifyRequest) (assistantwire.NotifyResult, error) {
	select {
	case h.entered <- req.Notification:
	default:
	}
	<-h.release
	defer h.finished.Store(true)
	return h.terminalHub.NotifyRequest(ctx, req)
}

func TestCloseDrainsCardDeliveryBeforeLogfEnds(t *testing.T) {
	node := grouptest.Inventory("computer")
	d := &terminalInventory{Devices: node.Fleet()}
	row := proto.Session{MachineID: "computer", SessionID: "session", Agent: "claude", PaneID: "pane", Status: proto.StatusBlocked}
	d.row.Store(&row)
	base := &terminalHub{Node: node, shown: make(chan proto.Interaction, 8), ended: make(chan assistantwire.FleetResolved, 8)}
	h := &slowNotifyHub{terminalHub: base, release: make(chan struct{}), entered: make(chan assistantwire.Notification, 1)}
	st := &platformtest.MemStore{}
	svc := assistant.New(assistant.Options{ID: "assistant", Hub: h, Devices: d, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf})
	svc.NodeEvent("computer", "sessions.changed", json.RawMessage(`{}`))
	_ = nextValue(t, h.shown)
	select {
	case <-h.entered:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for NotifyRequest")
	}
	closeDone := make(chan struct{})
	go func() {
		defer close(closeDone)
		svc.Close()
	}()
	select {
	case <-closeDone:
		t.Fatal("Close returned while card delivery goroutine was still in flight")
	case <-time.After(50 * time.Millisecond):
	}
	close(h.release)
	select {
	case <-closeDone:
	case <-time.After(4 * time.Second):
		t.Fatal("Close did not finish after NotifyRequest returned")
	}
	if !h.finished.Load() {
		t.Fatal("Close returned before NotifyRequest completed")
	}
}

type delayedLink struct {
	*terminalInventory
	waiting chan string
	rang    chan struct{}
}

func (d *delayedLink) LinkRang(_ context.Context, card string, _ time.Duration) bool {
	d.waiting <- card
	<-d.rang
	return true
}

func TestCloseFencesLateCardsWhileLinkIsPending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := grouptest.Inventory("computer")
		d := &delayedLink{terminalInventory: &terminalInventory{Devices: node.Fleet()}, waiting: make(chan string, 2), rang: make(chan struct{})}
		d.row.Store(&proto.Session{MachineID: "computer", SessionID: "first", Agent: "claude", PaneID: "pane", Status: proto.StatusBlocked})
		base := &terminalHub{Node: node, shown: make(chan proto.Interaction, 2), ended: make(chan assistantwire.FleetResolved, 2)}
		h := &slowNotifyHub{terminalHub: base, release: make(chan struct{}), entered: make(chan assistantwire.Notification, 1)}
		st := &platformtest.MemStore{}
		svc := assistant.New(assistant.Options{ID: "assistant", Hub: h, Devices: d, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		announce := func(session string) {
			ix := proto.Interaction{ID: "ix_" + session, MachineID: "computer", SessionID: session, Kind: proto.IxScreen}
			go func() { _, _ = svc.AskCard(ctx, ix) }()
			if card := nextValue(t, h.shown); card.SessionID != session {
				t.Fatalf("shown session = %q, want %q", card.SessionID, session)
			}
		}
		announce("first")
		nextValue(t, d.waiting)
		closed := make(chan struct{})
		go func() {
			svc.Close()
			close(closed)
		}()
		synctest.Wait()
		announce("late")
		synctest.Wait()
		select {
		case <-closed:
			t.Error("Close returned while waiting for Link")
		case <-h.entered:
			t.Error("a late card reached NotifyRequest")
		case <-d.waiting:
			t.Error("a late card started another Link wait")
		default:
		}
		close(d.rang)
		if n := nextValue(t, h.entered); n.SessionID != "first" || !n.LinkCovered {
			t.Errorf("expected the admitted Link-covered push, got session %q, covered %v", n.SessionID, n.LinkCovered)
		}
		select {
		case <-closed:
			t.Error("Close abandoned the admitted push at the shutdown deadline")
		case <-time.After(3 * time.Second): // advance the bubble past the two-second drain budget
		}
		close(h.release)
		nextValue(t, closed)
	})
}
