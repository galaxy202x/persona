package record

import (
	"cmp"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// OpeningRecordVersion is the schema version for persisted per-conversation opening records.
const OpeningRecordVersion = 1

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
