// Wave 12-3b Codex queue edit planning: validate the kept indices and split
// them into entries to delete and entries to re-add after a reorder. The wire
// calls and queue cache stay in the node root.
package assistant

import (
	"slices"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/proto"
)

// ListedCodexQueueTexts is the wire text of each entry the session list shows.
func ListedCodexQueueTexts(entries []CodexQueueEntry) []string {
	texts := make([]string, 0, len(entries))
	for _, e := range entries {
		if text := e.Text(); codexqueue.Listed(text) {
			texts = append(texts, text)
		}
	}
	return texts
}

// PlanCodexQueueEdit projects the listed entries into display texts and images,
// validates the keep list, which holds positions among those, and partitions
// the edit into positions among all entries. An entry the session list leaves
// out is never dropped, and keeps its place among the ones that stay. ok is
// false when a kept position is out of range or repeated; the returned
// texts/images still populate the answer returned with the refusal.
func PlanCodexQueueEdit(entries []CodexQueueEntry, keep []int) (queue []string, images [][]proto.Image, drop, again []int, ok bool) {
	var listed []int // the entry at each listed position
	var shown []CodexQueueEntry
	for i, e := range entries {
		if text := e.Text(); codexqueue.Listed(text) {
			listed, shown = append(listed, i), append(shown, e)
			queue = append(queue, codexqueue.DisplayText(text))
		}
	}
	images = CodexQueueImages(shown)
	kept := map[int]bool{}
	for _, k := range keep {
		if k < 0 || k >= len(listed) || kept[listed[k]] {
			return queue, images, nil, nil, false
		}
		kept[listed[k]] = true
	}
	// The queue to end with: the kept ones take the places of the listed ones that stay, in the order of keep.
	var final []int
	next := 0
	for i, e := range entries {
		switch {
		case !codexqueue.Listed(e.Text()):
			final = append(final, i)
		case kept[i]:
			final = append(final, listed[keep[next]])
			next++
		}
	}
	same := 0
	for same < len(final) && final[same] == same {
		same++
	}
	if !slices.IsSorted(final[same:]) {
		again = final[same:]
	}
	for i := same; i < len(entries); i++ {
		if again != nil || !slices.Contains(final, i) {
			drop = append(drop, i)
		}
	}
	return queue, images, drop, again, true
}
