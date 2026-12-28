//go:build !windows

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// cardHistory is the manager's store, which outlives it: the settings in memory, and the cards as the database keeps
// them, each as its JSON with how it ended.
type cardHistory struct {
	platformtest.MemStore
	mu   sync.Mutex
	rows []*cardRow
}

type cardRow struct {
	id, status string
	payload    []byte
	res        *proto.Resolution
}

func (r *cardRow) card() proto.Interaction {
	var ix proto.Interaction
	_ = json.Unmarshal(r.payload, &ix)
	return ix
}

func (h *cardHistory) row(id string) *cardRow {
	if i := slices.IndexFunc(h.rows, func(r *cardRow) bool { return r.id == id }); i >= 0 {
		return h.rows[i]
	}
	return nil
}

func (h *cardHistory) InsertInteraction(_ context.Context, ix proto.Interaction) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	payload, err := json.Marshal(ix)
	switch had := h.row(ix.ID); {
	case err != nil:
		return err
	case had == nil:
		h.rows = append(h.rows, &cardRow{id: ix.ID, status: "pending", payload: payload})
	case ix.CreatedAt.After(had.card().CreatedAt): // another request under a used id takes the row over
		had.status, had.payload, had.res = "pending", payload, nil
	}
	return nil
}

func (h *cardHistory) FinishInteraction(_ context.Context, id, status string, res *proto.Resolution) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.row(id); r != nil && r.status == "pending" {
		r.status, r.res = status, res
	}
	return nil
}

func (h *cardHistory) FinishInteractionOccurrence(ctx context.Context, ix proto.Interaction, status string, res *proto.Resolution) (matched, ended bool, err error) {
	if err := h.InsertInteraction(ctx, ix); err != nil {
		return false, false, err
	}
	h.mu.Lock()
	r := h.row(ix.ID)
	same := r.card().CreatedAt.Equal(ix.CreatedAt)
	ended = r.status != "pending"
	h.mu.Unlock()
	if !same || ended {
		return same, ended, nil
	}
	return true, true, h.FinishInteraction(ctx, ix.ID, status, res)
}

func (h *cardHistory) InteractionOutcome(_ context.Context, id string) (string, *proto.Resolution, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.row(id); r != nil {
		return r.status, r.res, nil
	}
	return "", nil, nil
}

func (h *cardHistory) InteractionRecord(_ context.Context, id string) (*db.InteractionRecord, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.row(id); r != nil {
		return &db.InteractionRecord{Interaction: r.card(), Status: r.status, Resolution: r.res}, nil
	}
	return nil, nil
}

func (h *cardHistory) ExpireStaleInteractions(context.Context) (kept, cancelled []proto.Interaction, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.rows {
		switch ix := r.card(); {
		case r.status != "pending":
		case ix.Resumable && time.Now().Before(ix.ExpiresAt):
			kept = append(kept, ix)
		default:
			r.status, cancelled = "cancelled", append(cancelled, ix)
		}
	}
	return kept, cancelled, nil
}

func (*cardHistory) Interactions(context.Context, string, string, int) ([]db.InteractionRecord, error) {
	return nil, nil
}
func (*cardHistory) AllowAlways(context.Context, string, string, []string) error { return nil }
func (*cardHistory) AlwaysAllowed(context.Context, string, []string) (bool, error) {
	return false, nil
}
func (*cardHistory) MarkSeen(context.Context, string, string, time.Time) error { return nil }
func (*cardHistory) SeenTimes(context.Context) (map[[2]string]time.Time, error) {
	return nil, nil
}

// cardHub is the hub the manager connects to: what it tells the owner's devices of the cards, and their way to answer.
type cardHub struct {
	url         string
	mu          sync.Mutex
	manager     *rpc.Peer
	shown, over []string // the cards the manager said are up, each with its time, and the ones it said are over
	pushes      int      // the notifications for a card
	lists       int      // how often a manager told all its cards, as each does once it has taken over the last one's
}

func newCardHub(t *testing.T) *cardHub {
	h := &cardHub{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer ws.CloseNow()
		conn := bus.NewConn(r.Context(), ws)
		p := rpc.New("h", conn)
		p.OnRequest, p.OnEvent = h.request, h.event
		h.mu.Lock()
		h.manager = p
		h.mu.Unlock()
		_ = p.Serve(r.Context(), conn)
	}))
	t.Cleanup(srv.Close)
	h.url = srv.URL
	return h
}

func (h *cardHub) request(_ context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case assistantwire.MethodHello:
		return map[string]any{"name": "Manager", "role": bus.RoleManager, "owner": "owner", "assistant": map[string]any{"machine_id": cardMachine}}, nil
	case assistantwire.MethodNotify:
		var p assistantwire.NotifyRequest
		if json.Unmarshal(params, &p) == nil && p.Notification.Kind == assistantwire.NotifyInput {
			h.mu.Lock()
			h.pushes++
			h.mu.Unlock()
		}
		return assistantwire.NotifyResult{OK: true}, nil
	}
	return map[string]any{}, nil
}

func (h *cardHub) event(event string, params json.RawMessage) {
	h.mu.Lock()
	defer h.mu.Unlock()
	up := func(ix proto.Interaction) { h.shown = append(h.shown, ix.ID+" "+ix.CreatedAt.Format(time.RFC3339Nano)) }
	switch event {
	case assistantwire.EventFleetInteraction:
		var p assistantwire.FleetInteraction
		if json.Unmarshal(params, &p) == nil {
			up(p.Interaction)
		}
	case assistantwire.EventFleetInteractions:
		h.lists++
		var p assistantwire.FleetInteractions
		_ = json.Unmarshal(params, &p)
		for _, ix := range p.Interactions {
			up(ix)
		}
	case assistantwire.EventFleetResolved:
		var p assistantwire.FleetResolved
		_ = json.Unmarshal(params, &p)
		h.over = append(h.over, string(p.ID))
	}
}

func (h *cardHub) told() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lists
}

// saw are the cards the owner's devices were told of, each once, and how many are over and were pushed.
func (h *cardHub) saw() (cards []string, over, pushes int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cards = slices.Clone(h.shown)
	slices.Sort(cards)
	return slices.Compact(cards), len(h.over), h.pushes
}

// cardComputers is the one computer the manager knows, with the runtime's session.
type cardComputers struct{ *devices.Devices }

func (cardComputers) BusUp()                     {} // the devices' own waits for its Run
func (cardComputers) Has(id string) bool         { return id == cardMachine }
func (cardComputers) Canonical(id string) string { return id }
func (c cardComputers) Summary(id string) (devices.Summary, bool) {
	return devices.Summary{ID: cardMachine, Name: "Computer", Online: true, Reachable: true}, c.Has(id)
}
func (c cardComputers) List() []devices.Summary {
	one, _ := c.Summary(cardMachine)
	return []devices.Summary{one}
}
func (cardComputers) ConnectedNodeIDs() []string { return []string{cardMachine} }
func (c cardComputers) Shown(id string) (devices.Shown, bool) {
	return devices.Shown{Listed: true}, c.Has(id)
}
func (c cardComputers) Sessions(id string) ([]proto.Session, bool) {
	if !c.Has(id) {
		return nil, false
	}
	return []proto.Session{{SessionID: cardSession, MachineID: cardMachine, Agent: "example", Status: proto.StatusBlocked, Title: "build"}}, true
}
func (c cardComputers) Session(id, session string) (proto.Session, bool) {
	list, _ := c.Sessions(id)
	if len(list) == 0 || list[0].SessionID != session {
		return proto.Session{}, false
	}
	return list[0], true
}

// cardUpdate is one computer with a hub, a manager, a node and a runtime that asks as the runtime SDK does: again under
// the same id whenever its ask was cut off.
type cardUpdate struct {
	*cardNode
	history     *cardHistory
	apps        *cardHub
	service     *assistant.Service
	stopManager func()
	asked       atomic.Int32 // the asks that reached a manager
}

// NodeRequest and NodeEvent are the manager's, for the node's connection.
func (u *cardUpdate) NodeRequest(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error) {
	u.asked.Add(1)
	return u.service.NodeRequest(ctx, machine, method, params)
}

func (u *cardUpdate) NodeEvent(machine, event string, raw json.RawMessage) bool {
	return u.service.NodeEvent(machine, event, raw)
}

func newCardUpdate(t *testing.T) *cardUpdate {
	u := &cardUpdate{history: &cardHistory{}, apps: newCardHub(t)}
	t.Cleanup(func() { u.stopManager() }) // last, once the node is gone
	u.cardNode = newCardNode(t)
	u.startManager()
	return u
}

// startManager starts a manager over the history the one before it left.
func (u *cardUpdate) startManager() {
	u.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	computers := cardComputers{devices.New(devices.Options{})}
	logf := func(string, ...any) {}
	link := assistant.NewBusHub(assistant.BusOptions{Hub: u.apps.url, Token: "test", Backoff: 20 * time.Millisecond, Version: "test", Deploy: "test",
		Devices: computers, Logf: logf})
	u.service = assistant.New(assistant.Options{Hub: link, Store: func() assistant.Store { return u.history }, Devices: computers,
		Modules: []modapi.Module{}, Logf: logf})
	ended, service, told := make(chan struct{}), u.service, u.apps.told()
	go func() { defer close(ended); _ = link.Serve(ctx, service) }()
	u.stopManager = func() { cancel(); <-ended; service.Close() }
	u.until("the manager to have its cards", func() bool { return u.apps.told() > told })
	u.manager = u
}

// restartHub restarts the hub and its manager, and the node connects to them again.
func (u *cardUpdate) restartHub() {
	u.cutHub()
	u.stopManager()
	u.startManager()
	u.connectHub()
}

func (u *cardUpdate) cutHub() {
	u.dropHub()
	u.service.NodeDetached(cardMachine)
}

// stopNode stops the node, which its manager sees.
func (u *cardUpdate) stopNode() {
	u.stop()
	u.cutHub()
}

// resolve answers card id as an app does, through the hub.
func (u *cardUpdate) resolve(id string) {
	u.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	body, _ := json.Marshal(proto.Resolution{Allow: proto.Bool(true)})
	u.apps.mu.Lock()
	manager := u.apps.manager
	u.apps.mu.Unlock()
	var res assistantwire.HTTPResponse
	err := manager.Call(ctx, assistantwire.MethodHTTP, assistantwire.HTTPRequest{Method: http.MethodPost, Path: "/api/v1/interactions/" + id + "/resolve",
		Header: map[string][]string{"Content-Type": {"application/json"}, assistant.RoleHeader: {"full"}}, Body: body, OwnerAnswer: true}, &res)
	if err != nil || res.Status != http.StatusOK {
		u.t.Fatalf("answering %s: %v, %d %s", id, err, res.Status, res.Body)
	}
}

// reaches waits until r's ask for card has reached the manager, and card is up.
func (u *cardUpdate) reaches(r *cardRuntime, card map[string]any) <-chan cardEnd {
	u.t.Helper()
	before := u.asked.Load()
	ask := r.ask(card)
	u.until("the ask to reach the manager", func() bool {
		status, _, _ := u.history.InteractionOutcome(context.Background(), card["id"].(string))
		cards, _, pushes := u.apps.saw()
		return u.asked.Load() > before && status == "pending" && len(cards) > 0 && pushes > 0
	})
	return ask
}

// cutOff: the ask ended because the hub or the node went away.
func cutOff(t *testing.T, ask <-chan cardEnd) {
	t.Helper()
	end := wait(t, "the cut ask to end", ask)
	var re *rpc.Error
	if end.err == nil || errors.As(end.err, &re) && re.Code != "node_gone" {
		t.Fatalf("the cut ask ended with %+v, %v", end.res, end.err)
	}
}

// An update of one computer: the hub and its manager restart, then the node, then the runtime asks again. The owner has
// one card, was notified once, and answers once.
func TestRuntimeCardComesThroughAnUpdate(t *testing.T) {
	const id = "example-0123456789abcdef"
	card := map[string]any{"id": id}
	for _, tc := range []struct {
		name string
		// update restarts what it restarts between the runtime's first ask and its answer, and answers.
		update func(u *cardUpdate, r *cardRuntime, first <-chan cardEnd) (last <-chan cardEnd)
	}{
		{"the hub, then the node, then the answer", func(u *cardUpdate, r *cardRuntime, first <-chan cardEnd) <-chan cardEnd {
			u.restartHub()
			cutOff(u.t, first)
			second := u.reaches(r, card)
			u.stopNode()
			cutOff(u.t, second)
			u.start()
			last := u.reaches(u.runtime(), card)
			u.resolve(id)
			return last
		}},
		{"the hub and the node, before the runtime asks again", func(u *cardUpdate, _ *cardRuntime, first <-chan cardEnd) <-chan cardEnd {
			u.stop()
			cutOff(u.t, first)
			u.cutHub()
			u.stopManager()
			u.startManager()
			u.start()
			last := u.reaches(u.runtime(), card)
			u.resolve(id)
			return last
		}},
		{"the node, answered while it is away", func(u *cardUpdate, _ *cardRuntime, first <-chan cardEnd) <-chan cardEnd {
			u.stopNode()
			cutOff(u.t, first)
			u.resolve(id)
			u.start()
			return u.runtime().ask(card)
		}},
		{"the hub, answered before the runtime asks again", func(u *cardUpdate, r *cardRuntime, first <-chan cardEnd) <-chan cardEnd {
			u.restartHub()
			cutOff(u.t, first)
			u.resolve(id)
			return r.ask(card)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newCardUpdate(t)
			u.start()
			r := u.runtime()
			end := wait(t, "the answer", tc.update(u, r, u.reaches(r, card)))
			if end.err != nil || end.res.Allow == nil || !*end.res.Allow {
				t.Fatalf("the runtime got %+v, %v; want the owner's answer", end.res, end.err)
			}
			// What the runtime asks for under the id now is another request: refused, and not put up.
			if end := wait(t, "a request under the used id", u.runtime().ask(card)); end.err != nil || !end.res.Dismiss || end.res.Allow != nil {
				t.Fatalf("a request under the id of an answered card got %+v, %v", end.res, end.err)
			}
			u.until("the card to be over", func() bool { _, over, _ := u.apps.saw(); return over > 0 })
			if cards, over, pushes := u.apps.saw(); len(cards) != 1 || over != 1 || pushes != 1 {
				t.Fatalf("the owner saw %q, %d over, %d notifications; want one of each", cards, over, pushes)
			}
			u.remembers(0)
		})
	}
}

// A runtime that asks for something else under the id of a card that still waits gets no answer to it, and the card
// stays.
func TestRuntimeCardIsNotAnsweredForAnother(t *testing.T) {
	const id = "example-0123456789abcdef"
	u := newCardUpdate(t)
	u.start()
	card := map[string]any{"id": id}
	first := u.reaches(u.runtime(), card)
	u.stopNode()
	cutOff(t, first)
	u.start()
	r := u.runtime()
	other := r.ask(map[string]any{"id": id, "tool_input": map[string]any{"command": "make deploy"}})
	if end := wait(t, "the other request", other); end.err != nil || !end.res.Dismiss || end.res.Allow != nil {
		t.Fatalf("another request under a waiting card's id got %+v, %v", end.res, end.err)
	}
	again := u.reaches(r, card)
	u.resolve(id)
	if end := wait(t, "the answer", again); end.err != nil || end.res.Allow == nil || !*end.res.Allow {
		t.Fatalf("the first request got %+v, %v", end.res, end.err)
	}
	u.remembers(0)
}

// A cut-off card whose retry settles locally on the computer is withdrawn at the manager (and cleared from the apps),
// both when the hub is connected and when the local settlement happened while the hub was away across a node restart.
func TestRuntimeCardLocalExitWithManagerWithdrawsCard(t *testing.T) {
	const id = "example-0123456789abcdef"
	card := map[string]any{"id": id}

	t.Run("hub connected", func(t *testing.T) {
		u := newCardUpdate(t)
		u.start()
		first := u.reaches(u.runtime(), card)
		u.remembers(1)
		u.stopNode()
		cutOff(t, first)
		u.start()
		r := u.runtime()
		local := map[string]any{"id": id, "continue_approval_id": "appr-local"}
		if end := wait(t, "local dismissal", r.ask(local)); end.err != nil || !end.res.Dismiss {
			t.Fatalf("local runtimeAsk = (%+v, %v), want Dismiss=true", end.res, end.err)
		}
		u.until("the manager to cancel the card", func() bool {
			status, _, _ := u.history.InteractionOutcome(context.Background(), id)
			_, over, _ := u.apps.saw()
			return status == "cancelled" && over == 1
		})
		u.remembers(0)
	})

	t.Run("hub away across node restart", func(t *testing.T) {
		u := newCardUpdate(t)
		u.start()
		first := u.reaches(u.runtime(), card)
		u.remembers(1)
		u.stopNode()
		cutOff(t, first)

		// Settle the kept occurrence locally while no hub is connected, persisting the pending cancel under run/.
		offline := resident.NewCardTimes(u.cfg.DataDir)
		ix := proto.Interaction{
			ID:        id,
			SessionID: cardSession,
			Kind:      proto.IxPermission,
			ToolName:  "shell",
			ToolInput: json.RawMessage(`{"command":"make"}`),
			Resumable: true,
		}
		_, finish := offline.Ask(context.Background(), nil, "example", &ix, time.Now().UTC(), nil)
		finish()

		// Starting the next resident node and attaching the manager must flush the pending interaction.cancel.
		u.start()
		u.until("the returning manager to cancel the card", func() bool {
			status, _, _ := u.history.InteractionOutcome(context.Background(), id)
			_, over, _ := u.apps.saw()
			return status == "cancelled" && over == 1
		})
		u.until("pending cancel file to drain", func() bool {
			var pending map[string]time.Time
			raw, err := os.ReadFile(filepath.Join(u.cfg.DataDir, "run", "runtime-card-cancels.json"))
			return err == nil && json.Unmarshal(raw, &pending) == nil && len(pending) == 0
		})
		u.remembers(0)
	})
}
