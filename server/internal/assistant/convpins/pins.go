//persona:layer application
package convpins

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	// Limit caps how many conversations can be pinned in the Pinned quick group.
	Limit = 100
	// ResidentLimit caps total resident conversations (assistant.leaders across Pinned,
	// custom sidebar tag groups, and outside reporting directions) so Pinned + custom groups
	// do not collide at the old 100-entry pin limit.
	ResidentLimit = 200
)

// FilterRouteLeaders collects conversation-backed direction leaders in order, aborting with nil when any
// direction snapshot is unloaded.
func FilterRouteLeaders[R any](leaders []string, mainID string, inspect func(id string) (loaded, outside bool, item R)) []R {
	var out []R
	for _, id := range leaders {
		if id == "" || id == mainID {
			continue
		}
		loaded, outside, item := inspect(id)
		if !loaded {
			return nil
		}
		if !outside {
			out = append(out, item)
		}
	}
	return out
}

func Normalize(pins []assistantwire.ConversationPin, main, background string, valid func(string) bool) []assistantwire.ConversationPin {
	if len(pins) == 0 {
		return nil
	}
	excluded := map[string]bool{main: true, background: true}
	var result []assistantwire.ConversationPin
	for _, pin := range pins {
		id := strings.TrimSpace(string(pin.ConversationID))
		machine := strings.TrimSpace(string(pin.MachineID))
		if excluded[id] || !valid(id) || machine == "" {
			continue
		}
		excluded[id] = true
		result = append(result, assistantwire.ConversationPin{ConversationID: wireids.ConversationID(id), MachineID: wireids.MachineID(machine)})
	}
	return result
}

func contains(pins []assistantwire.ConversationPin, id string) bool {
	return HasPin(pins, id)
}

// HasPin reports whether conversation id is currently pinned.
func HasPin(pins []assistantwire.ConversationPin, id string) bool {
	return id != "" && slices.ContainsFunc(pins, func(pin assistantwire.ConversationPin) bool { return string(pin.ConversationID) == id })
}

func DropPin(pins *[]assistantwire.ConversationPin, id string) bool {
	prev := *pins
	remove := func(pin assistantwire.ConversationPin) bool { return string(pin.ConversationID) == id }
	if !slices.ContainsFunc(prev, remove) {
		return false
	}
	*pins = slices.DeleteFunc(slices.Clone(prev), remove)
	return true
}

func End(leaders *[]string, id string) bool {
	if !slices.Contains(*leaders, id) {
		return false
	}
	*leaders = slices.DeleteFunc(slices.Clone(*leaders), func(leader string) bool { return leader == id })
	return true
}

// Replace atomically swaps oldID with newID in-place in leaders so the direction keeps its exact slot
// without ever leaving the active leaders list empty or briefly dropping oldID before newID is added.
func Replace(leaders *[]string, oldID, newID string) error {
	if oldID == "" || newID == "" || oldID == newID {
		return ErrRole
	}
	idx := slices.Index(*leaders, oldID)
	if idx < 0 {
		return ErrStale
	}
	if slices.Contains(*leaders, newID) {
		return ErrRole
	}
	next := slices.Clone(*leaders)
	next[idx] = newID
	*leaders = next
	return nil
}
