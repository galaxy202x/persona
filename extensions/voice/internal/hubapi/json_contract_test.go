package hubapi

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkStateUnmarshalJSONNullPreserves(t *testing.T) {
	t1 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	w := WorkState{
		Phase:         WorkBlocked,
		Running:       3,
		Failed:        1,
		On:            WaitUser,
		Line:          "waiting",
		WakeAt:        t1,
		ResetsAt:      t1.Add(time.Hour),
		Max:           4,
		Agent:         &WorkAgent{MachineID: "m", SessionID: "s", Label: "L"},
		Artifacts:     []WorkArtifact{{Kind: WorkArtifactPR, Ref: "r"}},
		RetiredAt:     t1.Add(2 * time.Hour),
		RetiredTurnAt: t1.Add(3 * time.Hour),
		Questions:     []Question{{Question: "q", Options: []QuestionOption{{Label: "a"}}}},
		TurnAt:        t1.Add(4 * time.Hour),
		At:            t1.Add(5 * time.Hour),
		By:            "rule",
	}
	want := WorkState{
		Phase:         WorkBlocked,
		Running:       3,
		Failed:        1,
		On:            WaitUser,
		Line:          "waiting",
		WakeAt:        t1,
		ResetsAt:      t1.Add(time.Hour),
		Max:           4,
		Agent:         &WorkAgent{MachineID: "m", SessionID: "s", Label: "L"},
		Artifacts:     []WorkArtifact{{Kind: WorkArtifactPR, Ref: "r"}},
		RetiredAt:     t1.Add(2 * time.Hour),
		RetiredTurnAt: t1.Add(3 * time.Hour),
		Questions:     []Question{{Question: "q", Options: []QuestionOption{{Label: "a"}}}},
		TurnAt:        t1.Add(4 * time.Hour),
		At:            t1.Add(5 * time.Hour),
		By:            "rule",
	}
	if err := json.Unmarshal([]byte("null"), &w); err != nil {
		t.Fatalf("unmarshal null: %v", err)
	}
	if !reflect.DeepEqual(w, want) {
		t.Errorf("null changed WorkState:\n got %+v\nwant %+v", w, want)
	}
}

func TestWorkStateUnmarshalJSONReuseAndIsolation(t *testing.T) {
	t1 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	t3 := t1.Add(2 * time.Hour)
	t4 := t1.Add(3 * time.Hour)
	w := WorkState{
		Phase:         WorkBlocked,
		Running:       3,
		Failed:        1,
		Line:          "waiting",
		WakeAt:        t1,
		ResetsAt:      t2,
		RetiredAt:     t3,
		RetiredTurnAt: t4,
		Agent:         &WorkAgent{MachineID: "m1", SessionID: "s1", Label: "old"},
		Link:          &WorkLink{URL: "https://example.invalid/old", ExpiresAt: t1},
		Artifacts:     []WorkArtifact{{Kind: WorkArtifactPR, Ref: "old"}},
		Closeout:      &Closeout{Status: CloseoutDone, Did: []string{"old did"}, Checked: &CloseoutChecked{}},
		CI:            &WorkCI{Observed: "old", Message: "old"},
		Questions:     []Question{{Question: "old", Options: []QuestionOption{{Label: "oldopt", Preview: "p"}}}},
		By:            "rule",
	}
	oldAgent := w.Agent
	oldLink := w.Link
	oldCloseout := w.Closeout
	oldCI := w.CI
	oldOpts := slices.Clone(w.Questions[0].Options)
	oldDid := slices.Clone(w.Closeout.Did)
	oldArtifacts := slices.Clone(w.Artifacts)

	if err := json.Unmarshal([]byte(`{"phase":"done"}`), &w); err != nil {
		t.Fatalf("unmarshal phase: %v", err)
	}
	if w.Phase != WorkDone {
		t.Errorf("Phase = %q, want %q", w.Phase, WorkDone)
	}
	if !w.WakeAt.Equal(t1) || !w.ResetsAt.Equal(t2) || !w.RetiredAt.Equal(t3) || !w.RetiredTurnAt.Equal(t4) {
		t.Errorf("absent timestamps changed: wake=%v resets=%v retired=%v retiredTurn=%v", w.WakeAt, w.ResetsAt, w.RetiredAt, w.RetiredTurnAt)
	}
	if w.Running != 3 || w.Failed != 1 || w.Line != "waiting" || w.By != "rule" {
		t.Errorf("absent scalar fields changed: %+v", w)
	}
	if w.Agent == oldAgent || w.Link == oldLink || w.Closeout == nil || w.Closeout == oldCloseout || w.CI == oldCI {
		t.Errorf("reuse aliased nested pointers: agent=%v link=%v closeout=%v ci=%v", w.Agent == oldAgent, w.Link == oldLink, w.Closeout == oldCloseout, w.CI == oldCI)
	}

	if err := json.Unmarshal([]byte(`{"wake_at":null}`), &w); err != nil {
		t.Fatalf("unmarshal null wake_at: %v", err)
	}
	if !w.WakeAt.IsZero() {
		t.Errorf("WakeAt = %v after explicit null, want zero", w.WakeAt)
	}
	if !w.ResetsAt.Equal(t2) || !w.RetiredAt.Equal(t3) || !w.RetiredTurnAt.Equal(t4) {
		t.Errorf("other timestamps changed after wake_at null: %v %v %v", w.ResetsAt, w.RetiredAt, w.RetiredTurnAt)
	}
	if w.Phase != WorkDone {
		t.Errorf("Phase = %q after wake_at null, want %q", w.Phase, WorkDone)
	}

	wakeNew := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	retiredNew := time.Date(2026, 7, 9, 0, 0, 0, 0, time.UTC)
	if err := json.Unmarshal([]byte(`{"wake_at":"2026-07-08T09:10:11Z","resets_at":null,"retired_at":"2026-07-09T00:00:00Z","retired_turn_at":null}`), &w); err != nil {
		t.Fatalf("unmarshal timestamp mix: %v", err)
	}
	if !w.WakeAt.Equal(wakeNew) || !w.ResetsAt.IsZero() || !w.RetiredAt.Equal(retiredNew) || !w.RetiredTurnAt.IsZero() {
		t.Errorf("timestamp mix = wake %v resets %v retired %v retiredTurn %v", w.WakeAt, w.ResetsAt, w.RetiredAt, w.RetiredTurnAt)
	}

	if err := json.Unmarshal([]byte(`{"agent":{"machine_id":"m2","session_id":"s2","label":"new"},"link":{"url":"https://example.invalid/new"},"artifacts":[{"kind":"commit","ref":"new"}],"closeout":{"status":"blocked","did":["new did"],"checked":{}},"ci":{"observed":"new","message":"new"},"questions":[{"question":"new","options":[{"label":"newopt"}]}]}`), &w); err != nil {
		t.Fatalf("unmarshal nested: %v", err)
	}
	if w.Agent.MachineID != "m2" || w.Agent.SessionID != "s2" || w.Agent.Label != "new" {
		t.Errorf("Agent = %+v", w.Agent)
	}
	if w.Link.URL != "https://example.invalid/new" {
		t.Errorf("Link = %+v", w.Link)
	}
	if len(w.Artifacts) != 1 || w.Artifacts[0] != (WorkArtifact{Kind: WorkArtifactCommit, Ref: "new"}) {
		t.Errorf("Artifacts = %+v", w.Artifacts)
	}
	if w.Closeout == nil || w.Closeout.Status != CloseoutBlocked || !slices.Equal(w.Closeout.Did, []string{"new did"}) || w.Closeout.Checked == nil {
		t.Errorf("Closeout = %+v", w.Closeout)
	}
	if w.CI == nil || w.CI.Observed != "new" || w.CI.Message != "new" {
		t.Errorf("CI = %+v", w.CI)
	}
	if len(w.Questions) != 1 || w.Questions[0].Question != "new" || len(w.Questions[0].Options) != 1 || w.Questions[0].Options[0].Label != "newopt" {
		t.Errorf("Questions = %+v", w.Questions)
	}
	if !slices.Equal(oldOpts, []QuestionOption{{Label: "oldopt", Preview: "p"}}) {
		t.Errorf("old question options mutated: %+v", oldOpts)
	}
	if !slices.Equal(oldDid, []string{"old did"}) {
		t.Errorf("old closeout did mutated: %+v", oldDid)
	}
	if !slices.Equal(oldArtifacts, []WorkArtifact{{Kind: WorkArtifactPR, Ref: "old"}}) {
		t.Errorf("old artifacts mutated: %+v", oldArtifacts)
	}
	w.Questions[0].Options[0].Label = "mutated"
	w.Closeout.Did[0] = "mutated"
	w.Artifacts[0].Ref = "mutated"
	if oldOpts[0].Label != "oldopt" || oldDid[0] != "old did" || oldArtifacts[0].Ref != "old" {
		t.Error("decoded nested slices alias previous values")
	}
	if oldAgent.MachineID != "m1" || oldLink.URL != "https://example.invalid/old" || oldCI.Observed != "old" {
		t.Error("previous nested pointers were mutated")
	}
}

func TestWorkStateUnmarshalJSONErrorsLeaveValueUnchanged(t *testing.T) {
	t1 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	build := func() WorkState {
		return WorkState{
			Phase:     WorkBlocked,
			Running:   2,
			WakeAt:    t1,
			ResetsAt:  t1.Add(time.Hour),
			Agent:     &WorkAgent{MachineID: "m", SessionID: "s"},
			Artifacts: []WorkArtifact{{Kind: WorkArtifactPR, Ref: "r"}},
			Closeout:  &Closeout{Status: CloseoutDone, Did: []string{"did"}, Checked: &CloseoutChecked{}},
			CI:        &WorkCI{Observed: "o"},
			Questions: []Question{{Question: "q", Options: []QuestionOption{{Label: "a"}}}},
			Line:      "line",
		}
	}
	for _, raw := range []string{
		`{`,
		`{"phase":123}`,
		`{"wake_at":"not-a-time"}`,
		`{"questions":"not-array"}`,
		`{"agent":42}`,
		`{"phase":"done","wake_at":"not-a-time"}`,
		`{"wake_at":"2026-07-08T09:10:11Z","resets_at":"not-a-time"}`,
		`{"line":"changed","questions":"not-array"}`,
		`{"phase":"done","agent":42}`,
	} {
		t.Run(raw, func(t *testing.T) {
			w := build()
			before, err := json.Marshal(w)
			if err != nil {
				t.Fatalf("marshal before: %v", err)
			}
			if err := json.Unmarshal([]byte(raw), &w); err == nil {
				t.Fatalf("unmarshal %q succeeded, want error", raw)
			}
			after, err := json.Marshal(w)
			if err != nil {
				t.Fatalf("marshal after: %v", err)
			}
			if !bytes.Equal(before, after) {
				t.Errorf("failed unmarshal changed value:\nbefore %s\nafter  %s", before, after)
			}
			if w.Phase != WorkBlocked || w.Running != 2 || w.Line != "line" || w.Agent == nil || w.Agent.MachineID != "m" {
				t.Errorf("failed unmarshal changed fields: %+v", w)
			}
		})
	}
}

func TestWorkLinkUnmarshalJSON(t *testing.T) {
	t1 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	t2 := t1.Add(30 * time.Minute)
	l := WorkLink{URL: "https://example.invalid/old", ExpiresAt: t1}
	if err := json.Unmarshal([]byte("null"), &l); err != nil {
		t.Fatalf("null: %v", err)
	}
	if l.URL != "https://example.invalid/old" || !l.ExpiresAt.Equal(t1) {
		t.Errorf("null changed link: %+v", l)
	}
	if err := json.Unmarshal([]byte(`{"url":"https://example.invalid/new"}`), &l); err != nil {
		t.Fatalf("absent expiry: %v", err)
	}
	if l.URL != "https://example.invalid/new" || !l.ExpiresAt.Equal(t1) {
		t.Errorf("absent expiry changed link: %+v", l)
	}
	if err := json.Unmarshal([]byte(`{"expires_at":null}`), &l); err != nil {
		t.Fatalf("null expiry: %v", err)
	}
	if l.URL != "https://example.invalid/new" || !l.ExpiresAt.IsZero() {
		t.Errorf("null expiry link = %+v", l)
	}
	if err := json.Unmarshal([]byte(`{"expires_at":"2026-01-02T03:34:05Z"}`), &l); err != nil {
		t.Fatalf("set expiry: %v", err)
	}
	if !l.ExpiresAt.Equal(t2) || l.URL != "https://example.invalid/new" {
		t.Errorf("set expiry link = %+v", l)
	}
	before := l
	for _, raw := range []string{
		`{`,
		`{"expires_at":"bad"}`,
		`{"url":1}`,
		`{"url":"https://example.invalid/changed","expires_at":"bad"}`,
		`{"expires_at":"2026-01-03T00:00:00Z","url":1}`,
	} {
		if err := json.Unmarshal([]byte(raw), &l); err == nil {
			t.Fatalf("unmarshal %q succeeded, want error", raw)
		}
		if !reflect.DeepEqual(l, before) {
			t.Errorf("failed unmarshal %q changed link: got %+v want %+v", raw, l, before)
		}
	}
}

func TestWorkTimeUnmarshalJSONDirect(t *testing.T) {
	t1 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	wt := workTime{Time: t1}
	if err := wt.UnmarshalJSON([]byte(" null ")); err != nil {
		t.Fatalf("null: %v", err)
	}
	if !wt.Time.IsZero() {
		t.Errorf("null time = %v, want zero", wt.Time)
	}
	if err := wt.UnmarshalJSON([]byte(`"2026-01-02T03:04:05Z"`)); err != nil {
		t.Fatalf("valid time: %v", err)
	}
	if !wt.Time.Equal(t1) {
		t.Errorf("time = %v, want %v", wt.Time, t1)
	}
	if err := wt.UnmarshalJSON([]byte(`"bad"`)); err == nil {
		t.Fatal("bad time succeeded")
	}
	// time.Time.UnmarshalJSON itself may clear the receiver on a parse error;
	// WorkState.UnmarshalJSON and WorkLink.UnmarshalJSON decode into a copy so
	// their multi-field atomicity is covered in the tests above.
}

func TestWorkStateJSONOmitsZeroTimesAndKeepsUnknownEnums(t *testing.T) {
	w := WorkState{Phase: WorkPhase("paused"), Closeout: &Closeout{Status: CloseoutStatus("partial")}}
	raw, err := json.Marshal(w)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal map: %v", err)
	}
	for _, key := range []string{"wake_at", "resets_at", "retired_at", "retired_turn_at"} {
		if _, ok := obj[key]; ok {
			t.Errorf("zero time key %q present in %s", key, raw)
		}
	}
	if string(obj["phase"]) != `"paused"` {
		t.Errorf("unknown phase = %s, want \"paused\"", obj["phase"])
	}
	if !strings.Contains(string(obj["closeout"]), `"partial"`) {
		t.Errorf("unknown closeout status not kept: %s", obj["closeout"])
	}
	wake := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	w.WakeAt = wake
	w.ResetsAt = wake.Add(time.Minute)
	w.RetiredAt = wake.Add(2 * time.Minute)
	w.RetiredTurnAt = wake.Add(3 * time.Minute)
	raw, err = json.Marshal(w)
	if err != nil {
		t.Fatalf("marshal with times: %v", err)
	}
	for _, key := range []string{"wake_at", "resets_at", "retired_at", "retired_turn_at"} {
		if !bytes.Contains(raw, []byte(`"`+key+`"`)) {
			t.Errorf("set time key %q missing in %s", key, raw)
		}
	}
	if !bytes.Contains(raw, []byte(`"2026-02-03T04:05:06Z"`)) {
		t.Errorf("wake_at not encoded as RFC 3339: %s", raw)
	}
}

func TestUnknownEnumJSONRoundTrip(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		ok   func(string) bool
		rt   func(string) (string, error)
	}{
		{"DecisionClass", "paused", func(s string) bool { return DecisionClass(s).Valid() }, func(s string) (string, error) {
			b, err := json.Marshal(DecisionClass(s))
			var out DecisionClass
			if err == nil {
				err = json.Unmarshal(b, &out)
			}
			return string(out), err
		}},
		{"PlanStepStatus", "blocked", func(s string) bool { return PlanStepStatus(s).Valid() }, func(s string) (string, error) {
			b, err := json.Marshal(PlanStepStatus(s))
			var out PlanStepStatus
			if err == nil {
				err = json.Unmarshal(b, &out)
			}
			return string(out), err
		}},
		{"WorkPhase", "paused", func(s string) bool { return WorkPhase(s).Valid() }, func(s string) (string, error) {
			b, err := json.Marshal(WorkPhase(s))
			var out WorkPhase
			if err == nil {
				err = json.Unmarshal(b, &out)
			}
			return string(out), err
		}},
		{"CloseoutStatus", "partial", func(s string) bool { return CloseoutStatus(s).Valid() }, func(s string) (string, error) {
			b, err := json.Marshal(CloseoutStatus(s))
			var out CloseoutStatus
			if err == nil {
				err = json.Unmarshal(b, &out)
			}
			return string(out), err
		}},
		{"WorkArtifactKind", "branch", func(s string) bool { return WorkArtifactKind(s).Valid() }, func(s string) (string, error) {
			b, err := json.Marshal(WorkArtifactKind(s))
			var out WorkArtifactKind
			if err == nil {
				err = json.Unmarshal(b, &out)
			}
			return string(out), err
		}},
		{"BackgroundTaskKind", "task", func(s string) bool { return BackgroundTaskKind(s).Valid() }, func(s string) (string, error) {
			b, err := json.Marshal(BackgroundTaskKind(s))
			var out BackgroundTaskKind
			if err == nil {
				err = json.Unmarshal(b, &out)
			}
			return string(out), err
		}},
		{"BackgroundTaskStatus", "cancelled", func(s string) bool { return BackgroundTaskStatus(s).Valid() }, func(s string) (string, error) {
			b, err := json.Marshal(BackgroundTaskStatus(s))
			var out BackgroundTaskStatus
			if err == nil {
				err = json.Unmarshal(b, &out)
			}
			return string(out), err
		}},
		{"VoiceLintLang", "fr", func(s string) bool { return VoiceLintLang(s).Valid() }, func(s string) (string, error) {
			b, err := json.Marshal(VoiceLintLang(s))
			var out VoiceLintLang
			if err == nil {
				err = json.Unmarshal(b, &out)
			}
			return string(out), err
		}},
		{"VoiceLintHardBlockCode", "UNKNOWN", func(s string) bool { return VoiceLintHardBlockCode(s).Valid() }, func(s string) (string, error) {
			b, err := json.Marshal(VoiceLintHardBlockCode(s))
			var out VoiceLintHardBlockCode
			if err == nil {
				err = json.Unmarshal(b, &out)
			}
			return string(out), err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.ok(tc.raw) {
				t.Fatalf("unknown value %q reported valid", tc.raw)
			}
			got, err := tc.rt(tc.raw)
			if err != nil {
				t.Fatalf("round trip: %v", err)
			}
			if got != tc.raw {
				t.Errorf("round trip = %q, want %q", got, tc.raw)
			}
		})
	}
}

func TestSessionCapabilitiesTriStateJSON(t *testing.T) {
	var zero SessionCapabilities
	if err := json.Unmarshal([]byte(`{}`), &zero); err != nil {
		t.Fatalf("unmarshal empty: %v", err)
	}
	if zero.Read || zero.Send || zero.Approve || zero.Close != nil || zero.Rename != nil || zero.Model != nil {
		t.Errorf("empty capabilities = %+v, want all absent/false", zero)
	}
	var bools SessionCapabilities
	if err := json.Unmarshal([]byte(`{"read":true,"send":true,"approve":true}`), &bools); err != nil {
		t.Fatalf("unmarshal bools: %v", err)
	}
	if !bools.Read || !bools.Send || !bools.Approve || bools.Close != nil || bools.Rename != nil || bools.Model != nil {
		t.Errorf("bool capabilities = %+v", bools)
	}
	var explicit SessionCapabilities
	if err := json.Unmarshal([]byte(`{"close":false,"rename":true,"model":false}`), &explicit); err != nil {
		t.Fatalf("unmarshal explicit: %v", err)
	}
	if explicit.Close == nil || *explicit.Close || explicit.Rename == nil || !*explicit.Rename || explicit.Model == nil || *explicit.Model {
		t.Errorf("explicit capabilities = %+v (close=%v rename=%v model=%v)", explicit, explicit.Close, explicit.Rename, explicit.Model)
	}
	raw, err := json.Marshal(SessionCapabilities{Read: true, Send: true, Approve: true})
	if err != nil {
		t.Fatalf("marshal absent: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal map: %v", err)
	}
	for _, key := range []string{"close", "rename", "model"} {
		if _, ok := obj[key]; ok {
			t.Errorf("nil pointer %q present in %s", key, raw)
		}
	}
	tr, fa := true, false
	raw, err = json.Marshal(SessionCapabilities{Close: &fa, Rename: &tr, Model: &fa})
	if err != nil {
		t.Fatalf("marshal explicit: %v", err)
	}
	obj = nil
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal map explicit: %v", err)
	}
	if obj["close"] != false || obj["rename"] != true || obj["model"] != false {
		t.Errorf("explicit keys = %v in %s", obj, raw)
	}
}

func TestSessionPendingEmbeddedJSON(t *testing.T) {
	t1 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s := Session{
		MachineID: "m", SessionID: "s",
		SessionPending: &SessionPending{
			PendingSwitch: &PendingSwitch{Model: "model-x", Agent: "codex", At: t1},
			PendingModel:  &QueuedModel{Model: "queued", At: t1, Error: "dropped"},
		},
	}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal map: %v", err)
	}
	if _, ok := obj["pending_switch"]; !ok {
		t.Errorf("pending_switch missing in %s", raw)
	}
	if _, ok := obj["pending_model"]; !ok {
		t.Errorf("pending_model missing in %s", raw)
	}
	var decoded Session
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode round trip: %v", err)
	}
	if decoded.SessionPending == nil || decoded.PendingSwitch == nil || decoded.PendingSwitch.Model != "model-x" || decoded.PendingSwitch.Agent != "codex" || !decoded.PendingSwitch.At.Equal(t1) {
		t.Errorf("PendingSwitch = %+v", decoded.SessionPending)
	}
	if decoded.PendingModel == nil || decoded.PendingModel.Model != "queued" || decoded.PendingModel.Error != "dropped" {
		t.Errorf("PendingModel = %+v", decoded.PendingModel)
	}
	var noPending Session
	if err := json.Unmarshal([]byte(`{"machine_id":"m","session_id":"s"}`), &noPending); err != nil {
		t.Fatalf("decode no pending: %v", err)
	}
	if noPending.SessionPending != nil {
		t.Errorf("SessionPending = %+v for absent fields, want nil", noPending.SessionPending)
	}
	var onlySwitch Session
	if err := json.Unmarshal([]byte(`{"pending_switch":{"model":"m2"}}`), &onlySwitch); err != nil {
		t.Fatalf("decode only switch: %v", err)
	}
	if onlySwitch.SessionPending == nil || onlySwitch.PendingSwitch == nil || onlySwitch.PendingSwitch.Model != "m2" || onlySwitch.PendingModel != nil {
		t.Errorf("only switch = %+v", onlySwitch.SessionPending)
	}
}

func TestInteractionJSONContract(t *testing.T) {
	raw := []byte(`{"id":"ix1","machine_id":"m","session_id":"s","session_title":"T","todo_id":"todo-1","cwd":"/x","kind":"permission","created_at":"2026-01-02T03:04:05Z","expires_at":"2026-01-02T04:04:05Z","tool_name":"ask_user","tool_use_id":"tu1","questions":[{"question":"Q?","header":"H","multi_select":true,"options":[{"label":"A","description":"d","action":"defer","preview":"p"}],"body":"b","body_format":"markdown"}],"plan":"p","review_report":"r","review_kind":"code","review_content_hash":"h","tool_input":{"k":[1,2,3]},"message_preview":{"target_kind":"dm","body":"line1\nline2"},"read_only_command":true,"editable_text":"edit","sender_options":[{"key":"lark:me","label":"Me","detail":"d","identity":"user","disabled":true,"unavailable_reason":"r"}],"default_sender":"lark:me","lint_report":{"lang":"en","hard_blocks":[{"code":"NEW_NUMBER","msg":"new number"}]},"outward_write":true,"decision_class":"money","format":"markdown","summary":"sum","secret":true,"fields":[{"key":"pw","label":"Password","secret":true}],"resumable":true,"approval_batch_id":"b","owner_proposal":true,"agent":"codex","reason":"why","agent_label":"DSH","delegating":true,"deadline":"2026-01-02T05:04:05Z"}`)
	var ix Interaction
	if err := json.Unmarshal(raw, &ix); err != nil {
		t.Fatalf("unmarshal interaction: %v", err)
	}
	if ix.ID != "ix1" || ix.MachineID != "m" || ix.SessionID != "s" || ix.SessionTitle != "T" || ix.TodoID != "todo-1" || ix.Cwd != "/x" || ix.Kind != IxPermission {
		t.Errorf("identity fields = %+v", ix)
	}
	if !ix.CreatedAt.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) || !ix.ExpiresAt.Equal(time.Date(2026, 1, 2, 4, 4, 5, 0, time.UTC)) {
		t.Errorf("times = created %v expires %v", ix.CreatedAt, ix.ExpiresAt)
	}
	if ix.ToolName != "ask_user" || ix.ToolUseID != "tu1" || !ix.Resumable || !ix.AskedWithoutWaiting() {
		t.Errorf("ask fields = %+v", ix)
	}
	if len(ix.Questions) != 1 || ix.Questions[0].Question != "Q?" || ix.Questions[0].Header != "H" || !ix.Questions[0].MultiSelect || ix.Questions[0].Body != "b" || ix.Questions[0].BodyFormat != "markdown" {
		t.Errorf("Questions = %+v", ix.Questions)
	}
	if len(ix.Questions[0].Options) != 1 || ix.Questions[0].Options[0] != (QuestionOption{Label: "A", Description: "d", Action: QuestionOptionDefer, Preview: "p"}) {
		t.Errorf("Options = %+v", ix.Questions[0].Options)
	}
	if !ix.HasQuestionBody() || !ix.HasOptionPreview() {
		t.Error("decoded interaction helpers = false, want true")
	}
	if string(ix.ToolInput) != `{"k":[1,2,3]}` {
		t.Errorf("ToolInput = %s", ix.ToolInput)
	}
	if ix.MessagePreview == nil || ix.MessagePreview.TargetKind != "dm" || ix.MessagePreview.Body != "line1\nline2" {
		t.Errorf("MessagePreview = %+v", ix.MessagePreview)
	}
	if !ix.ReadOnlyCommand || ix.EditableText != "edit" || !ix.OutwardWrite || !ix.Secret || !ix.Delegating || !ix.OwnerProposal {
		t.Errorf("boolean fields = %+v", ix)
	}
	if len(ix.SenderOptions) != 1 || ix.SenderOptions[0].Key != "lark:me" || ix.SenderOptions[0].Identity != OutboundIdentityUser || !ix.SenderOptions[0].Disabled || ix.DefaultSender != "lark:me" {
		t.Errorf("sender options = %+v default %q", ix.SenderOptions, ix.DefaultSender)
	}
	if ix.LintReport == nil || ix.LintReport.Lang != VoiceLintLangEn || !ix.HasVoiceLintHardBlocks() || len(ix.LintReport.HardBlocks) != 1 || ix.LintReport.HardBlocks[0] != (VoiceLintHardBlock{Code: VoiceLintHardBlockCodeNEWNUMBER, Msg: "new number"}) {
		t.Errorf("LintReport = %+v", ix.LintReport)
	}
	if ix.DecisionClass != DecisionMoney || !ix.DecisionClass.Valid() || ix.Format != "markdown" || ix.Summary != "sum" || ix.Agent != "codex" || ix.Reason != "why" || ix.AgentLabel != "DSH" || ix.ApprovalBatchID != "b" {
		t.Errorf("string fields = %+v", ix)
	}
	if len(ix.Fields) != 1 || ix.Fields[0] != (Field{Key: "pw", Label: "Password", Secret: true}) {
		t.Errorf("Fields = %+v", ix.Fields)
	}
	if ix.Deadline == nil || !ix.Deadline.Equal(time.Date(2026, 1, 2, 5, 4, 5, 0, time.UTC)) {
		t.Errorf("Deadline = %v", ix.Deadline)
	}
	again, err := json.Marshal(ix)
	if err != nil {
		t.Fatalf("marshal interaction: %v", err)
	}
	var round Interaction
	if err := json.Unmarshal(again, &round); err != nil {
		t.Fatalf("unmarshal round trip: %v", err)
	}
	if !reflect.DeepEqual(ix, round) {
		t.Errorf("round trip changed Interaction:\n got %+v\nwant %+v", round, ix)
	}
	zeroRaw, err := json.Marshal(Interaction{})
	if err != nil {
		t.Fatalf("marshal zero: %v", err)
	}
	var zeroObj map[string]any
	if err := json.Unmarshal(zeroRaw, &zeroObj); err != nil {
		t.Fatalf("unmarshal zero map: %v", err)
	}
	for _, key := range []string{"private", "tool_name", "tool_input", "message_preview", "read_only_command", "editable_text", "sender_options", "default_sender", "lint_report", "outward_write", "decision_class", "format", "summary", "secret", "fields", "resumable", "approval_batch_id", "owner_proposal", "agent", "reason", "agent_label", "delegating", "deadline"} {
		if _, ok := zeroObj[key]; ok {
			t.Errorf("zero Interaction marshal includes optional key %q: %s", key, zeroRaw)
		}
	}
	var unknown Interaction
	if err := json.Unmarshal([]byte(`{"decision_class":"paused"}`), &unknown); err != nil {
		t.Fatalf("unmarshal unknown class: %v", err)
	}
	if unknown.DecisionClass != DecisionClass("paused") || unknown.DecisionClass.Valid() {
		t.Errorf("unknown DecisionClass = %q valid=%v", unknown.DecisionClass, unknown.DecisionClass.Valid())
	}
	var broken Interaction
	if err := json.Unmarshal([]byte(`{"id":`), &broken); err == nil {
		t.Fatal("malformed interaction JSON succeeded")
	}
}

func TestConcurrentValidationAndDecode(t *testing.T) {
	const workers, iterations = 24, 50
	plan := &PlanInfo{Done: 1, Total: 2, At: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Items: []PlanStep{{Text: "a", Status: PlanStepPending}, {Text: "b", Status: PlanStepInProgress}}}
	session := Session{
		MachineID: "m", SessionID: "s", Title: "T", Status: StatusWorking, State: StateWorking,
		Capabilities: &SessionCapabilities{Read: true, Send: true},
		Background:   []BackgroundTask{{ID: "a"}, {ID: "b", Daemon: true}},
		Subagents:    []Subagent{{ID: "x", Running: true}},
		SessionPending: &SessionPending{
			PendingSwitch: &PendingSwitch{Model: "model-x", At: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)},
		},
	}
	workJSON := []byte(`{"phase":"blocked","running":2,"wake_at":"2026-01-02T03:04:05Z","questions":[{"question":"q","options":[{"label":"a"}]}]}`)
	ixJSON := []byte(`{"id":"ix","kind":"permission","resumable":true,"tool_name":"ask_user","decision_class":"money","lint_report":{"lang":"en","hard_blocks":[{"code":"NEW_NUMBER","msg":"m"}]}}`)
	sessionRaw, err := json.Marshal(session)
	if err != nil {
		t.Fatalf("marshal session: %v", err)
	}
	expectedRef := ToneCardRef{ID: "card-1", Version: 2}
	start := make(chan struct{})
	errCh := make(chan string, workers*4)
	var done atomic.Int64
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < iterations; i++ {
				if !DecisionClass(DecisionMoney).Valid() || DecisionClass("paused").Valid() {
					errCh <- "DecisionClass validation mismatch"
					return
				}
				if (ToneCardRef{ID: "card-1", Version: 2}).Kept() != expectedRef {
					errCh <- "ToneCardRef.Kept mismatch"
					return
				}
				clone := plan.Clone()
				if clone == plan || len(clone.Items) != 2 || clone.Items[0].Text != "a" {
					errCh <- "PlanInfo.Clone mismatch"
					return
				}
				clone.Items[0].Text = "changed"
				clone.Items = append(clone.Items, PlanStep{Text: "c"})
				if plan.Items[0].Text != "a" || len(plan.Items) != 2 {
					errCh <- "PlanInfo.Clone aliased original"
					return
				}
				var work WorkState
				if err := json.Unmarshal(workJSON, &work); err != nil {
					errCh <- "work unmarshal: " + err.Error()
					return
				}
				if work.Phase != WorkBlocked || work.Running != 2 || work.WakeAt.IsZero() || len(work.Questions) != 1 {
					errCh <- "work decode mismatch"
					return
				}
				if err := json.Unmarshal([]byte(`{"wake_at":null}`), &work); err != nil {
					errCh <- "work null wake: " + err.Error()
					return
				}
				if !work.WakeAt.IsZero() || work.Phase != WorkBlocked {
					errCh <- "work null wake mismatch"
					return
				}
				var ix Interaction
				if err := json.Unmarshal(ixJSON, &ix); err != nil {
					errCh <- "interaction unmarshal: " + err.Error()
					return
				}
				if !ix.AskedWithoutWaiting() || !ix.HasVoiceLintHardBlocks() || ix.DecisionClass != DecisionMoney {
					errCh <- "interaction decode mismatch"
					return
				}
				raw, err := json.Marshal(session)
				if err != nil || !bytes.Equal(raw, sessionRaw) {
					errCh <- "session marshal mismatch"
					return
				}
				if got := session.BlockingBackgroundCount(); got != 1 {
					errCh <- "BlockingBackgroundCount mismatch"
					return
				}
				done.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Error(msg)
	}
	if got, want := done.Load(), int64(workers*iterations); got != want {
		t.Fatalf("completed iterations = %d, want %d", got, want)
	}
	if len(plan.Items) != 2 || plan.Items[0].Text != "a" || plan.Items[1].Text != "b" {
		t.Errorf("shared PlanInfo mutated: %+v", plan.Items)
	}
}
