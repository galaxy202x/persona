package recordingext

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/livealgo"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	defaultExplainerInterval = 25 * time.Second
	defaultExplainerMinChars = 60
	defaultExplainerTimeout  = 45 * time.Second
	defaultExplainerMaxItems = 100
	maxExplainerContextRunes = 600
	maxExplainerBody         = 16 << 10
	explainerWindowRunes     = 6000
	explainerContextBack     = 3
)

type explainerRunState struct {
	running  bool
	pending  bool
	stopped  bool
	lastRun  time.Time
	timer    *time.Timer
	timerGen uint64
}

type explainerView struct {
	Enabled        bool       `json:"enabled"`
	Context        string     `json:"context"`
	ContextSet     bool       `json:"context_set,omitempty"`
	Override       *bool      `json:"override,omitempty"`
	DefaultEnabled bool       `json:"default_enabled"`
	DefaultContext string     `json:"default_context,omitempty"`
	UpdatedAt      *time.Time `json:"updated_at,omitempty"`
}

func (a *runtimeApp) explainerIntervalOr() time.Duration {
	if a != nil && a.explainerInterval > 0 {
		return a.explainerInterval
	}
	return defaultExplainerInterval
}

func (a *runtimeApp) explainerMinCharsOr() int {
	if a != nil && a.explainerMinChars > 0 {
		return a.explainerMinChars
	}
	return defaultExplainerMinChars
}

func (a *runtimeApp) explainerTimeoutOr() time.Duration {
	if a != nil && a.explainerTimeout > 0 {
		return a.explainerTimeout
	}
	return defaultExplainerTimeout
}

func (a *runtimeApp) explainerMaxItemsOr() int {
	if a != nil && a.explainerMaxItems > 0 {
		return a.explainerMaxItems
	}
	return defaultExplainerMaxItems
}

var errCompanionPolicyUnavailable = errors.New("meeting companion policy unavailable")

func (a *runtimeApp) readCompanionPolicy(ctx context.Context, id string) (sessionport.PolicySnapshot, error) {
	if a == nil {
		return sessionport.PolicySnapshot{}, errCompanionPolicyUnavailable
	}
	read := a.policySnapshot
	if read == nil && a.sessions != nil {
		read = a.sessions.PolicySnapshot
	}
	if read == nil {
		return sessionport.PolicySnapshot{}, errCompanionPolicyUnavailable
	}
	snap, err := read(ctx, id)
	if err != nil {
		return sessionport.PolicySnapshot{}, err
	}
	return snap, nil
}

func resolveExplainerView(cfg *docwriter.ExplainerConfig, snap sessionport.PolicySnapshot) explainerView {
	view := explainerView{
		Enabled:        snap.LiveExplainerEnabled,
		Context:        strings.TrimSpace(snap.LiveExplainerContext),
		DefaultEnabled: snap.LiveExplainerEnabled,
		DefaultContext: strings.TrimSpace(snap.LiveExplainerContext),
	}
	if cfg != nil {
		if cfg.Enabled != nil {
			b := *cfg.Enabled
			view.Enabled = b
			view.Override = &b
		}
		if cfg.ContextSet {
			view.Context = strings.TrimSpace(cfg.Context)
			view.ContextSet = true
		}
		if !cfg.UpdatedAt.IsZero() {
			at := cfg.UpdatedAt.UTC()
			view.UpdatedAt = &at
		}
	}
	return view
}

// onLiveLines tells the meeting's room and wakes Pipeline A (real-time auto-explainer) whenever fresh transcript lines
// are persisted via hub streaming transcription, device POST /live, or PUT uploads.
// It uses explainerMu exclusively and never contends with Pipeline B (privateAskMu).
func (a *runtimeApp) onLiveLines(id string) {
	a.roomLinesCame(id)
	a.kickExplainer(id, false)
}

// explainerTimerGen issues process-wide monotonic generations so a stale timer
// callback from before stopExplainer deleted a recording's state can never match
// a recreated entry's timer generation.
var explainerTimerGen atomic.Uint64

func (a *runtimeApp) scheduleExplainerTimerLocked(id string, st *explainerRunState, wait time.Duration) {
	if st.timer != nil {
		return
	}
	gen := explainerTimerGen.Add(1)
	st.timerGen = gen
	st.timer = time.AfterFunc(wait, func() {
		a.onExplainerTimer(id, gen)
	})
}

func (a *runtimeApp) onExplainerTimer(id string, gen uint64) {
	a.explainerMu.Lock()
	cur := a.explainers[id]
	if cur == nil || cur.stopped || cur.timer == nil || cur.timerGen != gen {
		a.explainerMu.Unlock()
		return
	}
	cur.timer = nil
	if cur.running {
		cur.pending = true
		a.explainerMu.Unlock()
		return
	}
	release, err := a.gate.admit()
	if err != nil {
		a.explainerMu.Unlock()
		return
	}
	cur.running = true
	cur.pending = false
	a.explainerMu.Unlock()
	go a.runExplainerLoop(id, release)
}

func (a *runtimeApp) kickExplainer(id string, force bool) {
	if a == nil || id == "" {
		return
	}
	a.explainerMu.Lock()
	if a.explainers == nil {
		a.explainers = map[string]*explainerRunState{}
	}
	st := a.explainers[id]
	if st == nil {
		st = &explainerRunState{}
		a.explainers[id] = st
	}
	st.stopped = false
	if st.running {
		st.pending = true
		a.explainerMu.Unlock()
		return
	}
	interval := a.explainerIntervalOr()
	now := time.Now()
	if !force && !st.lastRun.IsZero() {
		if wait := interval - now.Sub(st.lastRun); wait > 0 {
			a.scheduleExplainerTimerLocked(id, st, wait)
			a.explainerMu.Unlock()
			return
		}
	}
	if st.timer != nil {
		st.timer.Stop()
		st.timer = nil
		st.timerGen = explainerTimerGen.Add(1)
	}
	release, err := a.gate.admit()
	if err != nil {
		a.explainerMu.Unlock()
		return
	}
	st.running = true
	st.pending = false
	a.explainerMu.Unlock()
	go a.runExplainerLoop(id, release)
}

func (a *runtimeApp) stopExplainer(id string) {
	if a == nil || id == "" {
		return
	}
	a.explainerMu.Lock()
	if st := a.explainers[id]; st != nil {
		if st.timer != nil {
			st.timer.Stop()
			st.timer = nil
		}
		st.timerGen = explainerTimerGen.Add(1)
		st.pending = false
		st.stopped = true
		if !st.running {
			delete(a.explainers, id)
		}
	}
	a.explainerMu.Unlock()
}

func (a *runtimeApp) runExplainerLoop(id string, release func()) {
	defer release()
	for {
		ranModel := a.runOneExplainerPass(id)
		a.explainerMu.Lock()
		st := a.explainers[id]
		if st == nil {
			a.explainerMu.Unlock()
			return
		}
		if ranModel {
			st.lastRun = time.Now()
		}
		if st.stopped && !st.pending {
			st.running = false
			if st.timer != nil {
				st.timer.Stop()
				st.timer = nil
			}
			st.timerGen = explainerTimerGen.Add(1)
			delete(a.explainers, id)
			a.explainerMu.Unlock()
			return
		}
		rerun := st.pending
		st.pending = false
		if !rerun {
			st.running = false
			a.explainerMu.Unlock()
			return
		}
		if ranModel {
			interval := a.explainerIntervalOr()
			st.running = false
			a.scheduleExplainerTimerLocked(id, st, interval)
			a.explainerMu.Unlock()
			return
		}
		a.explainerMu.Unlock()
	}
}

func (a *runtimeApp) runOneExplainerPass(id string) bool {
	if a == nil || a.docs == nil || a.sessions == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), a.explainerTimeoutOr())
	defer cancel()
	state, err := a.recordingState(ctx, id)
	if err != nil || state == nil || state.Meta == nil {
		return false
	}
	if state.Meta.Trimmed() || state.Meta.Complete || !state.Meta.EndedAt.IsZero() || state.Meta.Stopped() {
		a.stopExplainer(id)
		return false
	}
	live, err := a.readLiveDoc(ctx, id)
	if err != nil {
		return false
	}
	snap, err := a.readCompanionPolicy(ctx, id)
	if err != nil || !snap.LiveExplainerSupported {
		return false
	}
	view := resolveExplainerView(live.Explainer, snap)
	if !view.Enabled {
		return false
	}
	maxItems := a.explainerMaxItemsOr()
	if len(live.Explanations) >= maxItems {
		return false
	}
	segs := liveSegmentsOf(live)
	if len(segs) == 0 {
		if recSegs, serr := a.transcriptOfRecord(ctx, id); serr == nil && len(recSegs) > 0 {
			segs = make([]livealgo.Segment, 0, len(recSegs))
			for _, sg := range recSegs {
				if !sg.Echo {
					segs = append(segs, livealgo.Segment{Start: sg.Start, End: sg.End, Text: sg.Text, Source: sg.Source})
				}
			}
		}
	}
	priorLines, newLines, newChars, nextCursor := livealgo.ExplainerWindow(segs, live.ExplanationsCursor, explainerContextBack, explainerWindowRunes)
	if len(newLines) == 0 || newChars < a.explainerMinCharsOr() {
		return false
	}
	existingTerms := make([]string, 0, len(live.Explanations))
	existingNorm := make(map[string]bool, len(live.Explanations))
	for _, ex := range live.Explanations {
		existingTerms = append(existingTerms, ex.Term)
		norm := ex.NormKey
		if norm == "" {
			norm = livealgo.NormalizeTermKey(ex.Term)
		}
		if norm != "" {
			existingNorm[norm] = true
		}
	}
	lang := strings.TrimSpace(state.Meta.Language)
	system, user := livealgo.BuildExplainerPrompts(
		meetingName(state.Meta, a.zoneOr()),
		view.Context,
		lang,
		state.Meta.StartedAt,
		a.zoneOr(),
		priorLines,
		newLines,
		existingTerms,
	)
	res, err := a.sessions.AssignedModel(ctx, sessionport.ModelSlotExplainer, sessionport.ModelCompleteInput{
		System:    system,
		Messages:  []sessionport.ModelMessage{{Role: wire.ModelRoleUser, Content: user}},
		MaxTokens: 1024, TimeoutSeconds: limitSeconds(a.explainerTimeoutOr()),
	})
	if err != nil {
		return true
	}
	raw := res.JSON
	if len(raw) == 0 {
		raw = []byte(res.Text)
	}
	minAt := newLines[0].Start
	maxAt := newLines[len(newLines)-1].End
	if maxAt < newLines[len(newLines)-1].Start {
		maxAt = newLines[len(newLines)-1].Start
	}
	candidates := livealgo.ParseExplainerOutput(raw, state.Meta.StartedAt, a.zoneOr(), minAt, maxAt, existingNorm, livealgo.MaxExplainerPerRound)
	now := time.Now().UTC().Truncate(time.Second)
	items := make([]docwriter.LiveExplanation, 0, len(candidates))
	for _, c := range candidates {
		items = append(items, docwriter.LiveExplanation{
			ID:          randomExplainerID(),
			Term:        c.Term,
			NormKey:     c.NormKey,
			At:          c.At,
			Clock:       c.Clock,
			Explanation: c.Explanation,
			CreatedAt:   now,
		})
	}
	updated, added, err := a.appendExplanations(context.Background(), id, nextCursor, items, now, maxItems)
	if err == nil && added > 0 {
		a.publishLiveEvent(id, []string{"explanations"}, map[string]int64{"explanations": updated.ExplanationsRev})
	}
	return true
}

func randomExplainerID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "exp_" + hex.EncodeToString(b[:])
}

func cleanExplainerContextInput(raw string) (string, bool) {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > maxExplainerContextRunes {
		return "", false
	}
	return s, true
}

func parseExplainerPatch(raw []byte) (enabled *bool, contextVal *string, errMsg string) {
	var in struct {
		Enabled json.RawMessage `json:"enabled"`
		Context json.RawMessage `json:"context"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, nil, "invalid JSON body"
	}
	if in.Enabled == nil && in.Context == nil {
		return nil, nil, "provide enabled and/or context"
	}
	if in.Enabled != nil {
		var b *bool
		if err := json.Unmarshal(in.Enabled, &b); err != nil || b == nil {
			return nil, nil, "enabled must be true or false"
		}
		enabled = b
	}
	if in.Context != nil {
		var s *string
		if err := json.Unmarshal(in.Context, &s); err != nil || s == nil {
			return nil, nil, "context must be a string"
		}
		cleaned, ok := cleanExplainerContextInput(*s)
		if !ok {
			return nil, nil, "context must be at most 600 characters"
		}
		contextVal = &cleaned
	}
	return enabled, contextVal, ""
}

// handleExplainerPut implements PUT /api/v1/recordings/{id}/explainer so users can toggle
// real-time auto-explanations or adjust the scene context before or during a meeting.
func (a *recordingAPI) handleExplainerPut(w http.ResponseWriter, r *http.Request) {
	if !requireFullCaller(w, r) {
		return
	}
	raw, ok := readRawBody(w, r, maxExplainerBody)
	if !ok {
		return
	}
	id := r.PathValue("id")
	state, err := a.app.recordingState(r.Context(), id)
	if err != nil {
		writeMeetingRouteError(w, err)
		return
	}
	if state == nil || state.Meta == nil {
		writeMeetingRouteError(w, docwriter.ErrNotFound)
		return
	}
	if state.Meta.Trimmed() {
		writeMeetingRouteError(w, docwriter.ErrTranscriptExpired)
		return
	}
	enabled, contextVal, badMsg := parseExplainerPatch(raw)
	if badMsg != "" {
		writeAPIError(w, http.StatusBadRequest, "bad_explainer", badMsg)
		return
	}
	snap, err := a.app.readCompanionPolicy(r.Context(), id)
	if err != nil {
		writeAPIError(w, http.StatusServiceUnavailable, "policy_unavailable", "could not read meeting companion settings")
		return
	}
	if !snap.LiveExplainerSupported {
		writeAPIError(w, http.StatusNotImplemented, "explainer_unsupported", "real-time explanations are not supported by this manager")
		return
	}
	live, changed, err := a.app.setExplainerConfig(r.Context(), id, enabled, contextVal, time.Now().UTC())
	if err != nil {
		writeMeetingRouteError(w, err)
		return
	}
	view := resolveExplainerView(live.Explainer, snap)
	if changed {
		a.app.publishLiveEvent(id, []string{"explainer"}, map[string]int64{"explainer": live.ExplainerRev})
	}
	if view.Enabled && !state.Meta.Complete && state.Meta.EndedAt.IsZero() && !state.Meta.Stopped() {
		a.app.kickExplainer(id, true)
	} else if !view.Enabled {
		a.app.stopExplainer(id)
	}
	writeJSON(w, http.StatusOK, struct {
		Explainer explainerView `json:"explainer"`
		Rev       int64         `json:"rev"`
	}{Explainer: view, Rev: live.ExplainerRev})
}

func (a *recordingAPI) applyInitialExplainer(ctx context.Context, id string, raw json.RawMessage) {
	if !givenJSON(raw) {
		return
	}
	snap, err := a.app.readCompanionPolicy(ctx, id)
	if err != nil || !snap.LiveExplainerSupported {
		return
	}
	enabled, contextVal, badMsg := parseExplainerPatch(raw)
	if badMsg != "" {
		return
	}
	live, changed, err := a.app.setExplainerConfig(ctx, id, enabled, contextVal, time.Now().UTC())
	if err == nil && changed {
		a.app.publishLiveEvent(id, []string{"explainer"}, map[string]int64{"explainer": live.ExplainerRev})
	}
}

func (a *runtimeApp) explainerLanguageOr(meta *docwriter.Meta, reqLang string) string {
	if meta != nil {
		return cmp.Or(strings.TrimSpace(meta.Language), strings.TrimSpace(reqLang))
	}
	return strings.TrimSpace(reqLang)
}
