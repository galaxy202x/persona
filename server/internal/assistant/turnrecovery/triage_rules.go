package turnrecovery

import (
	"cmp"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const repeatedUpstreamStopReason = "repeated no-progress upstream failures"

// StopTransientDecision evaluates the mechanical transient-retry stop policy for one turn.
// lang is evaluated lazily only when the retry stops so healthy retries avoid extra locale lookups.
func StopTransientDecision(lang func() i18n.Lang, c proto.Session, w *proto.WorkState,
	retries, maxRetries, maxRateLimitRetries, rateLimitRetries int, rateLimitLauncher string,
	limited, localNet, accountPoolAllowed, accountExhaustedFull, accountExhaustedTurn, capacityUnavailable,
	gatewayFailure, invalidArg, invalidArgGoOn bool,
	derivedCode string, accountBudget int,
	launcherUnusable func() (string, bool),
) (nextRateRetries int, nextRateLauncher string, stopped, resetRetries, tryBackup bool, logReason string) {
	w.Attempts, w.Max = retries, maxRetries
	nextRateRetries, nextRateLauncher = rateLimitRetries, rateLimitLauncher
	if !limited || rateLimitLauncher != c.Launcher {
		nextRateRetries, nextRateLauncher = 0, ""
	}
	if limited {
		w.Attempts, w.Max = nextRateRetries, min(maxRateLimitRetries, maxRetries)
	}
	errText := cmp.Or(w.Wait, c.TurnError)
	var reason string
	switch {
	case localNet:
		reason = "local network or DNS failure"
	case !accountPoolAllowed:
		reason = fmt.Sprintf("account pool exhausted (budget %d, sent %d)", accountBudget, retries)
	case !DesyncRetryAllowed(c, retries):
		w.WakeAt = time.Time{}
		w.Line = StoppedLine(lang(), "runtime_step_desync_stopped", errText)
		return nextRateRetries, nextRateLauncher, true, true, false, "the runtime cancelled its own tool steps again"
	case invalidArg:
		if !invalidArgGoOn {
			w.WakeAt = time.Time{}
			w.Line = StoppedLine(lang(), "upstream_invalid_argument_stopped", errText)
			return nextRateRetries, nextRateLauncher, true, true, false, fmt.Sprintf("the service refused the turn with a bare 400 (sent %d)", w.Attempts)
		}
	case limited && nextRateRetries >= w.Max:
		reason = fmt.Sprintf("rate-limit retry budget exhausted (sent %d, budget %d)", nextRateRetries, w.Max)
	case EarlyUpstreamStop(derivedCode, c.TurnErrorCode, accountExhaustedFull, capacityUnavailable):
		reason = repeatedUpstreamStopReason
	case retries >= maxRetries:
		reason = fmt.Sprintf("transient retry budget exhausted (sent %d, budget %d)", retries, maxRetries)
	case c.Launcher != "":
		if why, unusable := launcherUnusable(); unusable {
			reason = why
		}
	}
	if reason == "" {
		return nextRateRetries, nextRateLauncher, false, false, false, ""
	}
	w.WakeAt = time.Time{}
	up := derivedCode == proto.TurnErrorUpstreamUnavailable || c.TurnErrorCode == proto.TurnErrorUpstreamUnavailable || gatewayFailure
	w.Line = StoppedTransientLine(lang(), c.Assistant, limited, capacityUnavailable, up, errText, reason == repeatedUpstreamStopReason)
	return nextRateRetries, nextRateLauncher, true, false, GatewayBackupAllowed(c.Assistant, accountExhaustedTurn, localNet, gatewayFailure, invalidArg), reason
}

func workText(l i18n.Lang, name string, args ...i18n.Args) string {
	return i18n.T(l, "assistant-agents_work."+name, args...)
}

// RunningInBackground returns the total number of blocking background tasks and running subagents on c.
func RunningInBackground(c proto.Session) int {
	n := c.BlockingBackgroundCount()
	for _, a := range c.Subagents {
		if a.Running {
			n++
		}
	}
	return n
}

// LimitWork builds the WorkState for a turn stopped by a subscription usage limit.
func LimitWork(c proto.Session, reset time.Time, hasReset bool, now time.Time, loc *time.Location, l i18n.Lang, retryLabel, skipLabel string) *proto.WorkState {
	e := c.TurnError
	if !hasReset && c.TurnErrorResumes {
		return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, Line: workText(l, "limit_resumes_later")}
	}
	if !hasReset {
		return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, Line: textfmt.Clip(textfmt.OneLine(workText(l, "limit_line", i18n.Args{"error": e})), 60),
			Questions: []proto.Question{{Question: workText(l, "limit_ask", i18n.Args{"error": textfmt.Clip(textfmt.OneLine(e), 300)}), Header: workText(l, "header_limit"),
				Options: []proto.QuestionOption{{Label: retryLabel}, {Label: skipLabel}}}}}
	}
	return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, ResetsAt: reset,
		Line: LimitLine(l, reset, c.TurnErrorResumes, now, loc)}
}

// TriageRules settles stopped turns that need no model call. skip reports that the agent waits on
// its own card or dialog.
func TriageRules(c proto.Session, loc *time.Location, l i18n.Lang, now time.Time,
	errorCode string, transient, rateLimited, capacityUnavailable, desync, invalidArg bool,
	reset time.Time, hasReset bool, skipLabel, handledLabel, retryLabel string) (w *proto.WorkState, by string, skip bool) {
	if c.PendingInteractions > 0 || c.Status == proto.StatusBlocked {
		return nil, "", true
	}
	if e := c.TurnError; e != "" || rateLimited {
		if proto.UnrecoverableTurnErrorCode(e) != "" || c.TurnErrorKind == proto.TurnErrorUnrecoverable {
			return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser,
				Line: workText(l, "conversation_invalid")}, "rule", false
		}
		if proto.SilentTurnKind(c.TurnErrorKind) || CleanWorkerProcessExit(c) {
			return nil, "", true
		}
		if errorCode == proto.TurnErrorModelFallbackUnavailable {
			return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser,
				Line: i18n.T(l, "assistant-readiness.model_fallback_unavailable_title"),
				Questions: []proto.Question{{Question: i18n.T(l, "assistant-readiness.model_fallback_unavailable_detail"), Header: workText(l, "header_model"),
					Options: []proto.QuestionOption{{Label: skipLabel}}}}}, "rule", false
		}
		if c.TurnErrorKind == proto.TurnErrorUsageLimit {
			return LimitWork(c, reset, hasReset, now, loc, l, retryLabel, skipLabel), "rule", false
		}
		if transient {
			line := workText(l, "transient_retrying")
			if rateLimited {
				line = workText(l, "rate_limit_retrying")
			} else if capacityUnavailable {
				line = workText(l, "capacity_queued")
			} else if c.TurnErrorCode == proto.TurnErrorUpstreamUnavailable {
				line = textfmt.Clip(textfmt.OneLine(workText(l, "upstream_unavailable_retrying", i18n.Args{"error": e})), 120)
			} else if desync {
				line = workText(l, "runtime_step_desync_retrying")
			}
			return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, Line: line,
				Wait: textfmt.Clip(textfmt.OneLine(e), 200)}, "rule", false
		}
		if invalidArg {
			ws := InvalidArgumentStoppedWork(l, e, handledLabel, skipLabel, time.Time{}, time.Time{})
			return &ws, "rule", false
		}
		return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, Line: textfmt.Clip(textfmt.OneLine(workText(l, "model_error", i18n.Args{"error": e})), 60),
			Questions: []proto.Question{{Question: workText(l, "model_error_ask", i18n.Args{"error": textfmt.Clip(textfmt.OneLine(e), 300)}), Header: workText(l, "header_model"),
				Options: []proto.QuestionOption{{Label: handledLabel}, {Label: skipLabel}}}}}, "rule", false
	}
	if n := RunningInBackground(c); n > 0 {
		return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, Line: workText(l, "background_running", i18n.Args{"n": n})},
			"rule", false
	}
	if c.Loop != nil {
		line := workText(l, "loop_running")
		if !c.Loop.NextAt.IsZero() {
			line = workText(l, "loop_running_next", i18n.Args{"time": c.Loop.NextAt.In(loc).Format("15:04")})
		}
		return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, Line: line}, "rule", false
	}
	return nil, "", false
}

// ActOnLimit decides whether a usage-limit wait schedules an automatic continue after reset or
// escalates to a user card once maxContinues retries are spent.
func ActOnLimit(c proto.Session, w *proto.WorkState, retries int, autoContinue bool, maxContinues int,
	continueAt time.Time, l i18n.Lang, retryLabel, skipLabel string) (wakeAt *time.Time, card bool) {
	if c.TurnErrorResumes || !autoContinue {
		return nil, false
	}
	if retries >= maxContinues {
		*w = proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, TurnAt: w.TurnAt, At: w.At, By: "rule", ResetsAt: w.ResetsAt,
			Line: textfmt.Clip(textfmt.OneLine(workText(l, "limit_again_line", i18n.Args{"n": retries})), 60),
			Questions: []proto.Question{{Question: workText(l, "limit_again_ask", i18n.Args{"n": retries, "error": textfmt.Clip(textfmt.OneLine(c.TurnError), 300)}),
				Header: workText(l, "header_limit"), Options: []proto.QuestionOption{{Label: retryLabel}, {Label: skipLabel}}}}}
		return nil, true
	}
	at := continueAt
	w.WakeAt, w.Attempts, w.Max = at, retries, maxContinues
	return &at, false
}

// UnsupportedUserWait reports whether w is a model-classified wait on the user with no sign-in link.
func UnsupportedUserWait(w *proto.WorkState, modelBy string) bool {
	return w.Phase == proto.WorkBlocked && w.On == proto.WaitUser && w.By == modelBy && w.Link == nil
}

// ClearUnsupportedUserWait replaces an unsupported model-classified user wait with an unfinished state.
func ClearUnsupportedUserWait(w *proto.WorkState, modelBy string, markUnfinished func(*proto.WorkState)) {
	if UnsupportedUserWait(w, modelBy) {
		*w = proto.WorkState{TurnAt: w.TurnAt, At: w.At, By: w.By, Artifacts: w.Artifacts, Closeout: w.Closeout}
		markUnfinished(w)
	}
}

// ActOnWakeLimit escalates a named wait to a user card once wakes reaches maxWakes, or schedules the next wake.
func ActOnWakeLimit(w *proto.WorkState, wakes, maxWakes int, now time.Time, l i18n.Lang, waitLabel, stopLabel string) (wakeAt *time.Time, escalated bool) {
	if wakes >= maxWakes {
		*w = proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, TurnAt: w.TurnAt, At: w.At, By: "rule", Wait: w.Wait, Then: w.Then,
			Line: textfmt.Clip(textfmt.OneLine(workText(l, "wakes_line", i18n.Args{"wait": w.Wait, "n": wakes})), 60),
			Questions: []proto.Question{{Question: workText(l, "wakes_ask", i18n.Args{"wait": w.Wait, "n": wakes}), Header: workText(l, "header_wakes"),
				Options: []proto.QuestionOption{{Label: waitLabel}, {Label: stopLabel}}}}}
		return nil, true
	}
	at := now.Add(WakeAfter(w.Every, wakes)).UTC()
	w.WakeAt, w.Attempts, w.Max = at, wakes, maxWakes
	return &at, false
}

// WorkGuardSessionReason checks whether session c's live state still allows acting on the work row's turn.
func WorkGuardSessionReason(c proto.Session, ok bool, w proto.WorkState, interactionID string, ownCard, sameTurn, ownerQueued bool, errCode string, idleSurvives func() bool) string {
	switch {
	case !ok:
		return "gone"
	case c.HiddenByDirectory():
		return "hidden by directory"
	case proto.UnrecoverableTurnErrorCode(c.TurnError) != "" || c.TurnErrorKind == proto.TurnErrorUnrecoverable:
		return "conversation invalid"
	case c.ReadOnlyReason != "":
		return "read-only"
	case c.Status == proto.StatusWorking || !sameTurn:
		return "moved on"
	case c.Status == proto.StatusIdle:
		if !idleSurvives() && !(w.On == proto.WaitTransient && CanBackfillIdle(c, true)) {
			return "looked at in herdr"
		}
	case c.Status != proto.StatusDone:
		return "not stopped"
	case !ownCard && errCode == proto.TurnErrorModelFallbackUnavailable:
		return "refusal fallback needs recovery"
	case ownerQueued:
		return "input queued"
	case c.PendingInteractions > 0 && !(ownCard && c.PendingInteractions == 1 && interactionID != ""):
		return "asking"
	}
	return ""
}

// WentOn reports whether session c progressed past turnAt (running again, or a later turn ended).
func WentOn(c proto.Session, turnAt time.Time) bool {
	return c.Status == proto.StatusWorking || c.UpdatedAt.After(turnAt.Add(2*time.Second))
}
