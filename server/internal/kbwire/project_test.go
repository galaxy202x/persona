package kbwire

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestParseWorkspaceID(t *testing.T) {
	valid := []string{
		"a",
		"walk",
		"hill",
		"A_1",
		"a-b",
		"0123456789_abc-XYZ",
		"a" + strings.Repeat("b", 95),
	}
	for _, raw := range valid {
		id, err := ParseWorkspaceID(raw)
		if err != nil {
			t.Errorf("ParseWorkspaceID(%q) unexpected error: %v", raw, err)
			continue
		}
		if !id.Valid() || id.String() != raw {
			t.Errorf("ParseWorkspaceID(%q) = %+v, valid=%v", raw, id, id.Valid())
		}
		data, err := json.Marshal(id)
		if err != nil {
			t.Errorf("Marshal(%q) error: %v", raw, err)
			continue
		}
		var back WorkspaceID
		if err := json.Unmarshal(data, &back); err != nil {
			t.Errorf("Unmarshal(%s) error: %v", data, err)
			continue
		}
		if back != id {
			t.Errorf("round-trip %q = %q", raw, back.String())
		}
	}

	var zero WorkspaceID
	if zero.Valid() || zero.String() != "" {
		t.Fatalf("zero WorkspaceID should be invalid: %+v", zero)
	}
	if _, err := json.Marshal(zero); !errors.Is(err, ErrInvalidWorkspaceID) {
		t.Fatalf("Marshal(zero) = %v, want ErrInvalidWorkspaceID", err)
	}

	invalid := []string{
		"",
		" ",
		" walk",
		"walk ",
		" walk ",
		"walk\n",
		"walk two",
		"-walk",
		"_walk",
		".",
		"..",
		"../walk",
		"a/b",
		`a\b`,
		"walk.1",
		"中文",
		"a" + strings.Repeat("b", 96),
	}
	for _, raw := range invalid {
		if id, err := ParseWorkspaceID(raw); !errors.Is(err, ErrInvalidWorkspaceID) || id.Valid() {
			t.Errorf("ParseWorkspaceID(%q) = (%+v, %v), want ErrInvalidWorkspaceID", raw, id, err)
		}
		quoted, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		existing, _ := ParseWorkspaceID("keep")
		if err := json.Unmarshal(quoted, &existing); !errors.Is(err, ErrInvalidWorkspaceID) {
			t.Errorf("Unmarshal(%s) = %v, want ErrInvalidWorkspaceID", quoted, err)
		}
		if existing.String() != "keep" {
			t.Errorf("Unmarshal(%s) mutated receiver to %q", quoted, existing.String())
		}
	}

	for _, rawJSON := range []string{`null`, `123`, `true`, `{}`, `[]`} {
		var id WorkspaceID
		if err := json.Unmarshal([]byte(rawJSON), &id); err == nil {
			t.Errorf("Unmarshal(%s) succeeded with %+v", rawJSON, id)
		}
	}
}

func TestParseProjectID(t *testing.T) {
	valid := []string{
		"park",
		"lake",
		"persona-2-0-发布",
		"阿尔法",
		"team..archive",
		"proj_1@2026+v1.0",
		strings.Repeat("a", 120),
		strings.Repeat("发", 40),
	}
	for _, raw := range valid {
		id, err := ParseProjectID(raw)
		if err != nil {
			t.Errorf("ParseProjectID(%q) unexpected error: %v", raw, err)
			continue
		}
		if !id.Valid() || id.String() != raw {
			t.Errorf("ParseProjectID(%q) = %+v, valid=%v", raw, id, id.Valid())
		}
		data, err := json.Marshal(id)
		if err != nil {
			t.Errorf("Marshal(%q) error: %v", raw, err)
			continue
		}
		var back ProjectID
		if err := json.Unmarshal(data, &back); err != nil {
			t.Errorf("Unmarshal(%s) error: %v", data, err)
			continue
		}
		if back != id {
			t.Errorf("round-trip %q = %q", raw, back.String())
		}
	}

	var zero ProjectID
	if zero.Valid() || zero.String() != "" {
		t.Fatalf("zero ProjectID should be invalid: %+v", zero)
	}
	if _, err := json.Marshal(zero); !errors.Is(err, ErrInvalidProjectID) {
		t.Fatalf("Marshal(zero) = %v, want ErrInvalidProjectID", err)
	}

	invalid := []string{
		"",
		" ",
		" park",
		"park ",
		" park ",
		"park\t",
		"park\n",
		"my park",
		".",
		"..",
		".park",
		"park.",
		"_park",
		"park_",
		"../park",
		"a/b",
		`a\b`,
		"park:1",
		strings.Repeat("a", 121),
		strings.Repeat("发", 41),
		string([]byte{0xff, 'a'}),
	}
	for _, raw := range invalid {
		if id, err := ParseProjectID(raw); !errors.Is(err, ErrInvalidProjectID) || id.Valid() {
			t.Errorf("ParseProjectID(%q) = (%+v, %v), want ErrInvalidProjectID", raw, id, err)
		}
		if utf8Raw := raw; raw != string([]byte{0xff, 'a'}) {
			quoted, err := json.Marshal(utf8Raw)
			if err != nil {
				t.Fatal(err)
			}
			existing, _ := ParseProjectID("keep")
			if err := json.Unmarshal(quoted, &existing); !errors.Is(err, ErrInvalidProjectID) {
				t.Errorf("Unmarshal(%s) = %v, want ErrInvalidProjectID", quoted, err)
			}
			if existing.String() != "keep" {
				t.Errorf("Unmarshal(%s) mutated receiver to %q", quoted, existing.String())
			}
		}
	}

	for _, rawJSON := range []string{`null`, `123`, `true`, `{}`, `[]`} {
		var id ProjectID
		if err := json.Unmarshal([]byte(rawJSON), &id); err == nil {
			t.Errorf("Unmarshal(%s) succeeded with %+v", rawJSON, id)
		}
	}
}

func TestWorkspaceBindingAndContextJSON(t *testing.T) {
	w, err := ParseWorkspaceID("walk")
	if err != nil {
		t.Fatal(err)
	}
	p, err := ParseProjectID("persona-2-0-发布")
	if err != nil {
		t.Fatal(err)
	}
	ctxView := WorkspaceContext{
		WorkspaceBinding: WorkspaceBinding{WorkspaceID: w, ProjectID: p, BindingRevision: 2},
		Brief:            "Trail plans",
		Decisions:        []string{"Take the river path"},
		Artifacts:        []string{"Trail map"},
	}
	if !ctxView.WorkspaceBinding.Valid() {
		t.Fatal("binding should be valid")
	}
	raw, err := json.Marshal(ctxView)
	if err != nil {
		t.Fatal(err)
	}
	var back WorkspaceContext
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("Unmarshal WorkspaceContext: %v", err)
	}
	if back.WorkspaceBinding != ctxView.WorkspaceBinding || back.Brief != ctxView.Brief ||
		len(back.Decisions) != 1 || back.Decisions[0] != "Take the river path" ||
		len(back.Artifacts) != 1 || back.Artifacts[0] != "Trail map" {
		t.Fatalf("round-trip mismatch: %+v", back)
	}

	badBindings := []struct {
		name string
		raw  string
		want error
	}{
		{"missing workspace_id", `{"project_id":"park","binding_revision":1}`, ErrInvalidWorkspaceID},
		{"missing project_id", `{"workspace_id":"walk","binding_revision":1}`, ErrInvalidProjectID},
		{"untrimmed workspace_id", `{"workspace_id":" walk ","project_id":"park","binding_revision":1}`, ErrInvalidWorkspaceID},
		{"untrimmed project_id", `{"workspace_id":"walk","project_id":" park ","binding_revision":1}`, ErrInvalidProjectID},
		{"traversal workspace_id", `{"workspace_id":"../walk","project_id":"park","binding_revision":1}`, ErrInvalidWorkspaceID},
		{"traversal project_id", `{"workspace_id":"walk","project_id":"../park","binding_revision":1}`, ErrInvalidProjectID},
		{"null binding", `null`, ErrInvalidWorkspaceID},
	}
	for _, tc := range badBindings {
		var b WorkspaceBinding
		if err := json.Unmarshal([]byte(tc.raw), &b); !errors.Is(err, tc.want) {
			t.Errorf("%s (binding): err = %v, want %v", tc.name, err, tc.want)
		}
		var c WorkspaceContext
		if err := json.Unmarshal([]byte(tc.raw), &c); !errors.Is(err, tc.want) {
			t.Errorf("%s (context): err = %v, want %v", tc.name, err, tc.want)
		}
	}

	var pub WorkspacePublication
	if err := json.Unmarshal([]byte(`{"binding":{"workspace_id":"walk","project_id":" park ","binding_revision":1},"published":{"workspace_id":"walk","project_id":"park","binding_revision":1},"authorized":true,"brief":"Weekend"}`), &pub); !errors.Is(err, ErrInvalidProjectID) {
		t.Fatalf("publication with untrimmed project_id: err = %v, want ErrInvalidProjectID", err)
	}
}
