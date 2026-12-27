package assistantwire

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// WorkerReportMinimalExample is the smallest valid report_to_supervisor payload.
const WorkerReportMinimalExample = `{"kind":"progress","text":"...","evidence":["..."]}`

// WorkerReportWaitExample is a valid blocked report with a wait_state.
const WorkerReportWaitExample = `{"kind":"blocked","phase":"waiting","text":"Need approval","wait_state":{"waiting_on":"user","wait_target":{"ref":"current chat","kind":"chat"},"reason":"Awaiting approval"}}`

const workerReportCriteriaExample = `[{"number":1,"state":"met","evidence":"command output or link"}]`

const workerReportArtifactExample = `[{"kind":"pr","url":"https://github.com/<owner>/<repo>/pull/1","head_oid":"<40-character head SHA>"}]`

const workerReportFileArtifactExample = `[{"kind":"file","path":"/absolute/path/to/file"}]`

const workerReportFindingsExample = `[{"id":"f1","summary":"...","next":"...","source":"..."}]`

const workerReportHandoffExample = `{"todo_id":"...","id":"...","check":"..."}`

// workerReportTime accepts an empty string for a timestamp the client filled as a placeholder.
type workerReportTime struct{ time.Time }

func (t *workerReportTime) UnmarshalJSON(raw []byte) error {
	if string(raw) == `""` {
		*t = workerReportTime{}
		return nil
	}
	return t.Time.UnmarshalJSON(raw)
}

// DecodeWorkerReport treats recognized client placeholders as omitted arguments and normalizes
// unambiguous formatting variants (enum casing and surrounding whitespace).
func DecodeWorkerReport(raw json.RawMessage) (WorkerReportArgs, error) {
	var a WorkerReportArgs
	// Shadow only the admission-normalized fields; keep shared wire codecs strict.
	input := struct {
		*WorkerReportArgs
		ReportedAt workerReportTime `json:"reported_at"`
		Wait       *struct {
			TaskWaitState
			Until workerReportTime `json:"until"`
		} `json:"wait_state"`
	}{WorkerReportArgs: &a}
	if err := json.Unmarshal(raw, &input); err != nil {
		return WorkerReportArgs{}, err
	}
	a.Kind = strings.ToLower(strings.TrimSpace(a.Kind))
	a.Verdict = strings.ToLower(strings.TrimSpace(a.Verdict))
	a.ReportedAt = input.ReportedAt.Time
	if a.Phase != nil {
		norm := TaskPhase(strings.ToLower(strings.TrimSpace(string(*a.Phase))))
		if norm == "" {
			a.Phase = nil
		} else {
			*a.Phase = norm
		}
	}
	for i := range a.Criteria {
		a.Criteria[i].State = CriterionReportState(strings.ToLower(strings.TrimSpace(string(a.Criteria[i].State))))
		for j := range a.Criteria[i].Artifacts {
			a.Criteria[i].Artifacts[j].Kind = CriterionArtifactKind(strings.ToLower(strings.TrimSpace(string(a.Criteria[i].Artifacts[j].Kind))))
		}
	}
	var padded bool
	if w := input.Wait; w != nil {
		w.TaskWaitState.WaitingOn = WaitKind(strings.ToLower(strings.TrimSpace(string(w.WaitingOn))))
		w.TaskWaitState.Target.Kind = WaitTargetKind(strings.ToLower(strings.TrimSpace(string(w.Target.Kind))))
		w.TaskWaitState.Until = w.Until.Time
		if (a.Phase == nil || *a.Phase != TaskPhaseWaiting) &&
			(w.WaitingOn == "" || w.WaitingOn.Valid()) && (w.Target.Kind == "" || w.Target.Kind.Valid()) &&
			strings.TrimSpace(w.Reason) == "" && strings.TrimSpace(w.Target.Ref) == "" && strings.TrimSpace(w.Target.Summary) == "" {
			padded = true
		} else {
			a.Wait = &w.TaskWaitState
		}
	}
	if h := a.Handoff; h != nil && *h == (TaskHandoffReceipt{}) {
		a.Handoff, padded = nil, true
	}
	if w := a.Watch; w != nil && isWorkerWatchPlaceholder(*w) {
		a.Watch, padded = nil, true
	}
	// A standalone empty quiet_until explicitly clears a previously declared window.
	if padded && a.QuietUntil != nil && *a.QuietUntil == "" {
		a.QuietUntil = nil
	}
	return a, nil
}

func isWorkerWatchPlaceholder(w AgentWatchRequest) bool {
	c := w.Condition
	if c.Machine != "" || c.Command != "" || w.Target != "" || w.Wake != "" ||
		c.Match != "" || len(c.MatchAny) != 0 || c.MatchRegex != "" || c.Risk != "" || c.ExitCode != 0 {
		return false
	}
	// A client may fill schema defaults, minimums or a trigger without an observation.
	if c.MaxWaitS != 0 && c.MaxWaitS != -1 || c.StallAfterS != 0 && c.StallAfterS != -1 ||
		c.Interval != 0 && c.Interval != 60 && c.Interval != 300 ||
		c.Timeout != 0 && c.Timeout != 1 && c.Timeout != 5 && c.Timeout != 30 {
		return false
	}
	switch c.Trigger {
	case "", "exit_code", "changed", "match", "match_any", "match_regex":
	default:
		return false
	}
	if w.Until == "" {
		return true
	}
	// A well-formed timestamp alone does not identify an observation.
	_, err := time.Parse(time.RFC3339, w.Until)
	return err == nil
}

// reportFieldPath normalizes encoding/json's dotted field path (array segments appear as
// zero-based numbers on current Go releases) into a lookup key without indices and a
// human-readable one-based path such as criteria[1].artifacts[0].head_oid. element reports
// whether the failing value is an array element (the final path segment is an index).
func reportFieldPath(field string) (match, display string, element bool) {
	var keyParts []string
	segments := strings.Split(strings.TrimSpace(field), ".")
	for i, seg := range segments {
		if n, err := strconv.Atoi(seg); err == nil && n >= 0 {
			if i == len(segments)-1 {
				element = true
			}
			display += fmt.Sprintf("[%d]", n+1)
			continue
		}
		if display != "" {
			display += "."
		}
		display += seg
		keyParts = append(keyParts, seg)
	}
	return strings.Join(keyParts, "."), display, element
}

func reportFieldExample(example string) string {
	return fmt.Sprintf("; example: %s", example)
}

// FormatWorkerReportArgsError translates raw JSON unmarshal errors for WorkerReportArgs into
// actionable schema hints. It only describes argument shape; task bounds and PR observations
// remain authoritative validation on the hub.
func FormatWorkerReportArgsError(err error) error {
	if err == nil {
		return nil
	}
	var timeErr *time.ParseError
	if errors.As(err, &timeErr) {
		return fmt.Errorf(`arguments: invalid JSON timestamp (%v); use RFC 3339 format such as "2026-01-01T00:00:00Z" or omit the field; example: %s`, err, WorkerReportWaitExample)
	}
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		rawField := strings.TrimSpace(typeErr.Field)
		got := cmpOr(strings.TrimSpace(typeErr.Value), "invalid JSON value")
		match, field, element := reportFieldPath(rawField)
		if field == "" {
			field = "arguments"
		}
		switch match {
		case "evidence":
			if element {
				return fmt.Errorf(`arguments: field %q must be a string inside the "evidence" array (got %s); example: %s`, field, got, WorkerReportMinimalExample)
			}
			return fmt.Errorf(`arguments: field "evidence" expects a JSON array of strings, e.g. ["tests passed","https://example.com/pr/1"] (got %s); example: %s`, got, WorkerReportMinimalExample)
		case "wait_state.wait_target", "wait_target":
			return fmt.Errorf(`arguments: field "wait_state.wait_target" expects a JSON object {"ref":"...","kind":"chat"} (got %s); example: %s`, got, WorkerReportWaitExample)
		case "wait_state":
			return fmt.Errorf(`arguments: field "wait_state" expects a JSON object (got %s); schema: "waiting_on":"user|external|dependency|date" (choose one), "wait_target":{"ref":"..."}, "reason":"..."; example: %s`, got, WorkerReportWaitExample)
		case "wait_state.waiting_on", "wait_state.wait_target.kind", "wait_state.wait_target.ref", "wait_state.wait_target.summary", "wait_state.reason", "wait_state.until":
			return fmt.Errorf(`arguments: field %q expects a string (got %s); example: %s`, field, got, WorkerReportWaitExample)
		case "criteria":
			if element {
				return fmt.Errorf(`arguments: field %q must be an object {"number":1,"state":"met","evidence":"..."} (got %s); example: %s`, field, got, workerReportCriteriaExample)
			}
			return fmt.Errorf(`arguments: field "criteria" expects a JSON array of objects [{"number":1,"state":"met","evidence":"..."}] (got %s); example: %s`, got, workerReportCriteriaExample)
		case "criteria.number":
			return fmt.Errorf(`arguments: field %q expects a 1-based integer (got %s); example: %s`, field, got, workerReportCriteriaExample)
		case "criteria.state", "criteria.evidence":
			return fmt.Errorf(`arguments: field %q expects a string (got %s); example: %s`, field, got, workerReportCriteriaExample)
		case "criteria.artifacts":
			if element {
				return fmt.Errorf(`arguments: field %q must be an object (got %s); example: %s or %s`, field, got, workerReportFileArtifactExample, workerReportArtifactExample)
			}
			return fmt.Errorf(`arguments: field %q expects a JSON array of objects (got %s); examples: %s, %s`, field, got, workerReportFileArtifactExample, workerReportArtifactExample)
		case "criteria.artifacts.kind":
			return fmt.Errorf(`arguments: field %q expects a string: pr, file, image, url or deploy (got %s); example: %s`, field, got, workerReportArtifactExample)
		case "criteria.artifacts.url":
			return fmt.Errorf(`arguments: field %q expects an http(s) URL string (got %s); for kind "pr" use the full GitHub pull-request URL; example: %s`, field, got, workerReportArtifactExample)
		case "criteria.artifacts.path":
			return fmt.Errorf(`arguments: field %q expects an absolute file path string (got %s); example: %s`, field, got, workerReportFileArtifactExample)
		case "criteria.artifacts.head_oid":
			return fmt.Errorf(`arguments: field %q expects the 40-character hex commit SHA string (got %s); example: %s`, field, got, workerReportArtifactExample)
		case "criteria.artifacts.machine_id", "criteria.artifacts.label", "criteria.artifacts.build":
			return fmt.Errorf(`arguments: field %q expects a string (got %s); example: %s`, field, got, workerReportArtifactExample)
		case "findings":
			if element {
				return fmt.Errorf(`arguments: field %q must be an object {"id":"...","summary":"...","next":"...","source":"..."} (got %s); example: %s`, field, got, workerReportFindingsExample)
			}
			return fmt.Errorf(`arguments: field "findings" expects a JSON array of objects [{"id":"...","summary":"...","next":"...","source":"..."}] (got %s); example: %s`, got, workerReportFindingsExample)
		case "handoff_receipt":
			return fmt.Errorf(`arguments: field "handoff_receipt" expects a JSON object {"todo_id":"...","id":"...","check":"..."} (got %s); example: %s`, got, workerReportHandoffExample)
		case "handoff_receipt.todo_id", "handoff_receipt.id", "handoff_receipt.check", "handoff_receipt.head", "handoff_receipt.artifact_ref":
			return fmt.Errorf(`arguments: field %q expects a string (got %s); example: %s`, field, got, workerReportHandoffExample)
		case "watch", "watch.condition":
			return fmt.Errorf(`arguments: field %q expects a JSON object (got %s); watch requires {"condition":{"machine":"...","command":"...","trigger":"exit_code|changed|match|match_any|match_regex"},"until":"...","target":"...","wake":"..."}`, field, got)
		case "watch.condition.machine", "watch.condition.command", "watch.condition.trigger", "watch.condition.match", "watch.condition.match_regex", "watch.target", "watch.wake", "watch.until":
			return fmt.Errorf(`arguments: field %q expects a string (got %s); watch requires a condition with machine, command and trigger`, field, got)
		case "watch.condition.interval_s", "watch.condition.timeout_s", "watch.condition.max_wait_s", "watch.condition.stall_after_s", "watch.condition.exit_code":
			return fmt.Errorf(`arguments: field %q expects an integer (got %s)`, field, got)
		case "kind":
			return fmt.Errorf(`arguments: field "kind" expects a string: progress, question, blocked or done (got %s); example: %s`, got, WorkerReportMinimalExample)
		case "phase":
			return fmt.Errorf(`arguments: field "phase" expects a string: preparing, working, waiting, reviewing or done (got %s)`, got)
		case "step", "steps":
			return fmt.Errorf(`arguments: field %q expects an integer (got %s)`, field, got)
		case "urgent":
			return fmt.Errorf(`arguments: field "urgent" expects a boolean (got %s)`, got)
		case "text", "delivery_pr", "quiet_until", "head", "artifact_ref", "verdict", "report_id", "report_todo_id":
			return fmt.Errorf(`arguments: field %q expects a string (got %s); example: %s`, field, got, WorkerReportMinimalExample)
		default:
			if field != "" && field != "arguments" {
				return fmt.Errorf(`arguments: field %q has invalid JSON type (got %s)%s`, field, got, reportFieldExample(WorkerReportMinimalExample))
			}
			return fmt.Errorf(`arguments: expected a JSON object (got %s); example: %s`, got, WorkerReportMinimalExample)
		}
	}
	return fmt.Errorf(`arguments: invalid JSON (%v); pass a valid JSON object (or stdin "-" / --json-file), e.g. %s`, err, WorkerReportMinimalExample)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
