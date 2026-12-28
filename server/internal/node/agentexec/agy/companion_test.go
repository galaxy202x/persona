package agy

import "testing"

func TestAgyCompanionStateRoundTripsAndRefusesOthers(t *testing.T) {
	blob, err := CompanionState{Instance: "agy-node-1", Socket: "/run/runtime.sock", AgyBin: "/opt/agy", PackageHash: "abc"}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeCompanionState(blob)
	if err != nil {
		t.Fatal(err)
	}
	if got.Schema != companionSchema || got.Instance != "agy-node-1" || got.Socket != "/run/runtime.sock" ||
		got.AgyBin != "/opt/agy" || got.PackageHash != "abc" {
		t.Fatalf("decoded %+v", got)
	}
	for name, blob := range map[string]string{
		"not json":       "{",
		"another schema": `{"schema":"persona.agy-companion/v0","instance":"agy-node-1"}`,
		"no instance":    `{"schema":"` + companionSchema + `"}`,
	} {
		if _, err := DecodeCompanionState([]byte(blob)); err == nil {
			t.Errorf("%s: decoded", name)
		}
	}
}
