package kb

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func normalizeSensitiveCategories(cats []string) []string {
	var out []string
	for _, raw := range cats {
		c := strings.TrimSpace(strings.ToLower(raw))
		if kbwire.IsSensitiveCategory(c) && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return out
}

func mergeSensitiveCategories(existing, added []string) []string {
	if len(existing) == 0 && len(added) == 0 {
		return nil
	}
	combined := make([]string, 0, len(existing)+len(added))
	combined = append(combined, existing...)
	combined = append(combined, added...)
	return normalizeSensitiveCategories(combined)
}

func applySensitiveCategories(cats []string, t *Tagging) {
	norm := normalizeSensitiveCategories(cats)
	if len(norm) == 0 {
		return
	}
	t.SensitiveCategories = mergeSensitiveCategories(t.SensitiveCategories, norm)
}

func applySensitiveItem(cats []string, it *Item) {
	norm := normalizeSensitiveCategories(cats)
	if len(norm) == 0 {
		return
	}
	existingCat := strings.TrimSpace(strings.ToLower(it.Category))
	alreadyUntyped := it.Sensitive && !kbwire.IsSensitiveCategory(existingCat)
	combined := mergeSensitiveCategories(it.SensitiveCategories, norm)
	if kbwire.IsSensitiveCategory(existingCat) {
		combined = mergeSensitiveCategories(combined, []string{existingCat})
	}
	it.SensitiveCategories = combined
	it.Sensitive = true
	if alreadyUntyped || len(combined) != 1 {
		// Monotonic fail-closed: once an item is sensitive without a single category (explicitly
		// untyped sensitive or carrying multiple distinct sensitive categories), never narrow Category
		// back to a single category on subsequent updates.
		it.Category = ""
		return
	}
	it.Category = combined[0]
}

// mergeItemSensitivity monotonically merges src's sensitivity metadata into dst without downgrading untyped or
// multi-category sensitivity. It reports whether dst's sensitivity fields changed.
func mergeItemSensitivity(dst, src *Item) bool {
	if dst == nil || src == nil {
		return false
	}
	srcSens, srcCat := SensitivityOfItem(src)
	if !srcSens {
		return false
	}
	prevSens, prevCat := dst.Sensitive, dst.Category
	prevCats := slices.Clone(dst.SensitiveCategories)
	srcCats := normalizeSensitiveCategories(src.SensitiveCategories)
	if kbwire.IsSensitiveCategory(srcCat) {
		srcCats = mergeSensitiveCategories(srcCats, []string{srcCat})
	}
	if len(srcCats) > 0 {
		applySensitiveItem(srcCats, dst)
	}
	if srcCat == "" {
		// src was explicitly untyped sensitive or multi-category: preserve fail-closed untyped state.
		dst.Sensitive = true
		dst.Category = ""
	}
	return dst.Sensitive != prevSens || dst.Category != prevCat || !slices.Equal(dst.SensitiveCategories, prevCats)
}

// SensitivityOfTagging reports whether an entity's add-only SensitiveCategories make it sensitive, and its single
// category when exactly one distinct sensitive category is present ("" when multiple, so single-category grants fail closed).
func SensitivityOfTagging(t Tagging) (sensitive bool, category string) {
	cats := normalizeSensitiveCategories(t.SensitiveCategories)
	switch len(cats) {
	case 0:
		return false, ""
	case 1:
		return true, cats[0]
	default:
		return true, ""
	}
}

// SensitivityOfItem reports an item's effective sensitivity and single category across Sensitive, Category, and
// add-only SensitiveCategories. Untyped sensitive items or items spanning multiple categories return (true, "").
func SensitivityOfItem(it *Item) (sensitive bool, category string) {
	if it == nil {
		return false, ""
	}
	cat := strings.TrimSpace(strings.ToLower(it.Category))
	catSens := kbwire.IsSensitiveCategory(cat)
	if it.Sensitive && !catSens {
		return true, ""
	}
	cats := normalizeSensitiveCategories(it.SensitiveCategories)
	if catSens {
		cats = mergeSensitiveCategories(cats, []string{cat})
	}
	switch len(cats) {
	case 0:
		return false, ""
	case 1:
		return true, cats[0]
	default:
		return true, ""
	}
}

func applyEntrySensitivity(en *Entry, sens bool, cat string) {
	if sens {
		en.Sensitive = true
		en.Category = cat
	}
}

// EntitySensitivity reports the effective sensitivity and single category (empty when untyped or multi-category) of any
// stored knowledge-base entity kind.
func (e *Engine) EntitySensitivity(kind, id string) (sensitive bool, category string, exists bool) {
	if e.ArchiveHidden(kind, id) {
		return true, "", false
	}
	if e == nil || e.Store == nil || id == "" {
		return false, "", false
	}
	switch kind {
	case KindDoc, KindMeeting, KindEvent:
		it, ok := e.Store.Item(kind, id)
		if !ok {
			return false, "", false
		}
		sens, cat := SensitivityOfItem(it)
		return sens, cat, true
	case KindProject:
		p, ok := e.Store.Project(id)
		if !ok {
			return false, "", false
		}
		sens, cat := SensitivityOfTagging(p.Tagging)
		return sens, cat, true
	case KindPerson:
		p, ok := e.Store.Person(id)
		if !ok {
			return false, "", false
		}
		sens, cat := SensitivityOfTagging(p.Tagging)
		return sens, cat, true
	case KindChat:
		c, ok := e.Store.Chat(id)
		if !ok {
			return false, "", false
		}
		sens, cat := SensitivityOfTagging(c.Tagging)
		return sens, cat, true
	case KindTopic:
		t, ok := e.Store.Topic(id)
		if !ok {
			return false, "", false
		}
		sens, cat := SensitivityOfTagging(t.Tagging)
		return sens, cat, true
	case KindRecording:
		r, ok := e.Store.Recording(id)
		if !ok {
			return false, "", false
		}
		sens, cat := SensitivityOfTagging(r.Tagging)
		return sens, cat, true
	default:
		return false, "", false
	}
}

func parseEntityRel(rel string) (kind, id string, ok bool) {
	p := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(rel)), "/")
	kind, rest, found := strings.Cut(p, "/")
	if !found || rest == "" {
		return "", "", false
	}
	switch kind {
	case KindDoc, KindMeeting, KindEvent:
		if strings.Contains(rest, "/") {
			return "", "", false
		}
		var hasSuffix bool
		id, hasSuffix = strings.CutSuffix(rest, ".json")
		if !hasSuffix || id == "" {
			return "", "", false
		}
	case KindProject, KindPerson, KindChat, KindTopic, KindRecording:
		id, _, _ = strings.Cut(rest, "/")
		if id == "" || strings.HasPrefix(id, ".") {
			return "", "", false
		}
	default:
		return "", "", false
	}
	return kind, id, true
}

// EntitySensitivityFromRel resolves a store-relative search path (docs/<id>.json, meetings/<id>.json, events/<id>.json,
// projects/<id>/..., people/<id>/..., chats/<id>/..., topics/<id>/..., recordings/<id>/...) to its entity sensitivity.
func (e *Engine) EntitySensitivityFromRel(rel string) (sensitive bool, category string, ok bool) {
	kind, id, parsed := parseEntityRel(rel)
	if !parsed {
		return false, "", false
	}
	return e.EntitySensitivity(kind, id)
}

func (e *Engine) entitySensitivityStrict(kind, id string) (sensitive bool, category string, exists bool, err error) {
	if e == nil || e.Store == nil {
		return false, "", false, nil
	}
	if id == "" || SafeID(id) != id {
		return false, "", false, errors.New("invalid entity id")
	}
	switch kind {
	case KindDoc, KindMeeting, KindEvent:
		it, ok, err := e.Store.ItemStrict(kind, id)
		if err != nil || !ok {
			return false, "", false, err
		}
		sens, cat := SensitivityOfItem(it)
		return sens, cat, true, nil
	case KindProject:
		p, ok, err := e.Store.ProjectStrict(id)
		if err != nil || !ok {
			return false, "", false, err
		}
		sens, cat := SensitivityOfTagging(p.Tagging)
		return sens, cat, true, nil
	case KindPerson:
		p, ok, err := e.Store.PersonStrict(id)
		if err != nil || !ok {
			return false, "", false, err
		}
		sens, cat := SensitivityOfTagging(p.Tagging)
		return sens, cat, true, nil
	case KindChat:
		c, ok, err := e.Store.ChatStrict(id)
		if err != nil || !ok {
			return false, "", false, err
		}
		sens, cat := SensitivityOfTagging(c.Tagging)
		return sens, cat, true, nil
	case KindTopic:
		var t Topic
		ok, err := readRegularJSONStrict(e.Store.path(KindTopic, id, "meta.json"), &t)
		if err != nil || !ok {
			return false, "", false, err
		}
		if t.Slug == "" {
			return false, "", false, errors.New("invalid topic metadata")
		}
		sens, cat := SensitivityOfTagging(t.Tagging)
		return sens, cat, true, nil
	case KindRecording:
		return e.Store.recordingSensitivityStrict(id)
	default:
		return false, "", false, nil
	}
}

func (s *Store) recordingSensitivityStrict(id string) (sensitive bool, category string, exists bool, err error) {
	s.recFilesMu.RLock()
	defer s.recFilesMu.RUnlock()
	groupUndo, err := s.readKBDocCommitUndo(id)
	if err != nil {
		return false, "", false, err
	}
	var raw []byte
	var fromOverlay bool
	if groupUndo != nil {
		if data, ok := groupUndo.Files["meta.json"]; ok {
			raw, fromOverlay = data, true
		}
	}
	if !fromOverlay {
		undo, err := s.readRecordingUndo(id)
		if err != nil {
			return false, "", false, err
		}
		if undo != nil {
			if data, ok := undo.Files["meta.json"]; ok {
				raw, fromOverlay = data, true
			}
		}
	}
	if fromOverlay {
		if raw == nil {
			return false, "", false, nil
		}
	} else {
		var ok bool
		raw, ok, err = readRegularFileStrict(s.path(KindRecording, id, "meta.json"))
		if err != nil || !ok {
			return false, "", false, err
		}
	}
	var r Recording
	if err := json.Unmarshal(raw, &r); err != nil {
		return false, "", false, err
	}
	sens, cat := SensitivityOfTagging(r.Tagging)
	return sens, cat, true, nil
}

// DocSensitive reports whether an entity carries sensitive information (explicit flag or a sensitive category).
func DocSensitive(sensitive bool, category string) bool {
	return sensitive || kbwire.IsSensitiveCategory(category)
}

func searchDocIDFromRel(rel string) (string, bool) {
	p := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(rel)), "/")
	rest, ok := strings.CutPrefix(p, KindDoc+"/")
	if !ok || strings.Contains(rest, "/") {
		return "", false
	}
	id, ok := strings.CutSuffix(rest, ".json")
	if !ok {
		// Tiered results group document text with its JSON entry.
		id, ok = strings.CutSuffix(rest, ".md")
	}
	return id, ok && id != ""
}

// DocSkipPath maps a store-relative entity path to its sensitivity for search path filtering.
func DocSkipPath(e *Engine, hide func(sensitive bool, category string) bool) func(rel string) bool {
	return func(rel string) bool {
		if id, doc := searchDocIDFromRel(rel); doc {
			// A missing or unreadable document cannot establish a grant.
			if e == nil || e.Store == nil || SafeID(id) != id {
				return true
			}
			it, exists, err := e.Store.ItemStrict(KindDoc, id)
			if err != nil || !exists {
				return true
			}
			sens, cat := SensitivityOfItem(it)
			return hide != nil && hide(sens, cat)
		}
		kind, id, parsed := parseEntityRel(rel)
		if !parsed {
			return false
		}
		sens, cat, exists, err := e.entitySensitivityStrict(kind, id)
		if err != nil {
			return true
		}
		return exists && hide != nil && hide(sens, cat)
	}
}

// FilterProjectTree removes hidden projects from Ancestors, Children, and Parent, then recomputes Parent and Depth
// from the remaining visible ancestors so hidden parent or child projects never leak through tree views.
func FilterProjectTree(t ProjectTree, hidden func(kind, id string) bool) ProjectTree {
	if hidden == nil {
		return t
	}
	hideRef := func(ref ProjectRef) bool { return hidden(KindProject, ref.ID) }
	t.Ancestors = slices.DeleteFunc(slices.Clone(t.Ancestors), hideRef)
	if t.Ancestors == nil {
		t.Ancestors = []ProjectRef{}
	}
	t.Children = slices.DeleteFunc(slices.Clone(t.Children), hideRef)
	if t.Children == nil {
		t.Children = []ProjectRef{}
	}
	if n := len(t.Ancestors); n > 0 {
		parent := t.Ancestors[n-1]
		t.Parent = &parent
	} else if t.Parent == nil || hideRef(*t.Parent) {
		t.Parent = nil
	}
	t.Depth = 1 + len(t.Ancestors)
	return t
}

// FilterTreeUndo clears a hidden parent from a tree-edit undo payload, returning nil when nothing visible remains.
func FilterTreeUndo(undo *UserUpdate, hidden func(kind, id string) bool) *UserUpdate {
	if undo == nil || hidden == nil {
		return undo
	}
	if undo.Parent != nil && *undo.Parent != "" && hidden(KindProject, *undo.Parent) {
		undo.Parent = nil
	}
	if undo.Parent == nil && undo.Milestones == nil {
		return nil
	}
	return undo
}

func scrubEntry(en Entry, hidden func(kind, id string) bool) Entry {
	en.Sources = filterDetailSources(en.Sources, hidden)
	en.Freshness = filterFreshness(en.Freshness, hidden)
	if en.MeetingRef != nil && hidden(string(en.MeetingRef.Kind), string(en.MeetingRef.ID)) {
		en.MeetingRef = nil
	}
	if en.MeetingID != "" && hidden(KindMeeting, en.MeetingID) {
		en.MeetingID = ""
	}
	return en
}

// FilterEntries returns entries with any entry hidden by hidden removed (or entries unchanged when hidden is nil),
// scrubbing hidden sources, freshness evidence, and meeting references from each remaining entry.
func FilterEntries(entries []Entry, hidden func(kind, id string) bool) []Entry {
	if hidden == nil || len(entries) == 0 {
		return entries
	}
	out := make([]Entry, 0, len(entries))
	for _, en := range entries {
		if hidden(en.Kind, en.ID) {
			continue
		}
		out = append(out, scrubEntry(en, hidden))
	}
	return out
}

// VisibilityMemo caches hidden decisions for kind/id references within one request. Its zero value is ready for use;
// a request must not share it between goroutines.
type VisibilityMemo struct {
	decisions map[string]bool
}

// Hidden returns the cached decision for kind/id, resolving and caching it once on first use.
func (m *VisibilityMemo) Hidden(kind, id string, resolve func() bool) bool {
	key := kind + "\x00" + id
	if hidden, ok := m.decisions[key]; ok {
		return hidden
	}
	hidden := resolve()
	if m.decisions == nil {
		m.decisions = make(map[string]bool)
	}
	m.decisions[key] = hidden
	return hidden
}

// Len returns the number of cached kind/id decisions.
func (m *VisibilityMemo) Len() int { return len(m.decisions) }

// FilterVisibleSensitive removes entries whose own carried sensitivity is hidden by hide. List paths populate
// Sensitive and Category for every entity kind, so this needs no store reads. It deliberately leaves Sources and
// Freshness untouched: list RPCs page first and scrub only the returned page with ScrubEntryEvidence.
func FilterVisibleSensitive(entries []Entry, hide func(sensitive bool, category string) bool) []Entry {
	if hide == nil || len(entries) == 0 {
		return entries
	}
	out := make([]Entry, 0, len(entries))
	for _, en := range entries {
		if hide(en.Sensitive, en.Category) {
			continue
		}
		out = append(out, en)
	}
	return out
}

// ScrubEntryEvidence returns entries with hidden sources, freshness evidence, and meeting references removed. It
// copies each entry before changing its evidence, so the caller's filtered list and tag calculations are not mutated.
func ScrubEntryEvidence(entries []Entry, hidden func(kind, id string) bool) []Entry {
	if hidden == nil || len(entries) == 0 {
		return entries
	}
	out := make([]Entry, len(entries))
	for i, en := range entries {
		out[i] = scrubEntry(en, hidden)
	}
	return out
}

// VisibleParent returns parent unchanged unless hidden reports kind/parent is hidden.
func VisibleParent(parent, kind string, hidden func(kind, id string) bool) string {
	if hidden != nil && parent != "" && hidden(kind, parent) {
		return ""
	}
	return parent
}

// FilterDetail strips hidden entities from a Detail's Links, Removed, Sources, Freshness evidence, Points, Organizing
// batches, Profiles, Summary, and raw Meta JSON fields so RPC, HTTP, and outward-rendered entity views do not leak
// hidden linked or excluded entities.
func FilterDetail(d *Detail, hidden func(kind, id string) bool) {
	if d == nil || hidden == nil {
		return
	}
	d.Links = FilterEntries(d.Links, hidden)
	d.Removed = FilterEntries(d.Removed, hidden)
	d.Sources = filterDetailSources(d.Sources, hidden)
	d.Freshness = filterFreshness(d.Freshness, hidden)
	d.Points = filterDetailPoints(d.Points, hidden)
	d.Organizing = filterDetailOrganizing(d.Organizing, hidden)
	d.Profiles = filterDetailProfiles(d.Profiles, hidden)
	d.Summary = filterDetailSummary(d.Kind, d.Summary, d.Meta, hidden)
	d.Meta = filterDetailMeta(d.Kind, d.Meta, hidden)
}

func filterDetailPoints(points []TopicPoint, hidden func(kind, id string) bool) []TopicPoint {
	if len(points) == 0 {
		return points
	}
	out := make([]TopicPoint, len(points))
	for i, pt := range points {
		if len(pt.Sources) > 0 {
			kept := make([]TopicSource, 0, len(pt.Sources))
			for _, src := range pt.Sources {
				if hidden(src.Kind, src.ID) {
					continue
				}
				kept = append(kept, src)
			}
			if len(kept) == 0 {
				pt.Sources = nil
			} else {
				pt.Sources = kept
			}
		}
		out[i] = pt
	}
	return out
}

func filterDetailOrganizing(batches []kbwire.TopicBatch, hidden func(kind, id string) bool) []kbwire.TopicBatch {
	if len(batches) == 0 {
		return batches
	}
	out := make([]kbwire.TopicBatch, 0, len(batches))
	for _, b := range batches {
		leaks := false
		for _, ed := range b.Edits {
			if (ed.Topic != "" && hidden(KindTopic, ed.Topic)) ||
				(ed.MergeInto != "" && hidden(KindTopic, ed.MergeInto)) ||
				(ed.Parent != nil && *ed.Parent != "" && hidden(KindTopic, *ed.Parent)) {
				leaks = true
				break
			}
		}
		if !leaks {
			out = append(out, b)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func parseProfileSourceRef(src string) (kind, id string, ok bool) {
	if kind, id, ok := parseEntityRel(src); ok {
		return kind, id, true
	}
	if id, ok := searchDocIDFromRel(src); ok {
		return KindDoc, id, true
	}
	p := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(src)), "/")
	k, rest, found := strings.Cut(p, "/")
	if !found || rest == "" || strings.Contains(rest, "/") {
		return "", "", false
	}
	switch k {
	case KindDoc, KindMeeting, KindEvent:
		return k, rest, true
	default:
		return "", "", false
	}
}

func filterProfileSources(sources []string, hidden func(kind, id string) bool) []string {
	if len(sources) == 0 {
		return sources
	}
	kept := make([]string, 0, len(sources))
	for _, src := range sources {
		if k, id, ok := parseProfileSourceRef(src); ok && hidden(k, id) {
			continue
		}
		kept = append(kept, src)
	}
	if len(kept) == 0 {
		return nil
	}
	return kept
}

func filterProfileItems(items []ProfileItem, hidden func(kind, id string) bool) []ProfileItem {
	if len(items) == 0 {
		return items
	}
	out := make([]ProfileItem, len(items))
	for i, it := range items {
		it.Sources = filterProfileSources(it.Sources, hidden)
		out[i] = it
	}
	return out
}

func filterDetailProfiles(profiles map[string]kbwire.ProfileRecord, hidden func(kind, id string) bool) map[string]kbwire.ProfileRecord {
	if len(profiles) == 0 {
		return profiles
	}
	out := make(map[string]kbwire.ProfileRecord, len(profiles))
	for writer, rec := range profiles {
		rec.Profile.Facts = filterProfileItems(rec.Profile.Facts, hidden)
		rec.Profile.Views = filterProfileItems(rec.Profile.Views, hidden)
		rec.Profile.Inferences = filterProfileItems(rec.Profile.Inferences, hidden)
		if len(rec.Profile.Commitments) > 0 {
			commits := make([]ProfileCommitment, len(rec.Profile.Commitments))
			for i, c := range rec.Profile.Commitments {
				c.Sources = filterProfileSources(c.Sources, hidden)
				commits[i] = c
			}
			rec.Profile.Commitments = commits
		}
		out[writer] = rec
	}
	return out
}

const (
	profileFactPrefix       = "- [事实] "    // i18n-ignore: matches renderProfile output in summary.md
	profileCommitmentPrefix = "- [承诺·"     // i18n-ignore: matches renderProfile output in summary.md
	profileSourceOpen       = "（出处："       // i18n-ignore: matches renderProfile output in summary.md
	profileSourceSep        = "；"          // i18n-ignore: matches renderProfile output in summary.md
	summaryCloseParen       = "）"          // i18n-ignore: matches renderPersonSummary/renderProfile output
	summaryProjectMarker    = "（projects/" // i18n-ignore: matches renderPersonSummary output
	summaryChatMarker       = "（chats/"    // i18n-ignore: matches renderPersonSummary output
	summaryChatComma        = "，"          // i18n-ignore: matches renderPersonSummary output
)

func filterDetailSummary(kind, summary string, rawMeta json.RawMessage, hidden func(kind, id string) bool) string {
	if kind != KindPerson || summary == "" {
		return summary
	}
	return filterPersonSummary(summary, rawMeta, hidden)
}

func isPersonSummarySectionHeading(line, key string) bool {
	for _, lang := range i18n.Langs {
		if line == i18n.T(lang, key) {
			return true
		}
	}
	return false
}

func isPersonPrivateChatsHeading(line string) bool {
	const placeholder = "\x00"
	for _, lang := range i18n.Langs {
		tpl := i18n.T(lang, "hub-kb.person_private_chats", i18n.Args{"owner": placeholder})
		prefix, suffix, ok := strings.Cut(tpl, placeholder)
		if !ok {
			continue
		}
		if strings.HasPrefix(line, prefix) && strings.HasSuffix(line, suffix) && len(line) > len(prefix)+len(suffix) {
			return true
		}
	}
	return false
}

func isPersonProfileBullet(line string) bool {
	return strings.HasPrefix(line, profileFactPrefix) ||
		strings.HasPrefix(line, "- "+profileViewLabel+" ") ||
		strings.HasPrefix(line, "- "+profileInferenceLabel+" ") ||
		strings.HasPrefix(line, profileCommitmentPrefix)
}

func scrubPersonProfileSourceLine(line string, hidden func(kind, id string) bool) (string, bool) {
	if !isPersonProfileBullet(line) || !strings.HasSuffix(line, summaryCloseParen) {
		return line, false
	}
	idx := strings.LastIndex(line, profileSourceOpen)
	if idx < 0 {
		return line, false
	}
	rawSources := line[idx+len(profileSourceOpen) : len(line)-len(summaryCloseParen)]
	if rawSources == "" {
		return line, false
	}
	sources := strings.Split(rawSources, profileSourceSep)
	kept := filterProfileSources(sources, hidden)
	if len(kept) == len(sources) {
		return line, false
	}
	if len(kept) == 0 {
		return line[:idx], true
	}
	return line[:idx] + profileSourceOpen + strings.Join(kept, profileSourceSep) + summaryCloseParen, true
}

func parsePersonSummaryProjectSlug(line string) (string, bool) {
	if !strings.HasPrefix(line, "- ") || !strings.HasSuffix(line, summaryCloseParen) {
		return "", false
	}
	idx := strings.LastIndex(line, summaryProjectMarker)
	if idx < 0 {
		return "", false
	}
	slug := line[idx+len(summaryProjectMarker) : len(line)-len(summaryCloseParen)]
	if slug == "" || strings.ContainsAny(slug, "/\r\n") {
		return "", false
	}
	return slug, true
}

func parsePersonSummaryChatRef(line string) (id, chatKind string, ok bool) {
	if !strings.HasPrefix(line, "- ") {
		return "", "", false
	}
	searchFrom := 2
	for {
		relIdx := strings.Index(line[searchFrom:], summaryChatMarker)
		if relIdx < 0 {
			return "", "", false
		}
		start := searchFrom + relIdx + len(summaryChatMarker)
		closeRel := strings.Index(line[start:], summaryCloseParen)
		if closeRel < 0 {
			return "", "", false
		}
		inside := line[start : start+closeRel]
		afterClose := line[start+closeRel+len(summaryCloseParen):]
		if afterClose == "" || strings.HasPrefix(afterClose, " — ") {
			cid, ckind, hasComma := strings.Cut(inside, summaryChatComma)
			if hasComma && cid != "" && !strings.ContainsAny(cid, "/\r\n") {
				return cid, ckind, true
			}
		}
		searchFrom = start
	}
}

func personSummaryHasHiddenPrivateChat(lines []string, rawMeta json.RawMessage, hidden func(kind, id string) bool) bool {
	seenChatKinds := make(map[string]string)
	for _, line := range lines {
		if cid, chatKind, ok := parsePersonSummaryChatRef(line); ok {
			seenChatKinds[cid] = chatKind
			if hidden(KindChat, cid) && chatKind != "group" {
				return true
			}
		}
	}
	if len(rawMeta) > 0 {
		var meta struct {
			Chats []string `json:"chats"`
		}
		if json.Unmarshal(rawMeta, &meta) == nil {
			for _, cid := range meta.Chats {
				if cid == "" || !hidden(KindChat, cid) {
					continue
				}
				if kind, seen := seenChatKinds[cid]; !seen || kind != "group" {
					return true
				}
			}
		}
	}
	return false
}

func filterPersonSummary(summary string, rawMeta json.RawMessage, hidden func(kind, id string) bool) string {
	hasTrailingNL := strings.HasSuffix(summary, "\n")
	body := strings.TrimSuffix(summary, "\n")
	lines := strings.Split(body, "\n")
	hidePrivateChats := personSummaryHasHiddenPrivateChat(lines, rawMeta, hidden)

	out := make([]string, 0, len(lines))
	changed := false
	for i := 0; i < len(lines); {
		line := lines[i]
		if isPersonSummarySectionHeading(line, "hub-kb.person_projects") {
			kept := make([]string, 0)
			droppedAny := false
			j := i + 1
			for j < len(lines) && lines[j] != "" && !strings.HasPrefix(lines[j], "## ") {
				if slug, ok := parsePersonSummaryProjectSlug(lines[j]); ok && hidden(KindProject, slug) {
					droppedAny = true
					changed = true
				} else {
					kept = append(kept, lines[j])
				}
				j++
			}
			if droppedAny && len(kept) == 0 {
				if j < len(lines) && lines[j] == "" {
					j++
				}
			} else {
				out = append(out, line)
				out = append(out, kept...)
			}
			i = j
			continue
		}
		if isPersonSummarySectionHeading(line, "hub-kb.person_chats") {
			kept := make([]string, 0)
			droppedAny := false
			j := i + 1
			for j < len(lines) && lines[j] != "" && !strings.HasPrefix(lines[j], "## ") {
				if cid, _, ok := parsePersonSummaryChatRef(lines[j]); ok && hidden(KindChat, cid) {
					droppedAny = true
					changed = true
				} else {
					kept = append(kept, lines[j])
				}
				j++
			}
			if droppedAny && len(kept) == 0 {
				if j < len(lines) && lines[j] == "" {
					j++
				}
			} else {
				out = append(out, line)
				out = append(out, kept...)
			}
			i = j
			continue
		}
		if hidePrivateChats && isPersonPrivateChatsHeading(line) {
			changed = true
			break
		}
		if scrubbed, ok := scrubPersonProfileSourceLine(line, hidden); ok {
			out = append(out, scrubbed)
			changed = true
			i++
			continue
		}
		if slug, ok := parsePersonSummaryProjectSlug(line); ok && hidden(KindProject, slug) {
			changed = true
			i++
			continue
		}
		if cid, _, ok := parsePersonSummaryChatRef(line); ok && hidden(KindChat, cid) {
			changed = true
			i++
			continue
		}
		out = append(out, line)
		i++
	}
	if !changed {
		return summary
	}
	if len(out) == 0 {
		return ""
	}
	res := strings.Join(out, "\n")
	if hasTrailingNL {
		res += "\n"
	}
	return res
}

func filterEvidenceRefs(refs []kbwire.ProjectEvidenceRef, hidden func(kind, id string) bool) []kbwire.ProjectEvidenceRef {
	if len(refs) == 0 {
		return refs
	}
	out := make([]kbwire.ProjectEvidenceRef, 0, len(refs))
	for _, r := range refs {
		if k, id, ok := strings.Cut(r.Ref, "/"); ok && hidden(k, id) {
			continue
		}
		if k, id, ok := strings.Cut(r.SourceID, "/"); ok && hidden(k, id) {
			continue
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func filterFreshness(f *kbwire.ProjectFreshness, hidden func(kind, id string) bool) *kbwire.ProjectFreshness {
	if f == nil || hidden == nil {
		return f
	}
	cp := *f
	cp.Evidence = filterEvidenceRefs(f.Evidence, hidden)
	if len(f.Fields) > 0 {
		cp.Fields = make(map[string]kbwire.ProjectFieldFreshness, len(f.Fields))
		for k, v := range f.Fields {
			if v.Cutoff != nil {
				c := *v.Cutoff
				c.Sources = filterEvidenceRefs(v.Cutoff.Sources, hidden)
				v.Cutoff = &c
			}
			cp.Fields[k] = v
		}
	}
	return &cp
}

func filterDetailSources(sources []kbwire.ProjectSource, hidden func(kind, id string) bool) []kbwire.ProjectSource {
	if len(sources) == 0 {
		return sources
	}
	out := make([]kbwire.ProjectSource, 0, len(sources))
	for _, src := range sources {
		if len(src.Refs) > 0 {
			kept := make([]string, 0, len(src.Refs))
			for _, ref := range src.Refs {
				if k, id, ok := strings.Cut(ref, "/"); ok && hidden(k, id) {
					continue
				}
				kept = append(kept, ref)
			}
			if len(kept) == 0 {
				continue
			}
			src.Refs = kept
			out = append(out, src)
			continue
		}
		if k, id, ok := strings.Cut(src.ID, "/"); ok && hidden(k, id) {
			continue
		}
		out = append(out, src)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func filterDetailMeta(entityKind string, raw json.RawMessage, hidden func(kind, id string) bool) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil || len(obj) == 0 {
		return raw
	}
	changed := false
	for _, field := range []struct{ key, kind string }{
		{"projects", KindProject},
		{"chats", KindChat},
		{"people", KindPerson},
	} {
		if filterMetaStringList(obj, field.key, func(id string) bool { return hidden(field.kind, id) }) {
			changed = true
		}
	}
	if filterMetaRefList(obj, "items", hidden) {
		changed = true
	}
	if where, ok := obj["where"].(string); ok && where != "" && hidden(KindChat, where) {
		delete(obj, "where")
		changed = true
	}
	parentKind := KindProject
	if entityKind == KindTopic {
		parentKind = KindTopic
	}
	if parent, ok := obj["parent"].(string); ok && parent != "" && hidden(parentKind, parent) {
		delete(obj, "parent")
		changed = true
	}
	if mergedInto, ok := obj["merged_into"].(string); ok && mergedInto != "" && hidden(parentKind, mergedInto) {
		delete(obj, "merged_into")
		changed = true
	}
	for _, key := range []string{"meeting", "imported_meeting"} {
		if ref, ok := obj[key].(map[string]any); ok {
			refKind, _ := ref["kind"].(string)
			refID, _ := ref["id"].(string)
			if refKind != "" && refID != "" && hidden(refKind, refID) {
				delete(obj, key)
				changed = true
			}
		}
	}
	if filterMetaExcluded(obj, hidden) {
		changed = true
	}
	if filterMetaProvenance(obj, hidden) {
		changed = true
	}
	if filterMetaMerge(obj, hidden) {
		changed = true
	}
	if !changed {
		return raw
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return b
}

func filterMetaExcluded(obj map[string]any, hidden func(kind, id string) bool) bool {
	excl, ok := obj["excluded"].(map[string]any)
	if !ok {
		return false
	}
	exclChanged := false
	for _, field := range []struct{ key, kind string }{
		{"projects", KindProject},
		{"chats", KindChat},
		{"people", KindPerson},
	} {
		if filterMetaStringList(excl, field.key, func(id string) bool { return hidden(field.kind, id) }) {
			exclChanged = true
		}
	}
	if filterMetaRefList(excl, "items", hidden) {
		exclChanged = true
	}
	if exclChanged && len(excl) == 0 {
		delete(obj, "excluded")
	}
	return exclChanged
}

func filterMetaProvenance(obj map[string]any, hidden func(kind, id string) bool) bool {
	prov, ok := obj["provenance"].(map[string]any)
	if !ok {
		return false
	}
	changed := false
	for _, rawEntry := range prov {
		entry, ok := rawEntry.(map[string]any)
		if !ok {
			continue
		}
		evList, ok := entry["evidence"].([]any)
		if !ok {
			continue
		}
		kept := make([]any, 0, len(evList))
		evChanged := false
		for _, rawEv := range evList {
			ev, ok := rawEv.(map[string]any)
			if ok {
				if chat, _ := ev["chat"].(string); chat != "" && hidden(KindChat, chat) {
					evChanged = true
					continue
				}
			}
			kept = append(kept, rawEv)
		}
		if !evChanged {
			continue
		}
		if len(kept) == 0 {
			delete(entry, "evidence")
		} else {
			entry["evidence"] = kept
		}
		changed = true
	}
	return changed
}

func filterMetaMerge(obj map[string]any, hidden func(kind, id string) bool) bool {
	merge, ok := obj["merge"].(map[string]any)
	if !ok {
		return false
	}
	changed := false
	for _, field := range []struct{ key, kind string }{
		{"people", KindPerson},
		{"chats", KindChat},
	} {
		if filterMetaStringList(merge, field.key, func(id string) bool { return hidden(field.kind, id) }) {
			changed = true
		}
	}
	if filterMetaRefList(merge, "items", hidden) {
		changed = true
	}
	if filterMetaRefList(merge, "moved", hidden) {
		changed = true
	}
	if filterMetaExcluded(merge, hidden) {
		changed = true
	}
	if children, ok := merge["children"].([]any); ok {
		kept := make([]any, 0, len(children))
		childChanged := false
		for _, rawChild := range children {
			child, ok := rawChild.(map[string]any)
			if !ok {
				kept = append(kept, rawChild)
				continue
			}
			if slug, _ := child["slug"].(string); slug != "" && hidden(KindProject, slug) {
				childChanged = true
				continue
			}
			for _, refKey := range []string{"from", "to"} {
				if ref, _ := child[refKey].(string); ref != "" && hidden(KindProject, ref) {
					delete(child, refKey)
					childChanged = true
				}
			}
			kept = append(kept, child)
		}
		if childChanged {
			if len(kept) == 0 {
				delete(merge, "children")
			} else {
				merge["children"] = kept
			}
			changed = true
		}
	}
	return changed
}

func filterMetaStringList(m map[string]any, key string, hide func(id string) bool) bool {
	vals, ok := m[key].([]any)
	if !ok {
		return false
	}
	kept := make([]any, 0, len(vals))
	changed := false
	for _, v := range vals {
		if s, ok := v.(string); ok && hide(s) {
			changed = true
			continue
		}
		kept = append(kept, v)
	}
	if !changed {
		return false
	}
	if len(kept) == 0 {
		delete(m, key)
	} else {
		m[key] = kept
	}
	return true
}

func filterMetaRefList(m map[string]any, key string, hidden func(kind, id string) bool) bool {
	return filterMetaStringList(m, key, func(ref string) bool {
		k, id, ok := strings.Cut(ref, "/")
		return ok && hidden(k, id)
	})
}
