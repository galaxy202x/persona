package memoryapp

import (
	"context"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ActiveRecallProjects resolves the effective project list for an active
// decisions_query(query=...) call while enforcing Scene.Narrow isolation for
// named spaces bound to fixed projects. Outside a named space, session-bound
// projects are merged with explicitProject. Results are capped at
// memrecall.ActiveRecallProjectsMost (16).
func (s Scene) ActiveRecallProjects(domain, explicitProject string) ([]string, bool) {
	if s.InSpace() {
		narrowed := s
		if !narrowed.Narrow(domain, nil, explicitProject) {
			return nil, false
		}
		return memrecall.MergeRecallProjects(narrowed.Projects(), ""), true
	}
	return memrecall.MergeRecallProjects(s.Projects(), explicitProject), true
}

// RecallByQuery executes active decisions_query(query=...) memory.recall after
// enforcing Scene.Narrow project/domain isolation and converts accepted items
// into proto.AssistantEntry records attributed to the authenticated provider ID.
func RecallByQuery(
	ctx context.Context,
	enabled bool,
	caller memrecall.RecallCaller,
	ledger *memrecall.TurnRecallLedger,
	scene Scene,
	session, project string,
	q memrecall.Query,
	ownership memrecall.SpaceOwnership,
	isUnsupported func(error) bool,
	norm func(string) string,
) ([]proto.AssistantEntry, string) {
	ownership, query := ApplyTurnProvenance(ownership, q.Query())
	q = q.WithQuery(query)
	projects, ok := scene.ActiveRecallProjects(q.Domain(), project)
	if !ok {
		return nil, ""
	}
	in := memrecall.NewActiveRecallInput(enabled, wire.MemoryBriefSessionID(session), q.Query(), ownership).
		WithProjects(projects).
		WithDomain(q.Domain())
	out := memrecall.ExecuteActiveRecall(ctx, caller, ledger, in, isUnsupported, norm)
	return ActiveRecallEntries(out.Items(), out.Extension()), out.Omitted()
}

// ActiveRecallEntries converts accepted active memory.recall items into
// proto.AssistantEntry records carrying the extension ID prefix and the
// authenticated extension ID returned by memory.recall so decisions_query
// rendering and JournalMemory stay consistent with legacy extension recalls.
func ActiveRecallEntries(items []memrecall.ActiveRecallItem, extensionID string) []proto.AssistantEntry {
	if len(items) == 0 {
		return nil
	}
	ext := strings.TrimSpace(extensionID)
	out := make([]proto.AssistantEntry, 0, len(items))
	for _, it := range items {
		id := it.ID()
		if id != "" && !strings.HasPrefix(id, ExtensionEntryIDPrefix) {
			id = ExtensionEntryIDPrefix + id
		}
		out = append(out, proto.AssistantEntry{
			ID:              proto.AssistantEntryID(id),
			Text:            it.Text(),
			MemoryExtension: ext,
		})
	}
	return out
}

// EntrySessions collects distinct non-empty source session IDs across entries,
// plus the subset whose entries carry no explicit categories yet.
func EntrySessions(entries []proto.AssistantEntry) (sessions, untagged []string) {
	seen, seenUntagged := map[string]bool{}, map[string]bool{}
	for _, e := range entries {
		sid := e.Source.Session
		if sid == "" {
			continue
		}
		if !seen[sid] {
			seen[sid] = true
			sessions = append(sessions, sid)
		}
		if len(e.Category) == 0 && !seenUntagged[sid] {
			seenUntagged[sid] = true
			untagged = append(untagged, sid)
		}
	}
	return sessions, untagged
}

// RenderInboxContext renders selected memory-extension entries into the single
// prompts.ExtensionContext block consumed by the Inbox helper.
func RenderInboxContext(entries []proto.AssistantEntry, names []string) []prompts.ExtensionContext {
	if len(entries) == 0 {
		return nil
	}
	lines := make([]string, 0, len(entries))
	for _, e := range entries {
		lines = append(lines, "- "+textfmt.OneLine(prompts.ContextBody(e.Text)))
	}
	return []prompts.ExtensionContext{{
		Name: textfmt.OneLine(strings.Join(names, ", ")),
		Text: strings.Join(lines, "\n"),
	}}
}
