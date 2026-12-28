package inboxsettings

import (
	"encoding/json"
	"testing"
)

func TestInboxTwinMachineValue(t *testing.T) {
	for _, raw := range []string{"", "null", "false", "1", "{}", "[]", `"desk" 1`} {
		if ParseMachine(json.RawMessage(raw)) != nil {
			t.Errorf("accepted invalid machine: %q", raw)
		}
	}
	for _, want := range []string{"", "desk", " desk "} {
		raw, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		if got := ParseMachine(raw); got == nil || *got != want {
			t.Errorf("expected exact machine ID %q", want)
		}
	}
}

func TestInboxTwinNumericBounds(t *testing.T) {
	for _, test := range []struct {
		name     string
		valid    func(int) bool
		min, max int
	}{
		{"delay minutes", ValidAutoStartDelay, 0, 60},
		{"delay seconds", ValidAutoStartDelaySeconds, 0, 3600},
		{"concurrency", ValidConcurrency, 1, 5},
		{"group debounce", ValidGroupDebounce, 0, 120},
		{"direct debounce", ValidDMDebounce, 0, 120},
		{"cooldown", ValidActiveChatCooldown, 0, 1800},
		{"reuse", ValidSessionReuse, 0, 60},
	} {
		if test.valid(test.min-1) || !test.valid(test.min) || !test.valid(test.max) || test.valid(test.max+1) {
			t.Errorf("%s: expected inclusive bounds %d..%d", test.name, test.min, test.max)
		}
	}
}
