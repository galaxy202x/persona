package resident_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/resident"
	"pgregory.net/rapid"
)

func TestNextMetricsEpochMonotonicAcrossConnections(t *testing.T) {
	var nilRes *resident.Resident
	if got := nilRes.NextMetricsEpoch(); got != 1 {
		t.Fatalf("nil Resident.NextMetricsEpoch() = %d, want 1", got)
	}
	r := resident.New("")
	for want := uint64(1); want <= 5; want++ {
		if got := r.NextMetricsEpoch(); got != want {
			t.Fatalf("NextMetricsEpoch() = %d, want %d", got, want)
		}
	}
}

func TestStateDirtyLifecycleVersionFenceAndBoundedCap(t *testing.T) {
	sd := resident.NewStateDirty()
	if got := sd.ConnEpoch(); got != 1 {
		t.Fatalf("initial ConnEpoch() = %d, want 1", got)
	}
	if got := sd.NextConnEpoch(); got != 1 {
		t.Fatalf("first NextConnEpoch() = %d, want 1", got)
	}
	if got := sd.NextConnEpoch(); got != 2 {
		t.Fatalf("second NextConnEpoch() = %d, want 2", got)
	}

	v1 := sd.Record("s1", []byte(`{"launcher":"claude","cwd":"/a"}`))
	v2 := sd.Record("s1", []byte(`{"launcher":"claude","cwd":"/b"}`))
	if v2 <= v1 {
		t.Fatalf("versions not monotonic: v1=%d v2=%d", v1, v2)
	}
	// Clearing an older version must not wipe a newer concurrent dirty write.
	sd.ClearClean("s1", v1)
	if !sd.MatchesVersion("s1", v2) {
		t.Fatalf("older ClearClean wiped newer version %d", v2)
	}
	// Matching version clears cleanly.
	sd.ClearClean("s1", v2)
	if snap := sd.SnapshotDirty(); len(snap) != 0 {
		t.Fatalf("SnapshotDirty after clear = %d, want 0", len(snap))
	}

	// Map stays bounded at 2048 entries, evicting oldest entries first.
	for i := 0; i < 2100; i++ {
		sd.Record(fmt.Sprintf("sess-%04d", i), []byte(`{"launcher":"claude"}`))
	}
	snap := sd.SnapshotDirty()
	if len(snap) != 2048 {
		t.Fatalf("bounded dirty map len = %d, want 2048", len(snap))
	}
	if snap[0].Session() != "sess-0052" || snap[len(snap)-1].Session() != "sess-2099" {
		t.Fatalf("eviction order = [%s .. %s], want [sess-0052 .. sess-2099]", snap[0].Session(), snap[len(snap)-1].Session())
	}
}

func TestStateDirtyReconcileStatesAndClaudeDirs(t *testing.T) {
	type sampleState struct {
		Launcher  string    `json:"launcher"`
		Cwd       string    `json:"cwd"`
		Model     string    `json:"model,omitempty"`
		IsLeader  bool      `json:"is_leader,omitempty"`
		StartedAt time.Time `json:"started_at"`
	}

	r := resident.New("")
	sd := r.StateDirty()
	sd.NextConnEpoch()

	loc := time.FixedZone("UTC+8", 8*3600)
	t0 := time.Date(2026, 12, 19, 22, 0, 0, 123456789, loc)
	// s1 matches remote (ignoring node-only IsLeader and UTC/microsecond normalization).
	resident.RecordState(sd, "s1", sampleState{Launcher: "claude", Cwd: "/a", IsLeader: true, StartedAt: t0})
	// s2 is missing on remote (dropped due to DB timeout).
	v2 := resident.RecordState(sd, "s2", sampleState{Launcher: "codex", Cwd: "/b", Model: "gpt-5"})
	// s3 diverged (remote still has older model).
	v3 := resident.RecordState(sd, "s3", sampleState{Launcher: "claude", Cwd: "/c", Model: "opus"})

	remote := map[string]sampleState{
		"s1": {Launcher: "claude", Cwd: "/a", StartedAt: t0.UTC().Truncate(time.Microsecond)},
		"s3": {Launcher: "claude", Cwd: "/c", Model: "sonnet"},
	}
	mem := map[string]sampleState{}
	merge := func(src map[string]sampleState) {
		for id, v := range src {
			if _, exists := mem[id]; !exists {
				mem[id] = v
			}
		}
	}
	var resent []string
	var vers []uint64
	resident.ReconcileMerged(sd, remote, merge,
		func(id string) (sampleState, bool, bool) {
			v, ok := mem[id]
			return v, ok, false
		},
		func(sampleState) bool { return false },
		func(id string, v sampleState, ver, epoch uint64) {
			if epoch != 1 {
				t.Errorf("unexpected epoch=%d for %s", epoch, id)
			}
			resent = append(resent, id+":"+v.Model)
			vers = append(vers, ver)
		},
	)
	if !slices.Equal(resent, []string{"s2:gpt-5", "s3:opus"}) {
		t.Fatalf("resent = %v, want [s2:gpt-5 s3:opus]", resent)
	}
	if !slices.Equal(vers, []uint64{v2, v3}) {
		t.Fatalf("vers = %v, want [%d %d]", vers, v2, v3)
	}
	// s1 was cleared, s2 and s3 remain dirty until a subsequent state.load confirms them.
	if rem := sd.SnapshotDirty(); len(rem) != 2 || rem[0].Session() != "s2" || rem[1].Session() != "s3" {
		t.Fatalf("remaining dirty = %d, want [s2 s3]", len(rem))
	}

	// Claude dirs missing on manager are reported back across reconnects.
	sd.RecordFoundClaudeDirs([]string{"/home/me/.claude-work", "/home/me/.claude-alt", "/home/me/.claude-work"})
	missing := sd.MissingClaudeDirs([]string{"/home/me/.claude-work"})
	if !slices.Equal(missing, []string{"/home/me/.claude-alt"}) {
		t.Fatalf("MissingClaudeDirs = %v, want [/home/me/.claude-alt]", missing)
	}
}

// TestStateDirtyTwoGenerationReconnectFreshNode2 exercises a real L1/L2 reconnect where Node_2
// starts with a fresh empty stateFile sharing Node_1's *resident.Resident across all 5 scenarios
// plus transient keys and the 60-day remote filter cap.
func TestStateDirtyTwoGenerationReconnectFreshNode2(t *testing.T) {
	type fullState struct {
		Launcher          string    `json:"launcher"`
		Cwd               string    `json:"cwd"`
		Model             string    `json:"model,omitempty"`
		StartedAt         time.Time `json:"started_at"`
		CreationID        string    `json:"creation_id,omitempty"`
		StopCause         string    `json:"stop_cause,omitempty"`
		SegmentInputs     []string  `json:"segment_inputs,omitempty"`
		Guest             []string  `json:"guest"`
		GuestKind         string    `json:"guest_kind,omitempty"`
		CodexStartTier    string    `json:"codex_start_tier,omitempty"`
		DesktopImportPlan bool      `json:"desktop_import_plan,omitempty"`
		GuestWebRead      *bool     `json:"guest_web_read,omitempty"`
	}

	// Faithful model of node.stateFile.merge (revocation latches + monotonic SegmentInputs).
	type fakeStateFile struct {
		sessions      map[string]fullState
		revokedGuests map[string]bool
	}
	newFakeState := func() *fakeStateFile {
		return &fakeStateFile{sessions: map[string]fullState{}, revokedGuests: map[string]bool{}}
	}
	mergeInto := func(sf *fakeStateFile) func(map[string]fullState) {
		return func(src map[string]fullState) {
			for id, v := range src {
				if sf.revokedGuests[id] {
					continue
				}
				cur, ok := sf.sessions[id]
				if !ok {
					if v.Guest != nil && len(v.Guest) == 0 {
						sf.revokedGuests[id] = true
					}
					sf.sessions[id] = v
					continue
				}
				for _, seg := range v.SegmentInputs {
					if !slices.Contains(cur.SegmentInputs, seg) {
						cur.SegmentInputs = append(cur.SegmentInputs, seg)
					}
				}
				if v.Guest != nil && len(v.Guest) == 0 {
					cur.Guest = []string{}
					cur.GuestKind = "revoked"
					sf.revokedGuests[id] = true
				}
				sf.sessions[id] = cur
			}
		}
	}

	res := resident.New("")
	sd := res.StateDirty()
	sd.NextConnEpoch()
	now := time.Now().UTC().Truncate(time.Second)
	webRead := true

	// --- Generation 1 (Node_1): writes drop during transient Postgres stall ---
	// (a) Dropped brand-new session (missing from Hub state.load).
	resident.RecordState(sd, "s-new-dropped", fullState{Launcher: "claude", Cwd: "/new", Model: "opus", StartedAt: now})
	// (b) Dropped field update (Node_1 wrote Model="opus", Hub still has "sonnet" + monotonic SegmentInputs).
	resident.RecordState(sd, "s-updated-merged", fullState{Launcher: "claude", Cwd: "/upd", Model: "opus", StartedAt: now})
	// (c) Dropped local guest revocation tombstone (Hub still has active Guest=["Read"]).
	resident.RecordState(sd, "g-local-revoked", fullState{Launcher: "claude", Cwd: "/g-loc", StartedAt: now, Guest: []string{}, GuestKind: "meeting"})
	// (d) Deleted non-guest session (Node_1 called stateFile.delete -> onDelete -> ClearClean).
	resident.RecordState(sd, "s-deleted", fullState{Launcher: "claude", Cwd: "/del", StartedAt: now})
	sd.ClearClean("s-deleted", 0)
	// (e) Remote-revoked guest (Node_1 had dirty active Guest=["Read"], Hub revoked it to Guest=[]).
	resident.RecordState(sd, "g-remote-revoked", fullState{Launcher: "claude", Cwd: "/g-rem", StartedAt: now, Guest: []string{"Read"}})
	// Transient-only keys match remote and clear cleanly.
	resident.RecordState(sd, "s-transient", fullState{
		Launcher: "codex", Cwd: "/t", StartedAt: now,
		CodexStartTier: "pro", DesktopImportPlan: true, GuestWebRead: &webRead,
	})
	// >60d omitted session resyncs at most once across reconnects.
	resident.RecordState(sd, "s-aged-65d", fullState{Launcher: "claude", Cwd: "/old", StartedAt: now.Add(-65 * 24 * time.Hour)})

	// --- Generation 2 (Node_2): fresh EMPTY stateFile sharing the SAME *resident.Resident ---
	sd.NextConnEpoch()
	node2 := newFakeState()
	remote := map[string]fullState{
		"s-updated-merged": {Launcher: "claude", Cwd: "/upd", Model: "sonnet", StartedAt: now, SegmentInputs: []string{"hub-in"}},
		"g-local-revoked":  {Launcher: "claude", Cwd: "/g-loc", StartedAt: now, Guest: []string{"Read"}},
		"g-remote-revoked": {Launcher: "claude", Cwd: "/g-rem", StartedAt: now, Guest: []string{}, GuestKind: "revoked"},
		"s-transient":      {Launcher: "codex", Cwd: "/t", StartedAt: now, DesktopImportPlan: true},
	}

	pushed := map[string]fullState{}
	var pushOrder []string
	resident.ReconcileMerged(sd, remote, mergeInto(node2),
		func(id string) (fullState, bool, bool) {
			v, ok := node2.sessions[id]
			return v, ok, node2.revokedGuests[id]
		},
		func(v fullState) bool { return v.Guest != nil && len(v.Guest) == 0 },
		func(id string, v fullState, _, epoch uint64) {
			if epoch != 2 {
				t.Errorf("Node_2 push epoch = %d, want 2", epoch)
			}
			pushOrder = append(pushOrder, id)
			pushed[id] = v
		},
	)

	// Verify exact push set on fresh Node_2 reconnect.
	wantPushed := []string{"s-new-dropped", "s-updated-merged", "g-local-revoked", "s-aged-65d"}
	if !slices.Equal(pushOrder, wantPushed) {
		t.Fatalf("Node_2 pushed = %v, want %v", pushOrder, wantPushed)
	}
	// (a) Dropped new session restored into Node_2 memory AND resent.
	if got, ok := node2.sessions["s-new-dropped"]; !ok || got.Model != "opus" {
		t.Fatalf("(a) s-new-dropped missing or wrong in Node_2: ok=%v %+v", ok, got)
	}
	// (b) Dropped Model="opus" AND Hub monotonic SegmentInputs BOTH preserved in Node_2 AND resent.
	if got := node2.sessions["s-updated-merged"]; got.Model != "opus" || !slices.Equal(got.SegmentInputs, []string{"hub-in"}) {
		t.Fatalf("(b) s-updated-merged in Node_2 = %+v, want Model=opus + SegmentInputs=[hub-in]", got)
	}
	if got := pushed["s-updated-merged"]; got.Model != "opus" || !slices.Equal(got.SegmentInputs, []string{"hub-in"}) {
		t.Fatalf("(b) s-updated-merged pushed = %+v, want Model=opus + SegmentInputs=[hub-in]", got)
	}
	// (c) Dropped local guest revocation latched in Node_2 AND fail-closed tombstone resent.
	if !node2.revokedGuests["g-local-revoked"] || len(node2.sessions["g-local-revoked"].Guest) != 0 {
		t.Fatalf("(c) g-local-revoked was un-revoked in Node_2: revoked=%v state=%+v", node2.revokedGuests["g-local-revoked"], node2.sessions["g-local-revoked"])
	}
	if p := pushed["g-local-revoked"]; p.Guest == nil || len(p.Guest) != 0 {
		t.Fatalf("(c) g-local-revoked pushed non-tombstone: %+v", p)
	}
	// (d) Deleted non-guest session NOT resurrected in Node_2.
	if _, exists := node2.sessions["s-deleted"]; exists {
		t.Fatal("(d) deleted non-guest session s-deleted resurrected in Node_2")
	}
	// (e) Remote-revoked guest latched revoked in Node_2, NEVER un-revoked.
	if !node2.revokedGuests["g-remote-revoked"] || len(node2.sessions["g-remote-revoked"].Guest) != 0 {
		t.Fatalf("(e) g-remote-revoked un-revoked in Node_2: revoked=%v state=%+v", node2.revokedGuests["g-remote-revoked"], node2.sessions["g-remote-revoked"])
	}

	// --- Generation 3 (Node_3): >60d omitted session must NOT loop endlessly ---
	sd.NextConnEpoch()
	node3 := newFakeState()
	pushOrder = nil
	resident.ReconcileMerged(sd, remote, mergeInto(node3),
		func(id string) (fullState, bool, bool) {
			v, ok := node3.sessions[id]
			return v, ok, node3.revokedGuests[id]
		},
		func(v fullState) bool { return v.Guest != nil && len(v.Guest) == 0 },
		func(id string, _ fullState, _, _ uint64) { pushOrder = append(pushOrder, id) },
	)
	if slices.Contains(pushOrder, "s-aged-65d") {
		t.Fatalf("aged >60d session kept resyncing on Node_3: %v", pushOrder)
	}
}

func TestRestartFieldsReconcileAfterLostWrite(t *testing.T) {
	for _, tc := range []struct{ key, saved, local string }{
		{"is_main", "true", "false"},
		{"plan_then", `"default"`, `""`},
		{"task_execution", "true", "false"},
		{"desktop_import_plan", "true", "false"},
		{"retired_at_epoch", "1", "10"},
		{"min_segment_epoch", "2", "20"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			sd := resident.NewStateDirty()
			snapshot := func(value string) []byte {
				return []byte(fmt.Sprintf(`{%q:%s}`, tc.key, value))
			}
			stored, local := snapshot(tc.saved), snapshot(tc.local)
			for _, pair := range []struct{ pending, remote []byte }{{stored, []byte("{}")}, {local, stored}} {
				sd.Record("s", pair.pending)
				for i, remote := range [][]byte{pair.remote, pair.remote, pair.pending} {
					sd.NextConnEpoch()
					resend := sd.ReconcileRemote(map[string][]byte{"s": remote})
					if i < 2 {
						if len(resend) != 1 || string(resend[0].Payload()) != string(pair.pending) {
							t.Fatalf("reconnect %d: expected resend of %s against %s", i+1, pair.pending, remote)
						}
					} else if len(resend) != 0 || len(sd.SnapshotDirty()) != 0 {
						t.Fatalf("matching load did not confirm %s", pair.pending)
					}
				}
			}
		})
	}
}

func TestStateMatchesRemoteTracksRouterFieldsAsDurable(t *testing.T) {
	local := []byte(`{"launcher":"opencode","cwd":"/a","session_profile":"router","system_prompt":"Route only.","router_preassigned_id":"pre-1"}`)
	remoteMissing := []byte(`{"launcher":"opencode","cwd":"/a"}`)
	if resident.StateMatchesRemote(local, remoteMissing) {
		t.Fatal("StateMatchesRemote ignored missing durable router fields")
	}
	remoteFull := []byte(`{"launcher":"opencode","cwd":"/a","session_profile":"router","system_prompt":"Route only.","router_preassigned_id":"pre-1"}`)
	if !resident.StateMatchesRemote(local, remoteFull) {
		t.Fatal("StateMatchesRemote rejected identical durable router state")
	}
}

type readonlySnapshot struct {
	Model    string `json:"model"`
	Dispatch bool   `json:"dispatch_readonly,omitempty"`
	Runtime  string `json:"enforce_readonly_runtime,omitempty"`
	Sandbox  bool   `json:"enforce_readonly_os_sandbox,omitempty"`
}

// Each connection starts with empty memory. Only the pending record and the manager's reply survive.
func reconnectReadonly(sd *resident.StateDirty, remote readonlySnapshot, send func(readonlySnapshot)) readonlySnapshot {
	sd.NextConnEpoch()
	var cur readonlySnapshot
	resident.ReconcileMerged(sd, map[string]readonlySnapshot{"s": remote},
		func(rows map[string]readonlySnapshot) {
			if cur == (readonlySnapshot{}) {
				cur = rows["s"]
			}
		},
		func(string) (readonlySnapshot, bool, bool) { return cur, cur != (readonlySnapshot{}), false },
		func(readonlySnapshot) bool { return false },
		func(_ string, v readonlySnapshot, _, _ uint64) { send(v) })
	return cur
}

func TestReadonlyReconcileAfterLostWrite(t *testing.T) {
	sd := resident.NewStateDirty()
	local := readonlySnapshot{Model: "m", Dispatch: true, Runtime: "agy", Sandbox: true}
	stored := readonlySnapshot{Model: "m"}
	resident.RecordState(sd, "s", local)
	for i, want := range []struct{ sends, pending int }{{1, 1}, {1, 1}, {0, 0}} {
		var sends []readonlySnapshot
		cur := reconnectReadonly(sd, stored, func(v readonlySnapshot) {
			sends = append(sends, v)
			if i == 1 { // The first notification was lost. Only the next connection's write reaches storage.
				stored = v
			}
		})
		if cur != local || len(sends) != want.sends || (want.sends > 0 && sends[0] != local) {
			t.Fatalf("reconnect %d: restored %+v, sent %+v, want %+v and %d sends", i+1, cur, sends, local, want.sends)
		}
		if pending := len(sd.SnapshotDirty()); pending != want.pending {
			t.Fatalf("reconnect %d: %d pending records, expected confirmation on the third load", i+1, pending)
		}
	}
}

func TestReadonlyReconcile(t *testing.T) {
	for name, local := range map[string]readonlySnapshot{
		"builtin":  {Model: "m", Dispatch: true},
		"external": {Model: "m", Dispatch: true, Runtime: "agy", Sandbox: true},
	} {
		t.Run(name, func(t *testing.T) {
			rapid.Check(t, func(t *rapid.T) {
				sd := resident.NewStateDirty()
				reconnect := func(remote readonlySnapshot, want int) {
					t.Helper()
					var sends []readonlySnapshot
					cur := reconnectReadonly(sd, remote, func(v readonlySnapshot) { sends = append(sends, v) })
					if cur != local || len(sends) != want || (want > 0 && sends[0] != local) {
						t.Fatalf("remote %+v: restored %+v, sent %+v, want %+v and %d sends", remote, cur, sends, local, want)
					}
				}
				legacy := readonlySnapshot{Model: "m"}
				for range rapid.IntRange(2, 5).Draw(t, "versions") {
					resident.RecordState(sd, "s", local)
					reconnect(legacy, 1)
					reconnect(legacy, 1)
					reconnect(legacy, 1)
					for range rapid.IntRange(1, 5).Draw(t, "reconnects") {
						switch rapid.IntRange(0, 2).Draw(t, "snapshot") {
						case 0:
							reconnect(legacy, 1)
						case 1:
							reconnect(readonlySnapshot{Model: "older"}, 1) // unrelated differences must still be sent
						case 2:
							reconnect(readonlySnapshot{Model: "m", Runtime: "other"}, 1) // a conflicting binding is not an omission
						}
					}
				}
				reconnect(local, 0)
				if len(sd.SnapshotDirty()) != 0 {
					t.Fatal("the stored read-only state was not acknowledged")
				}
			})
		})
	}
}
