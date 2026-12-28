package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAdmissionSlowCandidateBackoffHTTPAndSettingsToolContract(t *testing.T) {
	ctx := context.Background()
	svc, hub, _, _ := newDiskService(t, settings.OrchestrationGuided, nil)

	doHTTP := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set(assistant.RoleHeader, "full")
		svc.ServeHTTP(rec, req)
		return rec
	}

	// 1. HTTP PUT rejects unknown fields inside slow_candidate_backoff and out-of-range values.
	for _, bad := range []string{
		`{"expected_revision":0,"settings":{"slow_candidate_backoff":{"enabeld":true}}}`,
		`{"expected_revision":0,"settings":{"slow_candidate_backoff":{"enabled":true,"probe_timeout_ms":9000}}}`,
		`{"expected_revision":0,"settings":{"slow_candidate_backoff":{"enabled":true,"cooldown_seconds":700}}}`,
		`{"expected_revision":0,"settings":{"slow_candidate_backoff":{"enabled":true,"max_candidates":40}}}`,
	} {
		if rec := doHTTP(http.MethodPut, "/api/v1/assistant/admission", bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("HTTP PUT %s = %d %s, want 400", bad, rec.Code, rec.Body.String())
		}
	}

	// 2. HTTP PUT keeps legacy unknown outer fields compatible and saves valid slow_candidate_backoff.
	good := `{"expected_revision":0,"settings":{"legacy_outer_compat":true,"slow_candidate_backoff":{"enabled":true,"probe_timeout_ms":1500,"cooldown_seconds":20,"max_candidates":4}}}`
	putRec := doHTTP(http.MethodPut, "/api/v1/assistant/admission", good)
	if putRec.Code != http.StatusOK {
		t.Fatalf("HTTP PUT valid = %d %s, want 200", putRec.Code, putRec.Body.String())
	}
	getRec := doHTTP(http.MethodGet, "/api/v1/assistant/admission", "")
	if getRec.Code != http.StatusOK {
		t.Fatalf("HTTP GET = %d %s, want 200", getRec.Code, getRec.Body.String())
	}
	var view assistantwire.AdmissionView
	if err := json.Unmarshal(getRec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	scb := view.Settings.SlowCandidateBackoff
	if view.Revision != 1 || scb == nil || !scb.Enabled || scb.ProbeTimeoutMS != 1500 || scb.CooldownSeconds != 20 || scb.MaxCandidates != 4 {
		t.Fatalf("saved admission view = rev %d, slow_candidate_backoff=%+v", view.Revision, scb)
	}

	// 3. persona_settings tool rejects unknown field inside slow_candidate_backoff before issuing any card.
	badTool := svc.Tool(ctx, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "busy",
		SessionID: "main-sess",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.admission","value":{"slow_candidate_backoff":{"enabeld":true}}}`),
	})
	if !badTool.IsError || !strings.Contains(resultText(badTool), "slow_candidate_backoff") {
		t.Fatalf("persona_settings unknown field = %+v, want slow_candidate_backoff error", badTool)
	}

	// 4. persona_settings list query finds assistant.admission via its slow_candidate_backoff documentation.
	listRes := svc.Tool(ctx, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "busy",
		SessionID: "main-sess",
		Arguments: json.RawMessage(`{"action":"list","query":"slow_candidate_backoff"}`),
	})
	if listRes.IsError || !strings.Contains(resultText(listRes), "assistant.admission") {
		t.Fatalf("persona_settings list query slow_candidate_backoff did not match assistant.admission: err=%v text=%q", listRes.IsError, resultText(listRes))
	}

	// 5. persona_settings proposal changing ONLY slow_candidate_backoff.enabled shows explicit diff on approval card.
	svc2, hub2, _, _ := newDiskService(t, settings.OrchestrationGuided, nil)
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- svc2.Tool(callCtx, assistant.ToolCall{
			Name:      "persona_settings",
			MachineID: "busy",
			SessionID: "main-sess",
			Arguments: json.RawMessage(`{"action":"set","key":"assistant.admission","value":{"legacy_outer_ok":1,"slow_candidate_backoff":{"enabled":true}}}`),
		})
	}()
	select {
	case card := <-hub2.cards:
		cancel()
		<-done
		if strings.Contains(card.Summary, "No line changes its value") {
			t.Fatalf("approval card collapsed enabled-only slow_candidate_backoff proposal:\n%s", card.Summary)
		}
		for _, want := range []string{"Slow-candidate placement backoff", "off", "on", "2500 ms", "45s", "32"} {
			if !strings.Contains(card.Summary, want) {
				t.Fatalf("approval card summary missing %q:\n%s", want, card.Summary)
			}
		}
	case <-time.After(3 * time.Second):
		cancel()
		<-done
		t.Fatal("timed out waiting for slow_candidate_backoff approval card")
	}
	_ = hub
}
