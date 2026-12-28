package permconfirm

import (
	"cmp"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// OwnerConfirmedSource is the source of a plan row the owner started at its requested mode although its permission
// could not be verified: the target resolved (computer, launcher, agent, host, workspace) but nothing proves what
// agent the launcher runs (reason unverified, e.g. a shell wrapper of Claude Code). The owner confirms it explicitly on
// the plan card ("confirm_unverified" on permission-start); the confirmation the task keeps carries this source, the
// requested mode and the unverified reason, so the start and the task's permission source record who decided it.
// Nothing else starts such a row: an automatic start and a start without the confirmation still defer it.
const OwnerConfirmedSource = "owner_confirmed"

// Unverified is p blocked as unverified for cause.
func Unverified(p assistantwire.TaskPermissionPreview, cause assistantwire.PlanUnverifiedCause) assistantwire.TaskPermissionPreview {
	p.Reason, p.UnverifiedCause = "unverified", cause
	if cause != assistantwire.PlanUnverifiedCauseLaunchFailed {
		p.UnverifiedDetail = ""
	}
	return p
}

var (
	unverifiedURLPattern   = regexp.MustCompile(`https?://\S+`)
	unverifiedEmailPattern = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	unverifiedTokenPattern = regexp.MustCompile(`(?i)\b(?:bearer\s+\S+|sk-[A-Za-z0-9_-]{8,}|gh[pousr]_[A-Za-z0-9]{12,})\b`)
	unverifiedIPv4Pattern  = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?::\d+)?\b`)
	unverifiedPathPattern  = regexp.MustCompile(`(^|[\s"'(\[])(?:[A-Za-z]:\\[^\s"')\]]+|/(?:Users|home|var|tmp|etc|opt|data\d*|root|mnt|srv|Volumes)/[^\s"')\]]+)`)
)

// UnverifiedLaunchFailure records a launch resolution failure or target drift during permission preview.
// It logs the raw failure on the server, classifies the row as launch_failed (never target_unresolved),
// and attaches a short sanitized diagnostic suitable for cards and plan-submission refusals.
func UnverifiedLaunchFailure(p assistantwire.TaskPermissionPreview, machineID, taskMachine, resolvedMachine string, err error, logf func(string, ...any)) assistantwire.TaskPermissionPreview {
	p.Machine = cmp.Or(machineID, p.Machine)
	if logf != nil {
		if err != nil {
			logf("preview task permission: machine %s launch resolution failed: %v", p.Machine, err)
		} else {
			logf("preview task permission: machine %s resolved to unexpected target (task=%s resolved=%s)", p.Machine, taskMachine, resolvedMachine)
		}
	}
	p = Unverified(p, assistantwire.PlanUnverifiedCauseLaunchFailed)
	p.UnverifiedDetail = sanitizeUnverifiedDetail(err)
	return p
}

func sanitizeUnverifiedDetail(err error) string {
	if err == nil {
		return "Launch target drifted to another computer."
	}
	if errors.Is(err, ErrExecutionPermissionChanged) {
		return "Execution permissions changed."
	}
	if strings.Contains(err.Error(), "resolved launch drifted from explicit preflight choices") {
		return "Launch settings drifted from preflight choices."
	}
	raw := err.Error()
	var refusal *assistantwire.LaunchRefusalError
	if errors.As(err, &refusal) && strings.TrimSpace(refusal.Message) != "" {
		raw = refusal.Message
	}
	return cleanUnverifiedDetail(raw)
}

func cleanUnverifiedDetail(raw string) string {
	s := strings.Join(strings.Fields(raw), " ")
	if s == "" {
		return ""
	}
	s = unverifiedURLPattern.ReplaceAllString(s, "<url>")
	s = unverifiedEmailPattern.ReplaceAllString(s, "<redacted>")
	s = unverifiedTokenPattern.ReplaceAllString(s, "<redacted>")
	s = unverifiedIPv4Pattern.ReplaceAllString(s, "<ip>")
	s = unverifiedPathPattern.ReplaceAllString(s, "${1}<path>")
	const maxRunes = 160
	runes := []rune(s)
	if len(runes) > maxRunes {
		s = strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
	}
	return s
}

// unverifiedCause is the cause p's card shows: none unless p is unverified, target_unresolved where the review that
// blocked it named none.
func unverifiedCause(p assistantwire.TaskPermissionPreview) assistantwire.PlanUnverifiedCause {
	if p.Reason != "unverified" {
		return ""
	}
	return cmp.Or(p.UnverifiedCause, assistantwire.PlanUnverifiedCauseTargetUnresolved)
}

// offerCause is a plan row's cause as a decision card's offer says it: every cause of a row is one of an offer too.
func offerCause(c assistantwire.PlanUnverifiedCause) assistantwire.OfferUnverifiedCause {
	return assistantwire.OfferUnverifiedCause(c)
}

// OwnerConfirmable says the owner may confirm p, a fresh preview, at its requested mode: its permission is unverified
// only because the launcher's agent is unproven, while the target itself resolved.
func OwnerConfirmable(p assistantwire.TaskPermissionPreview) bool {
	return p.Reason == "unverified" && p.UnverifiedCause == assistantwire.PlanUnverifiedCauseAgentUnknown && p.Requested != "" && p.Requested != proto.ModePlan &&
		p.Machine != "" && p.Launcher != "" && p.Agent != "" && p.Host != "" && proto.NodeAbs(p.Workspace)
}

// ownerConfirmed says p is a kept confirmation the owner gave to an unverified row (OwnerConfirmedSource).
func ownerConfirmed(p assistantwire.TaskPermissionPreview) bool {
	return p.Source == OwnerConfirmedSource && p.Reason == "unverified" && p.Effective != "" && p.Effective == p.Requested
}

// MarkOwnerConfirmed marks the submitted previews of the rows the owner confirmed (indices into submitted), so the
// review accepts them; a row that is not unverified, or an index out of range, is left as submitted.
func MarkOwnerConfirmed(submitted []assistantwire.TaskPermissionPreview, indices []int) []assistantwire.TaskPermissionPreview {
	if len(indices) == 0 {
		return submitted
	}
	out := slices.Clone(submitted)
	for _, i := range indices {
		if i >= 0 && i < len(out) && out[i].Reason == "unverified" {
			out[i].Source = OwnerConfirmedSource
		}
	}
	return out
}

// ownerConfirms says the owner confirmed fresh by submitting sub, its preview marked by MarkOwnerConfirmed: the same
// preview the owner saw, and one the owner may confirm.
func ownerConfirms(sub, fresh assistantwire.TaskPermissionPreview) bool {
	return sub.Source == OwnerConfirmedSource && OwnerConfirmable(fresh) && sub.Revision == fresh.Revision
}

// asOwnerConfirmed is fresh as the confirmation an owner-confirmed row keeps: its requested mode, the only mode the
// start accepts, and the owner as its source; the unverified reason stays as the record of what was confirmed.
func asOwnerConfirmed(fresh assistantwire.TaskPermissionPreview) assistantwire.TaskPermissionPreview {
	fresh.Effective, fresh.Source, fresh.AllowedModes = fresh.Requested, OwnerConfirmedSource, []string{fresh.Requested}
	return fresh
}
