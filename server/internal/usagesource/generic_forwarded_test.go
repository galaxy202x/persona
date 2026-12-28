package usagesource

import (
	"encoding/json"
	"testing"
)

func TestGenericForwardedMetadata(t *testing.T) {
	for _, tc := range []struct{ name, fields, window, wantID, wantLabel string }{
		{"older feed", "", "", "", ""},
		{"legacy field type", `"account_label":42,`, "", "", ""},
		{"display only", `"account_label":"  Writing  ",`, "", "", "Writing"},
		{"hub snapshot", `"local":true,"account_label":"Writing",`, "", "row", "Writing"},
		{"failed source", `"local":true,"problem":"failed",`, "", "", ""},
		{"fallback", `"local":true,"reading_source":"rollout",`, "", "", ""},
		{"quota protection", `"local":true,`, `"protect_percent":80,`, "", ""},
		{"fallback balance", `"local":true,"balance":{},`, "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var a genericAccount
			body := `{"id":"row",` + tc.fields + `"sampled_at":"2026-01-01T00:00:00Z","windows":[{` + tc.window + `"label":"7d","used_percent":30}]}`
			if err := json.Unmarshal([]byte(body), &a); err != nil {
				t.Fatal(err)
			}
			got := a.forwarded(1)
			if tc.wantID == "" && tc.wantLabel == "" {
				if got != nil {
					t.Fatalf("unexpected metadata: %+v", got)
				}
			} else if got == nil || string(got.ID) != tc.wantID || got.AccountLabel != tc.wantLabel {
				t.Fatalf("wrong forwarded metadata: %+v", got)
			}
		})
	}
}
