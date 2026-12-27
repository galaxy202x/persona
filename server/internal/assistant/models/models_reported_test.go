package models

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestReportedModelValidation(t *testing.T) {
	valid := []string{"", "   ", "model-alpha-20261118", "  gateway/model-alpha  ", strings.Repeat("a", maxReportedModelLen)}
	for _, v := range valid {
		models := []proto.ProviderModel{{ID: "gateway/team-model-alpha-cc", ReportedModel: v}}
		if err := (LauncherInput{Models: &models}).CheckProvider(); err != nil {
			t.Errorf("valid reported_model %q rejected: %v", v, err)
		}
	}
	invalid := []string{
		"model-alpha\nnext",
		"model-alpha\r",
		"model-alpha\x00",
		"model-alpha\x7f",
		strings.Repeat("a", maxReportedModelLen+1),
	}
	for _, v := range invalid {
		models := []proto.ProviderModel{{ID: "gateway/team-model-alpha-cc", ReportedModel: v}}
		if err := (LauncherInput{Models: &models}).CheckProvider(); err == nil {
			t.Errorf("invalid reported_model %q was accepted", v)
		}
	}
}

func TestReportedModelSaveRoundTripAndKeepReported(t *testing.T) {
	s, mux := launcherTestService(t)
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"type":"message","model":"model-alpha-20261118","content":[]}`))
	}))
	defer gw.Close()

	// 1. Initial save with reported_model and gateway-discovered metadata.
	createBody := `{
		"name": "team-gw",
		"base_url": "` + gw.URL + `",
		"api_key": "` + fakeKey + `",
		"model": "gateway/team-model-alpha-cc",
		"models": [{
			"id": "gateway/team-model-alpha-cc",
			"reported_model": "  model-alpha-20261118  ",
			"max_output_tokens": 16384,
			"image_input": true,
			"no_effort": false
		}]
	}`
	if code, raw := launcherCall(t, mux, "POST", "/api/v1/launchers", createBody); code != 200 {
		t.Fatalf("create failed: %d %s", code, raw)
	}
	stored, err := s.ReadStoredLaunchers(context.Background())
	if err != nil || len(stored) != 1 || len(stored[0].Models) != 1 {
		t.Fatalf("stored launchers: %+v err=%v", stored, err)
	}
	if got := stored[0].Models[0].ReportedModel; got != "model-alpha-20261118" {
		t.Fatalf("trimmed reported_model = %q, want model-alpha-20261118", got)
	}

	// 2. Older client update omits reported_model and reportedKeys: both stored values survive.
	olderUpdate := `{
		"base_url": "` + gw.URL + `",
		"model": "gateway/team-model-alpha-cc",
		"models": [{"id": "gateway/team-model-alpha-cc", "context_window": 1000000}]
	}`
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/launchers/team-gw", olderUpdate); code != 200 {
		t.Fatalf("older update failed: %d %s", code, raw)
	}
	stored, err = s.ReadStoredLaunchers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	m := stored[0].Models[0]
	if m.ReportedModel != "model-alpha-20261118" || m.MaxOutputTokens != 16384 || m.ImageInput == nil || !*m.ImageInput || m.ContextWindow != 1000000 {
		t.Fatalf("older client update lost preserved fields: %+v", m)
	}

	// 3. Newer client explicitly names reported_model="" to clear it while keeping max_output_tokens.
	clearUpdate := `{
		"base_url": "` + gw.URL + `",
		"model": "gateway/team-model-alpha-cc",
		"models": [{"id": "gateway/team-model-alpha-cc", "reported_model": "", "max_output_tokens": 16384, "image_input": true, "no_effort": false}]
	}`
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/launchers/team-gw", clearUpdate); code != 200 {
		t.Fatalf("clear update failed: %d %s", code, raw)
	}
	stored, err = s.ReadStoredLaunchers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stored[0].Models[0].ReportedModel != "" {
		t.Fatalf("explicit clear kept reported_model=%q", stored[0].Models[0].ReportedModel)
	}

	// 4. Setting reported_model to a new value updates it cleanly.
	editUpdate := `{
		"base_url": "` + gw.URL + `",
		"model": "gateway/team-model-alpha-cc",
		"models": [{"id": "gateway/team-model-alpha-cc", "reported_model": "model-alpha-v2", "no_effort": false}]
	}`
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/launchers/team-gw", editUpdate); code != 200 {
		t.Fatalf("edit update failed: %d %s", code, raw)
	}
	stored, err = s.ReadStoredLaunchers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stored[0].Models[0].ReportedModel != "model-alpha-v2" {
		t.Fatalf("edit update reported_model = %q, want model-alpha-v2", stored[0].Models[0].ReportedModel)
	}
}

func TestReconcileGatewayCatalogPreservesReportedModel(t *testing.T) {
	l := StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "team-gw",
			BaseURL: "https://gateway.example.test",
			Model:   "gateway/team-model-alpha-cc",
			Models: []proto.ProviderModel{
				{ID: "gateway/team-model-alpha-cc", ReportedModel: "model-alpha-20261118", ContextWindow: 1000000},
				{ID: "gateway/manual-alpha", ReportedModel: "model-manual-20261118", Manual: true},
			},
		},
		GatewayCatalog: &gatewayModelCatalog{
			Models: []proto.ProviderModel{
				{ID: "gateway/team-model-alpha-cc", Name: "Team Alpha"},
				{ID: "gateway/team-model-beta-cc", Name: "Team Beta"},
			},
		},
	}
	rows, unlisted := reconcileGatewayCatalog(l, nil)
	if len(unlisted) != 0 {
		t.Fatalf("unexpected unlisted: %v", unlisted)
	}
	got := map[string]string{}
	for _, r := range rows {
		got[r.ID] = r.ReportedModel
	}
	want := map[string]string{
		"gateway/team-model-alpha-cc": "model-alpha-20261118",
		"gateway/team-model-beta-cc":  "",
		"gateway/manual-alpha":        "model-manual-20261118",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("reconcileGatewayCatalog reported_model = %v, want %v", got, want)
	}
}

func TestProviderTestCapturesReportedModelAcrossProtocols(t *testing.T) {
	_, mux := launcherTestService(t)

	cases := []struct {
		name         string
		api          string
		contentType  string
		body         string
		wantOK       bool
		wantReported string
	}{
		{
			name:         "messages json",
			api:          "messages",
			contentType:  "application/json",
			body:         `{"id":"msg_1","type":"message","role":"assistant","model":"model-alpha-20261118","content":[{"type":"text","text":"ok"}]}`,
			wantOK:       true,
			wantReported: "model-alpha-20261118",
		},
		{
			name:         "messages sse",
			api:          "messages",
			contentType:  "text/event-stream",
			body:         "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"model-alpha-20261118\"}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
			wantOK:       true,
			wantReported: "model-alpha-20261118",
		},
		{
			name:         "messages unparseable body still passes without reported_model",
			api:          "messages",
			contentType:  "text/plain",
			body:         "ok",
			wantOK:       true,
			wantReported: "",
		},
		{
			name:         "messages synthetic placeholder ignored",
			api:          "messages",
			contentType:  "application/json",
			body:         `{"type":"message","model":"<synthetic>","content":[]}`,
			wantOK:       true,
			wantReported: "",
		},
		{
			name:         "responses sse response.model",
			api:          "responses",
			contentType:  "text/event-stream",
			body:         "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"model\":\"model-alpha-20261118\"}}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"model\":\"model-alpha-20261118\"}}\n\n",
			wantOK:       true,
			wantReported: "model-alpha-20261118",
		},
		{
			name:         "responses sse without model still passes",
			api:          "responses",
			contentType:  "text/event-stream",
			body:         "event: response.completed\ndata: {\"type\":\"response.completed\"}\n\n",
			wantOK:       true,
			wantReported: "",
		},
		{
			name:         "responses sse failed omits reported_model",
			api:          "responses",
			contentType:  "text/event-stream",
			body:         "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"model\":\"model-alpha-20261118\"}}\n\nevent: response.failed\ndata: {\"type\":\"response.failed\"}\n\n",
			wantOK:       false,
			wantReported: "",
		},
		{
			name:         "chat completions sse",
			api:          "chat",
			contentType:  "text/event-stream",
			body:         "data: {\"id\":\"cmpl_1\",\"model\":\"model-alpha-20261118\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\ndata: {\"id\":\"cmpl_1\",\"model\":\"model-alpha-20261118\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
			wantOK:       true,
			wantReported: "model-alpha-20261118",
		},
		{
			name:         "chat completions sse without model still passes",
			api:          "chat",
			contentType:  "text/event-stream",
			body:         "data: {\"id\":\"cmpl_1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
			wantOK:       true,
			wantReported: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer gw.Close()
			payload, _ := json.Marshal(map[string]any{
				"base_url": gw.URL,
				"api_key":  fakeKey,
				"api":      tc.api,
				"model":    "gateway/team-model-alpha-cc",
			})
			out := probeResult(t, mux, "/api/v1/launchers/test", string(payload))
			if out["ok"] != tc.wantOK {
				t.Fatalf("ok = %v, want %v (out=%v)", out["ok"], tc.wantOK, out)
			}
			// Backward-compatible semantics: "model" always stays the requested model ID.
			if out["model"] != "gateway/team-model-alpha-cc" {
				t.Fatalf("model = %v, want gateway/team-model-alpha-cc", out["model"])
			}
			gotReported, hasReported := out["reported_model"]
			if tc.wantReported == "" {
				if hasReported {
					t.Fatalf("unexpected reported_model = %v", gotReported)
				}
			} else if gotReported != tc.wantReported {
				t.Fatalf("reported_model = %v, want %q", gotReported, tc.wantReported)
			}
		})
	}
}

func TestDecorateReportedModelsForAssistantAndAgentSessions(t *testing.T) {
	s, mux := launcherTestService(t)
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"type":"message","content":[]}`))
	}))
	defer gw.Close()

	// Create two providers: one with reported_model on one of two models, one with none.
	gwBody := `{
		"name": "team-gw",
		"base_url": "` + gw.URL + `",
		"api_key": "` + fakeKey + `",
		"model": "gateway/team-model-alpha-cc[1m]",
		"opus_model": "gateway/team-model-alpha-cc",
		"sonnet_model": "gateway/team-model-beta-cc",
		"models": [
			{"id": "gateway/team-model-alpha-cc", "reported_model": "model-alpha-20261118", "no_effort": false},
			{"id": "gateway/team-model-beta-cc", "no_effort": false}
		]
	}`
	if code, raw := launcherCall(t, mux, "POST", "/api/v1/launchers", gwBody); code != 200 {
		t.Fatalf("create team-gw failed: %d %s", code, raw)
	}
	plainBody := `{
		"name": "plain-gw",
		"base_url": "` + gw.URL + `",
		"api_key": "` + fakeKey + `",
		"model": "model-plain",
		"models": [{"id": "model-plain", "no_effort": false}]
	}`
	if code, raw := launcherCall(t, mux, "POST", "/api/v1/launchers", plainBody); code != 200 {
		t.Fatalf("create plain-gw failed: %d %s", code, raw)
	}

	reqAlpha := "gateway/team-model-alpha-cc[1m]"
	reqPlain := "model-plain"
	list := []proto.Session{
		{MachineID: "m1", SessionID: "assistant-1", Assistant: true, Launcher: "team-gw", RequestedModel: &reqAlpha, Model: "model-alpha-20261118"},
		{MachineID: "m1", SessionID: "agent-1", Assistant: false, Launcher: "team-gw", RequestedModel: &reqAlpha, Model: "model-alpha-20261118"},
		{MachineID: "m1", SessionID: "agent-plain", Assistant: false, Launcher: "plain-gw", RequestedModel: &reqPlain, Model: "model-plain"},
	}

	s.DecorateReportedModels(context.Background(), list)

	wantMap := map[string]string{
		"gateway/team-model-alpha-cc": "model-alpha-20261118",
		"default":                     "model-alpha-20261118",
		"opus":                        "model-alpha-20261118",
	}
	for _, idx := range []int{0, 1} {
		row := list[idx]
		if !reflect.DeepEqual(row.ReportedModels(), wantMap) {
			t.Errorf("row %s ReportedModels() = %v, want %v", row.SessionID, row.ReportedModels(), wantMap)
		}
		// Never mutate RequestedModel or Model.
		if row.RequestedModel == nil || *row.RequestedModel != reqAlpha || row.Model != "model-alpha-20261118" {
			t.Errorf("row %s mutated requested/answered model: req=%v model=%q", row.SessionID, row.RequestedModel, row.Model)
		}
		// sonnet_model points at beta (no reported_model), so sonnet must not inherit alpha's mapping.
		if _, leaked := row.ReportedModels()["sonnet"]; leaked {
			t.Errorf("row %s leaked sonnet mapping: %v", row.SessionID, row.ReportedModels())
		}
	}
	if list[2].ReportedModels() != nil || list[2].Hierarchy != nil {
		t.Errorf("plain-gw session should not allocate Hierarchy: %+v", list[2].Hierarchy)
	}

	// Clearing reported_model removes the session projection on next decoration.
	clearBody := `{
		"base_url": "` + gw.URL + `",
		"model": "gateway/team-model-alpha-cc[1m]",
		"opus_model": "gateway/team-model-alpha-cc",
		"sonnet_model": "gateway/team-model-beta-cc",
		"models": [
			{"id": "gateway/team-model-alpha-cc", "reported_model": "", "no_effort": false},
			{"id": "gateway/team-model-beta-cc", "no_effort": false}
		]
	}`
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/launchers/team-gw", clearBody); code != 200 {
		t.Fatalf("clear team-gw failed: %d %s", code, raw)
	}
	s.DecorateReportedModels(context.Background(), list)
	if list[0].ReportedModels() != nil || list[0].Hierarchy != nil || list[1].ReportedModels() != nil || list[1].Hierarchy != nil {
		t.Errorf("clearing reported_model left stale projection: %+v / %+v", list[0].Hierarchy, list[1].Hierarchy)
	}

	// PrepareAssistantModel wires ModelPick and derives RequestedModel without altering other fields.
	var picked proto.Session
	PrepareAssistantModel(&picked, &proto.ModelPick{Launcher: "team-gw", Model: "gateway/team-model-alpha-cc"})
	if picked.ModelPick == nil || picked.RequestedModel == nil || *picked.RequestedModel != "gateway/team-model-alpha-cc" {
		t.Errorf("PrepareAssistantModel failed: pick=%+v req=%v", picked.ModelPick, picked.RequestedModel)
	}
}
