//persona:layer library
package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	ConnectorID = "hubbackup"
	AlertThread = "hub-backup:health"
	AlertKind   = "backup_alert"
)

func (s *service) connectorHandler() ext.Handler {
	return ext.Methods{
		"status":        ext.Method(s.connStatus),
		"inbox.collect": ext.Method(s.connInboxCollect),
		"inbox.settle":  ext.Method(s.connInboxSettle),
	}.For(ConnectorID)
}

func (s *service) connStatus(ctx context.Context, _ wire.ConnectorParams) (wire.ConnectorStatus, error) {
	if err := ctx.Err(); err != nil {
		return wire.ConnectorStatus{}, err
	}
	cfg := s.currentConfig()
	report := s.evaluate(cfg)
	words := wordsFor(s.currentLocale())

	st := wire.ConnectorStatus{
		Via:     cfg.StatusFile,
		Account: healthLabel(words, report.Health),
	}
	if report.LastSuccess != nil {
		st.LastSync = report.LastSuccess.UTC()
	}

	switch report.Health {
	case HealthHealthy:
		st.State = wire.ConnectorStateOk
	case HealthUnconfigured:
		st.State = wire.ConnectorStateNotConfigured
		st.Error = words.text("card_unconfigured")
		st.Guide = []string{words.text("setup_hint")}
	case HealthDegraded, HealthStale, HealthFailed:
		// Keep connector state "ok" so the Hub continues calling inbox.collect to deliver
		// backup failure, staleness, and degradation alerts (extmgr/inbox_read.go skips
		// connectors whose state is "error").
		st.State = wire.ConnectorStateOk
		if summary := summarizeProblems(report.Problems); summary != "" {
			st.Account = truncateRunes(fmt.Sprintf("%s · %s", healthLabel(words, report.Health), summary), 160)
		}
		if report.SandboxHint {
			st.Guide = []string{words.text("sandbox_hint")}
		}
	default:
		st.State = wire.ConnectorStateOk
	}
	return st, nil
}

func (s *service) connInboxCollect(ctx context.Context, _ wire.ConnectorParams) (wire.ConnectorCollectResult, error) {
	if err := ctx.Err(); err != nil {
		return wire.ConnectorCollectResult{}, err
	}
	cfg := s.currentConfig()
	report := s.evaluate(cfg)
	if !report.NeedsInboxAlert(cfg) {
		return wire.ConnectorCollectResult{}, nil
	}

	words := wordsFor(s.currentLocale())
	title := alertTitle(words, report.Health)
	preview := summarizeProblems(report.Problems)
	if preview == "" {
		preview = healthLabel(words, report.Health)
	}

	eventAt := report.EvaluatedAt
	if report.LastRun != nil {
		eventAt = report.LastRun.UTC()
	}

	tier := wire.ConnectorTierAction
	if cfg.TriageRules != "" {
		// Let the Hub triage model apply the user's custom source rules while keeping
		// Extra.RuleTier as the fallback when no triage model is configured.
		tier = ""
	}

	thing := wire.ConnectorInboxThing{
		Thread:  AlertThread,
		Kind:    AlertKind,
		Label:   words.text("alert_label"),
		Title:   title,
		Sender:  words.text("alert_sender"),
		Preview: truncateRunes(preview, 240),
		Context: formatAlertContext(words, report, cfg),
		At:      eventAt,
		Last:    report.AlertFingerprint(),
		Tier:    tier,
		Why:     truncateRunes(preview, 200),
		Rules:   cfg.TriageRules,
		Extra:   &wire.ConnectorThingExtra{RuleTier: wire.ConnectorTierAction},
	}
	return wire.ConnectorCollectResult{Things: []wire.ConnectorInboxThing{thing}}, nil
}

func (s *service) connInboxSettle(ctx context.Context, p wire.ConnectorSettleParams) (wire.ConnectorSettled, error) {
	if err := ctx.Err(); err != nil {
		return wire.ConnectorSettled{}, err
	}
	if len(p.Threads) == 0 {
		return wire.ConnectorSettled{}, nil
	}
	cfg := s.currentConfig()
	report := s.evaluate(cfg)
	if report.NeedsInboxAlert(cfg) {
		return wire.ConnectorSettled{}, nil
	}

	words := wordsFor(s.currentLocale())
	settled := make(map[string]string, 1)
	for _, thread := range p.Threads {
		if thread == AlertThread {
			settled[thread] = words.text("settled_healthy")
		}
	}
	if len(settled) == 0 {
		return wire.ConnectorSettled{}, nil
	}
	return wire.ConnectorSettled{Settled: settled}, nil
}

func alertTitle(words copyTable, h HealthState) string {
	switch h {
	case HealthStale:
		return words.text("alert_title_stale")
	case HealthDegraded:
		return words.text("alert_title_degraded")
	default:
		return words.text("alert_title_failed")
	}
}

func summarizeProblems(problems []Problem) string {
	if len(problems) == 0 {
		return ""
	}
	parts := make([]string, 0, min(len(problems), 3))
	for i, p := range problems {
		if i >= 3 {
			break
		}
		if p.Command != "" {
			parts = append(parts, fmt.Sprintf("%s: %s", p.Command, p.Detail))
		} else {
			parts = append(parts, p.Detail)
		}
	}
	return truncateRunes(strings.Join(parts, "; "), 240)
}

func formatAlertContext(words copyTable, report BackupReport, cfg Config) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s\n", words.text("status_label"), healthLabel(words, report.Health))
	fmt.Fprintf(&b, "%s: %s (%s)\n", words.text("last_success"), formatTimestamp(report.LastSuccess), formatAge(words, report.LastSuccess, report.EvaluatedAt))
	if report.SnapshotID != "" {
		fmt.Fprintf(&b, "%s: %s\n", words.text("snapshot"), report.SnapshotID)
	}
	if len(report.Problems) > 0 {
		b.WriteString(words.text("sec_problems"))
		b.WriteString(":\n")
		for _, p := range report.Problems {
			if p.Command != "" {
				fmt.Fprintf(&b, "- [%s] %s: %s\n", p.Code, p.Command, p.Detail)
			} else {
				fmt.Fprintf(&b, "- [%s] %s\n", p.Code, p.Detail)
			}
		}
	}
	if report.SandboxHint {
		b.WriteString(words.text("sandbox_hint"))
		b.WriteByte('\n')
	}
	if cfg.SystemdUnit.Enabled() {
		fmt.Fprintf(&b, "systemd_unit: %s\n", cfg.SystemdUnit.String())
	}
	return truncateRunes(strings.TrimSpace(b.String()), 1600)
}
