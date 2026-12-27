package workspace

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// RankNativePins numbers the catalog's natively pinned workspaces 1, 2, … (PinOrder) in the order the Agents workspace
// tree shows them, so that every client reads one order instead of working it out (docs/protocol/protocol.md
// "Workspace catalog lineage (#1399)"): the pins of the computer's default engine (first) come first, then each other
// source's, in the order the catalog lists the sources; within a source, a pin with a time (Paseo's pinned_at) newest
// first, then the pins with none (Orca's: untimed, by place in rows) in the order the host lists them (worktree.ps).
// Pins are only read here: nothing changes either app's.
func RankNativePins(rows []proto.Workspace, untimed map[int]bool, first string) {
	type pin struct {
		row, source int
		at          time.Time
		timed       bool
	}
	sources := map[string]int{}
	var pins []pin
	for i := range rows {
		rows[i].PinOrder = 0
		at, err := time.Parse(time.RFC3339Nano, rows[i].PinnedAt)
		timed := err == nil && !at.IsZero()
		if !timed && !untimed[i] {
			continue
		}
		place, ok := sources[rows[i].Source]
		if !ok {
			place = len(sources) + 1
			sources[rows[i].Source] = place
		}
		if rows[i].Source == first {
			place = 0
		}
		pins = append(pins, pin{row: i, source: place, at: at, timed: timed})
	}
	slices.SortStableFunc(pins, func(a, b pin) int {
		switch {
		case a.source != b.source:
			return cmp.Compare(a.source, b.source)
		case a.timed != b.timed:
			if a.timed {
				return -1
			}
			return 1
		case a.timed:
			return b.at.Compare(a.at)
		}
		return 0 // the host's own order: the catalog's
	})
	for i, p := range pins {
		rows[p.row].PinOrder = i + 1
	}
}
