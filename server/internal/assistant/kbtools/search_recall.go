package kbtools

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/kbwire"
)

const semanticSearchTimeout = memoryapp.SearchTimeout
const semanticSearchMaxBytes = memoryapp.SearchBytes

type memoryPersonalKey struct{}

func WithMemoryPersonal(ctx context.Context, allowed bool) context.Context {
	return context.WithValue(ctx, memoryPersonalKey{}, allowed)
}

func memoryPersonal(ctx context.Context) bool {
	allowed, ok := ctx.Value(memoryPersonalKey{}).(bool)
	return !ok || allowed
}

type memorySearchReader interface {
	PrimaryMemoryConfigured() bool
	PrimaryMemorySceneReads(ctx context.Context, bounds extmgr.MemoryReadBounds, scene wire.MemoryEntriesParams, includeAssistantOnly bool) []extmgr.MemorySourceRead
}

type guestMemoryKey struct{}
type memoryProjectKey struct{}

// WithMemoryProject binds an authenticated direction to its knowledge project.
func WithMemoryProject(ctx context.Context, project string) context.Context {
	if project == "" {
		return ctx
	}
	return context.WithValue(ctx, memoryProjectKey{}, project)
}

// WithGuestMemory binds the scope to a host-authenticated guest session,
// never to a model argument. No raw session ID leaves the host.
func WithGuestMemory(ctx context.Context, session string) context.Context {
	if session == "" {
		return ctx
	}
	return context.WithValue(ctx, guestMemoryKey{}, fmt.Sprintf("guest-%.16x", sha256.Sum256([]byte(session))))
}

func guestPartition(ctx context.Context) string {
	caller := kbrel.CallerFromContext(ctx)
	id, _ := ctx.Value(guestMemoryKey{}).(string)
	if caller == nil || !caller.Known || !caller.Guest || id == "" || strings.HasPrefix(caller.Space, "guest-") {
		return ""
	}
	if caller.Space != "" && caller.Space != "main" {
		return caller.Space
	}
	return id
}

func (c *Component) searchRecall(ctx context.Context, e *kb.Engine, query, kind string, messages bool, limit int) []assistantwire.KBSemanticMatch {
	caller := kbrel.CallerFromContext(ctx)
	guest := guestPartition(ctx)
	if guest == "" && (c.host.OutwardReader(ctx) || !memoryPersonal(ctx) || caller != nil && (!caller.Known || caller.Guest || strings.HasPrefix(caller.Space, "guest-"))) {
		return nil
	}
	reader, ok := c.memorySource.(memorySearchReader)
	if !ok || !reader.PrimaryMemoryConfigured() || limit <= 0 {
		return nil
	}
	query = memoryapp.TurnEntityQuery(query)
	query = strings.TrimSpace(query)
	if !memoryQueryAllowed(query) {
		return nil
	}
	space := ""
	if guest != "" {
		space = guest
	} else if caller != nil {
		space = caller.Space
	}
	// The private read requires an explicit personal-memory grant and a known caller.
	personal, _ := ctx.Value(memoryPersonalKey{}).(bool)
	includeAssistantOnly := guest == "" && personal && caller != nil && (space == "" || space == "main")
	readCtx, cancel := context.WithTimeout(ctx, semanticSearchTimeout)
	defer cancel()
	params := wire.MemoryEntriesParams{Query: query, Space: space}
	if project, _ := ctx.Value(memoryProjectKey{}).(string); guest == "" && project != "" {
		params.Projects = []string{project}
	}
	if readCtx.Err() != nil {
		return nil
	}
	reads := reader.PrimaryMemorySceneReads(readCtx, extmgr.DefaultMemoryReadBounds(), params, includeAssistantOnly)
	merged, ok := mergePrimaryRecall(readCtx, reads, false)
	if !ok {
		return nil
	}
	if space == "main" {
		space = ""
	}
	remaining := semanticSearchMaxBytes - 1 // brackets, with one separator charged per match below
	seen := make(map[string]bool)
	perSource := make(map[string]int)
	inferred := make(map[string]bool)
	var chatSources map[kbwire.SourceID]string
	var out []assistantwire.KBSemanticMatch
	for _, entry := range merged.RankedRecall(query) {
		picked := entry.Assistant("")
		ref := entry.SourceRef()
		if !entry.Searchable() || privateFactText(picked.Text) || picked.OriginSpace != space && !(space == "" && picked.OriginSpace == "main") || !searchSourceMatches(ref, kind, space, messages) {
			continue
		}
		if !entry.AllSources(func(src string) bool {
			if guest != "" {
				if scope, scoped := ScopeOf(ctx); scoped && scope.SkipPath(e)(src) {
					return false
				}
				if !kb.SearchPathMatches(src, kind, messages) {
					return false
				}
			}
			return searchSourceMatches(src, kind, space, messages) && visibleRecallEntry(readCtx, e, src, picked.Text, &chatSources)
		}) {
			continue
		}
		match := assistantwire.KBSemanticMatch{Engine: picked.MemoryExtension, ID: picked.ID, Text: picked.Text}
		key := normalizeSearchText(match.Text)
		if seen[key] || entry.Inferred() && inferred[ref] || !entry.Inferred() && perSource[ref] >= 2 {
			continue
		}
		size, clipped := fitSemanticMatch(&match, remaining-1)
		if size == 0 {
			break
		}
		remaining -= size + 1
		if entry.Inferred() {
			inferred[ref] = true
		} else {
			perSource[ref]++
		}
		seen[key] = true
		out = append(out, match)
		if clipped || len(out) >= limit {
			break
		}
	}
	return out
}

// Measure the wire representation, including JSON escapes. A partial
// result closes the page so a shorter, lower-ranked fact cannot jump ahead.
func fitSemanticMatch(match *assistantwire.KBSemanticMatch, budget int) (int, bool) {
	encoded, err := json.Marshal(match)
	if err != nil {
		return 0, true
	}
	if len(encoded) <= budget {
		return len(encoded), false
	}
	text := []rune(match.Text)
	lo, hi := 0, len(text)
	size := 0
	for lo < hi {
		mid := (lo + hi + 1) / 2
		match.Text = string(text[:mid]) + "…"
		b, err := json.Marshal(match)
		if err != nil || len(b) > budget {
			hi = mid - 1
		} else {
			lo = mid
			size = len(b)
		}
	}
	match.Text = string(text[:lo]) + "…"
	return size, true
}

func searchSourceMatches(ref, kind, space string, messages bool) bool {
	if sourceKind, _, ok := kb.SummarySourceEntity(ref); ok {
		return space == "" && (kind == "" || kind == sourceKind)
	}
	if note, ok := strings.CutPrefix(ref, "external:"); ok {
		return kind == "" && space == "" && messages && safeOpaqueSegment(note)
	}
	if isHexDigest(ref) {
		return space == "" && messages && (kind == "" || kind == kb.KindChat)
	}
	if kb.SearchPathMatches(ref, kind, messages) {
		return true
	}
	sourceKind, _, ok := retainedSourceEntity(ref)
	return ok && (kind == "" || sourceKind == kind) && (messages || sourceKind != kb.KindChat)
}

func searchChatSources(ctx context.Context, e *kb.Engine) map[kbwire.SourceID]string {
	bySource := make(map[kbwire.SourceID]string)
	if e == nil || e.Store == nil {
		return bySource
	}
	chats, err := e.Store.ChatsContext(ctx)
	if err != nil {
		return bySource
	}
	for _, chat := range chats {
		if chat.Source != "" && chat.SourceID != "" {
			bySource[kb.ChatRetainSourceID(chat)] = chat.ID
		}
	}
	return bySource
}

func searchChatSourceNotSensitive(e *kb.Engine, id, ref string) bool {
	if e == nil || e.Store == nil || e.ArchiveHidden(kb.KindChat, id) || id == "" || kb.SafeID(id) != id {
		return false
	}
	chat, found, err := e.Store.ChatStrict(id)
	return err == nil && found && (ref == "" || string(kb.ChatRetainSourceID(chat)) == ref) && len(chat.SensitiveCategories) == 0 && !kb.AutomatedFeed(chat)
}

// retainedSourceEntity resolves the coordinate of a retained document or backfill chunk to its local entity.
func retainedSourceEntity(ref string) (kind, id string, ok bool) {
	if id, ok := strings.CutPrefix(ref, "remember-"); ok {
		return kb.KindDoc, id, safeOpaqueSegment(id)
	}
	if id, ok := strings.CutPrefix(ref, "person:"); ok {
		return kb.KindPerson, id, safeOpaqueSegment(id)
	}
	if entity, ok := strings.CutPrefix(ref, "entity:"); ok {
		kind, id, found := strings.Cut(entity, ":")
		return kind, id, found && assistantwire.KBEntityKind(kind).Valid() && safeOpaqueSegment(id) && !strings.Contains(id, ":")
	}
	if rest, shared := strings.CutPrefix(ref, "shared:"); shared {
		digest, id, ok := strings.Cut(rest, ":")
		if !ok {
			id = digest
		}
		return kb.KindDoc, id, safeOpaqueSegment(id) && !strings.Contains(id, ":") && (!ok || len(digest) == 24)
	}
	return "", "", false
}

func safeOpaqueSegment(value string) bool {
	trimmed := strings.TrimSpace(value)
	return trimmed != "" && trimmed == value && !strings.ContainsAny(trimmed, `/\`) && !strings.Contains(trimmed, "..")
}

func isHexDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return false
		}
	}
	return true
}

func normalizeSearchText(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(text), " "))
}

func searchSourceNotSensitive(e *kb.Engine, ref string) bool {
	if e == nil {
		return false
	}
	if kind, id, ok := kb.SummarySourceEntity(ref); ok {
		return searchEntityVisible(e, kind, id)
	}
	if kind, id, ok := retainedSourceEntity(ref); ok {
		if kind == kb.KindDoc && !strings.HasPrefix(ref, "entity:") {
			doc, found, err := e.Store.ItemStrict(kind, id)
			return err == nil && found && !e.ArchiveHidden(kind, id) && doc.ID == id && kb.MatchesRememberSource(doc, ref) && len(doc.SensitiveCategories) == 0 && !kb.DocSensitive(kb.SensitivityOfItem(doc))
		}
		return searchEntityVisible(e, kind, id)
	}
	sensitive, category, exists := e.EntitySensitivityFromRel(ref)
	if kb.SearchPathMatches(ref, "", true) && !exists {
		return false
	}
	return !kb.DocSensitive(sensitive, category)
}

// searchEntityVisible hides what the owner deleted or marked sensitive after the engine stored it.
func searchEntityVisible(e *kb.Engine, kind, id string) bool {
	if kind == kb.KindProject && !workerProject(e, id) {
		return false
	}
	sensitive, category, exists := e.EntitySensitivity(kind, id)
	return exists && !kb.DocSensitive(sensitive, category)
}

// visibleRecallEntry applies the same chat noise and source checks to search and automatic facts.
func visibleRecallEntry(ctx context.Context, e *kb.Engine, ref, text string, chats *map[kbwire.SourceID]string) bool {
	// Incremental messages use a digest. Older archive imports can name
	// the same chat by entity or by path. Keep curated summaries separate.
	if isHexDigest(ref) {
		if *chats == nil {
			*chats = searchChatSources(ctx, e)
		}
		return searchChatSourceNotSensitive(e, (*chats)[kbwire.SourceID(ref)], ref) && !kb.AutomatedStatus(text)
	}
	if !searchSourceNotSensitive(e, ref) {
		return false
	}
	kind, id, _ := retainedSourceEntity(ref)
	if rel, ok := strings.CutPrefix(ref, kb.KindChat+"/"); ok {
		chat, file, _ := strings.Cut(rel, "/")
		if strings.HasPrefix(file, "messages/") {
			kind, id = kb.KindChat, chat
		}
	}
	return kind != kb.KindChat || searchChatSourceNotSensitive(e, id, "") && !kb.AutomatedStatus(text)
}
