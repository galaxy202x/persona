package supervisequeue

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ErrFindingsRequireOptIn is returned when a non-empty findings list is sent on an ordinary writable task.
var ErrFindingsRequireOptIn = errors.New(`report_to_supervisor findings require a task started with multi_issue_report: true (or a read-only task); omit "findings" on ordinary writable tasks and put those details in "text" and "evidence" (example: {"kind":"done","text":"...","evidence":["..."]})`)

// DecodeWorkerReport keeps the hub admission entry point while the contract-level decoder is
// shared with the node's local report preflight.
func DecodeWorkerReport(raw []byte) (assistantwire.WorkerReportArgs, error) {
	return assistantwire.DecodeWorkerReport(raw)
}

// ValidateReportKind checks the normalized report kind and returns an actionable error when invalid.
func ValidateReportKind(kind string) error {
	switch kind {
	case "progress", "question", "blocked", "done":
		return nil
	case "":
		return fmt.Errorf(`kind must be progress, question, blocked or done; required fields: "kind" and "text"; example: %s`, assistantwire.WorkerReportMinimalExample)
	default:
		return fmt.Errorf(`kind must be progress, question, blocked or done (got %q); example: %s`, kind, assistantwire.WorkerReportMinimalExample)
	}
}

// ValidateReportText trims the report body and returns an actionable error when empty.
func ValidateReportText(raw string) (string, error) {
	full := strings.TrimSpace(raw)
	if full == "" {
		return "", fmt.Errorf(`text is empty; required fields: "kind" and non-empty "text"; example: %s`, assistantwire.WorkerReportMinimalExample)
	}
	return full, nil
}

// AdmitReportFindings checks findings after the caller has resolved the effective report kind.
func AdmitReportFindings(a *assistantwire.WorkerReportArgs) error {
	if a.Findings == nil || a.Handoff == nil && (a.Kind == "done" || a.Kind == "blocked") {
		return nil
	}
	if len(*a.Findings) != 0 {
		return errors.New(`investigation findings are for the task's done or blocked report (not progress, question, or handoff_receipt); omit "findings" here or report them with kind "done" or "blocked"`)
	}
	a.Findings = nil
	return nil
}

// AdmitInvestigationOptIn validates non-empty findings against stage readonly status and investigation opt-in.
// Readonly stages auto-initialize Supervision.Investigation during recordInvestigationFindings.
func AdmitInvestigationOptIn(a assistantwire.WorkerReportArgs, readonly, hasInvestigation bool) error {
	if a.Findings != nil && len(*a.Findings) > 0 && !readonly && !hasInvestigation {
		return ErrFindingsRequireOptIn
	}
	return nil
}
