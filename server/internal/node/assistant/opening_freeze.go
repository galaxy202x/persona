package assistant

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// OpeningRecordVersion is the schema version for persisted per-conversation opening records.
const OpeningRecordVersion = 1

// SharedAssistantStub is the short constant text written to shared CLAUDE.md and AGENTS.md in
// Persona-managed assistant and space directories. It never varies with devices, connectors,
// phone tools, extensions, or hub prompt revisions, so preparing a directory for one
// conversation cannot invalidate another conversation's KV cache.
const SharedAssistantStub = "# Persona Assistant\n\nFollow the session instructions delivered by Persona for this conversation.\n"

// PreparedClaudeInstructionsFile and PreparedAgentsInstructionsFile store a directory's latest
// rendered instructions for newly created conversations and post-compaction refreshes. They are
// dot-prefixed so Claude Code, Codex, and Antigravity do not auto-load them from disk.
const (
	PreparedClaudeInstructionsFile = ".persona-assistant-prepared-claude.md"
	PreparedAgentsInstructionsFile = ".persona-assistant-prepared-agents.md"
)

// OpeningRecord is the single versioned per-conversation record of the opening content Persona
// renders for an assistant conversation: fixed instructions, supervision policy (including
// direction notes), tone card, optional router system prompt, the always-loaded tool list and, for a
// runtime that rebuilds it from disk on every turn, the skill list (opening_lists.go).
//
// Invariants:
//   - Captured once at conversation creation (revision = 1, needsRefresh = false).
//   - Immutable across every later send, resume, eviction, process restart, node restart, and
//     hub/manager upgrade while needsRefresh is false.
//   - Only context compaction (MarkOpeningCompacted) sets needsRefresh = true.
//   - On the next start, resume, or send after compaction, ResolveOpening replaces the stored
//     content with the current version, increments revision, and clears needsRefresh.
//   - Legacy conversations created before this record have nil OpeningRecord and keep running on
//     current inputs until their first compaction sets revision = 0, needsRefresh = true, so the
//     next send adopts and freezes revision = 1.
//   - The tool list is the first non-empty one the conversation's own process listed at this revision; it is
//     filled in once and then kept like the rest.
//   - Guests and visitors never hold an OpeningRecord.
type OpeningRecord struct {
	version                 int
	revision                int64
	fixedInstructions       string
	supervisionInstructions string
	supervisionRole         assistantwire.SupervisionRole
	styleInstructions       string
	systemPrompt            string
	toolList                string // the exact JSON document of OpeningToolList; a string, since jsonb reorders object keys
	toolDigest              string // the catalog digest toolList was captured at, "" when unknown
	skillList               string // the rendered skill section; "" leaves the runtime's own listing on
	needsRefresh            bool
}

type openingRecordJSON struct {
	Version                 int                           `json:"version"`
	Revision                int64                         `json:"revision"`
	FixedInstructions       string                        `json:"fixed_instructions,omitempty"`
	SupervisionInstructions string                        `json:"supervision_instructions,omitempty"`
	SupervisionRole         assistantwire.SupervisionRole `json:"supervision_role,omitempty"`
	StyleInstructions       string                        `json:"style_instructions,omitempty"`
	SystemPrompt            string                        `json:"system_prompt,omitempty"`
	ToolList                string                        `json:"tool_list,omitempty"`
	ToolDigest              string                        `json:"tool_digest,omitempty"`
	SkillList               string                        `json:"skill_list,omitempty"`
	NeedsRefresh            bool                          `json:"needs_refresh,omitempty"`
}

// MarshalJSON encodes r in its persisted wire shape.
func (r OpeningRecord) MarshalJSON() ([]byte, error) {
	return json.Marshal(openingRecordJSON{
		Version:                 r.version,
		Revision:                r.revision,
		FixedInstructions:       r.fixedInstructions,
		SupervisionInstructions: r.supervisionInstructions,
		SupervisionRole:         r.supervisionRole,
		StyleInstructions:       r.styleInstructions,
		SystemPrompt:            r.systemPrompt,
		ToolList:                r.toolList,
		ToolDigest:              r.toolDigest,
		SkillList:               r.skillList,
		NeedsRefresh:            r.needsRefresh,
	})
}

// UnmarshalJSON decodes r from its persisted wire shape.
func (r *OpeningRecord) UnmarshalJSON(data []byte) error {
	var raw openingRecordJSON
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*r = OpeningRecord{
		version:                 raw.Version,
		revision:                raw.Revision,
		fixedInstructions:       raw.FixedInstructions,
		supervisionInstructions: raw.SupervisionInstructions,
		supervisionRole:         raw.SupervisionRole,
		styleInstructions:       raw.StyleInstructions,
		systemPrompt:            raw.SystemPrompt,
		toolList:                raw.ToolList,
		toolDigest:              raw.ToolDigest,
		skillList:               raw.SkillList,
		needsRefresh:            raw.NeedsRefresh,
	}
	return nil
}

// OpeningInputs are the rendered opening components for one conversation turn or creation.
type OpeningInputs struct {
	fixed        string
	supervision  string
	role         assistantwire.SupervisionRole
	style        string
	systemPrompt string
}

// NewOpeningInputs constructs an OpeningInputs value.
func NewOpeningInputs(fixed, supervision string, role assistantwire.SupervisionRole, style, systemPrompt string) OpeningInputs {
	return OpeningInputs{
		fixed:        fixed,
		supervision:  supervision,
		role:         role,
		style:        style,
		systemPrompt: systemPrompt,
	}
}

// Parts returns the opening input components in canonical order.
func (in OpeningInputs) Parts() (fixed, supervision string, role assistantwire.SupervisionRole, style, systemPrompt string) {
	return in.fixed, in.supervision, in.role, in.style, in.systemPrompt
}

// Clone returns a copy of r, or nil when r is nil.
func (r *OpeningRecord) Clone() *OpeningRecord {
	if r == nil {
		return nil
	}
	c := *r
	return &c
}

// Equal reports whether r and other hold identical values.
func (r *OpeningRecord) Equal(other *OpeningRecord) bool {
	if r == nil || other == nil {
		return r == other
	}
	return *r == *other
}

// Revision returns r's monotonic capture revision (0 when nil or awaiting initial post-compaction adoption).
func (r *OpeningRecord) Revision() int64 {
	if r == nil {
		return 0
	}
	return r.revision
}

// NeedsRefresh reports whether compaction has marked r for replacement on the next start/resume/send.
func (r *OpeningRecord) NeedsRefresh() bool {
	return r != nil && r.needsRefresh
}

// Inputs projects r into OpeningInputs.
func (r *OpeningRecord) Inputs() OpeningInputs {
	if r == nil {
		return OpeningInputs{}
	}
	return OpeningInputs{
		fixed:        r.fixedInstructions,
		supervision:  r.supervisionInstructions,
		role:         r.supervisionRole,
		style:        r.styleInstructions,
		systemPrompt: r.systemPrompt,
	}
}

// Frozen reports whether r currently holds an immutable frozen record (not awaiting a post-compaction refresh).
func (r *OpeningRecord) Frozen() bool {
	return r != nil && r.revision > 0 && !r.needsRefresh
}

// CaptureOpening creates the initial frozen record for a newly created non-isolated conversation.
func CaptureOpening(isolated bool, in OpeningInputs) (OpeningInputs, *OpeningRecord) {
	if isolated {
		return OpeningInputs{}, nil
	}
	rec := &OpeningRecord{
		version:                 OpeningRecordVersion,
		revision:                1,
		fixedInstructions:       in.fixed,
		supervisionInstructions: in.supervision,
		supervisionRole:         in.role,
		styleInstructions:       in.style,
		systemPrompt:            in.systemPrompt,
	}
	return in, rec
}

// ResolveOpening returns the effective opening inputs and the next record for an existing conversation.
//   - Isolated (guest/visitor) sessions never receive owner opening content or a record.
//   - Legacy sessions with stored == nil run on current inputs and adopt no record until compaction.
//   - Frozen sessions (revision > 0 && !needsRefresh) always return the stored record byte-for-byte,
//     ignoring any changes in current.
//   - Compacted sessions (needsRefresh || revision == 0) capture current, increment revision, and
//     clear needsRefresh.
func ResolveOpening(stored *OpeningRecord, isolated bool, current OpeningInputs) (effective OpeningInputs, next *OpeningRecord, frozen bool) {
	if isolated {
		return OpeningInputs{}, nil, false
	}
	if stored == nil {
		return current, nil, false
	}
	if stored.Frozen() {
		return stored.Inputs(), stored.Clone(), true
	}
	next = &OpeningRecord{
		version:                 OpeningRecordVersion,
		revision:                stored.revision + 1,
		fixedInstructions:       current.fixed,
		supervisionInstructions: current.supervision,
		supervisionRole:         current.role,
		styleInstructions:       current.style,
		systemPrompt:            current.systemPrompt,
	}
	return current, next, true
}

// MarkOpeningCompacted records that context compaction completed for a conversation.
// Existing frozen records retain their bytes until the next start/resume/send commits the refresh.
// Legacy records (stored == nil) initialize revision = 0, needsRefresh = true so the next send
// adopts and freezes revision = 1. Isolated (guest/visitor) sessions stay nil.
func MarkOpeningCompacted(stored *OpeningRecord, isolated bool) *OpeningRecord {
	if isolated {
		return nil
	}
	if stored == nil {
		return &OpeningRecord{
			version:      OpeningRecordVersion,
			revision:     0,
			needsRefresh: true,
		}
	}
	next := *stored
	if next.version == 0 {
		next.version = OpeningRecordVersion
	}
	next.needsRefresh = true
	return &next
}

// MergeOpening monotonically reconciles an older and newer OpeningRecord. Higher revision wins;
// at equal revision, needsRefresh = true wins so a concurrent non-compaction write cannot drop a
// pending post-compaction refresh, and a list captured by either side is kept (the older one's first).
// Mirrors db.MergeNodeSession and putNodeSessionSQL.
func MergeOpening(older, newer *OpeningRecord) *OpeningRecord {
	if newer == nil {
		return older.Clone()
	}
	if older == nil {
		return newer.Clone()
	}
	if newer.revision > older.revision {
		return newer.Clone()
	}
	if older.revision > newer.revision {
		return older.Clone()
	}
	merged := newer.Clone()
	if older.needsRefresh && !newer.needsRefresh {
		merged = older.Clone()
	}
	if older.toolList != "" {
		merged.toolList, merged.toolDigest = older.toolList, older.toolDigest
	} else {
		merged.toolList, merged.toolDigest = newer.toolList, newer.toolDigest
	}
	merged.skillList = cmp.Or(older.skillList, newer.skillList)
	return merged
}

// PersistOpening computes the next OpeningRecord to persist on session metadata updates.
// Isolated (guest/visitor) sessions always clear to nil; non-nil incoming merges monotonically.
func PersistOpening(stored, incoming *OpeningRecord, isolated bool) *OpeningRecord {
	if isolated {
		return nil
	}
	if incoming == nil {
		return stored
	}
	return MergeOpening(stored, incoming)
}

// JoinOpeningSystemLayer joins the opening components in canonical order without trimming source whitespace.
func JoinOpeningSystemLayer(fixed, supervision, style, systemPrompt, skillList string) string {
	return JoinInstructionRemainderAndPolicy(
		JoinInstructionRemainderAndPolicy(
			JoinInstructionRemainderAndPolicy(
				JoinInstructionRemainderAndPolicy(fixed, supervision),
				style,
			),
			systemPrompt,
		),
		skillList,
	)
}

// WritePreparedInstructions atomically stores the directory's latest rendered instructions for new
// conversations and post-compaction refreshes.
func WritePreparedInstructions(cwd, claude, nonClaude string) error {
	if nonClaude == "" {
		nonClaude = claude
	}
	if err := WriteIfChanged(filepath.Join(cwd, PreparedClaudeInstructionsFile), []byte(claude)); err != nil {
		return err
	}
	return WriteIfChanged(filepath.Join(cwd, PreparedAgentsInstructionsFile), []byte(nonClaude))
}

// ReadPreparedInstructions reads the directory's latest prepared instructions from disk.
// ok is false when the directory has no prepared instruction file (for example a user repo or
// an older unprepared directory).
func ReadPreparedInstructions(cwd string, nonClaude bool) (string, bool) {
	if cwd == "" {
		return "", false
	}
	name := PreparedClaudeInstructionsFile
	if nonClaude {
		name = PreparedAgentsInstructionsFile
	}
	b, err := os.ReadFile(filepath.Join(cwd, name))
	if err != nil {
		return "", false
	}
	return string(b), true
}

// ResolveExecutionOpening captures a new OpeningRecord on creation (!resume) or resolves the
// stored record on an existing conversation (resume).
func ResolveExecutionOpening(resume bool, stored *OpeningRecord, isolated bool, current OpeningInputs) (OpeningInputs, *OpeningRecord, bool) {
	if !resume {
		eff, rec := CaptureOpening(isolated, current)
		return eff, rec, rec != nil
	}
	return ResolveOpening(stored, isolated, current)
}

// RuntimeContextFixed returns the fixed-instruction block that runtimes without caps.supervision_policy
// carry via turn context. Runtimes with caps.supervision_policy already deliver fixed instructions
// out of band and receive "". When effectiveFixed is empty and no prepared file exists in cwd, it
// preserves the legacy AssistantInstructionRemainder fallback.
func RuntimeContextFixed(supportsPolicy, isolated bool, effectiveFixed, cwd string, nonClaude bool) (string, error) {
	if supportsPolicy || isolated {
		return "", nil
	}
	if effectiveFixed != "" {
		return effectiveFixed, nil
	}
	if _, hasPrepared := ReadPreparedInstructions(cwd, nonClaude); hasPrepared {
		return "", nil
	}
	return AssistantInstructionRemainder(cwd, nonClaude)
}

// CodexFallbackRemainder returns the legacy split remainder for an unprepared Codex directory.
// When fixed is non-empty or cwd already holds prepared instructions, it returns "".
func CodexFallbackRemainder(fixed, cwd string) (string, error) {
	if fixed != "" {
		return "", nil
	}
	if _, hasPrepared := ReadPreparedInstructions(cwd, true); hasPrepared {
		return "", nil
	}
	return AssistantInstructionRemainder(cwd, true)
}

// ApplyColdCompactOpening populates an execution's opening fields for a cold compaction spawn.
// Frozen records keep their exact bytes until compaction completes; legacy or already-compacted
// sessions use current inputs (excluding isolated guests and visitors).
func ApplyColdCompactOpening(stored *OpeningRecord, isolated bool, cwd string, nonClaude bool,
	curSupResolved bool, curSup string, curRoleResolved bool, curRole assistantwire.SupervisionRole,
	curStyleResolved bool, curStyle string,
	fixedOut, supOut *string, roleOut *assistantwire.SupervisionRole, styleOut, sysOut *string, frozenOut *bool) {
	if stored.Frozen() {
		*fixedOut, *supOut, *roleOut, *styleOut, *sysOut = stored.Inputs().Parts()
		*frozenOut = true
		return
	}
	if !isolated {
		if fixed, ok := ReadPreparedInstructions(cwd, nonClaude); ok {
			*fixedOut = fixed
		}
	}
	if curSupResolved {
		*supOut = curSup
	}
	if curRoleResolved {
		*roleOut = curRole
	}
	if curStyleResolved {
		*styleOut = curStyle
	}
	if isolated {
		*fixedOut, *styleOut = "", ""
	}
}

// ResolveRuntimeOpening resolves the effective opening fields and previous policy baseline for
// a runtime session start or send.
func ResolveRuntimeOpening(startedNew bool, stored *OpeningRecord, isolated bool, cwd string, nonClaude bool,
	resolvedPolicy string, role assistantwire.SupervisionRole, roleKnown bool, style, customPrompt, fallbackPrevPolicy string) (
	effFixed, effPolicy string, effRole assistantwire.SupervisionRole, effRoleKnown bool,
	effStyle, effCustom, prevFixed, prevPolicy string, next *OpeningRecord) {
	var curFixed string
	if !isolated {
		curFixed, _ = ReadPreparedInstructions(cwd, nonClaude)
	}
	eff, next, _ := ResolveExecutionOpening(!startedNew, stored, isolated, NewOpeningInputs(
		curFixed, resolvedPolicy, role, style, customPrompt,
	))
	effFixed, effPolicy, effRole, effStyle, effCustom = eff.Parts()
	effRoleKnown = roleKnown
	if effRole != assistantwire.SupervisionRoleNone {
		effRoleKnown = true
	} else {
		effRole = role
	}
	prevPolicy = fallbackPrevPolicy
	prevFixed, storedPolicy, _, _, _ := stored.Inputs().Parts()
	if stored.Revision() > 0 {
		prevPolicy = storedPolicy
	}
	return effFixed, effPolicy, effRole, effRoleKnown, effStyle, effCustom, prevFixed, prevPolicy, next
}
