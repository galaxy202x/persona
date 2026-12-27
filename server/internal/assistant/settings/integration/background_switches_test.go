package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
)

// The switches of the background and suggestion features show what is in effect: their default while nothing is saved,
// then what the owner chose, also when it equals the default.
func TestBackgroundSwitchEffectiveValues(t *testing.T) {
	for key, unset := range map[string]bool{
		"inbox_triage_enabled": true, "inbox_translate_enabled": true, "schedules_paused": false, "rule_suggestions_enabled": true,
	} {
		t.Run(key, func(t *testing.T) {
			hub := newBatchTestHub("en", true, assistant.Device{ID: "server", Name: "Server", Home: "/home/dev", Online: true})
			svc := newTwoTierService(t, hub, newDurableBatchMemStore())
			shown := func(method, body string) bool {
				t.Helper()
				rec := assistantHTTPRequest(t, svc, method, "/api/v1/assistant", "assistant", "full", body)
				var view map[string]json.RawMessage
				if err := json.Unmarshal(rec.Body.Bytes(), &view); rec.Code != http.StatusOK || err != nil {
					t.Fatalf("%s %s: %d %v %s", method, body, rec.Code, err, rec.Body)
				}
				var on bool
				if err := json.Unmarshal(view[key], &on); err != nil {
					t.Fatalf("%s %s: %s = %s: %v", method, body, key, view[key], err)
				}
				return on
			}
			if got := shown(http.MethodGet, ""); got != unset {
				t.Fatalf("with nothing saved: %t, want %t", got, unset)
			}
			for _, on := range []bool{false, true} {
				put := shown(http.MethodPut, fmt.Sprintf(`{%q:%t}`, key, on))
				if got := shown(http.MethodGet, ""); put != on || got != on {
					t.Fatalf("saved %t: answered %t, read back %t", on, put, got)
				}
			}
			// A write of something else keeps it.
			shown(http.MethodPut, fmt.Sprintf(`{%q:false}`, key))
			if shown(http.MethodPut, `{"next_suggestions":true}`) {
				t.Fatal("another setting's write switched it back on")
			}
		})
	}
}
