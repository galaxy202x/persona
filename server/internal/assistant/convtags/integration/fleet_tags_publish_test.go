package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type tagFaultStore struct {
	*g.Store
	mu      sync.RWMutex
	failKey string
}

func (s *tagFaultStore) setFailRead(key string) {
	s.mu.Lock()
	s.failKey = key
	s.mu.Unlock()
}

func (s *tagFaultStore) shouldFail(key string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.failKey != "" && s.failKey == key
}

func (s *tagFaultStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if s.shouldFail(key) {
		return false, errors.New("injected setting read failure")
	}
	return s.Store.Setting(ctx, key, out)
}

func (s *tagFaultStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	if s.shouldFail(key) {
		return 0, false, errors.New("injected setting read failure")
	}
	return s.Store.SettingWithRevision(ctx, key, out)
}

type fleetCaptureHub struct {
	*g.Node
	mu       sync.Mutex
	lists    []w.FleetSessions
	attempts atomic.Int32
	notify   chan struct{}
	failTell atomic.Bool
}

func (h *fleetCaptureHub) signal() {
	select {
	case h.notify <- struct{}{}:
	default:
	}
}

func (h *fleetCaptureHub) Tell(event string, params any) error {
	if event == w.EventFleetSessions {
		h.attempts.Add(1)
		if h.failTell.Load() {
			h.signal()
			return errors.New("hub write failed")
		}
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		var fs w.FleetSessions
		if err := json.Unmarshal(raw, &fs); err != nil {
			return err
		}
		h.mu.Lock()
		h.lists = append(h.lists, fs)
		h.mu.Unlock()
		h.signal()
	}
	return h.Node.Tell(event, params)
}

func (h *fleetCaptureHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.lists)
}

func (h *fleetCaptureHub) waitCount(t *testing.T, want int) {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for h.count() < want {
		select {
		case <-h.notify:
		case <-timer.C:
			t.Fatalf("fleet sessions publications = %d, want >= %d", h.count(), want)
		}
	}
}

func (h *fleetCaptureHub) waitAttempts(t *testing.T, want int32) {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for h.attempts.Load() < want {
		select {
		case <-h.notify:
		case <-timer.C:
			t.Fatalf("fleet sessions Tell attempts = %d, want >= %d", h.attempts.Load(), want)
		}
	}
}

func (h *fleetCaptureHub) lastRow(t *testing.T, sid string) (proto.Session, string) {
	t.Helper()
	row, raw, ok := h.tryLastRow(sid)
	if !ok {
		t.Fatalf("published list missing %s", sid)
	}
	return row, raw
}

func (h *fleetCaptureHub) tryLastRow(sid string) (proto.Session, string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.lists) == 0 {
		return proto.Session{}, "", false
	}
	last := h.lists[len(h.lists)-1]
	for _, row := range last.Sessions {
		if row.SessionID == sid {
			raw, err := json.Marshal(row)
			if err != nil {
				return proto.Session{}, "", false
			}
			return row, string(raw), true
		}
	}
	return proto.Session{}, "", false
}

func (h *fleetCaptureHub) waitRow(t *testing.T, sid, want string, match func(proto.Session, string) bool) (proto.Session, string) {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		if row, raw, ok := h.tryLastRow(sid); ok && match(row, raw) {
			return row, raw
		}
		select {
		case <-h.notify:
		case <-timer.C:
			row, raw, ok := h.tryLastRow(sid)
			t.Fatalf("timed out waiting for %s (%s): found=%v tags=%#v wire=%s", sid, want, ok, row.Tags, raw)
		}
	}
}

func newFleetTagHarness(t *testing.T, extraRows ...proto.Session) (*assistant.Service, *tagFaultStore, *fleetCaptureHub, *g.Node) {
	t.Helper()
	st := &tagFaultStore{Store: new(g.Store)}
	st.setFailRead(convtags.BookKey)
	n := g.Inventory("mac", "chat")
	n.Rows = append(n.Rows, extraRows...)
	hub := &fleetCaptureHub{Node: n, notify: make(chan struct{}, 16)}
	s := assistant.New(assistant.Options{
		Store:   func() assistant.Store { return st },
		Hub:     hub,
		Devices: n.Fleet(),
	})
	return s, st, hub, n
}

func pushNodeSessions(t *testing.T, s *assistant.Service, n *g.Node) {
	t.Helper()
	raw, err := json.Marshal(w.DeviceSessions{MachineID: n.Machine, Sessions: n.Rows})
	if err != nil {
		t.Fatal(err)
	}
	s.NodeEvent(n.Machine, "sessions.changed", raw)
}

func TestFleetPublishedTagsExplicitEmptyOnlyWhenKnown(t *testing.T) {
	agentRow := proto.Session{MachineID: "mac", SessionID: "agent", Cwd: "/code/app", Status: proto.StatusIdle}
	s, st, hub, n := newFleetTagHarness(t, agentRow)

	// Unread tag book: published assistant row must omit "tags" while cold.
	pushNodeSessions(t, s, n)
	hub.waitCount(t, 1)
	if row, raw := hub.lastRow(t, "chat"); !row.Assistant || row.Tags != nil || strings.Contains(raw, `"tags"`) {
		t.Fatalf("unread tag book should omit tags: assistant=%v tags=%#v wire=%s", row.Assistant, row.Tags, raw)
	}

	// Recover tag book (empty) and resync: must automatically republish explicit "tags":[] without manual sessions.changed.
	st.setFailRead("")
	s.Resync(t.Context())
	hub.waitRow(t, "chat", `explicit "tags":[]`, func(row proto.Session, raw string) bool {
		return row.Tags != nil && *row.Tags != nil && len(*row.Tags) == 0 && strings.Contains(raw, `"tags":[]`)
	})
	if row, raw := hub.lastRow(t, "agent"); row.Assistant || row.Tags != nil || strings.Contains(raw, `"tags"`) {
		t.Fatalf("non-assistant row must omit tags: assistant=%v tags=%#v wire=%s", row.Assistant, row.Tags, raw)
	}

	// Add a tag, then clear it: published row must transition to ["work"] then back to "tags":[].
	new(g.Trace).Do(t, s, http.MethodPut, g.Root+"/conversations/chat/tags", `{"tags":["work"]}`, http.StatusOK)
	hub.waitRow(t, "chat", `tags ["work"]`, func(row proto.Session, raw string) bool {
		return row.Tags != nil && len(*row.Tags) == 1 && (*row.Tags)[0] == "work" && strings.Contains(raw, `"tags":["work"]`)
	})

	new(g.Trace).Do(t, s, http.MethodPut, g.Root+"/conversations/chat/tags", `{"tags":[]}`, http.StatusOK)
	hub.waitRow(t, "chat", `cleared "tags":[]`, func(row proto.Session, raw string) bool {
		return row.Tags != nil && *row.Tags != nil && len(*row.Tags) == 0 && strings.Contains(raw, `"tags":[]`)
	})

	// Non-published GET /api/v1/assistant keeps empty Tags nil.
	if row := view(t, s, "").row(t, "chat"); row.Tags != nil {
		t.Fatalf("non-published GET /api/v1/assistant should keep empty Tags nil, got %#v", row.Tags)
	}
}

func TestFleetUnknownTagsRecoverViaSeedAndRetryAfterFailedTell(t *testing.T) {
	t.Run("seed recovery via FleetUp", func(t *testing.T) {
		s, st, hub, n := newFleetTagHarness(t)
		pushNodeSessions(t, s, n)
		hub.waitCount(t, 1)
		if row, raw := hub.lastRow(t, "chat"); row.Tags != nil || strings.Contains(raw, `"tags"`) {
			t.Fatalf("initial publish should omit tags: wire=%s", raw)
		}
		st.setFailRead("")
		s.FleetUp(t.Context())
		hub.waitRow(t, "chat", `seed recovery "tags":[]`, func(row proto.Session, raw string) bool {
			return row.Tags != nil && *row.Tags != nil && len(*row.Tags) == 0 && strings.Contains(raw, `"tags":[]`)
		})
	})

	t.Run("failed hub.Tell retries on next resync then stops", func(t *testing.T) {
		s, st, hub, n := newFleetTagHarness(t)
		pushNodeSessions(t, s, n)
		hub.waitCount(t, 1)
		before := hub.count()

		// First recovery attempt fails hub.Tell: machine remains marked.
		st.setFailRead("")
		hub.failTell.Store(true)
		attemptsBefore := hub.attempts.Load()
		s.Resync(t.Context())
		hub.waitAttempts(t, attemptsBefore+1)
		if got := hub.count(); got != before {
			t.Fatalf("failed hub.Tell should not record delivery: got %d, want %d", got, before)
		}

		// Next identical resync succeeds and clears the pending mark.
		hub.failTell.Store(false)
		s.Resync(t.Context())
		hub.waitRow(t, "chat", `retry resync "tags":[]`, func(row proto.Session, raw string) bool {
			return row.Tags != nil && *row.Tags != nil && len(*row.Tags) == 0 && strings.Contains(raw, `"tags":[]`)
		})
		settled := hub.count()
		s.Resync(t.Context())
		select {
		case <-hub.notify:
			if got := hub.count(); got != settled {
				t.Fatalf("redundant publish after clearing unknownTags: got %d, want %d", got, settled)
			}
		case <-time.After(50 * time.Millisecond):
		}
	})
}

type partialSnapshotDevices struct {
	assistant.Devices
	complete atomic.Bool
}

func (d *partialSnapshotDevices) AtomicSessionsSnapshot(dst []proto.Session, id string) ([]proto.Session, bool, bool) {
	list, ok := d.Devices.AppendSessions(dst, id)
	return list, ok, d.complete.Load()
}

func TestFleetUnknownTagsTrackedOnPartialLogicalPublication(t *testing.T) {
	// A partial snapshot (complete=false) can still publish rows on a machine's first delivery.
	// Recovery must still republish "tags":[] once the tag book loads (#38511).
	st := &tagFaultStore{Store: new(g.Store)}
	st.setFailRead(convtags.BookKey)
	n := g.Inventory("mac", "chat")
	hub := &fleetCaptureHub{Node: n, notify: make(chan struct{}, 16)}
	devs := &partialSnapshotDevices{Devices: n.Fleet()}
	s := assistant.New(assistant.Options{
		Store:   func() assistant.Store { return st },
		Hub:     hub,
		Devices: devs,
	})

	pushNodeSessions(t, s, n)
	hub.waitCount(t, 1)
	if row, raw := hub.lastRow(t, "chat"); row.Tags != nil || strings.Contains(raw, `"tags"`) {
		t.Fatalf("partial publication while tag book unread should omit tags: wire=%s", raw)
	}

	st.setFailRead("")
	s.Resync(t.Context())
	hub.waitRow(t, "chat", `partial recovery "tags":[]`, func(row proto.Session, raw string) bool {
		return row.Tags != nil && *row.Tags != nil && len(*row.Tags) == 0 && strings.Contains(raw, `"tags":[]`)
	})
}
