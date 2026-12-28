package sources

import (
	"encoding/json"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// dailyReadState is the part of an in-progress source read that End commits to
// the store. It lets a daily resume skip the expensive source scan without
// losing cursors or session metadata from the first attempt.
type dailyReadState struct {
	Pending      map[string]string              `json:"pending,omitempty"`
	Rewritten    map[string]bool                `json:"rewritten,omitempty"`
	RewrittenGen map[string]uint64              `json:"rewritten_gen,omitempty"`
	CacheEpoch   string                         `json:"cache_epoch,omitempty"`
	Status       map[string]*entry.SourceStatus `json:"status,omitempty"`
	Seen         map[string]store.SeenSession   `json:"seen,omitempty"`
	Listed       map[string]store.SeenSession   `json:"listed,omitempty"`
	First        map[string]string              `json:"first,omitempty"`
	Diag         map[string]dailySessionDiag    `json:"diag,omitempty"`
	History      *store.HistoryRead             `json:"history,omitempty"`
}

type dailySessionDiag struct {
	SessionClass       entry.SessionClass `json:"session_class,omitempty"`
	SessionClassReason string             `json:"session_class_reason,omitempty"`
	FirstMsgOrigin     string             `json:"first_msg_origin,omitempty"`
	FirstMsgRelay      string             `json:"first_msg_relay,omitempty"`
	FromStart          bool               `json:"from_start,omitempty"`
	ReadErr            string             `json:"read_err,omitempty"`
	ReadErrAt          string             `json:"read_err_at,omitempty"`
	ItemsRead          int                `json:"items_read,omitempty"`
	HasItemsRead       bool               `json:"has_items_read,omitempty"`
	Truncated          bool               `json:"truncated,omitempty"`
	EmptyReason        string             `json:"empty_reason,omitempty"`
}

// ExportDailyReadState returns the resumable source-read state. The caller holds
// the daily run lock and the store lock.
func (s *Source) ExportDailyReadState() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := dailyReadState{
		Pending:   s.pending,
		Rewritten: s.rewritten,
		Status:    s.status,
		Seen:      s.seen,
		Listed:    s.listed,
		First:     s.first,
		History:   s.hist,
	}
	if len(s.rewriteGen) > 0 {
		if epoch := s.items.cacheEpoch(); epoch != "" {
			state.RewrittenGen = s.rewriteGen
			state.CacheEpoch = epoch
		}
	}
	if len(s.diag) > 0 {
		state.Diag = make(map[string]dailySessionDiag, len(s.diag))
		for id, d := range s.diag {
			state.Diag[id] = dailySessionDiag{
				SessionClass:       d.sessionClass,
				SessionClassReason: d.sessionClassReason,
				FirstMsgOrigin:     d.firstMsgOrigin,
				FirstMsgRelay:      d.firstMsgRelay,
				FromStart:          d.fromStart,
				ReadErr:            d.readErr,
				ReadErrAt:          d.readErrAt,
				ItemsRead:          d.itemsRead,
				HasItemsRead:       d.hasItemsRead,
				Truncated:          d.truncated,
				EmptyReason:        d.emptyReason,
			}
		}
	}
	return json.Marshal(&state)
}

// ImportDailyReadState restores the first attempt's pending source state after
// Begin reset the collector for a resumed pass.
func (s *Source) ImportDailyReadState(raw []byte) error {
	if len(raw) == 0 {
		return nil
	}
	var state dailyReadState
	if err := json.Unmarshal(raw, &state); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if state.Pending != nil {
		s.pending = state.Pending
	}
	if state.Rewritten != nil {
		s.rewritten = state.Rewritten
	}
	if len(state.RewrittenGen) > 0 && state.CacheEpoch != "" && state.CacheEpoch == s.items.cacheEpoch() {
		s.rewriteGen = state.RewrittenGen
	}
	if state.Status != nil {
		s.status = state.Status
	}
	if state.Seen != nil {
		s.seen = state.Seen
	}
	if state.Listed != nil {
		s.listed = state.Listed
	}
	if state.First != nil {
		s.first = state.First
	}
	if state.History != nil {
		s.hist = state.History
	}
	if state.Diag != nil {
		s.diag = make(map[string]sessionDiag, len(state.Diag))
		for id, d := range state.Diag {
			s.diag[id] = sessionDiag{
				sessionClass:       d.SessionClass,
				sessionClassReason: d.SessionClassReason,
				firstMsgOrigin:     d.FirstMsgOrigin,
				firstMsgRelay:      d.FirstMsgRelay,
				fromStart:          d.FromStart,
				readErr:            d.ReadErr,
				readErrAt:          d.ReadErrAt,
				itemsRead:          d.ItemsRead,
				hasItemsRead:       d.HasItemsRead,
				truncated:          d.Truncated,
				emptyReason:        d.EmptyReason,
			}
		}
	}
	return nil
}
