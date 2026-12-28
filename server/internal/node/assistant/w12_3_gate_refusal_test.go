package assistant

import "testing"

// Who refused a gated command: what the owner wrote on its card stays theirs. A refusal without words is told in the gate's sentence,
// which is Persona's, whoever tapped.
func TestGateRefusalNamesWhoRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		note, want string
		owners     bool
	}{
		"the owner's words":       {"Send it to the other group.", "Send it to the other group.", true},
		"no words, or the gate's": {"", "Not agreed.", false},
	} {
		if got := GateRefusal(tc.note, "Not agreed."); got.Message != tc.want || (got.Reason == "") != tc.owners {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
