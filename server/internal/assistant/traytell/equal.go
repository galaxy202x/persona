package traytell

import (
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func timeEqual(a, b time.Time) bool {
	return a.IsZero() == b.IsZero() && a.Equal(b)
}

func trayTodosEqual(a, b []assistantwire.TrayTodo) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !trayTodoEqual(&a[i], &b[i]) {
			return false
		}
	}
	return true
}

func trayTodoEqual(a, b *assistantwire.TrayTodo) bool {
	if a.ID != b.ID ||
		a.Title != b.Title ||
		a.Kind != b.Kind ||
		a.ItemType != b.ItemType ||
		a.Audience != b.Audience ||
		a.Origin != b.Origin ||
		a.DirectionID != b.DirectionID ||
		a.EffectiveDirectionID != b.EffectiveDirectionID ||
		a.PlanID != b.PlanID ||
		a.PartOf != b.PartOf ||
		a.DoneBy != b.DoneBy ||
		a.DueDate != b.DueDate ||
		a.StartError != b.StartError ||
		a.Quiet != b.Quiet ||
		a.PRURL != b.PRURL {
		return false
	}
	if !timeEqual(a.CreatedAt, b.CreatedAt) ||
		!timeEqual(a.UpdatedAt, b.UpdatedAt) ||
		!timeEqual(a.DoneAt, b.DoneAt) ||
		!timeEqual(a.CancelledAt, b.CancelledAt) ||
		!timeEqual(a.ReopenedAt, b.ReopenedAt) ||
		!timeEqual(a.SeenAt, b.SeenAt) ||
		!timeEqual(a.RestoredAt, b.RestoredAt) ||
		!timeEqual(a.SomedayUntil, b.SomedayUntil) ||
		!timeEqual(a.DueAt, b.DueAt) {
		return false
	}
	// PrerequisiteBlockers distinguishes nil (older hub) from non-nil empty slice (passed gate).
	if (a.PrerequisiteBlockers == nil) != (b.PrerequisiteBlockers == nil) ||
		!slices.Equal(a.PrerequisiteBlockers, b.PrerequisiteBlockers) ||
		!slices.Equal(a.After, b.After) ||
		!slices.Equal(a.ActiveBlockers, b.ActiveBlockers) {
		return false
	}
	return trayAgentsEqual(a.Agents, b.Agents) &&
		traySupervisionEqual(a.Supervision, b.Supervision) &&
		trayAskEqual(a.Ask, b.Ask) &&
		trayDecisionReviewEqual(a.DecisionReview, b.DecisionReview) &&
		todoDecisionLaterEqual(a.DecisionLater, b.DecisionLater) &&
		trayDeliveryEqual(a.Delivery, b.Delivery) &&
		trayResultReportEqual(a.ResultReport, b.ResultReport) &&
		todoWaitEqual(a.Wait, b.Wait) &&
		todoPrimaryWaitEqual(a.PrimaryWait, b.PrimaryWait) &&
		trayCheckEqual(a.Check, b.Check) &&
		repoGateEqual(a.RepoGate, b.RepoGate) &&
		trayPREqual(a.PRStatus, b.PRStatus) &&
		trayPRsEqual(a.OtherPRs, b.OtherPRs) &&
		trayBriefEqual(a.Brief, b.Brief) &&
		trayResponsibleEqual(a.Responsible, b.Responsible) &&
		trayChildSummaryEqual(a.ChildSummary, b.ChildSummary) &&
		todoSummaryEqual(a.View, b.View)
}

func trayAgentsEqual(a, b []assistantwire.TrayAgent) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].MachineID != b[i].MachineID ||
			a[i].SessionID != b[i].SessionID ||
			a[i].StartError != b[i].StartError ||
			!timeEqual(a[i].ReleasedAt, b[i].ReleasedAt) ||
			!timeEqual(a[i].DismissedAt, b[i].DismissedAt) {
			return false
		}
	}
	return true
}

func traySupervisionEqual(a, b *assistantwire.TraySupervision) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.Supervisor != b.Supervisor || a.State != b.State || !timeEqual(a.UpdatedAt, b.UpdatedAt) {
		return false
	}
	if !trayParkedEqual(a.Parked, b.Parked) || !trayProgressEqual(a.Progress, b.Progress) {
		return false
	}
	if len(a.Reviews) != len(b.Reviews) {
		return false
	}
	for i := range a.Reviews {
		if a.Reviews[i].Verdict != b.Reviews[i].Verdict || !timeEqual(a.Reviews[i].At, b.Reviews[i].At) {
			return false
		}
	}
	return true
}

func trayParkedEqual(a, b *assistantwire.TrayParked) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.Evidence == b.Evidence {
		return true
	}
	if a.Evidence == nil || b.Evidence == nil {
		return false
	}
	return *a.Evidence == *b.Evidence
}

func trayProgressEqual(a, b *assistantwire.TrayProgress) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return timeEqual(a.At, b.At)
}

func trayAskEqual(a, b *assistantwire.TrayAsk) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.Verdict != b.Verdict || a.Outcome != b.Outcome || a.ForBriefing != b.ForBriefing || !timeEqual(a.AskedAt, b.AskedAt) {
		return false
	}
	return questionsEqual(a.Questions, b.Questions)
}

func questionsEqual(a, b []proto.Question) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Question != b[i].Question ||
			a[i].Header != b[i].Header ||
			a[i].MultiSelect != b[i].MultiSelect ||
			a[i].Body != b[i].Body ||
			a[i].BodyFormat != b[i].BodyFormat ||
			a[i].Recommend != b[i].Recommend ||
			!slices.Equal(a[i].Options, b[i].Options) {
			return false
		}
	}
	return true
}

func trayDecisionReviewEqual(a, b *assistantwire.TrayDecisionReview) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.DismissalID == b.DismissalID && timeEqual(a.ReviewAt, b.ReviewAt)
}

func todoDecisionLaterEqual(a, b *assistantwire.TodoDecisionLater) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Receipt == b.Receipt && timeEqual(a.RoundAt, b.RoundAt) && timeEqual(a.LaterUntil, b.LaterUntil)
}

func trayDeliveryEqual(a, b *assistantwire.TrayDelivery) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.State == b.State && a.Unblock == b.Unblock && timeEqual(a.At, b.At)
}

func trayResultReportEqual(a, b *assistantwire.TrayResultReport) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func todoWaitEqual(a, b *assistantwire.TodoWait) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.Kind != b.Kind ||
		a.WaitingOn != b.WaitingOn ||
		a.Reason != b.Reason ||
		a.WakeCondition != b.WakeCondition ||
		a.URL != b.URL ||
		a.HandoffTodoID != b.HandoffTodoID ||
		a.Step != b.Step ||
		!timeEqual(a.WakeAt, b.WakeAt) ||
		!timeEqual(a.Until, b.Until) ||
		!timeEqual(a.Since, b.Since) ||
		!slices.Equal(a.PrBlockers, b.PrBlockers) {
		return false
	}
	return todoWaitContactEqual(a.Contact, b.Contact) && todoWaitWatchEqual(a.Watch, b.Watch)
}

func todoWaitContactEqual(a, b *assistantwire.TodoWaitContact) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Channel == b.Channel && a.Sender == b.Sender && a.URL == b.URL && a.Request == b.Request && timeEqual(a.SentAt, b.SentAt)
}

func todoWaitWatchEqual(a, b *assistantwire.TodoWaitWatch) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if !timeEqual(a.ParkAt, b.ParkAt) ||
		a.Machine != b.Machine ||
		a.Command != b.Command ||
		a.IntervalS != b.IntervalS ||
		a.TimeoutS != b.TimeoutS ||
		a.MaxWaitS != b.MaxWaitS ||
		a.StallAfterS != b.StallAfterS ||
		a.Trigger != b.Trigger ||
		a.ExitCode != b.ExitCode ||
		a.Match != b.Match ||
		a.Risk != b.Risk ||
		a.Stopped != b.Stopped {
		return false
	}
	ao, bo := a.Observation, b.Observation
	if ao == bo {
		return true
	}
	if ao == nil || bo == nil {
		return false
	}
	if !timeEqual(ao.CheckedAt, bo.CheckedAt) || ao.Failures != bo.Failures || ao.Hit != bo.Hit {
		return false
	}
	if (ao.Result == nil) != (bo.Result == nil) || (ao.Result != nil && *ao.Result != *bo.Result) {
		return false
	}
	return (ao.Failure == nil) == (bo.Failure == nil) && (ao.Failure == nil || *ao.Failure == *bo.Failure)
}

func todoPrimaryWaitEqual(a, b *assistantwire.TodoPrimaryWait) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.TargetKind == b.TargetKind &&
		a.RepoID == b.RepoID &&
		a.RepoKey == b.RepoKey &&
		a.PrNumber == b.PrNumber &&
		a.TodoID == b.TodoID &&
		a.BlockerID == b.BlockerID &&
		todoWaitEqual(&a.TodoWait, &b.TodoWait)
}

func trayCheckEqual(a, b *assistantwire.TrayCheck) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func repoGateEqual(a, b *assistantwire.RepoGate) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func trayPREqual(a, b *assistantwire.TrayPR) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.URL == b.URL && a.State == b.State && a.Draft == b.Draft && timeEqual(a.CheckedAt, b.CheckedAt)
}

func trayPRsEqual(a, b []assistantwire.TrayPR) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !trayPREqual(&a[i], &b[i]) {
			return false
		}
	}
	return true
}

func trayBriefEqual(a, b *assistantwire.TrayBrief) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func trayResponsibleEqual(a, b *assistantwire.TrayResponsible) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func trayChildSummaryEqual(a, b *assistantwire.TrayChildSummary) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func todoSummaryEqual(a, b *assistantwire.TodoSummary) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.Phase != b.Phase ||
		a.Section != b.Section ||
		a.Reason != b.Reason ||
		a.Rank != b.Rank ||
		a.Seen != b.Seen ||
		a.CanWait != b.CanWait ||
		!timeEqual(a.Since, b.Since) ||
		!timeEqual(a.NextChangeAt, b.NextChangeAt) ||
		!timeEqual(a.Inactive, b.Inactive) {
		return false
	}
	if !todoLineEqual(a.Line, b.Line) {
		return false
	}
	if (a.Steps == nil) != (b.Steps == nil) || (a.Steps != nil && *a.Steps != *b.Steps) {
		return false
	}
	if len(a.Asks) != len(b.Asks) {
		return false
	}
	for i := range a.Asks {
		if !ownerAskEqual(&a.Asks[i], &b.Asks[i]) {
			return false
		}
	}
	return true
}

func todoLineEqual(a, b *assistantwire.TodoLine) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Key == b.Key && maps.Equal(a.Args, b.Args)
}

func ownerAskEqual(a, b *assistantwire.OwnerAsk) bool {
	if a.ID != b.ID ||
		a.Kind != b.Kind ||
		a.Home != b.Home ||
		a.Round != b.Round ||
		a.Text != b.Text ||
		a.Recommend != b.Recommend ||
		a.Delivery != b.Delivery ||
		a.Chosen != b.Chosen ||
		a.CanWait != b.CanWait ||
		a.Risk != b.Risk ||
		a.Lockscreen != b.Lockscreen ||
		a.Interaction != b.Interaction ||
		!timeEqual(a.DefaultAt, b.DefaultAt) {
		return false
	}
	if (a.Run == nil) != (b.Run == nil) || (a.Run != nil && *a.Run != *b.Run) {
		return false
	}
	if len(a.Options) != len(b.Options) {
		return false
	}
	for i := range a.Options {
		ao, bo := &a.Options[i], &b.Options[i]
		if ao.Label != bo.Label || ao.LeadsTo != bo.LeadsTo {
			return false
		}
		ap, bp := ao.ExecutionPermission, bo.ExecutionPermission
		if ap == bp {
			continue
		}
		if ap == nil || bp == nil {
			return false
		}
		if ap.Revision != bp.Revision ||
			ap.RoleHandle != bp.RoleHandle ||
			ap.Machine != bp.Machine ||
			ap.Agent != bp.Agent ||
			ap.Launcher != bp.Launcher ||
			ap.Host != bp.Host ||
			ap.Mode != bp.Mode ||
			ap.Source != bp.Source ||
			ap.Reason != bp.Reason ||
			ap.Workspace != bp.Workspace ||
			ap.RoleLabel != bp.RoleLabel ||
			!slices.Equal(ap.AllowedModes, bp.AllowedModes) {
			return false
		}
	}
	return true
}
