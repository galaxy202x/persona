package upgrade

import (
	"encoding/json"
	"maps"
	"reflect"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestWithBuildFloorsDoesNotMutateReceiverOrRace(t *testing.T) {
	base, err := ParseHubPolicy([]byte(`{"format":1,"client":{"min_client_protocol":2,"build_floors":{"ios":100}}}`))
	if err != nil {
		t.Fatal(err)
	}
	derived := base.WithBuildFloors(map[string]int64{
		"ios":          200,
		"android/beta": 50,
	})

	if got := base.rules.Client.BuildFloors["ios"]; got != 100 {
		t.Fatalf("receiver ios floor mutated to %d, want 100", got)
	}
	if _, leaked := base.rules.Client.BuildFloors["android/beta"]; leaked {
		t.Fatalf("receiver gained android/beta floor from derived copy: %v", base.rules.Client.BuildFloors)
	}
	if got := derived.rules.Client.BuildFloors["ios"]; got != 200 {
		t.Fatalf("derived ios floor = %d, want 200", got)
	}
	if got := derived.rules.Client.BuildFloors["android/beta"]; got != 50 {
		t.Fatalf("derived android/beta floor = %d, want 50", got)
	}

	// Concurrent derivation alongside CheckClientIdentity on the shared base policy must be race-free.
	var wg sync.WaitGroup
	id := NewClientIdentity("ios", "", 150, 2, 1)
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range 64 {
				if got := base.CheckClientIdentity(proto.Protocol, id); got != ClientCompatible() {
					t.Errorf("base CheckClientIdentity = %v, want compatible", got)
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range 64 {
				alt := base.WithBuildFloors(map[string]int64{"ios": 999, "harmony": 10})
				if got := alt.CheckClientIdentity(proto.Protocol, id); got != ClientTooOld() {
					t.Errorf("alt CheckClientIdentity = %v, want app_too_old", got)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestCompiledHubPolicyPreservesCheckClientFloor(t *testing.T) {
	source := `{"format":1,"client":{"min_client_protocol":2,"check_client_hub_floor":true,"build_floors":{"ios":100}}}`
	raw, err := compiledHubPolicy([]byte(source), Registry{})
	if err != nil {
		t.Fatal(err)
	}
	compiled, err := ParseHubPolicy(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !compiled.rules.Client.CheckClientFloor {
		t.Fatalf("compiledHubPolicy dropped check_client_hub_floor: %s", raw)
	}
	if !compiled.ReadsClients() {
		t.Fatalf("compiled policy with check_client_hub_floor=true must read clients: %s", raw)
	}
	declared, err := ParseHubPolicy([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	if err := declared.rules.verifyCompiled([]byte(source), Registry{}); err != nil {
		t.Fatalf("verifyCompiled rejected declaration with check_client_hub_floor=true: %v", err)
	}
}

func TestHubPolicyImmutabilityAndCompilePreservationProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		keys := []string{"ios", "android", "android/beta", "harmony", "macos/beta"}
		baseFloors := map[string]int64{}
		for _, k := range keys {
			if rapid.Bool().Draw(rt, "base_has_"+k) {
				baseFloors[k] = rapid.Int64Range(0, 1000).Draw(rt, "base_val_"+k)
			}
		}
		overlayFloors := map[string]int64{}
		for _, k := range keys {
			if rapid.Bool().Draw(rt, "over_has_"+k) {
				overlayFloors[k] = rapid.Int64Range(0, 1000).Draw(rt, "over_val_"+k)
			}
		}
		base := HubPolicy{}.WithBuildFloors(baseFloors)
		before := maps.Clone(base.rules.Client.BuildFloors)

		derived := base.WithBuildFloors(overlayFloors)
		if !reflect.DeepEqual(base.rules.Client.BuildFloors, before) {
			rt.Fatalf("WithBuildFloors mutated receiver: got %v, want %v", base.rules.Client.BuildFloors, before)
		}
		for k, v := range overlayFloors {
			if got := derived.rules.Client.BuildFloors[k]; got != v {
				rt.Fatalf("derived[%q] = %d, want %d", k, got, v)
			}
		}

		checkFloor := rapid.Bool().Draw(rt, "check_client_hub_floor")
		src := hubPolicyWire{
			hubRequirements: hubRequirements{Format: preflightFormat},
			Client: clientRule{
				MinAppBuild:       proto.MinAppBuild,
				MinClientProtocol: proto.MinClientProtocol,
				CheckClientFloor:  checkFloor,
				BuildFloors:       maps.Clone(baseFloors),
			},
		}
		if len(src.Client.BuildFloors) == 0 {
			src.Client.BuildFloors = nil
		}
		raw, err := compiledHubPolicy(mustMarshalPolicy(rt, src), Registry{})
		if err != nil {
			rt.Fatalf("compiledHubPolicy: %v", err)
		}
		parsed, err := ParseHubPolicy(raw)
		if err != nil {
			rt.Fatalf("ParseHubPolicy: %v", err)
		}
		if parsed.rules.Client.CheckClientFloor != checkFloor {
			rt.Fatalf("CheckClientFloor = %v, want %v (raw=%s)", parsed.rules.Client.CheckClientFloor, checkFloor, raw)
		}
		if !reflect.DeepEqual(parsed.rules.Client.BuildFloors, src.Client.BuildFloors) {
			rt.Fatalf("BuildFloors = %v, want %v", parsed.rules.Client.BuildFloors, src.Client.BuildFloors)
		}
		if err := parsed.rules.verifyCompiled(mustMarshalPolicy(rt, src), Registry{}); err != nil {
			rt.Fatalf("verifyCompiled failed: %v", err)
		}
	})
}

func mustMarshalPolicy(rt *rapid.T, w hubPolicyWire) []byte {
	rt.Helper()
	b, err := json.Marshal(w)
	if err != nil {
		rt.Fatalf("marshal: %v", err)
	}
	return b
}
