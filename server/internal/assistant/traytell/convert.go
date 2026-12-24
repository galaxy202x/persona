package traytell

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// LiveWindow bounds how long after closing a to-do stays in the live recount and tray projection.
// It exceeds both the 24-hour Just Finished / Finished window and traytell's 25-hour liveFor window
// so wall-clock jitter never drops a recently closed row while keeping cold history out of recounts.
const LiveWindow = 48 * time.Hour

// CanonicalClosed reports whether a to-do is closed for cold-row pruning. When a canonical
// lifecycle is present, only "closed" and "cancelled" qualify; "delivered", "open", and "someday"
// remain live. When lifecycle is empty, it falls back to legacyClosed.
func CanonicalClosed(lifecycle string, legacyClosed bool) bool {
	if lifecycle != "" {
		return lifecycle == "closed" || lifecycle == "cancelled"
	}
	return legacyClosed
}

// CanonicalLifecycleLister returns persisted non-closed canonical lifecycle values in one narrow query.
type CanonicalLifecycleLister interface {
	ListNonClosedCanonicalLifecycles(context.Context) (map[string]string, error)
}

// TodoStateLister reads canonical todo state rows by ID when a store lacks CanonicalLifecycleLister.
type TodoStateLister interface {
	ListTodoStates(context.Context, []string) (map[string]db.TodoStateRow, error)
}

// ColdLifecycleCandidates returns IDs that look cold-closed under legacy columns and therefore need
// canonical lifecycle verification before pruning.
func ColdLifecycleCandidates(total int, now time.Time, visit func(yield func(id string, legacyClosed bool, doneAt *time.Time))) []string {
	cutoff := now.Add(-LiveWindow)
	var ids []string
	visit(func(id string, legacyClosed bool, doneAt *time.Time) {
		if id != "" && legacyClosed && doneAt != nil && (now.IsZero() || doneAt.Before(cutoff)) {
			if ids == nil {
				ids = make([]string, 0, min(total, 64))
			}
			ids = append(ids, id)
		}
	})
	return ids
}

// LoadNonClosedLifecycles loads non-closed canonical lifecycle values ("delivered", "open",
// "someday"), preferring CanonicalLifecycleLister and falling back to TodoStateLister over coldIDs.
func LoadNonClosedLifecycles(ctx context.Context, lister CanonicalLifecycleLister, stateLister TodoStateLister, coldIDs func() []string) (map[string]string, error) {
	if lister != nil {
		return lister.ListNonClosedCanonicalLifecycles(ctx)
	}
	if stateLister == nil {
		return nil, nil
	}
	ids := coldIDs()
	if len(ids) == 0 {
		return nil, nil
	}
	states, err := stateLister.ListTodoStates(ctx, ids)
	if err != nil {
		return nil, err
	}
	return NonClosedCanonicalLifecycles(states), nil
}

// NonClosedCanonicalLifecycles extracts non-closed canonical lifecycle values from raw todo state rows.
func NonClosedCanonicalLifecycles(rows map[string]db.TodoStateRow) map[string]string {
	var out map[string]string
	for id, row := range rows {
		if lc := row.State.Lifecycle; lc != "" && !CanonicalClosed(lc, true) {
			if out == nil {
				out = make(map[string]string)
			}
			out[id] = lc
		}
	}
	return out
}

func factClosedForGood(f *projection.Facts) bool {
	legacy := f.DoneAt != nil && f.StartError == ""
	if f.Canonical != nil {
		return CanonicalClosed(string(f.Canonical.Lifecycle), legacy)
	}
	return legacy
}

// SelectLiveIDs returns the subset of to-do IDs that can affect live badge counts or conversation trays
// at now, plus the number of excluded old-closed to-dos that belong strictly to Sections.Done.
// visit invokes yield once per to-do in the book with its id, whether it is closed-for-good, its doneAt,
// origin, whether it has linked agents, parent partOf, and after prerequisites.
func SelectLiveIDs(
	total int,
	now time.Time,
	visit func(yield func(id string, closedForGood bool, doneAt *time.Time, origin string, hasAgents bool, partOf string, after []string)),
) (map[string]bool, int) {
	type meta struct {
		closedForGood bool
		withinWindow  bool
		partOf        string
		after         []string
	}
	byID := make(map[string]meta, total)
	children := map[string][]string{}
	live := map[string]bool{}
	var queue []string
	var cutoff time.Time
	if !now.IsZero() {
		cutoff = now.Add(-LiveWindow)
	}
	enqueue := func(id string) {
		if id == "" || live[id] {
			return
		}
		live[id] = true
		queue = append(queue, id)
	}
	visit(func(id string, closedForGood bool, doneAt *time.Time, origin string, hasAgents bool, partOf string, after []string) {
		if id == "" {
			return
		}
		withinWindow := !closedForGood || now.IsZero() || doneAt == nil || doneAt.IsZero() || !doneAt.Before(cutoff)
		byID[id] = meta{closedForGood: closedForGood, withinWindow: withinWindow, partOf: partOf, after: after}
		if partOf != "" && partOf != id {
			children[partOf] = append(children[partOf], id)
		}
		if withinWindow || (origin == "" && hasAgents) {
			enqueue(id)
		}
	})
	for head := 0; head < len(queue); head++ {
		id := queue[head]
		m, ok := byID[id]
		if !ok {
			continue
		}
		if m.partOf != "" && m.partOf != id {
			if _, exists := byID[m.partOf]; exists {
				enqueue(m.partOf)
			}
		}
		for _, dep := range m.after {
			if _, exists := byID[dep]; exists {
				enqueue(dep)
			}
		}
		// Include children of open parents AND parents closed within LiveWindow so ChildSummary/Steps stay identical to GET /api/v1/todos.
		if !m.closedForGood || m.withinWindow {
			for _, child := range children[id] {
				enqueue(child)
			}
		}
	}
	coldDone := len(byID) - len(live)
	if coldDone < 0 {
		coldDone = 0
	}
	return live, coldDone
}

// FromProjection converts projected to-do facts directly into typed TrayTodo rows without
// JSON serialization. When now is non-zero, inert old-closed rows outside LiveWindow that are
// not structurally referenced by any live row are omitted so the teller keeps a compact live heap.
func FromProjection(
	facts []projection.Facts,
	views []assistantwire.TodoSummary,
	waits []*assistantwire.TodoWait,
	primaryWaits []*assistantwire.TodoPrimaryWait,
	now time.Time,
	extra func(i int, dst *assistantwire.TrayTodo),
) []assistantwire.TrayTodo {
	if facts == nil {
		return nil
	}
	if len(facts) == 0 {
		return []assistantwire.TrayTodo{}
	}
	indices := selectProjectionIndices(facts, now)
	out := make([]assistantwire.TrayTodo, 0, len(indices))
	for _, i := range indices {
		var view *assistantwire.TodoSummary
		if i < len(views) {
			view = cloneTodoSummary(&views[i])
		}
		var wait *assistantwire.TodoWait
		if i < len(waits) && waits[i] != nil {
			wait = cloneTodoWait(waits[i])
		}
		var primary *assistantwire.TodoPrimaryWait
		if i < len(primaryWaits) && primaryWaits[i] != nil {
			primary = cloneTodoPrimaryWait(primaryWaits[i])
		}
		td := trayTodoFromFact(&facts[i], view, wait, primary)
		if extra != nil {
			extra(i, &td)
		}
		out = append(out, td)
	}
	return out
}

func cloneTodoSummary(src *assistantwire.TodoSummary) *assistantwire.TodoSummary {
	if src == nil {
		return nil
	}
	v := *src
	v.Since = v.Since.Round(0)
	v.NextChangeAt = v.NextChangeAt.Round(0)
	v.Inactive = v.Inactive.Round(0)
	if src.Line != nil {
		line := *src.Line
		if len(src.Line.Args) > 0 {
			line.Args = maps.Clone(src.Line.Args)
		} else {
			line.Args = nil
		}
		v.Line = &line
	}
	if src.Steps != nil {
		steps := *src.Steps
		v.Steps = &steps
	}
	if len(src.Asks) > 0 {
		v.Asks = make([]assistantwire.OwnerAsk, len(src.Asks))
		for i, a := range src.Asks {
			a.DefaultAt = a.DefaultAt.Round(0)
			if a.Run != nil {
				run := *a.Run
				a.Run = &run
			}
			if len(a.Options) > 0 {
				a.Options = make([]assistantwire.OwnerAskOption, len(a.Options))
				for j, o := range src.Asks[i].Options {
					if o.ExecutionPermission != nil {
						ep := *o.ExecutionPermission
						if len(ep.AllowedModes) > 0 {
							ep.AllowedModes = slices.Clone(ep.AllowedModes)
						} else {
							ep.AllowedModes = nil
						}
						o.ExecutionPermission = &ep
					}
					a.Options[j] = o
				}
			} else {
				a.Options = nil
			}
			v.Asks[i] = a
		}
	} else {
		v.Asks = nil
	}
	return &v
}

func cloneTodoWait(src *assistantwire.TodoWait) *assistantwire.TodoWait {
	if src == nil {
		return nil
	}
	w := *src
	w.WakeAt = w.WakeAt.Round(0)
	w.Until = w.Until.Round(0)
	w.Since = w.Since.Round(0)
	if len(src.PrBlockers) > 0 {
		w.PrBlockers = slices.Clone(src.PrBlockers)
	} else {
		w.PrBlockers = nil
	}
	if src.Contact != nil {
		c := *src.Contact
		c.SentAt = c.SentAt.Round(0)
		w.Contact = &c
	}
	if src.Watch != nil {
		wt := *src.Watch
		wt.ParkAt = wt.ParkAt.Round(0)
		if src.Watch.Observation != nil {
			obs := *src.Watch.Observation
			obs.CheckedAt = obs.CheckedAt.Round(0)
			if obs.Result != nil {
				r := *obs.Result
				obs.Result = &r
			}
			if obs.Failure != nil {
				fl := *obs.Failure
				obs.Failure = &fl
			}
			wt.Observation = &obs
		}
		w.Watch = &wt
	}
	return &w
}

func cloneTodoPrimaryWait(src *assistantwire.TodoPrimaryWait) *assistantwire.TodoPrimaryWait {
	if src == nil {
		return nil
	}
	pw := *src
	pw.TodoWait = *cloneTodoWait(&src.TodoWait)
	return &pw
}

func selectProjectionIndices(facts []projection.Facts, now time.Time) []int {
	if now.IsZero() {
		out := make([]int, len(facts))
		for i := range facts {
			out[i] = i
		}
		return out
	}
	cutoff := now.Add(-LiveWindow)
	byID := make(map[string]int, len(facts))
	dup := map[string]bool{}
	children := map[string][]int{}
	keep := make([]bool, len(facts))
	var queue []int
	enqueue := func(idx int) {
		if keep[idx] {
			return
		}
		keep[idx] = true
		queue = append(queue, idx)
	}
	for i := range facts {
		f := &facts[i]
		if prev, exists := byID[f.ID]; exists {
			dup[f.ID] = true
			enqueue(prev)
			enqueue(i)
		}
		byID[f.ID] = i
		if f.PartOf != "" && f.PartOf != f.ID {
			children[f.PartOf] = append(children[f.PartOf], i)
		}
		if !factClosedForGood(f) || f.DoneAt == nil || !f.DoneAt.Before(cutoff) || (f.Origin == "" && len(f.Agents) > 0) {
			enqueue(i)
		}
	}
	for head := 0; head < len(queue); head++ {
		i := queue[head]
		f := &facts[i]
		if f.PartOf != "" && f.PartOf != f.ID {
			if pIdx, ok := byID[f.PartOf]; ok {
				enqueue(pIdx)
			}
		}
		for _, dep := range f.After {
			if dIdx, ok := byID[dep]; ok {
				enqueue(dIdx)
			}
		}
		if !factClosedForGood(f) || f.DoneAt == nil || !f.DoneAt.Before(cutoff) {
			for _, cIdx := range children[f.ID] {
				enqueue(cIdx)
			}
		}
	}
	out := make([]int, 0, len(queue))
	for i, ok := range keep {
		if ok || dup[facts[i].ID] {
			out = append(out, i)
		}
	}
	return out
}

func derefTime(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.Round(0)
}

func trayTodoFromFact(
	f *projection.Facts,
	view *assistantwire.TodoSummary,
	wait *assistantwire.TodoWait,
	primary *assistantwire.TodoPrimaryWait,
) assistantwire.TrayTodo {
	td := assistantwire.TrayTodo{
		ID:                   wireids.TodoID(f.ID),
		Title:                f.Title,
		Kind:                 assistantwire.TrayTodoKind(f.Kind),
		Origin:               f.Origin,
		DirectionID:          wireids.ConversationID(f.DirectionID),
		EffectiveDirectionID: wireids.ConversationID(f.EffectiveDirectionID),
		PlanID:               assistantwire.TrayPlanID(f.PlanID),
		PartOf:               wireids.TodoID(f.PartOf),
		CreatedAt:            f.CreatedAt.Round(0),
		UpdatedAt:            f.UpdatedAt.Round(0),
		DoneAt:               derefTime(f.DoneAt),
		DoneBy:               f.DoneBy,
		CancelledAt:          derefTime(f.CancelledAt),
		ReopenedAt:           derefTime(f.ReopenedAt),
		SeenAt:               derefTime(f.SeenAt),
		RestoredAt:           derefTime(f.RestoredAt),
		SomedayUntil:         derefTime(f.SomedayUntil),
		DueAt:                derefTime(f.DueAt),
		DueDate:              f.DueDate,
		StartError:           assistantwire.TrayStartError(f.StartError),
		Quiet:                f.Quiet,
		PRURL:                f.PRURL,
		Wait:                 wait,
		PrimaryWait:          primary,
		View:                 view,
	}
	if len(f.After) > 0 {
		td.After = slices.Clone(f.After)
	}
	if (view == nil || view.Phase != assistantwire.TodoPhaseDone) && len(f.ActiveBlockers) > 0 {
		td.ActiveBlockers = slices.Clone(f.ActiveBlockers)
	}
	if len(f.Agents) > 0 {
		td.Agents = make([]assistantwire.TrayAgent, len(f.Agents))
		for i, a := range f.Agents {
			td.Agents[i] = assistantwire.TrayAgent{
				MachineID:   wireids.MachineID(a.MachineID),
				SessionID:   wireids.SessionID(a.SessionID),
				ReleasedAt:  derefTime(a.ReleasedAt),
				DismissedAt: derefTime(a.DismissedAt),
				StartError:  assistantwire.TrayStartError(a.StartError),
			}
		}
	} else if f.Agents != nil {
		td.Agents = []assistantwire.TrayAgent{}
	}
	if sv := f.Supervision; sv != nil {
		sup := &assistantwire.TraySupervision{
			Supervisor: sv.Supervisor,
			State:      assistantwire.TrayReviewState(sv.State),
			UpdatedAt:  sv.UpdatedAt.Round(0),
		}
		if sv.Parked != nil {
			parked := &assistantwire.TrayParked{}
			if ev := sv.Parked.Evidence; ev != nil {
				parked.Evidence = &assistantwire.TrayParkEvidence{
					Kind:          assistantwire.TrayParkEvidenceKind(ev.Kind),
					InteractionID: wireids.InteractionID(ev.InteractionID),
				}
			}
			sup.Parked = parked
		}
		if sv.Reviews != nil {
			sup.Reviews = make([]assistantwire.TrayReview, len(sv.Reviews))
			for i, r := range sv.Reviews {
				sup.Reviews[i] = assistantwire.TrayReview{At: r.At.Round(0), Verdict: r.Verdict}
			}
		}
		if sv.Progress != nil {
			sup.Progress = &assistantwire.TrayProgress{At: sv.Progress.At.Round(0)}
		}
		td.Supervision = sup
	}
	if a := f.Ask; a != nil {
		td.Ask = &assistantwire.TrayAsk{
			Verdict:     a.Verdict,
			AskedAt:     a.AskedAt.Round(0),
			Outcome:     a.Outcome,
			ForBriefing: a.ForBriefing,
		}
	}
	if r := f.DecisionReview; r != nil {
		td.DecisionReview = &assistantwire.TrayDecisionReview{
			DismissalID: assistantwire.TrayDismissalID(r.DismissalID),
			ReviewAt:    r.ReviewAt.Round(0),
		}
	}
	if !f.DecisionLaterUntil.IsZero() {
		td.DecisionLater = &assistantwire.TodoDecisionLater{LaterUntil: f.DecisionLaterUntil.Round(0)}
	}
	if d := f.Delivery; d != nil {
		td.Delivery = &assistantwire.TrayDelivery{
			State: assistantwire.TrayDeliveryState(d.State),
			At:    d.At.Round(0),
		}
	}
	if p := f.PRStatus; p != nil {
		td.PRStatus = &assistantwire.TrayPR{
			URL:       p.URL,
			State:     assistantwire.TrayPRState(p.State),
			Draft:     p.Draft,
			CheckedAt: p.CheckedAt.Round(0),
		}
	}
	if len(f.OtherPRs) > 0 {
		td.OtherPRs = make([]assistantwire.TrayPR, len(f.OtherPRs))
		for i, p := range f.OtherPRs {
			td.OtherPRs[i] = assistantwire.TrayPR{
				URL:       p.URL,
				State:     assistantwire.TrayPRState(p.State),
				Draft:     p.Draft,
				CheckedAt: p.CheckedAt.Round(0),
			}
		}
	}
	return td
}

// CloneQuestions deep-copies ask questions and their option slices so cached tray rows never alias caller slices.
func CloneQuestions(src []proto.Question) []proto.Question {
	if len(src) == 0 {
		return nil
	}
	out := make([]proto.Question, len(src))
	for i, q := range src {
		q.Options = slices.Clone(q.Options)
		out[i] = q
	}
	return out
}

// ApplyWireDetails attaches wire-typed listed-row fields that projection.Facts does not carry directly.
func ApplyWireDetails(
	dst *assistantwire.TrayTodo,
	itemType, audience string,
	prereqBlockers []string,
	decisionLater *assistantwire.TodoDecisionLater,
	repoGate *assistantwire.RepoGate,
	childSummary *assistantwire.TodoChildSummary,
) {
	dst.ItemType = assistantwire.TrayItemType(itemType)
	dst.Audience = audience
	// listedTodo tags PrerequisiteBlockers with omitzero: Go's omitzero omits only nil slices, keeping non-nil empty []string{}.
	dst.PrerequisiteBlockers = slices.Clone(prereqBlockers)
	if decisionLater != nil {
		dst.DecisionLater = &assistantwire.TodoDecisionLater{
			RoundAt:    decisionLater.RoundAt.Round(0),
			LaterUntil: decisionLater.LaterUntil.Round(0),
			Receipt:    decisionLater.Receipt,
		}
	}
	if repoGate != nil {
		v := *repoGate
		dst.RepoGate = &v
	}
	if childSummary != nil {
		dst.ChildSummary = &assistantwire.TrayChildSummary{Working: childSummary.Working}
	}
}
