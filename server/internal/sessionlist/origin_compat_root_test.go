package sessionlist

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// Migrated from hub/sessions_pane_source_test.go. By value, by pointer and as a slice element: the last two would
// pick Session's promoted MarshalJSONTo.
func TestRuntimeOriginSummaryCompatibility(t *testing.T) {
	summary := RuntimeSummary(proto.Session{StartedByPersona: true, Host: "paseo", Background: []proto.BackgroundTask{{ID: "bg"}}})
	for _, v := range []any{summary, &summary, []runtimeRowSummary{summary}} {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if raw[0] == '[' {
			raw = raw[1 : len(raw)-1]
		}
		checkOriginSummaryWire(t, raw)
	}
}

func checkOriginSummaryWire(t *testing.T, raw []byte) {
	t.Helper()
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{"started_by_persona": true, compat.StartedField: true, "pane_source": "desktop", "host": "paseo", "waiting": true, "background_count": float64(1)} {
		if wire[key] != want {
			t.Fatalf("%s=%v want %v", key, wire[key], want)
		}
	}
}
