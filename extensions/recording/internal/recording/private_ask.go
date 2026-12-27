package recordingext

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/livealgo"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/meetingroom"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	privateAskModeDirect      = "direct"
	privateAskModeMainChat    = "main_chat"
	defaultPrivateAskHold     = 2 * time.Second
	defaultPrivateAskTimeout  = 60 * time.Second
	maxPrivateAsksPerMeeting  = 200
	maxConcurrentPrivateAsks  = 4
	privateAskTranscriptRunes = 16000
	maxPrivateAskRefTermRunes = 160
)

type privateAskRunKey struct {
	recordingID string
	askID       string
}

type privateAskRefInput struct {
	AcceptDirect     bool     `json:"accept_direct,omitempty"`
	RefExplanationID string   `json:"ref_explanation_id,omitempty"`
	RefTerm          string   `json:"ref_term,omitempty"`
	RefAt            *float64 `json:"ref_at,omitempty"`
}

func (a *runtimeApp) privateAskHoldOr() time.Duration {
	if a != nil && a.privateAskHold > 0 {
		return a.privateAskHold
	}
	return defaultPrivateAskHold
}

func (a *runtimeApp) privateAskTimeoutOr() time.Duration {
	if a != nil && a.privateAskTimeout > 0 {
		return a.privateAskTimeout
	}
	return defaultPrivateAskTimeout
}

// privateAskEnabledFromPolicy reports whether private questions are permitted by the policy snapshot.
// Any explicit private_ask_enabled value (including false from an N-1 Manager predating private_ask_supported)
// is honored; only when both private_ask_supported is absent AND private_ask_enabled is absent (a pre-companion
// Manager) does legacy Just Me default to enabled (via main_chat only).
func privateAskEnabledFromPolicy(snap sessionport.PolicySnapshot) bool {
	if snap.PrivateAskEnabled.Set() {
		return snap.PrivateAskEnabled.Bool()
	}
	if snap.PrivateAskSupported {
		return false
	}
	return true
}

// privateAskModeFromPolicy selects direct mode ONLY when a supporting Manager explicitly announces direct mode.
// Older Managers lacking PrivateAskSupported (or omitting the mode) fall back smoothly to main_chat.
func privateAskModeFromPolicy(snap sessionport.PolicySnapshot) string {
	if snap.PrivateAskSupported && snap.PrivateAskMode == privateAskModeDirect {
		return privateAskModeDirect
	}
	return privateAskModeMainChat
}

func parsePrivateAskRef(raw []byte) privateAskRefInput {
	var ref privateAskRefInput
	_ = json.Unmarshal(raw, &ref)
	ref.RefExplanationID = strings.TrimSpace(ref.RefExplanationID)
	ref.RefTerm = cutRunesText(oneLineText(ref.RefTerm), maxPrivateAskRefTermRunes)
	if ref.RefAt != nil && (math.IsNaN(*ref.RefAt) || math.IsInf(*ref.RefAt, 0) || *ref.RefAt < 0) {
		ref.RefAt = nil
	}
	return ref
}

func findPrivateAsk(asks []docwriter.PrivateAsk, id string) *docwriter.PrivateAsk {
	for i := range asks {
		if strings.EqualFold(asks[i].ID, id) {
			return &asks[i]
		}
	}
	return nil
}

// settleStalePrivateAsks marks orphaned pending direct private asks (from an earlier process)
// as interrupted under CAS. Uses privateAskMu exclusively (zero lock sharing with explainerMu).
func (a *recordingAPI) settleStalePrivateAsks(ctx context.Context, id string, live *docwriter.Live) bool {
	type candidate struct {
		id      string
		askedAt time.Time
	}
	var stale []candidate
	a.app.privateAskMu.Lock()
	for i := range live.PrivateAsks {
		ask := live.PrivateAsks[i]
		if ask.State != "pending" || ask.Mode != privateAskModeDirect {
			continue
		}
		key := privateAskRunKey{recordingID: id, askID: strings.ToLower(ask.ID)}
		if ch := a.app.privateAskRunning[key]; ch != nil {
			select {
			case <-ch:
			default:
				continue
			}
		}
		stale = append(stale, candidate{id: ask.ID, askedAt: ask.AskedAt})
	}
	a.app.privateAskMu.Unlock()
	changed := false
	refresh := false
	for _, c := range stale {
		_, err := a.app.updatePrivateAsk(ctx, id, c.id, func(cur *docwriter.PrivateAsk) error {
			if !cur.AskedAt.Equal(c.askedAt) {
				return docwriter.ErrLiveStale
			}
			cur.State, cur.Error, cur.Answer = "failed", "interrupted", ""
			cur.AnsweredAt = time.Time{}
			return nil
		})
		switch {
		case err == nil:
			changed = true
			refresh = true
		case errors.Is(err, docwriter.ErrLiveStale):
			refresh = true
		}
	}
	if refresh {
		if fresh, err := a.app.readLiveDoc(ctx, id); err == nil {
			*live = fresh
		}
	}
	return changed
}

func (a *recordingAPI) finishPrivateAskRun(id, askID string, ch chan struct{}) {
	a.app.privateAskMu.Lock()
	key := privateAskRunKey{recordingID: id, askID: strings.ToLower(askID)}
	if a.app.privateAskRunning[key] == ch {
		delete(a.app.privateAskRunning, key)
	}
	a.app.privateAskMu.Unlock()
	close(ch)
}

func (a *recordingAPI) handleJustMeDirect(w http.ResponseWriter, r *http.Request, id string, state *docwriter.RecordingState,
	msg meetingroom.MeetingMessage, ref privateAskRefInput, snap sessionport.PolicySnapshot) {
	start := time.Now()
	live, err := a.app.readLiveDoc(r.Context(), id)
	if err != nil {
		writeMeetingRouteError(w, err)
		return
	}
	a.settleStalePrivateAsks(r.Context(), id, &live)

	askID := strings.ToLower(strings.TrimSpace(msg.ID))
	question := strings.TrimSpace(msg.Text)
	if question == "" && ref.RefTerm != "" {
		question = ref.RefTerm
	}
	if utf8.RuneCountInString(question) > maxMeetingTextRunes {
		writeAPIError(w, http.StatusBadRequest, "text_too_long", "question is too long")
		return
	}

	a.app.privateAskMu.Lock()
	if a.app.privateAskRunning == nil {
		a.app.privateAskRunning = map[privateAskRunKey]chan struct{}{}
	}
	key := privateAskRunKey{recordingID: id, askID: askID}
	var existing *docwriter.PrivateAsk
	for i := range live.PrivateAsks {
		if strings.EqualFold(live.PrivateAsks[i].ID, askID) {
			existing = &live.PrivateAsks[i]
			break
		}
	}
	retry := false
	if existing != nil {
		same := existing.Question == question && existing.RefExplanationID == ref.RefExplanationID
		if !same {
			a.app.privateAskMu.Unlock()
			writeAPIError(w, http.StatusConflict, "op_id_reused", "this id was already used for another private question")
			return
		}
		if existing.State != "failed" {
			ch := a.app.privateAskRunning[key]
			ask := *existing
			a.app.privateAskMu.Unlock()
			a.respondDirectPrivateAsk(w, r, id, ask, ch, start)
			return
		}
		retry = true
	}
	kept := len(live.PrivateAsks)
	if retry {
		kept--
	}
	if kept >= maxPrivateAsksPerMeeting {
		a.app.privateAskMu.Unlock()
		writeAPIError(w, http.StatusConflict, "private_asks_full", "this meeting has reached the private question limit")
		return
	}
	running := 0
	for k, ch := range a.app.privateAskRunning {
		if k.recordingID != id || ch == nil {
			continue
		}
		select {
		case <-ch:
		default:
			running++
		}
	}
	if running >= maxConcurrentPrivateAsks {
		a.app.privateAskMu.Unlock()
		writeAPIError(w, http.StatusTooManyRequests, "private_ask_busy", "too many private questions are currently being answered")
		return
	}
	now := time.Now().UTC().Truncate(time.Second)
	ask := docwriter.PrivateAsk{
		ID:               askID,
		Question:         question,
		Mode:             privateAskModeDirect,
		State:            "pending",
		RefExplanationID: ref.RefExplanationID,
		RefTerm:          ref.RefTerm,
		RefAt:            ref.RefAt,
		AskedAt:          now,
	}
	// If ref_explanation_id matches a stored explanation, enrich term/at when omitted.
	if ask.RefExplanationID != "" && (ask.RefTerm == "" || ask.RefAt == nil) {
		for _, ex := range live.Explanations {
			if ex.ID == ask.RefExplanationID {
				if ask.RefTerm == "" {
					ask.RefTerm = ex.Term
				}
				if ask.RefAt == nil {
					at := ex.At
					ask.RefAt = &at
				}
				break
			}
		}
	}
	updated, err := a.app.replacePrivateAsk(r.Context(), id, ask, maxPrivateAsksPerMeeting)
	if err != nil {
		a.app.privateAskMu.Unlock()
		writeMeetingRouteError(w, err)
		return
	}
	ch := make(chan struct{})
	a.app.privateAskRunning[key] = ch
	a.app.privateAskMu.Unlock()
	a.app.publishLiveEvent(id, []string{"private_asks"}, map[string]int64{"private_asks": updated.PrivateAsksRev})

	reqLang := r.Header.Get("X-Persona-Lang")
	release := a.app.gate.admitFollowUp()
	go a.answerDirectPrivateAsk(id, ask, msg.Images, state, snap, reqLang, ch, release)
	a.respondDirectPrivateAsk(w, r, id, ask, ch, start)
}

func (a *recordingAPI) respondDirectPrivateAsk(w http.ResponseWriter, r *http.Request, id string, ask docwriter.PrivateAsk, done <-chan struct{}, start time.Time) {
	if done != nil {
		wait := a.app.privateAskHoldOr() - time.Since(start)
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-done:
			case <-timer.C:
			case <-r.Context().Done():
			}
			timer.Stop()
		}
		if fresh, err := a.app.readLiveDoc(r.Context(), id); err == nil {
			if cur := findPrivateAsk(fresh.PrivateAsks, ask.ID); cur != nil {
				ask = *cur
			}
		}
	}
	status := http.StatusOK
	if ask.State == "pending" {
		status = http.StatusAccepted
	}
	writeJSON(w, status, map[string]any{
		"mode":          privateAskModeDirect,
		"client_msg_id": "just-me-" + ask.ID,
		"private_ask":   ask,
	})
}

func (a *recordingAPI) answerDirectPrivateAsk(id string, ask docwriter.PrivateAsk, images []meetingroom.Image,
	state *docwriter.RecordingState, snap sessionport.PolicySnapshot, reqLang string, done chan struct{}, release func()) {
	defer release()
	defer a.finishPrivateAskRun(id, ask.ID, done)
	ctx, cancel := context.WithTimeout(context.Background(), a.app.privateAskTimeoutOr())
	defer cancel()

	out := a.runDirectPrivateAskModel(ctx, id, ask, images, state, snap, reqLang)
	if ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	updated, err := a.app.updatePrivateAsk(context.Background(), id, ask.ID, func(cur *docwriter.PrivateAsk) error {
		if !cur.AskedAt.Equal(ask.AskedAt) {
			return docwriter.ErrLiveStale
		}
		cur.State = out.State
		cur.Answer = out.Answer
		cur.Error = out.Error
		cur.Model = out.Model
		cur.AnsweredAt = out.AnsweredAt
		return nil
	})
	if err == nil {
		a.app.publishLiveEvent(id, []string{"private_asks"}, map[string]int64{"private_asks": updated.PrivateAsksRev})
	}
}

func (a *recordingAPI) runDirectPrivateAskModel(ctx context.Context, id string, ask docwriter.PrivateAsk, images []meetingroom.Image,
	state *docwriter.RecordingState, snap sessionport.PolicySnapshot, reqLang string) docwriter.PrivateAsk {
	fail := func(code string) docwriter.PrivateAsk {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			code = meetingroom.AskErrorModelTimeout
		}
		ask.State, ask.Error, ask.Answer, ask.AnsweredAt = "failed", code, "", time.Time{}
		return ask
	}
	if a.app.sessions == nil {
		return fail(meetingroom.AskErrorModelUnavailable)
	}
	live, err := a.app.readLiveDoc(ctx, id)
	if err != nil {
		return fail(meetingroom.AskErrorModelError)
	}
	segs := liveSegmentsOf(live)
	if len(segs) == 0 {
		if recSegs, serr := a.app.transcriptOfRecord(ctx, id); serr == nil && len(recSegs) > 0 {
			segs = make([]livealgo.Segment, 0, len(recSegs))
			for _, sg := range recSegs {
				if !sg.Echo {
					segs = append(segs, livealgo.Segment{Start: sg.Start, End: sg.End, Text: sg.Text, Source: sg.Source})
				}
			}
		}
	}
	recent := livealgo.LatestLines(segs, privateAskTranscriptRunes)
	exView := resolveExplainerView(live.Explainer, snap)
	exRefs := make([]livealgo.ExplainerRef, 0, len(live.Explanations))
	var refCard *livealgo.ExplainerRef
	for _, ex := range live.Explanations {
		r := livealgo.ExplainerRef{
			ID: livealgo.ExplanationID(ex.ID), Term: ex.Term, At: ex.At, Clock: ex.Clock, Explanation: ex.Explanation,
		}
		exRefs = append(exRefs, r)
		if ask.RefExplanationID != "" && ex.ID == ask.RefExplanationID {
			cp := r
			refCard = &cp
		}
	}
	if refCard == nil && ask.RefTerm != "" {
		at := 0.0
		if ask.RefAt != nil {
			at = *ask.RefAt
		}
		refCard = &livealgo.ExplainerRef{
			ID:   livealgo.ExplanationID(ask.RefExplanationID),
			Term: ask.RefTerm,
			At:   at,
		}
	}
	history := make([]livealgo.PrivateAskTurn, 0, len(live.PrivateAsks))
	for _, prev := range live.PrivateAsks {
		if strings.EqualFold(prev.ID, ask.ID) || prev.State != "answered" || strings.TrimSpace(prev.Answer) == "" {
			continue
		}
		history = append(history, livealgo.PrivateAskTurn{
			Question: prev.Question,
			Answer:   prev.Answer,
			RefTerm:  prev.RefTerm,
		})
	}
	system, user := livealgo.BuildPrivateAskPrompts(
		meetingName(state.Meta, a.app.zoneOr()),
		exView.Context,
		a.app.explainerLanguageOr(state.Meta, reqLang),
		state.Meta.StartedAt,
		a.app.zoneOr(),
		recent,
		exRefs,
		refCard,
		history,
		ask.Question,
	)
	msg := sessionport.ModelMessage{Role: wire.ModelRoleUser, Content: user}
	if len(images) > 0 {
		parts := make([]sessionport.ModelContentPart, 0, len(images)+1)
		parts = append(parts, sessionport.ModelContentPart{Type: "text", Text: user})
		for _, img := range images {
			parts = append(parts, sessionport.ModelContentPart{
				Type:        "image",
				MimeType:    img.Mime,
				ImageBase64: img.Data,
			})
		}
		msg = sessionport.ModelMessage{Role: wire.ModelRoleUser, Parts: parts}
	}
	res, err := a.app.sessions.AssignedModel(ctx, sessionport.ModelSlotPrivateAsk, sessionport.ModelCompleteInput{
		System:    system,
		Messages:  []sessionport.ModelMessage{msg},
		MaxTokens: 1536, TimeoutSeconds: limitSeconds(a.app.privateAskTimeoutOr()),
	})
	if err != nil {
		return fail(askErrorOf(ctx, err))
	}
	answer := strings.TrimSpace(res.Text)
	if answer == "" {
		return fail(meetingroom.AskErrorModelError)
	}
	now := time.Now().UTC().Truncate(time.Second)
	ask.State = "answered"
	ask.Answer = answer
	ask.Error = ""
	ask.Model = res.Model
	ask.AnsweredAt = now
	return ask
}
