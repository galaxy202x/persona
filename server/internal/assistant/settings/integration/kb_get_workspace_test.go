package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type workspaceExtension struct {
	platformtest.GuestExt
	calls int
}

func (e *workspaceExtension) WorkspacePublications(context.Context) ([]kbwire.WorkspacePublication, error) {
	e.calls++
	ws, err := kbwire.ParseWorkspaceID("walk")
	if err != nil {
		return nil, err
	}
	proj, err := kbwire.ParseProjectID("park")
	if err != nil {
		return nil, err
	}
	b := kbwire.WorkspaceBinding{WorkspaceID: ws, ProjectID: proj, BindingRevision: 1}
	return []kbwire.WorkspacePublication{{Binding: b, Published: b, Authorized: true, Brief: "Trail plans"}}, nil
}

// A scheduled or spawned conversation can carry the non-owner flag without a DM root.
func TestKBGetWorkspaceVisitor(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	files, err := kb.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&kb.Engine{Store: files}).ApplyUser(kb.KindProject, "park", kb.UserUpdate{Update: kb.Update{Log: "Park notes"}}); err != nil {
		t.Fatal(err)
	}
	store := &platformtest.MemStore{}
	if err := store.PutSetting(ctx, "assistant", assistant.Settings{MachineID: "server"}); err != nil {
		t.Fatal(err)
	}
	hub := &kbVisitorHub{trustSettingsTestHub: newTrustSettingsTestHub(assistant.Device{ID: "server", Online: true, Reachable: true})}
	hub.sessions["server"] = []proto.Session{{SessionID: "owner"}, {SessionID: "scheduled"}, {SessionID: "child"}}
	s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store },
		KB: &knowledge.Options{Dir: dir}, Modules: []modapi.Module{}})
	ext := &workspaceExtension{}
	s.SetExtensions(ext)
	for _, tc := range []struct {
		id, origin, ref string
		visitor         bool
	}{
		{"owner", assistant.OriginTask, "task-1", false},
		{"scheduled", assistant.OriginTask, "task-2", true},
		{"child", assistant.OriginSpawned, "scheduled", true},
	} {
		t.Run(tc.id, func(t *testing.T) {
			if _, err := s.Start(ctx, assistant.StartParams{Text: "hello", MachineID: "server", NewSessionID: tc.id,
				Origin: tc.origin, OriginRef: tc.ref, Visitor: tc.visitor}); err != nil {
				t.Fatal(err)
			}
			var origins map[string]heldOrigin
			if _, err := store.Setting(ctx, "assistant.origins", &origins); err != nil {
				t.Fatal(err)
			}
			if o := origins[tc.id]; o.Origin != tc.origin || o.Visitor != tc.visitor || o.DM != "" {
				t.Fatalf("unexpected origin: %+v", o)
			}
			before := ext.calls
			r := s.Tool(ctx, assistant.ToolCall{MachineID: "server", SessionID: tc.id, Name: "kb_get",
				Arguments: json.RawMessage(`{"kind":"projects","id":"park"}`)})
			if r.IsError || len(r.Content) == 0 || !strings.Contains(r.Content[0].Text, "Park notes") {
				t.Fatalf("missing project: %+v", r)
			}
			out := r.Content[0].Text
			want := !tc.visitor
			if strings.Contains(out, "workspace_context") != want || strings.Contains(out, "Trail plans") != want || (ext.calls > before) != want {
				t.Fatalf("provider calls = %d, project: %s", ext.calls-before, out)
			}
		})
	}
	t.Run("unknown_origin_reads_project_without_workspace_context", func(t *testing.T) {
		unknownDir := t.TempDir()
		unknownFiles, err := kb.NewStore(unknownDir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := (&kb.Engine{Store: unknownFiles}).ApplyUser(kb.KindProject, "park", kb.UserUpdate{Update: kb.Update{Log: "Park notes"}}); err != nil {
			t.Fatal(err)
		}
		unknownStore := &platformtest.MemStore{}
		if err := unknownStore.PutSetting(ctx, "assistant", assistant.Settings{MachineID: "server"}); err != nil {
			t.Fatal(err)
		}
		unknownHub := &kbVisitorHub{trustSettingsTestHub: newTrustSettingsTestHub(assistant.Device{ID: "server", Online: true, Reachable: true})}
		unknownHub.sessions["server"] = []proto.Session{{SessionID: "unverified"}}
		setupSvc := assistant.New(assistant.Options{Hub: unknownHub, Store: func() assistant.Store { return unknownStore }, Modules: []modapi.Module{}})
		if _, err := setupSvc.Start(ctx, assistant.StartParams{Text: "hello", MachineID: "server", NewSessionID: "unverified",
			Origin: assistant.OriginTask, OriginRef: "task-unverified"}); err != nil {
			t.Fatal(err)
		}
		unknownStore.FailKey("assistant.tasks", errors.New("schedule unavailable"))
		unknownSvc := assistant.New(assistant.Options{Hub: unknownHub, Store: func() assistant.Store { return unknownStore },
			KB: &knowledge.Options{Dir: unknownDir}, Modules: []modapi.Module{}})
		unknownExt := &workspaceExtension{}
		unknownSvc.SetExtensions(unknownExt)
		r := unknownSvc.Tool(ctx, assistant.ToolCall{MachineID: "server", SessionID: "unverified", Name: "kb_get",
			Arguments: json.RawMessage(`{"kind":"projects","id":"park"}`)})
		if r.IsError || len(r.Content) == 0 || !strings.Contains(r.Content[0].Text, "Park notes") {
			t.Fatalf("unknown origin should still read ordinary project notes: %+v", r)
		}
		out := r.Content[0].Text
		if strings.Contains(out, "workspace_context") || strings.Contains(out, "Trail plans") || unknownExt.calls != 0 {
			t.Fatalf("unknown origin must exclude workspace context: calls=%d out=%s", unknownExt.calls, out)
		}
	})
}
