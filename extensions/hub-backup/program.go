//persona:layer library
package main

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	ExtensionID     = "hub-backup"
	ScheduleIDDaily = "daily-backup"
)

type deps struct {
	now       func() time.Time
	homeDir   func() (string, error)
	readFile  func(path string, maxBytes int64) ([]byte, error)
	readTail  func(path string, maxLines int) ([]string, error)
	triggerer TriggerRunner
	cmdExec   CommandExecutor
}

func defaultDeps() deps {
	return deps{
		now:       time.Now,
		homeDir:   os.UserHomeDir,
		readFile:  readBoundedFile,
		readTail:  readTailLines,
		triggerer: newSystemdRunner(),
		cmdExec:   osCommandExecutor{},
	}
}

type service struct {
	deps   deps
	engine *BackupEngine
	config atomic.Pointer[Config]
	locale atomic.Pointer[string]

	lifeMu  sync.RWMutex
	lifeCtx context.Context
	hub     *ext.Hub
}

func newService(d deps) *service {
	s := &service{
		deps:    d,
		engine:  newBackupEngine(d.cmdExec, d.now, d.homeDir),
		lifeCtx: context.Background(),
	}
	home, _ := d.homeDir()
	def, _ := ParseConfig(nil, home)
	s.config.Store(&def)
	loc := "en"
	s.locale.Store(&loc)
	return s
}

// Program returns the Persona extension program for hub-backup.
func Program() ext.Program {
	return programWithDeps(defaultDeps())
}

func programWithDeps(d deps) ext.Program {
	svc := newService(d)
	return ext.Program{
		ID:       ExtensionID,
		Version:  version,
		Manifest: manifest,
		Init: func(ctx context.Context, init *ext.Init, hub *ext.Hub) (map[string]any, error) {
			if init == nil {
				return nil, errors.New("hub-backup: nil init params")
			}
			home, _ := svc.deps.homeDir()
			cfg, err := ParseConfig(init.InitializeParams.Config, home)
			if err != nil {
				return nil, err
			}
			svc.config.Store(&cfg)
			if init.Hub.Locale != "" {
				svc.setLocale(init.Hub.Locale)
			}
			svc.lifeMu.Lock()
			if ctx != nil {
				svc.lifeCtx = ctx
			}
			svc.hub = hub
			svc.lifeMu.Unlock()
			return nil, nil
		},
		UI: map[string]ext.Page{
			PageID:     {Render: svc.renderUI, Action: svc.handleAction},
			OverviewID: {Render: svc.renderUI},
		},
		Namespaces: map[string]ext.Handler{
			"connector": svc.connectorHandler(),
		},
		Schedules: map[string]ext.ScheduleRunner{
			ScheduleIDDaily: svc.handleSchedule,
		},
	}
}

func (s *service) currentConfig() Config {
	if c := s.config.Load(); c != nil {
		return *c
	}
	return Config{}
}

func (s *service) currentLocale() string {
	if l := s.locale.Load(); l != nil && *l != "" {
		return *l
	}
	return "en"
}

func (s *service) setLocale(locale string) {
	if locale != "" {
		l := locale
		s.locale.Store(&l)
	}
}

func (s *service) runtimeContextAndHub() (context.Context, *ext.Hub) {
	s.lifeMu.RLock()
	defer s.lifeMu.RUnlock()
	if s.lifeCtx == nil {
		return context.Background(), s.hub
	}
	return s.lifeCtx, s.hub
}

func (s *service) evaluate(cfg Config) BackupReport {
	var (
		raw []byte
		err error
	)
	if cfg.StatusFile != "" {
		raw, err = s.deps.readFile(cfg.StatusFile, maxStatusFileBytes)
	}
	return EvaluateStatus(raw, err, cfg, s.deps.now())
}

func (s *service) notifyStateChange(hub *ext.Hub, phase BackupPhase, done *EngineOutcome) {
	if hub == nil {
		_, hub = s.runtimeContextAndHub()
	}
	if hub == nil {
		return
	}
	if done != nil {
		_ = hub.Busy(0)
		_ = hub.Invalidate("")
		_ = hub.ConnectorChanged(ConnectorID, wire.ConnectorScopeInbox)
		return
	}
	if phase == PhasePreflight {
		_ = hub.Busy(1)
	}
	_ = hub.Invalidate("")
}

func (s *service) renderUI(ctx context.Context, req *ext.UIRequest) (*wire.View, error) {
	if req == nil {
		return nil, errors.New("hub-backup: nil UI request")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	s.setLocale(req.Locale)
	cfg := s.currentConfig()
	report := s.evaluate(cfg)
	runSnap := s.engine.Snapshot()

	var (
		logLines []string
		logErr   error
	)
	if req.Contribution != OverviewID && cfg.LogFile != "" && cfg.LogTailLines > 0 {
		logLines, logErr = s.deps.readTail(cfg.LogFile, cfg.LogTailLines)
	}
	return renderView(req.UIParams, report, cfg, runSnap, logLines, logErr), nil
}

func (s *service) handleAction(ctx context.Context, req *ext.UIRequest) (*wire.ActionResult, error) {
	if req == nil {
		return nil, errors.New("hub-backup: nil UI action request")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.setLocale(req.Locale)
	words := wordsFor(req.Locale)
	cfg := s.currentConfig()

	var toast string
	switch req.Action {
	case ActionRefresh, "":
		toast = words.text("toast_refreshed")
	case ActionRunBackup:
		switch cfg.Mode {
		case ModeBuiltin:
			lifeCtx, defaultHub := s.runtimeContextAndHub()
			notifyHub := req.Hub
			if notifyHub == nil {
				notifyHub = defaultHub
			}
			_, imm := s.engine.Start(lifeCtx, cfg, TriggerKindManual, func(phase BackupPhase, done *EngineOutcome) {
				s.notifyStateChange(notifyHub, phase, done)
			})
			toast = formatBuiltinStartToast(words, imm)
			if imm != nil && imm.Code != EngineOutcomeAlreadyRunning && notifyHub != nil {
				_ = notifyHub.ConnectorChanged(ConnectorID, wire.ConnectorScopeInbox)
			}
		case ModeExternal:
			res := s.deps.triggerer.Start(ctx, cfg.SystemdUnit)
			toast = formatTriggerToast(words, cfg.SystemdUnit, res)
		}
	default:
		return nil, &ext.Error{Code: "invalid", Message: "unknown action: " + req.Action}
	}

	view, err := s.renderUI(ctx, req)
	if err != nil {
		return nil, err
	}
	if req.Hub != nil {
		_ = req.Hub.Invalidate("")
		_ = req.Hub.ConnectorChanged(ConnectorID, "")
	}
	return &wire.ActionResult{View: view, Toast: toast}, nil
}

func (s *service) handleSchedule(ctx context.Context, hub *ext.Hub, p wire.ScheduleRunParams) (wire.ScheduleRunResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return wire.ScheduleRunResult{}, err
	}
	if p.Language != "" {
		s.setLocale(p.Language)
	}
	cfg := s.currentConfig()

	switch cfg.Mode {
	case ModeExternal:
		if !cfg.SystemdUnit.Enabled() {
			return wire.ScheduleRunResult{}, nil
		}
		res := s.deps.triggerer.Start(ctx, cfg.SystemdUnit)
		if res.Outcome == TriggerStarted {
			return wire.ScheduleRunResult{}, nil
		}
		return wire.ScheduleRunResult{}, &ext.Error{
			Code:    string(res.Outcome),
			Message: RedactSensitive(res.Detail),
		}

	case ModeBuiltin:
		lifeCtx, defaultHub := s.runtimeContextAndHub()
		notifyHub := hub
		if notifyHub == nil {
			notifyHub = defaultHub
		}
		done, imm := s.engine.Start(lifeCtx, cfg, TriggerKindScheduled, func(phase BackupPhase, fin *EngineOutcome) {
			s.notifyStateChange(notifyHub, phase, fin)
		})
		if imm != nil {
			if imm.Code == EngineOutcomeAlreadyRunning {
				return wire.ScheduleRunResult{}, nil
			}
			if notifyHub != nil {
				_ = notifyHub.Invalidate("")
				_ = notifyHub.ConnectorChanged(ConnectorID, wire.ConnectorScopeInbox)
			}
			return wire.ScheduleRunResult{}, &ext.Error{
				Code:    string(imm.Code),
				Message: RedactSensitive(imm.Detail),
			}
		}

		// Wait within the Hub's schedule.run RPC bound so normal runs report their exact verdict
		// while long multi-GB initial copies detach cleanly and report completion via status.json + Inbox.
		waitDur := scheduleRPCWaitCap
		if deadline, ok := ctx.Deadline(); ok {
			rem := time.Until(deadline) - scheduleRPCGrace
			if rem < 0 {
				rem = 0
			}
			if rem < waitDur {
				waitDur = rem
			}
		}
		if waitDur <= 0 {
			return wire.ScheduleRunResult{}, nil
		}

		timer := time.NewTimer(waitDur)
		defer timer.Stop()
		select {
		case outcome := <-done:
			switch outcome.Code {
			case EngineOutcomeOK:
				return wire.ScheduleRunResult{}, nil
			default:
				return wire.ScheduleRunResult{}, &ext.Error{
					Code:    string(outcome.Code),
					Message: RedactSensitive(outcome.Detail),
				}
			}
		case <-timer.C:
			// Backup is still running cleanly in the background; detach before the host RPC deadline.
			return wire.ScheduleRunResult{}, nil
		case <-ctx.Done():
			return wire.ScheduleRunResult{}, ctx.Err()
		}
	default:
		return wire.ScheduleRunResult{}, nil
	}
}

func formatBuiltinStartToast(words copyTable, imm *EngineOutcome) string {
	if imm == nil {
		return words.text("toast_builtin_started")
	}
	switch imm.Code {
	case EngineOutcomeAlreadyRunning:
		return words.text("toast_already_running")
	case EngineOutcomeSandboxBlocked:
		return words.text("toast_sandbox_blocked")
	default:
		return words.format("toast_builtin_failed", "{detail}", truncateRunes(imm.Detail, 160))
	}
}

func formatTriggerToast(words copyTable, unit SystemdUnit, res TriggerResult) string {
	switch res.Outcome {
	case TriggerStarted:
		return words.format("toast_started", "{unit}", unit.String())
	case TriggerDisabled:
		return words.text("toast_disabled")
	case TriggerUnsupportedOS:
		return words.text("toast_unsupported")
	case TriggerBinaryMissing:
		return words.text("toast_missing_bin")
	default:
		detail := truncateRunes(res.Detail, 160)
		return words.format("toast_failed", "{unit}", unit.String(), "{detail}", detail)
	}
}
