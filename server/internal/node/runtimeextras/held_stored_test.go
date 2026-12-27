package runtimeextras_test

import (
	"context"
	"encoding/json"
	"net"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The write that first added a held message failed, so the manager's list does not have it. Until the list has it as given up,
// nothing goes by that: no message behind it goes in, and the manager is not asked to list it.
func TestAGivenUpMessageMissingFromTheStoreIsNotStored(t *testing.T) {
	ours, its := net.Pipe()
	node, manager := rpc.New("node", ours), rpc.New("manager", its)
	held := []assistantwire.RewindHeld{{ID: "a", Text: "refused"}, {ID: "b", Text: "behind"}}
	var saved atomic.Value // what the store has of them
	saved.Store([]assistantwire.RewindHeld{{ID: "earlier", Text: "refused before", Refused: "gone"}})
	var listed atomic.Int32
	manager.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == assistantwire.NodeHeldRefused {
			listed.Add(1)
			return struct{}{}, nil
		}
		return map[string]any{"sessions": map[string]any{"conversation": map[string]any{"rewind_held": saved.Load()}}}, nil
	}
	go func() { _ = node.Serve(t.Context(), ours) }()
	go func() { _ = manager.Serve(t.Context(), its) }()
	t.Cleanup(func() { _, _ = ours.Close(), its.Close() })

	var in []string
	edit := runtimeextras.HeldEdit(func(change func(*[]assistantwire.RewindHeld) bool) { change(&held) })
	try := func() error {
		return runtimeextras.SendHeld(t.Context(), node, "conversation", edit, func(_ context.Context, m assistantwire.RewindHeld) error {
			if m.ID == "a" {
				return &rpc.Error{Code: "file_unavailable", Message: "the file is gone"}
			}
			in = append(in, m.Text)
			return nil
		})
	}
	if err := try(); err == nil || len(in) != 0 || listed.Load() != 0 {
		t.Fatalf("not stored: %v, went in %v, listed %d", err, in, listed.Load())
	}
	saved.Store(slices.Clone(held)) // the write came again
	if err := try(); err != nil || len(in) != 1 || listed.Load() != 1 || len(held) != 0 {
		t.Fatalf("stored: %v, went in %v, listed %d, held %+v", err, in, listed.Load(), held)
	}
}
