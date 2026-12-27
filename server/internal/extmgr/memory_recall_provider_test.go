package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestMemoryRecallWithProviderReturnsAuthenticatedExtensionID(t *testing.T) {
	// Manifest sets display name "Memory A" while the authenticated extension ID is "provider-a".
	f := newMemoryMethodFixture(t, map[string]string{"provider-a": memorySourceManifest("provider-a", `"recall"`)})
	caller := f.caller("provider-a")
	caller.handle = func(_ context.Context, _ string, _ any) (json.RawMessage, error) {
		return json.RawMessage(`{"items":[{"id":"r-1","text":"Keep rollback checklist ready.","status":"active","kind":"workflow_card"}],"total_bytes":30}`), nil
	}

	got, extID, err := f.manager.MemoryRecallWithProvider(t.Context(), "", wire.MemoryRecallParams{
		Trigger: wire.MemoryRecallTriggerTurnOpen,
		Query:   "rollback",
	})
	if err != nil {
		t.Fatalf("MemoryRecallWithProvider error: %v", err)
	}
	if len(got.Items) != 1 || got.Items[0].ID != "r-1" {
		t.Fatalf("items = %+v, want [r-1]", got.Items)
	}
	if extID != "provider-a" {
		t.Fatalf("extID = %q, want authenticated extension ID %q (never display name)", extID, "provider-a")
	}

	t.Run("undeclared provider returns empty extension ID", func(t *testing.T) {
		f2 := newMemoryMethodFixture(t, map[string]string{"legacy-ext": memorySourceManifest("legacy-ext", "")})
		f2.caller("legacy-ext")
		_, gotExt, err := f2.manager.MemoryRecallWithProvider(t.Context(), "", wire.MemoryRecallParams{
			Trigger: wire.MemoryRecallTriggerTurnOpen,
			Query:   "rollback",
		})
		if !errors.Is(err, ErrMemoryMethodUndeclared) || gotExt != "" {
			t.Fatalf("got extID=%q err=%v, want empty extID + ErrMemoryMethodUndeclared", gotExt, err)
		}
	})
}
