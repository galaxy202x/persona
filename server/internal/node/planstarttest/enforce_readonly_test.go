//go:build !windows

package planstarttest_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
)

type roRuntime struct {
	t        *testing.T
	h        *visitorNodeHarness
	peer     *rpc.Peer
	conn     net.Conn
	id       string
	agent    string
	launcher string

	mu            sync.Mutex
	hello         map[string]any
	starts        []map[string]any
	sends         []map[string]any
	modes         []map[string]any
	forks         []map[string]any
	interrupts    []map[string]any
	rewinds       []map[string]any
	queueSendNows []map[string]any
	queueEdits    []map[string]any

	startBlock      chan struct{}
	startErr        error
	startReturnID   string
	startPermMode   string
	startBlockFor   map[string]chan struct{}
	startErrFor     map[string]error
	startErrBodyFor map[string]string
	startErrBodyAll string
	sendBlock       chan struct{}
	sendErr         error
	modesBlock      chan struct{}
	modesErr        error
	modesPermMode   string
	interruptBlock  chan struct{}
	forkBlock       chan struct{}
	forkErr         error
	forkErrBody     string
	forkIDOnly      bool
	forkParentID    string
	forkReturnID    string
	forkNestedID    string

	itemsCount int
	itemsBlock chan struct{}
}

func roCaps(start, send, modes, enforceReadonly, readonly bool) map[string]any {
	return map[string]any{
		"start":            start,
		"send":             send,
		"modes":            modes,
		"enforce_readonly": enforceReadonly,
		"readonly":         readonly,
	}
}

func connectRORuntime(t *testing.T, h *visitorNodeHarness, id, agent, launcher string, caps map[string]any, extraLaunchers ...map[string]any) *roRuntime {
	t.Helper()
	conn, err := net.DialTimeout("unix", filepath.Join(h.sockDir, "r.sock"), 5*time.Second)
	if err != nil {
		t.Fatalf("dial runtime socket: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	r := &roRuntime{t: t, h: h, conn: conn, id: id, agent: agent, launcher: launcher}
	peer := rpc.New(id, conn)
	r.peer = peer
	peer.OnRequest = func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		var req map[string]any
		_ = json.Unmarshal(raw, &req)
		switch method {
		case "session.start":
			r.mu.Lock()
			r.starts = append(r.starts, req)
			block, startErr := r.startBlock, r.startErr
			returnID := r.startReturnID
			startPermMode := r.startPermMode
			startErrBody := ""
			if requested, _ := req["session_id"].(string); requested != "" {
				if perID := r.startBlockFor[requested]; perID != nil {
					block, startErr = perID, r.startErrFor[requested]
				}
				startErrBody = r.startErrBodyFor[requested]
			} else if resume, _ := req["resume"].(string); resume != "" {
				if perID := r.startBlockFor[resume]; perID != nil {
					block, startErr = perID, r.startErrFor[resume]
				}
				startErrBody = r.startErrBodyFor[resume]
			}
			if startErrBody == "" {
				startErrBody = r.startErrBodyAll
			}
			r.mu.Unlock()
			if block != nil {
				select {
				case <-block:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			if startErr != nil {
				return nil, startErr
			}
			sessionID := ""
			if returnID != "" {
				sessionID = returnID
			} else if resume, _ := req["resume"].(string); resume != "" {
				sessionID = resume + "-new"
			} else if requested, _ := req["session_id"].(string); requested != "" {
				sessionID = requested
			} else {
				sessionID = id + "-started"
			}
			session := proto.Session{
				SessionID: sessionID, Agent: agent, Cwd: h.cwd, Status: proto.StatusIdle,
			}
			if startPermMode != "" {
				session.PermissionMode = startPermMode
			}
			if startErrBody != "" {
				session.StartError = startErrBody
			}
			return map[string]any{"session": session}, nil
		case "session.send":
			r.mu.Lock()
			r.sends = append(r.sends, req)
			block, sendErr := r.sendBlock, r.sendErr
			r.mu.Unlock()
			if block != nil {
				select {
				case <-block:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			if sendErr != nil {
				return nil, sendErr
			}
			return map[string]any{"ok": true}, nil
		case "session.modes":
			r.mu.Lock()
			r.modes = append(r.modes, req)
			block, modesErr, permMode := r.modesBlock, r.modesErr, r.modesPermMode
			r.mu.Unlock()
			if block != nil {
				select {
				case <-block:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			if modesErr != nil {
				return nil, modesErr
			}
			if permMode == "" {
				permMode = proto.ModeDefault
			}
			return map[string]any{"permission_mode": permMode}, nil
		case "session.interrupt":
			r.mu.Lock()
			r.interrupts = append(r.interrupts, req)
			block := r.interruptBlock
			r.mu.Unlock()
			if block != nil {
				select {
				case <-block:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return map[string]any{"settled": true}, nil
		case "session.fork":
			r.mu.Lock()
			r.forks = append(r.forks, req)
			block, forkErr, idOnly, parentID, returnID, nestedID, errBody := r.forkBlock, r.forkErr, r.forkIDOnly, r.forkParentID, r.forkReturnID, r.forkNestedID, r.forkErrBody
			r.mu.Unlock()
			if block != nil {
				select {
				case <-block:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			if forkErr != nil {
				return nil, forkErr
			}
			sourceID, _ := req["session_id"].(string)
			forkID := returnID
			if forkID == "" {
				forkID = sourceID + "-fork"
			}
			if idOnly {
				return map[string]any{"session_id": forkID}, nil
			}
			rowID := forkID
			if nestedID != "" {
				rowID = nestedID
			}
			return map[string]any{"session_id": forkID, "session": proto.Session{
				SessionID: rowID, ParentSessionID: parentID, Agent: agent, Cwd: h.cwd, Status: proto.StatusIdle,
				StartError: errBody,
			}}, nil
		case "session.rewind":
			r.mu.Lock()
			r.rewinds = append(r.rewinds, req)
			r.mu.Unlock()
			return map[string]any{"ok": true}, nil
		case "session.queue.send_now":
			r.mu.Lock()
			r.queueSendNows = append(r.queueSendNows, req)
			r.mu.Unlock()
			return map[string]any{"sent": true}, nil
		case "session.queue.edit":
			r.mu.Lock()
			r.queueEdits = append(r.queueEdits, req)
			r.mu.Unlock()
			return map[string]any{"ok": true}, nil
		case "session.items":
			r.mu.Lock()
			r.itemsCount++
			block := r.itemsBlock
			if block != nil {
				r.itemsBlock = nil
			}
			r.mu.Unlock()
			if block != nil {
				select {
				case <-block:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return map[string]any{"items": []any{}}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = peer.Serve(ctx, conn) }()

	launchers := []map[string]any{}
	if launcher != "" {
		launchers = append(launchers, map[string]any{"name": launcher, "agent": agent})
	}
	launchers = append(launchers, extraLaunchers...)
	hello := map[string]any{
		"runtime": id, "agent": agent, "name": id, "version": "1.0.0", "protocol": 1,
		"caps": caps, "launchers": launchers,
	}
	if launcher != "" {
		hello["launcher"] = launcher
	}
	var reply map[string]any
	if err := peer.Call(ctx, "runtime.hello", hello, &reply); err != nil {
		t.Fatalf("runtime.hello %s: %v", id, err)
	}
	r.hello = reply
	return r
}

func (r *roRuntime) close() {
	_ = r.conn.Close()
}

// blockStart makes the next session.start RPC wait until release is closed. The error is returned instead of a session
// when set, simulating a failed start response inside the verification window.
func (r *roRuntime) blockStart(startErr error) (release chan struct{}) {
	release = make(chan struct{})
	r.mu.Lock()
	r.startBlock, r.startErr = release, startErr
	r.mu.Unlock()
	return release
}

// blockStartFor makes the session.start carrying the given session_id or resume value wait until release closes.
func (r *roRuntime) blockStartFor(sessionID string, startErr error) (release chan struct{}) {
	release = make(chan struct{})
	r.mu.Lock()
	if r.startBlockFor == nil {
		r.startBlockFor = map[string]chan struct{}{}
		r.startErrFor = map[string]error{}
	}
	r.startBlockFor[sessionID], r.startErrFor[sessionID] = release, startErr
	r.mu.Unlock()
	return release
}

// setStartReturnID makes session.start calls without an explicit id answer with that id, overriding the default.
func (r *roRuntime) setStartReturnID(sessionID string) {
	r.mu.Lock()
	r.startReturnID = sessionID
	r.mu.Unlock()
}

// setStartPermMode makes the successful session.start reply carry the given permission mode, simulating a writable
// mode echoed by the runtime on a read-only start.
func (r *roRuntime) setStartPermMode(mode string) {
	r.mu.Lock()
	r.startPermMode = mode
	r.mu.Unlock()
}

// clearStartBlock removes the global start block so later unkeyed starts return immediately.
func (r *roRuntime) clearStartBlock() {
	r.mu.Lock()
	r.startBlock = nil
	r.startErr = nil
	r.mu.Unlock()
}

func (r *roRuntime) blockFork(forkErr error) (release chan struct{}) {
	release = make(chan struct{})
	r.mu.Lock()
	r.forkBlock, r.forkErr = release, forkErr
	r.mu.Unlock()
	return release
}

// blockModes makes the next session.modes RPC wait until release closes, then return modesErr when set.
func (r *roRuntime) blockModes(modesErr error) (release chan struct{}) {
	release = make(chan struct{})
	r.mu.Lock()
	r.modesBlock, r.modesErr = release, modesErr
	r.mu.Unlock()
	return release
}

// blockStartErrorBodyFor makes the session.start carrying the given id answer with a successful body whose session
// row carries start_error, without returning an RPC error.
func (r *roRuntime) blockStartErrorBodyFor(sessionID, message string) {
	r.mu.Lock()
	if r.startErrBodyFor == nil {
		r.startErrBodyFor = map[string]string{}
	}
	r.startErrBodyFor[sessionID] = message
	r.mu.Unlock()
}

func (r *roRuntime) setForkIDOnly() {
	r.mu.Lock()
	r.forkIDOnly = true
	r.mu.Unlock()
}

func (r *roRuntime) setForkParentID(parentID string) {
	r.mu.Lock()
	r.forkParentID = parentID
	r.mu.Unlock()
}

// setForkReturnID makes session.fork answer with the given id (and a full session row unless setForkIDOnly is set).
func (r *roRuntime) setForkReturnID(id string) {
	r.mu.Lock()
	r.forkReturnID = id
	r.mu.Unlock()
}

// setForkNestedID makes the full session row nested inside the fork reply carry a different id than the outer
// session_id, simulating a malformed strict-read-only fork reply that must taint both candidate ids.
func (r *roRuntime) setForkNestedID(id string) {
	r.mu.Lock()
	r.forkNestedID = id
	r.mu.Unlock()
}

func (r *roRuntime) setStartErrorBodyAll(message string) {
	r.mu.Lock()
	r.startErrBodyAll = message
	r.mu.Unlock()
}

func (r *roRuntime) setSendErr(err error) {
	r.mu.Lock()
	r.sendErr = err
	r.mu.Unlock()
}

func (r *roRuntime) setModesPermMode(mode string) {
	r.mu.Lock()
	r.modesPermMode = mode
	r.mu.Unlock()
}

func (r *roRuntime) setForkErrBody(message string) {
	r.mu.Lock()
	r.forkErrBody = message
	r.mu.Unlock()
}

func (r *roRuntime) lastRewind() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.rewinds) == 0 {
		return nil
	}
	return r.rewinds[len(r.rewinds)-1]
}

func (r *roRuntime) lastQueueSendNow() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.queueSendNows) == 0 {
		return nil
	}
	return r.queueSendNows[len(r.queueSendNows)-1]
}

func (r *roRuntime) lastQueueEdit() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.queueEdits) == 0 {
		return nil
	}
	return r.queueEdits[len(r.queueEdits)-1]
}

// blockFirstItems makes the next session.items call block until the returned channel closes. Later calls return at
// once, so a parked read flight can be distinguished from flights created after a send invalidation.
func (r *roRuntime) blockFirstItems() (release chan struct{}) {
	release = make(chan struct{})
	r.mu.Lock()
	r.itemsBlock = release
	r.mu.Unlock()
	return release
}

func (r *roRuntime) itemsCalls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.itemsCount
}

func (r *roRuntime) blockSend() (release chan struct{}) {
	release = make(chan struct{})
	r.mu.Lock()
	r.sendBlock = release
	r.mu.Unlock()
	return release
}

func (r *roRuntime) blockInterrupt() (release chan struct{}) {
	release = make(chan struct{})
	r.mu.Lock()
	r.interruptBlock = release
	r.mu.Unlock()
	return release
}

// reHello sends a fresh runtime.hello over the same connection and updates the cached handshake.
func (r *roRuntime) reHello(agent, launcher string, caps map[string]any, launchers ...map[string]any) map[string]any {
	r.t.Helper()
	ls := []map[string]any{}
	if launcher != "" {
		ls = append(ls, map[string]any{"name": launcher, "agent": agent})
	}
	ls = append(ls, launchers...)
	hello := map[string]any{
		"runtime": r.id, "agent": agent, "name": r.id, "version": "1.0.0", "protocol": 1,
		"caps": caps, "launchers": ls,
	}
	if launcher != "" {
		hello["launcher"] = launcher
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var reply map[string]any
	if err := r.peer.Call(ctx, "runtime.hello", hello, &reply); err != nil {
		r.t.Fatalf("rehello %s: %v", r.id, err)
	}
	r.mu.Lock()
	r.agent = agent
	r.launcher = launcher
	r.hello = reply
	r.mu.Unlock()
	return reply
}

func (r *roRuntime) helloRaw(hello map[string]any) map[string]any {
	r.t.Helper()
	hello["runtime"] = r.id
	hello["name"] = r.id
	hello["version"] = "1.0.0"
	hello["protocol"] = 1
	if _, ok := hello["agent"]; !ok {
		hello["agent"] = r.agent
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var reply map[string]any
	if err := r.peer.Call(ctx, "runtime.hello", hello, &reply); err != nil {
		r.t.Fatalf("raw hello %s: %v", r.id, err)
	}
	r.mu.Lock()
	if agent, _ := hello["agent"].(string); agent != "" {
		r.agent = agent
	}
	if launcher, _ := hello["launcher"].(string); launcher != "" {
		r.launcher = launcher
	}
	r.hello = reply
	r.mu.Unlock()
	return reply
}

func (r *roRuntime) hasFeature(feature string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	features, _ := r.hello["features"].([]any)
	for _, f := range features {
		if f == feature {
			return true
		}
	}
	return false
}

func (r *roRuntime) lastStart() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.starts) == 0 {
		return nil
	}
	return r.starts[len(r.starts)-1]
}

func (r *roRuntime) lastSend() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.sends) == 0 {
		return nil
	}
	return r.sends[len(r.sends)-1]
}

func (r *roRuntime) lastMode() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.modes) == 0 {
		return nil
	}
	return r.modes[len(r.modes)-1]
}

func (r *roRuntime) lastFork() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.forks) == 0 {
		return nil
	}
	return r.forks[len(r.forks)-1]
}

func (r *roRuntime) callCount(method string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch method {
	case "session.start":
		return len(r.starts)
	case "session.send":
		return len(r.sends)
	case "session.modes":
		return len(r.modes)
	case "session.fork":
		return len(r.forks)
	case "session.interrupt":
		return len(r.interrupts)
	case "session.rewind":
		return len(r.rewinds)
	case "session.queue.send_now":
		return len(r.queueSendNows)
	case "session.queue.edit":
		return len(r.queueEdits)
	default:
		return 0
	}
}

func (r *roRuntime) sendPayloads() []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]map[string]any, len(r.sends))
	for i, req := range r.sends {
		out[i] = make(map[string]any, len(req))
		for k, v := range req {
			out[i][k] = v
		}
	}
	return out
}

func (r *roRuntime) notifyModeSet(id, from, to string) {
	r.t.Helper()
	if err := r.peer.Notify(proto.EventModeSet, map[string]any{
		"session_id": id, "from": from, "to": to,
	}); err != nil {
		r.t.Fatalf("notify mode_set %s: %v", id, err)
	}
}

// barrierCall is a synchronous runtime-to-node call that only completes after the node has processed every earlier
// event on the runtime connection (events are dispatched in the read loop before the next request is handled).
func (r *roRuntime) barrierCall(method string, params map[string]any) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var out map[string]any
	if err := r.peer.Call(ctx, method, params, &out); err != nil {
		r.t.Fatalf("barrier %s: %v", method, err)
	}
}

func (r *roRuntime) notifySession(id, status string, extra map[string]any) {
	r.t.Helper()
	row := map[string]any{"session_id": id, "agent": r.agent, "cwd": r.h.cwd, "status": status}
	for k, v := range extra {
		row[k] = v
	}
	if err := r.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{row}}); err != nil {
		r.t.Fatalf("runtime.sessions %s: %v", id, err)
	}
}

func waitROSessionOwnedBy(t *testing.T, h *visitorNodeHarness, id, runtimeID string) {
	t.Helper()
	waitUntil(t, "runtime "+runtimeID+" owns "+id, func() bool {
		raw, err := h.call("sessions.list", map[string]any{})
		if err != nil {
			return false
		}
		var list struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if json.Unmarshal(raw, &list) != nil {
			return false
		}
		for _, s := range list.Sessions {
			if s.SessionID == id && s.SourceInstanceID == runtimeID {
				return true
			}
		}
		return false
	})
}

func waitROSessionStatus(t *testing.T, h *visitorNodeHarness, id, status string) {
	t.Helper()
	waitUntil(t, "runtime status "+id+"="+status, func() bool {
		raw, err := h.call("sessions.list", map[string]any{})
		if err != nil {
			return false
		}
		var list struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if json.Unmarshal(raw, &list) != nil {
			return false
		}
		for _, s := range list.Sessions {
			if s.SessionID == id {
				return s.Status == status
			}
		}
		return false
	})
}

func assertROSessionAbsent(t *testing.T, h *visitorNodeHarness, id string) {
	t.Helper()
	raw, err := h.call("sessions.list", map[string]any{})
	if err != nil {
		t.Fatalf("sessions.list: %v", err)
	}
	var list struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("decode sessions.list: %v\n%s", err, raw)
	}
	for _, s := range list.Sessions {
		if s.SessionID == id {
			t.Fatalf("revoked rowless fork registered session %s: %#v", id, s)
		}
	}
}

func waitROSessionParent(t *testing.T, h *visitorNodeHarness, id, wantParent string) {
	t.Helper()
	waitUntil(t, "session "+id+" parent="+wantParent, func() bool {
		raw, err := h.call("sessions.list", map[string]any{})
		if err != nil {
			return false
		}
		var list struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if json.Unmarshal(raw, &list) != nil {
			return false
		}
		for _, s := range list.Sessions {
			if s.SessionID == id {
				return s.ParentSessionID == wantParent
			}
		}
		return false
	})
}

func waitROState(t *testing.T, h *visitorNodeHarness, id, field string) map[string]any {
	t.Helper()
	var state map[string]any
	waitUntil(t, "state "+id+"."+field, func() bool {
		raw := h.state(id)
		if len(raw) == 0 || json.Unmarshal(raw, &state) != nil {
			return false
		}
		_, ok := state[field]
		return ok
	})
	return state
}

func roState(t *testing.T, h *visitorNodeHarness, id string) map[string]any {
	t.Helper()
	raw := h.state(id)
	if len(raw) == 0 {
		t.Fatalf("missing state for %s", id)
	}
	var state map[string]any
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("decode state %s: %v\n%s", id, err, raw)
	}
	return state
}

func roListRow(t *testing.T, h *visitorNodeHarness, id string) proto.Session {
	t.Helper()
	raw, err := h.call("sessions.list", map[string]any{})
	if err != nil {
		t.Fatalf("sessions.list: %v", err)
	}
	var list struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("decode sessions.list: %v\n%s", err, raw)
	}
	for _, s := range list.Sessions {
		if s.SessionID == id {
			return s
		}
	}
	t.Fatalf("session %s missing from sessions.list", id)
	return proto.Session{}
}

func assertROUnsupported(t *testing.T, err error, raw json.RawMessage) {
	t.Helper()
	assertROCode(t, err, raw, "readonly_unsupported")
}

func assertROCode(t *testing.T, err error, raw json.RawMessage, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s, got %s", code, raw)
	}
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != code {
		t.Fatalf("expected %s, got err=%v raw=%s", code, err, raw)
	}
}

func roStart(t *testing.T, h *visitorNodeHarness, launcher, id string, extra map[string]any) (proto.Session, json.RawMessage, error) {
	t.Helper()
	params := map[string]any{
		"session_id": id, "cwd": h.cwd, "launcher": launcher,
		"permission_mode": proto.ModePlan, "enforce_readonly": true,
	}
	for k, v := range extra {
		params[k] = v
	}
	raw, err := h.call("session.start", params)
	var out struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(raw, &out)
	return out.Session, raw, err
}

func roInteraction(t *testing.T, rt *roRuntime, sessionID, kind, tool string, input any, meta map[string]any) proto.Resolution {
	t.Helper()
	ix := map[string]any{
		"session_id": sessionID, "cwd": rt.h.cwd, "kind": kind,
	}
	if tool != "" {
		ix["tool_name"] = tool
	}
	if input != nil {
		ix["tool_input"] = input
	}
	for k, v := range meta {
		ix[k] = v
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var res proto.Resolution
	if err := rt.peer.Call(ctx, "interaction.create", map[string]any{"interaction": ix}, &res); err != nil {
		t.Fatalf("interaction.create: %v", err)
	}
	return res
}

func assertRODenied(t *testing.T, res proto.Resolution) {
	t.Helper()
	if res.Allow == nil || *res.Allow || res.Reason != "gate_rule" {
		t.Fatalf("expected gate_rule denial, got %#v", res)
	}
}

func assertROAllowed(t *testing.T, res proto.Resolution) {
	t.Helper()
	if res.Allow == nil || !*res.Allow {
		t.Fatalf("expected allow, got %#v", res)
	}
}

func startAndOwnRO(t *testing.T, h *visitorNodeHarness, rt *roRuntime, sid, launcher string) {
	t.Helper()
	if _, _, err := roStart(t, h, launcher, sid, nil); err != nil {
		t.Fatalf("enforced start %s: %v", sid, err)
	}
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)
}

func roSend(t *testing.T, h *visitorNodeHarness, sid, clientMsgID string) (json.RawMessage, error) {
	t.Helper()
	return h.call("session.send", map[string]any{
		"session_id": sid, "text": "continue", "client_msg_id": clientMsgID,
	})
}

func roModes(t *testing.T, h *visitorNodeHarness, sid string, mode ...string) (json.RawMessage, error) {
	t.Helper()
	params := map[string]any{"session_id": sid}
	if len(mode) > 0 {
		params["permission_mode"] = mode[0]
	}
	return h.call("session.modes", params)
}

func (h *visitorNodeHarness) statePutsSnapshot() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.statePuts...)
}

func assertNoStatePut(t *testing.T, h *visitorNodeHarness, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if raw := h.state(id); len(raw) != 0 {
			t.Fatalf("session %s got unexpected state: %s", id, raw)
		}
		for _, put := range h.statePutsSnapshot() {
			if put == id {
				t.Fatalf("session %s was persisted during the unverified window", id)
			}
		}
	}
}

// roPutRecorder keeps the raw state payloads published for one session, in arrival order, so a test can prove the
// first persisted row already carries the binding instead of masking a delay by polling for the field.
type roPutRecorder struct {
	h    *visitorNodeHarness
	sid  string
	mu   sync.Mutex
	puts []json.RawMessage
}

func recordROStatePuts(h *visitorNodeHarness, sid string) *roPutRecorder {
	rec := &roPutRecorder{h: h, sid: sid}
	h.addEventHook(func(event string, raw json.RawMessage) {
		if event == "state.put" {
			var put struct {
				SessionID string          `json:"session_id"`
				State     json.RawMessage `json:"state"`
			}
			if json.Unmarshal(raw, &put) == nil && put.SessionID == sid {
				rec.mu.Lock()
				rec.puts = append(rec.puts, append(json.RawMessage(nil), put.State...))
				rec.mu.Unlock()
			}
		}
	})
	return rec
}

func (r *roPutRecorder) waitFirst(t *testing.T) json.RawMessage {
	t.Helper()
	var first json.RawMessage
	waitUntil(t, "first state.put for "+r.sid, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		if len(r.puts) == 0 {
			return false
		}
		first = append(json.RawMessage(nil), r.puts[0]...)
		return true
	})
	return first
}

func (r *roPutRecorder) first() json.RawMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.puts) == 0 {
		return nil
	}
	return append(json.RawMessage(nil), r.puts[0]...)
}

// roOwnerRecorder captures the state for a session at the exact moment the node first publishes the session list
// with its runtime ownership. The binding write in onROAccepted must precede that push; polling sessions.list could
// land after the later assistant-state write and hide the window.
type roOwnerRecorder struct {
	h         *visitorNodeHarness
	sid       string
	runtimeID string
	mu        sync.Mutex
	got       bool
	state     json.RawMessage
}

func recordROOwnerPublished(h *visitorNodeHarness, sid, runtimeID string) *roOwnerRecorder {
	r := &roOwnerRecorder{h: h, sid: sid, runtimeID: runtimeID}
	h.addEventHook(func(event string, raw json.RawMessage) {
		if event == "sessions.changed" {
			var payload struct {
				Sessions []proto.Session `json:"sessions"`
			}
			if json.Unmarshal(raw, &payload) == nil {
				for _, s := range payload.Sessions {
					if s.SessionID == r.sid && s.SourceInstanceID == r.runtimeID {
						r.capture()
						break
					}
				}
			}
		} else if event == "sessions.patch" {
			var payload struct {
				Rows map[string]json.RawMessage `json:"rows"`
			}
			if json.Unmarshal(raw, &payload) == nil {
				if row, ok := payload.Rows[r.sid]; ok {
					var s proto.Session
					if json.Unmarshal(row, &s) == nil && (s.SessionID == r.sid || s.SourceInstanceID == r.runtimeID) {
						r.capture()
					}
				}
			}
		}
	})
	return r
}

func (r *roOwnerRecorder) capture() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.got {
		r.got = true
		r.state = append(json.RawMessage(nil), r.h.state(r.sid)...)
	}
}

func (r *roOwnerRecorder) wait(t *testing.T) json.RawMessage {
	t.Helper()
	waitUntil(t, "ownership published for "+r.sid, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.got
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	return append(json.RawMessage(nil), r.state...)
}

func decodeROStateMap(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var state map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &state) != nil {
		t.Fatalf("missing or invalid state: %s", raw)
	}
	return state
}

func assertROBindingFields(t *testing.T, label string, state map[string]any, runtimeID string) {
	t.Helper()
	if state["enforce_readonly_runtime"] != runtimeID || state["dispatch_readonly"] != true {
		t.Fatalf("%s missing readonly binding: %#v", label, state)
	}
}

type roSendResult struct {
	raw json.RawMessage
	err error
}

// waitQueuedSendPassedEntryGate deterministically synchronizes a second send queued behind a blocked first send. A
// parked session.items flight is coalesced by the node; when the second send passes the entry gate it invalidates that
// flight, so the next probe opens a fresh flight and reaches the runtime. The caller changes state only after this
// barrier, then releases the blocked first send; the queued second send re-runs the gate after acquiring the turn.
func waitQueuedSendPassedEntryGate(t *testing.T, h *visitorNodeHarness, rt *roRuntime, sid, clientMsgID string) <-chan roSendResult {
	t.Helper()
	releaseItems := rt.blockFirstItems()
	var releaseOnce sync.Once
	releaseItemsBlocked := func() { releaseOnce.Do(func() { close(releaseItems) }) }
	t.Cleanup(releaseItemsBlocked)
	base := rt.itemsCalls()
	itemsDone := make(chan error, 1)
	go func() {
		_, err := h.call("session.items", map[string]any{"session_id": sid})
		itemsDone <- err
	}()
	waitUntil(t, "parked items flight reached runtime", func() bool {
		return rt.itemsCalls() == base+1
	})

	sendDone := make(chan roSendResult, 1)
	go func() {
		raw, err := roSend(t, h, sid, clientMsgID)
		sendDone <- roSendResult{raw, err}
	}()

	waitUntil(t, "second send passed the entry gate and invalidated read flights", func() bool {
		select {
		case res := <-sendDone:
			t.Fatalf("queued send finished before the barrier: err=%v raw=%s", res.err, res.raw)
		default:
		}
		var out json.RawMessage
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		if err := h.peer.Call(ctx, "session.items", map[string]any{"session_id": sid}, &out); err == nil {
			return rt.itemsCalls() >= base+2
		}
		return false
	})

	releaseItemsBlocked()
	if err := <-itemsDone; err != nil {
		t.Fatalf("parked items call failed: %v", err)
	}
	return sendDone
}

func assertPeerAlive(t *testing.T, rt *roRuntime) {
	t.Helper()
	select {
	case <-rt.peer.Done():
		t.Fatalf("runtime connection %s was closed by re-hello", rt.id)
	default:
	}
}

func TestExternalEnforcedReadonlyStartAndLaunchers(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false),
		map[string]any{"name": "codex-alias", "agent": "codex"},
		map[string]any{"name": "claude-alias", "agent": "claude"},
		map[string]any{"name": "cursor-alias", "agent": "cursor"},
	)

	features, _ := rt.hello["features"].([]any)
	hasEnforceFeature := false
	for _, feature := range features {
		if feature == "enforce_readonly" {
			hasEnforceFeature = true
		}
	}
	if !hasEnforceFeature {
		t.Fatalf("hello features missing enforce_readonly: %#v", rt.hello["features"])
	}
	if _, ok := rt.hello["readonly_sandbox"]; ok {
		t.Fatalf("external runtime must not receive Antigravity sandbox config: %#v", rt.hello)
	}

	var list struct {
		Launchers []proto.Launcher `json:"launchers"`
	}
	raw, err := h.call("launchers.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"reviewbot":    true,
		"codex-alias":  false,
		"claude-alias": false,
		"cursor-alias": false,
	}
	for name, allowed := range want {
		found := false
		for _, l := range list.Launchers {
			if l.Name == name {
				found = true
				if l.EnforceReadonly != allowed {
					t.Fatalf("launcher %s enforce_readonly=%v, want %v", name, l.EnforceReadonly, allowed)
				}
			}
		}
		if !found {
			t.Fatalf("launcher %s missing from %s", name, string(raw))
		}
	}

	const sid = "ext-ro-start-1"
	session, raw, err := roStart(t, h, "reviewbot", sid, map[string]any{
		"permission_mode":  "bypassPermissions",
		"enforce_readonly": true,
	})
	if err != nil {
		t.Fatalf("enforced start: %v raw=%s", err, raw)
	}
	if session.SessionID != sid {
		t.Fatalf("session id=%q, want %q", session.SessionID, sid)
	}
	startReq := rt.lastStart()
	if startReq == nil {
		t.Fatal("runtime did not receive session.start")
	}
	if startReq["enforce_readonly"] != true {
		t.Fatalf("runtime start missing enforce_readonly: %#v", startReq)
	}
	if startReq["permission_mode"] != proto.ModeDefault {
		t.Fatalf("permission_mode=%v, want default", startReq["permission_mode"])
	}
	state := waitROState(t, h, sid, "enforce_readonly_runtime")
	if state["enforce_readonly_runtime"] != "ext-ro" || state["dispatch_readonly"] != true {
		t.Fatalf("readonly state not bound: %#v", state)
	}
	if state["launcher"] != "reviewbot" || state["cwd"] != h.cwd {
		t.Fatalf("state launcher/cwd not persisted: %#v", state)
	}

	planSession, planRaw, planErr := roStart(t, h, "reviewbot", "ext-ro-start-plan", nil)
	if planErr != nil {
		t.Fatalf("plan-mode enforced start: %v raw=%s", planErr, planRaw)
	}
	if planSession.SessionID != "ext-ro-start-plan" {
		t.Fatalf("plan session id=%q, want %q", planSession.SessionID, "ext-ro-start-plan")
	}
	if planReq := rt.lastStart(); planReq["enforce_readonly"] != true ||
		planReq["permission_mode"] != proto.ModeDefault {
		t.Fatalf("plan-mode start was not normalized: %#v", planReq)
	}

	noCap := connectRORuntime(t, h, "ext-nocap", "plainbot", "plainbot",
		roCaps(true, true, true, false, false))
	before := noCap.callCount("session.start")
	_, raw, err = roStart(t, h, "plainbot", "ext-nocap-1", nil)
	assertROUnsupported(t, err, raw)
	if got := noCap.callCount("session.start"); got != before {
		t.Fatalf("runtime without cap received %d starts, want 0", got-before)
	}

	planNoReadonly := connectRORuntime(t, h, "ext-plan", "planbot", "planbot",
		roCaps(true, true, true, false, false))
	raw, err = h.call("session.start", map[string]any{
		"session_id": "ext-plan-1", "cwd": h.cwd, "launcher": "planbot", "permission_mode": proto.ModePlan,
	})
	assertROUnsupported(t, err, raw)
	if got := planNoReadonly.callCount("session.start"); got != 0 {
		t.Fatalf("plan start without caps.readonly reached runtime: %d", got)
	}

	planReadonly := connectRORuntime(t, h, "ext-plan-cap", "planbot2", "planbot2",
		roCaps(true, true, true, false, true))
	raw, err = h.call("session.start", map[string]any{
		"session_id": "ext-plan-cap-1", "cwd": h.cwd, "launcher": "planbot2", "permission_mode": proto.ModePlan,
	})
	if err != nil {
		t.Fatalf("ordinary plan start with caps.readonly: %v raw=%s", err, raw)
	}
	if got := planReadonly.lastStart(); got == nil || got["permission_mode"] != proto.ModePlan {
		t.Fatalf("ordinary plan mode was not preserved: %#v", got)
	}
}

func TestExternalEnforcedReadonlyInteractionGate(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-gate", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "ext-ro-gate-1"
	if _, _, err := roStart(t, h, "reviewbot", sid, nil); err != nil {
		t.Fatal(err)
	}
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	marker := filepath.Join(h.cwd, "marker")
	assertRODenied(t, roInteraction(t, rt, sid, proto.IxPermission, "Bash",
		map[string]any{"command": "touch " + marker}, nil))
	assertRODenied(t, roInteraction(t, rt, sid, proto.IxPermission, "Write",
		map[string]any{"file_path": filepath.Join(h.cwd, "written.txt"), "content": "x"}, nil))
	assertRODenied(t, roInteraction(t, rt, sid, proto.IxPlan, "", nil, nil))
	assertROAllowed(t, roInteraction(t, rt, sid, proto.IxPermission, "Read",
		map[string]any{"file_path": filepath.Join(h.cwd, "README.md")}, nil))

	const metaSID = "ext-ro-meta-only"
	rt.notifySession(metaSID, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, metaSID, rt.id)
	assertRODenied(t, roInteraction(t, rt, metaSID, proto.IxPermission, "Bash",
		map[string]any{"command": "touch " + filepath.Join(h.cwd, "meta-marker")},
		map[string]any{"enforce_readonly": true}))
	assertROAllowed(t, roInteraction(t, rt, metaSID, proto.IxPermission, "Read",
		map[string]any{"file_path": filepath.Join(h.cwd, "README.md")},
		map[string]any{"enforce_readonly": true}))

	if state := h.state(metaSID); len(state) != 0 {
		t.Fatalf("metadata-only gate must not persist a readonly binding: %s", state)
	}
}

func TestExternalEnforcedReadonlyHonorsTaskBoundaryConstraints(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-bc", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "ext-ro-bc-1"
	if _, _, err := roStart(t, h, "reviewbot", sid, map[string]any{
		"boundary_constraints": proto.BoundaryConstraints{DeniedTools: []string{"WebFetch"}},
	}); err != nil {
		t.Fatal(err)
	}
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	// The task boundary denies WebFetch before the read-only allowlist can admit it.
	denied := roInteraction(t, rt, sid, proto.IxPermission, "WebFetch",
		map[string]any{"url": "https://example.test"}, nil)
	if denied.Allow == nil || *denied.Allow {
		t.Fatalf("WebFetch must be denied by boundary_constraints, got %#v", denied)
	}
	if denied.Reason != "boundary_constraint" || !strings.Contains(denied.Message, "denied_tools") {
		t.Fatalf("WebFetch denial should cite boundary_constraints/denied_tools, got %#v", denied)
	}

	// Ordinary read-only tools still pass the read-only gate.
	assertROAllowed(t, roInteraction(t, rt, sid, proto.IxPermission, "Read",
		map[string]any{"file_path": filepath.Join(h.cwd, "README.md")}, nil))
}

func TestExternalEnforcedReadonlyResumeAndSticky(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-resume", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const oldID = "ext-ro-resume-old"
	const newID = oldID + "-new"
	if _, _, err := roStart(t, h, "reviewbot", oldID, nil); err != nil {
		t.Fatal(err)
	}
	rt.notifySession(oldID, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, oldID, rt.id)

	raw, err := h.call("session.start", map[string]any{
		"resume_session_id": oldID, "cwd": h.cwd, "launcher": "reviewbot",
		"permission_mode": proto.ModePlan, "enforce_readonly": true,
	})
	if err != nil {
		t.Fatalf("resume start: %v raw=%s", err, raw)
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	if json.Unmarshal(raw, &started) != nil || started.Session.SessionID != newID {
		t.Fatalf("resume response=%s, want new id %s", raw, newID)
	}
	resumeReq := rt.lastStart()
	if resumeReq == nil || resumeReq["resume"] != oldID {
		t.Fatalf("runtime did not receive resume id: %#v", resumeReq)
	}
	if resumeReq["enforce_readonly"] != true || resumeReq["permission_mode"] != proto.ModeDefault {
		t.Fatalf("resume start not normalized: %#v", resumeReq)
	}
	newState := waitROState(t, h, newID, "enforce_readonly_runtime")
	if newState["enforce_readonly_runtime"] != "ext-ro-resume" || newState["dispatch_readonly"] != true {
		t.Fatalf("new resume id missing sticky binding: %#v", newState)
	}
	rt.notifySession(newID, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, newID, rt.id)

	raw, err = h.call("session.send", map[string]any{
		"session_id": newID, "text": "continue", "client_msg_id": "ro-resume-send",
	})
	if err != nil {
		t.Fatalf("readonly send after resume: %v raw=%s", err, raw)
	}
	sendReq := rt.lastSend()
	if sendReq == nil || sendReq["enforce_readonly"] != true {
		t.Fatalf("send did not carry enforcement: %#v", sendReq)
	}

	raw, err = h.call("session.modes", map[string]any{
		"session_id": newID, "permission_mode": proto.ModePlan,
	})
	assertROCode(t, err, raw, proto.CodeModesUnsupported)
	raw, err = h.call("session.modes", map[string]any{
		"session_id": newID, "permission_mode": proto.ModeDefault,
	})
	assertROCode(t, err, raw, proto.CodeModesUnsupported)
	if got := rt.callCount("session.modes"); got != 0 {
		t.Fatalf("runtime received modes call for forbidden permission mode: %d", got)
	}
	raw, err = h.call("session.modes", map[string]any{
		"session_id": newID,
	})
	if err != nil {
		t.Fatalf("empty permission_mode modes call: %v raw=%s", err, raw)
	}
	if modeReq := rt.lastMode(); modeReq == nil || modeReq["enforce_readonly"] != true || modeReq["permission_mode"] != "" {
		t.Fatalf("modes payload wrong: %#v", modeReq)
	}

	assertRODenied(t, roInteraction(t, rt, newID, proto.IxPermission, "Bash",
		map[string]any{"command": "touch " + filepath.Join(h.cwd, "resume-marker")}, nil))
}

// TestExternalEnforcedReadonlyResumeHerdrHost covers a terminal host the machine enables explicitly: herdr may keep
// resuming an external enforced-readonly runtime, and both the start and the resume carry enforcement on the wire.
func TestExternalEnforcedReadonlyResumeHerdrHost(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-herdr-host", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "ro-herdr-host-1"
	if _, _, err := roStart(t, h, "reviewbot", sid, map[string]any{"host": proto.EngineHerdr}); err != nil {
		t.Fatalf("herdr-host start: %v", err)
	}
	if req := rt.lastStart(); req == nil || req["enforce_readonly"] != true {
		t.Fatalf("start wire missing enforcement: %#v", req)
	}
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	raw, err := h.call("session.start", map[string]any{
		"resume_session_id": sid, "cwd": h.cwd, "launcher": "reviewbot",
		"host": proto.EngineHerdr, "permission_mode": proto.ModePlan, "enforce_readonly": true,
	})
	if err != nil {
		t.Fatalf("herdr-host resume: %v raw=%s", err, raw)
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	if json.Unmarshal(raw, &started) != nil || started.Session.SessionID != sid+"-new" {
		t.Fatalf("resume response=%s, want new id %s-new", raw, sid)
	}
	resumeReq := rt.lastStart()
	if resumeReq == nil || resumeReq["resume"] != sid || resumeReq["enforce_readonly"] != true {
		t.Fatalf("resume wire wrong: %#v", resumeReq)
	}
	if got := rt.callCount("session.start"); got != 2 {
		t.Fatalf("start/reuse produced %d runtime starts, want 2", got)
	}
	waitROSessionOwnedBy(t, h, sid+"-new", rt.id)
}

// TestExternalEnforcedReadonlyResumePaseoDefault keeps a start made without an explicit host on an external runtime
// even when the machine default engine is Paseo: the resume must return to the owning runtime, not the engine.
func TestExternalEnforcedReadonlyResumePaseoDefault(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	if _, err := h.call("engine.use", map[string]any{"engine": proto.EnginePaseo}); err != nil {
		t.Fatalf("engine.use paseo: %v", err)
	}
	paseo := connectRORuntime(t, h, "paseo", "paseo", "paseo",
		roCaps(true, true, true, false, true))
	rt := connectRORuntime(t, h, "ext-ro-paseo-default", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "ro-paseo-default-1"
	if _, _, err := roStart(t, h, "reviewbot", sid, nil); err != nil {
		t.Fatalf("external start under paseo default: %v", err)
	}
	if req := rt.lastStart(); req == nil || req["enforce_readonly"] != true {
		t.Fatalf("start wire missing enforcement: %#v", req)
	}
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	raw, err := h.call("session.start", map[string]any{
		"resume_session_id": sid, "cwd": h.cwd, "launcher": "reviewbot",
		"permission_mode": proto.ModePlan, "enforce_readonly": true,
	})
	if err != nil {
		t.Fatalf("default-host resume: %v raw=%s", err, raw)
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	if json.Unmarshal(raw, &started) != nil || started.Session.SessionID != sid+"-new" {
		t.Fatalf("resume response=%s, want new id %s-new", raw, sid)
	}
	resumeReq := rt.lastStart()
	if resumeReq == nil || resumeReq["resume"] != sid || resumeReq["enforce_readonly"] != true {
		t.Fatalf("resume wire wrong: %#v", resumeReq)
	}
	waitROSessionOwnedBy(t, h, sid+"-new", rt.id)
	if got := paseo.callCount("session.start"); got != 0 {
		t.Fatalf("paseo engine received %d starts for the external session", got)
	}
}

func TestExternalEnforcedReadonlyOfflineResumeRefused(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-offline", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "01234567-89ab-cdef-0123-456789abcdef"
	if _, _, err := roStart(t, h, "reviewbot", sid, nil); err != nil {
		t.Fatal(err)
	}
	rt.notifySession(sid, proto.StatusOffline, map[string]any{
		"resume_argv": []string{"reviewbot", "resume", sid},
	})
	waitROSessionStatus(t, h, sid, proto.StatusOffline)

	raw, err := h.call("session.send", map[string]any{
		"session_id": sid, "text": "continue", "client_msg_id": "ro-offline-send",
	})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.send"); got != 0 {
		t.Fatalf("offline readonly session was sent to runtime: %d", got)
	}
	if cmd := h.herdr.firstTypedCommand(); cmd != "" {
		t.Fatalf("herdr received command during refused offline resume: %q", cmd)
	}
}

func TestExternalEnforcedReadonlyResumeAfterRuntimeClosed(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-closed", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "ext-ro-closed-1"
	if _, _, err := roStart(t, h, "reviewbot", sid, nil); err != nil {
		t.Fatal(err)
	}
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	rt.close()
	waitUntil(t, "closed runtime launcher removed", func() bool {
		raw, err := h.call("launchers.list", map[string]any{})
		if err != nil {
			return false
		}
		var list struct {
			Launchers []proto.Launcher `json:"launchers"`
		}
		if json.Unmarshal(raw, &list) != nil {
			return false
		}
		for _, launcher := range list.Launchers {
			if launcher.Name == "reviewbot" {
				return false
			}
		}
		return true
	})

	raw, err := h.call("session.start", map[string]any{
		"resume_session_id": sid, "cwd": h.cwd, "launcher": "reviewbot",
		"enforce_readonly": true,
	})
	assertROUnsupported(t, err, raw)
	if cmd := h.herdr.firstTypedCommand(); cmd != "" {
		t.Fatalf("herdr received command after closed runtime resume: %q", cmd)
	}
}

func TestExternalEnforcedReadonlyLauncherAgentDowngrade(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-launcher", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "ext-ro-launcher-1"
	if _, _, err := roStart(t, h, "reviewbot", sid, nil); err != nil {
		t.Fatal(err)
	}
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	rt.close()
	rt = connectRORuntime(t, h, "ext-ro-launcher", "reviewbot", "",
		roCaps(true, true, true, true, false),
		map[string]any{"name": "reviewbot", "agent": "codex"})
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	raw, err := h.call("session.send", map[string]any{
		"session_id": sid, "text": "continue", "client_msg_id": "ro-launcher-send",
	})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.send"); got != 0 {
		t.Fatalf("launcher downgrade received send: %d", got)
	}
	raw, err = h.call("session.modes", map[string]any{"session_id": sid})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.modes"); got != 0 {
		t.Fatalf("launcher downgrade received modes: %d", got)
	}
}

func TestExternalEnforcedReadonlyReHelloDowngrade(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-family", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "ext-ro-family-1"
	if _, _, err := roStart(t, h, "reviewbot", sid, nil); err != nil {
		t.Fatal(err)
	}
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	// Re-hello with a built-in agent family and no enforcement capability.
	rt.close()
	rt = connectRORuntime(t, h, "ext-ro-family", "claude", "reviewbot",
		roCaps(true, true, true, false, false),
		map[string]any{"name": "reviewbot", "agent": "claude"})
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	raw, err := h.call("session.send", map[string]any{
		"session_id": sid, "text": "continue", "client_msg_id": "ro-family-send",
	})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.send"); got != 0 {
		t.Fatalf("downgraded family received send: %d", got)
	}
	raw, err = h.call("session.modes", map[string]any{
		"session_id": sid, "permission_mode": proto.ModeDefault,
	})
	assertROUnsupported(t, err, raw)
	raw, err = h.call("session.modes", map[string]any{
		"session_id": sid,
	})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.modes"); got != 0 {
		t.Fatalf("downgraded family received modes call: %d", got)
	}
	assertRODenied(t, roInteraction(t, rt, sid, proto.IxPermission, "Bash",
		map[string]any{"command": "touch " + filepath.Join(h.cwd, "family-marker")}, nil))
	assertROAllowed(t, roInteraction(t, rt, sid, proto.IxPermission, "Read",
		map[string]any{"file_path": filepath.Join(h.cwd, "README.md")}, nil))

	// Re-hello as the same external family but advertise no enforcement cap.
	rt.close()
	rt = connectRORuntime(t, h, "ext-ro-family", "reviewbot", "reviewbot",
		roCaps(true, true, true, false, false))
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)
	raw, err = h.call("session.send", map[string]any{
		"session_id": sid, "text": "continue", "client_msg_id": "ro-cap-send",
	})
	assertROUnsupported(t, err, raw)
	assertRODenied(t, roInteraction(t, rt, sid, proto.IxPlan, "", nil, nil))

	// A different connected runtime can own the row; the binding stays fail-closed.
	owner := connectRORuntime(t, h, "claude-owner", "claude", "claude",
		roCaps(true, true, true, false, false))
	owner.notifySession(sid, proto.StatusIdle, nil)
	waitUntil(t, "claude owner claims session", func() bool {
		raw, err := h.call("sessions.list", map[string]any{})
		if err != nil {
			return false
		}
		var list struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if json.Unmarshal(raw, &list) != nil {
			return false
		}
		for _, s := range list.Sessions {
			if s.SessionID == sid && s.SourceInstanceID == "claude-owner" {
				return true
			}
		}
		return false
	})
	raw, err = h.call("session.send", map[string]any{
		"session_id": sid, "text": "continue", "client_msg_id": "ro-owner-send",
	})
	assertROUnsupported(t, err, raw)
	assertRODenied(t, roInteraction(t, owner, sid, proto.IxPermission, "Write",
		map[string]any{"file_path": filepath.Join(h.cwd, "owner.txt"), "content": "x"}, nil))
}

func TestExternalEnforcedReadonlyKnownOwnerResume(t *testing.T) {
	const oldID = "ext-ro-owner-old"
	initial := map[string]json.RawMessage{
		oldID: json.RawMessage(`{"dispatch_readonly":true,"launcher":"reviewbot"}`),
	}
	h := newVisitorNodeHarness(t, "", initial)
	rt := connectRORuntime(t, h, "ext-ro-owner", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	rt.notifySession(oldID, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, oldID, rt.id)

	raw, err := h.call("session.start", map[string]any{
		"resume_session_id": oldID, "cwd": h.cwd, "launcher": "reviewbot",
	})
	if err != nil {
		t.Fatalf("known-owner resume: %v raw=%s", err, raw)
	}
	req := rt.lastStart()
	if req == nil || req["resume"] != oldID || req["enforce_readonly"] != true {
		t.Fatalf("known owner did not receive enforced resume: %#v", req)
	}
}

func TestExternalEnforcedReadonlyUnknownLauncherResume(t *testing.T) {
	const oldID = "ext-ro-unknown-old"
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-unknown", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))

	raw, err := h.call("session.start", map[string]any{
		"resume_session_id": oldID, "cwd": h.cwd, "launcher": "reviewbot",
		"enforce_readonly": true,
	})
	if err != nil {
		t.Fatalf("unknown-launcher resume: %v raw=%s", err, raw)
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	if json.Unmarshal(raw, &started) != nil || started.Session.SessionID != oldID+"-new" {
		t.Fatalf("resume response=%s", raw)
	}
	if req := rt.lastStart(); req == nil || req["resume"] != oldID || req["enforce_readonly"] != true {
		t.Fatalf("launcher discovery resume was not enforced: %#v", req)
	}
	state := waitROState(t, h, oldID+"-new", "enforce_readonly_runtime")
	if state["enforce_readonly_runtime"] != "ext-ro-unknown" {
		t.Fatalf("new session not bound after discovered resume: %#v", state)
	}
}

func TestExternalEnforcedReadonlyReHelloInPlaceDowngrade(t *testing.T) {
	cases := []struct {
		name     string
		agent    string
		launcher string
		caps     map[string]any
		extra    []map[string]any
	}{
		{
			name:     "cap removed",
			agent:    "reviewbot",
			launcher: "reviewbot",
			caps:     roCaps(true, true, true, false, false),
		},
		{
			name:     "family changed to builtin",
			agent:    "claude",
			launcher: "reviewbot",
			caps:     roCaps(true, true, true, true, false),
		},
		{
			name:     "launcher alias removed",
			agent:    "reviewbot",
			launcher: "",
			caps:     roCaps(true, true, true, true, false),
			extra:    []map[string]any{{"name": "other-alias", "agent": "reviewbot"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newVisitorNodeHarness(t, "", nil)
			rt := connectRORuntime(t, h, "ext-ro-rehello", "reviewbot", "reviewbot",
				roCaps(true, true, true, true, false))
			const sid = "ext-ro-rehello-1"
			startAndOwnRO(t, h, rt, sid, "reviewbot")

			reply := rt.reHello(tc.agent, tc.launcher, tc.caps, tc.extra...)
			if reply == nil {
				t.Fatal("re-hello returned no handshake")
			}
			assertPeerAlive(t, rt)
			rt.notifySession(sid, proto.StatusIdle, nil)
			waitROSessionOwnedBy(t, h, sid, rt.id)

			raw, err := roSend(t, h, sid, "ro-rehello-send-"+tc.name)
			assertROUnsupported(t, err, raw)
			if got := rt.callCount("session.send"); got != 0 {
				t.Fatalf("downgraded connection received %d sends", got)
			}
			raw, err = roModes(t, h, sid)
			assertROUnsupported(t, err, raw)
			if got := rt.callCount("session.modes"); got != 0 {
				t.Fatalf("downgraded connection received %d modes calls", got)
			}
			assertRODenied(t, roInteraction(t, rt, sid, proto.IxPermission, "Bash",
				map[string]any{"command": "touch " + filepath.Join(h.cwd, "rehello-marker")}, nil))
			assertROAllowed(t, roInteraction(t, rt, sid, proto.IxPermission, "Read",
				map[string]any{"file_path": filepath.Join(h.cwd, "README.md")}, nil))
			assertPeerAlive(t, rt)
		})
	}
}

func TestExternalEnforcedReadonlyQueuedSendDowngrade(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-queue", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "ext-ro-queue-1"
	startAndOwnRO(t, h, rt, sid, "reviewbot")

	release := rt.blockSend()
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })

	type sendResult struct {
		raw json.RawMessage
		err error
	}
	firstDone := make(chan sendResult, 1)
	go func() {
		raw, err := roSend(t, h, sid, "ro-queue-first")
		firstDone <- sendResult{raw, err}
	}()
	waitUntil(t, "first send reached runtime", func() bool {
		return rt.callCount("session.send") == 1
	})

	secondDone := waitQueuedSendPassedEntryGate(t, h, rt, sid, "ro-queue-second")

	// The second call is queued behind the blocked first turn and has passed the entry gate. Re-hello withdraws the
	// capability before its late pre-dispatch re-check.
	rt.reHello("reviewbot", "reviewbot", roCaps(true, true, true, false, false))
	once.Do(func() { close(release) })

	first := <-firstDone
	if first.err != nil {
		t.Fatalf("first in-flight send failed: %v raw=%s", first.err, first.raw)
	}
	second := <-secondDone
	assertROUnsupported(t, second.err, second.raw)
	if got := rt.callCount("session.send"); got != 1 {
		t.Fatalf("queued downgraded send reached the runtime: total=%d", got)
	}
}

// TestExternalEnforcedReadonlyQueuedParentRemovedFailClosed removes the runtime-reported parent link while a second
// send is queued behind a blocked first turn. The late gate must observe the removed link (the id itself does not encode
// the parent) and reject the queued send without dispatching it.
func TestExternalEnforcedReadonlyQueuedParentRemovedFailClosed(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-queue-parent", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const parent = "ext-ro-queue-parent-root"
	startAndOwnRO(t, h, rt, parent, "reviewbot")

	// A standalone id: only the self-reported parent_session_id links it to the protected parent.
	const child = "ext-ro-queue-parent-child"
	rt.notifySession(child, proto.StatusIdle, map[string]any{"parent_session_id": parent})
	waitROSessionOwnedBy(t, h, child, rt.id)
	waitROSessionParent(t, h, child, parent)

	release := rt.blockSend()
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })

	firstDone := make(chan roSendResult, 1)
	go func() {
		raw, err := roSend(t, h, child, "parent-queue-first")
		firstDone <- roSendResult{raw, err}
	}()
	waitUntil(t, "first child send reached runtime", func() bool {
		return rt.callCount("session.send") == 1
	})

	secondDone := waitQueuedSendPassedEntryGate(t, h, rt, child, "parent-queue-second")

	// Re-notify the same row without the parent column; a bare row update must not leave a persisted parent behind.
	rt.notifySession(child, proto.StatusIdle, nil)
	waitROSessionParent(t, h, child, "")

	once.Do(func() { close(release) })

	first := <-firstDone
	if first.err != nil {
		t.Fatalf("first in-flight child send failed: %v raw=%s", first.err, first.raw)
	}
	second := <-secondDone
	assertROUnsupported(t, second.err, second.raw)
	if got := rt.callCount("session.send"); got != 1 {
		t.Fatalf("queued send after parent removal reached the runtime: total=%d", got)
	}
}

func TestExternalEnforcedReadonlyOtherRuntimePreemptsOwner(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	a := connectRORuntime(t, h, "ext-ro-a", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "ext-ro-preempt-1"
	startAndOwnRO(t, h, a, sid, "reviewbot")

	b := connectRORuntime(t, h, "ext-ro-b", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	b.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, b.id)
	aStartsBefore := a.callCount("session.start")

	raw, err := roSend(t, h, sid, "ro-preempt-send")
	assertROUnsupported(t, err, raw)
	if got := b.callCount("session.send"); got != 0 {
		t.Fatalf("preempting runtime B received %d sends", got)
	}
	raw, err = roModes(t, h, sid)
	assertROUnsupported(t, err, raw)
	if got := b.callCount("session.modes"); got != 0 {
		t.Fatalf("preempting runtime B received %d modes calls", got)
	}

	raw, err = h.call("session.start", map[string]any{
		"resume_session_id": sid, "cwd": h.cwd, "launcher": "reviewbot",
		"permission_mode": proto.ModePlan, "enforce_readonly": true,
	})
	assertROUnsupported(t, err, raw)
	if got := b.callCount("session.start"); got != 0 {
		t.Fatalf("preempting runtime B received %d resume starts", got)
	}
	if got := a.callCount("session.start") - aStartsBefore; got != 0 {
		t.Fatalf("original runtime A received %d resume starts", got)
	}
}

func TestExternalEnforcedReadonlySendPayload(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-payload", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "ext-ro-payload-1"
	startAndOwnRO(t, h, rt, sid, "reviewbot")

	raw, err := h.call("session.send", map[string]any{
		"session_id": sid, "text": "write", "client_msg_id": "ro-payload-bypass",
		"permission_mode": proto.ModeBypass,
	})
	assertROCode(t, err, raw, proto.CodeModesUnsupported)
	if got := rt.callCount("session.send"); got != 0 {
		t.Fatalf("bypass send reached runtime: %d", got)
	}

	raw, err = roSend(t, h, sid, "ro-payload-default")
	if err != nil {
		t.Fatalf("default-mode send: %v raw=%s", err, raw)
	}
	req := rt.lastSend()
	if req == nil {
		t.Fatal("runtime did not receive session.send")
	}
	if req["mode"] != proto.ModeDefault {
		t.Fatalf("mode=%v, want %q", req["mode"], proto.ModeDefault)
	}
	if req["enforce_readonly"] != true {
		t.Fatalf("enforce_readonly missing: %#v", req)
	}
	if _, ok := req["permission_mode"]; ok {
		t.Fatalf("permission_mode must not be sent for enforced sends: %#v", req)
	}
}

func TestExternalEnforcedReadonlyChildSessionGate(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-child", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const parent = "ext-ro-child-parent"
	startAndOwnRO(t, h, rt, parent, "reviewbot")
	child := parent + "@child1"

	assertRODenied(t, roInteraction(t, rt, child, proto.IxPermission, "Bash",
		map[string]any{"command": "touch " + filepath.Join(h.cwd, "child-marker")}, nil))
	assertRODenied(t, roInteraction(t, rt, child, proto.IxPermission, "Write",
		map[string]any{"file_path": filepath.Join(h.cwd, "child.txt"), "content": "x"}, nil))
	assertRODenied(t, roInteraction(t, rt, child, proto.IxPlan, "", nil, nil))
	assertROAllowed(t, roInteraction(t, rt, child, proto.IxPermission, "Read",
		map[string]any{"file_path": filepath.Join(h.cwd, "README.md")}, nil))

	raw, err := h.call("session.send", map[string]any{
		"session_id": child, "text": "continue", "client_msg_id": "child-bypass",
		"permission_mode": proto.ModeBypass,
	})
	assertROCode(t, err, raw, proto.CodeModesUnsupported)
	if got := rt.callCount("session.send"); got != 0 {
		t.Fatalf("child bypass send reached runtime: %d", got)
	}

	raw, err = roSend(t, h, child, "child-default")
	if err != nil {
		t.Fatalf("child default send: %v raw=%s", err, raw)
	}
	if req := rt.lastSend(); req == nil || req["enforce_readonly"] != true {
		t.Fatalf("child send missing enforcement: %#v", req)
	}

	for _, mode := range []string{proto.ModePlan, proto.ModeDefault} {
		raw, err = roModes(t, h, child, mode)
		assertROCode(t, err, raw, proto.CodeModesUnsupported)
	}
	if got := rt.callCount("session.modes"); got != 0 {
		t.Fatalf("child modes reached runtime: %d", got)
	}

	rt.close()
	rt = connectRORuntime(t, h, "ext-ro-child", "claude", "reviewbot",
		roCaps(true, true, true, false, false),
		map[string]any{"name": "reviewbot", "agent": "claude"})
	rt.notifySession(parent, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, parent, rt.id)

	raw, err = roSend(t, h, child, "child-downgraded")
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.send"); got != 0 {
		t.Fatalf("downgraded child send reached runtime: %d", got)
	}
	raw, err = roModes(t, h, child)
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.modes"); got != 0 {
		t.Fatalf("downgraded child modes reached runtime: %d", got)
	}
}

func TestExternalEnforcedReadonlyUntrustedChildSandbox(t *testing.T) {
	restore := ossandbox.SetSupportedForTest(func() bool { return true })
	defer restore()

	h := newVisitorNodeHarness(t, "", nil)
	if _, err := h.call("engine.use", map[string]any{"hosts": []string{}, "default": ""}); err != nil {
		t.Fatalf("engine.use empty choice: %v", err)
	}
	rt := connectRORuntime(t, h, "agy", "agy", "agy", roCaps(true, true, true, true, false))
	const parent = "agy-sandbox-parent"
	startAndOwnRO(t, h, rt, parent, "agy")
	if state := waitROState(t, h, parent, "enforce_readonly_os_sandbox"); state["enforce_readonly_os_sandbox"] != true {
		t.Fatalf("sandbox evidence missing: %#v", state)
	}

	// The runtime reports an independent row that merely claims the protected parent via its self-reported column.
	const standalone = "standalone-child"
	rt.notifySession(standalone, proto.StatusIdle, map[string]any{"parent_session_id": parent})
	waitROSessionOwnedBy(t, h, standalone, rt.id)

	write := map[string]any{"command": "touch " + filepath.Join(h.cwd, "untrusted-child-marker")}
	assertRODenied(t, roInteraction(t, rt, standalone, proto.IxPermission, "Bash", write,
		map[string]any{"enforce_readonly": true}))
	assertRODenied(t, roInteraction(t, rt, standalone, proto.IxPermission, "Write",
		map[string]any{"file_path": filepath.Join(h.cwd, "untrusted-child.txt"), "content": "x"},
		map[string]any{"enforce_readonly": true}))

	// The protected parent itself keeps the OS-sandbox exemption for cwd writes.
	assertROAllowed(t, roInteraction(t, rt, parent, proto.IxPermission, "Bash",
		map[string]any{"command": "touch " + filepath.Join(h.cwd, "sandbox-parent-marker")}, nil))

	// A structurally verifiable "<parent>@<child>" id inherits the trusted sandbox evidence.
	trustedChild := parent + "@sub"
	assertROAllowed(t, roInteraction(t, rt, trustedChild, proto.IxPermission, "Bash",
		map[string]any{"command": "touch " + filepath.Join(h.cwd, "sandbox-sub-marker")}, nil))
}

func TestExternalEnforcedReadonlyStartWindow(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-window", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "ext-ro-window-1"

	release := rt.blockStart(errors.New("fake runtime rejected the start"))
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	startDone := make(chan struct {
		raw json.RawMessage
		err error
	}, 1)
	go func() {
		raw, err := h.call("session.start", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "reviewbot",
			"permission_mode": proto.ModePlan, "enforce_readonly": true,
		})
		startDone <- struct {
			raw json.RawMessage
			err error
		}{raw, err}
	}()
	waitUntil(t, "blocked start reached runtime", func() bool {
		return rt.callCount("session.start") == 1
	})

	newID := "ext-ro-window-new"
	rt.notifySession(newID, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, newID, rt.id)

	assertRODenied(t, roInteraction(t, rt, newID, proto.IxPermission, "Bash",
		map[string]any{"command": "touch " + filepath.Join(h.cwd, "window-marker")}, nil))
	assertRODenied(t, roInteraction(t, rt, newID, proto.IxPermission, "Write",
		map[string]any{"file_path": filepath.Join(h.cwd, "window.txt"), "content": "x"}, nil))
	assertRODenied(t, roInteraction(t, rt, newID, proto.IxPlan, "", nil, nil))
	assertROAllowed(t, roInteraction(t, rt, newID, proto.IxPermission, "Read",
		map[string]any{"file_path": filepath.Join(h.cwd, "README.md")}, nil))

	raw, err := roSend(t, h, newID, "ro-window-send")
	assertROUnsupported(t, err, raw)
	raw, err = roModes(t, h, newID)
	assertROUnsupported(t, err, raw)

	once.Do(func() { close(release) })
	result := <-startDone
	if result.err == nil {
		t.Fatalf("failed start unexpectedly succeeded: %s", result.raw)
	}
	assertNoStatePut(t, h, sid, newID)

	// The row pushed during the failed window stays tainted after the window closes.
	raw, err = roSend(t, h, newID, "ro-window-send-after-failure")
	assertROUnsupported(t, err, raw)
	assertRODenied(t, roInteraction(t, rt, newID, proto.IxPermission, "Bash",
		map[string]any{"command": "touch " + filepath.Join(h.cwd, "window-after-marker")}, nil))
}

func TestExternalEnforcedReadonlyTaintedRowForkRejected(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	caps := roCaps(true, true, true, true, false)
	caps["fork"] = true
	rt := connectRORuntime(t, h, "ext-ro-fork-taint", "reviewbot", "reviewbot", caps)
	const sid = "ext-ro-fork-taint-start"

	release := rt.blockStart(errors.New("fake runtime rejected the start"))
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	startDone := make(chan error, 1)
	go func() {
		_, err := h.call("session.start", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "reviewbot",
			"permission_mode": proto.ModePlan, "enforce_readonly": true,
		})
		startDone <- err
	}()
	waitUntil(t, "blocked start reached runtime", func() bool {
		return rt.callCount("session.start") == 1
	})

	// An unbound row pushed early inside the unverified window is tainted by the window even though it has no state.
	const orphan = "ext-ro-fork-taint-orphan"
	rt.notifySession(orphan, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, orphan, rt.id)

	raw, err := h.call("session.fork", map[string]any{
		"session_id": orphan, "at_item_id": "item-1",
	})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.fork"); got != 0 {
		t.Fatalf("fork of window-tainted row reached runtime: %d calls", got)
	}

	once.Do(func() { close(release) })
	if err := <-startDone; err == nil {
		t.Fatal("failed start unexpectedly succeeded")
	}
	assertNoStatePut(t, h, sid, orphan)

	raw, err = h.call("session.fork", map[string]any{
		"session_id": orphan, "at_item_id": "item-1",
	})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.fork"); got != 0 {
		t.Fatalf("fork of permanently tainted row reached runtime: %d calls", got)
	}
	assertNoStatePut(t, h, orphan)
}

func TestExternalEnforcedReadonlyStartTaintSurvivesRuntimeReconnect(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-reconnect-window", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "ext-ro-reconnect-window-1"

	release := rt.blockStart(errors.New("fake runtime rejected the start"))
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	startDone := make(chan error, 1)
	go func() {
		_, err := h.call("session.start", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "reviewbot",
			"permission_mode": proto.ModePlan, "enforce_readonly": true,
		})
		startDone <- err
	}()
	waitUntil(t, "blocked start reached runtime", func() bool {
		return rt.callCount("session.start") == 1
	})
	once.Do(func() { close(release) })
	if err := <-startDone; err == nil {
		t.Fatal("failed start unexpectedly succeeded")
	}
	assertNoStatePut(t, h, sid)

	rt.close()
	rt = connectRORuntime(t, h, "ext-ro-reconnect-window", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	raw, err := roSend(t, h, sid, "reconnect-tainted-send")
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.send"); got != 0 {
		t.Fatalf("tainted session received %d sends after reconnect", got)
	}
	raw, err = roModes(t, h, sid)
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.modes"); got != 0 {
		t.Fatalf("tainted session received %d modes after reconnect", got)
	}
	assertRODenied(t, roInteraction(t, rt, sid, proto.IxPermission, "Write",
		map[string]any{"file_path": filepath.Join(h.cwd, "reconnect-taint.txt"), "content": "x"}, nil))
	assertROAllowed(t, roInteraction(t, rt, sid, proto.IxPermission, "Read",
		map[string]any{"file_path": filepath.Join(h.cwd, "README.md")}, nil))
	assertNoStatePut(t, h, sid)
}

func TestExternalEnforcedReadonlyCursorExternalLauncherRejected(t *testing.T) {
	for _, mode := range []string{proto.ModeBypass, proto.ModePlan} {
		t.Run(mode, func(t *testing.T) {
			h := newVisitorNodeHarness(t, "", nil)
			rt := connectRORuntime(t, h, "cursor-ro-external", "cursor", "cursor",
				roCaps(true, true, true, true, true),
				map[string]any{"name": "acme-alias", "agent": "reviewbot"})
			_, raw, err := roStart(t, h, "acme-alias", "cursor-acme-1", map[string]any{
				"permission_mode": mode,
			})
			assertROUnsupported(t, err, raw)
			if got := rt.callCount("session.start"); got != 0 {
				t.Fatalf("cursor external launcher received %d starts", got)
			}
		})
	}
}

func TestExternalEnforcedReadonlyCursorACPRealHandshake(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	// Mirrors the real Cursor ACP bridge: runtime/agent are "cursor-acp"/"cursor", caps.readonly is set and the
	// handshake advertises neither a default launcher nor a launcher list.
	rt := connectRORuntime(t, h, "cursor-acp", "cursor", "",
		roCaps(true, true, true, false, true))

	const sid = "cursor-acp-ro-1"
	_, raw, err := roStart(t, h, "cursor", sid, nil)
	if err != nil {
		t.Fatalf("cursor-acp plan start: %v raw=%s", err, raw)
	}
	if got := rt.callCount("session.start"); got != 1 {
		t.Fatalf("start did not reach the cursor-acp runtime: %d", got)
	}
	if got := rt.lastStart()["enforce_readonly"]; got != true {
		t.Fatalf("cursor-acp start wire must keep enforce_readonly=true: %#v", rt.lastStart())
	}
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, "cursor-acp")
	if st := roState(t, h, sid); st["enforce_readonly_runtime"] != nil && st["enforce_readonly_runtime"] != "" {
		t.Fatalf("built-in cursor family must not bind a generic runtime: %#v", st)
	}

	// With the cursor agent kind forced, the unknown alias reaches the read-only launcher gate and must be rejected by
	// the empty-list identity rule (only ""/agent/runtime names are known built-in entries).
	before := rt.callCount("session.start")
	_, raw, err = roStart(t, h, "acme-alias", "cursor-acp-acme-kind", map[string]any{
		"agent_type": "cursor",
	})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.start") - before; got != 0 {
		t.Fatalf("external alias start reached cursor-acp: %d calls", got)
	}

	// Without an agent kind the generic launcher probe fails closed as well, and still no start RPC is dispatched.
	before = rt.callCount("session.start")
	_, raw, err = roStart(t, h, "acme-alias", "cursor-acp-acme", nil)
	if err == nil {
		t.Fatalf("external alias unexpectedly started: %s", raw)
	}
	if got := rt.callCount("session.start") - before; got != 0 {
		t.Fatalf("probed external alias start reached cursor-acp: %d calls", got)
	}
	assertNoStatePut(t, h, "cursor-acp-acme-kind", "cursor-acp-acme")
}

func TestExternalEnforcedReadonlyDispatchReadonlyCursorModesPrecheckAndRetry(t *testing.T) {
	roShortTmp(t)
	t.Run("dispatch readonly precheck rejects explicit mode and allows effort", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		rt := connectRORuntime(t, h, "cursor-acp", "cursor", "",
			roCaps(true, true, true, false, true))
		const sid = "cursor-dispatch-modes-1"
		if _, _, err := roStart(t, h, "cursor", sid, nil); err != nil {
			t.Fatalf("cursor dispatch-readonly start: %v", err)
		}
		rt.notifySession(sid, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, sid, "cursor-acp")
		waitROState(t, h, sid, "dispatch_readonly")

		raw, err := h.call("session.modes", map[string]any{
			"session_id": sid, "permission_mode": "auto",
		})
		assertROCode(t, err, raw, proto.CodeModesUnsupported)
		if got := rt.callCount("session.modes"); got != 0 {
			t.Fatalf("explicit auto modes reached cursor before precheck: %d calls", got)
		}

		raw, err = h.call("session.modes", map[string]any{
			"session_id": sid, "effort": "high",
		})
		if err != nil {
			t.Fatalf("effort-only modes rejected: %v raw=%s", err, raw)
		}
		if got := rt.callCount("session.modes"); got != 1 {
			t.Fatalf("effort modes RPC count=%d, want 1", got)
		}
	})

	t.Run("auto unavailable retry blocked after concurrent readonly bind", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		rt := connectRORuntime(t, h, "cursor-acp", "cursor", "",
			roCaps(true, true, true, false, true))
		const sid = "cursor-retry-bind-1"
		if raw, err := h.call("session.start", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "cursor",
			"permission_mode": proto.ModeDefault,
		}); err != nil {
			t.Fatalf("plain cursor start: %v raw=%s", err, raw)
		}
		rt.notifySession(sid, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, sid, "cursor-acp")

		releaseModes := rt.blockModes(errors.New("unsupported permission mode: auto"))
		var once sync.Once
		t.Cleanup(func() { once.Do(func() { close(releaseModes) }) })
		type modesResult struct {
			raw json.RawMessage
			err error
		}
		done := make(chan modesResult, 1)
		go func() {
			raw, err := h.call("session.modes", map[string]any{
				"session_id": sid, "permission_mode": "auto",
			})
			done <- modesResult{raw: raw, err: err}
		}()
		waitUntil(t, "cursor first modes reached runtime", func() bool {
			return rt.callCount("session.modes") == 1
		})

		if _, _, err := roStart(t, h, "cursor", sid, nil); err != nil {
			t.Fatalf("readonly bind during modes call: %v", err)
		}
		waitROState(t, h, sid, "dispatch_readonly")

		once.Do(func() { close(releaseModes) })
		result := <-done
		assertROCode(t, result.err, result.raw, proto.CodeModesUnsupported)
		if got := rt.callCount("session.modes"); got != 1 {
			t.Fatalf("bypass retry reached cursor runtime: modes count=%d want 1", got)
		}
		rt.mu.Lock()
		first := rt.modes[0]
		rt.mu.Unlock()
		if mode, _ := first["permission_mode"].(string); mode != "auto" {
			t.Fatalf("first modes request permission_mode=%q, want auto; no bypass retry must be sent: %#v", mode, first)
		}
	})
}

func TestExternalEnforcedReadonlyAgyFamilyUpgrade(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "agy", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "agy-upgrade-1"
	startAndOwnRO(t, h, rt, sid, "reviewbot")
	state := roState(t, h, sid)
	if state["enforce_readonly_runtime"] != "agy" {
		t.Fatalf("initial agy-id binding wrong: %#v", state)
	}
	if state["enforce_readonly_os_sandbox"] == true {
		t.Fatalf("sandbox evidence must not be persisted without a sent sandbox: %#v", state)
	}

	rt.reHello("agy", "agy", roCaps(true, true, true, true, false))
	assertPeerAlive(t, rt)
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, "agy")

	assertRODenied(t, roInteraction(t, rt, sid, proto.IxPermission, "Bash",
		map[string]any{"command": "touch " + filepath.Join(h.cwd, "agy-upgrade-marker")}, nil))
	raw, err := roSend(t, h, sid, "ro-agy-upgrade-send")
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.send"); got != 0 {
		t.Fatalf("upgraded agy connection received %d sends", got)
	}
}

func TestExternalEnforcedReadonlyMixedFamilyLauncher(t *testing.T) {
	t.Run("advertisement and start refused", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		rt := connectRORuntime(t, h, "ext-ro-mixed", "claude", "",
			roCaps(true, true, true, true, false),
			map[string]any{"name": "ext-alias", "agent": "reviewbot"})
		if rt.hasFeature("enforce_readonly") {
			t.Fatalf("mixed-family connection advertised enforce_readonly: %#v", rt.hello)
		}
		var list struct {
			Launchers []proto.Launcher `json:"launchers"`
		}
		raw, err := h.call("launchers.list", map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &list); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, l := range list.Launchers {
			if l.Name == "ext-alias" {
				found = true
				if l.EnforceReadonly {
					t.Fatalf("mixed-family launcher advertised enforcement: %+v", l)
				}
			}
		}
		if !found {
			t.Fatalf("ext-alias missing from %s", raw)
		}

		_, raw, err = roStart(t, h, "ext-alias", "ext-ro-mixed-1", map[string]any{
			"permission_mode": proto.ModeBypass,
		})
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.start"); got != 0 {
			t.Fatalf("mixed-family start reached runtime: %d", got)
		}
	})

	t.Run("sticky binding rejects calls", func(t *testing.T) {
		const sid = "ext-ro-mixed-seed-1"
		initial := map[string]json.RawMessage{
			sid: json.RawMessage(`{"enforce_readonly_runtime":"ext-ro-mixed","dispatch_readonly":true,"launcher":"ext-alias"}`),
		}
		h := newVisitorNodeHarness(t, "", initial)
		rt := connectRORuntime(t, h, "ext-ro-mixed", "claude", "",
			roCaps(true, true, true, true, false),
			map[string]any{"name": "ext-alias", "agent": "reviewbot"})
		rt.notifySession(sid, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, sid, rt.id)

		raw, err := roSend(t, h, sid, "ro-mixed-send")
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.send"); got != 0 {
			t.Fatalf("mixed-family runtime received %d sends", got)
		}
		raw, err = roModes(t, h, sid)
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.modes"); got != 0 {
			t.Fatalf("mixed-family runtime received %d modes calls", got)
		}
	})
}

func TestExternalEnforcedReadonlyPaseoEngine(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	if _, err := h.call("engine.use", map[string]any{"engine": "paseo"}); err != nil {
		t.Fatalf("engine.use paseo: %v", err)
	}
	paseoCaps := roCaps(true, true, true, false, true)
	paseoCaps["resume"] = true
	rt := connectRORuntime(t, h, "paseo", "paseo", "paseo", paseoCaps)
	if rt.hasFeature("enforce_readonly") {
		t.Fatalf("engine connection must not advertise the generic enforcement feature: %#v", rt.hello)
	}

	const sid = "paseo-ro-1"
	raw, err := h.call("session.start", map[string]any{
		"session_id": sid, "cwd": h.cwd, "launcher": "paseo",
		"permission_mode": proto.ModePlan, "enforce_readonly": true,
	})
	if err != nil {
		t.Fatalf("Paseo plan start: %v raw=%s", err, raw)
	}
	if rt.callCount("session.start") != 1 {
		t.Fatalf("Paseo did not receive the start: %d", rt.callCount("session.start"))
	}
	if got := rt.lastStart()["enforce_readonly"]; got != true {
		t.Fatalf("engine start wire must keep enforce_readonly=true: %#v", rt.lastStart())
	}
	state := waitROState(t, h, sid, "dispatch_readonly")
	if got, ok := state["enforce_readonly_runtime"]; ok && got != "" {
		t.Fatalf("engine start must not bind a generic enforced runtime: %#v", state)
	}
	if state["dispatch_readonly"] != true {
		t.Fatalf("engine dispatch readonly must be persisted: %#v", state)
	}

	raw, err = roSend(t, h, sid, "ro-paseo-send")
	if err != nil {
		t.Fatalf("Paseo send rejected by generic capability check: %v raw=%s", err, raw)
	}
	if rt.callCount("session.send") != 1 {
		t.Fatalf("Paseo did not receive send: %d", rt.callCount("session.send"))
	}
	raw, err = roModes(t, h, sid)
	if err != nil {
		t.Fatalf("Paseo modes rejected by generic capability check: %v raw=%s", err, raw)
	}
	if rt.callCount("session.modes") != 1 {
		t.Fatalf("Paseo did not receive modes: %d", rt.callCount("session.modes"))
	}

	raw, err = h.call("session.modes", map[string]any{"session_id": sid, "effort": "high"})
	if err != nil {
		t.Fatalf("Paseo effort-only modes rejected: %v raw=%s", err, raw)
	}
	if got := rt.callCount("session.modes"); got != 2 {
		t.Fatalf("Paseo did not receive effort modes: %d", got)
	}
	for _, mode := range []string{proto.ModeBypass, proto.ModeDefault, proto.ModePlan} {
		before := rt.callCount("session.modes")
		raw, err = roModes(t, h, sid, mode)
		assertROCode(t, err, raw, proto.CodeModesUnsupported)
		if got := rt.callCount("session.modes"); got != before {
			t.Fatalf("explicit mode %q reached Paseo runtime: count=%d want %d", mode, got, before)
		}
	}
	rt.setModesPermMode(proto.ModeBypass)
	raw, err = h.call("session.modes", map[string]any{"session_id": sid, "effort": "low"})
	assertROCode(t, err, raw, proto.CodeModesUnsupported)
	rt.setModesPermMode("")

	rt.setStartReturnID(sid)
	assertPaseoResumePlan := func(mode any, label string) {
		t.Helper()
		params := map[string]any{
			"resume_session_id": sid, "cwd": h.cwd, "launcher": "paseo",
		}
		if mode != nil {
			params["permission_mode"] = mode
		}
		before := rt.callCount("session.start")
		raw, err = h.call("session.start", params)
		if err != nil {
			t.Fatalf("%s dispatch-readonly resume must succeed: %v raw=%s", label, err, raw)
		}
		if got := rt.callCount("session.start"); got != before+1 {
			t.Fatalf("%s resume RPC count=%d, want %d", label, got, before+1)
		}
		req := rt.lastStart()
		if req["resume"] != sid || req["permission_mode"] != proto.ModePlan || req["enforce_readonly"] != true {
			t.Fatalf("%s resume wire wrong: %#v", label, req)
		}
		waitROState(t, h, sid, "dispatch_readonly")
	}
	assertPaseoResumePlan(proto.ModeDefault, "default mode")
	assertPaseoResumePlan(nil, "empty mode")

	startsBefore := rt.callCount("session.start")
	raw, err = h.call("session.start", map[string]any{
		"resume_session_id": sid, "cwd": h.cwd, "launcher": "paseo",
		"permission_mode": proto.ModeBypass,
	})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.start"); got != startsBefore {
		t.Fatalf("bypass resume reached runtime: starts=%d want %d", got, startsBefore)
	}

	revokedCaps := roCaps(true, true, true, false, false)
	revokedCaps["resume"] = true
	rt.reHello("paseo", "paseo", revokedCaps)
	startsBefore = rt.callCount("session.start")
	raw, err = h.call("session.start", map[string]any{
		"resume_session_id": sid, "cwd": h.cwd, "launcher": "paseo",
	})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.start"); got != startsBefore {
		t.Fatalf("capability-downgraded resume reached runtime: starts=%d want %d", got, startsBefore)
	}
}

func TestExternalEnforcedReadonlyFork(t *testing.T) {
	t.Run("external runtime inherits generic enforcement", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		caps := roCaps(true, true, true, true, false)
		caps["fork"] = true
		rt := connectRORuntime(t, h, "ext-ro-fork", "reviewbot", "reviewbot", caps)
		const sid = "ext-ro-fork-1"
		startAndOwnRO(t, h, rt, sid, "reviewbot")

		raw, err := h.call("session.fork", map[string]any{
			"session_id": sid, "at_item_id": "item-1",
		})
		if err != nil {
			t.Fatalf("readonly fork: %v raw=%s", err, raw)
		}
		var out struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(raw, &out); err != nil || out.SessionID == "" {
			t.Fatalf("fork response missing session_id: %s %v", raw, err)
		}
		if got := rt.callCount("session.fork"); got != 1 {
			t.Fatalf("fork RPC count=%d, want 1", got)
		}
		req := rt.lastFork()
		if req["enforce_readonly"] != true {
			t.Fatalf("fork RPC missing enforce_readonly: %#v", req)
		}
		state := waitROState(t, h, out.SessionID, "enforce_readonly_runtime")
		if state["enforce_readonly_runtime"] != rt.id || state["dispatch_readonly"] != true {
			t.Fatalf("fork binding incomplete: %#v", state)
		}
	})

	t.Run("engine fork keeps dispatch but not generic binding", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		if _, err := h.call("engine.use", map[string]any{"engine": "paseo"}); err != nil {
			t.Fatalf("engine.use paseo: %v", err)
		}
		caps := roCaps(true, true, true, false, true)
		caps["fork"] = true
		rt := connectRORuntime(t, h, "paseo", "paseo", "paseo", caps)
		const sid = "paseo-fork-1"
		raw, err := h.call("session.start", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "paseo",
			"permission_mode": proto.ModePlan, "enforce_readonly": true,
		})
		if err != nil {
			t.Fatalf("Paseo start: %v raw=%s", err, raw)
		}
		waitROState(t, h, sid, "dispatch_readonly")

		raw, err = h.call("session.fork", map[string]any{
			"session_id": sid, "at_item_id": "item-1",
		})
		if err != nil {
			t.Fatalf("Paseo fork: %v raw=%s", err, raw)
		}
		var out struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(raw, &out); err != nil || out.SessionID == "" {
			t.Fatalf("fork response missing session_id: %s %v", raw, err)
		}
		if got := rt.callCount("session.fork"); got != 1 {
			t.Fatalf("fork RPC count=%d, want 1", got)
		}
		req := rt.lastFork()
		if _, ok := req["enforce_readonly"]; ok {
			t.Fatalf("engine fork must not send generic enforce_readonly: %#v", req)
		}
		state := waitROState(t, h, out.SessionID, "dispatch_readonly")
		if state["dispatch_readonly"] != true {
			t.Fatalf("engine fork lost dispatch readonly: %#v", state)
		}
		if binding, ok := state["enforce_readonly_runtime"]; ok && binding != "" {
			t.Fatalf("engine fork wrote generic binding: %#v", state)
		}
	})
}

func TestExternalEnforcedReadonlyStartMetadata(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-meta", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "ext-ro-meta-1"
	startAndOwnRO(t, h, rt, sid, "reviewbot")

	state := waitROState(t, h, sid, "started_at")
	startedAt, _ := state["started_at"].(string)
	if startedAt == "" {
		t.Fatalf("started_at missing: %#v", state)
	}
	if _, err := time.Parse(time.RFC3339, startedAt); err != nil {
		t.Fatalf("started_at %q not RFC3339: %v", startedAt, err)
	}
	if state["enforce_readonly_runtime"] != "ext-ro-meta" || state["dispatch_readonly"] != true {
		t.Fatalf("readonly binding incomplete: %#v", state)
	}
	if state["launcher"] != "reviewbot" || state["cwd"] != h.cwd {
		t.Fatalf("launcher/cwd metadata incomplete: %#v", state)
	}
}

func TestExternalEnforcedReadonlyStaleGenNoPersist(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-gen", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "ext-ro-gen-1"
	release := rt.blockStart(nil)
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	done := make(chan error, 1)
	go func() {
		_, err := h.call("session.start", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "reviewbot",
			"permission_mode": proto.ModePlan, "enforce_readonly": true,
		})
		done <- err
	}()
	waitUntil(t, "blocked start reached runtime", func() bool {
		return rt.callCount("session.start") == 1
	})

	listed := "ext-ro-gen-listed"
	rt.notifySession(listed, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, listed, rt.id)

	newDir := filepath.Join(h.home, "data-dir-changed")
	if err := os.MkdirAll(newDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := rt.peer.Notify("runtime.data_dir", map[string]any{"data_dir": newDir}); err != nil {
		t.Fatalf("runtime.data_dir: %v", err)
	}
	waitUntil(t, "data dir change cleared inventory", func() bool {
		raw, err := h.call("sessions.list", map[string]any{})
		if err != nil {
			return false
		}
		var list struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if json.Unmarshal(raw, &list) != nil {
			return false
		}
		for _, s := range list.Sessions {
			if s.SessionID == listed {
				return false
			}
		}
		return true
	})

	once.Do(func() { close(release) })
	err := <-done
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != "runtime_away" {
		t.Fatalf("stale generation start expected runtime_away, got %v", err)
	}
	assertNoStatePut(t, h, sid, listed)
}

func TestExternalEnforcedReadonlyConflictKeepsBinding(t *testing.T) {
	const sid = "ext-ro-conflict-1"
	initial := map[string]json.RawMessage{
		sid: json.RawMessage(`{"enforce_readonly_runtime":"other-rt","dispatch_readonly":true,"launcher":"reviewbot"}`),
	}
	h := newVisitorNodeHarness(t, "", initial)
	rt := connectRORuntime(t, h, "ext-ro-conflict", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))

	_, raw, err := roStart(t, h, "reviewbot", sid, nil)
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != "readonly_unsupported" {
		t.Fatalf("conflicting binding expected readonly_unsupported, got err=%v raw=%s", err, raw)
	}
	state := roState(t, h, sid)
	if state["enforce_readonly_runtime"] != "other-rt" {
		t.Fatalf("existing binding was overwritten: %#v", state)
	}
	if got := rt.callCount("session.start"); got != 0 {
		t.Fatalf("start RPC count=%d, want 0", got)
	}
	for _, put := range h.statePutsSnapshot() {
		if put == sid {
			t.Fatal("conflicting start persisted state")
		}
	}
}

func TestExternalEnforcedReadonlySessionIDReplay(t *testing.T) {
	t.Run("other runtime gets no start", func(t *testing.T) {
		const sid = "ext-ro-replay-other"
		initial := map[string]json.RawMessage{
			sid: json.RawMessage(`{"enforce_readonly_runtime":"other-rt","dispatch_readonly":true,"launcher":"reviewbot"}`),
		}
		h := newVisitorNodeHarness(t, "", initial)
		rt := connectRORuntime(t, h, "ext-ro-replay", "reviewbot", "reviewbot",
			roCaps(true, true, true, true, false))

		raw, err := h.call("session.start", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "reviewbot",
			"permission_mode": proto.ModeBypass,
		})
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.start"); got != 0 {
			t.Fatalf("conflicting runtime received %d starts", got)
		}
		state := roState(t, h, sid)
		if state["enforce_readonly_runtime"] != "other-rt" {
			t.Fatalf("existing binding changed: %#v", state)
		}
	})

	t.Run("same runtime inherits binding and strips bypass mode", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		rt := connectRORuntime(t, h, "ext-ro-replay", "reviewbot", "reviewbot",
			roCaps(true, true, true, true, false))
		const sid = "ext-ro-replay-same"
		startAndOwnRO(t, h, rt, sid, "reviewbot")
		before := rt.callCount("session.start")

		raw, err := h.call("session.start", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "reviewbot",
			"permission_mode": proto.ModeBypass,
		})
		if err != nil {
			t.Fatalf("bound session ID replay: %v raw=%s", err, raw)
		}
		if got := rt.callCount("session.start") - before; got != 1 {
			t.Fatalf("replay start RPC count=%d, want 1", got)
		}
		req := rt.lastStart()
		if req == nil || req["enforce_readonly"] != true {
			t.Fatalf("replay did not inherit readonly: %#v", req)
		}
		if req["permission_mode"] != proto.ModeDefault {
			t.Fatalf("permission_mode=%v, want %q", req["permission_mode"], proto.ModeDefault)
		}
		if _, ok := req["resume"]; ok {
			t.Fatalf("session_id replay must not set resume: %#v", req)
		}
	})
}

func TestExternalEnforcedReadonlySessionIDReplayAfterPreemption(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	a := connectRORuntime(t, h, "ext-ro-replay-a", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	b := connectRORuntime(t, h, "ext-ro-replay-b", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "ext-ro-replay-preempt-1"
	startAndOwnRO(t, h, a, sid, "reviewbot")

	b.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, b.id)

	aStartsBefore := a.callCount("session.start")
	bStartsBefore := b.callCount("session.start")

	// A retries the same session_id (not resume) after losing ownership.
	raw, err := h.call("session.start", map[string]any{
		"session_id": sid, "cwd": h.cwd, "launcher": "reviewbot",
		"permission_mode": proto.ModePlan, "enforce_readonly": true,
	})
	assertROUnsupported(t, err, raw)
	if got := a.callCount("session.start") - aStartsBefore; got != 0 {
		t.Fatalf("original runtime received %d replay starts", got)
	}
	if got := b.callCount("session.start") - bStartsBefore; got != 0 {
		t.Fatalf("preempting runtime received %d replay starts", got)
	}
}

func TestExternalEnforcedReadonlyOfflineNonUUIDResumeRefused(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-offline-1", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "ext-ro-offline-1"
	if _, _, err := roStart(t, h, "reviewbot", sid, nil); err != nil {
		t.Fatal(err)
	}
	rt.notifySession(sid, proto.StatusOffline, map[string]any{
		"resume_argv": []string{"reviewbot", "resume", sid},
	})
	waitROSessionStatus(t, h, sid, proto.StatusOffline)

	raw, err := roSend(t, h, sid, "ro-offline-nonuuid-send")
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.send"); got != 0 {
		t.Fatalf("offline session received %d sends", got)
	}
	if cmd := h.herdr.firstTypedCommand(); cmd != "" {
		t.Fatalf("herdr received command during refused offline resume: %q", cmd)
	}
}

// TestExternalEnforcedReadonlyPlainSessionHelloGenKeepsQueuedSend guards the non-read-only path: a runtime.hello that
// bumps profileGen while an ordinary session's second send waits in the input queue must not be mistaken for a stale
// read-only generation.
func TestExternalEnforcedReadonlyPlainSessionHelloGenKeepsQueuedSend(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-plain", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "ext-ro-plain-1"
	raw, err := h.call("session.start", map[string]any{
		"session_id": sid, "cwd": h.cwd, "launcher": "reviewbot",
		"permission_mode": proto.ModeDefault,
	})
	if err != nil {
		t.Fatalf("ordinary start: %v raw=%s", err, raw)
	}
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)
	if st := roState(t, h, sid); st["enforce_readonly_runtime"] != nil && st["enforce_readonly_runtime"] != "" {
		t.Fatalf("ordinary session must not carry a readonly binding: %#v", st)
	}

	release := rt.blockSend()
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })

	type sendResult struct {
		raw json.RawMessage
		err error
	}
	firstDone := make(chan sendResult, 1)
	go func() {
		r, e := roSend(t, h, sid, "plain-queue-first")
		firstDone <- sendResult{r, e}
	}()
	waitUntil(t, "first send reached runtime", func() bool {
		return rt.callCount("session.send") == 1
	})

	secondDone := waitQueuedSendPassedEntryGate(t, h, rt, sid, "plain-queue-second")

	rt.reHello("reviewbot", "reviewbot", roCaps(true, true, true, true, false))
	once.Do(func() { close(release) })

	first := <-firstDone
	if first.err != nil {
		t.Fatalf("first in-flight send failed: %v raw=%s", first.err, first.raw)
	}
	second := <-secondDone
	if second.err != nil {
		t.Fatalf("queued ordinary send must survive a profile generation bump: %v raw=%s", second.err, second.raw)
	}
	if got := rt.callCount("session.send"); got != 2 {
		t.Fatalf("both queued sends must reach the runtime, total=%d", got)
	}
}

// hideShellClaudeLauncher removes the harness fake claude CLI and forces a shell-launcher rescan. A non-fallback
// PATH launcher named "claude" short-circuits runtime routing (runtimeOf returns nil), so a socket runtime can only
// own the literal "claude" name once the shell discovery no longer reports it.
func hideShellClaudeLauncher(t *testing.T, h *visitorNodeHarness) {
	t.Helper()
	if err := os.Remove(filepath.Join(h.home, ".local", "bin", "claude")); err != nil {
		t.Fatalf("remove fake claude: %v", err)
	}
	raw, err := h.call("launchers.list", map[string]any{"refresh": true})
	if err != nil {
		t.Fatalf("rescan launchers: %v raw=%s", err, raw)
	}
	var list struct {
		Launchers []map[string]any `json:"launchers"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("decode launchers.list: %v", err)
	}
	for _, l := range list.Launchers {
		if name, _ := l["name"].(string); name == "claude" {
			t.Fatalf("shell launcher scan still owns claude: %#v", l)
		}
	}
}

// TestExternalEnforcedReadonlyBuiltinClaudePlanCaps keeps the legacy built-in family path: an explicit plan start on a
// non-engine claude connection that advertised caps.readonly is accepted without a sticky external-runtime binding.
func TestExternalEnforcedReadonlyBuiltinClaudePlanCaps(t *testing.T) {
	t.Run("plan with caps.readonly allowed without binding", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		hideShellClaudeLauncher(t, h)
		rt := connectRORuntime(t, h, "claude-ro", "claude", "claude",
			roCaps(true, true, true, false, true))
		const sid = "claude-ro-plan-1"
		raw, err := h.call("session.start", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "claude",
			"permission_mode": proto.ModePlan, "enforce_readonly": true,
		})
		if err != nil {
			t.Fatalf("claude plan start rejected: %v raw=%s", err, raw)
		}
		if got := rt.callCount("session.start"); got != 1 {
			t.Fatalf("start did not reach runtime: %d", got)
		}
		if got := rt.lastStart()["enforce_readonly"]; got != true {
			t.Fatalf("built-in plan start wire must keep enforce_readonly=true: %#v", rt.lastStart())
		}
		rt.notifySession(sid, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, sid, rt.id)
		st := roState(t, h, sid)
		if id, ok := st["enforce_readonly_runtime"].(string); ok && id != "" {
			t.Fatalf("built-in plan path must not bind an external runtime: %#v", st)
		}
	})

	t.Run("bypass mode rejected", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		hideShellClaudeLauncher(t, h)
		rt := connectRORuntime(t, h, "claude-ro-bypass", "claude", "claude",
			roCaps(true, true, true, false, true))
		raw, err := h.call("session.start", map[string]any{
			"session_id": "claude-ro-bypass-1", "cwd": h.cwd, "launcher": "claude",
			"permission_mode": proto.ModeBypass, "enforce_readonly": true,
		})
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.start"); got != 0 {
			t.Fatalf("bypass start reached runtime: %d", got)
		}
	})

	t.Run("mixed-family external alias rejected", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		rt := connectRORuntime(t, h, "claude-ro-mixed", "claude", "claude",
			roCaps(true, true, true, false, true),
			map[string]any{"name": "ext-alias", "agent": "reviewbot"})
		raw, err := h.call("session.start", map[string]any{
			"session_id": "claude-ro-mixed-1", "cwd": h.cwd, "launcher": "ext-alias",
			"permission_mode": proto.ModePlan, "enforce_readonly": true,
		})
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.start"); got != 0 {
			t.Fatalf("mixed-family start reached runtime: %d", got)
		}
	})
}

func TestExternalEnforcedReadonlyLauncherCatalog(t *testing.T) {
	t.Run("top-level launcher absent from list is accepted", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		rt := connectRORuntime(t, h, "ext-ro-catalog-main", "reviewbot", "",
			roCaps(true, true, true, true, false))
		rt.helloRaw(map[string]any{
			"agent":    "reviewbot",
			"launcher": "main-only",
			"launchers": []any{
				map[string]any{"name": "extra-only", "agent": "reviewbot"},
			},
			"caps": roCaps(true, true, true, true, false),
		})

		for _, launcher := range []string{"main-only", "extra-only"} {
			sid := "catalog-" + launcher
			if _, _, err := roStart(t, h, launcher, sid, nil); err != nil {
				t.Fatalf("%s start: %v", launcher, err)
			}
			if got := rt.lastStart(); got == nil || got["launcher"] != launcher {
				t.Fatalf("%s start request=%#v", launcher, got)
			}
			rt.notifySession(sid, proto.StatusIdle, nil)
			waitROSessionOwnedBy(t, h, sid, rt.id)
		}
	})

	t.Run("cleared catalog does not fall back to connection capability", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		rt := connectRORuntime(t, h, "ext-ro-catalog-clear", "reviewbot", "reviewbot",
			roCaps(true, true, true, true, false))
		const sid = "catalog-clear-1"
		startAndOwnRO(t, h, rt, sid, "reviewbot")

		rt.reHello("reviewbot", "", roCaps(true, true, true, true, false))
		rt.notifySession(sid, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, sid, rt.id)

		raw, err := roSend(t, h, sid, "catalog-cleared-send")
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.send"); got != 0 {
			t.Fatalf("cleared catalog received %d sends", got)
		}
		raw, err = roModes(t, h, sid)
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.modes"); got != 0 {
			t.Fatalf("cleared catalog received %d modes calls", got)
		}
	})

	t.Run("managed agy launcher is accepted", func(t *testing.T) {
		restore := ossandbox.SetSupportedForTest(func() bool { return true })
		defer restore()

		h := newVisitorNodeHarness(t, "", nil)
		if _, err := h.call("launchers.managed", map[string]any{
			"launchers": []proto.ManagedLauncher{{
				Name: "my-agy", Agent: "agy",
			}},
		}); err != nil {
			t.Fatalf("launchers.managed: %v", err)
		}
		rt := connectRORuntime(t, h, "agy", "agy", "agy",
			roCaps(true, true, true, true, false))

		const sid = "catalog-managed-agy-1"
		if _, raw, err := roStart(t, h, "my-agy", sid, nil); err != nil {
			t.Fatalf("managed agy start: %v raw=%s", err, raw)
		}
		if got := rt.callCount("session.start"); got != 1 {
			t.Fatalf("managed agy start count=%d, want 1", got)
		}
	})

	t.Run("unknown agy launcher is rejected on resume", func(t *testing.T) {
		restore := ossandbox.SetSupportedForTest(func() bool { return true })
		defer restore()

		const sid = "catalog-rogue-agy-1"
		initial := map[string]json.RawMessage{
			sid: json.RawMessage(`{"enforce_readonly_runtime":"agy","dispatch_readonly":true,"launcher":"rogue-agy"}`),
		}
		h := newVisitorNodeHarness(t, "", initial)
		rt := connectRORuntime(t, h, "agy", "agy", "agy",
			roCaps(true, true, true, true, false))

		raw, err := h.call("session.start", map[string]any{
			"resume_session_id": sid, "cwd": h.cwd, "launcher": "rogue-agy",
			"permission_mode": proto.ModePlan, "enforce_readonly": true,
		})
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.start"); got != 0 {
			t.Fatalf("unknown agy launcher received %d starts", got)
		}
	})

	t.Run("discovered agy wrapper is rejected", func(t *testing.T) {
		restore := ossandbox.SetSupportedForTest(func() bool { return true })
		defer restore()

		h := newVisitorNodeHarness(t, "", nil)
		wrapper := filepath.Join(h.home, ".local", "bin", "agy-ro-wrapper")
		script := "#!/bin/sh\nexport AGY_ACCOUNT=readonly-test\nexec agy --dangerously-skip-permissions \"$@\"\n"
		if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := h.call("launchers.list", map[string]any{"refresh": true}); err != nil {
			t.Fatalf("refresh launchers: %v", err)
		}

		rt := connectRORuntime(t, h, "agy", "agy", "agy-ro-wrapper",
			roCaps(true, true, true, true, false))
		const sid = "catalog-wrapper-agy-1"
		_, raw, err := roStart(t, h, "agy-ro-wrapper", sid, nil)
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.start"); got != 0 {
			t.Fatalf("wrapper launcher received %d starts", got)
		}
	})
}

func TestExternalEnforcedReadonlyAgyOwnerDowngradeClearedCatalog(t *testing.T) {
	restore := ossandbox.SetSupportedForTest(func() bool { return true })
	defer restore()

	h := newVisitorNodeHarness(t, "", nil)
	if _, err := h.call("launchers.managed", map[string]any{
		"launchers": []proto.ManagedLauncher{{Name: "my-agy", Agent: "agy"}},
	}); err != nil {
		t.Fatalf("launchers.managed: %v", err)
	}
	rt := connectRORuntime(t, h, "agy", "agy", "agy",
		roCaps(true, true, true, true, false))

	cases := []struct {
		launcher string
		sid      string
	}{
		{"agy", "agy-downgrade-base-1"},
		{"my-agy", "agy-downgrade-managed-1"},
	}
	for _, tc := range cases {
		if _, raw, err := roStart(t, h, tc.launcher, tc.sid, nil); err != nil {
			t.Fatalf("initial %s start: %v raw=%s", tc.launcher, err, raw)
		}
		rt.notifySession(tc.sid, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, tc.sid, rt.id)
	}

	// The re-hello keeps caps.enforce_readonly but drops the default launcher and the whole launcher list; the agy
	// fallback must not resurrect support for either the base or the managed alias.
	rt.reHello("agy", "", roCaps(true, true, true, true, false))
	assertPeerAlive(t, rt)
	for _, tc := range cases {
		rt.notifySession(tc.sid, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, tc.sid, rt.id)
	}

	for _, tc := range cases {
		raw, err := roSend(t, h, tc.sid, "agy-downgrade-send-"+tc.launcher)
		assertROUnsupported(t, err, raw)
		raw, err = roModes(t, h, tc.sid)
		assertROUnsupported(t, err, raw)
		assertRODenied(t, roInteraction(t, rt, tc.sid, proto.IxPermission, "Bash",
			map[string]any{"command": "touch " + filepath.Join(h.cwd, "cleared-catalog-denied")}, nil))
		raw, err = h.call("session.start", map[string]any{
			"resume_session_id": tc.sid, "cwd": h.cwd, "launcher": tc.launcher,
			"permission_mode": proto.ModePlan, "enforce_readonly": true,
		})
		assertROUnsupported(t, err, raw)
	}

	if got := rt.callCount("session.send"); got != 0 {
		t.Fatalf("cleared agy catalog received %d sends", got)
	}
	if got := rt.callCount("session.modes"); got != 0 {
		t.Fatalf("cleared agy catalog received %d modes calls", got)
	}
	if got := rt.callCount("session.start"); got != len(cases) {
		t.Fatalf("cleared agy catalog received %d starts, want only the %d initial ones", got, len(cases))
	}
}

// TestExternalEnforcedReadonlyStartRevokesDuringPreparePull withdraws the read-only capability while the start is
// blocked in the on-demand launcher pull preparation point. The final pre-RPC recheck must refuse with zero start RPCs.
func TestExternalEnforcedReadonlyStartRevokesDuringPreparePull(t *testing.T) {
	restore := ossandbox.SetSupportedForTest(func() bool { return true })
	defer restore()

	h := newVisitorNodeHarness(t, "", nil)
	if _, err := h.call("launchers.catalog", map[string]any{
		"launchers": []map[string]any{{
			"name": "my-agy", "agent": "agy", "rev": "r1",
			"withheld": true, "delivery": "on_demand",
		}},
	}); err != nil {
		t.Fatalf("launchers.catalog: %v", err)
	}
	rt := connectRORuntime(t, h, "agy", "agy", "agy",
		roCaps(true, true, true, true, false),
		map[string]any{"name": "my-agy", "agent": "agy"})

	arrived, releasePull := h.blockLaunchersPull()
	sid := "agy-pull-revoke-1"
	type startResult struct {
		raw json.RawMessage
		err error
	}
	startDone := make(chan startResult, 1)
	go func() {
		raw, err := h.call("session.start", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "my-agy",
			"permission_mode": proto.ModePlan, "enforce_readonly": true,
		})
		startDone <- startResult{raw, err}
	}()
	select {
	case <-arrived:
	case <-time.After(20 * time.Second):
		t.Fatal("launchers.pull was not reached during start preparation")
	}

	rt.reHello("agy", "agy", roCaps(true, true, true, false, false))
	close(releasePull)

	result := <-startDone
	assertROUnsupported(t, result.err, result.raw)
	if got := rt.callCount("session.start"); got != 0 {
		t.Fatalf("start RPC dispatched after preparation revoked the capability: %d", got)
	}
	assertNoStatePut(t, h, sid)
}

// TestExternalEnforcedReadonlyForkNoRowRevokes covers a fork RPC that returns only an id and no
// session row: after revocation the node must neither claim the id nor persist state, and the failed id stays isolated.
func TestExternalEnforcedReadonlyForkNoRowRevokes(t *testing.T) {
	restore := ossandbox.SetSupportedForTest(func() bool { return true })
	defer restore()

	h := newVisitorNodeHarness(t, "", nil)
	caps := roCaps(true, true, true, true, false)
	caps["fork"] = true
	rt := connectRORuntime(t, h, "agy", "agy", "agy", caps)
	const sid = "agy-fork-norow-1"
	startAndOwnRO(t, h, rt, sid, "agy")

	forkID := sid + "-fork"
	rt.setForkIDOnly()
	releaseFork := rt.blockFork(nil)
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(releaseFork) }) })

	forkDone := make(chan struct {
		raw json.RawMessage
		err error
	}, 1)
	go func() {
		raw, err := h.call("session.fork", map[string]any{
			"session_id": sid, "at_item_id": "item-1",
		})
		forkDone <- struct {
			raw json.RawMessage
			err error
		}{raw, err}
	}()
	waitUntil(t, "fork reached runtime", func() bool {
		return rt.callCount("session.fork") == 1
	})

	// Deliberately never report forkID: acceptance happens without a runtime row.
	rt.reHello("agy", "agy", roCaps(true, true, true, false, false))
	assertPeerAlive(t, rt)
	once.Do(func() { close(releaseFork) })

	result := <-forkDone
	var rpcErr *rpc.Error
	if !errors.As(result.err, &rpcErr) || rpcErr.Code != "runtime_away" {
		t.Fatalf("rowless revoked fork expected runtime_away, got err=%v raw=%s", result.err, result.raw)
	}
	assertROSessionAbsent(t, h, forkID)
	h.mu.Lock()
	bound := h.bindings[forkID]
	h.mu.Unlock()
	if bound != "" {
		t.Fatalf("revoked rowless fork registered binding %q for %s", bound, forkID)
	}
	assertNoStatePut(t, h, forkID)

	raw, err := roSend(t, h, forkID, "norow-fork-send")
	assertROUnsupported(t, err, raw)
	raw, err = roModes(t, h, forkID)
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.send"); got != 0 {
		t.Fatalf("tainted rowless fork received %d sends", got)
	}
	if got := rt.callCount("session.modes"); got != 0 {
		t.Fatalf("tainted rowless fork received %d modes calls", got)
	}
}

func TestExternalEnforcedReadonlyResumeRecordRoute(t *testing.T) {
	records := []struct {
		name  string
		state string
	}{
		{"engine runtime owner", `{"dispatch_readonly":true,"launcher":"reviewbot","engine_runtime":"paseo"}`},
		{"pane owner", `{"dispatch_readonly":true,"launcher":"reviewbot","pane":"herdr:0"}`},
	}
	for _, tc := range records {
		t.Run(tc.name, func(t *testing.T) {
			const sid = "resume-record-conflict-1"
			initial := map[string]json.RawMessage{
				sid: json.RawMessage(tc.state),
			}
			h := newVisitorNodeHarness(t, "", initial)
			rt := connectRORuntime(t, h, "ext-ro-resume-record", "reviewbot", "reviewbot",
				roCaps(true, true, true, true, false))
			rt.notifySession(sid, proto.StatusIdle, nil)
			waitROSessionOwnedBy(t, h, sid, rt.id)

			raw, err := h.call("session.start", map[string]any{
				"resume_session_id": sid, "cwd": h.cwd, "launcher": "reviewbot",
				"permission_mode": proto.ModePlan, "enforce_readonly": true,
			})
			assertROUnsupported(t, err, raw)
			if got := rt.callCount("session.start"); got != 0 {
				t.Fatalf("conflicting record received %d starts", got)
			}
		})
	}

	t.Run("local transcript ownership", func(t *testing.T) {
		const sid = "11111111-1111-4111-8111-111111111111"
		initial := map[string]json.RawMessage{
			sid: json.RawMessage(`{"dispatch_readonly":true,"launcher":"reviewbot"}`),
		}
		h := newVisitorNodeHarness(t, "", initial)
		transcript := filepath.Join(h.home, ".claude", "projects", "-project", sid+".jsonl")
		if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(transcript, []byte(`{"type":"user"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		rt := connectRORuntime(t, h, "ext-ro-resume-transcript", "reviewbot", "reviewbot",
			roCaps(true, true, true, true, false))
		rt.notifySession(sid, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, sid, rt.id)

		raw, err := h.call("session.start", map[string]any{
			"resume_session_id": sid, "cwd": h.cwd, "launcher": "reviewbot",
			"permission_mode": proto.ModePlan, "enforce_readonly": true,
		})
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.start"); got != 0 {
			t.Fatalf("transcript conflict received %d starts", got)
		}
	})

	for _, host := range []string{proto.HostAgy, proto.EnginePaseo} {
		t.Run("explicit host "+host, func(t *testing.T) {
			const sid = "resume-host-external-1"
			initial := map[string]json.RawMessage{
				sid: json.RawMessage(`{"enforce_readonly_runtime":"ext-ro-host-binding","dispatch_readonly":true,"launcher":"reviewbot"}`),
			}
			h := newVisitorNodeHarness(t, "", initial)
			if host == proto.EnginePaseo {
				if _, err := h.call("engine.use", map[string]any{"engine": proto.EnginePaseo}); err != nil {
					t.Fatalf("engine.use paseo: %v", err)
				}
			}
			rt := connectRORuntime(t, h, "ext-ro-host-binding", "reviewbot", "reviewbot",
				roCaps(true, true, true, true, false))

			raw, err := h.call("session.start", map[string]any{
				"resume_session_id": sid, "cwd": h.cwd, "launcher": "reviewbot", "host": host,
				"permission_mode": proto.ModePlan, "enforce_readonly": true,
			})
			assertROUnsupported(t, err, raw)
			if got := rt.callCount("session.start"); got != 0 {
				t.Fatalf("explicit %s host received %d starts", host, got)
			}
		})
	}
}

func TestExternalEnforcedReadonlyAcceptancePreemptionTaintsSession(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	a := connectRORuntime(t, h, "ext-ro-preempt-a", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	b := connectRORuntime(t, h, "ext-ro-preempt-b", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "acceptance-preempt-1"

	release := a.blockStart(nil)
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	startDone := make(chan struct {
		raw json.RawMessage
		err error
	}, 1)
	go func() {
		_, raw, err := roStart(t, h, "reviewbot", sid, nil)
		startDone <- struct {
			raw json.RawMessage
			err error
		}{raw, err}
	}()
	waitUntil(t, "A start reached runtime", func() bool {
		return a.callCount("session.start") == 1
	})

	b.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, b.id)

	once.Do(func() { close(release) })
	result := <-startDone
	var rpcErr *rpc.Error
	if !errors.As(result.err, &rpcErr) || rpcErr.Code != "runtime_away" {
		t.Fatalf("preempted acceptance expected runtime_away, got err=%v raw=%s", result.err, result.raw)
	}
	assertNoStatePut(t, h, sid)

	raw, err := roSend(t, h, sid, "preempted-b-send")
	assertROUnsupported(t, err, raw)
	if got := b.callCount("session.send"); got != 0 {
		t.Fatalf("tainted session sent %d times to B", got)
	}
	raw, err = roModes(t, h, sid)
	assertROUnsupported(t, err, raw)
	if got := b.callCount("session.modes"); got != 0 {
		t.Fatalf("tainted session changed modes %d times on B", got)
	}
	assertRODenied(t, roInteraction(t, b, sid, proto.IxPermission, "Bash",
		map[string]any{"command": "touch " + filepath.Join(h.cwd, "preempt-marker")}, nil))
	if got := b.callCount("session.interrupt"); got != 0 {
		t.Fatalf("tainted session interrupted the preempting runtime %d times", got)
	}
}

func TestExternalEnforcedReadonlySteerInterruptRevokesSend(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	caps := roCaps(true, true, true, true, false)
	caps["interrupt"] = true
	rt := connectRORuntime(t, h, "ext-ro-steer-revoke", "reviewbot", "reviewbot", caps)
	const sid = "steer-revoke-1"
	startAndOwnRO(t, h, rt, sid, "reviewbot")
	rt.notifySession(sid, proto.StatusWorking, nil)

	releaseInterrupt := rt.blockInterrupt()
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(releaseInterrupt) }) })
	sendDone := make(chan struct {
		raw json.RawMessage
		err error
	}, 1)
	go func() {
		raw, err := h.call("session.send", map[string]any{
			"session_id": sid, "text": "continue", "client_msg_id": "steer-revoke", "steer": true,
		})
		sendDone <- struct {
			raw json.RawMessage
			err error
		}{raw, err}
	}()
	waitUntil(t, "steer interrupt reached runtime", func() bool {
		return rt.callCount("session.interrupt") == 1
	})

	rt.reHello("reviewbot", "reviewbot", roCaps(true, true, true, false, false))
	once.Do(func() { close(releaseInterrupt) })

	result := <-sendDone
	assertROUnsupported(t, result.err, result.raw)
	if got := rt.callCount("session.send"); got != 0 {
		t.Fatalf("revoked steer send reached runtime %d times", got)
	}
}

// TestExternalEnforcedReadonlyResumeBlockedAfterStartFailure verifies that a failed read-only start poisons its
// session ID for every later resume, with or without the explicit flag, and before any runtime start is issued.
func TestExternalEnforcedReadonlyResumeBlockedAfterStartFailure(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-failed-resume", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "0123456789abcdef0123456789abcdef"

	release := rt.blockStartFor(sid, errors.New("fake runtime rejected the start"))
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	startDone := make(chan struct {
		raw json.RawMessage
		err error
	}, 1)
	go func() {
		raw, err := h.call("session.start", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "reviewbot",
			"permission_mode": proto.ModePlan, "enforce_readonly": true,
		})
		startDone <- struct {
			raw json.RawMessage
			err error
		}{raw, err}
	}()
	waitUntil(t, "blocked start reached runtime", func() bool {
		return rt.callCount("session.start") == 1
	})
	once.Do(func() { close(release) })
	if result := <-startDone; result.err == nil {
		t.Fatalf("failed start unexpectedly succeeded: %s", result.raw)
	}

	for _, extra := range []map[string]any{
		{"permission_mode": proto.ModeBypass},
		{"permission_mode": proto.ModeBypass, "enforce_readonly": true},
	} {
		params := map[string]any{
			"resume_session_id": sid, "cwd": h.cwd, "launcher": "reviewbot",
		}
		for k, v := range extra {
			params[k] = v
		}
		raw, err := h.call("session.start", params)
		assertROUnsupported(t, err, raw)
	}
	if got := rt.callCount("session.start"); got != 1 {
		t.Fatalf("tainted resume issued %d session.start calls, want 1", got)
	}
	if cmd := h.herdr.firstTypedCommand(); cmd != "" {
		t.Fatalf("herdr received a command during tainted resume: %q", cmd)
	}
}

// TestExternalEnforcedReadonlyStartErrorBodyTaintsSession covers a runtime RPC that succeeds but carries a
// session.start_error body: the node must not publish or persist that session, and a later report of the same id stays
// isolated.
func TestExternalEnforcedReadonlyStartErrorBodyTaintsSession(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-err-body", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "ext-ro-err-body-1"
	rt.blockStartErrorBodyFor(sid, "boom")

	_, raw, err := roStart(t, h, "reviewbot", sid, nil)
	if err == nil {
		t.Fatalf("start_error body must fail the accepted start: %s", raw)
	}
	assertNoStatePut(t, h, sid)
	assertROSessionAbsent(t, h, sid)

	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	raw, err = roSend(t, h, sid, "err-body-send")
	assertROUnsupported(t, err, raw)
	raw, err = roModes(t, h, sid)
	assertROUnsupported(t, err, raw)
	assertRODenied(t, roInteraction(t, rt, sid, proto.IxPermission, "Bash",
		map[string]any{"command": "touch " + filepath.Join(h.cwd, "err-body-marker")}, nil))

	if got := rt.callCount("session.start"); got != 1 {
		t.Fatalf("runtime received %d starts, want 1", got)
	}
	if got := rt.callCount("session.send"); got != 0 {
		t.Fatalf("tainted start-error session received %d sends", got)
	}
	if got := rt.callCount("session.modes"); got != 0 {
		t.Fatalf("tainted start-error session received %d modes calls", got)
	}
	assertNoStatePut(t, h, sid)
}

// TestExternalEnforcedReadonlyPlainStartAfterFailedWindow proves a plain concurrent start on the same connection
// keeps working after a read-only window fails, while rows leaked into that window stay permanently tainted.
func TestExternalEnforcedReadonlyPlainStartAfterFailedWindow(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-concurrent", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sidA = "concurrent-ro-a"
	const sidB = "concurrent-plain-b"
	const leakID = "concurrent-leaked-row"

	releaseA := rt.blockStartFor(sidA, errors.New("fake runtime rejected the start"))
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(releaseA) }) })
	startDone := make(chan struct {
		raw json.RawMessage
		err error
	}, 1)
	go func() {
		raw, err := h.call("session.start", map[string]any{
			"session_id": sidA, "cwd": h.cwd, "launcher": "reviewbot",
			"permission_mode": proto.ModePlan, "enforce_readonly": true,
		})
		startDone <- struct {
			raw json.RawMessage
			err error
		}{raw, err}
	}()
	waitUntil(t, "A start reached runtime", func() bool {
		return rt.callCount("session.start") == 1
	})

	rt.notifySession(leakID, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, leakID, rt.id)

	rawB, errB := h.call("session.start", map[string]any{
		"session_id": sidB, "cwd": h.cwd, "launcher": "reviewbot",
		"permission_mode": proto.ModeDefault,
	})
	if errB != nil {
		t.Fatalf("concurrent plain start B failed: %v raw=%s", errB, rawB)
	}
	if got := rt.callCount("session.start"); got != 2 {
		t.Fatalf("plain B did not reach runtime, starts=%d", got)
	}
	rt.notifySession(sidB, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sidB, rt.id)

	once.Do(func() { close(releaseA) })
	if result := <-startDone; result.err == nil {
		t.Fatalf("failed start A unexpectedly succeeded: %s", result.raw)
	}

	raw, err := roSend(t, h, sidB, "plain-b-after-a-failure")
	if err != nil {
		t.Fatalf("plain B send must survive the failed A window: %v raw=%s", err, raw)
	}
	if got := rt.callCount("session.send"); got != 1 {
		t.Fatalf("plain B send count=%d, want 1", got)
	}
	raw, err = roModes(t, h, sidB)
	if err != nil {
		t.Fatalf("plain B modes must survive the failed A window: %v raw=%s", err, raw)
	}
	if got := rt.callCount("session.modes"); got != 1 {
		t.Fatalf("plain B modes count=%d, want 1", got)
	}

	raw, err = roSend(t, h, leakID, "leaked-row-send")
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.send"); got != 1 {
		t.Fatalf("leaked row issued %d sends, want 0 new", got-1)
	}
	raw, err = roModes(t, h, leakID)
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.modes"); got != 1 {
		t.Fatalf("leaked row issued %d modes calls, want 0 new", got-1)
	}
}

// TestExternalEnforcedReadonlyPlainStartAfterFailReverse covers the reverse ordering with causal taint sequences: a
// plain start is already in flight when a concurrent read-only window marks its returned row; when both starts fail,
// the marked id is promoted into permanent isolation. Any later plain start (explicit id or runtime-returned orphan id)
// must fail closed and can never launder a failed-window orphan. The successful in-flight reclaim case is covered by
// TestExternalEnforcedReadonlyPlainStartAfterFailedWindow.
func TestExternalEnforcedReadonlyPlainStartAfterFailReverse(t *testing.T) {
	t.Run("both concurrent starts fail and the predicted id stays isolated", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		rt := connectRORuntime(t, h, "ext-ro-reversed", "reviewbot", "reviewbot",
			roCaps(true, true, true, true, false))
		const sidA = "reversed-ro-a"
		const sidX = "reversed-plain-x"

		releaseA := rt.blockStartFor(sidA, errors.New("fake runtime rejected the start"))
		releaseB := rt.blockStart(errors.New("fake runtime rejected the plain start"))
		var onceA, onceB sync.Once
		t.Cleanup(func() {
			onceA.Do(func() { close(releaseA) })
			onceB.Do(func() { close(releaseB) })
		})
		startA := make(chan struct {
			raw json.RawMessage
			err error
		}, 1)
		go func() {
			raw, err := h.call("session.start", map[string]any{
				"session_id": sidA, "cwd": h.cwd, "launcher": "reviewbot",
				"permission_mode": proto.ModePlan, "enforce_readonly": true,
			})
			startA <- struct {
				raw json.RawMessage
				err error
			}{raw, err}
		}()
		waitUntil(t, "A start reached runtime", func() bool {
			return rt.callCount("session.start") == 1
		})

		startB := make(chan struct {
			raw json.RawMessage
			err error
		}, 1)
		go func() {
			raw, err := h.call("session.start", map[string]any{
				"session_id": sidX, "cwd": h.cwd, "launcher": "reviewbot",
				"permission_mode": proto.ModeDefault,
			})
			startB <- struct {
				raw json.RawMessage
				err error
			}{raw, err}
		}()
		waitUntil(t, "B start reached runtime", func() bool {
			return rt.callCount("session.start") == 2
		})

		// The runtime reports B's predicted id while both starts are still inside the read-only window.
		rt.notifySession(sidX, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, sidX, rt.id)

		onceA.Do(func() { close(releaseA) })
		if result := <-startA; result.err == nil {
			t.Fatalf("failed start A unexpectedly succeeded: %s", result.raw)
		}

		onceB.Do(func() { close(releaseB) })
		if result := <-startB; result.err == nil {
			t.Fatalf("failed plain start B unexpectedly succeeded: %s", result.raw)
		}

		raw, err := roSend(t, h, sidX, "reversed-x-send")
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.send"); got != 0 {
			t.Fatalf("isolated row issued %d sends, want 0", got)
		}
		raw, err = roModes(t, h, sidX)
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.modes"); got != 0 {
			t.Fatalf("isolated row issued %d modes calls, want 0", got)
		}
		assertNoStatePut(t, h, sidX)
	})

	t.Run("post-failure plain starts cannot launder orphan", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		rt := connectRORuntime(t, h, "ext-ro-launder", "reviewbot", "reviewbot",
			roCaps(true, true, true, true, false))
		const sidA = "launder-ro-a"
		const leakID = "launder-leaked-row"

		releaseA := rt.blockStartFor(sidA, errors.New("fake runtime rejected the start"))
		var once sync.Once
		t.Cleanup(func() { once.Do(func() { close(releaseA) }) })
		startA := make(chan struct {
			raw json.RawMessage
			err error
		}, 1)
		go func() {
			raw, err := h.call("session.start", map[string]any{
				"session_id": sidA, "cwd": h.cwd, "launcher": "reviewbot",
				"permission_mode": proto.ModePlan, "enforce_readonly": true,
			})
			startA <- struct {
				raw json.RawMessage
				err error
			}{raw, err}
		}()
		waitUntil(t, "A start reached runtime", func() bool {
			return rt.callCount("session.start") == 1
		})

		rt.notifySession(leakID, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, leakID, rt.id)

		once.Do(func() { close(releaseA) })
		if result := <-startA; result.err == nil {
			t.Fatalf("failed start A unexpectedly succeeded: %s", result.raw)
		}

		// (a) Explicit session_id targeting the tainted orphan is rejected before any RPC is sent.
		startsBefore := rt.callCount("session.start")
		raw, err := h.call("session.start", map[string]any{
			"session_id": leakID, "cwd": h.cwd, "launcher": "reviewbot",
			"permission_mode": proto.ModeDefault,
		})
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.start"); got != startsBefore {
			t.Fatalf("explicit tainted start reached runtime: starts=%d want %d", got, startsBefore)
		}

		// (b) An unkeyed start whose runtime returns the tainted orphan is rejected by the causal sequence check
		// before the row is published.
		rt.setStartReturnID(leakID)
		raw, err = h.call("session.start", map[string]any{
			"cwd": h.cwd, "launcher": "reviewbot",
			"permission_mode": proto.ModeDefault,
		})
		var rpcErr *rpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != "runtime_away" {
			t.Fatalf("unkeyed start returning tainted id must fail runtime_away, got %v raw=%s", err, raw)
		}
		if got := rt.callCount("session.start"); got != startsBefore+1 {
			t.Fatalf("unkeyed start RPC count=%d, want %d", got, startsBefore+1)
		}
		assertNoStatePut(t, h, leakID)

		raw, err = roSend(t, h, leakID, "launder-leak-send")
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.send"); got != 0 {
			t.Fatalf("tainted orphan issued %d sends", got)
		}
		raw, err = roModes(t, h, leakID)
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.modes"); got != 0 {
			t.Fatalf("tainted orphan issued %d modes calls", got)
		}
	})
}

// TestExternalEnforcedReadonlyAgyForkSandbox verifies an agy read-only fork keeps the durable runtime binding and
// OS-sandbox evidence, sends carry the sandbox, resume is accepted, and Bash writes follow the OS-sandbox verdict.
func TestExternalEnforcedReadonlyAgyForkSandbox(t *testing.T) {
	restore := ossandbox.SetSupportedForTest(func() bool { return true })
	defer restore()

	h := newVisitorNodeHarness(t, "", nil)
	// No terminal engine is enabled: the agy runtime itself owns the session, so resume must stay on the runtime
	// route rather than being classified as an agy terminal pane.
	if _, err := h.call("engine.use", map[string]any{"hosts": []string{}, "default": ""}); err != nil {
		t.Fatalf("engine.use empty choice: %v", err)
	}
	caps := roCaps(true, true, true, true, false)
	caps["fork"] = true
	rt := connectRORuntime(t, h, "agy", "agy", "agy", caps)
	sandbox, _ := rt.hello["readonly_sandbox"].([]any)
	if len(sandbox) == 0 {
		t.Fatalf("agy handshake did not deliver readonly_sandbox: %#v", rt.hello)
	}

	const sid = "agy-fork-sandbox-1"
	startAndOwnRO(t, h, rt, sid, "agy")
	state := waitROState(t, h, sid, "enforce_readonly_os_sandbox")
	if state["enforce_readonly_runtime"] != "agy" || state["enforce_readonly_os_sandbox"] != true {
		t.Fatalf("agy start binding incomplete: %#v", state)
	}

	raw, err := h.call("session.fork", map[string]any{
		"session_id": sid, "at_item_id": "item-1",
	})
	if err != nil {
		t.Fatalf("agy readonly fork: %v raw=%s", err, raw)
	}
	var out struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(raw, &out) != nil || out.SessionID == "" {
		t.Fatalf("fork response missing session_id: %s %v", raw, err)
	}
	forkID := out.SessionID
	forkState := waitROState(t, h, forkID, "enforce_readonly_os_sandbox")
	if forkState["enforce_readonly_runtime"] != "agy" || forkState["enforce_readonly_os_sandbox"] != true {
		t.Fatalf("agy fork binding incomplete: %#v", forkState)
	}
	rt.notifySession(forkID, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, forkID, rt.id)

	raw, err = roSend(t, h, forkID, "agy-fork-send")
	if err != nil {
		t.Fatalf("agy fork send rejected: %v raw=%s", err, raw)
	}
	sendReq := rt.lastSend()
	if sendReq == nil || sendReq["enforce_readonly"] != true {
		t.Fatalf("fork send missing enforcement: %#v", sendReq)
	}
	sendSandbox, _ := sendReq["readonly_sandbox"].([]any)
	if len(sendSandbox) == 0 {
		t.Fatalf("fork send missing readonly_sandbox: %#v", sendReq)
	}

	// With durable sandbox evidence the OS-sandbox evaluation allows cwd writes that the server-side static
	// classifier would deny; the runtime itself enforces the filesystem boundary.
	assertROAllowed(t, roInteraction(t, rt, forkID, proto.IxPermission, "Bash",
		map[string]any{"command": "touch " + filepath.Join(h.cwd, "agy-fork-marker")}, nil))

	resumeRaw, resumeErr := h.call("session.start", map[string]any{
		"resume_session_id": forkID, "cwd": h.cwd, "launcher": "agy",
		"enforce_readonly": true,
	})
	if resumeErr != nil {
		t.Fatalf("agy fork resume rejected: %v raw=%s", resumeErr, resumeRaw)
	}
	resumeReq := rt.lastStart()
	if resumeReq == nil || resumeReq["resume"] != forkID || resumeReq["enforce_readonly"] != true {
		t.Fatalf("agy resume request wrong: %#v", resumeReq)
	}
	resumeSandbox, _ := resumeReq["readonly_sandbox"].([]any)
	if len(resumeSandbox) == 0 {
		t.Fatalf("agy resume missing readonly_sandbox: %#v", resumeReq)
	}
}

// TestExternalEnforcedReadonlyForkBlockedReHelloRevokes verifies a capability revocation during a blocked fork fails
// closed, persists nothing for the fork branch, and isolates later sends.
func TestExternalEnforcedReadonlyForkBlockedReHelloRevokes(t *testing.T) {
	restore := ossandbox.SetSupportedForTest(func() bool { return true })
	defer restore()

	h := newVisitorNodeHarness(t, "", nil)
	caps := roCaps(true, true, true, true, false)
	caps["fork"] = true
	rt := connectRORuntime(t, h, "agy", "agy", "agy", caps)
	const sid = "agy-fork-revoke-1"
	startAndOwnRO(t, h, rt, sid, "agy")
	if state := waitROState(t, h, sid, "enforce_readonly_os_sandbox"); state["enforce_readonly_os_sandbox"] != true {
		t.Fatalf("sandbox evidence missing before fork: %#v", state)
	}

	forkID := sid + "-fork"
	releaseFork := rt.blockFork(nil)
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(releaseFork) }) })
	forkDone := make(chan struct {
		raw json.RawMessage
		err error
	}, 1)
	go func() {
		raw, err := h.call("session.fork", map[string]any{
			"session_id": sid, "at_item_id": "item-1",
		})
		forkDone <- struct {
			raw json.RawMessage
			err error
		}{raw, err}
	}()
	waitUntil(t, "fork reached runtime", func() bool {
		return rt.callCount("session.fork") == 1
	})
	rt.notifySession(forkID, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, forkID, rt.id)

	rt.reHello("agy", "agy", roCaps(true, true, true, false, false))
	assertPeerAlive(t, rt)
	once.Do(func() { close(releaseFork) })
	result := <-forkDone
	var rpcErr *rpc.Error
	if !errors.As(result.err, &rpcErr) || rpcErr.Code != "runtime_away" {
		t.Fatalf("revoked fork expected runtime_away, got err=%v raw=%s", result.err, result.raw)
	}
	assertNoStatePut(t, h, forkID)

	raw, err := roSend(t, h, forkID, "fork-revoked-send")
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.send"); got != 0 {
		t.Fatalf("revoked fork branch received %d sends", got)
	}
}

// TestExternalEnforcedReadonlyReplayTerminalLauncherRejected verifies a session ID bound to an external read-only
// runtime cannot be replayed through a terminal launcher: the route check refuses before any runtime or herdr start.
func TestExternalEnforcedReadonlyReplayTerminalLauncherRejected(t *testing.T) {
	const sid = "terminal-replay-bound-1"
	initial := map[string]json.RawMessage{
		sid: json.RawMessage(`{"enforce_readonly_runtime":"ext-ro-bound","dispatch_readonly":true,"launcher":"reviewbot"}`),
	}
	h := newVisitorNodeHarness(t, "", initial)
	rt := connectRORuntime(t, h, "ext-ro-bound", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))

	raw, err := h.call("session.start", map[string]any{
		"session_id": sid, "cwd": h.cwd, "launcher": "claude", "agent_type": "claude",
		"permission_mode": proto.ModeDefault,
	})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.start"); got != 0 {
		t.Fatalf("terminal replay reached runtime with %d starts", got)
	}
	if cmd := h.herdr.firstTypedCommand(); cmd != "" {
		t.Fatalf("terminal replay started herdr: %q", cmd)
	}
}

// TestExternalEnforcedReadonlyMetaOnlyRenamedAgyKeepsServerGate is the counterexample for OS-sandbox evaluation:
// an old row without a durable agy binding, re-handshaken as agy and carrying only the interaction metadata, must
// still pass through the server-side static gate (never EvaluateWithOSSandbox), so a cwd write is denied.
func TestExternalEnforcedReadonlyMetaOnlyRenamedAgyKeepsServerGate(t *testing.T) {
	restore := ossandbox.SetSupportedForTest(func() bool { return true })
	defer restore()

	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "agy", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	const sid = "meta-only-renamed-agy-1"
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)
	if state := h.state(sid); len(state) != 0 {
		t.Fatalf("old row must have no persisted readonly binding: %s", state)
	}

	reply := rt.reHello("agy", "agy", roCaps(true, true, true, true, false))
	sandbox, _ := reply["readonly_sandbox"].([]any)
	if len(sandbox) == 0 {
		t.Fatalf("renamed agy handshake missing readonly_sandbox: %#v", reply)
	}
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	assertRODenied(t, roInteraction(t, rt, sid, proto.IxPermission, "Bash",
		map[string]any{"command": "touch " + filepath.Join(h.cwd, "meta-renamed-marker")},
		map[string]any{"enforce_readonly": true}))
}

func TestExternalEnforcedReadonlyStickyReHandshake(t *testing.T) {
	t.Run("builtin family with readonly cap cannot fall back", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		rt := connectRORuntime(t, h, "ext-ro-rehandshake", "reviewbot", "reviewbot",
			roCaps(true, true, true, true, false))
		const sid = "ext-ro-rehandshake-1"
		startAndOwnRO(t, h, rt, sid, "reviewbot")
		before := rt.callCount("session.start")

		rt.reHello("claude", "reviewbot", roCaps(true, true, true, false, true),
			map[string]any{"name": "reviewbot", "agent": "claude"})
		raw, err := h.call("session.start", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "reviewbot",
			"permission_mode": proto.ModeDefault, "prompt": "leak",
		})
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.start"); got != before {
			t.Fatalf("downgraded family received %d new starts", got-before)
		}
	})

	t.Run("non-bound launcher alias is rejected", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		rt := connectRORuntime(t, h, "ext-ro-alias-replay", "reviewbot", "reviewbot",
			roCaps(true, true, true, true, false))
		const sid = "ext-ro-alias-replay-1"
		startAndOwnRO(t, h, rt, sid, "reviewbot")
		before := rt.callCount("session.start")

		rt.reHello("reviewbot", "reviewbot", roCaps(true, true, true, true, false),
			map[string]any{"name": "reviewbot-alt", "agent": "reviewbot"})
		raw, err := h.call("session.start", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "reviewbot-alt",
			"permission_mode": proto.ModeDefault, "prompt": "leak",
		})
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.start"); got != before {
			t.Fatalf("alias launcher received %d new starts", got-before)
		}
	})
}

func TestExternalEnforcedReadonlyPlainForkKeepsBinding(t *testing.T) {
	const source = "plain-assistant-source"
	const target = source + "-fork"
	initial := map[string]json.RawMessage{
		source: json.RawMessage(`{"runtime_assistant":true}`),
		target: json.RawMessage(`{"enforce_readonly_runtime":"ext-ro-target","dispatch_readonly":true,"launcher":"reviewbot"}`),
	}
	h := newVisitorNodeHarness(t, "", initial)
	caps := roCaps(true, true, true, true, false)
	caps["fork"] = true
	rt := connectRORuntime(t, h, "ext-ro-fork-source", "reviewbot", "reviewbot", caps)
	rt.notifySession(source, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, source, rt.id)

	rt.setForkIDOnly()
	raw, err := h.call("session.fork", map[string]any{
		"session_id": source, "at_item_id": "item-1",
	})
	assertROCode(t, err, raw, "runtime_away")
	if got := rt.callCount("session.fork"); got != 1 {
		t.Fatalf("fork RPC count=%d, want 1", got)
	}

	state := roState(t, h, target)
	if state["enforce_readonly_runtime"] != "ext-ro-target" || state["dispatch_readonly"] != true {
		t.Fatalf("fork overwrote readonly target state: %#v", state)
	}
	for _, putID := range h.statePutsSnapshot() {
		if putID == target {
			t.Fatalf("rejected fork persisted target state: %#v", state)
		}
	}

	raw, err = roSend(t, h, target, "plain-fork-target-send")
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.send"); got != 0 {
		t.Fatalf("protected target received %d sends", got)
	}
	assertRODenied(t, roInteraction(t, rt, target, proto.IxPermission, "Write",
		map[string]any{"file_path": filepath.Join(h.cwd, "fork-target.txt"), "content": "x"}, nil))
	raw, err = roModes(t, h, target)
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.modes"); got != 0 {
		t.Fatalf("protected target received %d modes calls", got)
	}
}

func TestExternalEnforcedReadonlyPlainForkRowKeepsBinding(t *testing.T) {
	const source = "plain-fork-row-source"
	const target = source + "-fork"
	const parent = source + "-protected-parent"
	tests := []struct {
		name        string
		parentID    string
		protectedID string
		initial     map[string]json.RawMessage
	}{
		{
			name:        "protected target row",
			protectedID: target,
			initial: map[string]json.RawMessage{
				source: json.RawMessage(`{"runtime_assistant":true}`),
				target: json.RawMessage(`{"enforce_readonly_runtime":"ext-ro-target","dispatch_readonly":true,"launcher":"reviewbot"}`),
			},
		},
		{
			name:        "protected parent row",
			parentID:    parent,
			protectedID: parent,
			initial: map[string]json.RawMessage{
				source: json.RawMessage(`{"runtime_assistant":true}`),
				parent: json.RawMessage(`{"enforce_readonly_runtime":"ext-ro-parent","dispatch_readonly":true,"launcher":"reviewbot"}`),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newVisitorNodeHarness(t, "", tt.initial)
			caps := roCaps(true, true, true, true, false)
			caps["fork"] = true
			rt := connectRORuntime(t, h, "ext-ro-fork-row-source", "reviewbot", "reviewbot", caps)
			rt.notifySession(source, proto.StatusIdle, nil)
			waitROSessionOwnedBy(t, h, source, rt.id)
			rt.setForkParentID(tt.parentID)

			raw, err := h.call("session.fork", map[string]any{
				"session_id": source, "at_item_id": "item-1",
			})
			assertROCode(t, err, raw, "runtime_away")
			if got := rt.callCount("session.fork"); got != 1 {
				t.Fatalf("fork RPC count=%d, want 1", got)
			}

			state := roState(t, h, tt.protectedID)
			if state["enforce_readonly_runtime"] == "" || state["dispatch_readonly"] != true {
				t.Fatalf("protected fork relation changed: %#v", state)
			}
			if tt.parentID != "" {
				if raw := h.state(target); len(raw) != 0 {
					t.Fatalf("rejected fork target was persisted: %s", raw)
				}
			}
			for _, putID := range h.statePutsSnapshot() {
				if putID == target || putID == parent {
					t.Fatalf("rejected fork persisted state for %s", putID)
				}
			}
			if tt.protectedID == target {
				raw, err = roSend(t, h, target, "fork-row-target-send")
				assertROUnsupported(t, err, raw)
				if got := rt.callCount("session.send"); got != 0 {
					t.Fatalf("protected target received %d sends", got)
				}
			}
		})
	}
}

func TestExternalEnforcedReadonlyPendingConnScope(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	a := connectRORuntime(t, h, "cross-ro-conn-a", "reviewbot", "reviewbot-a",
		roCaps(true, true, true, true, false))
	b := connectRORuntime(t, h, "cross-plain-conn-b", "reviewbot", "reviewbot-b",
		roCaps(true, true, true, true, false))
	const roSID = "cross-ro-a"
	const predictedID = "cross-predicted-x"

	releaseA := a.blockStartFor(roSID, errors.New("readonly start failed"))
	releaseB := b.blockStartFor(predictedID, nil)
	var onceA, onceB sync.Once
	t.Cleanup(func() {
		onceA.Do(func() { close(releaseA) })
		onceB.Do(func() { close(releaseB) })
	})

	startA := make(chan struct {
		raw json.RawMessage
		err error
	}, 1)
	go func() {
		raw, err := h.call("session.start", map[string]any{
			"session_id": roSID, "cwd": h.cwd, "launcher": "reviewbot-a",
			"permission_mode": proto.ModePlan, "enforce_readonly": true,
		})
		startA <- struct {
			raw json.RawMessage
			err error
		}{raw, err}
	}()
	waitUntil(t, "A readonly start reached runtime", func() bool {
		return a.callCount("session.start") == 1
	})

	startB := make(chan struct {
		raw json.RawMessage
		err error
	}, 1)
	go func() {
		raw, err := h.call("session.start", map[string]any{
			"session_id": predictedID, "cwd": h.cwd, "launcher": "reviewbot-b",
			"permission_mode": proto.ModeDefault,
		})
		startB <- struct {
			raw json.RawMessage
			err error
		}{raw, err}
	}()
	waitUntil(t, "B plain start reached runtime", func() bool {
		return b.callCount("session.start") == 1
	})

	a.notifySession(predictedID, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, predictedID, a.id)

	onceA.Do(func() { close(releaseA) })
	if result := <-startA; result.err == nil {
		t.Fatalf("readonly A unexpectedly succeeded: %s", result.raw)
	}
	onceB.Do(func() { close(releaseB) })
	resultB := <-startB
	assertROCode(t, resultB.err, resultB.raw, "runtime_away")

	raw, err := roSend(t, h, predictedID, "cross-conn-x-send")
	assertROUnsupported(t, err, raw)
	if got := b.callCount("session.send"); got != 0 {
		t.Fatalf("B sent to cross-connection orphan: %d", got)
	}
	raw, err = roModes(t, h, predictedID)
	assertROUnsupported(t, err, raw)
	if got := b.callCount("session.modes"); got != 0 {
		t.Fatalf("B changed cross-connection orphan modes: %d", got)
	}
}

func TestExternalEnforcedReadonlyPlainSameIDAsReadonlyPending(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	plain := connectRORuntime(t, h, "same-id-plain", "reviewbot", "reviewbot-plain",
		roCaps(true, true, true, true, false))
	ro := connectRORuntime(t, h, "same-id-ro", "reviewbot", "reviewbot-ro",
		roCaps(true, true, true, true, false))
	const sid = "same-predicted-id"

	releasePlain := plain.blockStartFor(sid, nil)
	releaseRO := ro.blockStartFor(sid, errors.New("readonly start failed"))
	var oncePlain, onceRO sync.Once
	t.Cleanup(func() {
		oncePlain.Do(func() { close(releasePlain) })
		onceRO.Do(func() { close(releaseRO) })
	})

	startPlain := make(chan struct {
		raw json.RawMessage
		err error
	}, 1)
	go func() {
		raw, err := h.call("session.start", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "reviewbot-plain",
			"permission_mode": proto.ModeDefault,
		})
		startPlain <- struct {
			raw json.RawMessage
			err error
		}{raw, err}
	}()
	waitUntil(t, "plain start reached runtime", func() bool {
		return plain.callCount("session.start") == 1
	})

	startRO := make(chan struct {
		raw json.RawMessage
		err error
	}, 1)
	go func() {
		raw, err := h.call("session.start", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "reviewbot-ro",
			"permission_mode": proto.ModePlan, "enforce_readonly": true,
		})
		startRO <- struct {
			raw json.RawMessage
			err error
		}{raw, err}
	}()
	waitUntil(t, "readonly start reached runtime", func() bool {
		return ro.callCount("session.start") == 1
	})

	oncePlain.Do(func() { close(releasePlain) })
	resultPlain := <-startPlain
	assertROCode(t, resultPlain.err, resultPlain.raw, "runtime_away")
	assertNoStatePut(t, h, sid)

	raw, err := roSend(t, h, sid, "same-id-plain-send")
	assertROUnsupported(t, err, raw)
	if got := plain.callCount("session.send"); got != 0 {
		t.Fatalf("plain runtime received %d sends for readonly-pending id", got)
	}

	onceRO.Do(func() { close(releaseRO) })
	resultRO := <-startRO
	if resultRO.err == nil {
		t.Fatalf("readonly start unexpectedly succeeded: %s", resultRO.raw)
	}
}

func TestExternalEnforcedReadonlyWrongReturnID(t *testing.T) {
	for _, explicit := range []bool{true, false} {
		name := "explicit expected id"
		if !explicit {
			name = "unkeyed start"
		}
		t.Run(name, func(t *testing.T) {
			h := newVisitorNodeHarness(t, "", nil)
			rt := connectRORuntime(t, h, "wrong-return-id", "reviewbot", "reviewbot",
				roCaps(true, true, true, true, false))
			const roSID = "wrong-return-ro"
			const expectedSID = "wrong-return-sidb"
			const leakID = "wrong-return-leak"

			releaseA := rt.blockStartFor(roSID, errors.New("readonly start failed"))
			releaseB := rt.blockStart(nil)
			var onceA, onceB sync.Once
			t.Cleanup(func() {
				onceA.Do(func() { close(releaseA) })
				onceB.Do(func() { close(releaseB) })
			})

			startA := make(chan struct {
				raw json.RawMessage
				err error
			}, 1)
			go func() {
				raw, err := h.call("session.start", map[string]any{
					"session_id": roSID, "cwd": h.cwd, "launcher": "reviewbot",
					"permission_mode": proto.ModePlan, "enforce_readonly": true,
				})
				startA <- struct {
					raw json.RawMessage
					err error
				}{raw, err}
			}()
			waitUntil(t, "readonly start reached runtime", func() bool {
				return rt.callCount("session.start") == 1
			})
			rt.setStartReturnID(leakID)

			params := map[string]any{
				"cwd": h.cwd, "launcher": "reviewbot",
				"permission_mode": proto.ModeDefault,
			}
			if explicit {
				params["session_id"] = expectedSID
			}
			startB := make(chan struct {
				raw json.RawMessage
				err error
			}, 1)
			go func() {
				raw, err := h.call("session.start", params)
				startB <- struct {
					raw json.RawMessage
					err error
				}{raw, err}
			}()
			waitUntil(t, "plain start reached runtime", func() bool {
				return rt.callCount("session.start") == 2
			})

			rt.notifySession(leakID, proto.StatusIdle, nil)
			waitROSessionOwnedBy(t, h, leakID, rt.id)
			onceA.Do(func() { close(releaseA) })
			if result := <-startA; result.err == nil {
				t.Fatalf("readonly start unexpectedly succeeded: %s", result.raw)
			}
			onceB.Do(func() { close(releaseB) })
			resultB := <-startB
			assertROCode(t, resultB.err, resultB.raw, "runtime_away")

			raw, err := roSend(t, h, leakID, "wrong-return-leak-send")
			assertROUnsupported(t, err, raw)
			raw, err = roModes(t, h, leakID)
			assertROUnsupported(t, err, raw)
			assertNoStatePut(t, h, leakID)
		})
	}
}

func TestExternalEnforcedReadonlyPlainPullRecheck(t *testing.T) {
	restore := ossandbox.SetSupportedForTest(func() bool { return true })
	defer restore()

	h := newVisitorNodeHarness(t, "", nil)
	if _, err := h.call("launchers.catalog", map[string]any{
		"launchers": []map[string]any{{
			"name": "my-agy", "agent": "agy", "rev": "r1",
			"withheld": true, "delivery": "on_demand",
		}},
	}); err != nil {
		t.Fatalf("launchers.catalog: %v", err)
	}
	rt := connectRORuntime(t, h, "agy", "agy", "agy",
		roCaps(true, true, true, true, false),
		map[string]any{"name": "my-agy", "agent": "agy"})

	arrived, releasePull := h.blockLaunchersPull()
	const sid = "plain-pull-bind-1"
	type startResult struct {
		raw json.RawMessage
		err error
	}
	startDone := make(chan startResult, 1)
	go func() {
		raw, err := h.call("session.start", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "my-agy",
			"permission_mode": proto.ModeDefault, "prompt": "plain-prompt",
		})
		startDone <- startResult{raw, err}
	}()
	select {
	case <-arrived:
	case <-time.After(20 * time.Second):
		t.Fatal("plain start did not reach launchers.pull")
	}

	if _, _, err := roStart(t, h, "agy", sid, nil); err != nil {
		t.Fatalf("protected agy start during pull: %v", err)
	}
	state := waitROState(t, h, sid, "enforce_readonly_runtime")
	if state["enforce_readonly_runtime"] != rt.id {
		t.Fatalf("protected binding was not persisted: %#v", state)
	}
	startsBefore := rt.callCount("session.start")

	close(releasePull)
	result := <-startDone
	assertROUnsupported(t, result.err, result.raw)
	if got := rt.callCount("session.start"); got != startsBefore {
		t.Fatalf("unprotected plain start dispatched after binding: starts=%d before=%d", got, startsBefore)
	}
}

func TestExternalEnforcedReadonlyOfflineResumeEngine(t *testing.T) {
	const sid = "01234567-89ab-cdef-0123-456789abcdef"

	writeOfflineTranscript := func(t *testing.T, h *visitorNodeHarness) {
		t.Helper()
		transcript := filepath.Join(h.home, ".claude", "projects", "-project", sid+".jsonl")
		if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(transcript, []byte(`{"type":"user"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("plain offline session routes to resume-capable engine", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		if _, err := h.call("engine.use", map[string]any{"engine": proto.EnginePaseo}); err != nil {
			t.Fatalf("engine.use paseo: %v", err)
		}
		owner := connectRORuntime(t, h, "claude-offline-a", "claude", "claude",
			roCaps(true, true, true, false, false))
		engineCaps := roCaps(true, true, true, false, true)
		engineCaps["resume"] = true
		engine := connectRORuntime(t, h, "paseo", "paseo", "paseo", engineCaps)

		writeOfflineTranscript(t, h)
		owner.notifySession(sid, proto.StatusOffline, map[string]any{
			"resume_argv": []string{"claude", "resume", sid},
		})
		waitROSessionOwnedBy(t, h, sid, owner.id)

		engine.setStartReturnID(sid)
		raw, err := h.call("session.start", map[string]any{
			"resume_session_id": sid, "cwd": h.cwd, "launcher": "paseo",
			"permission_mode": proto.ModeDefault,
		})
		if err != nil {
			t.Fatalf("engine takeover of plain offline session: %v raw=%s", err, raw)
		}
		var started struct {
			Session proto.Session `json:"session"`
		}
		if err := json.Unmarshal(raw, &started); err != nil || started.Session.SessionID == "" {
			t.Fatalf("bad takeover response: %s %v", raw, err)
		}
		if started.Session.SessionID != sid {
			t.Fatalf("takeover returned %q, want %q", started.Session.SessionID, sid)
		}
		waitROSessionOwnedBy(t, h, sid, engine.id)
		if got := engine.callCount("session.start"); got != 1 {
			t.Fatalf("paseo received %d starts, want 1", got)
		}
		if got := owner.callCount("session.start"); got != 0 {
			t.Fatalf("offline owner received %d starts, want 0", got)
		}
	})

	t.Run("readonly binding blocks engine takeover", func(t *testing.T) {
		initial := map[string]json.RawMessage{
			sid: json.RawMessage(`{"enforce_readonly_runtime":"claude-offline-a","dispatch_readonly":true,"launcher":"claude"}`),
		}
		h := newVisitorNodeHarness(t, "", initial)
		if _, err := h.call("engine.use", map[string]any{"engine": proto.EnginePaseo}); err != nil {
			t.Fatalf("engine.use paseo: %v", err)
		}
		owner := connectRORuntime(t, h, "claude-offline-a", "claude", "claude",
			roCaps(true, true, true, false, false))
		engineCaps := roCaps(true, true, true, false, true)
		engineCaps["resume"] = true
		engine := connectRORuntime(t, h, "paseo", "paseo", "paseo", engineCaps)

		writeOfflineTranscript(t, h)
		owner.notifySession(sid, proto.StatusOffline, map[string]any{
			"resume_argv": []string{"claude", "resume", sid},
		})
		waitROSessionOwnedBy(t, h, sid, owner.id)

		raw, err := h.call("session.start", map[string]any{
			"resume_session_id": sid, "cwd": h.cwd, "launcher": "paseo",
			"permission_mode": proto.ModeDefault,
		})
		assertROUnsupported(t, err, raw)
		if got := engine.callCount("session.start"); got != 0 {
			t.Fatalf("readonly engine takeover received %d starts", got)
		}
	})
}

// TestExternalEnforcedReadonlyAssistantRuntimeGate covers an external runtime assistant conversation that is not a
// guest or Inbox session: its session.modes and session.send must share the unified read-only gate, and revocation
// must close every path without a new RPC.
func TestExternalEnforcedReadonlyAssistantRuntimeGate(t *testing.T) {
	const sid = "ext-ro-assistant-session"
	initial := map[string]json.RawMessage{
		sid: json.RawMessage(`{"runtime_assistant":true,"origin":"user","origin_known":true,"dispatch_readonly":true,"enforce_readonly_runtime":"ext-ro-asst","launcher":"reviewbot"}`),
	}
	h := newVisitorNodeHarness(t, "", initial)
	rt := connectRORuntime(t, h, "ext-ro-asst", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	// 1. A writable mode request is refused before any runtime RPC.
	raw, err := roModes(t, h, sid, proto.ModeBypass)
	assertROCode(t, err, raw, proto.CodeModesUnsupported)
	if got := rt.callCount("session.modes"); got != 0 {
		t.Fatalf("bypass modes reached runtime: %d calls", got)
	}

	// 2. A normal send is forwarded with the external enforcement marker and never a writable mode.
	beforeSends := rt.callCount("session.send")
	raw, err = roSend(t, h, sid, "assistant-ro-send")
	if err != nil {
		t.Fatalf("assistant readonly send failed: %v raw=%s", err, raw)
	}
	if got := rt.callCount("session.send"); got != beforeSends+1 {
		t.Fatalf("send count=%d, want %d", got, beforeSends+1)
	}
	req := rt.lastSend()
	if req["enforce_readonly"] != true {
		t.Fatalf("send wire missing enforce_readonly: %#v", req)
	}
	if mode, _ := req["mode"].(string); mode == proto.ModeBypass {
		t.Fatalf("send carried writable mode %q: %#v", mode, req)
	}
	if mode, _ := req["permission_mode"].(string); mode == proto.ModeBypass {
		t.Fatalf("send carried writable permission_mode %q: %#v", mode, req)
	}

	// 3. After the runtime revokes its read-only capability, both send and mode changes fail closed with no new RPC.
	rt.reHello("reviewbot", "reviewbot", roCaps(true, true, true, false, false))
	raw, err = roSend(t, h, sid, "assistant-revoked-send")
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.send"); got != beforeSends+1 {
		t.Fatalf("revoked send reached runtime: total=%d want %d", got, beforeSends+1)
	}
	modesBefore := rt.callCount("session.modes")
	raw, err = h.call("session.modes", map[string]any{
		"session_id": sid, "effort": "high",
	})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.modes"); got != modesBefore {
		t.Fatalf("revoked effort modes reached runtime: total=%d want %d", got, modesBefore)
	}
}

// TestExternalEnforcedReadonlyStartRechecksBindingAfterPull blocks a managed-agy enforced start in the on-demand
// launcher pull. A base agy start completes the same session id as a read-only binding while the pull is parked;
// releasing it must fail the managed start with no session.start RPC and leave the base launcher persisted.
func TestExternalEnforcedReadonlyStartRechecksBindingAfterPull(t *testing.T) {
	restore := ossandbox.SetSupportedForTest(func() bool { return true })
	defer restore()

	h := newVisitorNodeHarness(t, "", nil)
	if _, err := h.call("launchers.catalog", map[string]any{
		"launchers": []map[string]any{{
			"name": "my-agy", "agent": "agy", "rev": "r1",
			"withheld": true, "delivery": "on_demand",
		}},
	}); err != nil {
		t.Fatalf("launchers.catalog: %v", err)
	}
	rt := connectRORuntime(t, h, "agy", "agy", "agy",
		roCaps(true, true, true, true, false),
		map[string]any{"name": "my-agy", "agent": "agy"})

	arrived, releasePull := h.blockLaunchersPull()
	const sid = "ro-replay-pull-1"
	type startResult struct {
		raw json.RawMessage
		err error
	}
	startDone := make(chan startResult, 1)
	go func() {
		raw, err := h.call("session.start", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "my-agy",
			"permission_mode": proto.ModePlan, "enforce_readonly": true,
		})
		startDone <- startResult{raw, err}
	}()
	select {
	case <-arrived:
	case <-time.After(20 * time.Second):
		t.Fatal("managed readonly start did not reach launchers.pull")
	}

	if _, _, err := roStart(t, h, "agy", sid, nil); err != nil {
		t.Fatalf("base agy readonly binding during pull: %v", err)
	}
	state := waitROState(t, h, sid, "enforce_readonly_runtime")
	if state["enforce_readonly_runtime"] != rt.id || state["launcher"] != "agy" {
		t.Fatalf("base binding not persisted as agy: %#v", state)
	}
	startsBefore := rt.callCount("session.start")
	if startsBefore != 1 {
		t.Fatalf("expected only the base agy start RPC, got %d", startsBefore)
	}

	close(releasePull)
	result := <-startDone
	assertROUnsupported(t, result.err, result.raw)
	if got := rt.callCount("session.start"); got != startsBefore {
		t.Fatalf("managed start dispatched after binding replay: starts=%d want %d", got, startsBefore)
	}
	state = roState(t, h, sid)
	if state["launcher"] != "agy" {
		t.Fatalf("managed start overwrote launcher: %#v", state)
	}
}

// TestExternalEnforcedReadonlyPlainForkRechecksBindingAfterPull blocks a fork of a plain managed-agy source in the
// on-demand launcher pull. A base agy enforced start binds the source read-only while parked; the fork must then fail
// closed before any session.fork RPC.
func TestExternalEnforcedReadonlyPlainForkRechecksBindingAfterPull(t *testing.T) {
	restore := ossandbox.SetSupportedForTest(func() bool { return true })
	defer restore()

	const source = "plain-managed-fork-source"
	initial := map[string]json.RawMessage{
		source: json.RawMessage(`{"launcher":"my-agy"}`),
	}
	h := newVisitorNodeHarness(t, "", initial)
	if _, err := h.call("launchers.catalog", map[string]any{
		"launchers": []map[string]any{{
			"name": "my-agy", "agent": "agy", "rev": "r1",
			"withheld": true, "delivery": "on_demand",
		}},
	}); err != nil {
		t.Fatalf("launchers.catalog: %v", err)
	}
	caps := roCaps(true, true, true, true, false)
	caps["fork"] = true
	rt := connectRORuntime(t, h, "agy", "agy", "agy", caps,
		map[string]any{"name": "my-agy", "agent": "agy"})
	rt.notifySession(source, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, source, rt.id)

	arrived, releasePull := h.blockLaunchersPull()
	forkDone := make(chan struct {
		raw json.RawMessage
		err error
	}, 1)
	go func() {
		raw, err := h.call("session.fork", map[string]any{
			"session_id": source, "at_item_id": "item-1",
		})
		forkDone <- struct {
			raw json.RawMessage
			err error
		}{raw, err}
	}()
	select {
	case <-arrived:
	case <-time.After(20 * time.Second):
		t.Fatal("fork did not reach launchers.pull")
	}

	if _, _, err := roStart(t, h, "agy", source, nil); err != nil {
		t.Fatalf("base agy readonly binding during fork pull: %v", err)
	}
	state := waitROState(t, h, source, "enforce_readonly_runtime")
	if state["enforce_readonly_runtime"] != rt.id {
		t.Fatalf("readonly binding was not persisted: %#v", state)
	}
	forksBefore := rt.callCount("session.fork")

	close(releasePull)
	result := <-forkDone
	assertROUnsupported(t, result.err, result.raw)
	if got := rt.callCount("session.fork"); got != forksBefore {
		t.Fatalf("fork RPC dispatched after source binding: forks=%d want %d", got, forksBefore)
	}
}

// TestExternalEnforcedReadonlyModesAutoRetryRechecksBinding blocks the first session.modes(auto) RPC while a
// concurrent enforced start binds the session read-only. When the runtime reports auto unavailable, the node must not
// send the bypassPermissions retry.
func TestExternalEnforcedReadonlyModesAutoRetryRechecksBinding(t *testing.T) {
	restore := ossandbox.SetSupportedForTest(func() bool { return true })
	defer restore()

	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "agy", "agy", "agy",
		roCaps(true, true, true, true, false))

	const sid = "modes-auto-retry-1"
	if raw, err := h.call("session.start", map[string]any{
		"session_id": sid, "cwd": h.cwd, "launcher": "agy",
		"permission_mode": proto.ModeDefault,
	}); err != nil {
		t.Fatalf("plain agy start: %v raw=%s", err, raw)
	}
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	releaseModes := rt.blockModes(errors.New("auto mode is unavailable on this runtime"))
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(releaseModes) }) })
	modesDone := make(chan struct {
		raw json.RawMessage
		err error
	}, 1)
	go func() {
		raw, err := h.call("session.modes", map[string]any{
			"session_id": sid, "permission_mode": "auto",
		})
		modesDone <- struct {
			raw json.RawMessage
			err error
		}{raw, err}
	}()
	waitUntil(t, "first auto modes reached runtime", func() bool {
		return rt.callCount("session.modes") == 1
	})

	if _, _, err := roStart(t, h, "agy", sid, nil); err != nil {
		t.Fatalf("readonly binding during modes call: %v", err)
	}
	state := waitROState(t, h, sid, "enforce_readonly_runtime")
	if state["enforce_readonly_runtime"] != rt.id {
		t.Fatalf("readonly binding was not persisted: %#v", state)
	}

	once.Do(func() { close(releaseModes) })
	result := <-modesDone
	assertROUnsupported(t, result.err, result.raw)
	if got := rt.callCount("session.modes"); got != 1 {
		t.Fatalf("bypass retry reached runtime: modes=%d want 1", got)
	}
}

// TestExternalEnforcedReadonlyAssistantModesAutoRetryKeepsMode covers a user-origin assistant session. The rejected
// auto-to-bypass retry must return the read-only error instead of persisting a writable mode.
func TestExternalEnforcedReadonlyAssistantModesAutoRetryKeepsMode(t *testing.T) {
	restore := ossandbox.SetSupportedForTest(func() bool { return true })
	defer restore()

	const sid = "modes-assistant-auto-retry-1"
	initial := map[string]json.RawMessage{
		sid: json.RawMessage(`{"runtime_assistant":true,"origin":"user","origin_known":true,"launcher":"agy","app_mode":"plan"}`),
	}
	h := newVisitorNodeHarness(t, "", initial)
	rt := connectRORuntime(t, h, "agy", "agy", "agy",
		roCaps(true, true, true, true, false))
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	releaseModes := rt.blockModes(errors.New("auto mode is unavailable on this runtime"))
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(releaseModes) }) })
	modesDone := make(chan struct {
		raw json.RawMessage
		err error
	}, 1)
	go func() {
		raw, err := h.call("session.modes", map[string]any{
			"session_id": sid, "permission_mode": "auto",
		})
		modesDone <- struct {
			raw json.RawMessage
			err error
		}{raw, err}
	}()
	waitUntil(t, "first assistant auto modes reached runtime", func() bool {
		return rt.callCount("session.modes") == 1
	})

	if _, _, err := roStart(t, h, "agy", sid, nil); err != nil {
		t.Fatalf("readonly binding during assistant modes call: %v", err)
	}
	bound := waitROState(t, h, sid, "enforce_readonly_runtime")
	if bound["enforce_readonly_runtime"] != rt.id {
		t.Fatalf("readonly binding was not persisted: %#v", bound)
	}
	beforeMode := roState(t, h, sid)["app_mode"]

	once.Do(func() { close(releaseModes) })
	result := <-modesDone
	assertROUnsupported(t, result.err, result.raw)
	if got := rt.callCount("session.modes"); got != 1 {
		t.Fatalf("bypass retry reached runtime: modes=%d want 1", got)
	}
	if mode, _ := rt.lastMode()["permission_mode"].(string); mode != "auto" {
		t.Fatalf("first modes call mode = %q, want auto", mode)
	}
	afterMode := roState(t, h, sid)["app_mode"]
	if afterMode != beforeMode || afterMode == "auto" || afterMode == "bypassPermissions" {
		t.Fatalf("app_mode changed after rejected modes call: before=%v after=%v", beforeMode, afterMode)
	}
}

// TestExternalEnforcedReadonlyForkDesktopIDClaimRejected verifies a plain non-desktop connection cannot accept a
// fork row carrying a desktop-agy id. The claim check runs before registry acceptance, so neither state nor the
// session list records the id.
func TestExternalEnforcedReadonlyForkDesktopIDClaimRejected(t *testing.T) {
	const source = "plain-reviewbot-fork-desktop"
	const desktopID = "desktop-agy-01234567-89ab-cdef-0123-456789abcdef"
	initial := map[string]json.RawMessage{
		source: json.RawMessage(`{"launcher":"reviewbot"}`),
	}
	h := newVisitorNodeHarness(t, "", initial)
	caps := roCaps(true, true, true, true, false)
	caps["fork"] = true
	rt := connectRORuntime(t, h, "ext-ro-desktop-claim", "reviewbot", "reviewbot", caps)
	rt.notifySession(source, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, source, rt.id)

	rt.setForkReturnID(desktopID)
	raw, err := h.call("session.fork", map[string]any{
		"session_id": source, "at_item_id": "item-1",
	})
	var rpcErr *rpc.Error
	if err == nil || !errors.As(err, &rpcErr) || rpcErr.Code != "runtime_away" {
		t.Fatalf("desktop claim expected runtime_away, got err=%v raw=%s", err, raw)
	}
	assertROSessionAbsent(t, h, desktopID)
	assertNoStatePut(t, h, desktopID)
	if got := rt.callCount("session.fork"); got != 1 {
		t.Fatalf("fork RPC count=%d, want 1", got)
	}

	// The rejected id must not have polluted registry knowledge: a later list still reports only the source.
	listRaw, listErr := h.call("sessions.list", map[string]any{})
	if listErr != nil {
		t.Fatalf("sessions.list: %v", listErr)
	}
	var list struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := json.Unmarshal(listRaw, &list); err != nil {
		t.Fatalf("decode sessions.list: %v", err)
	}
	for _, s := range list.Sessions {
		if s.SessionID == desktopID {
			t.Fatalf("rejected desktop id leaked into sessions.list: %#v", s)
		}
	}
}

// TestExternalEnforcedReadonlyForkOwnWindowAcceptsPushedRow covers a rowless enforced fork whose branch row is
// reported by the runtime before the fork response: the row belongs to this request's own window bucket, so the fork
// is accepted, the binding is persisted and later sends keep the read-only marker.
func TestExternalEnforcedReadonlyForkOwnWindowAcceptsPushedRow(t *testing.T) {
	const sid = "ext-ro-fork-own-window-source"
	const rtID = "ext-ro-fork-own-window"
	initial := map[string]json.RawMessage{
		sid: json.RawMessage(`{"runtime_assistant":true,"origin":"user","origin_known":true,"dispatch_readonly":true,"enforce_readonly_runtime":"` + rtID + `","launcher":"reviewbot"}`),
	}
	h := newVisitorNodeHarness(t, "", initial)
	caps := roCaps(true, true, true, true, false)
	caps["fork"] = true
	rt := connectRORuntime(t, h, rtID, "reviewbot", "reviewbot", caps)
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	forkID := sid + "-fork"
	rt.setForkIDOnly()
	releaseFork := rt.blockFork(nil)
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(releaseFork) }) })

	forkDone := make(chan struct {
		raw json.RawMessage
		err error
	}, 1)
	go func() {
		raw, err := h.call("session.fork", map[string]any{
			"session_id": sid, "at_item_id": "item-1",
		})
		forkDone <- struct {
			raw json.RawMessage
			err error
		}{raw, err}
	}()
	waitUntil(t, "fork reached runtime", func() bool {
		return rt.callCount("session.fork") == 1
	})

	// The branch row arrives before the fork RPC answers; it must be bucketed into this fork's own window.
	rt.notifySession(forkID, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, forkID, rt.id)

	once.Do(func() { close(releaseFork) })
	result := <-forkDone
	if result.err != nil {
		t.Fatalf("rowless fork with own-window row failed: %v raw=%s", result.err, result.raw)
	}
	if got := rt.callCount("session.fork"); got != 1 {
		t.Fatalf("fork RPC count=%d, want 1", got)
	}

	state := waitROState(t, h, forkID, "enforce_readonly_runtime")
	if state["enforce_readonly_runtime"] != rtID || state["dispatch_readonly"] != true {
		t.Fatalf("fork binding not persisted: %#v", state)
	}
	if state["runtime_assistant"] != true {
		t.Fatalf("fork state lost assistant flag: %#v", state)
	}

	raw, err := roSend(t, h, forkID, "own-window-fork-send")
	if err != nil {
		t.Fatalf("readonly fork send failed: %v raw=%s", err, raw)
	}
	req := rt.lastSend()
	if req["enforce_readonly"] != true {
		t.Fatalf("fork send missing enforce_readonly: %#v", req)
	}
	if mode, _ := req["mode"].(string); mode == proto.ModeBypass {
		t.Fatalf("fork send carried writable mode: %#v", req)
	}
}

// setupTaintedForkOrphan builds a readonly-bound assistant source and an orphan id promoted into permanent taint by
// another failed readonly start that saw the orphan row inside its window.
func setupTaintedForkOrphan(t *testing.T, rtID string) (h *visitorNodeHarness, rt *roRuntime, source, orphan string) {
	t.Helper()
	source = "ext-ro-fork-orphan-source"
	orphan = "ext-ro-fork-orphan-id"
	initial := map[string]json.RawMessage{
		source: json.RawMessage(`{"runtime_assistant":true,"origin":"user","origin_known":true,"dispatch_readonly":true,"enforce_readonly_runtime":"` + rtID + `","launcher":"reviewbot"}`),
	}
	h = newVisitorNodeHarness(t, "", initial)
	caps := roCaps(true, true, true, true, false)
	caps["fork"] = true
	rt = connectRORuntime(t, h, rtID, "reviewbot", "reviewbot", caps)
	rt.notifySession(source, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, source, rt.id)

	releaseStart := rt.blockStart(errors.New("fake readonly start failure"))
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(releaseStart) }) })
	startErr := make(chan error, 1)
	go func() {
		_, _, err := roStart(t, h, "reviewbot", "ext-ro-fork-taint-start", nil)
		startErr <- err
	}()
	waitUntil(t, "tainting start reached runtime", func() bool {
		return rt.callCount("session.start") == 1
	})
	rt.notifySession(orphan, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, orphan, rt.id)
	once.Do(func() { close(releaseStart) })
	if err := <-startErr; err == nil {
		t.Fatal("tainting start unexpectedly succeeded")
	}

	raw, err := roSend(t, h, orphan, "orphan-before-fork")
	assertROUnsupported(t, err, raw)
	raw, err = roModes(t, h, orphan)
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.send"); got != 0 {
		t.Fatalf("tainted orphan received %d sends before fork", got)
	}
	if got := rt.callCount("session.modes"); got != 0 {
		t.Fatalf("tainted orphan received %d modes before fork", got)
	}
	assertNoStatePut(t, h, orphan)
	return
}

// TestExternalEnforcedReadonlyForkRejectsPermanentlyTaintedID verifies that neither a rowless nor a full-row enforced
// fork can accept an id already promoted into permanent taint by a failed request, and that the rejected acceptance
// never clears the isolation: later sends and mode changes stay blocked with no runtime RPC.
func TestExternalEnforcedReadonlyForkRejectsPermanentlyTaintedID(t *testing.T) {
	for _, rowless := range []bool{true, false} {
		name := "full_row"
		if rowless {
			name = "rowless"
		}
		t.Run(name, func(t *testing.T) {
			rtID := "ext-ro-fork-taint-" + name
			h, rt, source, orphan := setupTaintedForkOrphan(t, rtID)
			sendsBefore := rt.callCount("session.send")
			modesBefore := rt.callCount("session.modes")
			forksBefore := rt.callCount("session.fork")

			rt.setForkReturnID(orphan)
			if rowless {
				rt.setForkIDOnly()
			}
			raw, err := h.call("session.fork", map[string]any{
				"session_id": source, "at_item_id": "item-1",
			})
			if err == nil {
				t.Fatalf("tainted orphan fork (%s) accepted: %s", name, raw)
			}
			var rpcErr *rpc.Error
			if !errors.As(err, &rpcErr) || (rpcErr.Code != "runtime_away" && rpcErr.Code != "readonly_unsupported") {
				t.Fatalf("tainted orphan fork (%s) unexpected error: %v raw=%s", name, err, raw)
			}
			if got := rt.callCount("session.fork"); got != forksBefore+1 {
				t.Fatalf("fork RPC count=%d, want %d", got, forksBefore+1)
			}
			assertNoStatePut(t, h, orphan)

			raw, err = roSend(t, h, orphan, "orphan-after-fork-send")
			assertROUnsupported(t, err, raw)
			raw, err = roModes(t, h, orphan)
			assertROUnsupported(t, err, raw)
			if got := rt.callCount("session.send"); got != sendsBefore {
				t.Fatalf("orphan received %d sends after rejected fork, want %d", got, sendsBefore)
			}
			if got := rt.callCount("session.modes"); got != modesBefore {
				t.Fatalf("orphan received %d modes after rejected fork, want %d", got, modesBefore)
			}
			if raw := h.state(orphan); len(raw) != 0 {
				t.Fatalf("rejected fork persisted orphan state: %s", raw)
			}
		})
	}
}

// roShortTmp keeps the fake runtime unix socket path under the 108-byte sun_path limit for long test names.
func roShortTmp(t *testing.T) {
	t.Helper()
	base, err := os.MkdirTemp("", "ropt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	t.Setenv("TMPDIR", base)
}

func TestExternalEnforcedReadonlyExistingAssistantRefusesEnforceReadonly(t *testing.T) {
	roShortTmp(t)
	caps := roCaps(true, true, true, true, false)
	caps["assistant"] = true

	// An existing user-origin assistant conversation without a read-only binding must not be upgraded by an
	// enforce_readonly request carrying a writable permission mode.
	const sid = "ro-existing-assistant"
	initial := map[string]json.RawMessage{
		sid: json.RawMessage(`{"runtime_assistant":true,"origin":"user","origin_known":true,"launcher":"reviewbot"}`),
	}
	h := newVisitorNodeHarness(t, "", initial)
	rt := connectRORuntime(t, h, "ext-ro-existing-asst", "reviewbot", "reviewbot", caps)
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	beforeState := string(h.state(sid))
	beforePuts := len(h.statePutsSnapshot())
	beforeSends := rt.callCount("session.send")
	raw, err := h.call("assistant.send", map[string]any{
		"session_id": sid, "cwd": h.cwd, "launcher": "reviewbot", "text": "hello",
		"origin": "user", "origin_known": true,
		"enforce_readonly": true, "permission_mode": proto.ModeBypass,
	})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.send"); got != beforeSends {
		t.Fatalf("refused assistant send reached runtime: sends=%d want %d", got, beforeSends)
	}
	if after := string(h.state(sid)); after != beforeState {
		t.Fatalf("refused send modified persisted state:\nbefore=%s\nafter=%s", beforeState, after)
	}
	if got := len(h.statePutsSnapshot()); got != beforePuts {
		t.Fatalf("refused send emitted %d state puts, want 0", got-beforePuts)
	}

	// An already bound read-only assistant conversation keeps its binding and the send is normalized to default.
	const boundID = "ro-bound-assistant"
	boundInitial := map[string]json.RawMessage{
		boundID: json.RawMessage(`{"runtime_assistant":true,"origin":"user","origin_known":true,"launcher":"reviewbot","dispatch_readonly":true,"enforce_readonly_runtime":"ext-ro-bound-asst"}`),
	}
	h2 := newVisitorNodeHarness(t, "", boundInitial)
	rt2 := connectRORuntime(t, h2, "ext-ro-bound-asst", "reviewbot", "reviewbot", caps,
		map[string]any{"name": "other-launcher", "agent": "reviewbot"})
	rt2.notifySession(boundID, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h2, boundID, rt2.id)

	raw, err = h2.call("assistant.send", map[string]any{
		"session_id": boundID, "cwd": h2.cwd, "launcher": "reviewbot", "text": "hello",
		"origin": "user", "origin_known": true,
		"enforce_readonly": true, "permission_mode": proto.ModeBypass,
	})
	if err != nil {
		t.Fatalf("bound readonly assistant send failed: %v raw=%s", err, raw)
	}
	if got := rt2.callCount("session.send"); got != 1 {
		t.Fatalf("bound assistant sends=%d, want 1", got)
	}
	req := rt2.lastSend()
	if req["enforce_readonly"] != true {
		t.Fatalf("bound assistant send missing enforce_readonly: %#v", req)
	}
	if mode, _ := req["mode"].(string); mode != proto.ModeDefault {
		t.Fatalf("bound assistant send mode=%q, want %q: %#v", mode, proto.ModeDefault, req)
	}

	// A later send carrying a different launcher must not overwrite the sticky launcher of an
	// existing read-only binding. The distinct cwd marks this send's state.put so the assertion
	// runs only after its persisted state arrives.
	otherCwd := filepath.Join(h2.cwd, "other-launcher-cwd")
	raw, err = h2.call("assistant.send", map[string]any{
		"session_id": boundID, "cwd": otherCwd, "launcher": "other-launcher", "text": "again",
		"origin": "user", "origin_known": true,
		"enforce_readonly": true, "permission_mode": proto.ModeBypass,
	})
	if err != nil {
		t.Fatalf("bound assistant send with another launcher failed: %v raw=%s", err, raw)
	}
	if got := rt2.callCount("session.send"); got != 2 {
		t.Fatalf("second bound assistant sends=%d, want 2", got)
	}
	if req = rt2.lastSend(); req["enforce_readonly"] != true {
		t.Fatalf("second bound assistant send missing enforce_readonly: %#v", req)
	}
	waitUntil(t, "second bound send state persisted", func() bool {
		return roState(t, h2, boundID)["cwd"] == otherCwd
	})
	if shown := roState(t, h2, boundID)["launcher"]; shown != "reviewbot" {
		t.Fatalf("sticky readonly launcher overwritten by later send: launcher=%v want reviewbot", shown)
	}
}

func TestExternalEnforcedReadonlyNewAssistantAtomicAcceptBinding(t *testing.T) {
	roShortTmp(t)
	caps := roCaps(true, true, true, true, false)
	caps["assistant"] = true
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-new-asst", "reviewbot", "reviewbot", caps)

	const sid = "ro-new-assistant"
	rt.setStartReturnID(sid)
	releaseSend := rt.blockSend()
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(releaseSend) }) })

	recorder := recordROStatePuts(h, sid)

	// Open the session-list publish gate before the start so the ownership push is actually delivered.
	if _, err := h.call("sessions.list", map[string]any{}); err != nil {
		t.Fatalf("prime sessions.list: %v", err)
	}
	owner := recordROOwnerPublished(h, sid, rt.id)

	type sendResult struct {
		raw json.RawMessage
		err error
	}
	sendDone := make(chan sendResult, 1)
	go func() {
		raw, err := h.call("assistant.send", map[string]any{
			"cwd": h.cwd, "launcher": "reviewbot", "text": "hello",
			"origin": "user", "origin_known": true,
			"enforce_readonly": true, "permission_mode": proto.ModeBypass,
		})
		sendDone <- sendResult{raw, err}
	}()

	// Ownership must not become visible to the manager before the accepted binding is persisted. The first
	// sessions push carrying this id is the deterministic ordering point; a later state put must not mask the window.
	ownerState := decodeROStateMap(t, owner.wait(t))
	assertROBindingFields(t, "state at owner publish for "+sid, ownerState, rt.id)
	waitROSessionOwnedBy(t, h, sid, rt.id)
	firstPut := recorder.waitFirst(t)
	assertROBindingFields(t, "first state.put for "+sid, decodeROStateMap(t, firstPut), rt.id)
	assertROBindingFields(t, "state visible right after ownership", roState(t, h, sid), rt.id)

	modesDone := make(chan sendResult, 1)
	go func() {
		raw, err := h.call("session.modes", map[string]any{
			"session_id": sid, "permission_mode": proto.ModeBypass,
		})
		modesDone <- sendResult{raw, err}
	}()
	denied := roInteraction(t, rt, sid, proto.IxPermission, "Write",
		map[string]any{"file_path": filepath.Join(h.cwd, "written.txt"), "content": "x"}, nil)
	assertRODenied(t, denied)

	modesResult := <-modesDone
	assertROCode(t, modesResult.err, modesResult.raw, proto.CodeModesUnsupported)
	if got := rt.callCount("session.modes"); got != 0 {
		t.Fatalf("modes RPC reached runtime during atomic accept window: %d", got)
	}

	// Only now release the first message and prove it was dispatched under the binding.
	waitUntil(t, "first assistant send reached runtime", func() bool {
		return rt.callCount("session.send") == 1
	})
	once.Do(func() { close(releaseSend) })
	result := <-sendDone
	if result.err != nil {
		t.Fatalf("assistant send after atomic accept failed: %v raw=%s", result.err, result.raw)
	}
	req := rt.lastSend()
	if req["enforce_readonly"] != true || req["mode"] != proto.ModeDefault {
		t.Fatalf("first assistant send payload wrong: %#v", req)
	}
}

func TestExternalEnforcedReadonlyPlainStartErrorKeepsWindowTaint(t *testing.T) {
	roShortTmp(t)
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-concurrent-err", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))

	const sidA = "ro-window-a"
	const sidX = "plain-window-x"

	releaseA := rt.blockStartFor(sidA, errors.New("fake readonly start failure"))
	var onceA sync.Once
	t.Cleanup(func() { onceA.Do(func() { close(releaseA) }) })

	type startResult struct {
		raw json.RawMessage
		err error
	}
	startA := make(chan startResult, 1)
	go func() {
		raw, err := h.call("session.start", map[string]any{
			"session_id": sidA, "cwd": h.cwd, "launcher": "reviewbot",
			"permission_mode": proto.ModePlan, "enforce_readonly": true,
		})
		startA <- startResult{raw, err}
	}()
	waitUntil(t, "readonly A reached runtime", func() bool {
		return rt.callCount("session.start") == 1
	})

	releaseB := rt.blockStartFor(sidX, nil)
	rt.blockStartErrorBodyFor(sidX, "boom")
	var onceB sync.Once
	t.Cleanup(func() { onceB.Do(func() { close(releaseB) }) })
	startB := make(chan startResult, 1)
	go func() {
		raw, err := h.call("session.start", map[string]any{
			"session_id": sidX, "cwd": h.cwd, "launcher": "reviewbot",
			"permission_mode": proto.ModeDefault,
		})
		startB <- startResult{raw, err}
	}()
	waitUntil(t, "plain B reached runtime", func() bool {
		return rt.callCount("session.start") == 2
	})

	// The runtime reports B's predicted id while both starts are inside A's read-only window.
	rt.notifySession(sidX, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sidX, rt.id)

	onceA.Do(func() { close(releaseA) })
	if result := <-startA; result.err == nil {
		t.Fatalf("readonly A unexpectedly succeeded: %s", result.raw)
	}

	onceB.Do(func() { close(releaseB) })
	resultB := <-startB
	if resultB.err == nil {
		t.Fatalf("plain B with start_error body unexpectedly succeeded: %s", resultB.raw)
	}

	sendsBefore := rt.callCount("session.send")
	modesBefore := rt.callCount("session.modes")
	raw, err := roSend(t, h, sidX, "tainted-x-send")
	assertROUnsupported(t, err, raw)
	raw, err = roModes(t, h, sidX, proto.ModeBypass)
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.send"); got != sendsBefore {
		t.Fatalf("tainted X issued %d sends, want 0 new", got-sendsBefore)
	}
	if got := rt.callCount("session.modes"); got != modesBefore {
		t.Fatalf("tainted X issued %d modes calls, want 0 new", got-modesBefore)
	}
}

func TestExternalEnforcedReadonlyStartErrorRefusedAndTainted(t *testing.T) {
	roShortTmp(t)

	t.Run("new_assistant", func(t *testing.T) {
		caps := roCaps(true, true, true, true, false)
		caps["assistant"] = true
		h := newVisitorNodeHarness(t, "", nil)
		rt := connectRORuntime(t, h, "ext-ro-asst-start-err", "reviewbot", "reviewbot", caps)

		const sid = "ro-assistant-start-error"
		rt.setStartReturnID(sid)
		rt.setStartErrorBodyAll("failed")

		raw, err := h.call("assistant.send", map[string]any{
			"cwd": h.cwd, "launcher": "reviewbot", "text": "hello",
			"origin": "user", "origin_known": true,
			"enforce_readonly": true, "permission_mode": proto.ModeBypass,
		})
		if err == nil {
			t.Fatalf("assistant start with start_error body unexpectedly succeeded: %s", raw)
		}
		if got := rt.callCount("session.send"); got != 0 {
			t.Fatalf("failed assistant start reached send: %d", got)
		}
		assertNoStatePut(t, h, sid)

		rt.notifySession(sid, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, sid, rt.id)
		raw, err = roSend(t, h, sid, "tainted-asst-send")
		assertROUnsupported(t, err, raw)
		raw, err = roModes(t, h, sid, proto.ModeBypass)
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.send"); got != 0 {
			t.Fatalf("tainted assistant issued %d sends", got)
		}
		if got := rt.callCount("session.modes"); got != 0 {
			t.Fatalf("tainted assistant issued %d modes calls", got)
		}
	})

	t.Run("fork_full_row", func(t *testing.T) {
		const rtID = "ext-ro-fork-start-err"
		const source = "ro-fork-start-error-source"
		const forkID = "ro-fork-start-error-id"
		initial := map[string]json.RawMessage{
			source: json.RawMessage(`{"runtime_assistant":true,"origin":"user","origin_known":true,"dispatch_readonly":true,"enforce_readonly_runtime":"` + rtID + `","launcher":"reviewbot"}`),
		}
		h := newVisitorNodeHarness(t, "", initial)
		caps := roCaps(true, true, true, true, false)
		caps["fork"] = true
		rt := connectRORuntime(t, h, rtID, "reviewbot", "reviewbot", caps)
		rt.notifySession(source, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, source, rt.id)

		rt.setForkReturnID(forkID)
		rt.setForkErrBody("failed")
		raw, err := h.call("session.fork", map[string]any{
			"session_id": source, "at_item_id": "item-1",
		})
		if err == nil {
			t.Fatalf("fork with start_error body unexpectedly succeeded: %s", raw)
		}
		if got := rt.callCount("session.fork"); got != 1 {
			t.Fatalf("fork RPC count=%d, want 1", got)
		}
		assertNoStatePut(t, h, forkID)

		rt.notifySession(forkID, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, forkID, rt.id)
		raw, err = roSend(t, h, forkID, "tainted-fork-send")
		assertROUnsupported(t, err, raw)
		raw, err = roModes(t, h, forkID, proto.ModeBypass)
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.send"); got != 0 {
			t.Fatalf("tainted fork issued %d sends", got)
		}
		if got := rt.callCount("session.modes"); got != 0 {
			t.Fatalf("tainted fork issued %d modes calls", got)
		}
	})
}

func roCompactionState(t *testing.T, h *visitorNodeHarness, id string) string {
	t.Helper()
	raw, err := h.call("sessions.list", map[string]any{})
	if err != nil {
		t.Fatalf("sessions.list: %v", err)
	}
	var list struct {
		Sessions []struct {
			SessionID  string `json:"session_id"`
			Compaction *struct {
				State string `json:"state"`
			} `json:"compaction"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("decode sessions.list: %v\n%s", err, raw)
	}
	for _, s := range list.Sessions {
		if s.SessionID == id && s.Compaction != nil {
			return s.Compaction.State
		}
	}
	return ""
}

func TestExternalEnforcedReadonlyAssistantCompactGate(t *testing.T) {
	roShortTmp(t)
	const rtID = "ext-ro-compact"
	const sid = "ro-compact-assistant"
	initial := map[string]json.RawMessage{
		sid: json.RawMessage(`{"runtime_assistant":true,"origin":"user","origin_known":true,"dispatch_readonly":true,"enforce_readonly_runtime":"` + rtID + `","launcher":"reviewbot"}`),
	}
	h := newVisitorNodeHarness(t, "", initial)
	caps := roCaps(true, true, true, true, false)
	caps["assistant"] = true
	rt := connectRORuntime(t, h, rtID, "reviewbot", "reviewbot", caps)
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	raw, err := h.call("assistant.compact", map[string]any{"session_id": sid})
	if err != nil {
		t.Fatalf("readonly assistant compact failed: %v raw=%s", err, raw)
	}
	waitUntil(t, "compact send reached runtime", func() bool {
		return rt.callCount("session.send") == 1
	})
	req := rt.lastSend()
	if req["enforce_readonly"] != true {
		t.Fatalf("compact send missing enforce_readonly: %#v", req)
	}
	if mode, _ := req["mode"].(string); mode != proto.ModeDefault {
		t.Fatalf("compact send mode=%q, want %q: %#v", mode, proto.ModeDefault, req)
	}

	if err := rt.peer.Notify("session.compaction.settled", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("settled notify: %v", err)
	}
	waitUntil(t, "first compaction settled", func() bool {
		return roCompactionState(t, h, sid) == proto.CompactionDone
	})

	// Removing the runtime capability must not launder the persisted binding: the compact gate fails before the
	// runtime RPC and leaves no running compaction behind.
	revoked := map[string]any{
		"start": caps["start"], "send": caps["send"], "modes": caps["modes"], "assistant": true,
	}
	rt.reHello("reviewbot", "reviewbot", revoked)
	sendsBefore := rt.callCount("session.send")
	raw, err = h.call("assistant.compact", map[string]any{"session_id": sid})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.send"); got != sendsBefore {
		t.Fatalf("revoked compact issued %d sends, want 0 new", got-sendsBefore)
	}
	if state := roCompactionState(t, h, sid); state == proto.CompactionRunning {
		t.Fatalf("rejected compact left a running compaction: %q", state)
	}

	// Restoring the capability allows a fresh compaction instead of a stuck "compacting" refusal.
	rt.reHello("reviewbot", "reviewbot", caps)
	raw, err = h.call("assistant.compact", map[string]any{"session_id": sid})
	if err != nil {
		t.Fatalf("compact after restoring caps failed: %v raw=%s", err, raw)
	}
	waitUntil(t, "second compact send reached runtime", func() bool {
		return rt.callCount("session.send") == 2
	})
	if err := rt.peer.Notify("session.compaction.settled", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("second settled notify: %v", err)
	}
	waitUntil(t, "second compaction settled", func() bool {
		return roCompactionState(t, h, sid) == proto.CompactionDone
	})
}

func TestExternalEnforcedReadonlyQueueSendNowAndEditGate(t *testing.T) {
	roShortTmp(t)
	const rtID = "ext-ro-queue"
	caps := roCaps(true, true, true, true, false)
	caps["queue_send_now"] = true
	caps["queue_edit"] = true
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, rtID, "reviewbot", "reviewbot", caps)

	const sid = "ro-queue-bound"
	startAndOwnRO(t, h, rt, sid, "reviewbot")

	// Build the permanently tainted leaked row while the runtime still advertises enforcement support.
	const leaked = "ro-queue-tainted"
	release := rt.blockStartFor("ro-queue-failed-start", errors.New("fake readonly start failure"))
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	startErr := make(chan error, 1)
	go func() {
		_, _, err := roStart(t, h, "reviewbot", "ro-queue-failed-start", nil)
		startErr <- err
	}()
	waitUntil(t, "tainting start reached runtime", func() bool {
		return rt.callCount("session.start") == 2
	})
	rt.notifySession(leaked, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, leaked, rt.id)
	once.Do(func() { close(release) })
	if err := <-startErr; err == nil {
		t.Fatal("tainting start unexpectedly succeeded")
	}

	revoked := map[string]any{
		"start": caps["start"], "send": caps["send"], "modes": caps["modes"],
		"queue_send_now": true, "queue_edit": true,
	}
	rt.reHello("reviewbot", "reviewbot", revoked)

	raw, err := h.call("session.queue.send_now", map[string]any{"session_id": sid})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.queue.send_now"); got != 0 {
		t.Fatalf("revoked queue.send_now reached runtime %d times", got)
	}
	raw, err = h.call("session.queue.edit", map[string]any{"session_id": sid})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.queue.edit"); got != 0 {
		t.Fatalf("revoked queue.edit reached runtime %d times", got)
	}

	// A row leaked into the failed read-only start window stays isolated after the capability downgrade.
	raw, err = h.call("session.queue.send_now", map[string]any{"session_id": leaked})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.queue.send_now"); got != 0 {
		t.Fatalf("tainted queue.send_now reached runtime %d times", got)
	}
	raw, err = h.call("session.queue.edit", map[string]any{"session_id": leaked})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.queue.edit"); got != 0 {
		t.Fatalf("tainted queue.edit reached runtime %d times", got)
	}
}

func TestExternalEnforcedReadonlyAssistantMixedFamilyAliasRejected(t *testing.T) {
	roShortTmp(t)
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-mixed-family", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))
	caps := map[string]any{
		"start": true, "send": true, "modes": true,
		"enforce_readonly": true, "readonly": true, "assistant": true,
	}
	rt.helloRaw(map[string]any{
		"agent":    "reviewbot",
		"launcher": "claude-main",
		"launchers": []any{
			map[string]any{"name": "claude-main", "agent": "claude"},
			map[string]any{"name": "ext-alias", "agent": "reviewbot"},
		},
		"caps": caps,
	})

	raw, err := h.call("assistant.send", map[string]any{
		"cwd": h.cwd, "launcher": "ext-alias", "text": "hello",
		"origin": "user", "origin_known": true,
		"enforce_readonly": true, "permission_mode": proto.ModeBypass,
	})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.start"); got != 0 {
		t.Fatalf("mixed-family alias reached session.start %d times", got)
	}
}

func TestExternalEnforcedReadonlyModesSuccessAfterBindDoesNotOverwrite(t *testing.T) {
	roShortTmp(t)
	restore := ossandbox.SetSupportedForTest(func() bool { return true })
	defer restore()

	t.Run("ordinary_session", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		rt := connectRORuntime(t, h, "agy", "agy", "agy",
			roCaps(true, true, true, true, false))

		const sid = "modes-bind-ordinary-1"
		if raw, err := h.call("session.start", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "agy",
			"permission_mode": proto.ModeDefault,
		}); err != nil {
			t.Fatalf("plain agy start: %v raw=%s", err, raw)
		}
		rt.notifySession(sid, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, sid, rt.id)

		releaseModes := rt.blockModes(nil)
		rt.setModesPermMode(proto.ModeBypass)
		var once sync.Once
		t.Cleanup(func() { once.Do(func() { close(releaseModes) }) })
		modesDone := make(chan struct {
			raw json.RawMessage
			err error
		}, 1)
		go func() {
			raw, err := h.call("session.modes", map[string]any{
				"session_id": sid, "permission_mode": proto.ModeBypass,
			})
			modesDone <- struct {
				raw json.RawMessage
				err error
			}{raw, err}
		}()
		waitUntil(t, "ordinary modes reached runtime", func() bool {
			return rt.callCount("session.modes") == 1
		})

		if _, _, err := roStart(t, h, "agy", sid, nil); err != nil {
			t.Fatalf("readonly binding during modes call: %v", err)
		}
		waitROState(t, h, sid, "enforce_readonly_runtime")
		before := roState(t, h, sid)["app_mode"]

		once.Do(func() { close(releaseModes) })
		result := <-modesDone
		assertROUnsupported(t, result.err, result.raw)
		if got := rt.callCount("session.modes"); got != 1 {
			t.Fatalf("modes retried after late gate: %d", got)
		}
		after := roState(t, h, sid)["app_mode"]
		if after != before || after == proto.ModeBypass {
			t.Fatalf("app_mode overwritten after bound modes ack: before=%v after=%v", before, after)
		}
	})

	t.Run("assistant_session", func(t *testing.T) {
		const sid = "modes-bind-assistant-1"
		initial := map[string]json.RawMessage{
			sid: json.RawMessage(`{"runtime_assistant":true,"origin":"user","origin_known":true,"launcher":"agy","app_mode":"plan"}`),
		}
		h := newVisitorNodeHarness(t, "", initial)
		rt := connectRORuntime(t, h, "agy", "agy", "agy",
			roCaps(true, true, true, true, false))
		rt.notifySession(sid, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, sid, rt.id)

		releaseModes := rt.blockModes(nil)
		rt.setModesPermMode(proto.ModeBypass)
		var once sync.Once
		t.Cleanup(func() { once.Do(func() { close(releaseModes) }) })
		modesDone := make(chan struct {
			raw json.RawMessage
			err error
		}, 1)
		go func() {
			raw, err := h.call("session.modes", map[string]any{
				"session_id": sid, "permission_mode": proto.ModeBypass,
			})
			modesDone <- struct {
				raw json.RawMessage
				err error
			}{raw, err}
		}()
		waitUntil(t, "assistant modes reached runtime", func() bool {
			return rt.callCount("session.modes") == 1
		})

		if _, _, err := roStart(t, h, "agy", sid, nil); err != nil {
			t.Fatalf("readonly binding during assistant modes call: %v", err)
		}
		bound := waitROState(t, h, sid, "enforce_readonly_runtime")
		if bound["enforce_readonly_runtime"] != rt.id {
			t.Fatalf("readonly binding not persisted: %#v", bound)
		}
		before := roState(t, h, sid)["app_mode"]

		once.Do(func() { close(releaseModes) })
		result := <-modesDone
		assertROCode(t, result.err, result.raw, proto.CodeModesUnsupported)
		if got := rt.callCount("session.modes"); got != 1 {
			t.Fatalf("assistant modes retried after late guard: %d", got)
		}
		after := roState(t, h, sid)["app_mode"]
		if after != before || after == proto.ModeBypass || after == "auto" {
			t.Fatalf("assistant app_mode overwritten after bound modes ack: before=%v after=%v", before, after)
		}
		if shown := roListRow(t, h, sid).PermissionMode; shown == proto.ModeBypass {
			t.Fatalf("in-memory assistant mode projected bypass after refusal: %q", shown)
		}
	})
}

func TestExternalEnforcedReadonlyAgyAssistantSendRetryNoInFlightLeak(t *testing.T) {
	roShortTmp(t)
	restore := ossandbox.SetSupportedForTest(func() bool { return true })
	defer restore()

	const sid = "agy-11111111-2222-4333-8444-555555555555"
	initial := map[string]json.RawMessage{
		sid: json.RawMessage(`{"runtime_assistant":true,"origin":"user","origin_known":true,"launcher":"agy"}`),
	}
	h := newVisitorNodeHarness(t, "", initial)
	caps := roCaps(true, true, true, true, false)
	caps["assistant"] = true
	rt := connectRORuntime(t, h, "agy", "agy", "agy", caps)
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	releaseSend := rt.blockSend()
	rt.setSendErr(errors.New("auto mode is unavailable on this runtime"))
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(releaseSend) }) })

	type sendResult struct {
		raw json.RawMessage
		err error
	}
	done := make(chan sendResult, 1)
	go func() {
		raw, err := h.call("assistant.send", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "agy", "text": "hello",
			"origin": "user", "origin_known": true, "permission_mode": "auto",
		})
		done <- sendResult{raw, err}
	}()
	waitUntil(t, "first auto send reached runtime", func() bool {
		return rt.callCount("session.send") == 1
	})
	if sent, _ := rt.lastSend()["mode"].(string); sent != "auto" {
		t.Fatalf("first send mode=%q, want auto: %#v", sent, rt.lastSend())
	}
	rt.notifySession(sid, proto.StatusWorking, nil)

	if _, _, err := roStart(t, h, "agy", sid, nil); err != nil {
		t.Fatalf("readonly binding during auto send: %v", err)
	}
	waitROState(t, h, sid, "enforce_readonly_runtime")

	once.Do(func() { close(releaseSend) })
	result := <-done
	assertROUnsupported(t, result.err, result.raw)
	if got := rt.callCount("session.send"); got != 1 {
		t.Fatalf("bypass retry reached runtime: sends=%d want 1", got)
	}

	// The rejected auto turn ends with the runtime; the node must not leave the row stuck working after the
	// in-flight slot is released.
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitUntil(t, "session settled after rejected auto send", func() bool {
		return roListRow(t, h, sid).Status != proto.StatusWorking
	})
	if mode, _ := roState(t, h, sid)["app_mode"].(string); mode == proto.ModeBypass {
		t.Fatalf("bypass mode persisted after rejected auto send: %#v", roState(t, h, sid))
	}

	// The rejected turn must have released the runtime's in-flight slot: retire is the black-box RPC that fails with
	// conversation_busy while agyTurnActive reports a leaked begin/finish pair.
	retireRaw, retireErr := h.call("assistant.segment.retire", map[string]any{"session_id": sid})
	if retireErr != nil {
		var rpcErr *rpc.Error
		code := ""
		if errors.As(retireErr, &rpcErr) {
			code = rpcErr.Code
		}
		t.Fatalf("assistant.segment.retire after rejected auto send: code=%q err=%v raw=%s", code, retireErr, retireRaw)
	}
}

func TestExternalEnforcedReadonlyRewindGate(t *testing.T) {
	roShortTmp(t)

	rewindCaps := func(enforce bool) map[string]any {
		caps := roCaps(true, true, true, enforce, false)
		caps["rewind"] = true
		return caps
	}
	rowCaps := map[string]any{
		"capabilities": map[string]any{"rewind": true, "rewind_code": true},
	}
	waitRowRewind := func(t *testing.T, h *visitorNodeHarness, id string) {
		t.Helper()
		waitUntil(t, "row "+id+" rewind capability", func() bool {
			row := roListRow(t, h, id)
			return row.Capabilities != nil && row.Capabilities.Rewind != nil && *row.Capabilities.Rewind
		})
	}

	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-rewind", "reviewbot", "reviewbot", rewindCaps(true))
	const sid = "ro-rewind-1"
	startAndOwnRO(t, h, rt, sid, "reviewbot")
	rt.notifySession(sid, proto.StatusIdle, rowCaps)
	waitRowRewind(t, h, sid)

	// Code restore is refused while read-only before any rewind RPC.
	raw, err := h.call("session.rewind", map[string]any{
		"session_id": sid, "target_item_id": "item-1", "restore": "code_and_conversation",
	})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.rewind"); got != 0 {
		t.Fatalf("code restore reached runtime %d times", got)
	}

	// Conversation-only restore is allowed and annotated, with no mode key injected.
	raw, err = h.call("session.rewind", map[string]any{
		"session_id": sid, "target_item_id": "item-1", "restore": "conversation",
	})
	if err != nil {
		t.Fatalf("conversation rewind: %v raw=%s", err, raw)
	}
	req := rt.lastRewind()
	if req["enforce_readonly"] != true {
		t.Fatalf("rewind payload missing enforce_readonly: %#v", req)
	}
	if _, ok := req["mode"]; ok {
		t.Fatalf("rewind payload must not carry mode: %#v", req)
	}
	if got := rt.callCount("session.rewind"); got != 1 {
		t.Fatalf("rewind RPC count=%d want 1", got)
	}

	// Withdraw the read-only capability while the sticky binding remains: the late/entry gate refuses.
	rt.reHello("reviewbot", "reviewbot", rewindCaps(false))
	rt.notifySession(sid, proto.StatusIdle, rowCaps)
	waitROSessionOwnedBy(t, h, sid, rt.id)
	waitRowRewind(t, h, sid)
	raw, err = h.call("session.rewind", map[string]any{
		"session_id": sid, "target_item_id": "item-1", "restore": "conversation",
	})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.rewind"); got != 1 {
		t.Fatalf("downgraded rewind reached runtime: count=%d want 1", got)
	}

	// A read-only bound runtime assistant session is refused the same way after the capability withdrawal.
	const asid = "ro-rewind-assistant-1"
	initial := map[string]json.RawMessage{
		asid: json.RawMessage(`{"runtime_assistant":true,"origin":"user","origin_known":true,"launcher":"reviewbot","dispatch_readonly":true,"enforce_readonly_runtime":"ext-ro-rewind-asst"}`),
	}
	h2 := newVisitorNodeHarness(t, "", initial)
	caps2 := rewindCaps(true)
	caps2["assistant"] = true
	rt2 := connectRORuntime(t, h2, "ext-ro-rewind-asst", "reviewbot", "reviewbot", caps2)
	rt2.notifySession(asid, proto.StatusIdle, rowCaps)
	waitROSessionOwnedBy(t, h2, asid, rt2.id)
	rt2.reHello("reviewbot", "reviewbot", func() map[string]any {
		caps := rewindCaps(false)
		caps["assistant"] = true
		return caps
	}())
	rt2.notifySession(asid, proto.StatusIdle, rowCaps)
	waitROSessionOwnedBy(t, h2, asid, rt2.id)
	waitRowRewind(t, h2, asid)
	raw, err = h2.call("session.rewind", map[string]any{
		"session_id": asid, "target_item_id": "item-1", "restore": "conversation",
	})
	assertROUnsupported(t, err, raw)
	if got := rt2.callCount("session.rewind"); got != 0 {
		t.Fatalf("assistant downgraded rewind reached runtime %d times", got)
	}
}

// wrapHubInteraction intercepts hub interaction.create cards forwarded by the node. When hold is non-nil the handler
// waits for it before answering, so a test can bind read-only while the approval is still in flight.
func wrapHubInteraction(t *testing.T, h *visitorNodeHarness, hold <-chan struct{},
	answer func(proto.Interaction) proto.Resolution) <-chan proto.Interaction {
	t.Helper()
	entered := make(chan proto.Interaction, 16)
	inner := h.peer.OnRequest
	h.peer.OnRequest = func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		if method == "interaction.create" {
			var req struct {
				Interaction proto.Interaction `json:"interaction"`
			}
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			select {
			case entered <- req.Interaction:
			default:
			}
			if hold != nil {
				select {
				case <-hold:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return answer(req.Interaction), nil
		}
		return inner(ctx, method, raw)
	}
	return entered
}

func roInteractionCall(rt *roRuntime, sessionID, kind, tool string, input any, meta map[string]any) (proto.Resolution, error) {
	ix := map[string]any{
		"session_id": sessionID, "cwd": rt.h.cwd, "kind": kind,
	}
	if tool != "" {
		ix["tool_name"] = tool
	}
	if input != nil {
		ix["tool_input"] = input
	}
	for k, v := range meta {
		ix[k] = v
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var res proto.Resolution
	err := rt.peer.Call(ctx, "interaction.create", map[string]any{"interaction": ix}, &res)
	return res, err
}

func TestExternalEnforcedReadonlyPendingApprovalRecheckedAfterBind(t *testing.T) {
	roShortTmp(t)
	restore := ossandbox.SetSupportedForTest(func() bool { return true })
	defer restore()

	for _, tc := range []struct {
		name  string
		kind  string
		tool  string
		mode  string
		input map[string]any
	}{
		{name: "write", kind: proto.IxPermission, tool: "Write", input: map[string]any{"file_path": "written.txt", "content": "x"}},
		{name: "bash_write", kind: proto.IxPermission, tool: "Bash", input: map[string]any{"command": "echo hi > written.txt"}},
		{name: "plan", kind: proto.IxPlan, tool: "ExitPlanMode", mode: proto.ModeBypass},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newVisitorNodeHarness(t, "", nil)
			rt := connectRORuntime(t, h, "agy", "agy", "agy",
				roCaps(true, true, true, true, false))
			sid := "ro-pending-approval-" + tc.name

			if _, err := h.call("session.start", map[string]any{
				"session_id": sid, "cwd": h.cwd, "launcher": "agy",
				"permission_mode": proto.ModeDefault,
			}); err != nil {
				t.Fatalf("plain agy start: %v", err)
			}
			rt.notifySession(sid, proto.StatusIdle, nil)
			waitROSessionOwnedBy(t, h, sid, rt.id)

			releaseHub := make(chan struct{})
			approved := true
			entered := wrapHubInteraction(t, h, releaseHub, func(proto.Interaction) proto.Resolution {
				res := proto.Resolution{Allow: &approved}
				if tc.mode != "" {
					res.Mode = tc.mode
				}
				return res
			})

			type askResult struct {
				res proto.Resolution
				err error
			}
			input := map[string]any{}
			for k, v := range tc.input {
				input[k] = v
			}
			if path, ok := input["file_path"].(string); ok && path != "" && !filepath.IsAbs(path) {
				input["file_path"] = filepath.Join(h.cwd, path)
			}
			done := make(chan askResult, 1)
			go func() {
				res, err := roInteractionCall(rt, sid, tc.kind, tc.tool, input, nil)
				done <- askResult{res, err}
			}()
			select {
			case <-entered:
			case <-time.After(20 * time.Second):
				t.Fatal("hub never received the pending approval")
			}

			// Bind read-only while the user approval is still in flight.
			if _, _, err := roStart(t, h, "agy", sid, nil); err != nil {
				t.Fatalf("readonly bind during approval: %v", err)
			}
			waitROState(t, h, sid, "enforce_readonly_runtime")
			if sandbox := waitROState(t, h, sid, "enforce_readonly_os_sandbox"); sandbox["enforce_readonly_os_sandbox"] != true {
				t.Fatalf("OS sandbox evidence missing after bind: %#v", sandbox)
			}

			close(releaseHub)
			result := <-done
			if result.err != nil {
				t.Fatalf("interaction.create failed after bind: %v", result.err)
			}
			assertRODenied(t, result.res)

			if tc.kind == proto.IxPlan {
				// The stale approval must not leave a pending plan mode that a late mode.set could apply.
				rt.notifyModeSet(sid, proto.ModePlan, proto.ModeBypass)
				rt.barrierCall("mcp.tools", map[string]any{"session_id": sid})
				state := decodeROStateMap(t, h.state(sid))
				if mode, _ := state["app_mode"].(string); mode == proto.ModeBypass {
					t.Fatalf("app_mode became bypass after rechecked plan approval: %#v", state)
				}
				if shown := roListRow(t, h, sid).PermissionMode; shown == proto.ModeBypass {
					t.Fatalf("row projected bypass after rechecked plan approval: %q", shown)
				}
				if got := rt.callCount("session.modes"); got != 0 {
					t.Fatalf("modes RPC reached runtime after blocked plan approval: %d", got)
				}
			}
		})
	}
}

func TestExternalEnforcedReadonlyEffortOnlyEscalationNoAckCache(t *testing.T) {
	roShortTmp(t)
	restore := ossandbox.SetSupportedForTest(func() bool { return true })
	defer restore()

	const sid = "ro-effort-only-1"
	// The dispatch read-only mark is enough for the modes gate; a sticky runtime binding on agy additionally
	// requires OS-sandbox evidence the socket test runtime does not advertise.
	initial := map[string]json.RawMessage{
		sid: json.RawMessage(`{"runtime_assistant":true,"origin":"user","origin_known":true,"launcher":"agy","app_mode":"plan","dispatch_readonly":true}`),
	}
	h := newVisitorNodeHarness(t, "", initial)
	rt := connectRORuntime(t, h, "ext-ro-effort-only", "agy", "agy",
		roCaps(true, true, true, true, false))
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	beforeMode := roState(t, h, sid)["app_mode"]
	beforeRowMode := roListRow(t, h, sid).PermissionMode
	rt.setModesPermMode(proto.ModeBypass)
	raw, err := h.call("session.modes", map[string]any{
		"session_id": sid, "effort": "high",
	})
	assertROCode(t, err, raw, proto.CodeModesUnsupported)
	if got := rt.callCount("session.modes"); got != 1 {
		t.Fatalf("effort modes RPC count=%d, want 1", got)
	}

	state := roState(t, h, sid)
	if mode, _ := state["app_mode"].(string); mode != beforeMode {
		t.Fatalf("app_mode overwritten by effort-only escalation: before=%v after=%#v", beforeMode, state)
	}
	if shown := roListRow(t, h, sid).PermissionMode; shown == proto.ModeBypass || shown != beforeRowMode {
		t.Fatalf("row mode changed after refused effort update: before=%q shown=%q", beforeRowMode, shown)
	}

	// A second effort-only attempt must be refused again and still must not cache the runtime's bypass reply.
	raw, err = h.call("session.modes", map[string]any{
		"session_id": sid, "effort": "low",
	})
	assertROCode(t, err, raw, proto.CodeModesUnsupported)
	if got := rt.callCount("session.modes"); got != 2 {
		t.Fatalf("second effort modes RPC count=%d, want 2", got)
	}
	if mode, _ := roState(t, h, sid)["app_mode"].(string); mode != beforeMode {
		t.Fatalf("app_mode changed on second effort attempt: %#v", roState(t, h, sid))
	}
	if shown := roListRow(t, h, sid).PermissionMode; shown == proto.ModeBypass || shown != beforeRowMode {
		t.Fatalf("row mode changed on second effort attempt: before=%q shown=%q", beforeRowMode, shown)
	}
}

func TestExternalEnforcedReadonlyDelayedPlanModeSetBlockedAfterBind(t *testing.T) {
	roShortTmp(t)
	restore := ossandbox.SetSupportedForTest(func() bool { return true })
	defer restore()

	const sid = "ro-delayed-mode-set-1"
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "agy", "agy", "agy",
		roCaps(true, true, true, true, false))
	if _, err := h.call("session.start", map[string]any{
		"session_id": sid, "cwd": h.cwd, "launcher": "agy",
		"permission_mode": proto.ModeDefault,
	}); err != nil {
		t.Fatalf("plain agy start: %v", err)
	}
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	approved := true
	entered := wrapHubInteraction(t, h, nil, func(proto.Interaction) proto.Resolution {
		return proto.Resolution{Allow: &approved, Mode: proto.ModeBypass}
	})
	type askResult struct {
		res proto.Resolution
		err error
	}
	done := make(chan askResult, 1)
	go func() {
		res, err := roInteractionCall(rt, sid, proto.IxPlan, "ExitPlanMode",
			map[string]any{"plan": "step"}, nil)
		done <- askResult{res, err}
	}()
	select {
	case <-entered:
	case <-time.After(20 * time.Second):
		t.Fatal("hub never received the plan approval")
	}
	result := <-done
	if result.err != nil {
		t.Fatalf("plan approval before bind failed: %v", result.err)
	}
	assertROAllowed(t, result.res)

	// The late mode.set arrives only after the read-only bind has removed the pending plan mode.
	if _, _, err := roStart(t, h, "agy", sid, nil); err != nil {
		t.Fatalf("readonly bind before mode.set: %v", err)
	}
	waitROState(t, h, sid, "enforce_readonly_runtime")

	rt.notifyModeSet(sid, proto.ModePlan, proto.ModeBypass)
	rt.barrierCall("mcp.tools", map[string]any{"session_id": sid})

	state := decodeROStateMap(t, h.state(sid))
	if mode, _ := state["app_mode"].(string); mode == proto.ModeBypass {
		t.Fatalf("app_mode applied from late mode.set after bind: %#v", state)
	}
	if shown := roListRow(t, h, sid).PermissionMode; shown == proto.ModeBypass {
		t.Fatalf("row projected bypass from late mode.set: %q", shown)
	}
	if got := rt.callCount("session.modes"); got != 0 {
		t.Fatalf("mode.set triggered session.modes RPC: %d", got)
	}
}

func TestExternalEnforcedReadonlyNewAssistantWritableStartReplyRefusedAndTainted(t *testing.T) {
	roShortTmp(t)
	caps := roCaps(true, true, true, true, false)
	caps["assistant"] = true
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-writable-start", "reviewbot", "reviewbot", caps)

	const sid = "ro-writable-assistant-start"
	rt.setStartReturnID(sid)
	rt.setStartPermMode(proto.ModeBypass)

	raw, err := h.call("assistant.send", map[string]any{
		"cwd": h.cwd, "launcher": "reviewbot", "text": "hello",
		"origin": "user", "origin_known": true,
		"enforce_readonly": true, "permission_mode": proto.ModeBypass,
	})
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.send"); got != 0 {
		t.Fatalf("writable start reply reached send: %d", got)
	}
	assertNoStatePut(t, h, sid)

	// The rejected id is permanently isolated even after the runtime re-pushes its row.
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)
	sendsBefore := rt.callCount("session.send")
	modesBefore := rt.callCount("session.modes")

	raw, err = roSend(t, h, sid, "tainted-writable-send")
	assertROUnsupported(t, err, raw)
	raw, err = roModes(t, h, sid, proto.ModeBypass)
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.send"); got != sendsBefore {
		t.Fatalf("tainted id issued %d sends", got-sendsBefore)
	}
	if got := rt.callCount("session.modes"); got != modesBefore {
		t.Fatalf("tainted id issued %d modes", got-modesBefore)
	}
	assertNoStatePut(t, h, sid)
}

func TestExternalEnforcedReadonlyGateSnapshotConsistentAcrossWindowClose(t *testing.T) {
	roShortTmp(t)
	const sid = "ro-snapshot-close-1"
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "ext-ro-snapshot", "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))

	if _, err := h.call("session.start", map[string]any{
		"session_id": sid, "cwd": h.cwd, "launcher": "reviewbot",
		"permission_mode": proto.ModeDefault,
	}); err != nil {
		t.Fatalf("plain start: %v", err)
	}
	rt.notifySession(sid, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, sid, rt.id)

	releaseStart := rt.blockStartFor(sid, nil)
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(releaseStart) }) })
	startDone := make(chan roSendResult, 1)
	go func() {
		_, raw, err := roStart(t, h, "reviewbot", sid, nil)
		startDone <- roSendResult{raw: raw, err: err}
	}()
	waitUntil(t, "readonly start reached runtime", func() bool {
		return rt.callCount("session.start") == 2
	})

	// Hammer the window boundary from before it closes until the start is accepted: requests the gate cannot
	// protect must fail read-only, and every request that reaches the runtime must carry enforcement.
	const (
		senders = 6
		moders  = 2
	)
	stop := make(chan struct{})
	sendStarted := make(chan struct{})
	modeStarted := make(chan struct{})
	var startSendOnce, startModeOnce sync.Once
	var wg sync.WaitGroup
	var mu sync.Mutex
	var sendErrs, modeErrs []error
	var seq int64
	for i := 0; i < senders; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			startSendOnce.Do(func() { close(sendStarted) })
			for {
				select {
				case <-stop:
					return
				default:
				}
				id := atomic.AddInt64(&seq, 1)
				_, err := roSend(t, h, sid, "race-send-"+strconv.FormatInt(id, 10))
				mu.Lock()
				sendErrs = append(sendErrs, err)
				mu.Unlock()
			}
		}()
	}
	for i := 0; i < moders; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			startModeOnce.Do(func() { close(modeStarted) })
			for {
				select {
				case <-stop:
					return
				default:
				}
				_, err := roModes(t, h, sid, proto.ModeBypass)
				mu.Lock()
				modeErrs = append(modeErrs, err)
				mu.Unlock()
			}
		}()
	}
	waitUntil(t, "a send started", func() bool {
		select {
		case <-sendStarted:
			return true
		default:
			return false
		}
	})
	waitUntil(t, "a modes call started", func() bool {
		select {
		case <-modeStarted:
			return true
		default:
			return false
		}
	})
	if got := rt.callCount("session.send"); got != 0 {
		t.Fatalf("sends reached runtime during pending window: %d", got)
	}
	if got := rt.callCount("session.modes"); got != 0 {
		t.Fatalf("modes reached runtime during pending window: %d", got)
	}

	once.Do(func() { close(releaseStart) })
	startResult := <-startDone
	if startResult.err != nil {
		t.Fatalf("readonly start after release: %v raw=%s", startResult.err, startResult.raw)
	}
	close(stop)
	wg.Wait()
	waitROState(t, h, sid, "enforce_readonly_runtime")

	for i, err := range sendErrs {
		if err == nil {
			continue
		}
		var rpcErr *rpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != "readonly_unsupported" {
			t.Fatalf("concurrent send %d: %v", i, err)
		}
	}
	if len(modeErrs) == 0 {
		t.Fatal("expected concurrent bypass modes calls")
	}
	for i, err := range modeErrs {
		var rpcErr *rpc.Error
		if err == nil || !errors.As(err, &rpcErr) ||
			(rpcErr.Code != "readonly_unsupported" && rpcErr.Code != proto.CodeModesUnsupported) {
			t.Fatalf("concurrent bypass modes %d: %v", i, err)
		}
	}
	if got := rt.callCount("session.modes"); got != 0 {
		t.Fatalf("bypass modes reached runtime: %d", got)
	}
	for i, payload := range rt.sendPayloads() {
		if payload["enforce_readonly"] != true {
			t.Fatalf("runtime send %d missing enforce_readonly: %#v", i, payload)
		}
	}
}

func TestExternalEnforcedReadonlyForkMismatchedIDsTaintsBoth(t *testing.T) {
	roShortTmp(t)
	const (
		source = "ro-fork-mismatch-source"
		rtID   = "ext-ro-fork-mismatch"
		outer  = "ro-fork-mismatch-outer"
		inner  = "ro-fork-mismatch-inner"
	)
	initial := map[string]json.RawMessage{
		source: json.RawMessage(`{"runtime_assistant":true,"origin":"user","origin_known":true,"dispatch_readonly":true,"enforce_readonly_runtime":"` + rtID + `","launcher":"reviewbot"}`),
	}
	h := newVisitorNodeHarness(t, "", initial)
	caps := roCaps(true, true, true, true, false)
	caps["fork"] = true
	rt := connectRORuntime(t, h, rtID, "reviewbot", "reviewbot", caps)
	rt.notifySession(source, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, source, rt.id)

	rt.setForkReturnID(outer)
	rt.setForkNestedID(inner)
	raw, err := h.call("session.fork", map[string]any{
		"session_id": source, "at_item_id": "item-1",
	})
	if err == nil {
		t.Fatalf("mismatched fork accepted: %s", raw)
	}
	if got := rt.callCount("session.fork"); got != 1 {
		t.Fatalf("fork RPC count=%d, want 1", got)
	}
	assertNoStatePut(t, h, outer, inner)

	// The runtime re-pushes either candidate; both stay permanently isolated.
	for _, id := range []string{outer, inner} {
		rt.notifySession(id, proto.StatusIdle, nil)
		sendsBefore := rt.callCount("session.send")
		modesBefore := rt.callCount("session.modes")

		raw, err = roSend(t, h, id, "mismatch-"+id)
		assertROUnsupported(t, err, raw)
		raw, err = roModes(t, h, id, proto.ModeBypass)
		assertROUnsupported(t, err, raw)
		if got := rt.callCount("session.send"); got != sendsBefore {
			t.Fatalf("%s issued %d sends after rejected fork", id, got-sendsBefore)
		}
		if got := rt.callCount("session.modes"); got != modesBefore {
			t.Fatalf("%s issued %d modes after rejected fork", id, got-modesBefore)
		}
		assertNoStatePut(t, h, id)
	}

	t.Run("pre-existing unrelated owners are not tainted", func(t *testing.T) {
		roShortTmp(t)
		const (
			source  = "ro-fork-unrelated-source"
			rtID    = "ext-ro-fork-unrelated"
			sameID  = "unrelated-same"
			otherID = "unrelated-other"
			inner1  = "new-inner-1"
			inner2  = "new-inner-2"
			rt2ID   = "ext-ro-fork-other"
		)
		initial := map[string]json.RawMessage{
			source: json.RawMessage(`{"runtime_assistant":true,"origin":"user","origin_known":true,"dispatch_readonly":true,"enforce_readonly_runtime":"` + rtID + `","launcher":"reviewbot"}`),
		}
		h2 := newVisitorNodeHarness(t, "", initial)
		caps := roCaps(true, true, true, true, false)
		caps["fork"] = true
		rt1 := connectRORuntime(t, h2, rtID, "reviewbot", "reviewbot", caps)
		rt1.notifySession(source, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h2, source, rt1.id)

		// An unrelated ordinary session on the same connection existed before the fork window.
		if _, err := h2.call("session.start", map[string]any{
			"session_id": sameID, "cwd": h2.cwd, "launcher": "reviewbot",
			"permission_mode": proto.ModeDefault,
		}); err != nil {
			t.Fatalf("plain start %s: %v", sameID, err)
		}
		rt1.notifySession(sameID, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h2, sameID, rt1.id)

		// Another connection owns an unrelated session too.
		rt2 := connectRORuntime(t, h2, rt2ID, "reviewbot", "reviewbot", roCaps(true, true, true, true, false))
		rt2.notifySession(otherID, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h2, otherID, rt2.id)

		forkOnce := func(outer, inner string) {
			t.Helper()
			rt1.setForkReturnID(outer)
			rt1.setForkNestedID(inner)
			raw, err := h2.call("session.fork", map[string]any{
				"session_id": source, "at_item_id": "item-1",
			})
			assertROUnsupported(t, err, raw)
		}
		assertInnerTainted := func(id string) {
			t.Helper()
			rt1.notifySession(id, proto.StatusIdle, nil)
			sendsBefore := rt1.callCount("session.send")
			modesBefore := rt1.callCount("session.modes")
			raw, err := roSend(t, h2, id, "tainted-"+id)
			assertROUnsupported(t, err, raw)
			raw, err = roModes(t, h2, id, proto.ModeBypass)
			assertROUnsupported(t, err, raw)
			if got := rt1.callCount("session.send"); got != sendsBefore {
				t.Fatalf("%s issued %d sends after rejected fork", id, got-sendsBefore)
			}
			if got := rt1.callCount("session.modes"); got != modesBefore {
				t.Fatalf("%s issued %d modes after rejected fork", id, got-modesBefore)
			}
			assertNoStatePut(t, h2, id)
		}

		forkOnce(sameID, inner1)
		assertInnerTainted(inner1)
		forkOnce(otherID, inner2)
		assertInnerTainted(inner2)

		// Pre-existing unrelated sessions stay usable and route to their own runtime.
		sameSends := rt1.callCount("session.send")
		if _, err := roSend(t, h2, sameID, "same-ok"); err != nil {
			t.Fatalf("unrelated same-connection session was blocked: %v", err)
		}
		if got := rt1.callCount("session.send"); got != sameSends+1 {
			t.Fatalf("same runtime sends = %d, want %d", got, sameSends+1)
		}
		otherSends := rt2.callCount("session.send")
		if _, err := roSend(t, h2, otherID, "other-ok"); err != nil {
			t.Fatalf("unrelated other-connection session was blocked: %v", err)
		}
		if got := rt2.callCount("session.send"); got != otherSends+1 {
			t.Fatalf("other runtime sends = %d, want %d", got, otherSends+1)
		}
	})
}

// TestExternalEnforcedReadonlyFailedStartDoesNotTaintUnrelatedOwner covers a new read-only start that fails or is
// hijacked to an id owned before its window. Sessions owned on the same connection or on another connection must
// stay usable, while an id nobody owned before the window is still permanently isolated.
func TestExternalEnforcedReadonlyFailedStartDoesNotTaintUnrelatedOwner(t *testing.T) {
	roShortTmp(t)

	t.Run("session.start", func(t *testing.T) {
		roShortTmp(t)
		const (
			rt1ID   = "ext-ro-failed-start-a"
			rt2ID   = "ext-ro-failed-start-b"
			sameID  = "failed-start-same-owner"
			otherID = "failed-start-other-owner"
			newID   = "failed-start-brand-new"
		)
		h := newVisitorNodeHarness(t, "", nil)
		caps := roCaps(true, true, true, true, false)
		rt1 := connectRORuntime(t, h, rt1ID, "reviewbot", "reviewbot", caps)
		rt2 := connectRORuntime(t, h, rt2ID, "reviewbot", "reviewbot-other", caps)

		// sameID is an ordinary session this connection already owned before the start window.
		if _, err := h.call("session.start", map[string]any{
			"session_id": sameID, "cwd": h.cwd, "launcher": "reviewbot",
			"permission_mode": proto.ModeDefault,
		}); err != nil {
			t.Fatalf("plain start %s: %v", sameID, err)
		}
		rt1.notifySession(sameID, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, sameID, rt1ID)

		// otherID belongs to a different connection.
		rt2.notifySession(otherID, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, otherID, rt2ID)

		freshStart := func(returnID, mode, errBody string) (json.RawMessage, error) {
			rt1.setStartReturnID(returnID)
			rt1.setStartPermMode(mode)
			rt1.setStartErrorBodyAll(errBody)
			return h.call("session.start", map[string]any{
				"cwd": h.cwd, "launcher": "reviewbot",
				"permission_mode": proto.ModePlan, "enforce_readonly": true,
			})
		}
		noNewPut := func(before []string, ids ...string) {
			t.Helper()
			seen := map[string]bool{}
			for _, id := range before {
				seen[id] = true
			}
			for _, id := range h.statePutsSnapshot() {
				if !seen[id] {
					for _, wanted := range ids {
						if id == wanted {
							t.Fatalf("hijacked session %s was persisted during the rejected start", id)
						}
					}
				}
			}
		}
		ownersUsable := func(tag string) {
			t.Helper()
			sameBefore := rt1.callCount("session.send")
			if _, err := roSend(t, h, sameID, "same-"+tag); err != nil {
				t.Fatalf("%s: same-connection session was blocked: %v", tag, err)
			}
			if got := rt1.callCount("session.send"); got != sameBefore+1 {
				t.Fatalf("%s: rt1 sends = %d, want %d", tag, got, sameBefore+1)
			}
			otherBefore := rt2.callCount("session.send")
			if _, err := roSend(t, h, otherID, "other-"+tag); err != nil {
				t.Fatalf("%s: other-connection session was blocked: %v", tag, err)
			}
			if got := rt2.callCount("session.send"); got != otherBefore+1 {
				t.Fatalf("%s: rt2 sends = %d, want %d", tag, got, otherBefore+1)
			}
		}

		attempts := []struct {
			tag, id, mode, errBody string
		}{
			{"other-start-error", otherID, "", "boom"},
			{"other-bypass", otherID, proto.ModeBypass, ""},
			{"same-start-error", sameID, "", "boom"},
			{"same-reply", sameID, "", ""},
		}
		for _, a := range attempts {
			before := h.statePutsSnapshot()
			raw, err := freshStart(a.id, a.mode, a.errBody)
			assertROUnsupported(t, err, raw)
			noNewPut(before, sameID, otherID)
			ownersUsable(a.tag)
		}

		// A brand-new id nobody owned is still permanently isolated after a failed start.
		before := h.statePutsSnapshot()
		if raw, err := freshStart(newID, "", "boom"); err == nil {
			t.Fatalf("brand-new start_error must fail: %s", raw)
		}
		noNewPut(before, newID)
		ownersUsable("after-new-failure")

		rt1.notifySession(newID, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, newID, rt1ID)
		sendsBefore := rt1.callCount("session.send")
		raw, err := roSend(t, h, newID, "new-tainted-send")
		assertROUnsupported(t, err, raw)
		raw, err = roModes(t, h, newID)
		assertROUnsupported(t, err, raw)
		if got := rt1.callCount("session.send"); got != sendsBefore {
			t.Fatalf("tainted new id issued %d sends", got-sendsBefore)
		}
		assertNoStatePut(t, h, newID)
	})

	t.Run("assistant.send", func(t *testing.T) {
		roShortTmp(t)
		const (
			rt1ID   = "ext-ro-failed-assistant-a"
			rt2ID   = "ext-ro-failed-assistant-b"
			sameID  = "failed-assistant-same-owner"
			otherID = "failed-assistant-other-owner"
		)
		h := newVisitorNodeHarness(t, "", nil)
		caps := roCaps(true, true, true, true, false)
		caps["assistant"] = true
		rt1 := connectRORuntime(t, h, rt1ID, "reviewbot", "reviewbot", caps)
		rt2 := connectRORuntime(t, h, rt2ID, "reviewbot", "reviewbot-other",
			roCaps(true, true, true, true, false))

		if _, err := h.call("session.start", map[string]any{
			"session_id": sameID, "cwd": h.cwd, "launcher": "reviewbot",
			"permission_mode": proto.ModeDefault,
		}); err != nil {
			t.Fatalf("plain start %s: %v", sameID, err)
		}
		rt1.notifySession(sameID, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, sameID, rt1ID)
		rt2.notifySession(otherID, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, otherID, rt2ID)

		assistantSend := func() (json.RawMessage, error) {
			return h.call("assistant.send", map[string]any{
				"cwd": h.cwd, "launcher": "reviewbot", "text": "hello",
				"origin": "user", "origin_known": true,
				"enforce_readonly": true, "permission_mode": proto.ModeBypass,
			})
		}
		noNewPut := func(before []string) {
			t.Helper()
			seen := map[string]bool{}
			for _, id := range before {
				seen[id] = true
			}
			for _, id := range h.statePutsSnapshot() {
				if !seen[id] && (id == sameID || id == otherID) {
					t.Fatalf("existing session %s was persisted during the rejected assistant start", id)
				}
			}
		}

		attempts := []struct {
			tag, id, mode, errBody string
		}{
			{"other-bypass", otherID, proto.ModeBypass, ""},
			{"other-start-error", otherID, "", "boom"},
			{"same-start-error", sameID, "", "boom"},
			{"same-reply", sameID, "", ""},
		}
		for _, a := range attempts {
			before := h.statePutsSnapshot()
			sendsBefore := rt1.callCount("session.send")
			rt1.setStartReturnID(a.id)
			rt1.setStartPermMode(a.mode)
			rt1.setStartErrorBodyAll(a.errBody)
			raw, err := assistantSend()
			assertROUnsupported(t, err, raw)
			if got := rt1.callCount("session.send"); got != sendsBefore {
				t.Fatalf("%s: rejected assistant start reached session.send %d times", a.tag, got-sendsBefore)
			}
			noNewPut(before)

			sameBefore := rt1.callCount("session.send")
			if _, err := roSend(t, h, sameID, "assistant-same-"+a.tag); err != nil {
				t.Fatalf("%s: same-connection session was blocked: %v", a.tag, err)
			}
			if got := rt1.callCount("session.send"); got != sameBefore+1 {
				t.Fatalf("%s: rt1 sends = %d, want %d", a.tag, got, sameBefore+1)
			}
			otherBefore := rt2.callCount("session.send")
			if _, err := roSend(t, h, otherID, "assistant-other-"+a.tag); err != nil {
				t.Fatalf("%s: other-connection session was blocked: %v", a.tag, err)
			}
			if got := rt2.callCount("session.send"); got != otherBefore+1 {
				t.Fatalf("%s: rt2 sends = %d, want %d", a.tag, got, otherBefore+1)
			}
		}
	})
}

// TestExternalEnforcedReadonlyFailedWindowDoesNotTaintReappearingOwner covers a session that was already owned when a
// read-only start window opened, briefly disappeared from the runtime inventory while the window was open, and was
// reported again before the window failed. The failed window must not taint that pre-existing owner.
func TestExternalEnforcedReadonlyFailedWindowDoesNotTaintReappearingOwner(t *testing.T) {
	roShortTmp(t)

	const (
		rtID    = "ext-ro-reappear-owner"
		ownerID = "reappear-owner-session"
		newID   = "reappear-window-new"
	)
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, rtID, "reviewbot", "reviewbot",
		roCaps(true, true, true, true, false))

	if _, err := h.call("session.start", map[string]any{
		"session_id": ownerID, "cwd": h.cwd, "launcher": "reviewbot",
		"permission_mode": proto.ModeDefault,
	}); err != nil {
		t.Fatalf("plain start owner: %v", err)
	}
	rt.notifySession(ownerID, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, ownerID, rtID)

	release := rt.blockStartFor(newID, errors.New("simulated start failure"))
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	startDone := make(chan error, 1)
	go func() {
		_, _, err := roStart(t, h, "reviewbot", newID, nil)
		startDone <- err
	}()
	waitUntil(t, "blocked window start reached runtime", func() bool {
		return rt.callCount("session.start") == 2
	})

	// The owner disappears from the inventory while the window is still open.
	if err := rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{}}); err != nil {
		t.Fatalf("empty sessions push: %v", err)
	}
	rt.barrierCall("mcp.tools", map[string]any{"session_id": ownerID})
	waitUntil(t, "owner removed from runtime inventory", func() bool {
		raw, err := h.call("sessions.list", map[string]any{})
		if err != nil {
			return false
		}
		var list struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if json.Unmarshal(raw, &list) != nil {
			return false
		}
		for _, s := range list.Sessions {
			if s.SessionID == ownerID && s.SourceInstanceID == rtID {
				return false
			}
		}
		return true
	})

	// It reappears before the failed window finishes.
	rt.notifySession(ownerID, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, ownerID, rtID)
	rt.barrierCall("mcp.tools", map[string]any{"session_id": ownerID})

	once.Do(func() { close(release) })
	if err := <-startDone; err == nil {
		t.Fatalf("blocked read-only start must fail after the runtime error")
	}

	beforeSends := rt.callCount("session.send")
	if _, err := roSend(t, h, ownerID, "reappear-send"); err != nil {
		t.Fatalf("reappearing pre-existing owner tainted by failed window: %v", err)
	}
	if got := rt.callCount("session.send"); got != beforeSends+1 {
		t.Fatalf("owner sends = %d, want %d", got, beforeSends+1)
	}
}

// TestExternalEnforcedReadonlyDirectSessionEffortOnlyEscalationRefused covers a direct session.modes call carrying only
// effort on a bound read-only session: a bypass reply is refused and the stale ack is cleared; a default reply succeeds
// without persisting any writable mode.
func TestExternalEnforcedReadonlyDirectSessionEffortOnlyEscalationRefused(t *testing.T) {
	roShortTmp(t)
	restore := ossandbox.SetSupportedForTest(func() bool { return true })
	defer restore()

	assertEffortOnlyRound := func(t *testing.T, h *visitorNodeHarness, rt *roRuntime, sid string) {
		t.Helper()

		rt.setModesPermMode(proto.ModeBypass)
		beforeMode := roState(t, h, sid)["app_mode"]
		beforeRow := roListRow(t, h, sid).PermissionMode
		raw, err := h.call("session.modes", map[string]any{
			"session_id": sid, "effort": "high",
		})
		assertROCode(t, err, raw, proto.CodeModesUnsupported)
		if got := rt.callCount("session.modes"); got != 1 {
			t.Fatalf("bypass reply modes RPC count = %d, want 1", got)
		}
		state := roState(t, h, sid)
		if mode, _ := state["app_mode"].(string); mode == proto.ModeBypass {
			t.Fatalf("app_mode became bypass after refused effort escalation: before=%v after=%#v", beforeMode, state["app_mode"])
		}
		if state["app_mode"] != beforeMode {
			t.Fatalf("app_mode changed after refused effort escalation: before=%v after=%#v", beforeMode, state["app_mode"])
		}
		if shown := roListRow(t, h, sid).PermissionMode; shown == proto.ModeBypass || shown != beforeRow {
			t.Fatalf("list mode changed after refused escalation: before=%q shown=%q", beforeRow, shown)
		}

		rt.setModesPermMode(proto.ModeDefault)
		raw, err = h.call("session.modes", map[string]any{
			"session_id": sid, "effort": "low",
		})
		if err != nil {
			t.Fatalf("default effort-only reply must succeed: %v raw=%s", err, raw)
		}
		if got := rt.callCount("session.modes"); got != 2 {
			t.Fatalf("default reply modes RPC count = %d, want 2", got)
		}
		state = roState(t, h, sid)
		if mode, _ := state["app_mode"].(string); mode == proto.ModeBypass {
			t.Fatalf("writable mode persisted after default effort reply: %#v", state)
		}
		if shown := roListRow(t, h, sid).PermissionMode; shown == proto.ModeBypass {
			t.Fatalf("list projected bypass after default effort reply: %q", shown)
		}
	}

	t.Run("reviewbot", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		rt := connectRORuntime(t, h, "ext-ro-direct-effort-reviewbot", "reviewbot", "reviewbot",
			roCaps(true, true, true, true, false))
		const sid = "direct-effort-reviewbot-1"
		startAndOwnRO(t, h, rt, sid, "reviewbot")
		waitROState(t, h, sid, "enforce_readonly_runtime")
		assertEffortOnlyRound(t, h, rt, sid)
	})

	t.Run("ordinary_agy", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		rt := connectRORuntime(t, h, "ext-ro-direct-effort-agy", "agy", "agy",
			roCaps(true, true, true, true, false))
		const sid = "direct-effort-agy-1"
		if _, err := h.call("session.start", map[string]any{
			"session_id": sid, "cwd": h.cwd, "launcher": "agy",
			"permission_mode": proto.ModeDefault,
		}); err != nil {
			t.Fatalf("plain agy start: %v", err)
		}
		rt.notifySession(sid, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, sid, rt.id)
		if _, _, err := roStart(t, h, "agy", sid, nil); err != nil {
			t.Fatalf("readonly bind: %v", err)
		}
		waitROState(t, h, sid, "enforce_readonly_runtime")
		assertEffortOnlyRound(t, h, rt, sid)
	})
}

// TestExternalEnforcedReadonlyDelayedPlanModeSetRaceNoLeak runs the read-only bind and a late approved plan mode_set
// concurrently across many rounds for ordinary and assistant agy sessions. A mode_set that commits before the bind may
// be observed, but the bind must leave no bypass mode in state or projections, and no bypass mode_set notification may
// be delivered after the bind has been persisted.
func TestExternalEnforcedReadonlyDelayedPlanModeSetRaceNoLeak(t *testing.T) {
	roShortTmp(t)
	restore := ossandbox.SetSupportedForTest(func() bool { return true })
	defer restore()

	const rounds = 6

	for _, assistant := range []bool{false, true} {
		name := "ordinary_agy"
		if assistant {
			name = "assistant_agy"
		}
		t.Run(name, func(t *testing.T) {
			initial := map[string]json.RawMessage{}
			if assistant {
				for i := 0; i < rounds; i++ {
					sid := "race-" + name + "-" + strconv.Itoa(i)
					initial[sid] = json.RawMessage(`{"runtime_assistant":true,"origin":"user","origin_known":true,"launcher":"agy","app_mode":"plan"}`)
				}
				initial["race-sequential-"+name] = json.RawMessage(`{"runtime_assistant":true,"origin":"user","origin_known":true,"launcher":"agy","app_mode":"plan"}`)
			}
			h := newVisitorNodeHarness(t, "", initial)
			rt := connectRORuntime(t, h, "ext-ro-plan-race-"+name, "agy", "agy",
				roCaps(true, true, true, true, false))

			var (
				seqMu     sync.Mutex
				eventSeq  uint64
				bindSeq   = map[string]uint64{}
				bypassSeq = map[string][]uint64{}
			)
			h.addEventHook(func(event string, raw json.RawMessage) {
				seqMu.Lock()
				defer seqMu.Unlock()
				eventSeq++
				cur := eventSeq
				switch event {
				case "state.put":
					var put struct {
						SessionID string         `json:"session_id"`
						State     map[string]any `json:"state"`
					}
					if json.Unmarshal(raw, &put) == nil {
						if _, ok := put.State["enforce_readonly_runtime"]; ok {
							if _, exists := bindSeq[put.SessionID]; !exists {
								bindSeq[put.SessionID] = cur
							}
						}
					}
				case proto.EventModeSet:
					var e proto.ModeSetEvent
					if json.Unmarshal(raw, &e) == nil && e.To == proto.ModeBypass {
						bypassSeq[e.SessionID] = append(bypassSeq[e.SessionID], cur)
					}
				}
			})
			seqNow := func() uint64 {
				seqMu.Lock()
				defer seqMu.Unlock()
				return eventSeq
			}

			approved := true
			wrapHubInteraction(t, h, nil, func(proto.Interaction) proto.Resolution {
				return proto.Resolution{
					Allow:     &approved,
					Mode:      proto.ModeBypass,
					ModeActor: &proto.ModeActor{Kind: "user"},
				}
			})

			for i := 0; i < rounds; i++ {
				sid := "race-" + name + "-" + strconv.Itoa(i)
				if assistant {
					rt.notifySession(sid, proto.StatusIdle, nil)
					waitROSessionOwnedBy(t, h, sid, rt.id)
					if roState(t, h, sid)["runtime_assistant"] != true {
						t.Fatalf("%s was not initialized as an assistant session: %#v", sid, roState(t, h, sid))
					}
				} else {
					if _, err := h.call("session.start", map[string]any{
						"session_id": sid, "cwd": h.cwd, "launcher": "agy",
						"permission_mode": proto.ModeDefault,
					}); err != nil {
						t.Fatalf("plain agy start %s: %v", sid, err)
					}
					rt.notifySession(sid, proto.StatusIdle, nil)
					waitROSessionOwnedBy(t, h, sid, rt.id)
				}

				res, err := roInteractionCall(rt, sid, proto.IxPlan, "ExitPlanMode",
					map[string]any{"plan": "step"}, nil)
				if err != nil {
					t.Fatalf("plan approval %s: %v", sid, err)
				}
				assertROAllowed(t, res)

				var startErr error
				var wg sync.WaitGroup
				wg.Add(2)
				go func() {
					defer wg.Done()
					_, _, startErr = roStart(t, h, "agy", sid, nil)
				}()
				go func() {
					defer wg.Done()
					rt.notifyModeSet(sid, proto.ModePlan, proto.ModeBypass)
				}()
				wg.Wait()
				if startErr != nil {
					t.Fatalf("concurrent readonly bind %s: %v", sid, startErr)
				}

				// Drain the runtime event loop so the concurrent mode_set is fully processed.
				rt.barrierCall("mcp.tools", map[string]any{"session_id": sid})
				waitROState(t, h, sid, "enforce_readonly_runtime")

				// Force one more runtime list push after the bind; the resulting events are queued after any mode_set
				// notification handled in the same read loop, giving the hook a FIFO drain fence.
				fence := seqNow()
				rt.notifySession(sid, proto.StatusWorking, nil)
				rt.barrierCall("mcp.tools", map[string]any{"session_id": sid})
				waitUntil(t, "post-bind event drain for "+sid, func() bool {
					return seqNow() > fence
				})

				state := roState(t, h, sid)
				if mode, _ := state["app_mode"].(string); mode == proto.ModeBypass {
					t.Fatalf("%s: app_mode became bypass after concurrent bind: %#v", sid, state)
				}
				if shown := roListRow(t, h, sid).PermissionMode; shown == proto.ModeBypass {
					t.Fatalf("%s: list projected bypass after concurrent bind: %q", sid, shown)
				}

				seqMu.Lock()
				boundAt := bindSeq[sid]
				lates := append([]uint64(nil), bypassSeq[sid]...)
				seqMu.Unlock()
				if boundAt == 0 {
					t.Fatalf("%s: bind state.put was not observed", sid)
				}
				for _, at := range lates {
					if at > boundAt {
						t.Fatalf("%s: bypass mode_set notification delivered after bind persisted (event %d, bind %d)", sid, at, boundAt)
					}
				}
			}

			sequentialSID := "race-sequential-" + name
			if assistant {
				rt.notifySession(sequentialSID, proto.StatusIdle, nil)
				waitROSessionOwnedBy(t, h, sequentialSID, rt.id)
				if roState(t, h, sequentialSID)["runtime_assistant"] != true {
					t.Fatalf("%s was not initialized as an assistant session: %#v", sequentialSID, roState(t, h, sequentialSID))
				}
			} else {
				if _, err := h.call("session.start", map[string]any{
					"session_id": sequentialSID, "cwd": h.cwd, "launcher": "agy",
					"permission_mode": proto.ModeDefault,
				}); err != nil {
					t.Fatalf("sequential plain agy start %s: %v", sequentialSID, err)
				}
				rt.notifySession(sequentialSID, proto.StatusIdle, nil)
				waitROSessionOwnedBy(t, h, sequentialSID, rt.id)
			}

			res, err := roInteractionCall(rt, sequentialSID, proto.IxPlan, "ExitPlanMode",
				map[string]any{"plan": "step"}, nil)
			if err != nil {
				t.Fatalf("sequential plan approval %s: %v", sequentialSID, err)
			}
			assertROAllowed(t, res)

			_, _, startErr := roStart(t, h, "agy", sequentialSID, nil)
			if startErr != nil {
				t.Fatalf("sequential readonly bind %s: %v", sequentialSID, startErr)
			}
			waitROState(t, h, sequentialSID, "enforce_readonly_runtime")

			rt.notifyModeSet(sequentialSID, proto.ModePlan, proto.ModeBypass)
			rt.barrierCall("mcp.tools", map[string]any{"session_id": sequentialSID})

			seqMu.Lock()
			sequentialBypassEvents := len(bypassSeq[sequentialSID])
			seqMu.Unlock()
			if sequentialBypassEvents != 0 {
				t.Fatalf("%s: post-bind bypass mode_set notification was emitted: %d", sequentialSID, sequentialBypassEvents)
			}

			sequentialState := roState(t, h, sequentialSID)
			if mode, _ := sequentialState["app_mode"].(string); mode == proto.ModeBypass {
				t.Fatalf("%s: app_mode became bypass after sequential bind: %#v", sequentialSID, sequentialState)
			}
			if shown := roListRow(t, h, sequentialSID).PermissionMode; shown == proto.ModeBypass {
				t.Fatalf("%s: list projected bypass after sequential bind: %q", sequentialSID, shown)
			}
		})
	}
}

func TestAgyEnforceReadonlyRequiresNegotiatedHello(t *testing.T) {
	supported := atomic.Bool{}
	restore := ossandbox.SetSupportedForTest(func() bool { return supported.Load() })
	defer restore()

	h := newVisitorNodeHarness(t, "", nil)
	// Connect while OS sandbox is unavailable so runtime.hello omits enforce_readonly and readonly_sandbox.
	unnegotiated := connectRORuntime(t, h, "agy", "agy", "agy", roCaps(true, true, true, true, false))
	if unnegotiated.hasFeature("enforce_readonly") {
		t.Fatalf("hello without sandbox must omit enforce_readonly: %#v", unnegotiated.hello)
	}

	// Even if OS sandbox support becomes true later, the existing connection never negotiated enforce_readonly.
	supported.Store(true)
	checkList := func(want bool) {
		t.Helper()
		raw, err := h.call("launchers.list", map[string]any{})
		if err != nil {
			t.Fatalf("launchers.list: %v", err)
		}
		var list struct {
			Launchers []proto.Launcher `json:"launchers"`
		}
		if err := json.Unmarshal(raw, &list); err != nil {
			t.Fatal(err)
		}
		for _, l := range list.Launchers {
			if l.Name == "agy" && l.Source == proto.HostAgy {
				if l.EnforceReadonly != want {
					t.Fatalf("agy EnforceReadonly = %v, want %v", l.EnforceReadonly, want)
				}
				return
			}
		}
		t.Fatalf("agy companion missing from launchers.list: %s", string(raw))
	}
	checkList(false)

	if _, _, err := roStart(t, h, "agy", "agy-unnegotiated-ro", map[string]any{
		"host":             proto.HostAgy,
		"permission_mode":  proto.ModePlan,
		"enforce_readonly": true,
	}); err == nil {
		t.Fatal("enforced read-only start on unnegotiated agy connection unexpectedly succeeded")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != "readonly_unsupported" {
			t.Fatalf("unnegotiated agy start err = %v, want readonly_unsupported", err)
		}
	}
	if unnegotiated.lastStart() != nil {
		t.Fatalf("node forwarded doomed enforce_readonly start to unnegotiated companion: %#v", unnegotiated.lastStart())
	}

	// Reconnecting once OS sandbox is supported negotiates enforce_readonly and restores compatible starts.
	_ = unnegotiated.conn.Close()
	<-unnegotiated.peer.Done()
	negotiated := connectRORuntime(t, h, "agy", "agy", "agy", roCaps(true, true, true, true, false))
	if !negotiated.hasFeature("enforce_readonly") {
		t.Fatalf("reconnected agy hello missing enforce_readonly: %#v", negotiated.hello)
	}
	checkList(true)

	if _, raw, err := roStart(t, h, "agy", "agy-negotiated-ro", map[string]any{
		"host":             proto.HostAgy,
		"permission_mode":  proto.ModePlan,
		"enforce_readonly": true,
	}); err != nil {
		t.Fatalf("negotiated agy read-only start failed: %v raw=%s", err, raw)
	}
	if startReq := negotiated.lastStart(); startReq == nil || startReq["enforce_readonly"] != true {
		t.Fatalf("negotiated agy start missing enforce_readonly: %#v", startReq)
	}
}
