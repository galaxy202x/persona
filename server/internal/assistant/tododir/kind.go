package tododir

import (
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/db"
)

// Kind reads a kind given by a device or a tool: "" (a to-do) or concern.
func Kind(s string) (string, error) {
	switch k := strings.ToLower(strings.TrimSpace(s)); k {
	case "", "todo":
		return "", nil
	case db.KindConcern:
		return k, nil
	}
	return "", fmt.Errorf("kind must be todo or concern, not %q", s)
}

// ItemType validates an optional explicit item_type: "", "personal", or "task" (#15758).
func ItemType(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if err := db.ValidateTodoItemType(trimmed); err != nil {
		return "", err
	}
	return trimmed, nil
}

// CreatedItemType is the item_type to store for a new to-do. The type its creator chose wins. Otherwise it is "task" when
// the to-do is made for the conversation origin or the plan planID, and "" (unset) with neither, which leaves the row to
// be judged by what happens to it later. Only these two count: an origin is only ever replaced by another and a plan is
// never cleared, while a wait, a parent or a prerequisite can be taken away, and the to-do is personal again.
func CreatedItemType(chosen, origin, planID string) string {
	if chosen != "" || origin == "" && planID == "" {
		return chosen
	}
	return db.ItemTypeTask
}

// Priority is priority as it is stored: "" for normal (or none given), high, low.
func Priority(p string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "", "normal":
		return "", nil
	case db.PriorityHigh:
		return db.PriorityHigh, nil
	case db.PriorityLow:
		return db.PriorityLow, nil
	}
	return "", fmt.Errorf("priority must be high, normal or low, not %q", p)
}
