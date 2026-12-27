package proto

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestProjectGroupWireRoundTrip(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "fixtures", "project-groups", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixtures struct {
		Cases []struct {
			Name     string          `json:"name"`
			Input    json.RawMessage `json:"input"`
			Expected json.RawMessage `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, data json.RawMessage, message any) {
		t.Helper()
		if err := json.Unmarshal(data, message); err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		var want, got any
		if json.Unmarshal(data, &want) != nil || json.Unmarshal(encoded, &got) != nil || !reflect.DeepEqual(want, got) {
			t.Fatalf("wire fields changed from %s to %s", data, encoded)
		}
	}
	seen := make(map[ProjectGroupOperation]bool)
	for _, c := range fixtures.Cases {
		t.Run(c.Name, func(t *testing.T) {
			var request ProjectGroupsRequest
			check(t, c.Input, &request)
			if !request.Op.Valid() {
				t.Fatalf("unexpected operation %q", request.Op)
			}
			seen[request.Op] = true
			if c.Expected != nil {
				check(t, c.Expected, &ProjectGroupsResult{})
			}
		})
	}
	for _, op := range ProjectGroupOperations {
		if !seen[op] {
			t.Errorf("missing %q request fixture", op)
		}
	}
}
