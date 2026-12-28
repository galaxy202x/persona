package record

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
