package db

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func clearStartUnknownOverride(s NodeSession) NodeSession {
	s.startUnknownOverride = nil
	return s
}

func sessionProjectionJSON(t *testing.T, s NodeSession) []byte {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestMergeNodeSession(t *testing.T) {
	start := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	later := start.Add(time.Minute)

	base := func() NodeSession {
		return NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start}
	}
	first := base()
	first.CreationID = "creation-1"
	first.Incarnation = "incarnation-1"
	first.LaunchTranscript = "transcript-1"
	first.ParentSessionID = "parent-session-1"
	first.ParentMachineID = "parent-machine-1"
	first.SubagentOrigin = "origin-1"
	first.SegmentOperation = "segment-op-1"
	first.StartOpID = "start-op-1"
	second := base()
	second.CreationID = "creation-2"
	second.Incarnation = "incarnation-2"
	second.LaunchTranscript = "transcript-2"
	second.ParentSessionID = "parent-session-2"
	second.ParentMachineID = "parent-machine-2"
	second.SubagentOrigin = "origin-2"
	second.SegmentOperation = "segment-op-2"
	second.StartOpID = "start-op-2"
	second.Launcher = "launcher-2"
	second.Cwd = "/cwd-2"

	cases := []struct {
		name         string
		older, newer NodeSession
		want         NodeSession
	}{
		{
			name:  "first nonempty keeps older",
			older: first,
			newer: second,
			want: func() NodeSession {
				w := first
				w.Launcher, w.Cwd = second.Launcher, second.Cwd
				w.startUnknownOverride = nil
				return w
			}(),
		},
		{
			name:  "first nonempty takes newer when older empty",
			older: NodeSession{},
			newer: second,
			want: func() NodeSession {
				w := second
				w.startUnknownOverride = nil
				return w
			}(),
		},
		{
			name: "or latches keep true",
			older: func() NodeSession {
				s := base()
				s.RemoteAgent, s.RuntimeAssistant, s.IsSubagent = true, true, true
				return s
			}(),
			newer: base(),
			want: func() NodeSession {
				s := base()
				s.RemoteAgent, s.RuntimeAssistant, s.IsSubagent = true, true, true
				return s
			}(),
		},
		{
			name:  "external resume is first write",
			older: func() NodeSession { s := base(); s.ExternalResume = false; return s }(),
			newer: func() NodeSession { s := base(); s.ExternalResume = true; return s }(),
			want:  base(),
		},
		{
			name:  "ran_at moves forward only",
			older: func() NodeSession { s := base(); s.RanAt = 10; return s }(),
			newer: func() NodeSession { s := base(); s.RanAt = 5; return s }(),
			want:  func() NodeSession { s := base(); s.RanAt = 10; return s }(),
		},
		{
			name:  "user stop wins a timestamp tie",
			older: func() NodeSession { s := base(); s.StopCause, s.StopCauseAt = proto.StopUser, 5; return s }(),
			newer: func() NodeSession { s := base(); s.StopCause, s.StopCauseAt = proto.StopIdle, 5; return s }(),
			want:  func() NodeSession { s := base(); s.StopCause, s.StopCauseAt = proto.StopUser, 5; return s }(),
		},
		{
			name:  "automatic compacts nil keeps older and explicit empty replaces",
			older: func() NodeSession { s := base(); s.AutomaticCompacts = json.RawMessage(`[{"keep":true}]`); return s }(),
			newer: base(),
			want:  func() NodeSession { s := base(); s.AutomaticCompacts = json.RawMessage(`[{"keep":true}]`); return s }(),
		},
		{
			name:  "tasks explicit overwrite",
			older: func() NodeSession { s := base(); s.Tasks = []string{"old"}; return s }(),
			newer: base(),
			want:  base(),
		},
		{
			name:  "started_at keeps first nonzero",
			older: func() NodeSession { s := base(); s.StartedAt = start; return s }(),
			newer: func() NodeSession { s := base(); s.StartedAt = time.Time{}; return s }(),
			want:  base(),
		},
		{
			name:  "started_at takes newer nonzero",
			older: func() NodeSession { s := base(); s.StartedAt = time.Time{}; return s }(),
			newer: func() NodeSession { s := base(); s.StartedAt = later; return s }(),
			want:  func() NodeSession { s := base(); s.StartedAt = later; return s }(),
		},
		{
			name:  "external resume true sticks",
			older: func() NodeSession { s := base(); s.ExternalResume = true; return s }(),
			newer: func() NodeSession { s := base(); s.ExternalResume = false; return s }(),
			want:  func() NodeSession { s := base(); s.ExternalResume = true; return s }(),
		},
		{
			name:  "automatic compacts explicit empty replaces",
			older: func() NodeSession { s := base(); s.AutomaticCompacts = json.RawMessage(`[{"keep":true}]`); return s }(),
			newer: func() NodeSession { s := base(); s.AutomaticCompacts = json.RawMessage(`[]`); return s }(),
			want:  func() NodeSession { s := base(); s.AutomaticCompacts = json.RawMessage(`[]`); return s }(),
		},
		{
			name:  "stop newer timestamp wins",
			older: func() NodeSession { s := base(); s.StopCause, s.StopCauseAt = proto.StopUser, 5; return s }(),
			newer: func() NodeSession { s := base(); s.StopCause, s.StopCauseAt = proto.StopIdle, 6; return s }(),
			want:  func() NodeSession { s := base(); s.StopCause, s.StopCauseAt = proto.StopIdle, 6; return s }(),
		},
		{
			name:  "ran_at newer wins",
			older: func() NodeSession { s := base(); s.RanAt = 5; return s }(),
			newer: func() NodeSession { s := base(); s.RanAt = 10; return s }(),
			want:  func() NodeSession { s := base(); s.RanAt = 10; return s }(),
		},
		{
			name: "revoked guest latches empty tools and clears guest_room_id",
			older: func() NodeSession {
				s := base()
				s.Guest = []string{}
				s.GuestKind = "meeting"
				return s
			}(),
			newer: func() NodeSession {
				s := base()
				s.Guest = []string{"meeting_say"}
				s.GuestKind = "meeting"
				s.GuestRoomID = "room-stale"
				return s
			}(),
			want: func() NodeSession {
				s := base()
				s.Guest = []string{}
				s.GuestKind = "meeting"
				s.GuestRoomID = ""
				s.RevokedGuestRoomID = "room-stale"
				return s
			}(),
		},
		{
			name: "incoming guest revocation clears guest_room_id and defaults guest_kind",
			older: func() NodeSession {
				s := base()
				s.Guest = []string{"agent_read"}
				s.GuestRoomID = "room-old"
				return s
			}(),
			newer: func() NodeSession {
				s := base()
				s.Guest = []string{}
				s.GuestRoomID = "room-new"
				return s
			}(),
			want: func() NodeSession {
				s := base()
				s.Guest = []string{}
				s.GuestKind = "revoked"
				s.GuestRoomID = ""
				s.RevokedGuestRoomID = "room-old"
				return s
			}(),
		},
		{
			name: "active guest preserves allowlist and guest_room_id when omitted",
			older: func() NodeSession {
				s := base()
				s.Guest = []string{"meeting_say"}
				s.GuestKind = "meeting"
				s.GuestRoomID = "room-keep"
				return s
			}(),
			newer: base(),
			want: func() NodeSession {
				s := base()
				s.Guest = []string{"meeting_say"}
				s.GuestKind = "meeting"
				s.GuestRoomID = "room-keep"
				return s
			}(),
		},
		{
			name: "revoked guest preserves older GuestRoomID over newer RevokedGuestRoomID",
			older: func() NodeSession {
				s := base()
				s.Guest = []string{}
				s.GuestRoomID = "room-old"
				return s
			}(),
			newer: func() NodeSession {
				s := base()
				s.Guest = []string{}
				s.RevokedGuestRoomID = "room-new"
				return s
			}(),
			want: func() NodeSession {
				s := base()
				s.Guest = []string{}
				s.GuestKind = "revoked"
				s.GuestRoomID = ""
				s.RevokedGuestRoomID = "room-old"
				return s
			}(),
		},
		{
			name: "revoked sentinel does not clobber specific GuestKind",
			older: func() NodeSession {
				s := base()
				s.Guest = []string{"meeting_say"}
				s.GuestKind = "meeting"
				s.GuestRoomID = "room-real"
				return s
			}(),
			newer: func() NodeSession {
				s := base()
				s.Guest = []string{}
				s.GuestKind = "revoked"
				s.RevokedGuestRoomID = "room-stale"
				return s
			}(),
			want: func() NodeSession {
				s := base()
				s.Guest = []string{}
				s.GuestKind = "meeting"
				s.GuestRoomID = ""
				s.RevokedGuestRoomID = "room-real"
				return s
			}(),
		},
		{
			name: "newer record owns segment_retired so rollback restore clears it",
			older: func() NodeSession {
				s := base()
				s.SegmentOperation = "op-1"
				s.SegmentRetired = true
				return s
			}(),
			newer: func() NodeSession {
				s := base()
				s.SegmentRetired = false
				return s
			}(),
			want: func() NodeSession {
				s := base()
				s.SegmentOperation = "op-1"
				s.SegmentRetired = false
				return s
			}(),
		},
		{
			name: "newer record owns the pending compaction checkpoint, an empty one clears it",
			older: func() NodeSession {
				s := base()
				s.RecoveryPending = "checkpoint-1"
				s.RecoveryHookPending = true
				return s
			}(),
			newer: base(),
			want:  base(),
		},
		{
			name: "active guest keeps first GuestRoomID and specific GuestKind sticky",
			older: func() NodeSession {
				s := base()
				s.Guest = []string{"meeting_say"}
				s.GuestKind = "meeting"
				s.GuestRoomID = "room-first"
				return s
			}(),
			newer: func() NodeSession {
				s := base()
				s.Guest = []string{"meeting_say"}
				s.GuestKind = "revoked"
				s.GuestRoomID = "room-second"
				return s
			}(),
			want: func() NodeSession {
				s := base()
				s.Guest = []string{"meeting_say"}
				s.GuestKind = "meeting"
				s.GuestRoomID = "room-first"
				return s
			}(),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.newer
			MergeNodeSession(&got, tc.older)
			if !reflect.DeepEqual(clearStartUnknownOverride(got), tc.want) {
				t.Fatalf("merged = %+v, want %+v", clearStartUnknownOverride(got), tc.want)
			}
			replayed := tc.newer
			MergeNodeSession(&replayed, got)
			if !reflect.DeepEqual(replayed, got) {
				t.Fatalf("replaying newer changed the merge: got %+v, want %+v", replayed, got)
			}
		})
	}
}

func TestMergeNodeSegmentInputs(t *testing.T) {
	olderMany := make([]string, maxNodeSegmentInputs)
	newerMany := make([]string, maxNodeSegmentInputs)
	for i := range olderMany {
		olderMany[i] = fmt.Sprintf("older-%03d", i)
		newerMany[i] = fmt.Sprintf("newer-%03d", i)
	}
	cases := []struct {
		name         string
		older, newer []string
		want         []string
	}{
		{"newer duplicate moves to end", []string{"x", "y"}, []string{"y", "x"}, []string{"y", "x"}},
		{"union keeps chronological order", []string{"a", "b"}, []string{"b", "c"}, []string{"a", "b", "c"}},
		{"within snapshot first duplicate wins", []string{"a", "a", "b"}, []string{"b", "c", "c"}, []string{"a", "b", "c"}},
		{"both empty", nil, nil, nil},
		{"bounded latest 64", olderMany, newerMany, newerMany},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := mergeSegmentInputs(tc.older, tc.newer)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("mergeSegmentInputs(%v, %v) = %v, want %v", tc.older, tc.newer, got, tc.want)
			}
			if replayed := mergeSegmentInputs(got, tc.newer); !reflect.DeepEqual(replayed, got) {
				t.Fatalf("replaying newer receipts = %v, want %v", replayed, got)
			}
		})
	}
}

func TestNodeSessionMergeProjectionParity(t *testing.T) {
	d, ctx := open(t), t.Context()
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	put := func(machine string, s NodeSession) {
		t.Helper()
		if err := d.PutNodeSession(ctx, machine, "s", s); err != nil {
			t.Fatal(err)
		}
	}
	read := func(machine string) NodeSession {
		t.Helper()
		rows, err := d.NodeSessions(ctx, machine)
		if err != nil {
			t.Fatal(err)
		}
		row, ok := rows["s"]
		if !ok {
			t.Fatalf("machine %q missing session row", machine)
		}
		return row
	}
	compareJSON := func(t *testing.T, seq, merged NodeSession) {
		t.Helper()
		a, b := sessionProjectionJSON(t, seq), sessionProjectionJSON(t, merged)
		if !bytes.Equal(a, b) {
			t.Fatalf("sequential projection %s != merged projection %s", a, b)
		}
	}

	stickyOlder := NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start,
		CreationID: "creation-1", Incarnation: "incarnation-1", LaunchTranscript: "transcript-1",
		ParentSessionID: "parent-1", ParentMachineID: "machine-1", SubagentOrigin: "origin-1",
		SegmentOperation: "segment-op-1", StartOpID: "start-op-1"}
	stickyNewer := stickyOlder
	stickyNewer.CreationID = "creation-2"
	stickyNewer.Incarnation = "incarnation-2"
	stickyNewer.LaunchTranscript = "transcript-2"
	stickyNewer.ParentSessionID = "parent-2"
	stickyNewer.ParentMachineID = "machine-2"
	stickyNewer.SubagentOrigin = "origin-2"
	stickyNewer.SegmentOperation = "segment-op-2"
	stickyNewer.StartOpID = "start-op-2"
	stickyNewer.Launcher = "launcher-2"
	stickyNewer.Cwd = "/cwd-2"

	cases := []struct {
		name         string
		older, newer NodeSession
		compare      func(*testing.T, NodeSession, NodeSession)
	}{
		{"sticky strings keep older", stickyOlder, stickyNewer, compareJSON},
		{"or latches", NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, RemoteAgent: true, RuntimeAssistant: true, IsSubagent: true},
			NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start}, compareJSON},
		{"external resume first write", NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, ExternalResume: false},
			NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, ExternalResume: true}, compareJSON},
		{"external resume true first", NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, ExternalResume: true},
			NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, ExternalResume: false}, compareJSON},
		{"ran_at max", NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, RanAt: 10},
			NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, RanAt: 5}, compareJSON},
		{"stop tie user", NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, StopCause: proto.StopUser, StopCauseAt: 5},
			NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, StopCause: proto.StopIdle, StopCauseAt: 5}, compareJSON},
		{"automatic compacts nil keeps older", NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, AutomaticCompacts: json.RawMessage(`[{"keep":true}]`)},
			NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start}, compareJSON},
		{"automatic compacts explicit empty replaces", NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, AutomaticCompacts: json.RawMessage(`[{"keep":true}]`)},
			NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, AutomaticCompacts: json.RawMessage(`[]`)}, compareJSON},
		{"segment inputs cross snapshot", NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, SegmentInputs: []string{"x", "y"}},
			NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, SegmentInputs: []string{"y", "x"}}, compareJSON},
		{"segment retired latest wins", NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, SegmentRetired: true},
			NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, SegmentRetired: false}, compareJSON},
		{"tasks explicit overwrite", NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, Tasks: []string{"old"}},
			NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start}, compareJSON},
		{"content taint set newest wins", NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start},
			NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, ContentTaint: proto.NewContentTaint(proto.TaintSourceInbox, "inbox:9", "lin-9", 3, true, start)}, compareJSON},
		{"content taint explicit clear newest wins", NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, ContentTaint: proto.NewContentTaint(proto.TaintSourceInbox, "inbox:9", "lin-9", 3, true, start)},
			NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, ContentTaint: nil}, compareJSON},
		{"content taint inactive struct normalizes to nil", NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, ContentTaint: proto.NewContentTaint(proto.TaintSourceInbox, "inbox:9", "lin-9", 3, true, start)},
			NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, ContentTaint: &proto.ContentTaint{}}, compareJSON},
		{"started_at keeps older", NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start},
			NodeSession{Launcher: "launcher", Cwd: "/cwd"}, compareJSON},
		{"legacy observation unknown start", NodeSession{Launcher: "launcher", Cwd: "/cwd", UltracodeProcess: json.RawMessage(`{}`)},
			NodeSession{Launcher: "launcher", Cwd: "/cwd"}, compareJSON},
		{"opening: lists kept from an older node's write", NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, OpeningFreeze: json.RawMessage(`{"revision":1,"tool_list":"{\"z\":1,\"a\":2}","tool_digest":"d1","skill_list":"s1"}`)},
			NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, OpeningFreeze: json.RawMessage(`{"revision":1}`)}, compareJSON},
		{"opening: lists kept while marking the refresh", NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, OpeningFreeze: json.RawMessage(`{"revision":1,"tool_list":"t1","tool_digest":"d1"}`)},
			NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, OpeningFreeze: json.RawMessage(`{"revision":1,"needs_refresh":true}`)}, compareJSON},
		{"opening: late list joins a pending refresh", NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, OpeningFreeze: json.RawMessage(`{"revision":1,"needs_refresh":true}`)},
			NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, OpeningFreeze: json.RawMessage(`{"revision":1,"tool_list":"t1","tool_digest":"d1"}`)}, compareJSON},
		{"opening: new revision drops the old lists", NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, OpeningFreeze: json.RawMessage(`{"revision":1,"needs_refresh":true,"tool_list":"t1","skill_list":"s1"}`)},
			NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, OpeningFreeze: json.RawMessage(`{"revision":2}`)}, compareJSON},
		{"opening: late write of the old revision", NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, OpeningFreeze: json.RawMessage(`{"revision":2,"tool_list":"t2"}`)},
			NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, OpeningFreeze: json.RawMessage(`{"revision":1,"tool_list":"t1","skill_list":"s1"}`)}, compareJSON},
		{"both zero generated start", NodeSession{Launcher: "launcher", Cwd: "/cwd"}, NodeSession{Launcher: "launcher", Cwd: "/cwd"},
			func(t *testing.T, seq, merged NodeSession) {
				t.Helper()
				before := time.Now().Add(-time.Minute)
				after := time.Now().Add(time.Minute)
				for name, got := range map[string]time.Time{"seq": seq.StartedAt, "merged": merged.StartedAt} {
					if got.Before(before) || got.After(after) {
						t.Fatalf("%s generated started_at %v outside wall-clock range", name, got)
					}
				}
				seq.StartedAt, merged.StartedAt = time.Time{}, time.Time{}
				compareJSON(t, seq, merged)
			}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, seed := range []string{"empty", "existing"} {
				t.Run(seed, func(t *testing.T) {
					seqMachine, mergeMachine := "seq-"+seed+"-"+tc.name, "merge-"+seed+"-"+tc.name
					compare := tc.compare
					if seed == "existing" {
						existing := NodeSession{Cwd: "/seed", Launcher: "seed", StartedAt: start, CreationID: "seed-id",
							ExternalResume: true, SegmentInputs: []string{"seed-input"}, StopCause: proto.StopIdle, StopCauseAt: 4}
						put(seqMachine, existing)
						put(mergeMachine, existing)
						compare = compareJSON
					}
					put(seqMachine, tc.older)
					put(seqMachine, tc.newer)
					merged := tc.newer
					MergeNodeSession(&merged, tc.older)
					put(mergeMachine, merged)
					compare(t, read(seqMachine), read(mergeMachine))
				})
			}
		})
	}
}

// TestNodeSessionMergeProjectionParityUnknownStartExisting seeds the UPDATE path with an unknown-start
// observation (StartedAt zero plus an UltracodeProcess, so the existing settings row already has
// started_at_unknown=true), then folds a newer complete state that carries neither a start nor a process
// payload into it. Both the sequential puts and the in-memory merge must keep the unknown start while not
// carrying the stale process payload forward.
func TestNodeSessionMergeProjectionParityUnknownStartExisting(t *testing.T) {
	d, ctx := open(t), t.Context()
	put := func(machine string, s NodeSession) {
		t.Helper()
		if err := d.PutNodeSession(ctx, machine, "s", s); err != nil {
			t.Fatal(err)
		}
	}
	read := func(machine string) NodeSession {
		t.Helper()
		rows, err := d.NodeSessions(ctx, machine)
		if err != nil {
			t.Fatal(err)
		}
		row, ok := rows["s"]
		if !ok {
			t.Fatalf("machine %q missing session row", machine)
		}
		return row
	}
	readUnknown := func(machine string) bool {
		t.Helper()
		var unknown bool
		err := d.pool.QueryRow(ctx, `SELECT COALESCE((value->>'started_at_unknown')::boolean, false)
			FROM settings WHERE key = 'node_model.' || $1 || '.s'`, machine).Scan(&unknown)
		if err != nil {
			t.Fatal(err)
		}
		return unknown
	}

	older := NodeSession{Launcher: "launcher", Cwd: "/cwd", UltracodeProcess: json.RawMessage(`{}`)}
	newer := NodeSession{Launcher: "launcher", Cwd: "/cwd"}
	for _, machine := range []string{"seq-unknown-existing", "merge-unknown-existing"} {
		put(machine, older)
		if !readUnknown(machine) {
			t.Fatalf("machine %q seed did not store started_at_unknown", machine)
		}
	}

	put("seq-unknown-existing", older)
	put("seq-unknown-existing", newer)

	merged := newer
	MergeNodeSession(&merged, older)
	if merged.startUnknownOverride == nil || !*merged.startUnknownOverride {
		t.Fatalf("MergeNodeSession did not set startUnknownOverride for an unknown-start older state: %+v", merged)
	}
	put("merge-unknown-existing", merged)

	seq := read("seq-unknown-existing")
	merge := read("merge-unknown-existing")
	if !seq.StartedAt.IsZero() || !merge.StartedAt.IsZero() {
		t.Fatalf("unknown start not preserved: seq %v, merged %v", seq.StartedAt, merge.StartedAt)
	}
	if !bytes.Equal(sessionProjectionJSON(t, seq), sessionProjectionJSON(t, merge)) {
		t.Fatalf("sequential projection %s != merged projection %s", sessionProjectionJSON(t, seq), sessionProjectionJSON(t, merge))
	}
	for _, machine := range []string{"seq-unknown-existing", "merge-unknown-existing"} {
		if !readUnknown(machine) {
			t.Fatalf("machine %q lost started_at_unknown after coalesced write", machine)
		}
	}
}

// external_resume is written on every put, so an existing settings row with false is a real recorded value, not an
// omission: the UPDATE path must keep that first false even when a later write carries true. Verify the SQL projection
// and MergeNodeSession directly, without the parity fixture's always-true existing seed.
func TestNodeSessionMergeExternalResumeFalseExistingKeepsFirstWrite(t *testing.T) {
	d, ctx := open(t), t.Context()
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	put := func(machine string, s NodeSession) {
		t.Helper()
		if err := d.PutNodeSession(ctx, machine, "s", s); err != nil {
			t.Fatal(err)
		}
	}
	read := func(machine string) NodeSession {
		t.Helper()
		rows, err := d.NodeSessions(ctx, machine)
		if err != nil {
			t.Fatal(err)
		}
		row, ok := rows["s"]
		if !ok {
			t.Fatalf("machine %q missing session row", machine)
		}
		return row
	}
	checkSettingsExternalResumeFalse := func(machine string) {
		t.Helper()
		var raw []byte
		err := d.pool.QueryRow(ctx, `SELECT value->'external_resume' FROM settings WHERE key = 'node_model.' || $1 || '.s'`, machine).Scan(&raw)
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != "false" {
			t.Fatalf("machine %q settings external_resume = %q, want the JSON boolean false", machine, raw)
		}
	}

	seed := NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, ExternalResume: false}
	for _, machine := range []string{"seq-false-existing", "merge-false-existing"} {
		put(machine, seed)
		if got := read(machine); got.ExternalResume {
			t.Fatalf("machine %q did not seed external_resume=false: %+v", machine, got)
		}
		checkSettingsExternalResumeFalse(machine)
	}

	older := NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, ExternalResume: false}
	newer := NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, ExternalResume: true}
	put("seq-false-existing", older)
	put("seq-false-existing", newer)

	merged := newer
	MergeNodeSession(&merged, older)
	if merged.ExternalResume {
		t.Fatalf("MergeNodeSession did not keep the older external_resume=false: %+v", merged)
	}
	put("merge-false-existing", merged)

	for _, machine := range []string{"seq-false-existing", "merge-false-existing"} {
		if got := read(machine); got.ExternalResume {
			t.Fatalf("machine %q overwrote the first external_resume=false: %+v", machine, got)
		}
		checkSettingsExternalResumeFalse(machine)
	}
}

// A session row can exist without its node_model settings row (an older node wrote only the row, or a settings row was
// dropped). The sticky SQL terms must then take the incoming value as if there were no existing projection.
func TestNodeSessionMergeProjectionParityWithoutSettingsRow(t *testing.T) {
	d, ctx := open(t), t.Context()
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	seed := NodeSession{Launcher: "seed", Cwd: "/seed", StartedAt: start}
	makeBare := func(machine string) {
		t.Helper()
		if err := d.PutNodeSession(ctx, machine, "s", seed); err != nil {
			t.Fatal(err)
		}
		if _, err := d.pool.Exec(ctx, `DELETE FROM settings WHERE key = 'node_model.' || $1 || '.s'`, machine); err != nil {
			t.Fatal(err)
		}
	}
	older := NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, CreationID: "creation-1", Incarnation: "incarnation-1",
		LaunchTranscript: "transcript-1", ParentSessionID: "parent-1", ParentMachineID: "machine-1",
		SubagentOrigin: "origin-1", SegmentOperation: "segment-op-1", StartOpID: "start-op-1", ExternalResume: true}
	newer := NodeSession{Launcher: "launcher", Cwd: "/cwd", StartedAt: start, ExternalResume: false}

	for _, machine := range []string{"seq-bare", "merge-bare"} {
		makeBare(machine)
	}
	if err := d.PutNodeSession(ctx, "seq-bare", "s", older); err != nil {
		t.Fatal(err)
	}
	if err := d.PutNodeSession(ctx, "seq-bare", "s", newer); err != nil {
		t.Fatal(err)
	}
	merged := newer
	MergeNodeSession(&merged, older)
	if err := d.PutNodeSession(ctx, "merge-bare", "s", merged); err != nil {
		t.Fatal(err)
	}
	seqRows, err := d.NodeSessions(ctx, "seq-bare")
	if err != nil {
		t.Fatal(err)
	}
	mergeRows, err := d.NodeSessions(ctx, "merge-bare")
	if err != nil {
		t.Fatal(err)
	}
	seqJSON := sessionProjectionJSON(t, seqRows["s"])
	mergeJSON := sessionProjectionJSON(t, mergeRows["s"])
	if !bytes.Equal(seqJSON, mergeJSON) {
		t.Fatalf("without settings row: sequential %s != merged %s", seqJSON, mergeJSON)
	}
}

func TestNodeSessionMCPPolicyPersistsAndSurvivesPartialPuts(t *testing.T) {
	d, ctx := open(t), t.Context()
	policy := json.RawMessage(`{"mode":"allowlist","servers":["tools"]}`)
	started := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	first := NodeSession{Launcher: "claude", Cwd: "/cwd", StartedAt: started, MCPPolicy: policy}
	if err := d.PutNodeSession(ctx, "mcp-policy", "s", first); err != nil {
		t.Fatal(err)
	}
	second := first
	second.Model = "model-2"
	second.MCPPolicy = nil // an older node or a partial observation omits the opaque field
	if err := d.PutNodeSession(ctx, "mcp-policy", "s", second); err != nil {
		t.Fatal(err)
	}
	rows, err := d.NodeSessions(ctx, "mcp-policy")
	if err != nil {
		t.Fatal(err)
	}
	got := rows["s"]
	var decoded struct {
		Mode    string   `json:"mode"`
		Servers []string `json:"servers"`
	}
	if err := json.Unmarshal(got.MCPPolicy, &decoded); err != nil {
		t.Fatalf("mcp_policy = %s: %v", got.MCPPolicy, err)
	}
	if decoded.Mode != "allowlist" || len(decoded.Servers) != 1 || decoded.Servers[0] != "tools" {
		t.Fatalf("persisted mcp_policy = %s, want the recorded allowlist", got.MCPPolicy)
	}
}

func TestNodeSessionMergeKeepsMCPPolicyFromOlderState(t *testing.T) {
	policy := json.RawMessage(`{"mode":"persona_only"}`)
	var newer NodeSession
	MergeNodeSession(&newer, NodeSession{MCPPolicy: policy})
	if !bytes.Equal(newer.MCPPolicy, policy) {
		t.Fatalf("merged mcp_policy = %s, want %s", newer.MCPPolicy, policy)
	}
}

func TestNodeSessionMergeProjectionParityThreePuts(t *testing.T) {
	d, ctx := open(t), t.Context()
	put := func(machine string, states ...NodeSession) {
		t.Helper()
		for _, s := range states {
			if err := d.PutNodeSession(ctx, machine, "s", s); err != nil {
				t.Fatal(err)
			}
		}
	}
	fold := func(states ...NodeSession) NodeSession {
		t.Helper()
		if len(states) == 0 {
			t.Fatal("no states to fold")
		}
		merged := states[0]
		for _, s := range states[1:] {
			MergeNodeSession(&s, merged)
			merged = s
		}
		return merged
	}
	read := func(machine string) NodeSession {
		t.Helper()
		rows, err := d.NodeSessions(ctx, machine)
		if err != nil {
			t.Fatal(err)
		}
		return rows["s"]
	}
	compare := func(t *testing.T, name string, seq, merged NodeSession) {
		t.Helper()
		if seq.StartedAt.IsZero() || merged.StartedAt.IsZero() {
			if !seq.StartedAt.IsZero() || !merged.StartedAt.IsZero() {
				t.Fatalf("%s: one projection has unknown start and the other does not: %v / %v", name, seq.StartedAt, merged.StartedAt)
			}
		} else {
			before, after := time.Now().Add(-time.Minute), time.Now().Add(time.Minute)
			for label, got := range map[string]time.Time{"seq": seq.StartedAt, "merged": merged.StartedAt} {
				if got.Before(before) || got.After(after) {
					t.Fatalf("%s: %s generated started_at %v outside wall-clock range", name, label, got)
				}
			}
			seq.StartedAt, merged.StartedAt = time.Time{}, time.Time{}
		}
		if !bytes.Equal(sessionProjectionJSON(t, seq), sessionProjectionJSON(t, merged)) {
			t.Fatalf("%s: sequential %s != twice-folded %s", name, sessionProjectionJSON(t, seq), sessionProjectionJSON(t, merged))
		}
	}

	cases := []struct {
		name                 string
		first, second, third NodeSession
	}{
		{
			name:   "observation then two omitting states keep unknown start",
			first:  NodeSession{Launcher: "launcher", Cwd: "/cwd", UltracodeProcess: json.RawMessage(`{}`)},
			second: NodeSession{Launcher: "launcher", Cwd: "/cwd"},
			third:  NodeSession{Launcher: "launcher", Cwd: "/cwd"},
		},
		{
			name:   "ordinary zero then ultracode then omitting stays known",
			first:  NodeSession{Launcher: "launcher", Cwd: "/cwd"},
			second: NodeSession{Launcher: "launcher", Cwd: "/cwd", UltracodeProcess: json.RawMessage(`{}`)},
			third:  NodeSession{Launcher: "launcher", Cwd: "/cwd"},
		},
		{
			name:   "existing active meeting room keeps room tombstone and meeting kind over coalesced revoke plus stale active update",
			first:  NodeSession{Launcher: "launcher", Cwd: "/cwd", Guest: []string{"meeting_say"}, GuestKind: "meeting", GuestRoomID: "room-real"},
			second: NodeSession{Launcher: "launcher", Cwd: "/cwd", Guest: []string{}},
			third:  NodeSession{Launcher: "launcher", Cwd: "/cwd", Guest: []string{"meeting_say"}, GuestRoomID: "room-stale"},
		},
		{
			name:   "empty db revoke with older room id beats newer revoked room id",
			first:  NodeSession{Launcher: "launcher", Cwd: "/cwd", Guest: []string{}, GuestRoomID: "room-old"},
			second: NodeSession{Launcher: "launcher", Cwd: "/cwd", Guest: []string{}, RevokedGuestRoomID: "room-new"},
			third:  NodeSession{Launcher: "launcher", Cwd: "/cwd", RanAt: 10},
		},
		{
			name:   "existing meeting kind is not clobbered by coalesced empty-kind revoke",
			first:  NodeSession{Launcher: "launcher", Cwd: "/cwd", Guest: []string{"meeting_say"}, GuestKind: "meeting", GuestRoomID: "room-real"},
			second: NodeSession{Launcher: "launcher", Cwd: "/cwd", Guest: []string{}, GuestKind: ""},
			third:  NodeSession{Launcher: "launcher", Cwd: "/cwd", RanAt: 10},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seqMachine, mergeMachine := "seq-"+tc.name, "merge-"+tc.name
			put(seqMachine, tc.first, tc.second, tc.third)
			put(mergeMachine, fold(tc.first, tc.second, tc.third))
			compare(t, tc.name, read(seqMachine), read(mergeMachine))
		})
	}
}

func TestNodeSessionCompactProfileRestart(t *testing.T) {
	d, ctx := open(t), t.Context()
	row := NodeSession{Launcher: "claude", Cwd: "/example", StartedAt: time.Now().UTC(), CompactProfile: "open_discussion", CompactInstructions: "keep sources"}
	older := row
	older.CompactProfile, older.CompactInstructions = "", ""
	for _, put := range []NodeSession{row, older} {
		if err := d.PutNodeSession(ctx, "compact", "room", put); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := d.NodeSessions(ctx, "compact")
	if err != nil {
		t.Fatal(err)
	}
	MergeNodeSession(&older, row)
	for _, v := range []NodeSession{rows["room"], older} {
		if v.CompactProfile != row.CompactProfile || v.CompactInstructions != row.CompactInstructions {
			t.Fatal("lost discussion settings")
		}
	}
	row.CompactInstructions = ""
	if err := d.PutNodeSession(ctx, "compact", "room", row); err != nil {
		t.Fatal(err)
	}
	rows, err = d.NodeSessions(ctx, "compact")
	if err != nil || rows["room"].CompactInstructions != "" {
		t.Fatal("explicit disable did not clear compact instructions", err)
	}
}

func TestNodeSessionDiscussionLedgerRestart(t *testing.T) {
	d, ctx := open(t), t.Context()
	row := NodeSession{Launcher: "claude", Cwd: "/example", StartedAt: time.Now().UTC(), CompactProfile: "open_discussion"}
	var coalesced NodeSession
	for _, ledger := range []string{"", `{"version":1,"session":"room","Question":["scope"]}`, "", `{"version":1,"session":"room","Question":["scope"],"Corrections":["updated"]}`, ""} {
		row.DiscussionLedger = ledger
		if err := d.PutNodeSession(ctx, "discussion", "room", row); err != nil {
			t.Fatal(err)
		}
		next := row
		MergeNodeSession(&next, coalesced)
		want := ledger
		if want == "" {
			want = coalesced.DiscussionLedger
		}
		rows, err := d.NodeSessions(ctx, "discussion")
		if err != nil || rows["room"].DiscussionLedger != want || next.DiscussionLedger != want {
			t.Fatalf("state lost after update: %v", err)
		}
		coalesced = next
	}
}

func TestNodeSessionDiscussionLedgerOutOfOrder(t *testing.T) {
	d, ctx := open(t), t.Context()
	const original = `{"version":1,"session":"room","revision":7,"Question":["Original"],"Evidence":["guide.md:3"]}`
	const updated = `{"version":1,"session":"room","revision":8,"Question":["Original"],"Corrections":["retain both"]}`
	row := NodeSession{Launcher: "claude", Cwd: "/example", StartedAt: time.Now().UTC()}
	var pending NodeSession
	for i, raw := range []string{original, updated, original, `{"version":1,"session":"room","revision":8,"Question":["stale fork"]}`, `{"version":1,"session":"room","Question":["legacy"]}`, ""} {
		row.DiscussionLedger = raw
		if err := d.PutNodeSession(ctx, "out-of-order", "room", row); err != nil {
			t.Fatal(err)
		}
		newer := row
		MergeNodeSession(&newer, pending)
		pending = newer
		want := updated
		if i == 0 {
			want = original
		}
		rows, err := d.NodeSessions(ctx, "out-of-order")
		if err != nil || rows["room"].DiscussionLedger != want || pending.DiscussionLedger != want {
			t.Fatalf("stale ledger won at step %d: %v", i, err)
		}
	}
}

func TestMergeNodeSessionContentTaintNewestWins(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	taint := proto.NewContentTaint(proto.TaintSourceInbox, "inbox:1", "lin-1", 3, true, now)
	older := NodeSession{Launcher: "claude", Cwd: "/example", StartedAt: now, ContentTaint: taint}
	// Newer snapshot that explicitly cleared taint (owner turn) must stay cleared (nil) after merge.
	cleared := NodeSession{Launcher: "claude", Cwd: "/example", StartedAt: now, ContentTaint: nil}
	MergeNodeSession(&cleared, older)
	if cleared.ContentTaint.Active() {
		t.Fatalf("cleared ContentTaint was resurrected by older snapshot: %+v", cleared.ContentTaint)
	}
	// Newer snapshot carrying taint preserves it across merge.
	kept := NodeSession{Launcher: "claude", Cwd: "/example", StartedAt: now, ContentTaint: taint}
	MergeNodeSession(&kept, NodeSession{Launcher: "claude", Cwd: "/example", StartedAt: now})
	if !kept.ContentTaint.Active() || kept.ContentTaint.Hops != 3 || kept.ContentTaint.Lineage != "lin-1" {
		t.Fatalf("active ContentTaint lost during merge: %+v", kept.ContentTaint)
	}
	// Inactive non-nil ContentTaint normalizes to nil (matching SQL NULL projection).
	inactive := NodeSession{Launcher: "claude", Cwd: "/example", StartedAt: now, ContentTaint: &proto.ContentTaint{}}
	MergeNodeSession(&inactive, older)
	if inactive.ContentTaint != nil {
		t.Fatalf("inactive ContentTaint should normalize to nil, got %+v", inactive.ContentTaint)
	}
}

func TestNodeSessionRouterMetadataPersistsAndLatches(t *testing.T) {
	d, ctx := open(t), t.Context()
	now := time.Now().UTC().Truncate(time.Second)

	initial := NodeSession{
		Launcher:            "opencode",
		Cwd:                 "/assistant",
		StartedAt:           now,
		SessionProfile:      "router",
		SystemPrompt:        "[Session Profile: router - Custom Instructions]\n\nRoute only.",
		RouterPreassignedID: "pre-router-1",
		StartOpID:           "op-router-1",
	}
	partial := NodeSession{
		Launcher:  "opencode",
		Cwd:       "/assistant",
		StartedAt: now,
		RanAt:     42,
	}

	// Sequential DB puts: partial put omitting router fields must preserve all router metadata.
	if err := d.PutNodeSession(ctx, "router-seq", "rt-final", initial); err != nil {
		t.Fatal(err)
	}
	if err := d.PutNodeSession(ctx, "router-seq", "rt-final", partial); err != nil {
		t.Fatal(err)
	}
	seqRows, err := d.NodeSessions(ctx, "router-seq")
	if err != nil {
		t.Fatal(err)
	}
	gotSeq := seqRows["rt-final"]
	if gotSeq.SessionProfile != "router" || gotSeq.SystemPrompt != initial.SystemPrompt ||
		gotSeq.RouterPreassignedID != "pre-router-1" || gotSeq.StartOpID != "op-router-1" {
		t.Fatalf("sequential router round-trip lost fields: %+v", gotSeq)
	}

	// In-memory MergeNodeSession coalescing must match sequential DB projection exactly.
	merged := partial
	MergeNodeSession(&merged, initial)
	if err := d.PutNodeSession(ctx, "router-merge", "rt-final", merged); err != nil {
		t.Fatal(err)
	}
	mergeRows, err := d.NodeSessions(ctx, "router-merge")
	if err != nil {
		t.Fatal(err)
	}
	a, b := sessionProjectionJSON(t, gotSeq), sessionProjectionJSON(t, mergeRows["rt-final"])
	if !bytes.Equal(a, b) {
		t.Fatalf("sequential projection %s != merged projection %s", a, b)
	}

	// Router profile latches even when an earlier snapshot had empty profile and a later one sets router.
	earlierEmpty := NodeSession{Launcher: "opencode", Cwd: "/assistant", StartedAt: now}
	laterRouter := initial
	if err := d.PutNodeSession(ctx, "router-late-seq", "rt-late", earlierEmpty); err != nil {
		t.Fatal(err)
	}
	if err := d.PutNodeSession(ctx, "router-late-seq", "rt-late", laterRouter); err != nil {
		t.Fatal(err)
	}
	lateMerged := laterRouter
	MergeNodeSession(&lateMerged, earlierEmpty)
	if err := d.PutNodeSession(ctx, "router-late-merge", "rt-late", lateMerged); err != nil {
		t.Fatal(err)
	}
	lateSeqRows, err := d.NodeSessions(ctx, "router-late-seq")
	if err != nil {
		t.Fatal(err)
	}
	lateMergeRows, err := d.NodeSessions(ctx, "router-late-merge")
	if err != nil {
		t.Fatal(err)
	}
	if lateSeqRows["rt-late"].SessionProfile != "router" || lateSeqRows["rt-late"].RouterPreassignedID != "pre-router-1" {
		t.Fatalf("late router latch failed: %+v", lateSeqRows["rt-late"])
	}
	la, lb := sessionProjectionJSON(t, lateSeqRows["rt-late"]), sessionProjectionJSON(t, lateMergeRows["rt-late"])
	if !bytes.Equal(la, lb) {
		t.Fatalf("late sequential %s != merged %s", la, lb)
	}
}

func TestMergeNodeSessionOpeningFreezeAndOlderPeerCompatibility(t *testing.T) {
	start := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	rev1 := json.RawMessage(`{"version":1,"revision":1,"fixed_instructions":"v1","supervision_role":"side"}`)
	rev1Refresh := json.RawMessage(`{"version":1,"revision":1,"fixed_instructions":"v1","supervision_role":"side","needs_refresh":true}`)
	rev2 := json.RawMessage(`{"version":1,"revision":2,"fixed_instructions":"v2","supervision_role":"side"}`)

	base := func(opening json.RawMessage) NodeSession {
		return NodeSession{Launcher: "claude", Cwd: "/assistant", StartedAt: start, OpeningFreeze: opening}
	}

	cases := []struct {
		name         string
		older, newer NodeSession
		want         string
	}{
		{
			name:  "older peer omitting opening_freeze preserves stored record",
			older: base(rev1),
			newer: base(nil),
			want:  string(rev1),
		},
		{
			name:  "first write sets opening_freeze when older is nil",
			older: base(nil),
			newer: base(rev1),
			want:  string(rev1),
		},
		{
			name:  "higher revision wins forward",
			older: base(rev1Refresh),
			newer: base(rev2),
			want:  string(rev2),
		},
		{
			name:  "higher revision wins against stale lower revision",
			older: base(rev2),
			newer: base(rev1Refresh),
			want:  string(rev2),
		},
		{
			name:  "equal revision keeps needs_refresh true from older",
			older: base(rev1Refresh),
			newer: base(rev1),
			want:  string(rev1Refresh),
		},
		{
			name:  "equal revision takes needs_refresh true from newer",
			older: base(rev1),
			newer: base(rev1Refresh),
			want:  string(rev1Refresh),
		},
		{
			name:  "lists survive a same-revision write that lacks them",
			older: base(json.RawMessage(`{"revision":1,"tool_list":"{\"z\":1,\"a\":2}","tool_digest":"d1","skill_list":"s1"}`)),
			newer: base(json.RawMessage(`{"revision":1,"needs_refresh":true}`)),
			want:  `{"needs_refresh":true,"revision":1,"skill_list":"s1","tool_digest":"d1","tool_list":"{\"z\":1,\"a\":2}"}`,
		},
		{
			name:  "a list recorded late joins a record already waiting for its refresh",
			older: base(json.RawMessage(`{"revision":1,"needs_refresh":true}`)),
			newer: base(json.RawMessage(`{"revision":1,"tool_list":"t1"}`)),
			want:  `{"needs_refresh":true,"revision":1,"tool_list":"t1"}`,
		},
		{
			name:  "a new revision never takes the lists of the one before",
			older: base(json.RawMessage(`{"revision":1,"tool_list":"t1","skill_list":"s1"}`)),
			newer: base(rev2),
			want:  string(rev2),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dst := tc.older
			MergeNodeSession(&dst, tc.newer)
			if string(dst.OpeningFreeze) != tc.want {
				t.Fatalf("MergeNodeSession OpeningFreeze = %s, want %s", dst.OpeningFreeze, tc.want)
			}
		})
	}

	// Older peer JSON compatibility:
	// 1) An older node payload without opening_freeze decodes cleanly with OpeningFreeze == nil.
	var fromOlderNode NodeSession
	if err := json.Unmarshal([]byte(`{"launcher":"claude","cwd":"/assistant"}`), &fromOlderNode); err != nil {
		t.Fatalf("unmarshal older node session: %v", err)
	}
	if len(fromOlderNode.OpeningFreeze) != 0 {
		t.Fatalf("older node payload should decode nil OpeningFreeze, got %s", fromOlderNode.OpeningFreeze)
	}
	// 2) An older hub/peer struct unaware of opening_freeze ignores the extra field cleanly.
	raw, err := json.Marshal(base(rev1))
	if err != nil {
		t.Fatalf("marshal session with opening_freeze: %v", err)
	}
	var olderHub struct {
		Launcher string `json:"launcher"`
		Cwd      string `json:"cwd"`
	}
	if err := json.Unmarshal(raw, &olderHub); err != nil {
		t.Fatalf("older hub failed to ignore opening_freeze: %v", err)
	}
	if olderHub.Launcher != "claude" || olderHub.Cwd != "/assistant" {
		t.Fatalf("older hub decoded %+v", olderHub)
	}
}

func TestMergeNodeSessionSideAndGoalPause(t *testing.T) {
	start := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	pause := json.RawMessage(`{"paused":true}`)
	base := func() NodeSession {
		return NodeSession{Launcher: "claude", Cwd: "/cwd", StartedAt: start}
	}
	cases := []struct {
		name         string
		older, newer NodeSession
		wantSideOf   string
		wantPromoted bool
		wantPause    string
	}{
		{
			name:         "partial update preserves side_of",
			older:        func() NodeSession { s := base(); s.SideOf = "parent-1"; return s }(),
			newer:        base(),
			wantSideOf:   "parent-1",
			wantPromoted: false,
		},
		{
			name:         "newer non-empty side_of wins while unpromoted",
			older:        func() NodeSession { s := base(); s.SideOf = "parent-1"; return s }(),
			newer:        func() NodeSession { s := base(); s.SideOf = "parent-2"; return s }(),
			wantSideOf:   "parent-2",
			wantPromoted: false,
		},
		{
			name:         "older side_promoted latches and clears incoming side_of",
			older:        func() NodeSession { s := base(); s.SideOf = "parent-1"; s.SidePromoted = true; return s }(),
			newer:        func() NodeSession { s := base(); s.SideOf = "parent-2"; return s }(),
			wantSideOf:   "",
			wantPromoted: true,
		},
		{
			name:         "newer side_promoted latches and clears side_of",
			older:        func() NodeSession { s := base(); s.SideOf = "parent-1"; return s }(),
			newer:        func() NodeSession { s := base(); s.SideOf = "parent-2"; s.SidePromoted = true; return s }(),
			wantSideOf:   "",
			wantPromoted: true,
		},
		{
			name:      "json null codex_goal_pause preserves older pause",
			older:     func() NodeSession { s := base(); s.CodexGoalPause = pause; return s }(),
			newer:     func() NodeSession { s := base(); s.CodexGoalPause = json.RawMessage(`null`); return s }(),
			wantPause: string(pause),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.newer
			MergeNodeSession(&got, tc.older)
			if got.SideOf != tc.wantSideOf || got.SidePromoted != tc.wantPromoted {
				t.Fatalf("side = (%q, %v), want (%q, %v)", got.SideOf, got.SidePromoted, tc.wantSideOf, tc.wantPromoted)
			}
			if string(jsonOrNil(got.CodexGoalPause)) != tc.wantPause {
				t.Fatalf("CodexGoalPause = %q, want %q", got.CodexGoalPause, tc.wantPause)
			}
		})
	}
}

func TestNodeSessionMergeSideAndGoalPauseParity(t *testing.T) {
	d, ctx := open(t), t.Context()
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)

	put := func(machine string, s NodeSession) {
		t.Helper()
		if err := d.PutNodeSession(ctx, machine, "s", s); err != nil {
			t.Fatal(err)
		}
	}
	read := func(machine string) NodeSession {
		t.Helper()
		rows, err := d.NodeSessions(ctx, machine)
		if err != nil {
			t.Fatal(err)
		}
		row, ok := rows["s"]
		if !ok {
			t.Fatalf("machine %q missing session row", machine)
		}
		return row
	}

	pause := json.RawMessage(`{"paused":true}`)
	cases := []struct {
		name         string
		older, newer NodeSession
	}{
		{
			name:  "side_of survives partial update omitting side_of",
			older: NodeSession{Launcher: "claude", Cwd: "/cwd", StartedAt: start, SideOf: "parent-1"},
			newer: NodeSession{Launcher: "claude", Cwd: "/cwd", StartedAt: start, RanAt: 10},
		},
		{
			name:  "side_of accepts newer non-empty side_of when unpromoted",
			older: NodeSession{Launcher: "claude", Cwd: "/cwd", StartedAt: start, SideOf: "parent-1"},
			newer: NodeSession{Launcher: "claude", Cwd: "/cwd", StartedAt: start, SideOf: "parent-2"},
		},
		{
			name:  "older side_promoted latches and clears incoming side_of",
			older: NodeSession{Launcher: "claude", Cwd: "/cwd", StartedAt: start, SideOf: "parent-1", SidePromoted: true},
			newer: NodeSession{Launcher: "claude", Cwd: "/cwd", StartedAt: start, SideOf: "parent-2", SidePromoted: false},
		},
		{
			name:  "newer side_promoted latches and clears older side_of",
			older: NodeSession{Launcher: "claude", Cwd: "/cwd", StartedAt: start, SideOf: "parent-1", SidePromoted: false},
			newer: NodeSession{Launcher: "claude", Cwd: "/cwd", StartedAt: start, SideOf: "parent-2", SidePromoted: true},
		},
		{
			name:  "codex_goal_pause survives incoming json null",
			older: NodeSession{Launcher: "codex", Cwd: "/cwd", StartedAt: start, CodexGoalPause: pause},
			newer: NodeSession{Launcher: "codex", Cwd: "/cwd", StartedAt: start, CodexGoalPause: json.RawMessage(`null`)},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, seed := range []string{"empty", "existing"} {
				t.Run(seed, func(t *testing.T) {
					seqMachine := "seq-side-" + seed + "-" + tc.name
					mergeMachine := "merge-side-" + seed + "-" + tc.name
					if seed == "existing" {
						base := NodeSession{Launcher: "claude", Cwd: "/cwd", StartedAt: start, SideOf: "seed-parent"}
						put(seqMachine, base)
						put(mergeMachine, base)
					}
					put(seqMachine, tc.older)
					put(seqMachine, tc.newer)
					merged := tc.newer
					MergeNodeSession(&merged, tc.older)
					put(mergeMachine, merged)

					seqJSON := sessionProjectionJSON(t, read(seqMachine))
					mergeJSON := sessionProjectionJSON(t, read(mergeMachine))
					if !bytes.Equal(seqJSON, mergeJSON) {
						t.Fatalf("sequential projection %s != merged projection %s", seqJSON, mergeJSON)
					}
				})
			}
		})
	}
}

func TestRapidMergeNodeSessionSideAndGoalPause(t *testing.T) {
	start := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	sideGen := rapid.SampledFrom([]string{"", "parent-a", "parent-b"})
	pauseGen := rapid.SampledFrom([]json.RawMessage{
		nil,
		json.RawMessage(`null`),
		json.RawMessage(`{"paused":true}`),
		json.RawMessage(`{"paused":false}`),
	})

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(2, 5).Draw(rt, "steps")
		states := make([]NodeSession, n)
		for i := range n {
			states[i] = NodeSession{
				Launcher:       "claude",
				Cwd:            "/cwd",
				StartedAt:      start,
				SideOf:         sideGen.Draw(rt, fmt.Sprintf("side_%d", i)),
				SidePromoted:   rapid.Bool().Draw(rt, fmt.Sprintf("promoted_%d", i)),
				CodexGoalPause: pauseGen.Draw(rt, fmt.Sprintf("pause_%d", i)),
			}
		}

		// Fold with MergeNodeSession and compare against the exact SQL projection semantics.
		merged := states[0]
		wantPromoted := states[0].SidePromoted
		wantSide := states[0].SideOf
		wantPause := jsonOrNil(states[0].CodexGoalPause)
		for _, next := range states[1:] {
			cur := next
			MergeNodeSession(&cur, merged)
			merged = cur

			wantPromoted = wantPromoted || next.SidePromoted
			if wantPromoted {
				wantSide = ""
			} else if next.SideOf != "" {
				wantSide = next.SideOf
			}
			if p := jsonOrNil(next.CodexGoalPause); len(p) > 0 {
				wantPause = p
			}
		}

		if merged.SidePromoted != wantPromoted {
			rt.Fatalf("SidePromoted = %v, want %v", merged.SidePromoted, wantPromoted)
		}
		if merged.SideOf != wantSide {
			rt.Fatalf("SideOf = %q, want %q (SidePromoted=%v)", merged.SideOf, wantSide, wantPromoted)
		}
		if !bytes.Equal(jsonOrNil(merged.CodexGoalPause), wantPause) {
			rt.Fatalf("CodexGoalPause = %s, want %s", merged.CodexGoalPause, wantPause)
		}
		// Replaying the final state onto the merged result must be idempotent.
		replayed := states[n-1]
		MergeNodeSession(&replayed, merged)
		if replayed.SidePromoted != merged.SidePromoted || replayed.SideOf != merged.SideOf ||
			!bytes.Equal(jsonOrNil(replayed.CodexGoalPause), jsonOrNil(merged.CodexGoalPause)) {
			rt.Fatalf("replay mutated merged state: got %+v, want %+v", replayed, merged)
		}
	})
}
