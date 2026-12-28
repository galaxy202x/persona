package hubapi

import (
	"strings"
	"testing"
	"time"
)

func TestDecisionClassValidSet(t *testing.T) {
	valid := []DecisionClass{
		DecisionDirection,
		DecisionOwnerKnows,
		DecisionOutward,
		DecisionMoney,
		DecisionIrreversible,
		DecisionInPerson,
	}
	if len(valid) != 6 {
		t.Fatalf("expected six decision classes, got %d", len(valid))
	}
	for _, c := range valid {
		if !c.Valid() {
			t.Errorf("DecisionClass(%q).Valid() = false, want true", c)
		}
	}
	for _, c := range []DecisionClass{"", "unknown", "Direction", "MONEY", "money ", " money", "money\n", "in_person\x00", "0"} {
		if c.Valid() {
			t.Errorf("DecisionClass(%q).Valid() = true, want false", c)
		}
	}
}

func TestPlanStepStatusValidAndString(t *testing.T) {
	valid := []PlanStepStatus{
		PlanStepPending,
		PlanStepInProgress,
		PlanStepDone,
		PlanStepSkipped,
		PlanStepFailed,
	}
	if len(valid) != 5 {
		t.Fatalf("expected five plan step statuses, got %d", len(valid))
	}
	for _, s := range valid {
		if !s.Valid() {
			t.Errorf("PlanStepStatus(%q).Valid() = false, want true", s)
		}
		if got := s.String(); got != string(s) {
			t.Errorf("PlanStepStatus(%q).String() = %q, want %q", s, got, string(s))
		}
	}
	for _, s := range []PlanStepStatus{"", "pending ", "Pending", "blocked", "in-progress", "done\n"} {
		if s.Valid() {
			t.Errorf("PlanStepStatus(%q).Valid() = true, want false", s)
		}
	}
}

func TestWorkAndCloseoutEnumValidSets(t *testing.T) {
	cases := []struct {
		name  string
		valid []string
		bad   []string
		ok    func(string) bool
	}{
		{
			name:  "WorkPhase",
			valid: []string{string(WorkWorking), string(WorkBlocked), string(WorkDone)},
			bad:   []string{"", "Working", "working ", "waiting", "working\n"},
			ok:    func(s string) bool { return WorkPhase(s).Valid() },
		},
		{
			name:  "CloseoutStatus",
			valid: []string{string(CloseoutDone), string(CloseoutNotDone), string(CloseoutBlocked)},
			bad:   []string{"", "Done", "not done", "not_done ", "completed"},
			ok:    func(s string) bool { return CloseoutStatus(s).Valid() },
		},
		{
			name:  "WorkArtifactKind",
			valid: []string{string(WorkArtifactPR), string(WorkArtifactCommit), string(WorkArtifactDoc), string(WorkArtifactBuild), string(WorkArtifactURL)},
			bad:   []string{"", "PR", "branch", "url ", "issue"},
			ok:    func(s string) bool { return WorkArtifactKind(s).Valid() },
		},
		{
			name: "BackgroundTaskKind",
			valid: []string{
				string(BackgroundTaskKindShell),
				string(BackgroundTaskKindAgent),
				string(BackgroundTaskKindMonitor),
				string(BackgroundTaskKindWorkflow),
			},
			bad: []string{"", "Shell", "task", "shell ", "workflow\n"},
			ok:  func(s string) bool { return BackgroundTaskKind(s).Valid() },
		},
		{
			name: "BackgroundTaskStatus",
			valid: []string{
				string(BackgroundTaskStatusCompleted),
				string(BackgroundTaskStatusFailed),
				string(BackgroundTaskStatusStopped),
				string(BackgroundTaskStatusKilled),
				string(BackgroundTaskStatusEnded),
			},
			bad: []string{"", "Completed", "running", "cancelled", "ended "},
			ok:  func(s string) bool { return BackgroundTaskStatus(s).Valid() },
		},
		{
			name:  "VoiceLintLang",
			valid: []string{string(VoiceLintLangZh), string(VoiceLintLangEn)},
			bad:   []string{"", "ZH", "EN", "zh-Hans", "fr", "zh "},
			ok:    func(s string) bool { return VoiceLintLang(s).Valid() },
		},
		{
			name: "VoiceLintHardBlockCode",
			valid: []string{
				string(VoiceLintHardBlockCodeMISSINGURL),
				string(VoiceLintHardBlockCodeMISSINGMENTION),
				string(VoiceLintHardBlockCodePOLARITYFLIP),
				string(VoiceLintHardBlockCodeFABRICATEDNEGATION),
				string(VoiceLintHardBlockCodeNEWNUMBER),
				string(VoiceLintHardBlockCodeENTITYNUMSWAP),
				string(VoiceLintHardBlockCodeNEWSTATUS),
				string(VoiceLintHardBlockCodeUNPROMPTEDCOMMITMENT),
				string(VoiceLintHardBlockCodeMISSINGTIME),
			},
			bad: []string{"", "missing_url", "MISSING_URL ", "UNKNOWN", "NEW_NUMBER\n"},
			ok:  func(s string) bool { return VoiceLintHardBlockCode(s).Valid() },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, v := range tc.valid {
				if !tc.ok(v) {
					t.Errorf("%s(%q).Valid() = false, want true", tc.name, v)
				}
			}
			for _, v := range tc.bad {
				if tc.ok(v) {
					t.Errorf("%s(%q).Valid() = true, want false", tc.name, v)
				}
			}
		})
	}
}

func TestSilentTurnKind(t *testing.T) {
	for _, k := range []string{TurnErrorNoOutput, TurnErrorStopped} {
		if !SilentTurnKind(k) {
			t.Errorf("SilentTurnKind(%q) = false, want true", k)
		}
	}
	for _, k := range []string{"", TurnErrorTransient, TurnErrorUser, TurnErrorUsageLimit, TurnErrorUnrecoverable, "NO_OUTPUT", TurnErrorNoOutput + " "} {
		if SilentTurnKind(k) {
			t.Errorf("SilentTurnKind(%q) = true, want false", k)
		}
	}
}

func TestToneCardIDValidationBoundaries(t *testing.T) {
	valid := []string{
		"a",
		"tone-card_01",
		"卡",
		strings.Repeat("a", ToneCardIDMost),
		strings.Repeat("卡", ToneCardIDMost),
		"a b",
		"v1.2",
		"emoji-\U0001F600",
		"e\u0301",
		"a\u3000b",
	}
	for _, s := range valid {
		if !ToneCardID(s).Valid() {
			t.Errorf("ToneCardID(%q).Valid() = false, want true", s)
		}
	}
	invalid := []string{
		"",
		strings.Repeat("a", ToneCardIDMost+1),
		strings.Repeat("卡", ToneCardIDMost+1),
		" leading",
		"trailing ",
		"\tleading",
		"trailing\t",
		"a\tb",
		"a\x00b",
		"a\x7fb",
		"a\u0085b",
		"a\u200bb",
		"a\u202eb",
		"a\u202ab",
		"a\u2066b",
		"a\u2069b",
		"a\u2028b",
		"a\u2029b",
		"a\ufeffb",
		"a\u200db",
		"a\U000E0001b",
		"\u3000a\u3000",
		"a" + string([]byte{0xff}),
		"a" + string([]byte{0x80}),
		"a" + string([]byte{0xc0, 0xaf}),
	}
	for _, s := range invalid {
		if ToneCardID(s).Valid() {
			t.Errorf("ToneCardID(%q).Valid() = true, want false", s)
		}
	}
}

func TestToneCardVersionValidBoundaries(t *testing.T) {
	for _, v := range []ToneCardVersion{1, 2, 64, ToneCardVersionMost} {
		if !v.Valid() {
			t.Errorf("ToneCardVersion(%d).Valid() = false, want true", v)
		}
	}
	for _, v := range []ToneCardVersion{0, -1, -ToneCardVersionMost, ToneCardVersionMost + 1, ToneCardVersion(1<<62) + ToneCardVersionMost} {
		if v.Valid() {
			t.Errorf("ToneCardVersion(%d).Valid() = true, want false", v)
		}
	}
}

func TestToneCardRefKept(t *testing.T) {
	cases := []struct {
		name string
		in   ToneCardRef
		want ToneCardRef
	}{
		{"zero", ToneCardRef{}, ToneCardRef{}},
		{"invalid id drops version", ToneCardRef{ID: "bad\u202e", Version: 3}, ToneCardRef{}},
		{"empty id drops version", ToneCardRef{ID: "", Version: 1}, ToneCardRef{}},
		{"valid id zero version", ToneCardRef{ID: "card-1"}, ToneCardRef{ID: "card-1"}},
		{"valid id valid version", ToneCardRef{ID: "card-1", Version: 7}, ToneCardRef{ID: "card-1", Version: 7}},
		{"max version", ToneCardRef{ID: "card-1", Version: ToneCardVersionMost}, ToneCardRef{ID: "card-1", Version: ToneCardVersionMost}},
		{"negative version dropped", ToneCardRef{ID: "card-1", Version: -4}, ToneCardRef{ID: "card-1"}},
		{"zero version kept as none", ToneCardRef{ID: "card-1", Version: 0}, ToneCardRef{ID: "card-1"}},
		{"overflow version dropped", ToneCardRef{ID: "card-1", Version: ToneCardVersionMost + 1}, ToneCardRef{ID: "card-1"}},
		{"too long id dropped", ToneCardRef{ID: ToneCardID(strings.Repeat("x", ToneCardIDMost+1)), Version: 2}, ToneCardRef{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.in.Kept(); got != tc.want {
				t.Errorf("Kept() = %+v, want %+v", got, tc.want)
			}
		})
	}
	if got := ToneCardID("card-1").String(); got != "card-1" {
		t.Errorf("ToneCardID.String() = %q, want %q", got, "card-1")
	}
}

func TestHasDuplicateQuestionText(t *testing.T) {
	if HasDuplicateQuestionText(nil) || HasDuplicateQuestionText([]Question{}) {
		t.Fatal("empty question list reported a duplicate")
	}
	if HasDuplicateQuestionText([]Question{{Question: "Pick one"}, {Question: "Pick two"}}) {
		t.Fatal("distinct questions reported as duplicate")
	}
	dup := []struct {
		name string
		qs   []Question
	}{
		{"exact", []Question{{Question: "Pick one"}, {Question: "Pick one"}}},
		{"trimmed", []Question{{Question: "  Pick one\t"}, {Question: "Pick one\n"}}},
		{"unicode space", []Question{{Question: "Pick one\u3000"}, {Question: "Pick one"}}},
		{"empty strings", []Question{{Question: ""}, {Question: ""}}},
		{"whitespace only", []Question{{Question: " \t"}, {Question: "\n"}}},
	}
	for _, tc := range dup {
		t.Run(tc.name, func(t *testing.T) {
			if !HasDuplicateQuestionText(tc.qs) {
				t.Errorf("HasDuplicateQuestionText(%v) = false, want true", tc.qs)
			}
		})
	}
}

func TestInteractionQuestionHelpers(t *testing.T) {
	ix := Interaction{}
	if ix.AskedWithoutWaiting() || ix.HasVoiceLintHardBlocks() || ix.HasQuestionBody() || ix.HasOptionPreview() {
		t.Fatal("zero Interaction reported a helper condition")
	}
	if !(Interaction{ToolName: "ask_user", Resumable: true}).AskedWithoutWaiting() {
		t.Error("ask_user with Resumable = false, want true")
	}
	if (Interaction{ToolName: "ask_user"}).AskedWithoutWaiting() {
		t.Error("ask_user without Resumable = true, want false")
	}
	if (Interaction{ToolName: "other", Resumable: true}).AskedWithoutWaiting() {
		t.Error("non-ask_user with Resumable = true, want false")
	}
	if (Interaction{LintReport: &VoiceLintReport{}}).HasVoiceLintHardBlocks() {
		t.Error("empty lint report reported hard blocks")
	}
	if (Interaction{LintReport: &VoiceLintReport{HardBlocks: []VoiceLintHardBlock{}}}).HasVoiceLintHardBlocks() {
		t.Error("empty hard block slice reported hard blocks")
	}
	if !(Interaction{LintReport: &VoiceLintReport{HardBlocks: []VoiceLintHardBlock{{Code: VoiceLintHardBlockCodeNEWNUMBER, Msg: "m"}}}}).HasVoiceLintHardBlocks() {
		t.Error("lint report with one hard block reported none")
	}
	bodyCases := []struct {
		name string
		qs   []Question
		want bool
	}{
		{"nil", nil, false},
		{"empty", []Question{{Question: "q"}}, false},
		{"blank", []Question{{Question: "q", Body: " \t\n"}}, false},
		{"second", []Question{{Question: "a"}, {Question: "b", Body: " text "}}, true},
	}
	for _, tc := range bodyCases {
		if got := (Interaction{Questions: tc.qs}).HasQuestionBody(); got != tc.want {
			t.Errorf("HasQuestionBody(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
	previewCases := []struct {
		name string
		qs   []Question
		want bool
	}{
		{"nil", nil, false},
		{"empty", []Question{{Question: "q", Options: []QuestionOption{{Label: "a"}}}}, false},
		{"blank", []Question{{Question: "q", Options: []QuestionOption{{Label: "a", Preview: " \t"}}}}, false},
		{"second option", []Question{{Question: "q", Options: []QuestionOption{{Label: "a"}, {Label: "b", Preview: "mock"}}}}, true},
		{"second question", []Question{{Question: "a"}, {Question: "b", Options: []QuestionOption{{Label: "x", Preview: "p"}}}}, true},
	}
	for _, tc := range previewCases {
		if got := (Interaction{Questions: tc.qs}).HasOptionPreview(); got != tc.want {
			t.Errorf("HasOptionPreview(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSourceFromInjectedMapping(t *testing.T) {
	if got := SourceFromInjected(nil); got != nil {
		t.Fatalf("SourceFromInjected(nil) = %+v, want nil", got)
	}
	cases := []struct {
		name string
		in   *Injected
		kind string
	}{
		{"followup daily", &Injected{Kind: InjectedFollowup, State: "daily", Title: "T"}, SourcePatrol},
		{"followup interval", &Injected{Kind: InjectedFollowup, State: "interval", Title: "T"}, SourcePatrol},
		{"followup once", &Injected{Kind: InjectedFollowup, State: "once", Title: "T"}, SourceFollowup},
		{"followup wake", &Injected{Kind: InjectedFollowup, State: "wake", Title: "T"}, SourceFollowup},
		{"followup limit_continue", &Injected{Kind: InjectedFollowup, State: "limit_continue", Title: "T"}, SourceFollowup},
		{"followup empty state", &Injected{Kind: InjectedFollowup, Title: "T"}, SourceFollowup},
		{"system supervise", &Injected{Kind: InjectedSystem, State: "supervise", Title: "T"}, SourceSupervision},
		{"system lost_tasks", &Injected{Kind: InjectedSystem, State: "lost_tasks", Title: "T"}, ""},
		{"system inbox", &Injected{Kind: InjectedSystem, State: "inbox", Title: "T"}, ""},
		{"system empty state", &Injected{Kind: InjectedSystem, Title: "T"}, ""},
		{"task notice", &Injected{Kind: InjectedTaskNotice, State: "done", Title: "T"}, ""},
		{"extension event", &Injected{Kind: InjectedExtensionEvent, State: "info", Title: "T"}, ""},
		{"unknown kind", &Injected{Kind: "other", State: "daily", Title: "T"}, ""},
		{"empty", &Injected{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SourceFromInjected(tc.in)
			if tc.kind == "" {
				if got != nil {
					t.Fatalf("SourceFromInjected(%+v) = %+v, want nil", tc.in, got)
				}
				return
			}
			if got == nil {
				t.Fatalf("SourceFromInjected(%+v) = nil, want kind %q", tc.in, tc.kind)
			}
			if got.Kind != tc.kind || got.Title != tc.in.Title {
				t.Errorf("SourceFromInjected(%+v) = %+v, want kind %q title %q", tc.in, got, tc.kind, tc.in.Title)
			}
		})
	}
}

func TestPlanInfoCloneIsolation(t *testing.T) {
	if (*PlanInfo)(nil).Clone() != nil {
		t.Fatal("nil PlanInfo.Clone() returned non-nil")
	}
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	orig := &PlanInfo{
		Done:  1,
		Total: 3,
		At:    at,
		Items: []PlanStep{{Text: "one", Status: PlanStepDone}, {Text: "two", Status: PlanStepPending}},
	}
	clone := orig.Clone()
	if clone == orig {
		t.Fatal("Clone returned the same pointer")
	}
	if clone.Done != orig.Done || clone.Total != orig.Total || !clone.At.Equal(orig.At) {
		t.Errorf("Clone scalars = %+v, want Done %d Total %d At %v", clone, orig.Done, orig.Total, orig.At)
	}
	if len(clone.Items) != 2 || clone.Items[0] != orig.Items[0] || clone.Items[1] != orig.Items[1] {
		t.Fatalf("Clone.Items = %+v, want %+v", clone.Items, orig.Items)
	}
	clone.Items[0].Text = "changed"
	clone.Items[1].Status = PlanStepFailed
	clone.Items = append(clone.Items, PlanStep{Text: "three"})
	if orig.Items[0].Text != "one" || orig.Items[1].Status != PlanStepPending || len(orig.Items) != 2 {
		t.Errorf("mutating clone changed original: %+v", orig.Items)
	}
	orig.Items[0].Text = "again"
	if clone.Items[0].Text != "changed" {
		t.Errorf("mutating original changed clone: %+v", clone.Items)
	}
	empty := &PlanInfo{Items: []PlanStep{}}
	if got := empty.Clone(); got.Items != nil {
		t.Errorf("empty non-nil Items clone = %#v, want nil", got.Items)
	}
	if got := (&PlanInfo{}).Clone(); got.Items != nil {
		t.Errorf("nil Items clone = %#v, want nil", got.Items)
	}
}

func TestCompactionRunning(t *testing.T) {
	var nilCompaction *Compaction
	if nilCompaction.Running() {
		t.Error("nil Compaction.Running() = true, want false")
	}
	cases := []struct {
		name string
		c    *Compaction
		want bool
	}{
		{"zero", &Compaction{}, false},
		{"running", &Compaction{State: CompactionRunning}, true},
		{"done", &Compaction{State: CompactionDone}, false},
		{"failed", &Compaction{State: CompactionFailed}, false},
		{"case mismatch", &Compaction{State: "Running"}, false},
		{"padded", &Compaction{State: " running "}, false},
	}
	for _, tc := range cases {
		if got := tc.c.Running(); got != tc.want {
			t.Errorf("%s: Running() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSessionBlockingBackground(t *testing.T) {
	var empty Session
	if got := empty.BlockingBackgroundCount(); got != 0 {
		t.Errorf("empty BlockingBackgroundCount() = %d, want 0", got)
	}
	for range empty.BlockingBackground() {
		t.Fatal("empty BlockingBackground yielded an item")
	}
	s := Session{Background: []BackgroundTask{
		{ID: "a", Kind: BackgroundTaskKindShell},
		{ID: "b", Kind: BackgroundTaskKindAgent, Daemon: true},
		{ID: "c", Kind: BackgroundTaskKindMonitor},
		{ID: "d", Kind: BackgroundTaskKindWorkflow, Daemon: true},
		{ID: "e", Kind: BackgroundTaskKindShell},
	}}
	var ids []string
	for task := range s.BlockingBackground() {
		ids = append(ids, task.ID.String())
	}
	if len(ids) != 3 || ids[0] != "a" || ids[1] != "c" || ids[2] != "e" {
		t.Errorf("BlockingBackground IDs = %v, want [a c e]", ids)
	}
	if got := s.BlockingBackgroundCount(); got != 3 {
		t.Errorf("BlockingBackgroundCount() = %d, want 3", got)
	}
	var first []string
	for task := range s.BlockingBackground() {
		first = append(first, task.ID.String())
		break
	}
	if len(first) != 1 || first[0] != "a" {
		t.Errorf("breaking after one yielded %v, want [a]", first)
	}
	allDaemon := Session{Background: []BackgroundTask{{ID: "x", Daemon: true}, {ID: "y", Daemon: true}}}
	if got := allDaemon.BlockingBackgroundCount(); got != 0 {
		t.Errorf("all daemon BlockingBackgroundCount() = %d, want 0", got)
	}
}
