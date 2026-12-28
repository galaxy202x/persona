package proto

import "slices"

// TurnOrigin is the authoritative user-input summary of a conversation's latest turn, emitted on latest turns>0
// session.items reads when the source could locate the opening user-input entry of the turn and inspect every
// non-tool-result user input from that opening entry through the end of the transcript (even when the turn exceeds the
// 2,000-item session.items page cap).
//
// Complete is true only when the source proved the turn's opening entry (found an unqueued user input or reached the
// start of history with no unparsed gap) and included every non-tool-result user item from that entry through the tail
// without hitting scan or item caps. Callers must fail closed whenever TurnOrigin is nil or !Complete.
type TurnOrigin struct {
	// Complete reports that Opening and UserItems cover the entire latest turn authoritatively without truncation.
	Complete bool `json:"complete"`
	// Opening is the first item of the latest turn's opening entry (matching turnread.SplitLastTurn's turn[0]).
	Opening *Item `json:"opening,omitempty"`
	// UserItems lists every non-tool-result user item (text, image, wake, injected, queued, peer, task-notice, etc.)
	// from the opening entry through the end of the turn, in ascending transcript order.
	UserItems []Item `json:"user_items,omitempty"`
	// BriefItems lists the latest brief-relevant inputs (at most the trailing non-auto-continue origin plus any
	// intervening wake / auto-continue items needed by turnread.SelectBriefInput) when the latest turn began with an
	// automatic continuation or exceeded the page cap. Empty when Opening/UserItems already suffice or absent.
	BriefItems []Item `json:"brief_items,omitempty"`
}

// TurnOriginPage is the minimal session.items response shape needed by turn provenance and brief origin readers
// across normal and >2,000-item capped pages.
type TurnOriginPage struct {
	Items      []Item      `json:"items"`
	Partial    bool        `json:"partial"`
	Fallback   bool        `json:"fallback"`
	TurnOrigin *TurnOrigin `json:"turn_origin"`
}

// Clone returns a shallow copy of TurnOrigin whose slices and Opening pointer are independent of the receiver.
func (t *TurnOrigin) Clone() *TurnOrigin {
	if t == nil {
		return nil
	}
	cp := *t
	if t.Opening != nil {
		op := *t.Opening
		cp.Opening = &op
	}
	if len(t.UserItems) > 0 {
		cp.UserItems = slices.Clone(t.UserItems)
	}
	if len(t.BriefItems) > 0 {
		cp.BriefItems = slices.Clone(t.BriefItems)
	}
	return &cp
}

// MapItems returns a copy of TurnOrigin with fn applied to Opening, UserItems, and BriefItems when Complete is true.
// Nil or incomplete origins are returned unchanged.
func (t *TurnOrigin) MapItems(fn func([]Item) []Item) *TurnOrigin {
	if t == nil || !t.Complete || fn == nil {
		return t
	}
	cp := t.Clone()
	if cp.Opening != nil {
		if mapped := fn([]Item{*cp.Opening}); len(mapped) > 0 {
			op := mapped[0]
			cp.Opening = &op
		}
	}
	if len(cp.UserItems) > 0 {
		cp.UserItems = fn(cp.UserItems)
	}
	if len(cp.BriefItems) > 0 {
		cp.BriefItems = fn(cp.BriefItems)
	}
	return cp
}
