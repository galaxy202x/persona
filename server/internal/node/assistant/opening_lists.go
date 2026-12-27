package assistant

import (
	"os"
	"path/filepath"
	"sync"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/prompts"
)

// ToolList returns the frozen always-loaded tool list document, "" while none was captured at this revision.
func (r *OpeningRecord) ToolList() string {
	if r == nil {
		return ""
	}
	return r.toolList
}

// SkillList returns the frozen skill section, "" when the runtime lists skills itself.
func (r *OpeningRecord) SkillList() string {
	if r == nil {
		return ""
	}
	return r.skillList
}

// ListDigest is the catalog digest the conversation's list stands for: the one its tool list was captured at, which a
// process started later does not share, or launched, its process's own, while the record holds no list.
func (r *OpeningRecord) ListDigest(launched string) string {
	if r.ToolList() == "" {
		return launched
	}
	return r.toolDigest
}

// WithToolList returns r holding list, captured at the catalog digest, or r as it is when it already holds one: the
// first non-empty list wins.
func (r *OpeningRecord) WithToolList(list, digest string) *OpeningRecord {
	if r == nil || r.toolList != "" || list == "" {
		return r
	}
	next := r.Clone()
	next.toolList, next.toolDigest = list, digest
	return next
}

// KeepTools returns r, the refresh of stored, for a process that goes on with stored's tool list. Unless the catalog was
// checked, that list may be outdated: nil then leaves the refresh to the next idle send.
func (r *OpeningRecord) KeepTools(stored *OpeningRecord, checked bool) *OpeningRecord {
	if !checked {
		return nil
	}
	return r.WithToolList(stored.ToolList(), stored.ListDigest(""))
}

// WithSkillList is WithToolList for the skill section.
func (r *OpeningRecord) WithSkillList(list string) *OpeningRecord {
	if r == nil || r.skillList != "" || list == "" {
		return r
	}
	next := r.Clone()
	next.skillList = list
	return next
}

// LacksTools reports whether r is frozen and still waits for its conversation's first tool list.
func (r *OpeningRecord) LacksTools() bool { return r.Frozen() && r.toolList == "" }

// RecordTools returns r holding list when r lacks one and is still the revision the list was offered against.
func (r *OpeningRecord) RecordTools(offered *OpeningRecord, list, digest string) (next *OpeningRecord, changed bool) {
	if !r.LacksTools() || r.Revision() != offered.Revision() {
		return r, false
	}
	return r.WithToolList(list, digest), true
}

// Refreshes reports whether next replaces stored after a compaction (a later revision of an existing record).
func (r *OpeningRecord) Refreshes(stored *OpeningRecord) bool {
	return stored != nil && r.Revision() > stored.Revision()
}

// ListedTools keeps, per conversation, the tool list its live process or runtime connection runs with, from its first
// tools/list until the record it belongs to is persisted. Its owner (the process, the runtime connection) ends it.
type ListedTools struct {
	mu    sync.Mutex
	lists map[string]listedTools
}

type listedTools struct {
	list   string
	pinned bool
}

// Offer answers a tools/list with the document to advertise. stored is the conversation's persisted record and starting
// the one its process was started on, when that is newer or not persisted yet. A conversation with a record gets the
// list captured first, whatever offered holds now; pinned is false without one (a conversation from before the record,
// a warm spare) and while awaiting its first message, since nothing reached the model yet; such a list keeps following
// the catalog. An empty offered only asks what
// is pinned already.
func (l *ListedTools) Offer(id string, stored, starting *OpeningRecord, awaiting bool, offered string) (list string, pinned bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if kept := l.lists[id]; kept.pinned {
		return kept.list, true
	}
	if awaiting {
		stored, starting = nil, nil
	}
	record := stored
	if starting.Revision() > stored.Revision() {
		record = starting
	}
	list, pinned = offered, record != nil
	if record.Frozen() && record.toolList != "" {
		list = record.toolList
	}
	if list == "" {
		return "", false
	}
	if l.lists == nil {
		l.lists = map[string]listedTools{}
	}
	l.lists[id] = listedTools{list: list, pinned: pinned}
	return list, pinned
}

// List is the list conversation id was last given, "" when it asked for none.
func (l *ListedTools) List(id string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lists[id].list
}

// Drop forgets conversation id's list: its process lists the tools again. restore puts it back when the process was
// refused that and keeps running with it.
func (l *ListedTools) Drop(id string) (restore func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	kept, listed := l.lists[id]
	delete(l.lists, id)
	return func() {
		if listed {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.lists[id] = kept
		}
	}
}

// runtimeOpening is what a runtime with caps.opening_record is told of a conversation's opening record beside
// supervision_instructions: a new revision makes it load the session again, so its MCP servers list the current tools,
// and HideSkills are the skill directories the record already lists, which it keeps out of its own listing.
type runtimeOpening struct {
	Revision   int64    `json:"revision"`
	HideSkills []string `json:"hide_skills,omitempty"`
}

// ApplyRuntimeOpening tells a runtime that takes it (told) of record r in turn, for a conversation in cwd. Without a
// record it is told nothing.
func ApplyRuntimeOpening(told bool, turn map[string]any, r *OpeningRecord, cwd string) {
	if !told || r == nil {
		return
	}
	opening := runtimeOpening{Revision: r.Revision()}
	if r.SkillList() != "" {
		opening.HideSkills = sharedSkillDirs(cwd)
	}
	turn["opening"] = opening
}

// WithRuntimeSkills returns r holding the skills cwd offers now. Without them (none there, or an unreadable directory,
// which logf hears of) the runtime keeps listing them itself.
func WithRuntimeSkills(r *OpeningRecord, cwd string, logf func(string, ...any)) *OpeningRecord {
	list, err := RenderRuntimeSkillList(cwd)
	if err != nil {
		logf("assistant: skill list: %v", err)
	}
	return r.WithSkillList(list)
}

func runtimeSkillRoot(cwd string) string { return filepath.Join(cwd, ".agents", "skills") }

// sharedSkillDirs names every entry of the shared skill directory, by the path given and by its real one: the runtime
// matches either.
func sharedSkillDirs(cwd string) []string {
	root := runtimeSkillRoot(cwd)
	roots := []string{root}
	if real, err := filepath.EvalSymlinks(root); err == nil && real != root {
		roots = append(roots, real)
	}
	entries, _ := os.ReadDir(root)
	dirs := make([]string, 0, len(entries)*len(roots))
	for _, entry := range entries {
		for _, root := range roots {
			dirs = append(dirs, filepath.Join(root, entry.Name()))
		}
	}
	return dirs
}

// RenderRuntimeSkillList renders the skills now in cwd's shared directory, for the record of a runtime that would
// otherwise list them again from disk on every turn. Paths stay the live ones: the instructions behind them are read on
// use. "" (no skills) leaves the runtime's own listing on.
func RenderRuntimeSkillList(cwd string) (string, error) {
	entries, err := assistantskills.ModelCatalog(runtimeSkillRoot(cwd), cwd)
	if err != nil {
		return "", err
	}
	skills := make([]prompts.OpeningSkill, 0, len(entries))
	for _, e := range entries {
		skills = append(skills, prompts.OpeningSkill{Name: e.Name, Description: e.Description, Path: filepath.Join(e.Directory, "SKILL.md")})
	}
	return prompts.RenderOpeningSkills(skills), nil
}
