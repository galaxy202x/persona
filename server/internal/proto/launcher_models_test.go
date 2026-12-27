package proto

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestStartModelCapabilityIsOptionalOnTheWire(t *testing.T) {
	for _, tc := range []struct {
		wire      string
		supported bool
	}{
		{`{"agent":"omp","models":[]}`, false},
		{`{"agent":"omp","models":[],"supports_start_model":true}`, true},
	} {
		var response LauncherModels
		if err := json.Unmarshal([]byte(tc.wire), &response); err != nil || response.SupportsStartModel != tc.supported {
			t.Fatalf("decoded %s as %+v: %v", tc.wire, response, err)
		}
		encoded, err := json.Marshal(response)
		if err != nil || string(encoded) != tc.wire {
			t.Fatalf("encoded %+v as %s: %v", response, encoded, err)
		}
	}
}

func TestPanesResponseJSON(t *testing.T) {
	b, err := json.Marshal(PanesResponse{Hosts: []PaneHost{{Kind: "herdr", Panes: []PaneItem{{Pane: "w1:p1", Terminal: "pane:w1:p1"}}}}})
	if err != nil || !strings.Contains(string(b), `"terminal":"pane:w1:p1"`) || strings.Contains(string(b), "session_id") ||
		strings.Contains(string(b), "abilities") { // unset abilities read as an older node's: the clients' own table
		t.Errorf("json = %s, %v", b, err)
	}
}
