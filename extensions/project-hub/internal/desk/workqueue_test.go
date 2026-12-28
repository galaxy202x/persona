package desk

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

func TestQueueClaimAndDrainEnforceResourceATCSlotCap(t *testing.T) {
	d, f := setup(t)
	f.trackLaunched = true
	f.machines = []hub.Machine{
		{ID: "m1", Name: "Worker 1", Online: true},
		{ID: "m2", Name: "Worker 2", Online: true},
	}
	p := d.state.For("a")
	p.Dirs = []string{"m1:/repo/m1", "m2:/repo/m2"}
	p.Settings.Autonomous = true
	p.Settings.Policy = "green"

	_, err := legacyOperation(t, d, (*op).saveATCSlot, args{
		"project": "a", "id": "gpu-pool", "name": "Shared GPU", "kind": "resource", "max_slots": "1",
	})
	must(t, err)

	itemsJSON := `[
		{"topic":"bench","title":"Run benchmark 1","resource":"gpu-pool","target_files":["bench/one.go"]},
		{"topic":"bench","title":"Run benchmark 2","resource":"gpu-pool","target_files":["bench/two.go"]},
		{"topic":"bench","title":"Run benchmark 3","resource":"gpu-pool","target_files":["bench/three.go"]}
	]`
	_, err = legacyOperation(t, d, (*op).queueAdd, args{"project": "a", "items": itemsJSON})
	must(t, err)

	claimRes, err := legacyOperation(t, d, (*op).queueClaim, args{"project": "a", "batch": "3"})
	must(t, err)
	if len(f.starts) != 1 {
		t.Fatalf("resource slot max_slots=1 must launch only 1 task in batch, got %d (%s)", len(f.starts), claimRes)
	}
	if len(d.state.For("a").ATCQueue) != 2 {
		t.Fatalf("expected 2 waiters queued for gpu-pool, got %d", len(d.state.For("a").ATCQueue))
	}
	for _, w := range d.state.For("a").ATCQueue {
		if w.Resource != "gpu-pool" {
			t.Fatalf("waiter %q missing preserved resource: %+v", w.Title, w)
		}
	}

	// Finish the first task and verify drainATCQueue launches only 1 of the 2 remaining waiters.
	f.mu.Lock()
	f.sessions[0].State = "idle"
	f.replies = map[string]string{f.starts[0].Machine + "/session1": "Benchmark 1 finished."}
	f.mu.Unlock()
	event(t, d, "agent.finished", args{"machine_id": f.starts[0].Machine, "session_id": "session1"})

	if len(f.starts) != 2 {
		t.Fatalf("drainATCQueue must respect resource max_slots=1, got %d total launches", len(f.starts))
	}
	if len(d.state.For("a").ATCQueue) != 1 {
		t.Fatalf("expected 1 waiter still queued after draining 1 slot, got %d", len(d.state.For("a").ATCQueue))
	}
	if !strings.Contains(f.starts[1].Prompt, "bench/two.go") {
		t.Fatalf("drained work-queue prompt missing target_files: %s", f.starts[1].Prompt)
	}
	secondKey := f.starts[1].Machine + "/session2"
	secondMeta := d.state.For("a").Agents[secondKey]
	if secondMeta == nil || secondMeta.Resource != "gpu-pool" || secondMeta.Topic != "bench" {
		t.Fatalf("drained agent metadata lost resource/topic: %+v", secondMeta)
	}
}

func TestATCWaiterPreservesResourceAcrossMachineSlotBlock(t *testing.T) {
	d, f := setup(t)
	f.trackLaunched = true
	f.machines = []hub.Machine{
		{ID: "m1", Name: "Host 1", Online: true},
		{ID: "m2", Name: "Host 2", Online: true},
	}
	f.sessions = []hub.Session{
		{ID: "busy-m1", Machine: "m1", Title: "Busy M1", State: "working", Cwd: "/repo/m1", Updated: f.now.Format("2006-01-02T15:04:05Z07:00")},
		{ID: "busy-gpu", Machine: "m2", Title: "GPU Holder", State: "working", Cwd: "/repo/m2", Updated: f.now.Format("2006-01-02T15:04:05Z07:00")},
	}
	p := d.state.For("a")
	p.Dirs = []string{"m1:/repo/m1", "m2:/repo/m2"}
	p.Settings.Autonomous = true
	p.Settings.Policy = "green"
	p.Agents = map[string]*store.AgentMeta{
		"m2/busy-gpu": {Key: "m2/busy-gpu", Machine: "m2", Session: "busy-gpu", Title: "GPU Holder", Resource: "gpu-pool", State: "active"},
	}

	// Register the machine slot before the resource slot so m1 is returned as blockedSlot first.
	_, err := legacyOperation(t, d, (*op).saveATCSlot, args{
		"project": "a", "id": "m1", "kind": "machine", "machine": "m1", "max_slots": "1",
	})
	must(t, err)
	_, err = legacyOperation(t, d, (*op).saveATCSlot, args{
		"project": "a", "id": "gpu-pool", "kind": "resource", "max_slots": "1",
	})
	must(t, err)

	// Queue both a work-queue task and a direct launchTeamAgent task targeting m1 + gpu-pool.
	_, err = legacyOperation(t, d, (*op).queueAdd, args{
		"project": "a", "title": "Queued GPU job", "machine": "m1", "resource": "gpu-pool",
	})
	must(t, err)
	_, err = legacyOperation(t, d, (*op).queueClaim, args{"project": "a", "batch": "1"})
	must(t, err)
	_, err = legacyOperation(t, d, (*op).launchTeamAgent, args{
		"project": "a", "title": "Direct GPU agent", "prompt": "Run diagnostics", "machine": "m1", "resource": "gpu-pool",
	})
	must(t, err)

	if len(f.starts) != 0 || len(d.state.For("a").ATCQueue) != 2 {
		t.Fatalf("expected 0 starts and 2 queued waiters, got starts=%d queue=%d", len(f.starts), len(d.state.For("a").ATCQueue))
	}
	if d.state.For("a").ATCQueue[0].SlotID != "m1" {
		t.Fatalf("expected initial block on m1, got %q", d.state.For("a").ATCQueue[0].SlotID)
	}

	// Free m1 while m2/busy-gpu still occupies gpu-pool. Neither waiter may launch yet.
	f.mu.Lock()
	f.sessions[0].State = "idle"
	f.mu.Unlock()
	_, err = legacyOperation(t, d, (*op).releaseATCWaiter, args{"project": "a"})
	must(t, err)
	if len(f.starts) != 0 {
		t.Fatalf("waiters must remain blocked while gpu-pool is saturated, got %d starts", len(f.starts))
	}
	for _, w := range d.state.For("a").ATCQueue {
		if w.SlotID != "gpu-pool" {
			t.Fatalf("expected waiter %q SlotID to update to gpu-pool, got %q", w.Title, w.SlotID)
		}
	}

	// Free gpu-pool on m2; now exactly 1 waiter launches and preserves Resource="gpu-pool".
	f.mu.Lock()
	f.sessions[1].State = "idle"
	f.mu.Unlock()
	_, err = legacyOperation(t, d, (*op).releaseATCWaiter, args{"project": "a"})
	must(t, err)
	if len(f.starts) != 1 {
		t.Fatalf("expected 1 launch after gpu-pool opens, got %d", len(f.starts))
	}
	launchedKey := f.starts[0].Machine + "/session1"
	if meta := d.state.For("a").Agents[launchedKey]; meta == nil || meta.Resource != "gpu-pool" {
		t.Fatalf("launched agent must preserve Resource=gpu-pool, got %+v", meta)
	}
	if len(d.state.For("a").ATCQueue) != 1 {
		t.Fatalf("second waiter must stay queued while first holds gpu-pool, got %d", len(d.state.For("a").ATCQueue))
	}
}

func TestFireRelayPreservesResourceAcrossMachineSlotBlock(t *testing.T) {
	d, f := setup(t)
	f.trackLaunched = true
	f.machines = []hub.Machine{
		{ID: "m1", Online: true},
		{ID: "m2", Online: true},
	}
	f.sessions = []hub.Session{
		{ID: "busy-m1", Machine: "m1", State: "working", Cwd: "/repo/m1", Updated: f.now.Format("2006-01-02T15:04:05Z07:00")},
		{ID: "busy-gpu", Machine: "m2", State: "working", Cwd: "/repo/m2", Updated: f.now.Format("2006-01-02T15:04:05Z07:00")},
	}
	p := d.state.For("a")
	p.Dirs = []string{"m1:/repo/m1", "m2:/repo/m2"}
	p.Settings.Autonomous = true
	p.Settings.Policy = "green"
	p.Agents = map[string]*store.AgentMeta{
		"m2/busy-gpu": {Key: "m2/busy-gpu", Machine: "m2", Session: "busy-gpu", Resource: "gpu-pool", State: "active"},
		"plan/next":   {Key: "plan/next", Title: "Downstream GPU step", Role: "planned", Machine: "m1", Resource: "gpu-pool", Prompt: "Verify benchmark", State: "planned"},
	}
	p.Relays = []store.RelayEdge{
		{ID: "rel-1", From: "m1/upstream", To: "plan/next", Kind: "relay", AutoFire: true, Status: "armed"},
	}
	_, err := legacyOperation(t, d, (*op).saveATCSlot, args{"project": "a", "id": "m1", "kind": "machine", "machine": "m1", "max_slots": "1"})
	must(t, err)
	_, err = legacyOperation(t, d, (*op).saveATCSlot, args{"project": "a", "id": "gpu-pool", "kind": "resource", "max_slots": "1"})
	must(t, err)

	err = d.with(t.Context(), true, func(o *op) error {
		_, ferr := o.fireRelay(project{o.state.For("a")}, "rel-1", "upstream ready", true)
		return ferr
	})
	must(t, err)
	if len(f.starts) != 0 || len(d.state.For("a").ATCQueue) != 1 {
		t.Fatalf("expected relay waiter queued, starts=%d queue=%d", len(f.starts), len(d.state.For("a").ATCQueue))
	}
	if w := d.state.For("a").ATCQueue[0]; w.SlotID != "m1" || w.Resource != "gpu-pool" {
		t.Fatalf("unexpected relay waiter: %+v", w)
	}

	// Free m1 while gpu-pool stays busy: waiter stays queued and updates both SlotID and relay LastError.
	f.mu.Lock()
	f.sessions[0].State = "idle"
	f.mu.Unlock()
	_, err = legacyOperation(t, d, (*op).releaseATCWaiter, args{"project": "a"})
	must(t, err)
	if len(f.starts) != 0 {
		t.Fatalf("relay waiter must stay blocked while gpu-pool is saturated, got %d starts", len(f.starts))
	}
	if got := d.state.For("a").Relays[0].LastError; !strings.Contains(got, "gpu-pool") {
		t.Fatalf("relay LastError should reflect new blocking slot gpu-pool, got %q", got)
	}

	// Free gpu-pool: relay now fires and preserves Resource="gpu-pool".
	f.mu.Lock()
	f.sessions[1].State = "idle"
	f.mu.Unlock()
	_, err = legacyOperation(t, d, (*op).releaseATCWaiter, args{"project": "a"})
	must(t, err)
	if len(f.starts) != 1 || len(d.state.For("a").ATCQueue) != 0 {
		t.Fatalf("expected relay to fire once gpu-pool opens, starts=%d queue=%d", len(f.starts), len(d.state.For("a").ATCQueue))
	}
	if d.state.For("a").Relays[0].Status != "fired" {
		t.Fatalf("expected relay status fired, got %q", d.state.For("a").Relays[0].Status)
	}
	if meta := d.state.For("a").Agents["m1/session1"]; meta == nil || meta.Resource != "gpu-pool" {
		t.Fatalf("fired relay agent must preserve Resource=gpu-pool, got %+v", meta)
	}
}

func TestLegacyDirectWaiterRetainsResourceAcrossSlotTransition(t *testing.T) {
	d, f := setup(t)
	f.trackLaunched = true
	f.machines = []hub.Machine{
		{ID: "m1", Online: true},
		{ID: "m2", Online: true},
	}
	f.sessions = []hub.Session{
		{ID: "busy-m1", Machine: "m1", State: "working", Cwd: "/repo/m1", Updated: f.now.Format("2006-01-02T15:04:05Z07:00")},
	}
	p := d.state.For("a")
	p.Dirs = []string{"m1:/repo/m1", "m2:/repo/m2"}
	p.Settings.Policy = "green"
	_, err := legacyOperation(t, d, (*op).saveATCSlot, args{"project": "a", "id": "m1", "kind": "machine", "machine": "m1", "max_slots": "1"})
	must(t, err)
	_, err = legacyOperation(t, d, (*op).saveATCSlot, args{"project": "a", "id": "gpu-pool", "kind": "resource", "max_slots": "1"})
	must(t, err)

	// Legacy direct-launch waiter persisted before ATCWaiter.Resource existed: Resource is empty and only SlotID names gpu-pool.
	p = d.state.For("a")
	p.ATCQueue = []*store.ATCWaiter{
		{ID: "w-legacy", SlotID: "gpu-pool", Title: "Legacy GPU run", Machine: "m1", Cwd: "/repo/m1", Prompt: "Run check"},
	}

	// Drain 1: gpu-pool is free, but m1 is saturated -> SlotID shifts from gpu-pool to m1.
	// Resource="gpu-pool" must be persisted on the waiter before SlotID is overwritten.
	_, err = legacyOperation(t, d, (*op).releaseATCWaiter, args{"project": "a"})
	must(t, err)
	if len(f.starts) != 0 {
		t.Fatalf("expected 0 starts while m1 is busy, got %d", len(f.starts))
	}
	if w := d.state.For("a").ATCQueue[0]; w.SlotID != "m1" || w.Resource != "gpu-pool" {
		t.Fatalf("legacy waiter lost resource during slot transition: %+v", w)
	}

	// Now occupy gpu-pool on m2 and free m1 -> Drain 2 must still block on gpu-pool!
	f.mu.Lock()
	f.sessions[0].State = "idle"
	f.sessions = append(f.sessions, hub.Session{ID: "holder", Machine: "m2", State: "working", Cwd: "/repo/m2", Updated: f.now.Format("2006-01-02T15:04:05Z07:00")})
	f.mu.Unlock()
	d.state.For("a").Agents = map[string]*store.AgentMeta{
		"m2/holder": {Key: "m2/holder", Machine: "m2", Session: "holder", Resource: "gpu-pool", State: "active"},
	}
	_, err = legacyOperation(t, d, (*op).releaseATCWaiter, args{"project": "a"})
	must(t, err)
	if len(f.starts) != 0 {
		t.Fatalf("legacy waiter bypassed gpu-pool cap on second drain, got %d starts", len(f.starts))
	}
	if w := d.state.For("a").ATCQueue[0]; w.SlotID != "gpu-pool" || w.Resource != "gpu-pool" {
		t.Fatalf("expected waiter back on gpu-pool, got %+v", w)
	}
}

func TestDiscardedRelayWaiterResetsDownstreamQueuedState(t *testing.T) {
	t.Run("drain cleans up persisted orphan relay waiter", func(t *testing.T) {
		d, f := setup(t)
		f.machines = []hub.Machine{{ID: "m1", Online: true}}
		p := d.state.For("a")
		p.Dirs = []string{"m1:/repo/m1"}
		p.Settings.Policy = "green"
		p.Agents = map[string]*store.AgentMeta{
			"plan/downstream": {Key: "plan/downstream", Title: "Downstream task", Role: "planned", State: "queued_slot"},
		}
		// Relay rel-deleted no longer exists, leaving an orphaned relay waiter.
		p.ATCQueue = []*store.ATCWaiter{
			{ID: "w-orphan", SlotID: "m1", AgentKey: "plan/downstream", RelayID: "rel-deleted", Title: "Downstream task", Machine: "m1"},
		}

		_, err := legacyOperation(t, d, (*op).releaseATCWaiter, args{"project": "a"})
		must(t, err)
		cur := d.state.For("a")
		if len(f.starts) != 0 || len(cur.ATCQueue) != 0 {
			t.Fatalf("expected orphan relay waiter discarded without launch, starts=%d queue=%d", len(f.starts), len(cur.ATCQueue))
		}
		if cur.Agents["plan/downstream"].State != "planned" {
			t.Fatalf("downstream agent stuck in %q after orphan relay waiter discarded, want planned", cur.Agents["plan/downstream"].State)
		}
	})

	t.Run("unlinkAgents and removeAgentNode immediately reconcile relay waiters", func(t *testing.T) {
		d, _ := setup(t)
		p := d.state.For("a")
		p.Agents = map[string]*store.AgentMeta{
			"m1/up1":     {Key: "m1/up1", Machine: "m1", Session: "up1", State: "active"},
			"m1/up2":     {Key: "m1/up2", Machine: "m1", Session: "up2", State: "active"},
			"plan/down1": {Key: "plan/down1", Title: "Down 1", Role: "planned", State: "queued_slot"},
			"plan/down2": {Key: "plan/down2", Title: "Down 2", Role: "planned", State: "queued_slot"},
		}
		p.Relays = []store.RelayEdge{
			{ID: "rel-1", From: "m1/up1", To: "plan/down1", Kind: "relay", Status: "waiting_slot"},
			{ID: "rel-2", From: "m1/up2", To: "plan/down2", Kind: "relay", Status: "waiting_slot"},
		}
		p.ATCQueue = []*store.ATCWaiter{
			{ID: "w1", SlotID: "m1", AgentKey: "plan/down1", RelayID: "rel-1", Title: "Down 1"},
			{ID: "w2", SlotID: "m1", AgentKey: "plan/down2", RelayID: "rel-2", Title: "Down 2"},
		}

		_, err := legacyOperation(t, d, (*op).removeAgentNode, args{"project": "a", "agent": "m1/up1"})
		must(t, err)
		cur := d.state.For("a")
		if cur.Agents["plan/down1"].State != "planned" || len(cur.ATCQueue) != 1 {
			t.Fatalf("removeAgentNode did not reconcile downstream relay waiter: state=%q queue=%d", cur.Agents["plan/down1"].State, len(cur.ATCQueue))
		}

		_, err = legacyOperation(t, d, (*op).unlinkAgents, args{"project": "a", "relay": "rel-2"})
		must(t, err)
		cur = d.state.For("a")
		if cur.Agents["plan/down2"].State != "planned" || len(cur.ATCQueue) != 0 {
			t.Fatalf("unlinkAgents did not reconcile downstream relay waiter: state=%q queue=%d", cur.Agents["plan/down2"].State, len(cur.ATCQueue))
		}
	})
}

func TestForcedQueueClaimPreservesConflictOverrideAcrossATCDrain(t *testing.T) {
	d, f := setup(t)
	f.trackLaunched = true
	f.machines = []hub.Machine{{ID: "m1", Online: true}}
	p := d.state.For("a")
	p.Dirs = []string{"m1:/repo/m1"}
	p.Settings.Policy = "green"
	_, err := legacyOperation(t, d, (*op).saveATCSlot, args{"project": "a", "id": "m1", "kind": "machine", "machine": "m1", "max_slots": "1"})
	must(t, err)

	q1, err := legacyOperation(t, d, (*op).queueAdd, args{"project": "a", "title": "First router edit", "target_files": "internal/router/"})
	must(t, err)
	q2, err := legacyOperation(t, d, (*op).queueAdd, args{"project": "a", "title": "Forced router edit", "target_files": "internal/router/pool.go"})
	must(t, err)

	// Claim q1 -> launches on m1 (1/1 slot used).
	_, err = legacyOperation(t, d, (*op).queueClaim, args{"project": "a", "item": q1})
	must(t, err)
	// Explicitly force-claim conflicting q2 while m1 is at capacity -> enters ATCQueue with ForceConflict=true.
	_, err = legacyOperation(t, d, (*op).queueClaim, args{"project": "a", "item": q2, "force": "true"})
	must(t, err)
	if len(d.state.For("a").ATCQueue) != 1 || !d.state.For("a").ATCQueue[0].ForceConflict {
		t.Fatalf("expected forced conflict waiter in ATCQueue: %+v", d.state.For("a").ATCQueue)
	}

	// Expand m1 capacity to 2 while q1 is still running: forced q2 must now drain despite overlapping target_files.
	_, err = legacyOperation(t, d, (*op).saveATCSlot, args{"project": "a", "id": "m1", "kind": "machine", "machine": "m1", "max_slots": "2"})
	must(t, err)
	_, err = legacyOperation(t, d, (*op).releaseATCWaiter, args{"project": "a"})
	must(t, err)
	if len(f.starts) != 2 || len(d.state.For("a").ATCQueue) != 0 {
		t.Fatalf("forced conflict waiter must drain once slot opens, starts=%d queue=%d", len(f.starts), len(d.state.For("a").ATCQueue))
	}
}

func TestATCWaiterAutoMachineDoesNotPinSaturatedMachineCwd(t *testing.T) {
	d, f := setup(t)
	f.trackLaunched = true
	f.machines = []hub.Machine{
		{ID: "m1", Name: "Host 1", Online: true},
		{ID: "m2", Name: "Host 2", Online: true},
	}
	f.sessions = []hub.Session{
		{ID: "busy-1", Machine: "m1", State: "working", Cwd: "/repo/m1", Updated: f.now.Format("2006-01-02T15:04:05Z07:00")},
		{ID: "busy-2", Machine: "m2", State: "working", Cwd: "/repo/m2", Updated: f.now.Format("2006-01-02T15:04:05Z07:00")},
	}
	p := d.state.For("a")
	p.Dirs = []string{"m1:/repo/m1", "m2:/repo/m2"}
	p.Settings.Autonomous = true
	p.Settings.Policy = "green"

	_, err := legacyOperation(t, d, (*op).saveATCSlot, args{"project": "a", "id": "m1", "kind": "machine", "machine": "m1", "max_slots": "1"})
	must(t, err)
	_, err = legacyOperation(t, d, (*op).saveATCSlot, args{"project": "a", "id": "m2", "kind": "machine", "machine": "m2", "max_slots": "1"})
	must(t, err)

	_, err = legacyOperation(t, d, (*op).queueAdd, args{"project": "a", "title": "Auto machine task"})
	must(t, err)
	_, err = legacyOperation(t, d, (*op).queueClaim, args{"project": "a", "batch": "1"})
	must(t, err)
	if len(d.state.For("a").ATCQueue) != 1 {
		t.Fatalf("expected 1 queued waiter, got %d", len(d.state.For("a").ATCQueue))
	}

	// Free m2 while m1 remains saturated; the drained task must run on m2 with m2's directory.
	f.mu.Lock()
	f.sessions[1].State = "idle"
	f.mu.Unlock()
	_, err = legacyOperation(t, d, (*op).releaseATCWaiter, args{"project": "a"})
	must(t, err)
	if len(f.starts) != 1 {
		t.Fatalf("expected 1 launch on m2, got %d", len(f.starts))
	}
	if f.starts[0].Machine != "m2" || f.starts[0].Cwd != "/repo/m2" {
		t.Fatalf("expected launch on m2:/repo/m2, got %s:%s", f.starts[0].Machine, f.starts[0].Cwd)
	}
}

func TestQueueCompleteAndDrainConflictAndLifecycleGuards(t *testing.T) {
	t.Run("queueComplete removes pending ATC waiter", func(t *testing.T) {
		d, f := setup(t)
		f.trackLaunched = true
		f.machines = []hub.Machine{{ID: "m1", Online: true}}
		f.sessions = []hub.Session{{ID: "busy", Machine: "m1", State: "working", Cwd: "/repo/m1", Updated: f.now.Format("2006-01-02T15:04:05Z07:00")}}
		p := d.state.For("a")
		p.Dirs = []string{"m1:/repo/m1"}
		p.Settings.Policy = "green"
		_, err := legacyOperation(t, d, (*op).saveATCSlot, args{"project": "a", "id": "m1", "kind": "machine", "machine": "m1", "max_slots": "1"})
		must(t, err)

		qid, err := legacyOperation(t, d, (*op).queueAdd, args{"project": "a", "title": "Complete while queued"})
		must(t, err)
		_, err = legacyOperation(t, d, (*op).queueClaim, args{"project": "a", "batch": "1"})
		must(t, err)
		_, err = legacyOperation(t, d, (*op).queueComplete, args{"project": "a", "item": qid, "output": "done manually"})
		must(t, err)

		if len(d.state.For("a").ATCQueue) != 0 {
			t.Fatalf("queueComplete must remove pending ATC waiter, got %d", len(d.state.For("a").ATCQueue))
		}
		f.mu.Lock()
		f.sessions[0].State = "idle"
		f.mu.Unlock()
		_, err = legacyOperation(t, d, (*op).releaseATCWaiter, args{"project": "a"})
		must(t, err)
		if len(f.starts) != 0 {
			t.Fatalf("completed queue item must never be launched on drain, got %d launches", len(f.starts))
		}
		if d.state.For("a").WorkQueue[0].Status != "done" {
			t.Fatalf("expected queue item to stay done, got %q", d.state.For("a").WorkQueue[0].Status)
		}
	})

	t.Run("drainATCQueue defers overlapping target_files until claimed task finishes", func(t *testing.T) {
		d, f := setup(t)
		f.trackLaunched = true
		f.machines = []hub.Machine{{ID: "m1", Online: true}}
		f.sessions = []hub.Session{{ID: "busy", Machine: "m1", State: "working", Cwd: "/repo/m1", Updated: f.now.Format("2006-01-02T15:04:05Z07:00")}}
		p := d.state.For("a")
		p.Dirs = []string{"m1:/repo/m1"}
		p.Settings.Autonomous = true
		p.Settings.Policy = "green"
		_, err := legacyOperation(t, d, (*op).saveATCSlot, args{"project": "a", "id": "m1", "kind": "machine", "machine": "m1", "max_slots": "1"})
		must(t, err)

		itemsJSON := `[
			{"title":"Edit router dir","target_files":["internal/router/"]},
			{"title":"Edit router file","target_files":["internal/router/pool.go"]}
		]`
		_, err = legacyOperation(t, d, (*op).queueAdd, args{"project": "a", "items": itemsJSON})
		must(t, err)
		_, err = legacyOperation(t, d, (*op).queueClaim, args{"project": "a", "batch": "2"})
		must(t, err)
		if len(d.state.For("a").ATCQueue) != 2 {
			t.Fatalf("expected both items queued while m1 is busy, got %d", len(d.state.For("a").ATCQueue))
		}

		// Raise capacity to 2 and free busy session; overlapping target_files must still serialize.
		_, err = legacyOperation(t, d, (*op).saveATCSlot, args{"project": "a", "id": "m1", "kind": "machine", "machine": "m1", "max_slots": "2"})
		must(t, err)
		f.mu.Lock()
		f.sessions[0].State = "idle"
		f.mu.Unlock()
		_, err = legacyOperation(t, d, (*op).releaseATCWaiter, args{"project": "a"})
		must(t, err)

		if len(f.starts) != 1 {
			t.Fatalf("overlapping target_files must not launch concurrently on drain, got %d launches", len(f.starts))
		}
		if len(d.state.For("a").ATCQueue) != 1 {
			t.Fatalf("conflicting second waiter must remain queued, got %d", len(d.state.For("a").ATCQueue))
		}

		// Once the first finishes, the second drains automatically.
		f.mu.Lock()
		f.sessions[1].State = "idle"
		f.replies = map[string]string{"m1/session1": "router edits complete"}
		f.mu.Unlock()
		event(t, d, "agent.finished", args{"machine_id": "m1", "session_id": "session1"})
		if len(f.starts) != 2 || len(d.state.For("a").ATCQueue) != 0 {
			t.Fatalf("expected second waiter to drain after first completed, starts=%d queue=%d", len(f.starts), len(d.state.For("a").ATCQueue))
		}
	})

	t.Run("auto red-light drop and manual cancel reconcile linked states", func(t *testing.T) {
		d, f := setup(t)
		f.machines = []hub.Machine{{ID: "m1", Online: true}}
		p := d.state.For("a")
		p.Dirs = []string{"m1:/repo/m1"}
		p.Settings.Policy = "green"
		p.Agents = map[string]*store.AgentMeta{
			"plan/p1": {Key: "plan/p1", Title: "Planned relay target", Role: "planned", State: "queued_slot"},
			"plan/p2": {Key: "plan/p2", Title: "Planned red target", Role: "planned", State: "queued_slot"},
		}
		p.Relays = []store.RelayEdge{
			{ID: "rel-cancel", From: "m1/u1", To: "plan/p1", Kind: "relay", AutoFire: true, Status: "waiting_slot", LastError: "等待 ATC 槽位释放：m1"},
			{ID: "rel-red", From: "m1/u2", To: "plan/p2", Kind: "relay", AutoFire: true, Status: "waiting_slot", LastError: "等待 ATC 槽位释放：m1"},
		}
		p.WorkQueue = []*store.QueueItem{
			{ID: "q-red", Title: "Queued item", Status: "queued_slot"},
		}
		p.ATCQueue = []*store.ATCWaiter{
			{ID: "w-cancel", SlotID: "m1", AgentKey: "plan/p1", RelayID: "rel-cancel", Title: "Planned relay target", Machine: "m1"},
			{ID: "w-red-q", SlotID: "m1", QueueItemID: "q-red", Title: "Delete prod DB", Prompt: "rm -rf /", Machine: "m1"},
			{ID: "w-red-rel", SlotID: "m1", AgentKey: "plan/p2", RelayID: "rel-red", Title: "Deploy to prod", Prompt: "发布上线到生产环境", Machine: "m1"},
		}

		// Cancel w-cancel -> planned agent returns to "planned", relay returns to "armed".
		_, err := legacyOperation(t, d, (*op).releaseATCWaiter, args{"project": "a", "waiter": "w-cancel", "cancel": "true"})
		must(t, err)
		cur := d.state.For("a")
		if cur.Agents["plan/p1"].State != "planned" {
			t.Fatalf("cancelled planned agent state = %q, want planned", cur.Agents["plan/p1"].State)
		}
		if cur.Relays[0].Status != "armed" || cur.Relays[0].LastError != "" {
			t.Fatalf("cancelled relay not restored to armed: %+v", cur.Relays[0])
		}

		// Auto drain hits red-light on w-red-q and w-red-rel -> linked items must transition to blocked/halted.
		err = d.with(t.Context(), true, func(o *op) error {
			_, derr := o.drainATCQueue(project{o.state.For("a")}, true)
			return derr
		})
		must(t, err)
		cur = d.state.For("a")
		if len(cur.ATCQueue) != 0 {
			t.Fatalf("red-light waiters should be removed from ATCQueue, got %d", len(cur.ATCQueue))
		}
		if cur.WorkQueue[0].Status != "blocked" {
			t.Fatalf("red-light dropped queue item status = %q, want blocked", cur.WorkQueue[0].Status)
		}
		if cur.Agents["plan/p2"].State != "halted" {
			t.Fatalf("red-light dropped planned agent state = %q, want halted", cur.Agents["plan/p2"].State)
		}
		if cur.Relays[1].Status != "blocked" {
			t.Fatalf("red-light dropped relay status = %q, want blocked", cur.Relays[1].Status)
		}
	})
}

// TestATCDispatchPropertyInvariants exercises randomized machine/resource slot capacities,
// overlapping target_files, manual completions, cancellations, and drains using stdlib math/rand
// (extensions/project-hub/go.mod intentionally keeps only sdk/go and robfig/cron with no rapid dependency).
func TestATCDispatchPropertyInvariants(t *testing.T) {
	rng := rand.New(rand.NewSource(46401))
	filePool := []string{"pkg/a/x.go", "pkg/a/", "pkg/b/y.go", "pkg/c/z.go", "pkg/d/w.go"}

	for trial := range 60 {
		d, f := setup(t)
		f.trackLaunched = true
		f.machines = []hub.Machine{
			{ID: "m1", Online: true},
			{ID: "m2", Online: true},
		}
		p := d.state.For("a")
		p.Dirs = []string{"m1:/repo/m1", "m2:/repo/m2"}
		p.Settings.Autonomous = true
		p.Settings.Policy = "green"

		m1Cap := 1 + rng.Intn(2)
		m2Cap := 1 + rng.Intn(2)
		r1Cap := 1 + rng.Intn(2)
		r2Cap := 1 + rng.Intn(2)
		must(t, func() error {
			_, e := legacyOperation(t, d, (*op).saveATCSlot, args{"project": "a", "id": "m1", "kind": "machine", "machine": "m1", "max_slots": fmt.Sprint(m1Cap)})
			return e
		}())
		must(t, func() error {
			_, e := legacyOperation(t, d, (*op).saveATCSlot, args{"project": "a", "id": "m2", "kind": "machine", "machine": "m2", "max_slots": fmt.Sprint(m2Cap)})
			return e
		}())
		must(t, func() error {
			_, e := legacyOperation(t, d, (*op).saveATCSlot, args{"project": "a", "id": "res1", "kind": "resource", "max_slots": fmt.Sprint(r1Cap)})
			return e
		}())
		must(t, func() error {
			_, e := legacyOperation(t, d, (*op).saveATCSlot, args{"project": "a", "id": "res2", "kind": "resource", "max_slots": fmt.Sprint(r2Cap)})
			return e
		}())

		resources := []string{"", "res1", "res2"}
		machines := []string{"", "m1", "m2"}
		specs := make([]batchQueueSpec, 6+rng.Intn(5))
		for i := range specs {
			specs[i] = batchQueueSpec{
				Title:       fmt.Sprintf("Task %d-%d", trial, i),
				Prompt:      fmt.Sprintf("Run safe check %d", i),
				Resource:    resources[rng.Intn(len(resources))],
				Machine:     machines[rng.Intn(len(machines))],
				TargetFiles: []string{filePool[rng.Intn(len(filePool))]},
			}
		}
		rawItems, err := json.Marshal(specs)
		must(t, err)
		_, err = legacyOperation(t, d, (*op).queueAdd, args{"project": "a", "items": string(rawItems)})
		must(t, err)

		checkInvariants := func(step string) {
			t.Helper()
			cur := d.state.For("a")
			f.mu.Lock()
			sessCopy := append([]hub.Session(nil), f.sessions...)
			f.mu.Unlock()

			liveByKey := map[string]hub.Session{}
			mCount := map[string]int{}
			for _, s := range sessCopy {
				liveByKey[agentKey(s.Machine, s.ID)] = s
				if s.State == "working" || s.State == "needs_you" || s.Starting {
					mCount[s.Machine]++
				}
			}
			if mCount["m1"] > m1Cap || mCount["m2"] > m2Cap {
				t.Fatalf("trial %d (%s): machine cap exceeded m1=%d/%d m2=%d/%d", trial, step, mCount["m1"], m1Cap, mCount["m2"], m2Cap)
			}
			rCount := map[string]int{}
			for k, meta := range cur.Agents {
				if meta == nil || meta.Resource == "" {
					continue
				}
				if s, ok := liveByKey[k]; ok && (s.State == "working" || s.State == "needs_you" || s.Starting) {
					rCount[meta.Resource]++
				}
			}
			if rCount["res1"] > r1Cap || rCount["res2"] > r2Cap {
				t.Fatalf("trial %d (%s): resource cap exceeded res1=%d/%d res2=%d/%d", trial, step, rCount["res1"], r1Cap, rCount["res2"], r2Cap)
			}
			// No two claimed work-queue items may overlap on target_files.
			for i, a := range cur.WorkQueue {
				if a == nil || a.Status != "claimed" {
					continue
				}
				for j := i + 1; j < len(cur.WorkQueue); j++ {
					b := cur.WorkQueue[j]
					if b == nil || b.Status != "claimed" {
						continue
					}
					for _, fa := range a.TargetFiles {
						for _, fb := range b.TargetFiles {
							if pathsOverlap(fa, fb) {
								t.Fatalf("trial %d (%s): concurrent overlapping claimed items %q (%v) and %q (%v)", trial, step, a.Title, a.TargetFiles, b.Title, b.TargetFiles)
							}
						}
					}
				}
			}
			// Every ATC waiter linked to a queue item must point to a queued_slot item.
			for _, w := range cur.ATCQueue {
				if w != nil && w.QueueItemID != "" {
					var q *store.QueueItem
					for _, item := range cur.WorkQueue {
						if item != nil && item.ID == w.QueueItemID {
							q = item
							break
						}
					}
					if q == nil || q.Status != "queued_slot" {
						t.Fatalf("trial %d (%s): stale ATC waiter %s references queue item %+v", trial, step, w.ID, q)
					}
				}
			}
		}

		// Interleave claims, manual completions, and agent finishes.
		for step := range 12 {
			action := rng.Intn(4)
			switch action {
			case 0, 1:
				batch := 1 + rng.Intn(4)
				_, _ = legacyOperation(t, d, (*op).queueClaim, args{"project": "a", "batch": fmt.Sprint(batch)})
			case 2:
				// Complete a random running session and trigger agent.finished.
				f.mu.Lock()
				var running []int
				for i, s := range f.sessions {
					if s.State == "working" {
						running = append(running, i)
					}
				}
				var mach, sid string
				if len(running) > 0 {
					idx := running[rng.Intn(len(running))]
					f.sessions[idx].State = "idle"
					mach, sid = f.sessions[idx].Machine, f.sessions[idx].ID
					if f.replies == nil {
						f.replies = map[string]string{}
					}
					f.replies[mach+"/"+sid] = "done"
				}
				f.mu.Unlock()
				if sid != "" {
					event(t, d, "agent.finished", args{"machine_id": mach, "session_id": sid})
				}
			case 3:
				// Complete a random queued_slot work-queue item directly, then drain.
				cur := d.state.For("a")
				var target string
				for _, q := range cur.WorkQueue {
					if q != nil && q.Status == "queued_slot" {
						target = q.ID
						break
					}
				}
				if target != "" {
					_, _ = legacyOperation(t, d, (*op).queueComplete, args{"project": "a", "item": target, "output": "manual"})
				}
				_, _ = legacyOperation(t, d, (*op).releaseATCWaiter, args{"project": "a"})
			}
			checkInvariants(fmt.Sprintf("step-%d", step))
		}
	}
}
