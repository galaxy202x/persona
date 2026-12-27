package journey

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// PendingDecision adapts the manager's complete public ask DTO, retaining forms and sanitized visual evidence. A
// conclusion that says the work cannot be done stays answerable until the owner acknowledges or declines it.
func PendingDecision(input any) *assistantwire.TodoStoryPendingDecision {
	raw, err := json.Marshal(input)
	if err != nil {
		return nil
	}
	var ask struct {
		assistantwire.TodoDecisionAsk
		Questions      []proto.Question                       `json:"questions"`
		VisualEvidence *assistantwire.TodoStoryVisualEvidence `json:"visual_evidence"`
	}
	if json.Unmarshal(raw, &ask) != nil || ask.Outcome != "decide" && ask.Outcome != "cannot" || ask.AskedAt.IsZero() {
		return nil
	}
	return &assistantwire.TodoStoryPendingDecision{
		AskID: assistantwire.TodoAskID(projection.DecisionAskID(ask.AskedAt)), AskedAt: ask.AskedAt,
		Ask: ask.TodoDecisionAsk, Questions: ask.Questions, VisualEvidence: ask.VisualEvidence,
	}
}

func buildStory(in Input, projected assistantwire.TodoJourney) *assistantwire.TodoStory {
	t := in.Todo
	taskEvidence := []assistantwire.TodoStoryEvidence{storyTaskEvidence(t.ID)}
	out := &assistantwire.TodoStory{
		Task: assistantwire.TodoStoryTask{
			ID: t.ID, Title: t.Title, TitleKnown: strings.TrimSpace(t.Title) != "", Category: t.TodoCategoryAssignment,
			CategoryKnown: t.CategoryKnown, StateRevision: t.StateRevision, Evidence: taskEvidence,
		},
		Goal:                 storyGoal(t),
		Origin:               storyOrigin(t),
		Current:              storyCurrent(t, taskEvidence),
		NextAction:           assistantwire.TodoStoryNextAction{TodoJourneyNextAction: projected.NextAction, Evidence: storyActionEvidence(in, projected)},
		LatestChange:         latestStoryChange(in, projected.Events),
		BlockersKnown:        in.Blockers != nil,
		PendingDecisionKnown: in.PendingDecisionKnown,
		PriorDecisionsKnown:  in.Decisions != nil,
		HistoryLimits:        slices.Clone(projected.HistoryLimits),
		Criteria:             []assistantwire.TodoStoryCriterion{},
		Blockers:             []assistantwire.TodoStoryBlocker{},
		PriorDecisions:       []assistantwire.TodoStoryDecision{},
		RelationsKnown:       !projected.Graph.Truncated,
		RelationsTruncated:   projected.Graph.Truncated,
	}
	out.CriteriaKnown, out.Criteria = storyCriteria(t)
	out.Blockers = storyBlockers(in.Blockers)
	out.PriorDecisions = storyDecisions(in.Decisions)
	out.Relations = storyRelations(t, projected.Graph, out.PriorDecisions, out.Criteria)
	if pendingDecisionApplies(in) {
		pending := *in.PendingDecision
		pending.Evidence = []assistantwire.TodoStoryEvidence{{Kind: assistantwire.TodoStoryEvidenceAsk, Ref: string(pending.AskID)}}
		out.PendingDecision = &pending
	}
	if t.Brief != nil && t.Brief.Reconstructed {
		out.HistoryLimits = append(out.HistoryLimits, assistantwire.TodoJourneyHistoryBriefReconstructed)
	}
	if !out.BlockersKnown {
		out.HistoryLimits = append(out.HistoryLimits, assistantwire.TodoJourneyHistoryBlockersUnavailable)
	}
	if !out.PriorDecisionsKnown {
		out.HistoryLimits = append(out.HistoryLimits, assistantwire.TodoJourneyHistoryDecisionsUnavailable)
	}
	if !out.PendingDecisionKnown {
		out.HistoryLimits = append(out.HistoryLimits, assistantwire.TodoJourneyHistoryPendingUnavailable)
	}
	if out.RelationsTruncated {
		out.HistoryLimits = append(out.HistoryLimits, assistantwire.TodoJourneyHistoryTopologyTruncated)
	}
	out.SourceRevision = storySourceRevision(out)
	out.AsOf = in.Now.UTC()
	return out
}

// pendingDecisionApplies says whether the projection shows in.PendingDecision as the Story's answerable round. Open
// tasks keep the existing rule. A "cannot" conclusion is written only after the supervisor's accepted review has closed
// the to-do, so a closed task keeps that round while the host still reads it as waiting; a stale round from before the
// latest reopen, a cancelled task and a plain closed task never show a pending decision.
func pendingDecisionApplies(in Input) bool {
	pending, t := in.PendingDecision, in.Todo
	if pending == nil {
		return false
	}
	if !t.ReopenedAt.IsZero() && pending.AskedAt.Before(t.ReopenedAt) {
		return false
	}
	if taskOpen(t) {
		return true
	}
	return pending.Ask.Outcome == "cannot" && in.AskWaiting && t.CancelledAt.IsZero() && t.DoneBy != "cancelled"
}

// closedCannotWaiting says a closed task still has an unanswered cannot conclusion waiting for the owner. It reads the
// host's wait facts (AskWaiting and AskWaitingCannot), never withheld PendingDecision details, so full, scoped and
// extension reads agree on the next action; a stale round from before the latest reopen, a cancelled task and a plain
// closed task never match.
func closedCannotWaiting(in Input) bool {
	t := in.Todo
	if taskOpen(t) || !in.AskWaiting || !t.CancelledAt.IsZero() || t.DoneBy == "cancelled" {
		return false
	}
	askedAt := in.AskAskedAt
	if in.PendingDecision != nil {
		askedAt = in.PendingDecision.AskedAt
	}
	if !t.ReopenedAt.IsZero() && (askedAt.IsZero() || askedAt.Before(t.ReopenedAt)) {
		return false
	}
	if in.AskWaitingCannot {
		return true
	}
	return in.PendingDecision != nil && in.PendingDecision.Ask.Outcome == "cannot"
}

func storyBriefRef(t Todo) string {
	if t.Brief != nil && t.Brief.ID != "" {
		return "brief:" + string(t.Brief.ID)
	}
	return "todo:" + string(t.ID) + "/brief"
}

func storyGoal(t Todo) assistantwire.TodoStoryText {
	out := assistantwire.TodoStoryText{Evidence: []assistantwire.TodoStoryEvidence{}}
	if t.Brief == nil || strings.TrimSpace(t.Brief.Goal) == "" {
		return out
	}
	out.Text, out.Known = t.Brief.Goal, true
	out.Evidence = append(out.Evidence, assistantwire.TodoStoryEvidence{Kind: assistantwire.TodoStoryEvidenceBrief, Ref: storyBriefRef(t)})
	return out
}

func storyOrigin(t Todo) assistantwire.TodoStoryOrigin {
	out := assistantwire.TodoStoryOrigin{PlanID: t.PlanID, Evidence: []assistantwire.TodoStoryEvidence{}}
	if t.Origin != "" {
		out.ConversationID = assistantwire.TodoJourneyID(t.Origin)
	} else {
		out.ConversationID = t.ConversationID
	}
	if out.ConversationID != "" || out.PlanID != "" {
		out.Known = true
		out.Evidence = append(out.Evidence, assistantwire.TodoStoryEvidence{Kind: assistantwire.TodoStoryEvidenceTask, Ref: "todo:" + string(t.ID)})
	}
	if out.PlanID != "" {
		out.Evidence = append(out.Evidence, assistantwire.TodoStoryEvidence{Kind: assistantwire.TodoStoryEvidencePlan, Ref: "plan:" + string(out.PlanID)})
	}
	brief := t.Brief
	if brief == nil {
		return out
	}
	out.BriefID, out.StartedBy, out.Trigger, out.Reason = brief.ID, brief.StartedBy, brief.Trigger, brief.Reason
	out.Evidence = appendStoryEvidence(out.Evidence, assistantwire.TodoStoryEvidence{Kind: assistantwire.TodoStoryEvidenceBrief, Ref: storyBriefRef(t)})
	if out.ConversationID == "" {
		out.ConversationID = assistantwire.TodoJourneyID(brief.Conversation)
	}
	if brief.Request != nil {
		out.Request = &assistantwire.TodoStoryRequest{
			Text: brief.Request.Text, At: brief.Request.At.UTC(), Conversation: brief.Request.Conversation,
			MessageID: brief.Request.MessageID, Truncated: brief.Request.Truncated, Part: brief.Request.Part,
		}
	}
	if out.StartedBy != "" && out.StartedBy != "unknown" || out.Trigger != "" || out.Reason != "" || out.ConversationID != "" || out.Request != nil {
		out.Known = true
	}
	return out
}

func storyCriteria(t Todo) (bool, []assistantwire.TodoStoryCriterion) {
	brief, supervision := t.Brief, t.Supervision
	known := supervision != nil && (supervision.DoneWhen != nil || supervision.Criteria != nil) || brief != nil && (brief.Criteria != nil || brief.DoneWhen != nil)
	var texts []string
	fromBrief := false
	if brief != nil {
		texts = brief.Criteria
		if texts == nil {
			texts = brief.DoneWhen
		}
		fromBrief = texts != nil
	}
	if texts == nil && supervision != nil {
		texts = supervision.DoneWhen
		if texts == nil {
			for _, criterion := range supervision.Criteria {
				texts = append(texts, criterion.Criterion)
			}
		}
	}
	current := map[string]assistantwire.TodoJourneyCriterion{}
	if supervision != nil {
		for _, criterion := range supervision.Criteria {
			proofAt := criterion.EvidenceAt
			if proofAt.IsZero() {
				proofAt = criterion.At
			}
			if !t.ReopenedAt.IsZero() && (proofAt.IsZero() || !proofAt.After(t.ReopenedAt)) {
				continue
			}
			current[criterion.Criterion] = criterion
		}
	}
	result := map[string]assistantwire.TodoJourneyBriefCriterion{}
	var resultAt time.Time
	var resultBy string
	ownedResult := storyOwnedBriefResult(t)
	if ownedResult != nil && (t.ReopenedAt.IsZero() || ownedResult.At.After(t.ReopenedAt)) {
		resultAt, resultBy = ownedResult.At, ownedResult.By
		for _, criterion := range ownedResult.Criteria {
			result[criterion.Criterion] = criterion
		}
	}
	out := make([]assistantwire.TodoStoryCriterion, 0, len(texts))
	for i, text := range texts {
		item := assistantwire.TodoStoryCriterion{Criterion: text, State: assistantwire.TodoStoryCriterionUnknown, Verification: assistantwire.TodoStoryVerificationUnknown,
			Evidence: []assistantwire.TodoStoryEvidence{{Kind: assistantwire.TodoStoryEvidenceCriterion, Ref: storyCriterionRef(t, i, fromBrief)}}}
		if criterion, ok := current[text]; ok {
			item.State, item.EvidenceText, item.By = storyCriterionState(criterion.State), criterion.Evidence, criterion.By
			item.Artifacts = slices.Clone(criterion.Artifacts)
			item.At = criterion.At.UTC()
			item.Verification = CriterionVerification(item.State, item.By, criterion.Artifacts)
		} else if criterion, ok := result[text]; ok {
			item.State, item.EvidenceText, item.By, item.At = storyCriterionState(criterion.State), criterion.Evidence, resultBy, resultAt.UTC()
			item.Change, item.ChangedAt = criterion.Change, criterion.ChangedAt.UTC()
			item.Verification = storyCriterionVerification(item.State, item.By, true)
		}
		out = append(out, item)
	}
	currentTexts := map[string]bool{}
	for _, text := range texts {
		currentTexts[text] = true
	}
	dropped := map[string]bool{}
	appendDropped := func(criterion string, change string, at time.Time, evidence assistantwire.TodoStoryEvidence) {
		if currentTexts[criterion] || dropped[criterion] {
			return
		}
		dropped[criterion] = true
		out = append(out, assistantwire.TodoStoryCriterion{Criterion: criterion, State: assistantwire.TodoStoryCriterionDropped,
			Verification: assistantwire.TodoStoryVerificationRecorded, Change: change, ChangedAt: at.UTC(),
			Evidence: []assistantwire.TodoStoryEvidence{{Kind: assistantwire.TodoStoryEvidenceCriterion, Ref: storyCriterionRef(t, len(out), true)}, evidence}})
	}
	if brief != nil {
		for i, entry := range brief.Log {
			if entry.Kind != assistantwire.TodoJourneyBriefEventScope {
				continue
			}
			for _, criterion := range entry.Dropped {
				appendDropped(criterion, entry.Change, entry.At, assistantwire.TodoStoryEvidence{Kind: assistantwire.TodoStoryEvidenceBrief,
					Ref: fmt.Sprintf("%s/log:%06d", storyBriefRef(t), i)})
			}
		}
	}
	if ownedResult != nil {
		for _, criterion := range ownedResult.Criteria {
			if criterion.State == assistantwire.TodoStoryCriterionDropped {
				appendDropped(criterion.Criterion, criterion.Change, criterion.ChangedAt, assistantwire.TodoStoryEvidence{Kind: assistantwire.TodoStoryEvidenceBrief, Ref: storyBriefRef(t) + "/result"})
			}
		}
	}
	return known || len(out) > 0, out
}

// storyOwnedBriefResult rejects another continuation's result; an empty owner is a legacy same-task result.
func storyOwnedBriefResult(t Todo) *assistantwire.TodoJourneyBriefResult {
	if t.Brief == nil || t.Brief.Result == nil || t.Brief.Result.Todo != "" && t.Brief.Result.Todo != t.ID {
		return nil
	}
	return t.Brief.Result
}

func storyCriterionRef(t Todo, index int, fromBrief bool) string {
	if fromBrief {
		return fmt.Sprintf("%s/criterion:%06d", storyBriefRef(t), index)
	}
	return fmt.Sprintf("todo:%s/criterion:%06d", t.ID, index)
}

func storyCriterionState(state assistantwire.TodoStoryCriterionState) assistantwire.TodoStoryCriterionState {
	if strings.TrimSpace(string(state)) == "" {
		return assistantwire.TodoStoryCriterionUnknown
	}
	return state
}

// CriterionVerification classifies a ledger claim for both the task list and Journey.
// A deployment artifact can corroborate a deployment, never an entire acceptance criterion.
func CriterionVerification(state assistantwire.TodoStoryCriterionState, by string, artifacts []assistantwire.CriterionArtifact) assistantwire.TodoStoryVerification {
	v := storyCriterionVerification(state, by, false)
	if state == assistantwire.TodoStoryCriterionMet && v == assistantwire.TodoStoryVerificationVerified {
		for _, artifact := range artifacts {
			if artifact.Stale || artifact.ObservedState == assistantwire.CriterionObservedStateNotIn {
				return assistantwire.TodoStoryVerificationUnknown
			}
		}
	}
	return v
}

func storyCriterionVerification(state assistantwire.TodoStoryCriterionState, by string, briefResult bool) assistantwire.TodoStoryVerification {
	switch state {
	case "", assistantwire.TodoStoryCriterionUnknown, assistantwire.TodoStoryCriterionPending, assistantwire.TodoStoryCriterionUnchecked:
		return assistantwire.TodoStoryVerificationUnknown
	case assistantwire.TodoStoryCriterionDropped:
		return assistantwire.TodoStoryVerificationRecorded
	}
	if by == "judge" || by == "owner" || strings.HasPrefix(by, "supervisor:") || briefResult && by == "" {
		return assistantwire.TodoStoryVerificationVerified
	}
	if by == "" {
		return assistantwire.TodoStoryVerificationUnknown
	}
	return assistantwire.TodoStoryVerificationReported
}

func storyCurrent(t Todo, evidence []assistantwire.TodoStoryEvidence) assistantwire.TodoStorySituation {
	out := assistantwire.TodoStorySituation{Status: todoStatus(t), LifecycleState: t.LifecycleState, Phase: t.Phase,
		DeliveryState: assistantwire.TodoStoryDeliveryUnknown, Evidence: slices.Clone(evidence)}
	if t.Delivery != nil && strings.TrimSpace(string(t.Delivery.State)) != "" {
		if !t.ReopenedAt.IsZero() && taskOpen(t) && (t.Delivery.At.IsZero() || !t.Delivery.At.After(t.ReopenedAt)) {
			return out
		}
		out.DeliveryState, out.DeliveryAt = t.Delivery.State, t.Delivery.At.UTC()
		out.Evidence = appendStoryEvidence(out.Evidence, assistantwire.TodoStoryEvidence{Kind: assistantwire.TodoStoryEvidenceTask, Ref: "todo:" + string(t.ID) + "/delivery"})
	}
	return out
}

func storyActionEvidence(in Input, projected assistantwire.TodoJourney) []assistantwire.TodoStoryEvidence {
	out := []assistantwire.TodoStoryEvidence{storyTaskEvidence(in.Todo.ID)}
	action := projected.NextAction
	if action.Action == assistantwire.TodoJourneyActionAnswerDecision && pendingDecisionApplies(in) {
		out = appendStoryEvidence(out, assistantwire.TodoStoryEvidence{Kind: assistantwire.TodoStoryEvidenceAsk, Ref: string(in.PendingDecision.AskID)})
	}
	if action.Action == assistantwire.TodoJourneyActionUnblock && action.Ref != "" {
		out = appendStoryEvidence(out, assistantwire.TodoStoryEvidence{Kind: assistantwire.TodoStoryEvidenceBlocker, Ref: "blocker:" + action.Ref})
	}
	if action.Action == assistantwire.TodoJourneyActionMonitorRunning {
		agents := slices.Clone(in.Todo.Agents)
		slices.SortFunc(agents, func(a, b Agent) int {
			return strings.Compare(agentRef(string(a.MachineID), string(a.SessionID)), agentRef(string(b.MachineID), string(b.SessionID)))
		})
		for _, agent := range agents {
			if agent.ObservedActive && agent.ReleasedAt.IsZero() && agent.DismissedAt.IsZero() && strings.TrimSpace(string(agent.StartError)) == "" {
				out = appendStoryEvidence(out, assistantwire.TodoStoryEvidence{Kind: assistantwire.TodoStoryEvidenceSession,
					Ref: "session:" + agentRef(string(agent.MachineID), string(agent.SessionID)), DeepLink: sessionDeepLink(string(agent.MachineID), string(agent.SessionID))})
			}
		}
	}
	for i := len(projected.Events) - 1; i >= 0; i-- {
		event := projected.Events[i]
		matches := action.Action == assistantwire.TodoJourneyActionVerifyWork && event.Code == assistantwire.TodoJourneyEventReviewAccepted ||
			action.Reason == assistantwire.TodoJourneyReasonStartFailed && event.Code == assistantwire.TodoJourneyEventStartError ||
			action.Action == assistantwire.TodoJourneyActionClosed && (event.Code == assistantwire.TodoJourneyEventCompleted || event.Code == assistantwire.TodoJourneyEventCancelled)
		if matches {
			out = appendStoryEvidence(out, storyEventEvidence(event))
			break
		}
	}
	return out
}

func latestStoryChange(in Input, events []assistantwire.TodoJourneyEvent) *assistantwire.TodoStoryChange {
	var latest *assistantwire.TodoStoryChange
	for _, event := range events {
		switch event.Code {
		case assistantwire.TodoJourneyEventCreated, assistantwire.TodoJourneyEventSeen, assistantwire.TodoJourneyEventLifecycleObserved:
			continue
		}
		latest = preferStoryChange(latest, &assistantwire.TodoStoryChange{EventID: event.ID, Code: event.Code, At: event.At,
			Params: event.Params, Verification: storyEventVerification(event), Evidence: []assistantwire.TodoStoryEvidence{storyEventEvidence(event)}})
	}
	if brief := in.Todo.Brief; brief != nil {
		for i, entry := range brief.Log {
			if entry.Kind != assistantwire.TodoJourneyBriefEventScope || entry.At.IsZero() {
				continue
			}
			ref := fmt.Sprintf("%s/log:%06d", storyBriefRef(in.Todo), i)
			latest = preferStoryChange(latest, &assistantwire.TodoStoryChange{EventID: assistantwire.TodoJourneyEventID(ref),
				Code: assistantwire.TodoJourneyEventBriefScopeChanged, At: entry.At.UTC(),
				Params: assistantwire.TodoJourneyEventParams{Note: entry.Change, Reason: entry.Why, DoneBy: entry.By}, Verification: assistantwire.TodoStoryVerificationRecorded,
				Evidence: []assistantwire.TodoStoryEvidence{{Kind: assistantwire.TodoStoryEvidenceBrief, Ref: ref}}})
		}
		if result := storyOwnedBriefResult(in.Todo); result != nil && !result.At.IsZero() {
			ref := storyBriefRef(in.Todo) + "/result"
			latest = preferStoryChange(latest, &assistantwire.TodoStoryChange{EventID: assistantwire.TodoJourneyEventID(ref),
				Code: assistantwire.TodoJourneyEventBriefResultRecorded, At: result.At.UTC(), Params: assistantwire.TodoJourneyEventParams{Verdict: result.Verdict},
				Verification: storyCriterionVerification(assistantwire.TodoStoryCriterionMet, result.By, true),
				Evidence:     []assistantwire.TodoStoryEvidence{{Kind: assistantwire.TodoStoryEvidenceBrief, Ref: ref}}})
		}
	}
	if pending := in.PendingDecision; pendingDecisionApplies(in) && !pending.AskedAt.IsZero() {
		latest = preferStoryChange(latest, &assistantwire.TodoStoryChange{EventID: assistantwire.TodoJourneyEventID(pending.AskID),
			Code: assistantwire.TodoJourneyEventDecisionAsked, At: pending.AskedAt.UTC(),
			Params:       assistantwire.TodoJourneyEventParams{Question: pending.Ask.Question, Note: pending.Ask.Headline, Reason: pending.Ask.WhyOwner},
			Verification: assistantwire.TodoStoryVerificationRecorded,
			Evidence:     []assistantwire.TodoStoryEvidence{{Kind: assistantwire.TodoStoryEvidenceAsk, Ref: string(pending.AskID)}}})
	}
	if supervision := in.Todo.Supervision; supervision != nil && supervision.Progress != nil && !supervision.Progress.At.IsZero() {
		report := supervision.Progress
		evidence := []assistantwire.TodoStoryEvidence{{Kind: assistantwire.TodoStoryEvidenceAgentReport, Ref: "todo:" + string(in.Todo.ID) + "/supervision/progress"}}
		artifacts := slices.Clone(report.Evidence)
		slices.Sort(artifacts)
		for _, artifact := range artifacts {
			if strings.TrimSpace(artifact) == "" {
				continue
			}
			evidence = appendStoryEvidence(evidence, assistantwire.TodoStoryEvidence{Kind: assistantwire.TodoStoryEvidenceAgentArtifact, Ref: artifact, URL: safeURL(artifact)})
		}
		latest = preferStoryChange(latest, &assistantwire.TodoStoryChange{Code: assistantwire.TodoJourneyEventAgentProgress, At: report.At.UTC(),
			Text: report.Text, Verification: assistantwire.TodoStoryVerificationReported, Evidence: evidence})
	}
	return latest
}

func preferStoryChange(current, candidate *assistantwire.TodoStoryChange) *assistantwire.TodoStoryChange {
	if candidate == nil {
		return current
	}
	if current == nil || candidate.At.After(current.At) || candidate.At.Equal(current.At) && candidate.EventID >= current.EventID {
		return candidate
	}
	return current
}

func storyEventVerification(event assistantwire.TodoJourneyEvent) assistantwire.TodoStoryVerification {
	switch event.Code {
	case assistantwire.TodoJourneyEventReviewAccepted:
		return assistantwire.TodoStoryVerificationVerified
	case assistantwire.TodoJourneyEventPRObserved, assistantwire.TodoJourneyEventPRMerged, assistantwire.TodoJourneyEventPRConflict:
		return assistantwire.TodoStoryVerificationObserved
	case assistantwire.TodoJourneyEventDecisionRecorded:
		if slices.Contains([]string{"agent", "outcome", "reported"}, event.Params.Source) {
			return assistantwire.TodoStoryVerificationReported
		}
	}
	return assistantwire.TodoStoryVerificationRecorded
}

func storyEventEvidence(event assistantwire.TodoJourneyEvent) assistantwire.TodoStoryEvidence {
	return assistantwire.TodoStoryEvidence{Kind: assistantwire.TodoStoryEvidenceJourneyEvent, Ref: string(event.ID), URL: event.URL, DeepLink: event.DeepLink}
}

func storyBlockers(rows []Blocker) []assistantwire.TodoStoryBlocker {
	out := make([]assistantwire.TodoStoryBlocker, 0, len(rows))
	for _, row := range rows {
		if row.State != "active" {
			continue
		}
		out = append(out, assistantwire.TodoStoryBlocker{ID: row.ID, Kind: row.Kind, TargetRef: row.TargetRef, State: row.State,
			Attempts: row.Attempts, CreatedAt: row.CreatedAt.UTC(), UpdatedAt: row.UpdatedAt.UTC(),
			Evidence: []assistantwire.TodoStoryEvidence{{Kind: assistantwire.TodoStoryEvidenceBlocker, Ref: "blocker:" + string(row.ID), URL: safeURL(row.TargetRef)}}})
	}
	slices.SortFunc(out, func(a, b assistantwire.TodoStoryBlocker) int {
		return cmp.Or(firstTime(a.CreatedAt, a.UpdatedAt).Compare(firstTime(b.CreatedAt, b.UpdatedAt)), strings.Compare(string(a.ID), string(b.ID)))
	})
	return out
}

func storyDecisions(rows []Decision) []assistantwire.TodoStoryDecision {
	out := make([]assistantwire.TodoStoryDecision, 0, len(rows))
	for _, row := range rows {
		source := strings.TrimSpace(row.Source)
		if source == "" {
			source = "manual"
		}
		verification := assistantwire.TodoStoryVerificationRecorded
		if slices.Contains([]string{"agent", "outcome", "reported"}, source) {
			verification = assistantwire.TodoStoryVerificationReported
		}
		out = append(out, assistantwire.TodoStoryDecision{ID: row.ID, Question: row.Question, Choice: row.Choice, Reason: row.Reason,
			Source: source, SourceMachine: row.SourceMachine, SourceSession: row.SourceSession, SourceMessage: row.SourceMessage,
			AskID: row.AskID, SupersedesID: row.SupersedesID, SupersededBy: row.SupersededBy, InEffect: row.SupersededBy == "",
			GrantsExecute: row.GrantsExecute, ExecutionMode: row.ExecutionMode, DropsFindings: slices.Clone(row.DropsFindings), CreatedAt: row.CreatedAt.UTC(),
			Verification: verification, Evidence: []assistantwire.TodoStoryEvidence{{Kind: assistantwire.TodoStoryEvidenceDecision, Ref: "decision:" + string(row.ID)}}})
	}
	slices.SortFunc(out, func(a, b assistantwire.TodoStoryDecision) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(string(a.ID), string(b.ID)))
	})
	return out
}

func storyRelations(t Todo, graph assistantwire.TodoJourneyGraph, decisions []assistantwire.TodoStoryDecision, criteria []assistantwire.TodoStoryCriterion) []assistantwire.TodoStoryRelation {
	out := []assistantwire.TodoStoryRelation{}
	currentID := assistantwire.TodoJourneyNodeID("todo:" + string(t.ID))
	if t.PlanID != "" {
		out = append(out, assistantwire.TodoStoryRelation{From: assistantwire.TodoJourneyNodeID("plan:" + string(t.PlanID)), To: currentID,
			Relation: assistantwire.TodoJourneyRelationPlanOrigin, Evidence: []assistantwire.TodoStoryEvidence{
				{Kind: assistantwire.TodoStoryEvidencePlan, Ref: "plan:" + string(t.PlanID)}, {Kind: assistantwire.TodoStoryEvidenceTask, Ref: string(currentID)},
			}})
	}
	nodes := make(map[assistantwire.TodoJourneyNodeID]assistantwire.TodoJourneyNode, len(graph.Nodes))
	for _, node := range graph.Nodes {
		nodes[node.ID] = node
	}
	for _, edge := range graph.Edges {
		evidence := []assistantwire.TodoStoryEvidence{}
		for _, id := range []assistantwire.TodoJourneyNodeID{edge.From, edge.To} {
			if node, ok := nodes[id]; ok {
				evidence = appendStoryEvidence(evidence, storyNodeEvidence(node))
			}
		}
		out = append(out, assistantwire.TodoStoryRelation{From: edge.From, To: edge.To, Relation: edge.Relation, Evidence: evidence})
	}
	// Decision and criterion records belong to this task. These explicit record links let clients
	// draw real causal context instead of inventing edges between prose labels.
	for _, decision := range decisions {
		ref := "decision:" + string(decision.ID)
		out = append(out, assistantwire.TodoStoryRelation{From: currentID, To: assistantwire.TodoJourneyNodeID(ref),
			Relation: assistantwire.TodoJourneyRelationDecision, Evidence: []assistantwire.TodoStoryEvidence{
				storyTaskEvidence(t.ID), {Kind: assistantwire.TodoStoryEvidenceDecision, Ref: ref},
			}})
	}
	for _, criterion := range criteria {
		for _, evidence := range criterion.Evidence {
			if evidence.Kind != assistantwire.TodoStoryEvidenceCriterion || evidence.Ref == "" {
				continue
			}
			out = append(out, assistantwire.TodoStoryRelation{From: currentID, To: assistantwire.TodoJourneyNodeID(evidence.Ref),
				Relation: assistantwire.TodoJourneyRelationCriterion, Evidence: []assistantwire.TodoStoryEvidence{storyTaskEvidence(t.ID), evidence}})
			break
		}
	}
	return out
}

func storyNodeEvidence(node assistantwire.TodoJourneyNode) assistantwire.TodoStoryEvidence {
	kind := assistantwire.TodoStoryEvidenceTask
	switch node.Kind {
	case assistantwire.TodoJourneyNodeConversation:
		kind = assistantwire.TodoStoryEvidenceConversation
	case assistantwire.TodoJourneyNodePR:
		kind = assistantwire.TodoStoryEvidencePR
	case assistantwire.TodoJourneyNodeSession:
		kind = assistantwire.TodoStoryEvidenceSession
	}
	return assistantwire.TodoStoryEvidence{Kind: kind, Ref: string(node.ID), URL: safeURL(node.DeepLink), DeepLink: node.DeepLink}
}

func appendStoryEvidence(items []assistantwire.TodoStoryEvidence, item assistantwire.TodoStoryEvidence) []assistantwire.TodoStoryEvidence {
	if slices.ContainsFunc(items, func(existing assistantwire.TodoStoryEvidence) bool {
		return existing.Kind == item.Kind && existing.Ref == item.Ref
	}) {
		return items
	}
	return append(items, item)
}

func storyTaskEvidence(id assistantwire.TodoJourneyID) assistantwire.TodoStoryEvidence {
	return assistantwire.TodoStoryEvidence{Kind: assistantwire.TodoStoryEvidenceTask, Ref: "todo:" + string(id), DeepLink: "/todos/" + url.PathEscape(string(id))}
}

func storySourceRevision(story *assistantwire.TodoStory) string {
	snapshot := *story
	snapshot.AsOf, snapshot.SourceRevision = time.Time{}, ""
	snapshot.NextAction.AgeSeconds, snapshot.NextAction.Since = 0, snapshot.NextAction.Since.UTC()
	if snapshot.LatestChange != nil {
		change := *snapshot.LatestChange
		change.At = change.At.UTC()
		snapshot.LatestChange = &change
	}
	if wait := snapshot.NextAction.Wait; wait != nil {
		copy := *wait
		copy.WakeAt, copy.Until = copy.WakeAt.UTC(), copy.Until.UTC()
		snapshot.NextAction.Wait = &copy
	}
	if pending := snapshot.PendingDecision; pending != nil {
		copy := *pending
		copy.AskID, copy.AskedAt = "", copy.AskedAt.UTC()
		revisionAskRef := "todo:decision@" + copy.AskedAt.Format(time.RFC3339Nano)
		copy.Evidence = []assistantwire.TodoStoryEvidence{{Kind: assistantwire.TodoStoryEvidenceAsk, Ref: revisionAskRef}}
		copy.Ask.AskedAt, copy.Ask.Deadline = copy.Ask.AskedAt.UTC(), copy.Ask.Deadline.UTC()
		copy.Ask.Verdict, copy.Ask.Summary, copy.Ask.Question = "", "", ""
		copy.Ask.FollowUpPreview, copy.Ask.Background, copy.Ask.Suggestion, copy.Ask.Card = "", "", nil, nil
		if copy.Ask.From != nil {
			from := *copy.Ask.From
			from.At = from.At.UTC()
			copy.Ask.From = &from
		}
		copy.Ask.Options = slices.Clone(copy.Ask.Options)
		for i := range copy.Ask.Options {
			notice := copy.Ask.Options[i].FindingDropNotice
			if notice != "" {
				copy.Ask.Options[i].LeadsTo = strings.TrimPrefix(copy.Ask.Options[i].LeadsTo, notice+"\n")
			}
			copy.Ask.Options[i].FindingDropNotice = ""
		}
		snapshot.PendingDecision = &copy
		snapshot.NextAction.Evidence = slices.Clone(snapshot.NextAction.Evidence)
		for i := range snapshot.NextAction.Evidence {
			if snapshot.NextAction.Evidence[i].Kind == assistantwire.TodoStoryEvidenceAsk {
				snapshot.NextAction.Evidence[i].Ref = revisionAskRef
			}
		}
		if snapshot.LatestChange != nil && snapshot.LatestChange.Code == assistantwire.TodoJourneyEventDecisionAsked {
			change := *snapshot.LatestChange
			change.EventID = assistantwire.TodoJourneyEventID(revisionAskRef)
			change.Params.Question = ""
			change.Evidence = []assistantwire.TodoStoryEvidence{{Kind: assistantwire.TodoStoryEvidenceAsk, Ref: revisionAskRef}}
			snapshot.LatestChange = &change
		}
	}
	raw, _ := json.Marshal(snapshot)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
