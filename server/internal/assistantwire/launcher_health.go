package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// LauncherHealthState is a launcher's or a channel endpoint's health on one computer, as last checked
// (docs/server/launcher-health.md).
type LauncherHealthState string

const (
	// LauncherHealthOK: the latest check or start worked.
	LauncherHealthOK LauncherHealthState = "ok"
	// LauncherHealthNotLoggedIn: a native sign-in channel has no local login. Neutral: not a red alert.
	LauncherHealthNotLoggedIn LauncherHealthState = "not_logged_in"
	// LauncherHealthFailing: it failed and is not repaired yet.
	LauncherHealthFailing LauncherHealthState = "failing"
	// LauncherHealthRepairing: a repair agent is on it.
	LauncherHealthRepairing LauncherHealthState = "repairing"
	// LauncherHealthBlocked: repairs did not help (or there is none): the user's to fix.
	LauncherHealthBlocked LauncherHealthState = "blocked"
)

// LauncherAuthNotLoggedIn is the structured auth_status value reported when a native launcher has no local sign-in.
// Omitted (empty) when authenticated, not applicable, or unknown (including older nodes that do not report it).
const LauncherAuthNotLoggedIn = string(LauncherHealthNotLoggedIn)

// Valid reports whether s is one of the five states.
func (s LauncherHealthState) Valid() bool {
	switch s {
	case LauncherHealthOK, LauncherHealthNotLoggedIn, LauncherHealthFailing, LauncherHealthRepairing, LauncherHealthBlocked:
		return true
	}
	return false
}

// LauncherErrorKind is the class of a launcher's or a channel endpoint's error; "" when it works.
type LauncherErrorKind string

const (
	// LauncherErrorOnboarding: Claude Code's first-run setup is unfinished.
	LauncherErrorOnboarding LauncherErrorKind = "onboarding"
	// LauncherErrorModelRoute: the model was not found or could not be routed.
	LauncherErrorModelRoute LauncherErrorKind = "model_route"
	// LauncherErrorAuth: the credentials were refused.
	LauncherErrorAuth LauncherErrorKind = "auth"
	// LauncherErrorNotLoggedIn: a native sign-in channel has no local login.
	LauncherErrorNotLoggedIn LauncherErrorKind = "not_logged_in"
	// LauncherErrorCLIOutdated: the CLI is too old.
	LauncherErrorCLIOutdated LauncherErrorKind = "cli_outdated"
	// LauncherErrorTimeout: the check did not answer in time.
	LauncherErrorTimeout LauncherErrorKind = "timeout"
	// LauncherErrorOther: any other failure.
	LauncherErrorOther LauncherErrorKind = "other"
	// LauncherErrorUsageLimit: the subscription's usage limit is used up.
	LauncherErrorUsageLimit LauncherErrorKind = "usage_limit"
	// LauncherErrorUpstream: the gateway's upstream account pool is exhausted.
	LauncherErrorUpstream LauncherErrorKind = "upstream"
	// LauncherErrorNotInTerminal: a start's new terminal tab could not run the launcher.
	LauncherErrorNotInTerminal LauncherErrorKind = "not_in_terminal"
)

// Valid reports whether k is empty or one of the error classes.
func (k LauncherErrorKind) Valid() bool {
	switch k {
	case "", LauncherErrorOnboarding, LauncherErrorModelRoute, LauncherErrorAuth, LauncherErrorNotLoggedIn,
		LauncherErrorCLIOutdated, LauncherErrorTimeout, LauncherErrorOther, LauncherErrorUsageLimit, LauncherErrorUpstream,
		LauncherErrorNotInTerminal:
		return true
	}
	return false
}

// LauncherErrorText is a launcher's or a channel endpoint's error as shown: one line, without terminal escapes.
type LauncherErrorText string

// EndpointHealth is one protocol endpoint's latest health on a computer, for a channel that serves several protocols:
// an entry of a launcher health record's endpoints.
type EndpointHealth struct {
	Protocol  proto.WireProtocol  `json:"protocol"`
	Runtime   string              `json:"runtime,omitempty"`
	Launcher  string              `json:"launcher,omitempty"`
	State     LauncherHealthState `json:"state"`
	Kind      LauncherErrorKind   `json:"kind,omitempty"`
	Error     LauncherErrorText   `json:"error,omitempty"`
	Model     string              `json:"model,omitempty"`
	Millis    int                 `json:"millis,omitempty"`
	CheckedAt time.Time           `json:"checked_at"`
}

// ModelCapacityCooldown is one active short-lived per-model capacity or transient
// upstream cooldown on a computer, surfaced in read-only health snapshots.
type ModelCapacityCooldown struct {
	Machine    string            `json:"machine"`
	Launcher   string            `json:"launcher"`
	Scope      string            `json:"scope,omitempty"`
	Model      string            `json:"model"`
	Kind       LauncherErrorKind `json:"kind,omitempty"`
	Failures   int               `json:"failures"`
	RecordedAt time.Time         `json:"recorded_at"`
	Until      time.Time         `json:"until"`
	Detail     LauncherErrorText `json:"detail,omitempty"`
}
