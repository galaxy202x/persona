package closeout

import "testing"

func TestExplicitlyNATrustsOnlyCompleteFacts(t *testing.T) {
	report := "Done.\n\n### Persona work report\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n\n---"
	if !ExplicitlyNA(report) {
		t.Fatal("explicit n/a report must count as explicitly N/A")
	}
	block := `<closeout status="done" merged="n/a" deployed="n/a">did: x</closeout>`
	if !ExplicitlyNA(block) {
		t.Fatal("explicit n/a closeout block must count as explicitly N/A")
	}
	padded := `<closeout status="done" merged=" n/a " deployed=" N/A ">did: x</closeout>`
	if !ExplicitlyNA(padded) {
		t.Fatal("whitespace-padded n/a closeout block accepted by Parse must count as explicitly N/A")
	}
	for _, bad := range []string{
		`<closeout status="done" merged="n/a">did: x</closeout>`,
		`<closeout status="done" merged="n/a" deployed="n/a" merged="n/a">did: x</closeout>`,
		`<closeout status="done" merged="yes" deployed="n/a">did: x</closeout>`,
		`<closeout status="done" x-merged="n/a" x-deployed="n/a">did: x</closeout>`,
		`<notcloseout status="done" merged="n/a" deployed="n/a">did: x</notcloseout>`,
		"no closeout",
	} {
		if ExplicitlyNA(bad) {
			t.Fatalf("incomplete or conflicting facts must not be N/A: %q", bad)
		}
	}
}
