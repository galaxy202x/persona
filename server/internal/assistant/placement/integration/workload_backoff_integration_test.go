package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDispatchRecommendationWorkloadNormalizationAndEnforcement(t *testing.T) {
	svc, _, devs, _ := newIntegrationService(t, map[string]any{
		"enabled":       true,
		"dynamic_slots": "on",
	})

	// Configure a tight host (8 GiB available above a 4 GiB macOS floor -> 4 GiB headroom: fits standard 2.5 GiB,
	// rejects heavy 6 GiB) and a roomy host (24 GiB available above 2 GiB floor -> fits heavy).
	disk := proto.DiskSpace{Mount: "/", Total: 500 * testGiB, Free: 200 * testGiB}
	devs.mu.Lock()
	devs.machines["low-disk"].OS = "darwin"
	devs.machines["low-disk"].System = &proto.System{OS: "darwin", Arch: "arm64", Cores: 8}
	devs.samples["low-disk"] = makeSample(0.5, 16, 8, 0, disk)
	devs.machines["healthy-disk"].OS = "linux"
	devs.machines["healthy-disk"].System = &proto.System{OS: "linux", Arch: "amd64", Cores: 16}
	devs.samples["healthy-disk"] = makeSample(0.5, 64, 40, 0, disk)
	devs.samples["hub-box"] = makeSample(0.5, 16, 10, 0, disk)
	devs.mu.Unlock()

	post := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/placement/recommend", strings.NewReader(body))
		req.Header.Set(assistant.RoleHeader, "full")
		svc.ServeHTTP(rec, req)
		return rec
	}

	// Invalid workload is rejected with 400.
	if rec := post(`{"workload":"extreme"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid workload status=%d body=%s, want 400", rec.Code, rec.Body.String())
	}

	// Omitted workload defaults to standard, where low-disk (4 GiB headroom) is still eligible.
	stdRec := post(`{"candidate_machines":["low-disk","healthy-disk"]}`)
	if stdRec.Code != http.StatusOK {
		t.Fatalf("standard recommend status=%d body=%s", stdRec.Code, stdRec.Body.String())
	}
	var stdResp assistantwire.PlacementRecommendResponse
	if err := json.Unmarshal(stdRec.Body.Bytes(), &stdResp); err != nil {
		t.Fatal(err)
	}
	if !dispatchRecommendation(t, stdResp.Recommendations, "low-disk").Eligible {
		t.Fatalf("omitted/standard workload must keep low-disk eligible: %+v", stdResp.Recommendations)
	}

	// Unnormalized uppercase/padded " HEAVY " is normalized and excludes low-disk (4 GiB < 6 GiB), picking healthy-disk.
	heavyRec := post(`{"workload":" HEAVY ","candidate_machines":["low-disk","healthy-disk"]}`)
	if heavyRec.Code != http.StatusOK {
		t.Fatalf("heavy recommend status=%d body=%s", heavyRec.Code, heavyRec.Body.String())
	}
	var heavyResp assistantwire.PlacementRecommendResponse
	if err := json.Unmarshal(heavyRec.Body.Bytes(), &heavyResp); err != nil {
		t.Fatal(err)
	}
	if heavyResp.AutoMachineID != "healthy-disk" {
		t.Fatalf("heavy AutoMachineID = %q, want healthy-disk (%+v)", heavyResp.AutoMachineID, heavyResp)
	}
	lowRec := dispatchRecommendation(t, heavyResp.Recommendations, "low-disk")
	if lowRec.Eligible {
		t.Fatalf("heavy workload must exclude low-disk: %+v", lowRec)
	}
	dispatchExclusion(t, lowRec, "assistant-tasks.admission_slots")
}
