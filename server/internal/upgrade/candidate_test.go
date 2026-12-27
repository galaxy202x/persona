package upgrade

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// legacyPreflightRequest mirrors the strict decoder of a candidate build from
// before per-unit build units existed: its client entries have no platform or
// channel fields.
type legacyPreflightRequest struct {
	Format   int             `json:"format"`
	Policy   json.RawMessage `json:"policy"`
	Snapshot struct {
		Build    int64 `json:"build"`
		Protocol int   `json:"protocol"`
		Clients  []struct {
			Build          int  `json:"build,omitempty"`
			Protocol       int  `json:"protocol,omitempty"`
			MinHubProtocol int  `json:"min_hub_protocol,omitempty"`
			Active         bool `json:"active,omitempty"`
			Initiating     bool `json:"initiating,omitempty"`
		} `json:"clients"`
		DatabaseGenerations *struct {
			Hub     int64 `json:"hub"`
			Manager int   `json:"manager,omitempty"`
		} `json:"database_generations"`
	} `json:"snapshot"`
}

func marshalPreflightRequest(t *testing.T, rules hubPolicyWire, snapshot hubSnapshotWire) []byte {
	t.Helper()
	raw, err := json.Marshal(candidateRequest{
		Format:   preflightFormat,
		Policy:   rules,
		Snapshot: snapshot,
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// Without declared build floors the wire must stay byte-compatible with the
// format-1 candidates that decode unknown fields strictly. The caller's
// snapshot and its client slice must remain untouched.
func TestPreflightCandidateSnapshotWithoutFloorsOmitsBuildUnits(t *testing.T) {
	policy, err := ParseHubPolicy([]byte(`{"format":1}`))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := policy.NewSnapshot(10, 1)
	snapshot.AddClient(NewClientIdentity("ios-app", "", 900, 2, 1), true, false)
	snapshot.AddClient(NewClientIdentity("android", "beta", 200001, 2, 1), false, true)

	wire := preflightCandidateSnapshot(policy.rules, snapshot.data)
	raw := marshalPreflightRequest(t, policy.rules, wire)
	if strings.Contains(string(raw), `"platform"`) || strings.Contains(string(raw), `"channel"`) {
		t.Fatalf("build-unit fields leaked to legacy candidate: %s", raw)
	}

	var legacy legacyPreflightRequest
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&legacy); err != nil {
		t.Fatalf("legacy strict decode rejected request: %v\n%s", err, raw)
	}
	if len(legacy.Snapshot.Clients) != 2 || legacy.Snapshot.Clients[0].Build != 900 {
		t.Fatalf("legacy clients = %+v", legacy.Snapshot.Clients)
	}

	// The caller-owned snapshot keeps its normalized identities.
	if snapshot.data.Clients[0].Platform != "ios" || snapshot.data.Clients[1].Channel != "beta" {
		t.Fatalf("caller snapshot mutated: %+v", snapshot.data.Clients)
	}
	// Clearing happens on an independent slice copy.
	wire.Clients[0].Build = 1
	if snapshot.data.Clients[0].Build == 1 {
		t.Fatal("projected client slice aliases the caller snapshot")
	}
}

// A declaration carrying per-unit floors is new enough to understand build
// units, so the identity fields stay on the wire and evaluation applies the
// floors to the caller's snapshot.
func TestPreflightCandidateSnapshotWithFloorsCarriesBuildUnits(t *testing.T) {
	policy, err := ParseHubPolicy([]byte(`{"format":1,"client":{"build_floors":{"ios":1000,"android/beta":200001}}}`))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := policy.NewSnapshot(1, 1)
	snapshot.AddClient(NewClientIdentity("ios", "", 900, 2, 1), true, false)             // below the ios floor
	snapshot.AddClient(NewClientIdentity("android", "beta", 200001, 2, 1), false, false) // at the beta floor

	wire := preflightCandidateSnapshot(policy.rules, snapshot.data)
	raw := marshalPreflightRequest(t, policy.rules, wire)
	if !strings.Contains(string(raw), `"platform":"ios"`) ||
		!strings.Contains(string(raw), `"channel":"beta"`) {
		t.Fatalf("build-unit identity missing from request: %s", raw)
	}

	var incompatible bool
	for _, check := range policy.Evaluate(snapshot) {
		if IsClientIncompatibility(check) {
			incompatible = true
		}
	}
	if !incompatible {
		t.Fatal("ios client below declared floor was not rejected")
	}
}
