package entry

import (
	"regexp"
	"strings"
)

// OwnerQuoteProfile selects the strictness tier of ClassifyOwnerQuote.
type OwnerQuoteProfile uint8

const (
	// ProfileDefault is the standard profile used by resident compilation, ledger,
	// recall, portrait, and overview provenance paths.
	ProfileDefault OwnerQuoteProfile = iota
	// ProfileStrict is the stricter profile used by hard-rule promotion bases;
	// it excludes legacy-unknown enkeep.ses_* sessions, weak path/marker signals,
	// and empty-authority/empty-session-class legacy ledger entries.
	ProfileStrict
)

// String returns the canonical snake_case name of p.
func (p OwnerQuoteProfile) String() string {
	switch p {
	case ProfileStrict:
		return "strict"
	default:
		return "default"
	}
}

// OwnerQuoteClass is the deterministic provenance classification returned by
// ClassifyOwnerQuote.
type OwnerQuoteClass uint8

const (
	OwnerQuoteNotOwner OwnerQuoteClass = iota
	OwnerQuoteDirect
	OwnerQuoteLegacyUnknown
	OwnerQuoteAutomated
)

// String returns the canonical snake_case bucket name of c.
func (c OwnerQuoteClass) String() string {
	switch c {
	case OwnerQuoteDirect:
		return "direct"
	case OwnerQuoteLegacyUnknown:
		return "legacy_unknown"
	case OwnerQuoteAutomated:
		return "automated"
	default:
		return "not_owner"
	}
}

// SessionQuoteHint carries read-only persisted/structural session provenance
// metadata resolved from store.State.SeenSessions (or live source metadata on
// the write path). Volatile write-time relay booleans are intentionally omitted;
// the write path records detected relays via Authority=AuthAutomatedDispatch.
type SessionQuoteHint struct {
	SessionClass   SessionClass
	ByPersona      bool
	StickyBy       string
	Cwd            string
	FirstMsgOrigin string
	FirstMsgRelay  string
}

// SessionHintLookup resolves a SessionQuoteHint for an evidence ref (for example
// "agents/<machine>/<session>"). A nil lookup behaves like ZeroSessionHintLookup.
type SessionHintLookup func(ref string) SessionQuoteHint

// ZeroSessionHintLookup returns a zero SessionQuoteHint for every ref.
// Used by evidence-local pure helpers without store access.
func ZeroSessionHintLookup(string) SessionQuoteHint { return SessionQuoteHint{} }

// LookupSessionHint safely invokes lookup(ref), returning a zero hint when lookup is nil.
func LookupSessionHint(lookup SessionHintLookup, ref string) SessionQuoteHint {
	if lookup == nil {
		return SessionQuoteHint{}
	}
	return lookup(ref)
}

var weakTaskTodoPathRe = regexp.MustCompile(`(?i)(?:^|[/\\._-])task-todo[_-]`)

// IsNonOwnerRole reports whether role explicitly denotes a non-owner speaker
// (another person, assistant, agent draft, or bot).
func IsNonOwnerRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "other", "assistant", "agent_draft", "bot":
		return true
	}
	return false
}

// HasWeakTaskTodoPath reports whether cwd matches the secondary worktree
// convention ("task-todo_" or "task-todo-"). Weak path signals never stick and
// only exclude under ProfileStrict.
func HasWeakTaskTodoPath(cwd string) bool {
	cwd = strings.TrimSpace(cwd)
	return cwd != "" && weakTaskTodoPathRe.MatchString(cwd)
}

func isHardNotOwnerBase(ev Evidence) bool {
	if ev.Reported || ev.Authority == AuthReportedByOther || ev.Authority == AuthAIInferred {
		return true
	}
	if IsNonOwnerRole(ev.Role) {
		return true
	}
	if who := strings.TrimSpace(ev.Who); who != "" && who != WhoSelf {
		return true
	}
	return false
}

func isMemoryOrSeedEvidence(ev Evidence) bool {
	src := strings.TrimSpace(ev.Source)
	ref := strings.TrimSpace(ev.Ref)
	return src == SrcMemory || strings.EqualFold(src, "seed") || strings.HasPrefix(strings.ToLower(ref), "seed")
}

func isHardNotOwner(ev Evidence) bool {
	return isHardNotOwnerBase(ev) || isMemoryOrSeedEvidence(ev)
}

func isWeakAutomatedSignal(hint SessionQuoteHint) bool {
	if HasWeakTaskTodoPath(hint.Cwd) {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(hint.FirstMsgRelay)) {
	case "persona_weak", "weak":
		return true
	}
	return false
}

func hasOwnerRoleOrDirectAuthority(ev Evidence) bool {
	if ev.Authority == AuthDirectSelfStatement || ev.Authority == AuthDirectSelfCorrection {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(ev.Role), "user")
}

// ClassifyOwnerQuote classifies whether ev represents a genuine owner-authored
// direct quote under the supplied session hint and strictness profile.
func ClassifyOwnerQuote(ev Evidence, hint SessionQuoteHint, prof OwnerQuoteProfile) OwnerQuoteClass {
	if isHardNotOwner(ev) {
		return OwnerQuoteNotOwner
	}
	p := ResolveEvidenceSessionProvenance(ev, hint)
	if p.Managed {
		return OwnerQuoteAutomated
	}
	if p.Unverified {
		return OwnerQuoteNotOwner
	}
	if p.LegacyEnkeep {
		if hasOwnerRoleOrDirectAuthority(ev) {
			return OwnerQuoteLegacyUnknown
		}
		return OwnerQuoteNotOwner
	}
	if prof == ProfileStrict && isWeakAutomatedSignal(hint) {
		return OwnerQuoteAutomated
	}
	if prof == ProfileStrict && ev.Authority == "" && p.Class == "" {
		return OwnerQuoteNotOwner
	}
	if hasOwnerRoleOrDirectAuthority(ev) {
		return OwnerQuoteDirect
	}
	return OwnerQuoteNotOwner
}

// IsOwnerQuote reports whether ClassifyOwnerQuote(ev, hint, prof) qualifies as
// an owner quote under prof. ProfileDefault admits both OwnerQuoteDirect and
// OwnerQuoteLegacyUnknown; ProfileStrict admits only OwnerQuoteDirect.
func IsOwnerQuote(ev Evidence, hint SessionQuoteHint, prof OwnerQuoteProfile) bool {
	cls := ClassifyOwnerQuote(ev, hint, prof)
	if prof == ProfileStrict {
		return cls == OwnerQuoteDirect
	}
	return cls == OwnerQuoteDirect || cls == OwnerQuoteLegacyUnknown
}

// IsOwnerQuoteWithLookup resolves the session hint for ev.Ref via lookup and
// evaluates IsOwnerQuote under prof.
func IsOwnerQuoteWithLookup(ev Evidence, lookup SessionHintLookup, prof OwnerQuoteProfile) bool {
	return IsOwnerQuote(ev, LookupSessionHint(lookup, ev.Ref), prof)
}

// IsAutomatedOwnerQuote reports whether ev/hint is classified as automated or
// dispatched under prof.
func IsAutomatedOwnerQuote(ev Evidence, hint SessionQuoteHint, prof OwnerQuoteProfile) bool {
	if ResolveEvidenceSessionProvenance(ev, hint).Managed {
		return true
	}
	return prof == ProfileStrict && isWeakAutomatedSignal(hint)
}

// IsExcludedOwnerQuote reports whether ev is excluded by Step 1 hard exclusions
// or automated/dispatched/scheduled/unverified signals under prof.
func IsExcludedOwnerQuote(ev Evidence, hint SessionQuoteHint, prof OwnerQuoteProfile) bool {
	p := ResolveEvidenceSessionProvenance(ev, hint)
	if isHardNotOwner(ev) || ev.Authority == AuthAIInferred || p.Managed || p.Unverified || (prof == ProfileStrict && isWeakAutomatedSignal(hint)) {
		return true
	}
	return prof == ProfileStrict && (p.LegacyEnkeep || (ev.Authority == "" && p.Class == ""))
}

// IsExcludedOwnerQuoteAllowSeed is like IsExcludedOwnerQuote but permits confirmed seed rows.
func IsExcludedOwnerQuoteAllowSeed(ev Evidence, hint SessionQuoteHint, prof OwnerQuoteProfile) bool {
	p := ResolveEvidenceSessionProvenance(ev, hint)
	if isHardNotOwnerBase(ev) || ev.Authority == AuthAIInferred || strings.TrimSpace(ev.Source) == SrcMemory || p.Managed || p.Unverified || (prof == ProfileStrict && isWeakAutomatedSignal(hint)) {
		return true
	}
	return prof == ProfileStrict && (p.LegacyEnkeep || (ev.Authority == "" && p.Class == ""))
}

// OwnerQuoteCounts holds bucketed counts of evidence rows classified by
// ClassifyOwnerQuote (direct, legacy_unknown, automated, not_owner).
type OwnerQuoteCounts struct {
	Direct        int `json:"direct"`
	LegacyUnknown int `json:"legacy_unknown"`
	Automated     int `json:"automated"`
	NotOwner      int `json:"not_owner"`
}

// Add increments the bucket matching cls.
func (c *OwnerQuoteCounts) Add(cls OwnerQuoteClass) {
	if c == nil {
		return
	}
	switch cls {
	case OwnerQuoteDirect:
		c.Direct++
	case OwnerQuoteLegacyUnknown:
		c.LegacyUnknown++
	case OwnerQuoteAutomated:
		c.Automated++
	default:
		c.NotOwner++
	}
}

// Total returns the sum of all four buckets.
func (c OwnerQuoteCounts) Total() int {
	return c.Direct + c.LegacyUnknown + c.Automated + c.NotOwner
}

// Map returns a canonical snake_case bucket map suitable for content-free diagnostics.
func (c OwnerQuoteCounts) Map() map[string]int {
	return map[string]int{
		OwnerQuoteDirect.String():        c.Direct,
		OwnerQuoteLegacyUnknown.String(): c.LegacyUnknown,
		OwnerQuoteAutomated.String():     c.Automated,
		OwnerQuoteNotOwner.String():      c.NotOwner,
	}
}

// CountOwnerQuotes classifies every row in evs under lookup and prof and returns
// the bucketed owner-quote counts.
func CountOwnerQuotes(evs []Evidence, lookup SessionHintLookup, prof OwnerQuoteProfile) OwnerQuoteCounts {
	var counts OwnerQuoteCounts
	for _, ev := range evs {
		counts.Add(ClassifyOwnerQuote(ev, LookupSessionHint(lookup, ev.Ref), prof))
	}
	return counts
}
