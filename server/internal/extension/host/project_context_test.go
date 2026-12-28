package host

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestWorkspacePublicationsValidatesProviderIDs(t *testing.T) {
	reg := extension.NewRegistry(t.TempDir(), nil, nil, 1)
	rawTools, err := json.Marshal([]map[string]any{{
		"id":           "demo_project_projection",
		"description":  "Read approved project projection.",
		"access":       "read",
		"input_schema": map[string]any{"type": "object", "properties": map[string]any{}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.AddBuiltin(&extension.Manifest{
		ID:          "demo",
		Version:     "1.0.0",
		Contributes: map[string]json.RawMessage{"mcp_tools": rawTools},
	}, t.TempDir(), true); err != nil {
		t.Fatal(err)
	}

	call := func(t *testing.T, payload string) ([]kbwire.WorkspacePublication, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		s := spec(t, "project_context")
		s.Startup = true
		s.Env = append(s.Env, "HOST_TEST_PROJECT_CONTEXT_JSON="+payload)
		proc := Start(ctx, s)
		defer proc.Stop()
		if err := proc.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		return WorkspacePublications(ctx, reg, func(*extension.Extension) bool { return true }, func(*extension.Extension) *Proc { return proc })
	}

	t.Run("accepts canonical workspace and unicode KB project slugs", func(t *testing.T) {
		payload := `[
			{"binding":{"workspace_id":"walk_1","project_id":"persona-2-0-发布","binding_revision":2},"published":{"workspace_id":"walk_1","project_id":"persona-2-0-发布","binding_revision":2},"authorized":true,"brief":"Release notes"},
			{"binding":{"workspace_id":"hill-2","project_id":"team..archive","binding_revision":1},"published":{"workspace_id":"hill-2","project_id":"team..archive","binding_revision":1},"authorized":true,"brief":"Archive summary"}
		]`
		rows, err := call(t, payload)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(rows) != 2 || rows[0].Binding.WorkspaceID.String() != "walk_1" || rows[0].Binding.ProjectID.String() != "persona-2-0-发布" ||
			rows[1].Binding.WorkspaceID.String() != "hill-2" || rows[1].Binding.ProjectID.String() != "team..archive" {
			t.Fatalf("rows = %+v", rows)
		}
	})

	cases := []struct {
		name    string
		payload string
		want    error
	}{
		{
			name:    "empty workspace_id",
			payload: `[{"binding":{"workspace_id":"","project_id":"park","binding_revision":1},"published":{"workspace_id":"walk","project_id":"park","binding_revision":1},"authorized":true,"brief":"Weekend"}]`,
			want:    kbwire.ErrInvalidWorkspaceID,
		},
		{
			name:    "untrimmed workspace_id",
			payload: `[{"binding":{"workspace_id":" walk ","project_id":"park","binding_revision":1},"published":{"workspace_id":"walk","project_id":"park","binding_revision":1},"authorized":true,"brief":"Weekend"}]`,
			want:    kbwire.ErrInvalidWorkspaceID,
		},
		{
			name:    "traversal workspace_id",
			payload: `[{"binding":{"workspace_id":"../walk","project_id":"park","binding_revision":1},"published":{"workspace_id":"walk","project_id":"park","binding_revision":1},"authorized":true,"brief":"Weekend"}]`,
			want:    kbwire.ErrInvalidWorkspaceID,
		},
		{
			name:    "empty project_id",
			payload: `[{"binding":{"workspace_id":"walk","project_id":"","binding_revision":1},"published":{"workspace_id":"walk","project_id":"park","binding_revision":1},"authorized":true,"brief":"Weekend"}]`,
			want:    kbwire.ErrInvalidProjectID,
		},
		{
			name:    "untrimmed project_id",
			payload: `[{"binding":{"workspace_id":"walk","project_id":" park ","binding_revision":1},"published":{"workspace_id":"walk","project_id":" park ","binding_revision":1},"authorized":true,"brief":"Weekend"}]`,
			want:    kbwire.ErrInvalidProjectID,
		},
		{
			name:    "traversal project_id",
			payload: `[{"binding":{"workspace_id":"walk","project_id":"../park","binding_revision":1},"published":{"workspace_id":"walk","project_id":"../park","binding_revision":1},"authorized":true,"brief":"Weekend"}]`,
			want:    kbwire.ErrInvalidProjectID,
		},
		{
			name:    "missing workspace_id in published stamp",
			payload: `[{"binding":{"workspace_id":"walk","project_id":"park","binding_revision":1},"published":{"project_id":"park","binding_revision":1},"authorized":true,"brief":"Weekend"}]`,
			want:    kbwire.ErrInvalidWorkspaceID,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := call(t, tc.payload)
			if !errors.Is(err, tc.want) || rows != nil {
				t.Fatalf("got (%+v, %v), want (nil, %v)", rows, err, tc.want)
			}
		})
	}
}
