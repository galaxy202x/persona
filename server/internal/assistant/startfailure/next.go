package startfailure

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

// StartingAgain is why a to-do whose Agent is starting is left alone by a new plan and by task_retry alike.
const StartingAgain = "its agent is starting again already (a Retry, or a new agent on it): wait for how that start ends"

// PlanRefusal is why a new plan cannot take a to-do whose planned start has not brought up an Agent, "" when it can.
// It names task_retry only for a start task_retry takes (NextStep).
func PlanRefusal(inFlight, gated, keyed, reconnect, remedied, queued bool, retries, most int) string {
	retry, wait := NextStep(inFlight, gated, keyed, reconnect, remedied, queued, retries, most)
	switch {
	case wait:
		return StartingAgain
	case retry && (keyed || reconnect):
		return "this to-do already has an unresolved Agent start: use task_retry"
	case retry:
		return "its start is being remedied in the tab its computer keeps: use task_retry"
	default:
		return ""
	}
}

// NextStep is what may be done with a planned start that has not brought up an Agent. task_plan and task_retry both go
// by it, so neither sends its caller to the other for a start the other one refuses.
//
// retry: the start is still to be settled, which only task_retry does; a plan would start a second Agent. wait: it is
// running or queued, and both tools wait for how it ends. Neither: nothing of it is left open, and a new plan may take
// the to-do; task_retry takes it as well while it is a failed start with retries left.
//
// gated: prerequisites added since the start take a new plan, as task_retry answers too. keyed: the start's key is kept,
// so whether the computer started an Agent is not known. reconnect: it is queued until its computer is back. remedied: it
// is being remedied, in a tab its computer keeps or as a failed start task_retry marked. queued: it waits in a queue of
// the hub. retries: how many task_retry has made, of most.
func NextStep(inFlight, gated, keyed, reconnect, remedied, queued bool, retries, most int) (retry, wait bool) {
	inLine := remedied && queued && !reconnect
	open := keyed || reconnect || inLine || remedied && retries < most
	wait = inFlight || inLine
	return open && !wait && !gated, wait
}

// ReuseStartPendingReason returns why an existing pending or in-flight launch blocks another plan from taking
// over the same to-do, or "" when no active start blocks it.
func ReuseStartPendingReason(requestPending, wsQueuePending, placementPending, reusing bool, heldWhy string, inFlight bool) string {
	switch {
	case requestPending:
		return "an approved start for this request piece is already waiting or its launch is unconfirmed"
	case wsQueuePending:
		return "a start for this to-do is already queued for its workspace"
	case placementPending:
		return "a start for this to-do is already queued for automatic machine placement"
	case reusing:
		return "another plan is starting an agent on it"
	case heldWhy != "":
		return heldWhy
	case inFlight:
		return StartingAgain
	default:
		return ""
	}
}

// AutomaticFailureText formats an automatic plan-start refusal in lang.
func AutomaticFailureText(lang i18n.Lang, err error, unstartable, overlap, invalid bool) string {
	var message *i18n.Message
	switch {
	case unstartable:
		return err.Error()
	case overlap:
		return i18n.T(lang, "assistant-tasks.automatic_start_overlap")
	case errors.Is(err, context.DeadlineExceeded):
		return i18n.T(lang, "assistant-tasks.automatic_start_timeout")
	case errors.As(err, &message) && len(message.Args) == 0:
		return message.Text(lang)
	case invalid:
		return i18n.T(lang, "assistant-tasks.automatic_start_invalid")
	default:
		return i18n.T(lang, "assistant-tasks.automatic_start_unavailable")
	}
}

// WithDefaultLauncher ensures args carries launcher when args["launcher"] is empty.
func WithDefaultLauncher(args map[string]string, launcher string) map[string]string {
	if args["launcher"] != "" {
		return args
	}
	if args == nil {
		args = map[string]string{}
	}
	args["launcher"] = launcher
	return args
}

// PlanStartTimeout computes the start deadline including workspace preparation for multi-repo backends.
func PlanStartTimeout(base time.Duration, resolvedRepos, containerRepos int, hasResolved, hasBackendOp bool) time.Duration {
	repositories := max(resolvedRepos, containerRepos)
	if repositories == 0 && !hasResolved && hasBackendOp {
		repositories = repositorywire.MaxTaskRepositories
	}
	if repositories == 0 {
		return base
	}
	return base + assistantwire.BackendWorkspacePrepareTimeout(repositories) + 2*assistantwire.BackendWorkspaceRPCTimeout
}
