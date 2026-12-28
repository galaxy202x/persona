package placement

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/loadadmit"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

func TestResolveWorkloadNormalizesAndDefaults(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"", loadadmit.WorkloadStandard},
		{"   ", loadadmit.WorkloadStandard},
		{"light", loadadmit.WorkloadLight},
		{" LIGHT ", loadadmit.WorkloadLight},
		{"standard", loadadmit.WorkloadStandard},
		{" Standard ", loadadmit.WorkloadStandard},
		{"heavy", loadadmit.WorkloadHeavy},
		{" HEAVY ", loadadmit.WorkloadHeavy},
		{"unknown", loadadmit.WorkloadStandard},
	}
	for _, tc := range cases {
		if got := ResolveWorkload(tc.raw); got != tc.want {
			t.Errorf("ResolveWorkload(%q) = %q, want %q", tc.raw, got, tc.want)
		}
		if got := ResolveWorkloadArg(tc.raw); got != tc.want {
			t.Errorf("ResolveWorkloadArg(%q) = %q, want %q", tc.raw, got, tc.want)
		}
		if got := TaskWorkload(&assistantwire.PlacementConstraints{Workload: tc.raw}); got != tc.want {
			t.Errorf("TaskWorkload(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	if got := ResolveWorkloadArg(); got != loadadmit.WorkloadStandard {
		t.Fatalf("ResolveWorkloadArg() = %q, want %q", got, loadadmit.WorkloadStandard)
	}
	if got := TaskWorkload(nil); got != loadadmit.WorkloadStandard {
		t.Fatalf("TaskWorkload(nil) = %q, want %q", got, loadadmit.WorkloadStandard)
	}
}

func TestNormalizePlacementRecommendRequestWorkload(t *testing.T) {
	req, err := NormalizePlacementRecommendRequest(assistantwire.PlacementRecommendRequest{
		OS:       "LINUX",
		Workload: " HEAVY ",
	})
	if err != nil {
		t.Fatalf("NormalizePlacementRecommendRequest valid workload: %v", err)
	}
	if req.OS != "linux" || req.Workload != loadadmit.WorkloadHeavy {
		t.Fatalf("normalized req = %+v, want os=linux workload=heavy", req)
	}
	omitted, err := NormalizePlacementRecommendRequest(assistantwire.PlacementRecommendRequest{})
	if err != nil {
		t.Fatalf("NormalizePlacementRecommendRequest omitted workload: %v", err)
	}
	if omitted.Workload != "" || ResolveWorkload(omitted.Workload) != loadadmit.WorkloadStandard {
		t.Fatalf("omitted workload = %q, resolved = %q", omitted.Workload, ResolveWorkload(omitted.Workload))
	}
	if _, err := NormalizePlacementRecommendRequest(assistantwire.PlacementRecommendRequest{Workload: "extreme"}); err == nil || !strings.Contains(err.Error(), "workload") {
		t.Fatalf("invalid workload err = %v, want workload error", err)
	}
}

func TestResolveWorkloadMatchesPlatformConstraintsProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		token := rapid.SampledFrom([]string{"", "light", "standard", "heavy", "LIGHT", "Standard", "HEAVY", "extreme", "gpu"}).Draw(rt, "token")
		padL := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "padL")
		padR := rapid.SampledFrom([]string{"", " ", "\n"}).Draw(rt, "padR")
		raw := padL + token + padR

		got := ResolveWorkload(raw)
		if got != loadadmit.WorkloadLight && got != loadadmit.WorkloadStandard && got != loadadmit.WorkloadHeavy {
			rt.Fatalf("ResolveWorkload(%q) returned non-canonical %q", raw, got)
		}
		_, norm, _, err := admissionline.NormalizePlatformConstraints("", raw, nil, 0, 0)
		if err != nil || norm == "" {
			if got != loadadmit.WorkloadStandard {
				rt.Fatalf("ResolveWorkload(%q) = %q, want standard on err=%v norm=%q", raw, got, err, norm)
			}
			return
		}
		if got != norm {
			rt.Fatalf("ResolveWorkload(%q) = %q, want %q", raw, got, norm)
		}
	})
}
