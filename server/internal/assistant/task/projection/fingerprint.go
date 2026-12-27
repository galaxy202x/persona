package projection

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"

	todoview "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Fingerprint is the stable digest of one Core summary together with its contribution to the list counts. The task
// revision and the live push change marker use it so a field or count change invalidates the cached revision.
func Fingerprint(task assistantwire.TaskSummary) [32]byte {
	var counts assistantwire.TaskListCounts
	Count(&counts, task.Phase)
	raw, _ := json.Marshal(struct {
		assistantwire.TaskSummary
		assistantwire.TaskListCounts
	}{task, counts})
	return sha256.Sum256(raw)
}

// CollectFingerprints gathers per-row task fingerprints, reusing already-computed non-zero digests.
func CollectFingerprints(n int, at func(i int) (include bool, cached [32]byte, summary assistantwire.TaskSummary), history ...func(int) bool) [][32]byte {
	var cold [][32]byte
	views := make([][32]byte, 0, n)
	for i := range n {
		include, fp, summary := at(i)
		if !include {
			continue
		}
		if fp == ([32]byte{}) {
			fp = Fingerprint(summary)
		}
		if len(history) > 0 && history[0](i) {
			cold = append(cold, fp)
		} else {
			views = append(views, fp)
		}
	}
	if len(cold) > 0 {
		views = append(views, HistoryFingerprint(cold))
	}
	return views
}

// Revision is the token of a task list: instance and writes name the manager's run and its last write, settings the ones
// that shape the list, and stale says that the views are being worked out again.
func Revision(instance string, writes uint64, settings any, stale bool, labels map[string]string, views [][32]byte) string {
	meta, _ := json.Marshal(struct {
		Instance string
		Writes   uint64
		Settings any
		Stale    bool
		Labels   map[string]string
	}{instance, writes, settings, stale, labels})
	return RevisionDigest(meta, views)
}

// RevisionDigest builds the opaque Core task revision token from the already-encoded revision metadata and the
// per-row fingerprints. The metadata carries the instance, write counter, settings and live direction labels; the
// fingerprints carry the projected rows. Sorting the views keeps the token independent of map iteration.
func RevisionDigest(meta []byte, views [][32]byte) string {
	slices.SortFunc(views, func(a, b [32]byte) int { return bytes.Compare(a[:], b[:]) })
	digest := sha256.New()
	digest.Write(meta)
	for _, view := range views {
		digest.Write(view[:])
	}
	return `W/"tr-task-v1-` + hex.EncodeToString(digest.Sum(nil)[:16]) + `"`
}

// HistoryFingerprint makes the order of historical reads irrelevant. A
// change to any historical task still invalidates the global revision.
func HistoryFingerprint(views [][32]byte) [32]byte {
	if len(views) == 0 {
		return [32]byte{}
	}
	slices.SortFunc(views, func(a, b [32]byte) int { return bytes.Compare(a[:], b[:]) })
	digest := sha256.New()
	for _, v := range views {
		digest.Write(v[:])
	}
	var out [32]byte
	copy(out[:], digest.Sum(nil))
	return out
}

// ClassifyViews keeps active clocks and push classifications by ID. Stable
// history contributes one class and one task fingerprint to full snapshots.
func ClassifyViews[T any](facts []todoview.Facts, views []assistantwire.TodoSummary, whole bool,
	task func(int) (assistantwire.TaskSummary, bool, time.Time, *[32]byte), historical func(int) bool,
	makeRow func(todoview.Class, [32]byte, time.Time) T) (map[string]T, map[string]time.Time) {
	listed := make(map[string]T)
	next := map[string]time.Time{}
	var cold todoview.RevisionViews
	var fingerprints [][32]byte
	for i, f := range facts {
		summary, include, deadline, cache := task(i)
		var fp [32]byte
		if include {
			fp = Fingerprint(summary)
			*cache = fp
		} else {
			deadline = time.Time{}
		}
		class := todoview.ClassOf(views[i]).ForPush(f.DecisionLaterUntil, &summary)
		if whole && historical(i) {
			cold.Add(f.ID, class)
			if include {
				fingerprints = append(fingerprints, fp)
			}
			continue
		}
		listed[f.ID] = makeRow(class, fp, deadline)
		at := views[i].NextChangeAt
		if !deadline.IsZero() && (at.IsZero() || deadline.Before(at)) {
			at = deadline
		}
		if !at.IsZero() {
			next[f.ID] = at
		}
	}
	if len(cold) > 0 {
		listed[""] = makeRow(historyClass(cold), HistoryFingerprint(fingerprints), time.Time{})
	}
	return listed, next
}

func historyClass(views todoview.RevisionViews) todoview.Class {
	views.Sort()
	raw, _ := json.Marshal(views)
	digest := sha256.Sum256(raw)
	return todoview.HistoryClass(hex.EncodeToString(digest[:]))
}

// SnapshotClasses uses the same history boundary as the push tracker.
func SnapshotClasses(facts []todoview.Facts, views []assistantwire.TodoSummary, historical func(int) bool) todoview.RevisionViews {
	var active, cold todoview.RevisionViews
	for i, f := range facts {
		if historical(i) {
			cold.Add(f.ID, todoview.ClassOf(views[i]))
		} else {
			active.Add(f.ID, todoview.ClassOf(views[i]))
		}
	}
	if len(cold) > 0 {
		active.Add("", historyClass(cold))
	}
	return active
}
