package integration_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// The node marks the catalog check before a message to an idle process and no other (#40169): what a process starts
// with is always the current catalog. A changed one still restarts the process once, before the message.
func TestOnlyTheCheckBeforeAnIdleSendIsMarked(t *testing.T) {
	harness := newCatalogHarness(t, "starting", false)
	id := harness.start()
	if checks := harness.takeChecks(); len(checks) == 0 || slices.Contains(checks, true) {
		t.Fatalf("the start's checks are marked %v, want some and none marked", checks)
	}
	harness.persist()
	harness.send(id, "first message")
	if checks := harness.takeChecks(); !slices.Equal(checks, []bool{true}) {
		t.Fatalf("an idle send's checks are marked %v, want one, marked", checks)
	}

	harness.setCatalog("changed extension tool")
	resumed, turns := harness.count("thread/resume"), harness.count("turn/start")
	harness.send(id, "after the change")
	if checks := harness.takeChecks(); len(checks) < 3 || !checks[0] || slices.Contains(checks[1:], true) {
		t.Fatalf("checks of a send that restarts the process are marked %v, want the first, then others that are not", checks)
	}
	methods, err := os.ReadFile(filepath.Join(harness.trace, "methods"))
	if err != nil {
		t.Fatal(err)
	}
	if harness.count("thread/resume") != resumed+1 || harness.count("turn/start") != turns+1 ||
		strings.LastIndex(string(methods), "thread/resume\n") > strings.LastIndex(string(methods), "turn/start\n") {
		t.Fatalf("want one restart and then the message:\n%s", methods)
	}
	harness.send(id, "unchanged catalog")
	if checks := harness.takeChecks(); !slices.Equal(checks, []bool{true}) || harness.count("thread/resume") != resumed+1 {
		t.Fatalf("checks after the restart are marked %v, want one, marked, and no other restart", checks)
	}
}

// The phones' tools listed a moment ago can differ from the process's while the current ones do not. Only a difference
// from the current ones restarts a process, so such a list never does, however many messages follow.
func TestADifferenceOnlyInRecentToolsDoesNotRestart(t *testing.T) {
	for _, tc := range []struct{ name, launch string }{
		{"changed and changed back", "starting"},
		{"no digest from the start nor now", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			harness := newCatalogHarness(t, tc.launch, false)
			id := harness.start()
			harness.persist()
			harness.takeChecks()
			harness.mu.Lock()
			harness.kept = "listed a moment ago"
			harness.mu.Unlock()
			for turn, text := range []string{"first message", "second message"} {
				harness.send(id, text)
				if checks := harness.takeChecks(); !slices.Equal(checks, []bool{true, false}) {
					t.Fatalf("%s: checks are marked %v, want one marked and then one not", text, checks)
				}
				if harness.count("turn/start") != turn+1 || harness.count("thread/resume") != 0 || harness.count("thread/start") != 1 {
					t.Fatalf("%s: want it delivered once and no restart", text)
				}
			}
		})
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
