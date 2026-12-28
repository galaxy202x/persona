package kb

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func (it *Item) normalizeBody() {
	it.normalizeBodyLen(it.Content != "", len(it.Content))
}

// normalizeBodyLen is normalizeBody for a metadata-only decode, which knows whether the stored content was non-empty
// and its decoded length without holding the content string.
func (it *Item) normalizeBodyLen(present bool, contentLen int) {
	if !kbwire.ValidBodyState(it.BodyState) || it.BodyState == kbwire.BodyComplete && !present {
		it.BodyState = ""
	}
	it.BodyBytes = max(0, it.BodyBytes)
	if present {
		if it.BodyState == "" {
			it.BodyState = kbwire.BodyComplete
		}
		if it.BodyBytes == 0 {
			it.BodyBytes = contentLen
		}
	}
}

func (it Item) sourceUpdated() time.Time {
	if it.BodySourceUpdatedAt.IsZero() {
		return it.ModifiedAt
	}
	return it.BodySourceUpdatedAt
}

func (it Item) Stale() bool {
	return (kbwire.Item{BodyFetchedAt: it.BodyFetchedAt, BodySourceUpdatedAt: it.BodySourceUpdatedAt, ModifiedAt: it.ModifiedAt}).Stale()
}

func (it Item) MetadataOnly() bool {
	return (kbwire.Item{Kind: it.Kind, Content: it.Content, BodyState: it.BodyState, BodyBytes: it.BodyBytes}).MetadataOnly()
}

func (it *Item) copyBody(src *Item) {
	it.BodyState, it.BodyBytes = src.BodyState, src.BodyBytes
	it.BodyFetchedAt, it.BodySourceUpdatedAt = src.BodyFetchedAt, src.BodySourceUpdatedAt
	it.ModifiedAt = src.ModifiedAt
}

// An older source may refresh a title without knowing about the stored body.
func (it *Item) inheritBody(old *Item) {
	if it.BodyState == "" && it.Content == "" && it.BodyHash == "" {
		modified, source, fetched, size := it.ModifiedAt, it.BodySourceUpdatedAt, it.BodyFetchedAt, it.BodyBytes
		it.Content, it.BodyHash = old.Content, old.BodyHash
		it.copyBody(old)
		if !fetched.IsZero() {
			it.BodyFetchedAt = fetched
		}
		if size != 0 {
			it.BodyBytes = size
		}
		if !modified.IsZero() {
			it.ModifiedAt = modified
		}
		if !source.IsZero() {
			it.BodySourceUpdatedAt = source
		}
	}
	if it.Content == old.Content && it.BodyFetchedAt.IsZero() {
		it.BodyFetchedAt = old.BodyFetchedAt
	}
}

func (it Item) taggingChanged(old *Item) bool {
	contentChanged := it.Content != old.Content
	if old.contentOmitted {
		// The list copy never carried Content; compare a fingerprint of the decoded body and the body metadata.
		contentChanged = it.contentSum != old.contentSum || it.BodyHash != old.BodyHash || it.BodyBytes != old.BodyBytes
	}
	return it.Title != old.Title || contentChanged || it.BodyState != old.BodyState || !it.At.Equal(old.At) ||
		taggingSignalUpgrade(it.Signals, old.Signals)
}

// taggingSignalUpgrade reports a newly added signal that changes how the item concerns the owner. Viewed-only
// changes and signal removals do not invalidate an existing tag result.
func taggingSignalUpgrade(next, old []string) bool {
	for _, signal := range next {
		switch signal {
		case kbwire.SignalAuthored, kbwire.SignalMentions, kbwire.SignalCommentMentions:
			if !slices.Contains(old, signal) {
				return true
			}
		}
	}
	return false
}

func (it Item) bodyChanged(old *Item) bool {
	it.inheritBody(old)
	return it.Content != old.Content || it.BodyState != old.BodyState || it.BodyBytes != old.BodyBytes ||
		!it.BodyFetchedAt.Equal(old.BodyFetchedAt) || !it.sourceUpdated().Equal(old.sourceUpdated())
}

// searchCoverage counts visible matches before ranking without retaining unbounded snippets.
type searchCoverage struct {
	outward  bool
	total    int
	maxCount int
	ids      []string
	lastPath string
}

const maxBodylessIDs = 50

// hitJSON is the one decode shared by the untitled-stub check, source recency and bodyless-ID coverage for a matched
// file. It is local to one scanText call and therefore needs no synchronization. Malformed JSON leaves ok false; the
// recency and stub checks retain their original narrow fallback decodes so an unrelated field with a bad type does
// not change their previous behavior.
type hitJSON struct {
	done    bool
	ok      bool
	decodes int
	item    Item
}

func (j *hitJSON) decode(raw string) (*Item, bool) {
	if !j.done {
		j.done = true
		j.decodes++
		j.ok = json.Unmarshal([]byte(raw), &j.item) == nil
	}
	if !j.ok {
		return nil, false
	}
	return &j.item, true
}

func (c *searchCoverage) full() bool { return c != nil && c.total >= c.maxCount }

func (c *searchCoverage) match(rel, raw string) {
	c.matchDecoded(rel, raw, nil)
}

// matchDecoded is match with the file's already-decoded entity snapshot.
func (c *searchCoverage) matchDecoded(rel, raw string, decoded *hitJSON) {
	if c == nil {
		return
	}
	if !c.full() {
		c.total++
	}
	// Each file contributes one contiguous group of lines. Check its
	// snapshot once, including when earlier files filled the count.
	if c.lastPath == rel || len(c.ids) >= maxBodylessIDs {
		return
	}
	c.lastPath = rel
	kind, id, ok := entryOf(rel)
	if !ok || (kind != KindDoc && kind != KindMeeting && kind != KindEvent) {
		return
	}

	// Use the same snapshot that matched. Reopening by ID could observe a
	// later version, and would perform a second disk read for every hit.
	var it Item
	if decoded != nil {
		decodedItem, decodedOK := decoded.decode(raw)
		if !decodedOK {
			return
		}
		it = *decodedItem
	} else if json.Unmarshal([]byte(raw), &it) != nil {
		return
	}
	it.Kind = kind
	it.normalizeBody()
	if it.ID == "" {
		it.ID = id
	}
	if it.MetadataOnly() {
		c.ids = append(c.ids, it.ID)
	}
}

func (e *Engine) SearchCoverageText(query, kind string, messages bool, limit int, skipPath func(string) bool, skip ...func(string) bool) (string, int, []string, bool) {
	text, total, ids, truncated, _ := e.SearchCoverage(query, kind, messages, limit, skipPath, skip...)
	return text, total, ids, truncated
}

// SearchCoverage runs one search and returns its rendered text, coverage counters, truncation state and whether
// alias OR groups were active. The multiple return values avoid adding an exported legacy-package record type.
func (e *Engine) SearchCoverage(query, kind string, messages bool, limit int, skipPath func(string) bool, skip ...func(string) bool) (string, int, []string, bool, bool) {
	text, total, ids, truncated, alias, _, _ := e.SearchCoverageContext(context.Background(), query, kind, messages, limit, skipPath, skip...)
	return text, total, ids, truncated, alias
}

// SearchCoverageContext is SearchCoverage with foreground admission, a caller deadline and a partial result. The
// Outcome variant distinguishes a deadline, cancellation and a result cap; err reports admission failure or a purge that
// revoked the collected results.
func (e *Engine) SearchCoverageContext(ctx context.Context, query, kind string, messages bool, limit int, skipPath func(string) bool, skip ...func(string) bool) (string, int, []string, bool, bool, bool, error) {
	text, total, _, ids, truncated, alias, partial, _, _, err := e.SearchCoverageContextOutcome(ctx, query, kind, messages, limit, skipPath, skip...)
	return text, total, ids, truncated, alias, partial, err
}

// SearchCoverageContextOutcome is SearchCoverageContext with the stable stop outcome and observed cause for the tool
// assembly and slow-search log.
func (e *Engine) SearchCoverageContextOutcome(ctx context.Context, query, kind string, messages bool, limit int, skipPath func(string) bool, skip ...func(string) bool) (string, int, int, []string, bool, bool, bool, string, string, error) {
	return e.SearchToolCoverage(ctx, query, kind, messages, limit, ToolSearchOptions{skipPath: skipPath}, skip...)
}

// SearchOutwardCoverage applies the fixed private-profile exclusion to
// conversations that can write to other people. An arbitrary caller-supplied
// predicate can change between requests and cannot use this shortcut.
func (e *Engine) SearchOutwardCoverage(query, kind string, messages bool, limit int, skipPath func(string) bool) (string, int, []string, bool, bool) {
	text, total, ids, truncated, alias, _, _ := e.SearchOutwardCoverageContext(context.Background(), query, kind, messages, limit, skipPath)
	return text, total, ids, truncated, alias
}

// SearchOutwardCoverageContext is SearchOutwardCoverage with SearchCoverageContext's admission and deadline.
func (e *Engine) SearchOutwardCoverageContext(ctx context.Context, query, kind string, messages bool, limit int, skipPath func(string) bool) (string, int, []string, bool, bool, bool, error) {
	text, total, _, ids, truncated, alias, partial, _, _, err := e.SearchOutwardCoverageContextOutcome(ctx, query, kind, messages, limit, skipPath)
	return text, total, ids, truncated, alias, partial, err
}

// SearchOutwardCoverageContextOutcome is SearchOutwardCoverageContext with the observed stop outcome and cause.
func (e *Engine) SearchOutwardCoverageContextOutcome(ctx context.Context, query, kind string, messages bool, limit int, skipPath func(string) bool) (string, int, int, []string, bool, bool, bool, string, string, error) {
	return e.SearchToolCoverage(ctx, query, kind, messages, limit, ToolSearchOptions{skipPath: skipPath, outward: true})
}

// ToolSearchOptions applies tool visibility and entry filters before ranking.
type ToolSearchOptions struct {
	skipPath        func(string) bool
	scrubText       func(string, string) string
	scoped, outward bool
	match           func(Entry) bool
	evidence        *kbwire.ToolSearchEvidence
}

// NewToolSearchOptions selects the scoped reader when a scrubber is supplied.
// Outward readers always exclude private profile lines.
func NewToolSearchOptions(skipPath func(string) bool, scrubText func(string, string) string, outward bool) ToolSearchOptions {
	return ToolSearchOptions{skipPath: skipPath, scrubText: scrubText, scoped: scrubText != nil, outward: outward && scrubText == nil}
}

// WithFilters requests entry filtering and optional structured output.
func (o ToolSearchOptions) WithFilters(match func(Entry) bool, evidence *kbwire.ToolSearchEvidence) ToolSearchOptions {
	o.match, o.evidence = match, evidence
	return o
}

// SearchToolCoverage keeps metadata selection and line evidence inside the same admission and deletion fence.
func (e *Engine) SearchToolCoverage(ctx context.Context, query, kind string, messages bool, limit int, opts ToolSearchOptions, skip ...func(string) bool) (string, int, int, []string, bool, bool, bool, string, string, error) {
	revision := memorypurge.Revision()
	stats := newSearchRunStats()
	ctx = contextWithSearchStats(ctx, stats)
	ctx, release, err := e.beginSearchContext(ctx)
	if err != nil {
		reason, cause := classifySearchAdmission(ctx, err)
		e.logSlowSearch(stats, 0, 0, reason, cause)
		return "", 0, 0, nil, false, false, false, reason, cause, err
	}
	defer release()
	if opts.outward {
		skip = []func(string) bool{PrivateProfileLine}
	}
	if opts.match != nil {
		opts.skipPath, err = e.filterSearchPaths(ctx, kind, opts)
		if err != nil {
			return "", 0, 0, nil, false, false, false, kbwire.SearchStopIncomplete, kbwire.SearchCauseUnknown, err
		}
	}
	c := &searchCoverage{outward: opts.outward, maxCount: max(10*limit, 500), ids: []string{}}
	report := e.searchTieredCoveredWithScrub(ctx, c, query, kind, messages, limit, opts.skipPath, opts.scrubText, opts.scoped, skip...)
	truncated := c.full() || c.total > len(report.Hits)
	reason, cause := classifySearchStop(ctx.Err(), stats.interrupted.Load(), len(report.Hits), truncated)
	partial := reason == kbwire.SearchStopScanTruncated || reason == kbwire.SearchStopPartialResults ||
		reason == kbwire.SearchStopCanceled || reason == kbwire.SearchStopIncomplete
	e.logSlowSearch(stats, len(report.Hits), int(stats.matched.Load()), reason, cause)
	var text string
	var evidence kbwire.ToolSearchEvidence
	if opts.evidence != nil {
		evidence = structuredHits(report)
	} else {
		text = formatScopedSearch(report, kind)
	}
	if revision != memorypurge.Revision() {
		return "", 0, 0, nil, false, false, false, kbwire.SearchStopIncomplete, kbwire.SearchCauseUnknown, memorypurge.ErrRevoked
	}
	if opts.evidence != nil {
		*opts.evidence = evidence
	}
	return text, c.total, len(report.Hits), c.ids, truncated, report.AliasExpanded, partial, reason, cause, nil
}

// SearchCoverageScoped is SearchCoverage with an optional per-file text scrubber applied before matching
// (used by scoped guest readers to strip excluded metadata fields and timeline sources before scanning,
// and skip probing extraDirs).
func (e *Engine) SearchCoverageScoped(query, kind string, messages bool, limit int, skipPath func(string) bool, scrubText func(rel, raw string) string, skip ...func(string) bool) (string, int, []string, bool, bool) {
	text, total, ids, truncated, alias, _, _ := e.SearchCoverageScopedContext(context.Background(), query, kind, messages, limit, skipPath, scrubText, skip...)
	return text, total, ids, truncated, alias
}

// SearchCoverageScopedContext is SearchCoverageContext with an optional per-file text scrubber applied
// before matching and extraDirs probing disabled (for scoped guest readers).
func (e *Engine) SearchCoverageScopedContext(ctx context.Context, query, kind string, messages bool, limit int, skipPath func(string) bool, scrubText func(rel, raw string) string, skip ...func(string) bool) (string, int, []string, bool, bool, bool, error) {
	text, total, _, ids, truncated, alias, partial, _, _, err := e.SearchCoverageScopedContextOutcome(ctx, query, kind, messages, limit, skipPath, scrubText, skip...)
	return text, total, ids, truncated, alias, partial, err
}

// SearchCoverageScopedContextOutcome is SearchCoverageScopedContext with the observed stop outcome and cause.
func (e *Engine) SearchCoverageScopedContextOutcome(ctx context.Context, query, kind string, messages bool, limit int, skipPath func(string) bool, scrubText func(rel, raw string) string, skip ...func(string) bool) (string, int, int, []string, bool, bool, bool, string, string, error) {
	return e.SearchToolCoverage(ctx, query, kind, messages, limit, ToolSearchOptions{skipPath: skipPath, scoped: true, scrubText: scrubText}, skip...)
}

// Use the same entry timestamps, tags and connector names as kb_list. Files
// without a listed entry cannot establish a metadata match.
func (e *Engine) filterSearchPaths(ctx context.Context, kind string, opts ToolSearchOptions) (func(string) bool, error) {
	allowed := make(map[[2]string]bool)
	for _, k := range []string{KindProject, KindChat, KindPerson, KindDoc, KindMeeting, KindEvent, KindRecording, KindTopic} {
		if kind != "" && k != kind {
			continue
		}
		rows, err := e.listForToolContext(ctx, k, "", true, nil, false)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if opts.match(row) {
				allowed[[2]string{k, row.ID}] = true
			}
		}
	}
	return func(rel string) bool {
		k, id, ok := searchEntryOf(rel)
		return !ok || !allowed[[2]string{k, id}] || opts.skipPath != nil && opts.skipPath(rel)
	}, nil
}

func structuredHits(report searchReport) kbwire.ToolSearchEvidence {
	hits := make([]kbwire.SearchCitation, 0, len(report.Hits))
	for _, h := range report.Hits {
		k, id, _ := searchEntryOf(h.Path)
		layer := "original"
		if h.Layer == layerDerived {
			layer = "derived"
		}
		hits = append(hits, kbwire.SearchCitation{Path: h.Path, Kind: k, ID: kbwire.EntryRefID(id), Start: h.startLine, End: h.endLine, Snippet: h.Line, Layer: layer})
	}
	return kbwire.ToolSearchEvidence{Hits: hits, Fallback: report.Fallback, Hybrid: report.Hybrid, SkippedExtraDirs: report.SkippedExtraDirs}
}
