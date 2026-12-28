package desk

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/meeting"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/policy"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

// ScanOptions controls time budget, concurrency, and per-round incremental caps for meeting minutes sync to prevent 499 / pulse 30s timeouts.
type ScanOptions struct {
	Budget      time.Duration
	MaxProcess  int
	Concurrency int
	Auto        bool
}

// ScanResult holds clear per-round minutes sync metrics and a human-readable result summary.
type ScanResult struct {
	Synced      int    `json:"synced"`
	Skipped     int    `json:"skipped"`
	PendingBody int    `json:"pending_body"`
	Remaining   int    `json:"remaining"`
	TimedOut    bool   `json:"timed_out,omitempty"`
	Summary     string `json:"summary"`
}

func ensureMinutesSync(s *store.State) *store.MinutesSyncState {
	if s.MinutesSync == nil {
		s.MinutesSync = &store.MinutesSyncState{}
	}
	return s.MinutesSync
}

func (o *op) upsertPendingMinute(m meeting.Meeting) {
	ms := ensureMinutesSync(o.state)
	kind, _, _ := strings.Cut(m.ID, "/")
	if kind == "events" && strings.TrimSpace(m.CleanTitle) == "" {
		return
	}
	title := first(strings.TrimSpace(m.CleanTitle), clip(strings.TrimSpace(m.Title), 60), m.ID)
	urlStr := strings.TrimSpace(m.URL)
	if idx := slices.IndexFunc(ms.PendingBody, func(x store.PendingMinute) bool { return x.ID == m.ID }); idx >= 0 {
		ms.PendingBody[idx].Title = title
		ms.PendingBody[idx].UpdatedAt = o.nowAt
		if !m.At.IsZero() {
			ms.PendingBody[idx].At = m.At
		}
		if urlStr != "" {
			ms.PendingBody[idx].URL = urlStr
		}
		return
	}
	ms.PendingBody = append(ms.PendingBody, store.PendingMinute{
		ID:        m.ID,
		Kind:      kind,
		Title:     title,
		At:        m.At,
		UpdatedAt: o.nowAt,
		URL:       urlStr,
	})
	slices.SortStableFunc(ms.PendingBody, func(a, b store.PendingMinute) int {
		return b.At.Compare(a.At)
	})
	if len(ms.PendingBody) > 20 {
		ms.PendingBody = ms.PendingBody[:20]
	}
}

func (o *op) clearPendingMinute(id string) {
	if o.state.MinutesSync == nil || len(o.state.MinutesSync.PendingBody) == 0 {
		return
	}
	o.state.MinutesSync.PendingBody = slices.DeleteFunc(o.state.MinutesSync.PendingBody, func(x store.PendingMinute) bool {
		return x.ID == id
	})
}

func (o *op) minutesSyncDTO() dto {
	ms := o.state.MinutesSync
	pending := []dto{}
	lastRun := ""
	lastAuto := ""
	lastSummary := ""
	lastSynced, lastSkipped, lastRemaining := 0, 0, 0
	if ms != nil {
		if !ms.LastRunAt.IsZero() {
			lastRun = ms.LastRunAt.Format(time.RFC3339)
		}
		if !ms.LastAutoAt.IsZero() {
			lastAuto = ms.LastAutoAt.Format(time.RFC3339)
		}
		lastSummary = ms.LastSummary
		lastSynced = ms.LastSyncedCount
		lastSkipped = ms.LastSkipped
		lastRemaining = ms.LastRemaining
		for _, pm := range ms.PendingBody {
			if pm.ID == "" {
				continue
			}
			atStr := ""
			if !pm.At.IsZero() {
				atStr = pm.At.Format(time.RFC3339)
			}
			pending = append(pending, dto{
				"id":          pm.ID,
				"kind":        pm.Kind,
				"title":       pm.Title,
				"at":          atStr,
				"url":         pm.URL,
				"status_note": "等飞书生成正文，生成后自动补齐",
			})
		}
	}
	return dto{
		"auto_enabled":       o.config.MeetingEvents,
		"last_run_at":        lastRun,
		"last_auto_at":       lastAuto,
		"last_summary":       lastSummary,
		"last_synced_count":  lastSynced,
		"last_skipped":       lastSkipped,
		"last_remaining":     lastRemaining,
		"pending_body_count": len(pending),
		"pending_body":       pending,
	}
}

func (o *op) scan() error {
	_, err := o.scanWithSummary()
	return err
}

func (o *op) scanWithSummary() (ScanResult, error) {
	return o.scanMinutes(ScanOptions{
		Budget:      7 * time.Second,
		MaxProcess:  24,
		Concurrency: 4,
		Auto:        false,
	})
}

// scanMinutes performs a time-budgeted, concurrency-limited backfill scan of meeting minutes with list-level incremental skipping.
// Returns a summary of processed items gracefully when budget expires, avoiding 12s 499 or 30s pulse timeouts.
func (o *op) scanMinutes(opts ScanOptions) (ScanResult, error) {
	var res ScanResult
	if e := o.all(); e != nil {
		return res, e
	}
	if len(o.profiles) == 0 {
		res.Summary = "暂无活跃工作台项目，跳过会议同步"
		return res, nil
	}
	if e := o.load(); e != nil {
		return res, e
	}
	if opts.Budget <= 0 {
		opts.Budget = 7 * time.Second
	}
	if opts.MaxProcess <= 0 {
		opts.MaxProcess = 24
	}
	if opts.Concurrency <= 0 {
		opts.Concurrency = 4
	}

	deadline := time.Now().Add(opts.Budget)
	scanCtx, cancel := context.WithDeadline(o.Context, deadline)
	defer cancel()

	owner, _ := o.c.KBOwner(scanCtx)

	type candidate struct {
		kind    string
		entry   wire.KBEntry
		fullID  string
		fastKey string
	}
	var allCands []candidate
	var listErrs []error
	since := o.nowAt.AddDate(0, 0, -7).Format(time.RFC3339)

	for _, kind := range []string{"events", "meetings", "recordings"} {
		if scanCtx.Err() != nil {
			res.TimedOut = true
			break
		}
		entries, e := o.c.List(scanCtx, kind, since)
		if e != nil {
			if errors.Is(e, context.DeadlineExceeded) || errors.Is(e, context.Canceled) || scanCtx.Err() != nil {
				res.TimedOut = true
				break
			}
			listErrs = append(listErrs, e)
			continue
		}
		for _, entry := range entries {
			if entry.Sensitive || (kind == "recordings" && entry.RecordingKind != "" && entry.RecordingKind != "meeting") {
				continue
			}
			fullID := kind + "/" + entry.ID
			fastKey := store.Hash("mfast", kind, entry.ID, entry.Revision, entry.MinutesVersion, entry.Updated.Unix(), entry.Name)
			// Already fully synced with unchanged list revision: skip KBGet directly to cut latency.
			if o.state.Receipts["minutes_fast:"+fullID] == fastKey && strings.HasPrefix(o.state.Receipts["minutes:"+fullID], "synced:") {
				res.Skipped++
				continue
			}
			allCands = append(allCands, candidate{kind: kind, entry: entry, fullID: fullID, fastKey: fastKey})
		}
	}

	// Prioritize newest entries so recent minutes land within budget; overflow items are resumed on the next pulse.
	slices.SortStableFunc(allCands, func(a, b candidate) int {
		return cmp.Or(b.entry.Updated.Compare(a.entry.Updated), strings.Compare(a.fullID, b.fullID))
	})
	if len(allCands) > opts.MaxProcess {
		res.Remaining = len(allCands) - opts.MaxProcess
		allCands = allCands[:opts.MaxProcess]
	}

	type fetchedItem struct {
		cand   candidate
		detail wire.KBDetail
		ok     bool
		err    error
	}
	fetched := make([]fetchedItem, len(allCands))

	if len(allCands) == 1 {
		if scanCtx.Err() == nil {
			d, err := o.c.KBGet(scanCtx, wire.KBGetParams{ID: allCands[0].entry.ID, Kind: allCands[0].kind})
			fetched[0] = fetchedItem{cand: allCands[0], detail: d.Detail, ok: err == nil, err: err}
		} else {
			res.TimedOut = true
			res.Remaining++
		}
	} else if len(allCands) > 1 {
		workers := min(opts.Concurrency, len(allCands))
		jobs := make(chan int, len(allCands))
		for i := range allCands {
			jobs <- i
		}
		close(jobs)
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobs {
					if scanCtx.Err() != nil {
						return
					}
					c := allCands[idx]
					d, err := o.c.KBGet(scanCtx, wire.KBGetParams{ID: c.entry.ID, Kind: c.kind})
					fetched[idx] = fetchedItem{cand: c, detail: d.Detail, ok: err == nil, err: err}
				}
			}()
		}
		wg.Wait()
	}

	index := map[string]meeting.Meeting{}
	fastByID := map[string]string{}
	var ordered []string
	var errs []error
	for _, f := range fetched {
		if f.cand.fullID == "" {
			// Count items not yet started due to budget expiry as remaining so background sweeps can resume them.
			res.TimedOut = true
			res.Remaining++
			continue
		}
		if !f.ok {
			if errors.Is(f.err, context.DeadlineExceeded) || errors.Is(f.err, context.Canceled) || scanCtx.Err() != nil {
				res.TimedOut = true
				res.Remaining++
				continue
			}
			errs = append(errs, f.err)
			continue
		}
		m, ok := meeting.Decode(f.cand.entry, f.detail, o.nowAt, owner)
		if !ok {
			continue
		}
		index[m.ID] = m
		fastByID[m.ID] = f.cand.fastKey
		ordered = append(ordered, m.ID)
	}

	for i, id := range ordered {
		if time.Now().After(deadline) {
			res.TimedOut = true
			res.Remaining += len(ordered) - i
			break
		}
		m := index[id]
		m.Link(index)
		synced, skipped, pendingBody, e := o.consumeMeetingBounded(m, deadline)
		if e != nil {
			errs = append(errs, e)
			continue
		}
		if synced {
			res.Synced++
			if fk := fastByID[id]; fk != "" {
				o.state.Receipts["minutes_fast:"+id] = fk
			}
		} else if skipped {
			res.Skipped++
			if fk := fastByID[id]; fk != "" {
				o.state.Receipts["minutes_fast:"+id] = fk
			}
		} else if pendingBody {
			res.PendingBody++
			// Body not generated yet: never write minutes_fast so the next round rescans once the body arrives.
			delete(o.state.Receipts, "minutes_fast:"+id)
		}
	}

	res.Summary = formatScanSummary(res)
	ms := ensureMinutesSync(o.state)
	ms.LastRunAt = o.nowAt
	if opts.Auto {
		ms.LastAutoAt = o.nowAt
	}
	ms.LastSummary = res.Summary
	ms.LastSyncedCount = res.Synced
	ms.LastSkipped = res.Skipped
	ms.LastRemaining = res.Remaining

	// Return an error only if all list fetches failed with zero useful scans; early budget exit is normal degradation and must not error with 499.
	if len(listErrs) == 3 && res.Synced == 0 && res.Skipped == 0 && res.PendingBody == 0 {
		return res, errors.Join(listErrs...)
	}
	if opts.Auto {
		return res, nil
	}
	if len(errs) > 0 && res.Synced == 0 && res.Skipped == 0 && res.PendingBody == 0 && !res.TimedOut {
		return res, errors.Join(errs...)
	}
	return res, nil
}

func formatScanSummary(r ScanResult) string {
	parts := []string{
		fmt.Sprintf("新增/更新 %d 场", r.Synced),
		fmt.Sprintf("跳过已同步 %d 场", r.Skipped),
	}
	if r.PendingBody > 0 {
		parts = append(parts, fmt.Sprintf("待飞书生成正文 %d 场", r.PendingBody))
	}
	if r.Remaining > 0 {
		parts = append(parts, fmt.Sprintf("余下 %d 条将由后台自动续扫", r.Remaining))
	}
	return "会议同步完成：" + strings.Join(parts, "，")
}

func (o *op) consumeMeeting(m meeting.Meeting) error {
	_, _, _, err := o.consumeMeetingBounded(m, time.Time{})
	return err
}

// consumeMeetingBounded fixes the permanent-skip bug when a meeting body arrives late:
// when empty, record only "meta_only:<rev>" and register PendingBody so later body arrival or fingerprint changes trigger a rescan.
func (o *op) consumeMeetingBounded(m meeting.Meeting, deadline time.Time) (synced, skipped, pendingBody bool, err error) {
	key := "minutes:" + m.ID
	prev := o.state.Receipts[key]
	if !m.HasBody || len(m.Lines) == 0 {
		// Never lock metadata_only as "seen", and never overwrite an already fully synced version.
		if !strings.HasPrefix(prev, "synced:") && prev != m.Version {
			o.state.Receipts[key] = "meta_only:" + m.RawRev
		}
		o.upsertPendingMinute(m)
		return false, false, true, nil
	}
	syncedMark := "synced:" + m.Version
	if prev == syncedMark || prev == m.Version {
		o.clearPendingMinute(m.ID)
		return false, true, false, nil
	}
	if err = o.load(); err != nil {
		return false, false, false, err
	}
	if err = o.distributeBounded(m, deadline); err != nil {
		return false, false, false, err
	}
	o.state.Receipts[key] = syncedMark
	o.clearPendingMinute(m.ID)
	return true, false, false, nil
}

// The event path performs no list queries and no recursive KB traversal; a recording backfills at most one meeting and one calendar event.
func (o *op) meetingChanged(kind, id string) error {
	if err := o.all(); err != nil {
		return err
	}
	if len(o.profiles) == 0 {
		return nil
	}
	owner, err := o.c.KBOwner(o)
	if err != nil {
		return err
	}
	read := func(kind, id string) (meeting.Meeting, bool, error) {
		r, e := o.c.KBGet(o, wire.KBGetParams{Kind: kind, ID: id})
		if e != nil {
			return meeting.Meeting{}, false, e
		}
		m, ok := meeting.Changed(wire.KBEntry{Kind: kind, ID: id}, r.Detail, o.nowAt, owner)
		return m, ok, nil
	}
	m, ok, err := read(kind, id)
	if err != nil || !ok {
		return err
	}
	linked := func(src meeting.Meeting, want string) (meeting.Meeting, bool, error) {
		for _, ref := range src.Refs {
			if key, found := strings.CutPrefix(ref, want+"/"); found {
				other, ok, err := read(want, key)
				// Allow enriching context with calendar metadata lacking an end time only when the primary item is already a meeting.
				return other, ok || want == "events" && other.ID == ref, err
			}
		}
		return meeting.Meeting{}, false, nil
	}
	join := func(dst *meeting.Meeting, src meeting.Meeting) {
		if !slices.Contains(dst.Refs, src.ID) {
			dst.Refs = append(dst.Refs, src.ID)
		}
		dst.Link(map[string]meeting.Meeting{src.ID: src})
	}
	if kind == "events" {
		other, found, e := linked(m, "meetings")
		if found {
			join(&other, m)
			e = o.consumeMeeting(other)
		}
		return errors.Join(e, o.consumeMeeting(m))
	}
	calendar, found, e := linked(m, "events")
	if found {
		join(&m, calendar)
	} else if kind == "recordings" {
		related, exists, err := linked(m, "meetings")
		e = errors.Join(e, err)
		if exists {
			cal, has, err := linked(related, "events")
			e = errors.Join(e, err)
			if has {
				join(&related, cal)
			}
			join(&m, related)
		}
	}
	return errors.Join(e, o.consumeMeeting(m))
}

func (o *op) distribute(m meeting.Meeting) error {
	return o.distributeBounded(m, time.Time{})
}

// distributeBounded distills a project-assigned meeting into 1 structured highlights record (title + time + key conclusions/actions + source refs),
// avoiding fragmented line-by-line records and never dumping unattributed ordinary meetings into the approval queue as noisy check cards.
func (o *op) distributeBounded(m meeting.Meeting, deadline time.Time) error {
	hints := map[int]string{}
	var options []string
	for _, p := range o.profiles {
		options = append(options, p.ID+":"+p.Name)
	}
	allowAI := o.config.AI && len(options) > 1 && len(m.Lines) < 200 && len(toJSON(m.Lines)) < 96000
	if allowAI && !deadline.IsZero() && time.Until(deadline) < 2500*time.Millisecond {
		allowAI = false
	}
	if allowAI {
		timeout := 4 * time.Second
		if !deadline.IsZero() {
			timeout = min(timeout, time.Until(deadline)-500*time.Millisecond)
		}
		if timeout >= 2*time.Second {
			answer := o.completeBounded("按议题拆分会议，返回 JSON 对象，键为从0开始的行号，值只能是已有项目 ID；不确定则省略。", toJSON([]any{options, m.Title, m.Lines}), 600, timeout)
			if json.Unmarshal([]byte(answer), &hints) != nil {
				hints = nil
			}
		}
	}

	routed := meeting.Route(m, o.profiles, o.state, hints)
	type projectBucket struct {
		proj      project
		decisions []string
		metrics   []string
		facts     []string
		actions   []string
	}
	buckets := map[string]*projectBucket{}
	var bucketOrder []string

	appendUnique := func(list []string, val string) []string {
		val = strings.TrimSpace(val)
		if val == "" || slices.Contains(list, val) {
			return list
		}
		return append(list, val)
	}

	baseRef := strings.TrimSpace(m.ID + " · " + m.At.Format(time.RFC3339) + " · " + strings.Join(m.Refs, ",") + " " + strings.TrimSpace(m.URL))

	for i, id := range routed {
		line := m.Lines[i]
		// 0.9.0 noise reduction: stop pushing unattributed ordinary meetings into the approval queue as check cards.
		if id == "" {
			continue
		}
		p, e := o.profile(id)
		if e != nil {
			return e
		}
		bk := buckets[id]
		if bk == nil {
			bk = &projectBucket{proj: p}
			buckets[id] = bk
			bucketOrder = append(bucketOrder, id)
		}

		// A meeting may be ingested first and linked to a calendar event later; reuse the linked key set to avoid duplicate action items.
		lineKey := func(ref string) string { return store.Hash("line", id, ref, line.Kind, line.Text, line.Who) }
		key := lineKey(m.ID)
		keys := []string{key}
		for _, related := range m.Refs {
			keys = append(keys, lineKey(related))
		}
		markSeen := func() {
			for _, k := range keys {
				o.state.Receipts[k] = "seen"
			}
		}

		if line.Kind == "action" {
			actionLabel := line.Text
			if line.Who != "" {
				actionLabel += "（@" + line.Who + "）"
			}
			bk.actions = appendUnique(bk.actions, actionLabel)
			if !slices.ContainsFunc(keys, func(k string) bool { return o.state.Receipts[k] != "" }) {
				if line.Owned {
					title := line.Text
					for _, prefix := range []string{"行动项：", "待办：", "我负责", "我来"} {
						title = strings.TrimSpace(strings.TrimPrefix(title, prefix))
					}
					if title != "" {
						ref := m.ID + " · " + m.At.Format(time.RFC3339) + "#" + line.Anchor + " · " + strings.Join(m.Refs, ",") + " " + m.URL
						if _, e = o.intake(p, title, ref, key, false); e != nil {
							return e
						}
					}
				}
			}
			markSeen()
			continue
		}

		switch line.Kind {
		case "decisions":
			bk.decisions = appendUnique(bk.decisions, line.Text)
		case "metrics":
			bk.metrics = appendUnique(bk.metrics, line.Text)
		default:
			bk.facts = appendUnique(bk.facts, line.Text)
		}
		markSeen()
	}

	meetingRefIDs := append([]string{m.ID}, m.Refs...)
	findExistingCard := func(p project) *store.Record {
		for i := len(p.Records) - 1; i >= 0; i-- {
			r := p.Records[i]
			if r == nil || r.Status != "active" || r.SourceType != "meeting" || r.Node != "" {
				continue
			}
			for _, mid := range meetingRefIDs {
				if mid != "" && strings.Contains(r.SourceRef, mid) {
					return r
				}
			}
		}
		return nil
	}

	cleanTitle := first(strings.TrimSpace(m.CleanTitle), clip(strings.TrimSpace(m.Title), 48), "会议要点")
	cardTitle := clip("会议纪要 · "+cleanTitle, 60)

	for _, id := range bucketOrder {
		bk := buckets[id]
		if len(bk.decisions) == 0 && len(bk.metrics) == 0 && len(bk.facts) == 0 && len(bk.actions) == 0 {
			continue
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "时间：%s\n", m.At.In(o.zone).Format("2006-01-02 15:04"))
		if len(bk.decisions) > 0 {
			sb.WriteString("核心结论：\n")
			for _, d := range bk.decisions[:min(8, len(bk.decisions))] {
				sb.WriteString("- " + clip(d, 200) + "\n")
			}
		}
		if len(bk.metrics) > 0 {
			sb.WriteString("关键数据与口径：\n")
			for _, x := range bk.metrics[:min(6, len(bk.metrics))] {
				sb.WriteString("- " + clip(x, 200) + "\n")
			}
		}
		if len(bk.facts) > 0 {
			sb.WriteString("要点与事实：\n")
			for _, x := range bk.facts[:min(8, len(bk.facts))] {
				sb.WriteString("- " + clip(x, 200) + "\n")
			}
		}
		if len(bk.actions) > 0 {
			sb.WriteString("行动项：\n")
			for _, x := range bk.actions[:min(8, len(bk.actions))] {
				sb.WriteString("- " + clip(x, 200) + "\n")
			}
		}
		if u := strings.TrimSpace(m.URL); u != "" {
			fmt.Fprintf(&sb, "来源：%s\n", clip(u, 220))
		}
		content := strings.TrimSpace(sb.String())

		col := "facts"
		if len(bk.decisions) > 0 {
			col = "decisions"
		}

		// If the same meeting already produced a card (e.g., recording supplement or body update), smoothly merge or upgrade it into 1 distilled card.
		existing := findExistingCard(bk.proj)
		if existing != nil {
			if existing.Content == content {
				continue
			}
			// For linked sources (e.g., a recording supplementing an already-ingested meeting), retain previously uncovered highlights to avoid data loss.
			if !strings.Contains(existing.SourceRef, m.ID) && !strings.Contains(content, existing.Content) {
				merged := mergeMeetingCardContent(existing.Content, content)
				if merged == existing.Content {
					continue
				}
				content = merged
			}
			rec := args{
				"column":      col,
				"title":       cardTitle,
				"content":     content,
				"source_type": "meeting",
				"source_ref":  baseRef,
				"inject":      "false",
			}
			if existing.Column == col {
				rec["replace"] = existing.ID
			} else {
				existing.Status = "superseded"
				existing.Inject = false
			}
			newID, e := o.record(bk.proj, "record", rec)
			if e != nil {
				return e
			}
			if existing.Column != col {
				existing.SupersededBy = newID
			}
		} else {
			rec := args{
				"column":      col,
				"title":       cardTitle,
				"content":     content,
				"source_type": "meeting",
				"source_ref":  baseRef,
				"inject":      "false",
			}
			if _, e := o.record(bk.proj, "record", rec); e != nil {
				return e
			}
		}

		// When budget is tight, refresh only the structured summary instead of firing another 15s model call per project.
		if !deadline.IsZero() && time.Until(deadline) < 2*time.Second {
			o.summarizeFast(bk.proj)
		} else {
			if e := o.summarize(bk.proj); e != nil {
				return e
			}
		}
	}
	return nil
}

func mergeMeetingCardContent(oldContent, newContent string) string {
	oldLines := strings.Split(oldContent, "\n")
	existing := map[string]bool{}
	for _, l := range oldLines {
		existing[strings.TrimSpace(l)] = true
	}
	var extras []string
	for _, l := range strings.Split(newContent, "\n") {
		tr := strings.TrimSpace(l)
		if tr == "" || strings.HasPrefix(tr, "时间：") || strings.HasPrefix(tr, "来源：") || existing[tr] {
			continue
		}
		if strings.HasSuffix(tr, "：") {
			continue
		}
		extras = append(extras, tr)
		existing[tr] = true
	}
	if len(extras) == 0 {
		return oldContent
	}
	return strings.TrimSpace(oldContent) + "\n补充要点：\n" + strings.Join(extras, "\n")
}

func (o *op) summarizeFast(p project) {
	if o.ts == nil {
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s｜目标：%s\n背景：%s\n红线：%s\n", p.Name, p.Goal, p.Note, p.Settings.Redlines)
	counts := map[string]int{}
	for _, t := range o.ts {
		if o.state.NodeProject[t.ID] == p.ID {
			counts[graph.State(t)]++
		}
	}
	fmt.Fprintf(&b, "进展：%s\n", toJSON(counts))
	p.SummaryAt = o.nowAt
	p.SummaryMode = "结构化"
	p.Summary = b.String()
}

func trackMention(p project, id, text string) bool {
	tr := graph.Track(p.Project, p.Membership[id])
	return tr != nil && policy.Has(text, tr.Name)
}

// lark.messages has no public wire payload type; treat it purely as a wake-up signal and never consume its payload text.
type chatInfo struct {
	Source, Kind string
	SourceID     string `json:"source_id"`
}

func (o *op) chatMeta(ctx context.Context, id string) (chatInfo, error) {
	zero := 0
	var meta chatInfo
	d, e := o.detail(ctx, wire.KBGetParams{Kind: "chats", ID: id, RecentChars: &zero})
	if e != nil {
		return meta, e
	}
	if d.Kind != "chats" || d.ID != id || json.Unmarshal(d.Meta, &meta) != nil {
		return meta, errors.New("无效的群归档")
	}
	return meta, nil
}

func (o *op) chats(only string) error {
	return o.chatsBounded(only, 0)
}

func (o *op) chatsBounded(only string, budget time.Duration) error {
	if !o.config.Lark {
		return nil
	}
	var deadline time.Time
	if budget > 0 {
		deadline = time.Now().Add(budget)
	}
	var errs []error
	var projects []project
	groups := map[string]bool{}
	for id, local := range o.state.Projects {
		if id == "" || !local.Settings.Autonomous || len(local.Settings.Contacts) == 0 {
			continue
		}
		if local.Status != "active" {
			continue
		}
		p := project{local}
		projects = append(projects, p)
		for _, chat := range p.Chats {
			if only == "" || only == chat {
				groups[chat] = true
			}
		}
	}
	for chat := range groups {
		if !deadline.IsZero() && time.Now().After(deadline) {
			break
		}
		ctx := o.Context
		var cancel context.CancelFunc
		if !deadline.IsZero() {
			ctx, cancel = context.WithDeadline(o.Context, deadline)
		}
		meta, err := o.chatMeta(ctx, chat)
		if cancel != nil {
			cancel()
		}
		if err != nil {
			if !deadline.IsZero() && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
				break
			}
			errs = append(errs, err)
			continue
		}
		if meta.Source != "lark" || meta.Kind != "group" {
			continue
		}
		for _, day := range []string{o.nowAt.Add(-15 * time.Minute).Format(time.DateOnly), o.nowAt.Format(time.DateOnly)} {
			if !deadline.IsZero() && time.Now().After(deadline) {
				break
			}
			key := "read:" + chat + day
			if o.readDays[key] {
				continue
			}
			o.readDays[key] = true
			dayCtx := o.Context
			var dayCancel context.CancelFunc
			if !deadline.IsZero() {
				dayCtx, dayCancel = context.WithDeadline(o.Context, deadline)
			}
			result, e := o.c.KBDay(dayCtx, wire.KBDayParams{ID: chat, Day: day})
			if dayCancel != nil {
				dayCancel()
			}
			if e != nil {
				if !deadline.IsZero() && (errors.Is(e, context.DeadlineExceeded) || errors.Is(e, context.Canceled)) {
					break
				}
				errs = append(errs, e)
				continue
			}
			for _, msg := range result.Messages {
				if msg.SentBy != "" || msg.Authored != "" || !msg.RecalledAt.IsZero() {
					continue
				}
				stamp, rest, ok := strings.Cut(strings.TrimPrefix(msg.Text, "- "), " ")
				if !ok {
					continue
				}
				at, e := time.ParseInLocation("2006-01-02 15:04", day+" "+stamp, o.zone)
				if e != nil || at.After(o.nowAt) || o.nowAt.Sub(at) > 15*time.Minute {
					continue
				}
				sender, text, ok := strings.Cut(rest, ": ")
				if !ok || sender == "我" || text == "" {
					continue
				}
				var matches []project
				for _, p := range projects {
					if !at.Before(p.Settings.Since) && slices.Contains(p.Chats, chat) && slices.Contains(p.Settings.Contacts, sender) {
						matches = append(matches, p)
					}
				}
				if len(matches) != 1 {
					continue
				}
				ref := fmt.Sprintf("%s/%s#%d", chat, day, msg.N)
				if e = o.message(matches[0], sender, text, ref); e != nil {
					errs = append(errs, e)
				}
			}
		}
	}
	return errors.Join(errs...)
}

func (o *op) message(p project, sender, text, ref string) error {
	key := store.Hash("lark", p.ID, ref)
	if o.state.Receipts[key] != "" {
		return nil
	}
	title := clip(text, 80)
	switch {
	case policy.Scope(text) || policy.Red(text):
		gate := policy.Gate(text, 0, false)
		o.propose(p, "red", gate+" · "+title, "可能超出既定范围或需对外表态。请先评估影响与授权。\n"+text, ref, "", "")
		o.notify(p, gate, ref)
	case policy.Has(text, "请", "帮我", "麻烦", "能否", "需要你"):
		id, e := o.intake(p, text, ref, ref, true)
		if e != nil {
			return e
		}
		draft := "收到，我会先核对范围和所需材料，再反馈进展。"
		if id != "" && id != "pending" {
			draft = "已记录这项请求，结果核实后再反馈。"
		}
		q := o.propose(p, "draft", "回复 "+sender+" · "+title, draft, ref, id, "")
		q.Source = ref
	default:
		if _, e := o.record(p, "record", args{"column": "facts", "title": title, "content": text, "source_type": "lark", "source_ref": ref, "inject": "false"}); e != nil {
			return e
		}
		if e := o.summarize(p); e != nil {
			return e
		}
	}
	o.state.Receipts[key] = "seen"
	return nil
}
