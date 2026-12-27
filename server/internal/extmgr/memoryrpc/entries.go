package memoryrpc

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Page and source-cache policy bounds shared by memory_sources reads.
const (
	PageEntriesMost  = 500
	AfterMost        = 512
	SourceCacheFresh = 15 * time.Minute
)

// Full-pull observability reason tokens for memory.entries reads.
const (
	PullReasonCold              = "cold"
	PullReasonEvent             = "event"
	PullReasonGenerationChanged = "generation_changed"
	PullReasonFallbackTTL       = "fallback_ttl"
	PullReasonDayRollover       = "day_rollover"
	PullReasonPluginRestart     = "plugin_restart"
	PullReasonRetry             = "retry"
	PullReasonUntargeted        = "untargeted"
)

// SourceFreshWindow returns the source-cache freshness window: SourceCacheFresh
// for regular reads, or 2*SourceCacheFresh for read-only scene fallback borrows.
func SourceFreshWindow(scene bool) time.Duration {
	if scene {
		return 2 * SourceCacheFresh
	}
	return SourceCacheFresh
}

// ChangedDirtyReason returns the pull reason recorded when a live memory.changed
// notification marks a source dirty.
func ChangedDirtyReason(restarted bool, dataGen uint64) string {
	switch {
	case restarted:
		return PullReasonPluginRestart
	case dataGen > 0:
		return PullReasonGenerationChanged
	default:
		return PullReasonEvent
	}
}

// InitialProcReady reports whether a read that began before the extension
// process was ready (beginGen == 0) completed after the process became ready
// (curGen > 0) without an intervening generation advance.
func InitialProcReady(beginGen, stateGen, curGen uint64) bool {
	return beginGen == 0 && curGen > 0 && (stateGen == 0 || stateGen == curGen)
}

// DayRolledOver reports whether now falls on a later calendar day than cachedAt in
// now's location so date-sensitive memory views refresh once across midnight.
func DayRolledOver(cachedAt, now time.Time) bool {
	if cachedAt.IsZero() || now.IsZero() || !now.After(cachedAt) {
		return false
	}
	cy, cm, cd := cachedAt.In(now.Location()).Date()
	ny, nm, nd := now.Date()
	return cy != ny || cm != nm || cd != nd
}

// CanReuseSourceCache reports whether a targeted or scene read may reuse a cached
// source snapshot without issuing a full memory.entries RPC.
func CanReuseSourceCache(targeted, dirty, cachedOK bool, cachedAt, now time.Time, fresh time.Duration) bool {
	if !targeted || dirty || !cachedOK || cachedAt.IsZero() {
		return false
	}
	if DayRolledOver(cachedAt, now) {
		return false
	}
	return now.Sub(cachedAt) < fresh
}

// ResolvePullReason chooses the structured reason token explaining why a full
// memory.entries pull is running for one source.
func ResolvePullReason(restarted, dirty, lastFailed, reconfigured, cachedOK bool, dirtyReason string, cachedAt, now time.Time, fresh time.Duration) string {
	switch {
	case restarted:
		return PullReasonPluginRestart
	case dirty && !lastFailed:
		if dirtyReason != "" {
			return dirtyReason
		}
		return PullReasonEvent
	case lastFailed:
		return PullReasonRetry
	case reconfigured:
		return PullReasonGenerationChanged
	case !cachedOK || cachedAt.IsZero():
		return PullReasonCold
	case DayRolledOver(cachedAt, now):
		return PullReasonDayRollover
	case now.Sub(cachedAt) >= fresh:
		return PullReasonFallbackTTL
	default:
		return PullReasonUntargeted
	}
}

// FormatFullPullLog formats one non-sensitive structured log line for a full
// memory.entries pull. It records only extension/contribution metadata, reason,
// duration, page count, and success status—never entry text or IDs.
func FormatFullPullLog(extID, contribution, reason string, duration time.Duration, pages int, ok bool) string {
	if duration < 0 {
		duration = 0
	}
	if reason == "" {
		reason = PullReasonUntargeted
	}
	return fmt.Sprintf("plugin %s: memory.entries: full pull contribution=%s reason=%s duration=%s pages=%d ok=%t",
		extID, contribution, reason, duration, pages, ok)
}

// memoryPageShape is a page's own fields, each told missing from wrong.
type memoryPageShape struct {
	Entries *[]json.RawMessage `json:"entries"`
	Tagged  *bool              `json:"tagged"`
	HasMore *bool              `json:"has_more"`
	After   *string            `json:"after"`
	// StandingBytes is the budget the program wants for its standing entries; the assistant caps it.
	StandingBytes *int64 `json:"standing_bytes"`
}

// memoryEntryWithoutTriple is a fresh defined type so it carries no methods;
// the outer struct's raw where/who/when fields shadow the typed ones.
type memoryEntryWithoutTriple wire.MemoryEntry

type memoryEntryJSON struct {
	memoryEntryWithoutTriple
	Where json.RawMessage `json:"where"`
	Who   json.RawMessage `json:"who"`
	When  json.RawMessage `json:"when"`
}

// DecodePage decodes one memory.entries page within most bytes and validates its
// schema fields. Optional applicability blocks with wrong JSON types are nulled
// and aggregated into drops (when non-nil) so the rest of the entry survives.
func DecodePage(raw json.RawMessage, most int, drops *map[string]int) (wire.MemoryEntriesResult, error) {
	if len(raw) > most {
		return wire.MemoryEntriesResult{}, fmt.Errorf("an answer of %d bytes, over %d", len(raw), most)
	}
	var shape memoryPageShape
	if err := json.Unmarshal(raw, &shape); err != nil {
		return wire.MemoryEntriesResult{}, errors.New("an answer that is not a page")
	}
	switch {
	case shape.Entries == nil:
		return wire.MemoryEntriesResult{}, errors.New("a page without its entries")
	case shape.Tagged == nil || shape.HasMore == nil:
		return wire.MemoryEntriesResult{}, errors.New("a page without tagged or has_more")
	case len(*shape.Entries) > PageEntriesMost:
		return wire.MemoryEntriesResult{}, fmt.Errorf("a page of %d entries, over %d", len(*shape.Entries), PageEntriesMost)
	case shape.After != nil && utf8.RuneCountInString(*shape.After) > AfterMost:
		return wire.MemoryEntriesResult{}, fmt.Errorf("a cursor over %d characters", AfterMost)
	case shape.StandingBytes != nil && *shape.StandingBytes < 0:
		return wire.MemoryEntriesResult{}, errors.New("a negative standing_bytes")
	}
	page := wire.MemoryEntriesResult{Tagged: *shape.Tagged, HasMore: *shape.HasMore, Entries: make([]wire.MemoryEntry, 0, len(*shape.Entries))}
	if shape.After != nil {
		page.After = *shape.After
	}
	if shape.StandingBytes != nil {
		// Past any budget the assistant allows: kept at its cap there (memoryExtensionStandingMost), never wrapped.
		page.StandingBytes = int(min(*shape.StandingBytes, 1<<30))
	}
	for _, e := range *shape.Entries {
		var rawEntry memoryEntryJSON
		if json.Unmarshal(e, &rawEntry) != nil {
			continue
		}
		w := wire.MemoryEntry(rawEntry.memoryEntryWithoutTriple)
		decodeMemoryDimension(rawEntry.Where, &w.Where, drops, "where")
		decodeMemoryDimension(rawEntry.Who, &w.Who, drops, "who")
		decodeMemoryDimension(rawEntry.When, &w.When, drops, "when")
		page.Entries = append(page.Entries, w)
	}
	return page, nil
}

// decodeMemoryDimension decodes one optional block on its own. A wrong JSON
// type nulls only that dimension and counts it; the rest of the entry survives.
func decodeMemoryDimension[T any](raw json.RawMessage, dst **T, drops *map[string]int, dimension string) {
	if len(raw) == 0 {
		return
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		*dst = nil
		memoryDimensionDrop(drops, dimension, "json_type")
	}
}

func memoryDimensionDrop(drops *map[string]int, dimension, reason string) {
	if drops == nil {
		return
	}
	if *drops == nil {
		*drops = map[string]int{}
	}
	(*drops)[dimension+"/"+reason]++
}

// FormatDropsSummary renders sorted "dimension/reason=count" pairs for one log
// line. It contains no entry ids or text.
func FormatDropsSummary(drops map[string]int) string {
	keys := make([]string, 0, len(drops))
	for key := range drops {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", key, drops[key]))
	}
	return strings.Join(parts, " ")
}
