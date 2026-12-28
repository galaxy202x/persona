package memoryapp

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestStandingAllRendersEverySelectedEntry(t *testing.T) {
	entries := make([]proto.AssistantEntry, 24)
	for i := range entries {
		entries[i] = proto.AssistantEntry{
			ID:   proto.AssistantEntryID(ExtensionEntryIDPrefix + "qa-standing-" + string(rune('a'+i))),
			Text: "qa: standing text " + strings.Repeat("x", 420),
		}
	}
	textBytes := StandingTextBytes(entries)
	if textBytes <= StandingCeiling {
		t.Fatalf("fixture text bytes = %d, want above the old ceiling %d", textBytes, StandingCeiling)
	}
	section, kept := StandingAll(entries, "en")
	if len(kept) != len(entries) {
		t.Fatalf("kept %d entries, want all %d", len(kept), len(entries))
	}
	if len(section) < textBytes {
		t.Fatalf("section bytes %d below text bytes %d", len(section), textBytes)
	}
	for i, e := range entries {
		id := strings.TrimPrefix(string(e.ID), ExtensionEntryIDPrefix)
		if !strings.Contains(section, "["+id+"]") || !strings.Contains(section, e.Text) {
			t.Errorf("entry %d missing its id or full text", i)
		}
	}
}

func TestStandingWarnBytesByRoleAndOverrides(t *testing.T) {
	base := map[string]string{}
	for _, tc := range []struct {
		role string
		want int
	}{
		{"main", StandingWarnMainBytes},
		{"leader", StandingWarnMainBytes},
		{" MAIN ", StandingWarnMainBytes},
		{"worker", StandingWarnOtherBytes},
		{"", StandingWarnOtherBytes},
		{"qa-unknown-role", StandingWarnOtherBytes},
	} {
		if got := StandingWarnBytes(tc.role, func(string) string { return base[""] }); got != tc.want {
			t.Errorf("role %q: warn bytes = %d, want %d", tc.role, got, tc.want)
		}
	}
	env := func(values map[string]string) func(string) string {
		return func(key string) string { return values[key] }
	}
	if got := StandingWarnBytes("main", env(map[string]string{EnvStandingWarnBytes: "12000"})); got != 12000 {
		t.Errorf("global override for main = %d, want 12000", got)
	}
	if got := StandingWarnBytes("worker", env(map[string]string{EnvStandingWarnBytes: "12000"})); got != 12000 {
		t.Errorf("global override for other = %d, want 12000", got)
	}
	if got := StandingWarnBytes("leader", env(map[string]string{
		EnvStandingWarnBytes: "12000", EnvStandingWarnMainBytes: "20000",
	})); got != 20000 {
		t.Errorf("main-specific override = %d, want 20000", got)
	}
	if got := StandingWarnBytes("worker", env(map[string]string{
		EnvStandingWarnOtherBytes: "9000", EnvStandingWarnBytes: "12000",
	})); got != 9000 {
		t.Errorf("other-specific override = %d, want 9000", got)
	}
	for _, raw := range []string{"", " ", "0", "-1", "not-a-number"} {
		if got := StandingWarnBytes("main", env(map[string]string{EnvStandingWarnBytes: raw})); got != StandingWarnMainBytes {
			t.Errorf("invalid override %q = %d, want default %d", raw, got, StandingWarnMainBytes)
		}
	}
}

func TestStandingWhoAssemblyByConversationRoleAndScene(t *testing.T) {
	cases := []struct {
		name       string
		role       string
		space      string
		project    string
		main       bool
		caller     wire.MemoryCallerScene
		wantLeader bool
		wantWorker bool
	}{
		{"main conversation", "main", "", "", true, wire.MemoryCallerSceneOwnerMain, true, false},
		{"direction leader", "leader", "", "qa-direction", false, wire.MemoryCallerSceneOwnerLeader, true, false},
		{"space leader keeps work_space scene", "leader", "qa-space", "", false, wire.MemoryCallerSceneWorkSpace, true, false},
		{"ordinary space has empty role", "", "qa-space", "", false, wire.MemoryCallerSceneWorkSpace, false, false},
		{"ordinary channel topic has empty role", "", "", "", false, wire.MemoryCallerSceneWorkSpace, false, false},
		{"worker", "worker", "", "qa-task", false, wire.MemoryCallerSceneDevAgentHandoff, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scene := NewScene(tc.space, "work", nil, "").WithCallerScene(tc.caller)
			f := NewAssembly(scene, RoleStanding, "").
				WithSource(tc.space, true, nil, false).
				WithMemory(true, CurrentPlace(SystemPersona, tc.space, tc.project, "qa-session"), tc.main, tc.role, qaNow, "en", nil)
			entries := []proto.AssistantEntry{
				{ID: ExtensionEntryIDPrefix + "qa-general", Text: "qa: general standing rule", Scope: proto.AssistantEntryScope{Personal: true}},
				{ID: ExtensionEntryIDPrefix + "qa-leader", Text: "qa: main and leader only", Scope: proto.AssistantEntryScope{Personal: true}, Who: qaWho("limited", "main", "leader")},
				{ID: ExtensionEntryIDPrefix + "qa-worker", Text: "qa: workers only", Scope: proto.AssistantEntryScope{Personal: true}, Who: qaWho("limited", "worker")},
			}
			info := func(proto.AssistantEntry) sceneuse.InfoUse { return sceneuse.InfoUse{Known: true} }
			rule := func(in sceneuse.InfoUse, sc sceneuse.Scene) sceneuse.UsageRule {
				return sceneuse.BaseUsage(in, sc, sceneuse.Grant{})
			}
			selected, _ := SelectEntries(entries, f, info, rule)
			got := map[string]bool{}
			for _, e := range selected {
				got[string(e.ID)] = true
			}
			if !got[ExtensionEntryIDPrefix+"qa-general"] {
				t.Fatalf("general entry was not carried: %v", got)
			}
			if got[ExtensionEntryIDPrefix+"qa-leader"] != tc.wantLeader {
				t.Errorf("main/leader entry carried = %v, want %v (selected %v)", got[ExtensionEntryIDPrefix+"qa-leader"], tc.wantLeader, got)
			}
			if got[ExtensionEntryIDPrefix+"qa-worker"] != tc.wantWorker {
				t.Errorf("worker entry carried = %v, want %v (selected %v)", got[ExtensionEntryIDPrefix+"qa-worker"], tc.wantWorker, got)
			}
		})
	}
}

func TestStandingOmitsProvenanceTailButRecallKeepsIt(t *testing.T) {
	where := &proto.AssistantEntryWhere{Mode: proto.AssistantEntryApplicabilityUnstated,
		Places: []proto.AssistantEntryPlace{{Kind: proto.AssistantEntryPlaceProject, ID: "qa-a", Name: "QA Origin"}}}
	entry := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "qa-tail", Text: "qa body", Where: where,
		Scope: proto.AssistantEntryScope{Executor: "any", Personal: true}}
	info := func(proto.AssistantEntry) sceneuse.InfoUse { return sceneuse.InfoUse{Known: true} }
	rule := func(in sceneuse.InfoUse, sc sceneuse.Scene) sceneuse.UsageRule {
		return sceneuse.BaseUsage(in, sc, sceneuse.Grant{})
	}
	for _, tc := range []struct {
		role     int
		name     string
		wantTail bool
	}{
		{RoleStanding, "standing", false},
		{RoleRecall, "recall", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := NewAssembly(Scene{}, tc.role, "qa body").
				WithSource("", true, nil, false).
				WithMemory(true, CurrentPlace(SystemPersona, "", "", "qa-main"), true, "main", qaNow, "en", nil).
				WithBudget(4096, tc.role == RoleStanding)
			selected, _ := SelectEntries([]proto.AssistantEntry{entry}, f, info, rule)
			if len(selected) != 1 {
				t.Fatalf("selected %d entries, want one", len(selected))
			}
			hasTail := strings.HasSuffix(selected[0].Text, " (from: QA Origin)")
			if hasTail != tc.wantTail {
				t.Fatalf("selected text = %q, tail present = %v, want %v", selected[0].Text, hasTail, tc.wantTail)
			}
		})
	}
}
