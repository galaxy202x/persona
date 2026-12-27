//go:build !node_shard || node_session

package node

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// An older record whose persistence is blocked must not reach the durable store after a newer launcher switch. Every
// writer releases state.mu around the callback so reads can proceed, while the persistence sequence keeps the switch
// from committing and writing ahead of the older callback.
func TestStatePersistenceSerializesOlderWritesBeforeSwitches(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000867"
	started := time.Now().UTC()
	older := sessionState{Launcher: "older-launcher", Model: "older-model", Cwd: "/older", Pane: "older-pane",
		StartedAt: started, ModelRecovery: &proto.ModelRecovery{From: "configured-model", To: "recovery-model"}}
	newer := sessionState{Launcher: "newer-launcher", Model: "newer-model", Cwd: "/newer", Pane: "newer-pane",
		StartedAt: started.Add(time.Minute)}
	tests := []struct {
		name       string
		writeOlder func(*stateFile)
	}{
		{name: "put", writeOlder: func(s *stateFile) { s.put(id, older) }},
		{name: "update", writeOlder: func(s *stateFile) {
			s.update(id, func(v *sessionState) bool { v.AppMode = "older-mode"; return true })
		}},
		{name: "adoptSwitch", writeOlder: func(s *stateFile) { s.adoptSwitch(id, older) }},
		{name: "restoreLaunch", writeOlder: func(s *stateFile) { s.restoreLaunch(id, older, true, "") }},
		{name: "setUltracode", writeOlder: func(s *stateFile) {
			s.setUltracode(id, ultracodeRecord{Since: started, Value: ultraBool(true), At: started})
		}},
		{name: "setPane", writeOlder: func(s *stateFile) { s.setPane(id, older.Pane) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newState()
			initial := older
			initial.Launcher, initial.Model, initial.Cwd, initial.Pane = "initial-launcher", "initial-model", "/initial", "initial-pane"
			s.Sessions[id] = initial

			oldStarted := make(chan struct{})
			releaseOld := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(releaseOld) })
			defer unblock()
			var mu sync.Mutex
			var callbacks atomic.Int32
			var durable []sessionState
			s.persist = func(_ string, v sessionState) {
				if callbacks.Add(1) == 1 {
					close(oldStarted)
					<-releaseOld
				}
				mu.Lock()
				durable = append(durable, v)
				mu.Unlock()
			}

			oldDone := make(chan struct{})
			go func() { tc.writeOlder(s); close(oldDone) }()
			awaitState(t, oldStarted, "the older write did not reach persistence")
			secondCalling := make(chan struct{})
			secondDone := make(chan struct{})
			go func() {
				close(secondCalling)
				s.adoptSwitch(id, newer)
				close(secondDone)
			}()
			<-secondCalling
			select {
			case <-secondDone: // the unordered implementation commits and persists the switch here
			case <-time.After(200 * time.Millisecond): // a serialized switch waits for the older callback
			}

			readDone := make(chan struct{})
			go func() { s.get(id); close(readDone) }()
			awaitState(t, readDone, "a state read blocked behind the older persistence callback")
			unblock()
			awaitState(t, oldDone, "the older write did not finish")
			awaitState(t, secondDone, "the switch write did not finish")

			memory, _ := s.get(id)
			requireLaunchState(t, "memory", memory, newer)
			if memory.ModelRecovery == nil || memory.ModelRecovery.To != "recovery-model" {
				t.Fatalf("the switch lost model recovery: %+v", memory.ModelRecovery)
			}
			if len(durable) != 2 { // both writers are done
				t.Fatalf("persistence callback count = %d, want 2", len(durable))
			}
			last := durable[1]
			requireLaunchState(t, "durable", last, memory)
			reloaded := newState()
			reloaded.merge(map[string]sessionState{id: last})
			restored, _ := reloaded.get(id)
			requireLaunchState(t, "reloaded", restored, memory)
		})
	}
}

func awaitState(t *testing.T, done <-chan struct{}, failure string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal(failure)
	}
}

func requireLaunchState(t *testing.T, where string, got, want sessionState) {
	t.Helper()
	if got.Launcher != want.Launcher || got.Model != want.Model || got.Cwd != want.Cwd || got.Pane != want.Pane {
		t.Fatalf("%s launch state = {%q %q %q %q}, want {%q %q %q %q}", where,
			got.Launcher, got.Model, got.Cwd, got.Pane, want.Launcher, want.Model, want.Cwd, want.Pane)
	}
}

type stateRPCBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *stateRPCBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

// statePuts decodes the records of the state.put notifications written so far.
func (b *stateRPCBuffer) statePuts(t *testing.T) (puts []sessionState) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	for line := range bytes.Lines(b.b.Bytes()) {
		var event struct {
			Event  string
			Params struct{ State sessionState }
		}
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatalf("decode RPC line: %v", err)
		}
		if event.Event == "state.put" {
			puts = append(puts, event.Params.State)
		}
	}
	return puts
}

// This uses the production Node.persistState and rpc.Peer.Notify path. The old record is still being JSON-encoded
// when the smaller switch record reaches the writer semaphore; the semaphore alone does not restore mutation order.
func TestStatePersistenceOrdersActualRPCNotifications(t *testing.T) {
	wire := new(stateRPCBuffer)
	n := &Node{state: newState()}
	n.peer = rpc.New("n", wire)
	n.state.persist = n.persistState
	const id = "00000000-0000-4000-8000-000000000001"
	n.state.Sessions[id] = sessionState{Launcher: "initial", Cwd: "/tmp", StartedAt: time.Now()}
	old := sessionState{Launcher: "claude", Model: "claude-sonnet-5-5", Cwd: "/tmp", StartedAt: time.Now(),
		PendingHandoff: &pendingHandoff{Text: strings.Repeat("handoff", 4<<20)}}
	oldDone := make(chan struct{})
	go func() {
		n.state.put(id, old)
		close(oldDone)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		current, _ := n.state.get(id)
		if current.Launcher == "claude" {
			break // put committed its old snapshot and released state.mu
		}
		if time.Now().After(deadline) {
			t.Fatal("the older put did not commit its in-memory snapshot")
		}
		runtime.Gosched()
	}
	n.state.adoptSwitch(id, sessionState{Launcher: "codex", Model: "gpt-5.3-codex", Cwd: "/private/tmp",
		StartedAt: old.StartedAt.Add(time.Minute)})
	<-oldDone
	current, _ := n.state.get(id)
	if current.Launcher != "codex" {
		t.Fatalf("in-memory launcher = %q, want codex", current.Launcher)
	}
	puts := wire.statePuts(t)
	if len(puts) != 2 {
		t.Fatalf("state.put count = %d, want 2", len(puts))
	}
	if puts[1].Launcher != current.Launcher {
		t.Fatalf("wire leaves durable launcher %q; memory has %q", puts[1].Launcher, current.Launcher)
	}
}

// Restrictions that arrive before the session has a record, or with a switch, are in what the hub is sent.
func TestStatePersistenceSendsPendingRestrictions(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000002"
	row := sessionState{Launcher: "claude", Cwd: "/tmp", StartedAt: time.Now().UTC()}
	pending := &proto.BoundaryConstraints{NoGitPushMerge: true}
	switched, both := row, &proto.BoundaryConstraints{NoGitPushMerge: true, NoOutwardSend: true}
	switched.BoundaryConstraints = &proto.BoundaryConstraints{NoOutwardSend: true}
	for name, tc := range map[string]struct {
		write func(*stateFile)
		want  *proto.BoundaryConstraints
	}{
		"create":            {func(s *stateFile) { s.updateOrCreate(id, row, func(*sessionState) bool { return true }) }, pending},
		"load":              {func(s *stateFile) { s.merge(map[string]sessionState{id: row}) }, pending},
		"load over record":  {func(s *stateFile) { s.Sessions[id] = row; s.merge(map[string]sessionState{id: row}) }, pending},
		"switch, no record": {func(s *stateFile) { s.adoptSwitch(id, row) }, pending},
		"switch":            {func(s *stateFile) { s.put(id, row); s.adoptSwitch(id, switched) }, both},
		"switch without":    {func(s *stateFile) { s.put(id, row); s.adoptSwitch(id, row) }, pending},
		"revoke":            {func(s *stateFile) { s.revokeGuest(id, guestMeeting) }, pending},
		"delete":            {func(s *stateFile) { s.setProvisionalGuestRoom(id, "room"); s.delete(id) }, pending},
	} {
		t.Run(name, func(t *testing.T) {
			wire, n := new(stateRPCBuffer), &Node{state: newState()}
			n.peer, n.state.persist = rpc.New("n", wire), n.persistState
			n.state.setBoundaryConstraints(id, pending)
			n.state.setContentTaint(id, &proto.ContentTaint{SourceClass: proto.TaintSourceWeb}, false)
			tc.write(n.state)
			puts := wire.statePuts(t)
			if len(puts) == 0 {
				t.Fatal("nothing was sent to the hub")
			}
			sent := puts[len(puts)-1]
			if !sent.BoundaryConstraints.Equal(tc.want) || !sent.ContentTaint.Active() {
				t.Errorf("sent boundary %+v, taint %+v; want %+v and the web taint", sent.BoundaryConstraints, sent.ContentTaint, tc.want)
			}
			if bc, ct := n.state.boundaryConstraints(id), n.state.contentTaint(id); !bc.Equal(tc.want) || !ct.Active() {
				t.Errorf("memory boundary %+v, taint %+v; want %+v and the web taint", bc, ct, tc.want)
			}
			if stored, ok := n.state.get(id); ok {
				got, _ := json.Marshal(sent)
				if want, _ := json.Marshal(stored); !bytes.Equal(got, want) {
					t.Errorf("sent %s\nstored %s", got, want)
				}
			}
		})
	}
}

// No write, by whatever path, loosens what a record already restricts (storeLocked); only revoking or deleting the
// session ends that. A put, a load, a switch and its rollback also keep the rules they combine two records by.
func TestStatePersistenceNeverLoosensRestrictions(t *testing.T) {
	boundaries := []*proto.BoundaryConstraints{nil, {NoGitPushMerge: true}, {NoOutwardSend: true, DeniedTools: []string{"bash"}}, {NoFileWrites: true},
		{WritableRoots: []string{"/w"}}, {WritableRoots: []string{"/w/a"}, DeniedTools: []string{"edit"}}, {WritableRoots: []string{"/x"}}}
	rows := rapid.Custom(func(t *rapid.T) sessionState {
		v := sessionState{Launcher: "claude", Cwd: "/w", DispatchReadonly: rapid.Bool().Draw(t, "readonly"), RemoteAgent: rapid.Bool().Draw(t, "remote"),
			Visitor: rapid.Bool().Draw(t, "visitor"), BoundaryConstraints: rapid.SampledFrom(boundaries).Draw(t, "boundary"),
			EnforceReadonlyRuntime: rapid.SampledFrom([]string{"", "r1", "r2"}).Draw(t, "runtime"),
			Guest:                  rapid.SampledFrom([][]string{nil, {}, {"a"}, {"a", "b"}}).Draw(t, "guest"),
			GuestKind:              rapid.SampledFrom([]string{"", "revoked", "guest", guestMeeting}).Draw(t, "kind")}
		v.EnforceReadonlyOSSandbox = v.EnforceReadonlyRuntime != "" && rapid.Bool().Draw(t, "sandbox")
		return v
	})
	writes := map[string]func(s *stateFile, id, other string, v sessionState){
		"load":     func(s *stateFile, id, _ string, v sessionState) { s.merge(map[string]sessionState{id: v}) },
		"put":      func(s *stateFile, id, _ string, v sessionState) { s.put(id, v) },
		"put back": func(s *stateFile, id, _ string, v sessionState) { s.putBack(id, v, v.Visitor) },
		"update": func(s *stateFile, id, _ string, v sessionState) {
			s.update(id, func(r *sessionState) bool { *r = v; return true })
		},
		"create": func(s *stateFile, id, _ string, v sessionState) {
			s.updateOrCreate(id, v, func(r *sessionState) bool { *r = v; return true })
		},
		"claim":           func(s *stateFile, id, _ string, _ sessionState) { s.claimVisitorThread(id, "/w", "codex") },
		"boundary":        func(s *stateFile, id, _ string, v sessionState) { s.setBoundaryConstraints(id, v.BoundaryConstraints) },
		"ultracode":       func(s *stateFile, id, _ string, _ sessionState) { s.setUltracode(id, ultracodeRecord{}) },
		"adopt":           func(s *stateFile, id, _ string, v sessionState) { s.adoptSwitch(id, v) },
		"restore":         func(s *stateFile, id, _ string, v sessionState) { s.restoreLaunch(id, v, true, "") },
		"restore no past": func(s *stateFile, id, _ string, v sessionState) { s.restoreLaunch(id, v, false, "claude") },
		"promote": func(s *stateFile, id, other string, _ sessionState) {
			for _, persist := range s.stageCodexWaitPromotion(other, id, "w1:p1", false) {
				persist()
			}
		},
		"revoke": func(s *stateFile, id, _ string, v sessionState) { s.revokeGuest(id, v.GuestKind) },
		"delete": func(s *stateFile, id, _ string, _ sessionState) { s.delete(id) },
	}
	rapid.Check(t, func(t *rapid.T) {
		s, sent := newState(), map[string]sessionState{}
		s.persist = func(id string, v sessionState) { sent[id] = v }
		for range rapid.IntRange(1, 25).Draw(t, "steps") {
			ids := rapid.Permutation([]string{"a", "b"}).Draw(t, "ids")
			op, v := rapid.SampledFrom(slices.Sorted(maps.Keys(writes))).Draw(t, "op"), rows.Draw(t, "row")
			before := map[string]sessionState{}
			for _, id := range ids {
				old, _ := s.get(id)
				old.BoundaryConstraints = s.boundaryConstraints(id) // also what is pending for no record yet
				before[id] = old
			}
			_, had := s.get(ids[0])
			_, revoked := s.revokedGuestKind(ids[0])
			clear(sent)
			writes[op](s, ids[0], ids[1], v)
			for _, id := range ids {
				now, ok := s.get(id)
				if !ok {
					if before[id].Launcher != "" && op != "revoke" && op != "delete" {
						t.Fatalf("%s dropped the record of %s", op, id)
					}
					continue
				}
				if loose := loosened(before[id], now); len(loose) > 0 {
					t.Fatalf("%s of %+v loosened %v of %s: %+v, was %+v", op, v, loose, id, now, before[id])
				}
				if out, wrote := sent[id]; wrote && !reflect.DeepEqual(restrictionsOf(out), restrictionsOf(now)) {
					t.Fatalf("%s sent %v, stored %v", op, restrictionsOf(out), restrictionsOf(now))
				}
			}
			if now, _ := s.get(ids[0]); had && !revoked && slices.Contains([]string{"put", "load", "adopt", "restore"}, op) {
				if want := combinedRestrictions(op, before[ids[0]], v); !reflect.DeepEqual(restrictionsOf(now), restrictionsOf(want)) {
					t.Fatalf("%s of %+v over %+v: %v, want %v", op, v, before[ids[0]], restrictionsOf(now), restrictionsOf(want))
				}
			}
		}
	})
}

func restrictionsOf(v sessionState) []any {
	return []any{v.DispatchReadonly, v.EnforceReadonlyRuntime, v.EnforceReadonlyOSSandbox, v.BoundaryConstraints, v.RemoteAgent, v.Visitor, v.Guest, v.GuestKind}
}

// loosened names the restrictions of old that v no longer holds.
func loosened(old, v sessionState) (fields []string) {
	for field, loose := range map[string]bool{
		"DispatchReadonly":         old.DispatchReadonly && !v.DispatchReadonly,
		"EnforceReadonlyRuntime":   old.EnforceReadonlyRuntime != "" && v.EnforceReadonlyRuntime != old.EnforceReadonlyRuntime,
		"EnforceReadonlyOSSandbox": old.EnforceReadonlyRuntime != "" && !old.EnforceReadonlyOSSandbox && v.EnforceReadonlyOSSandbox,
		"BoundaryConstraints":      !proto.MergeBoundaryConstraints(old.BoundaryConstraints, v.BoundaryConstraints).Equal(v.BoundaryConstraints),
		"RemoteAgent":              old.RemoteAgent && !v.RemoteAgent,
		"Visitor":                  old.Visitor && !v.Visitor,
		"Guest":                    old.Guest != nil && (v.Guest == nil || len(old.Guest) == 0 && len(v.Guest) > 0),
		"GuestKind":                old.GuestKind != "" && v.GuestKind == "" || specificGuestKind(old.GuestKind) != "" && specificGuestKind(v.GuestKind) == "",
	} {
		if loose {
			fields = append(fields, field)
		}
	}
	return fields
}

// combinedRestrictions is what op makes of the record cur and the other one, v.
func combinedRestrictions(op string, cur, v sessionState) sessionState {
	cur.DispatchReadonly = cur.DispatchReadonly || v.DispatchReadonly
	cur.BoundaryConstraints = proto.MergeBoundaryConstraints(cur.BoundaryConstraints, v.BoundaryConstraints)
	if cur.EnforceReadonlyRuntime == "" {
		cur.EnforceReadonlyRuntime, cur.EnforceReadonlyOSSandbox = v.EnforceReadonlyRuntime, v.EnforceReadonlyOSSandbox
	} else if v.EnforceReadonlyRuntime == cur.EnforceReadonlyRuntime {
		cur.EnforceReadonlyOSSandbox = cur.EnforceReadonlyOSSandbox && v.EnforceReadonlyOSSandbox
	}
	cur.RemoteAgent = cur.RemoteAgent || op != "restore" && v.RemoteAgent
	if op == "adopt" || op == "restore" {
		return cur // the switch's own visitor and guest marks are not taken
	}
	cur.Visitor, cur.GuestKind = cur.Visitor || v.Visitor, cmp.Or(specificGuestKind(cur.GuestKind, v.GuestKind), cur.GuestKind, v.GuestKind)
	if op == "load" && v.Guest != nil && len(v.Guest) == 0 {
		cur.Guest, cur.GuestKind = v.Guest, cmp.Or(specificGuestKind(cur.GuestKind), "revoked")
	} else if cur.Guest == nil {
		cur.Guest = v.Guest
	}
	return cur
}
