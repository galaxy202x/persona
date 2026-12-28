package agentexec_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

func TestLookupFamilyPrecedence(t *testing.T) {
	cases := []struct {
		name string
		ev   agentexec.LookupEvidence
		want agentexec.Family
		ok   bool
	}{
		{name: "profile wins", ev: agentexec.LookupEvidence{Name: "agy-profile:work", Profile: true, ManagedAgent: "codex"}, want: agentexec.FamilyAgy, ok: true},
		{name: "managed row", ev: agentexec.LookupEvidence{Name: "wrap", ManagedAgent: "codex"}, want: agentexec.FamilyCodex, ok: true},
		{name: "remote before plain name", ev: agentexec.LookupEvidence{Name: "agy-remote-cli", RemoteAgent: true}, want: agentexec.FamilyAgy, ok: true},
		{name: "plain claude", ev: agentexec.LookupEvidence{Name: "claude"}, want: agentexec.FamilyClaude, ok: true},
		{name: "runtime advertisement", ev: agentexec.LookupEvidence{Name: "shared", RuntimeAgent: "dsh"}, want: agentexec.Family("dsh"), ok: true},
		{name: "miss", ev: agentexec.LookupEvidence{Name: "unknown-script"}, ok: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := agentexec.LookupFamily(tc.ev)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("LookupFamily = (%q,%v), want (%q,%v)", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestProbeFamilyRules(t *testing.T) {
	if got := agentexec.ProbeFamily("codex", "whatever"); got != agentexec.FamilyCodex {
		t.Fatalf("probe agent wins: %q", got)
	}
	if got := agentexec.ProbeFamily("", "cursor"); got != agentexec.FamilyCursor {
		t.Fatalf("cursor name rule: %q", got)
	}
	if got := agentexec.ProbeFamily("", "some-other-cli"); got != agentexec.FamilyClaude {
		t.Fatalf("empty probe keeps claude compatibility: %q", got)
	}
}
