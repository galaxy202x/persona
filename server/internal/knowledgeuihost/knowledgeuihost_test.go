package knowledgeuihost

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// The module's four assistant tool names, in their original order.
var wantHistoryTools = []string{"kb_history_plan", "kb_history_status", "kb_history_stop", "kb_history_resume"}

// Without a module provided there is no layer and no tool name; with one, New makes it for each host unless the switch
// has it off, Tools reports the declared names on the same switch, and providing twice panics.
func TestProvide(t *testing.T) {
	savedPort := port
	t.Cleanup(func() { port = savedPort })
	port = moduleswitch.NewPort[func(Host) (Controls, Runner)]("knowledgeuihosttest")
	var on moduleswitch.Set
	if InBuild(on) {
		t.Fatal("in the build without a module")
	}
	if got := Tools(on); got != nil {
		t.Fatalf("Tools without a provider: %v, want nil", got)
	}
	if c, r := New(on, nil); c != nil || r != nil {
		t.Fatal("a layer without a module")
	}
	made := 0
	Provide(ModuleID, func(Host) (Controls, Runner) { made++; return nil, nil })
	if got := Tools(on); !slices.Equal(got, wantHistoryTools) {
		t.Fatalf("Tools with the module on: %v, want %v", got, wantHistoryTools)
	}
	// The returned slice is a copy: mutating it must not change the seam's names.
	got := Tools(on)
	got[0] = "mutated"
	if Tools(on)[0] != wantHistoryTools[0] {
		t.Fatal("Tools returned the package's slice, not a clone")
	}
	New(on, nil)
	if made != 1 || !InBuild(on) {
		t.Fatalf("made %d", made)
	}
	off := moduleswitch.Off(ModuleID)
	if got := Tools(off); got != nil {
		t.Fatalf("Tools with the module switched off: %v, want nil", got)
	}
	if c, r := New(off, nil); c != nil || r != nil || made != 1 || InBuild(off) {
		t.Fatalf("made %d", made)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("provided twice without a panic")
		}
	}()
	Provide(ModuleID, func(Host) (Controls, Runner) { return nil, nil })
}
