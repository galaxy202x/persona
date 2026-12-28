package record

import "testing"

func TestPreserveRouterStateKeepsUnknownProfile(t *testing.T) {
	profile := ""
	prompt := ""
	preassigned := ""
	startOp := ""
	PreserveRouterState(&profile, &prompt, &preassigned, &startOp, "future-restricted", "Strict rules", "pre-1", "op-1")
	if profile != "future-restricted" {
		t.Fatalf("PreserveRouterState cleared unknown stored profile: got %q, want future-restricted", profile)
	}
	if prompt != "Strict rules" || preassigned != "pre-1" || startOp != "op-1" {
		t.Fatalf("PreserveRouterState lost metadata: prompt=%q pre=%q op=%q", prompt, preassigned, startOp)
	}
}
