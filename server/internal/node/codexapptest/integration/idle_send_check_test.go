package integration_test

import (
	"slices"
	"testing"
)

// takeChecks returns the catalog checks since the last call: true for one marked as before an idle send.
func (harness *catalogHarness) takeChecks() []bool {
	harness.mu.Lock()
	defer harness.mu.Unlock()
	checks := harness.checks
	harness.checks = nil
	return checks
}

// A conversation keeps the tool list its first message went out with: after it, a send neither asks for the catalog nor
// restarts the process for a changed one (#42159).
func TestAnOpenConversationDoesNotCheckTheCatalog(t *testing.T) {
	harness := newCatalogHarness(t, "starting", false)
	id := harness.start()
	if checks := harness.takeChecks(); len(checks) == 0 || slices.Contains(checks, true) {
		t.Fatalf("the start's checks are marked %v, want some and none marked", checks)
	}
	harness.persist()
	harness.send(id, "first message")
	if checks := harness.takeChecks(); !slices.Equal(checks, []bool{false}) {
		t.Fatalf("the first message's checks are marked %v, want one, not marked", checks)
	}
	harness.setCatalog("changed extension tool")
	for turn, text := range []string{"after the change", "once more"} {
		harness.send(id, text)
		if checks := harness.takeChecks(); len(checks) != 0 {
			t.Fatalf("%s: the catalog was checked %d times", text, len(checks))
		}
		if harness.count("turn/start") != turn+2 || harness.count("thread/resume") != 0 || harness.count("thread/start") != 1 {
			t.Fatalf("%s: want it delivered once and no restart", text)
		}
	}
}

func TestAdoptingASpareDoesNotMarkItsCheck(t *testing.T) {
	harness := newCatalogHarness(t, "starting", false)
	if err := harness.call("assistant.warm", map[string]any{"cwd": harness.cwd, "launcher": "codex"}, nil); err != nil {
		t.Fatal(err)
	}
	if checks := harness.takeChecks(); len(checks) == 0 || slices.Contains(checks, true) {
		t.Fatalf("the spare's start checks are marked %v, want some and none marked", checks)
	}
	harness.start()
	if checks := harness.takeChecks(); !slices.Equal(checks, []bool{false}) || harness.count("thread/start") != 1 {
		t.Fatalf("adopting the spare: checks are marked %v after %d thread starts, want one, not marked, and one start",
			checks, harness.count("thread/start"))
	}
}
