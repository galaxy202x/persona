//persona:layer library
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// HealthState is the single authoritative backup health classification.
type HealthState string

const (
	HealthHealthy      HealthState = "healthy"
	HealthDegraded     HealthState = "degraded"
	HealthStale        HealthState = "stale"
	HealthFailed       HealthState = "failed"
	HealthUnconfigured HealthState = "unconfigured"
)

// ReportKind distinguishes the two supported status.json formats parsed at the file boundary.
type ReportKind string

const (
	ReportKindNone             ReportKind = "none"
	ReportKindOperatorCommands ReportKind = "operator_commands"
	ReportKindSnapshot         ReportKind = "snapshot"
)

// ReplicationState represents local or off-site/remote backup replication status without nullable booleans.
type ReplicationState string

const (
	ReplicationNotConfigured ReplicationState = "not_configured"
	ReplicationOK            ReplicationState = "ok"
	ReplicationFailed        ReplicationState = "failed"
)

// CommandOutcome classifies one persona_backup.py command entry.
type CommandOutcome string

const (
	OutcomeNeverRun CommandOutcome = "never_run"
	OutcomeOK       CommandOutcome = "ok"
	OutcomeFailed   CommandOutcome = "failed"
	OutcomeSkipped  CommandOutcome = "skipped"
)

// ProblemCode is a stable machine code for each detected backup problem.
type ProblemCode string

const (
	ProblemMissingFile      ProblemCode = "status_missing"
	ProblemPermissionDenied ProblemCode = "permission_denied"
	ProblemReadError        ProblemCode = "read_error"
	ProblemInvalidJSON      ProblemCode = "invalid_json"
	ProblemNeverSucceeded   ProblemCode = "never_succeeded"
	ProblemStaleBackup      ProblemCode = "stale_backup"
	ProblemLocalFailed      ProblemCode = "local_failed"
	ProblemRemoteFailed     ProblemCode = "remote_failed"
	ProblemCommandFailed    ProblemCode = "command_failed"
	ProblemInvalidTimestamp ProblemCode = "invalid_timestamp"
	ProblemUnknownFormat    ProblemCode = "unknown_format"
)

// Problem describes one concrete backup issue with a stable code and sanitized detail.
type Problem struct {
	Code    ProblemCode
	Command string // non-empty when tied to a specific persona_backup.py subcommand
	Detail  string
}

// DBArtifact summarizes one dumped database from a single-snapshot status.json.
type DBArtifact struct {
	Name       string
	SizeBytes  int64
	TOCEntries int
}

// SnapshotCounts holds retained snapshot counts and disk usage.
type SnapshotCounts struct {
	DBDaily    int
	DBWeekly   int
	FilesDaily int
	TotalDisk  string
}

// CommandSummary holds one subcommand's parsed state from scripts/operations/persona_backup.py.
type CommandSummary struct {
	Name                string
	Outcome             CommandOutcome
	LastSuccess         *time.Time
	LastEnd             *time.Time
	LastFailure         *time.Time
	LastSeconds         float64
	ConsecutiveFailures int
	LastError           string
}

// BackupReport is the immutable, fully validated domain view of Hub backup health.
type BackupReport struct {
	Kind         ReportKind
	Health       HealthState
	StatusPath   string
	EvaluatedAt  time.Time
	LastSuccess  *time.Time
	LastRun      *time.Time
	DurationSec  float64
	SnapshotID   string
	WeekTag      string
	LocalState   ReplicationState
	RemoteState  ReplicationState
	LocalCounts  *SnapshotCounts
	RemoteCounts *SnapshotCounts
	RemoteSec    float64
	Databases    []DBArtifact
	Commands     []CommandSummary
	Problems     []Problem
	SandboxHint  bool
}

var operatorCommandOrder = []string{
	"run",
	"dr-daily",
	"prune",
	"copy-offsite",
	"check",
	"check-offsite",
	"drill",
}

// NeedsInboxAlert reports whether the current health state should surface in the Persona Inbox.
func (r BackupReport) NeedsInboxAlert(cfg Config) bool {
	switch r.Health {
	case HealthFailed, HealthStale:
		return true
	case HealthDegraded:
		return cfg.AlertOnDegraded
	case HealthHealthy, HealthUnconfigured:
		return false
	default:
		return false
	}
}

// AlertFingerprint returns a deterministic key for Inbox deduplication so the same incident
// does not re-spam while any new failure or state escalation updates the open thread.
func (r BackupReport) AlertFingerprint() string {
	var b strings.Builder
	b.WriteString(string(r.Health))
	b.WriteByte('|')
	b.WriteString(r.SnapshotID)
	b.WriteByte('|')
	if r.LastRun != nil {
		b.WriteString(r.LastRun.UTC().Format(time.RFC3339))
	}
	b.WriteByte('|')
	if r.LastSuccess != nil {
		b.WriteString(r.LastSuccess.UTC().Format(time.RFC3339))
	}
	for _, p := range r.Problems {
		b.WriteByte('|')
		b.WriteString(string(p.Code))
		b.WriteByte(':')
		b.WriteString(p.Command)
		b.WriteByte(':')
		b.WriteString(p.Detail)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}

// EvaluateStatus reads and validates status.json once at the boundary, returning a typed BackupReport.
func EvaluateStatus(raw []byte, readErr error, cfg Config, now time.Time) BackupReport {
	report := BackupReport{
		Kind:        ReportKindNone,
		StatusPath:  cfg.StatusFile,
		EvaluatedAt: now.UTC(),
		LocalState:  ReplicationNotConfigured,
		RemoteState: ReplicationNotConfigured,
	}
	if strings.TrimSpace(cfg.StatusFile) == "" {
		report.Health = HealthUnconfigured
		report.Problems = []Problem{{Code: ProblemMissingFile, Detail: "status_file is not configured"}}
		return report
	}
	if readErr != nil {
		switch {
		case errors.Is(readErr, os.ErrNotExist):
			report.Health = HealthUnconfigured
			report.Problems = []Problem{{Code: ProblemMissingFile, Detail: "status file not found"}}
		case errors.Is(readErr, os.ErrPermission):
			report.Health = HealthFailed
			report.SandboxHint = true
			report.Problems = []Problem{{Code: ProblemPermissionDenied, Detail: RedactSensitive(readErr.Error())}}
		default:
			report.Health = HealthFailed
			report.Problems = []Problem{{Code: ProblemReadError, Detail: RedactSensitive(readErr.Error())}}
		}
		return report
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || top == nil {
		report.Health = HealthFailed
		msg := "invalid JSON object"
		if err != nil {
			msg = RedactSensitive(err.Error())
		}
		report.Problems = []Problem{{Code: ProblemInvalidJSON, Detail: msg}}
		return report
	}
	if len(top) == 0 {
		report.Health = HealthUnconfigured
		report.Problems = []Problem{{Code: ProblemNeverSucceeded, Detail: "status file is empty"}}
		return report
	}

	if isSnapshotFormat(top) {
		return evaluateSnapshotFormat(raw, report, cfg, now)
	}
	if isOperatorCommandsFormat(top) {
		return evaluateOperatorCommandsFormat(top, report, cfg, now)
	}

	report.Health = HealthFailed
	report.Problems = []Problem{{Code: ProblemUnknownFormat, Detail: "unrecognized backup status.json schema"}}
	return report
}

func isSnapshotFormat(top map[string]json.RawMessage) bool {
	_, hasLocalOK := top["local_ok"]
	_, hasSnapshot := top["snapshot"]
	_, hasStarted := top["started_at"]
	return hasLocalOK || (hasSnapshot && hasStarted)
}

func isOperatorCommandsFormat(top map[string]json.RawMessage) bool {
	for _, cmd := range operatorCommandOrder {
		if _, ok := top[cmd]; ok {
			return true
		}
	}
	return false
}

type rawSnapshotStatus struct {
	Snapshot      string  `json:"snapshot"`
	Week          string  `json:"week"`
	StartedAt     string  `json:"started_at"`
	LastSuccessAt string  `json:"last_success_at"`
	LocalOK       *bool   `json:"local_ok"`
	RemoteOK      *bool   `json:"remote_ok"`
	Error         *string `json:"error"`
	DurationSec   float64 `json:"duration_sec"`
	DB            []struct {
		DBName     string `json:"db_name"`
		SizeBytes  int64  `json:"size_bytes"`
		TOCEntries int    `json:"toc_entries"`
	} `json:"db"`
	LocalCounts *struct {
		DBDaily    int    `json:"db_daily"`
		DBWeekly   int    `json:"db_weekly"`
		FilesDaily int    `json:"files_daily"`
		TotalDisk  string `json:"total_disk"`
	} `json:"local_counts"`
	Remote *struct {
		DurationSec      float64 `json:"duration_sec"`
		RemoteDBDaily    any     `json:"remote_db_daily"`
		RemoteDBWeekly   any     `json:"remote_db_weekly"`
		RemoteFilesDaily any     `json:"remote_files_daily"`
		RemoteTotalDU    string  `json:"remote_total_du"`
	} `json:"remote"`
}

func evaluateSnapshotFormat(raw []byte, report BackupReport, cfg Config, now time.Time) BackupReport {
	var in rawSnapshotStatus
	if err := json.Unmarshal(raw, &in); err != nil {
		report.Health = HealthFailed
		report.Problems = []Problem{{Code: ProblemInvalidJSON, Detail: RedactSensitive(err.Error())}}
		return report
	}

	report.Kind = ReportKindSnapshot
	report.SnapshotID = strings.TrimSpace(in.Snapshot)
	report.WeekTag = strings.TrimSpace(in.Week)
	report.DurationSec = in.DurationSec

	var startedAt *time.Time
	if strings.TrimSpace(in.StartedAt) != "" {
		if ts, ok := parseTimestamp(in.StartedAt); ok {
			startedAt = &ts
			report.LastRun = &ts
		} else {
			report.Problems = append(report.Problems, Problem{
				Code:   ProblemInvalidTimestamp,
				Detail: "invalid started_at timestamp",
			})
		}
	}

	if in.LocalOK != nil {
		if *in.LocalOK {
			report.LocalState = ReplicationOK
		} else {
			report.LocalState = ReplicationFailed
		}
	}
	if in.RemoteOK != nil {
		if *in.RemoteOK {
			report.RemoteState = ReplicationOK
		} else {
			report.RemoteState = ReplicationFailed
		}
	}

	for _, d := range in.DB {
		if strings.TrimSpace(d.DBName) == "" {
			continue
		}
		report.Databases = append(report.Databases, DBArtifact{
			Name:       d.DBName,
			SizeBytes:  d.SizeBytes,
			TOCEntries: d.TOCEntries,
		})
	}
	if in.LocalCounts != nil {
		report.LocalCounts = &SnapshotCounts{
			DBDaily:    in.LocalCounts.DBDaily,
			DBWeekly:   in.LocalCounts.DBWeekly,
			FilesDaily: in.LocalCounts.FilesDaily,
			TotalDisk:  strings.TrimSpace(in.LocalCounts.TotalDisk),
		}
	}
	if in.Remote != nil {
		report.RemoteSec = in.Remote.DurationSec
		report.RemoteCounts = &SnapshotCounts{
			DBDaily:    parseFlexInt(in.Remote.RemoteDBDaily),
			DBWeekly:   parseFlexInt(in.Remote.RemoteDBWeekly),
			FilesDaily: parseFlexInt(in.Remote.RemoteFilesDaily),
			TotalDisk:  strings.TrimSpace(in.Remote.RemoteTotalDU),
		}
	}

	errText := ""
	if in.Error != nil {
		errText = strings.TrimSpace(RedactSensitive(*in.Error))
	}

	if report.LocalState == ReplicationOK && startedAt != nil {
		ts := *startedAt
		report.LastSuccess = &ts
	} else if strings.TrimSpace(in.LastSuccessAt) != "" {
		if ts, ok := parseTimestamp(in.LastSuccessAt); ok {
			report.LastSuccess = &ts
		}
	}

	if report.LocalState == ReplicationFailed {
		detail := errText
		if detail == "" {
			detail = "local backup failed"
		}
		report.Problems = append(report.Problems, Problem{Code: ProblemLocalFailed, Detail: detail})
	}
	if report.RemoteState == ReplicationFailed {
		detail := errText
		if detail == "" {
			detail = "off-site backup sync failed"
		}
		report.Problems = append(report.Problems, Problem{Code: ProblemRemoteFailed, Detail: detail})
	}

	stale := false
	if report.LastSuccess == nil {
		if report.LocalState != ReplicationFailed {
			report.Problems = append(report.Problems, Problem{Code: ProblemNeverSucceeded, Detail: "no successful backup recorded"})
		}
	} else {
		ageHours := now.UTC().Sub(report.LastSuccess.UTC()).Hours()
		if ageHours > float64(cfg.StaleAfterHours) {
			stale = true
			report.Problems = append(report.Problems, Problem{
				Code:   ProblemStaleBackup,
				Detail: fmt.Sprintf("%.1fh since last backup (limit %dh)", ageHours, cfg.StaleAfterHours),
			})
		}
	}

	switch {
	case report.LocalState == ReplicationFailed:
		report.Health = HealthFailed
	case report.LastSuccess == nil:
		report.Health = HealthFailed
	case stale:
		report.Health = HealthStale
	case report.RemoteState == ReplicationFailed:
		report.Health = HealthDegraded
	case errText != "":
		report.Problems = append(report.Problems, Problem{Code: ProblemLocalFailed, Detail: errText})
		report.Health = HealthFailed
	default:
		report.Health = HealthHealthy
	}
	return report
}

type rawOperatorCommand struct {
	LastResult          string  `json:"last_result"`
	LastSuccess         string  `json:"last_success"`
	LastEnd             string  `json:"last_end"`
	LastFailure         string  `json:"last_failure"`
	LastSeconds         float64 `json:"last_seconds"`
	ConsecutiveFailures int     `json:"consecutive_failures"`
	LastError           string  `json:"last_error"`
}

func evaluateOperatorCommandsFormat(top map[string]json.RawMessage, report BackupReport, cfg Config, now time.Time) BackupReport {
	report.Kind = ReportKindOperatorCommands

	names := make([]string, 0, len(operatorCommandOrder)+len(top))
	seen := make(map[string]struct{}, len(operatorCommandOrder))
	for _, n := range operatorCommandOrder {
		names = append(names, n)
		seen[n] = struct{}{}
	}
	extra := make([]string, 0)
	for k := range top {
		if _, ok := seen[k]; !ok {
			extra = append(extra, k)
		}
	}
	slices.Sort(extra)
	names = append(names, extra...)

	var (
		hasPrimaryFailure bool
		hasOffsiteFailure bool
		hasOtherFailure   bool
	)

	for _, name := range names {
		rawEntry, exists := top[name]
		if !exists {
			continue
		}
		var in rawOperatorCommand
		if err := json.Unmarshal(rawEntry, &in); err != nil {
			report.Problems = append(report.Problems, Problem{
				Code:    ProblemInvalidJSON,
				Command: name,
				Detail:  fmt.Sprintf("%s entry is malformed", name),
			})
			hasOtherFailure = true
			continue
		}

		cmd := CommandSummary{
			Name:                name,
			Outcome:             parseCommandOutcome(in.LastResult),
			LastSeconds:         in.LastSeconds,
			ConsecutiveFailures: max(in.ConsecutiveFailures, 0),
			LastError:           strings.TrimSpace(RedactSensitive(in.LastError)),
		}
		if strings.TrimSpace(in.LastSuccess) != "" {
			if ts, ok := parseTimestamp(in.LastSuccess); ok {
				cmd.LastSuccess = &ts
			} else if name == "run" {
				report.Problems = append(report.Problems, Problem{
					Code:    ProblemInvalidTimestamp,
					Command: name,
					Detail:  "run has invalid last_success timestamp",
				})
			}
		}
		if strings.TrimSpace(in.LastEnd) != "" {
			if ts, ok := parseTimestamp(in.LastEnd); ok {
				cmd.LastEnd = &ts
				if report.LastRun == nil || ts.After(*report.LastRun) {
					t := ts
					report.LastRun = &t
				}
			}
		}
		if strings.TrimSpace(in.LastFailure) != "" {
			if ts, ok := parseTimestamp(in.LastFailure); ok {
				cmd.LastFailure = &ts
			}
		}

		report.Commands = append(report.Commands, cmd)

		if name == "run" {
			report.DurationSec = cmd.LastSeconds
			if cmd.LastSuccess != nil {
				ts := *cmd.LastSuccess
				report.LastSuccess = &ts
			}
			switch cmd.Outcome {
			case OutcomeOK:
				report.LocalState = ReplicationOK
			case OutcomeFailed:
				report.LocalState = ReplicationFailed
			}
		}
		if name == "copy-offsite" {
			switch cmd.Outcome {
			case OutcomeOK:
				report.RemoteState = ReplicationOK
			case OutcomeFailed:
				report.RemoteState = ReplicationFailed
			}
		}

		if cmd.Outcome == OutcomeFailed || cmd.ConsecutiveFailures > 0 {
			detail := cmd.LastError
			if detail == "" {
				detail = fmt.Sprintf("%s failed (%d in a row)", name, max(cmd.ConsecutiveFailures, 1))
			}
			code := ProblemCommandFailed
			if name == "copy-offsite" {
				code = ProblemRemoteFailed
				hasOffsiteFailure = true
			} else if name == "run" {
				code = ProblemLocalFailed
				hasPrimaryFailure = true
			} else {
				hasOtherFailure = true
			}
			report.Problems = append(report.Problems, Problem{
				Code:    code,
				Command: name,
				Detail:  detail,
			})
		}
	}

	stale := false
	if report.LastSuccess == nil {
		report.Problems = append(report.Problems, Problem{
			Code:    ProblemNeverSucceeded,
			Command: "run",
			Detail:  "primary backup run has never succeeded",
		})
	} else {
		ageHours := now.UTC().Sub(report.LastSuccess.UTC()).Hours()
		if ageHours > float64(cfg.StaleAfterHours) {
			stale = true
			report.Problems = append(report.Problems, Problem{
				Code:    ProblemStaleBackup,
				Command: "run",
				Detail:  fmt.Sprintf("%.1fh since last successful run (limit %dh)", ageHours, cfg.StaleAfterHours),
			})
		}
	}

	switch {
	case hasPrimaryFailure || hasOtherFailure || report.LastSuccess == nil:
		report.Health = HealthFailed
	case stale:
		report.Health = HealthStale
	case hasOffsiteFailure:
		report.Health = HealthDegraded
	default:
		report.Health = HealthHealthy
	}
	return report
}

func parseCommandOutcome(raw string) CommandOutcome {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "ok":
		return OutcomeOK
	case "failed":
		return OutcomeFailed
	case "skipped":
		return OutcomeSkipped
	default:
		return OutcomeNeverRun
	}
}

func parseTimestamp(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05Z0700",
		"2006-01-02 15:04:05-0700",
	} {
		if ts, err := time.Parse(layout, s); err == nil {
			return ts, true
		}
	}
	return time.Time{}, false
}

func parseFlexInt(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(x))
		if err == nil {
			return n
		}
	}
	return 0
}
