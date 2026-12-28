package modelpool

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TerminalPicks lives with the resident switch state. The lock protects only
// snapshots; a write reservation and the pane lock serialize the actual input.
type TerminalPicks struct {
	mu          sync.Mutex
	permissions map[string]terminalPermission
	efforts     map[string]effortChange
	confirmed   map[string]terminalEffort
	left        map[string]leftMode // by pane
}

// TerminalPort supplies the process, input and storage effects for one node
// connection. No connection or callback is retained in the resident book.
type TerminalPort interface {
	terminalHost
	terminalModes
	terminalInput
	terminalEffortDriver
	terminalQueue
}

type terminalHost interface {
	Agent(string) (host.Agent, bool)
	AgentProcess(string) (int, string)
	ProcessAlive(int, string) bool
	ProcessUnknownError() error
	ProbeWait() time.Duration
	ReadPane(context.Context, string, string, int) (string, error)
	PaneHost(string) (host.Host, host.PaneRef, error)
	RefreshHost(context.Context, host.Host) error
	Logf(string, ...any)
}

type terminalModes interface {
	ReportModeRestart(id, mode, outcome, reason string)
	GuestInfo(string) GuestInfo
	IsDispatchReadonly(string) bool
	Refuse(string, string, json.RawMessage) error
	RefuseI18n(context.Context, string, string, json.RawMessage) error
	NoPaneForModes(string) error
	NoteModes(id, mode, effort string)
	ModesOf(string) (string, string)
	TakeModesInput(string) func()
	DriveModes(string) func()
	TuiSetMode(context.Context, string, string, string) (bool, error)
	PreservePlanThen(id, prevMode, newMode string)
	FollowResumeMode(id, mode string)
	SwitchingRefusal(string) error
	ValidModes(mode, effort string) error
}

type terminalInput interface {
	TerminalInputHeld(text string) bool
	ModelQueuePane(id, pane, agent string) bool
	AgentsListRefusal(string) error
	AwaitingInput(string) bool
	DialogRefusal(string) error
	PaneGone(error) bool
	Finished(error) bool
	UnreadBox() error
	TryWrite(string) (func(), bool)
	TryModesInput(string) (func(), bool)
	InFlight(string) bool
	Restarting(string) bool
	Driving(string) bool
	NeedsRestart(id, mode string) bool
	NotifySoon()
	NotifyEffortChange()
	HookProcess(string) (int, string)
	ValidateRoute(context.Context, string, string) error
}

type terminalEffortDriver interface {
	Launcher(string) string
	CurrentModel(id string) (launcher, model string)
	ResolveModel(context.Context, string, string) (string, error)
	LiveProcess(context.Context, string) (int, string)
	ModelArg(launcher, model string) string
	ManagedLauncher(string) (proto.ManagedLauncher, bool)
	CachedModels(string) (proto.LauncherModels, bool)
	ProcessEffort(int) string
	CheckEffortPane(context.Context, string) error
	StrayPicker(context.Context, string) (bool, error)
	PaneDialogRefusal(context.Context, string) error
	DriveEffort(context.Context, string, string, string) error
	ConfirmModelEffort(id, effort string)
}

type terminalQueue interface {
	QueuedModel(string) *recordwire.QueuedModel
	PutQueuedModel(string, *recordwire.QueuedModel)
	StartRetry(id string, at time.Time, status string)
	ClearRetry(string)
	Backoff(string, *recordwire.QueuedModel)
	ApplyModel(context.Context, string, string, string, *recordwire.QueuedModel) (bool, string, error)
}

// TerminalEdits coordinates the session's three interdependent choices.
type TerminalEdits struct {
	port   TerminalPort
	picks  *TerminalPicks
	maxAge time.Duration
}

func NewTerminalEdits(port TerminalPort, picks *TerminalPicks, maxAge time.Duration) TerminalEdits {
	return TerminalEdits{port, picks, maxAge}
}

func editErrorCode(err error) string {
	var e *rpc.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// A delayed permission pick is not a grant. Like a bypass restart it belongs
// only to this live terminal, never to another process that resumes the id.
type terminalPermission struct {
	mode, pane string
	pid        int
	start      string
	at         time.Time
	failed     bool
}

func (s *TerminalPicks) Permission(id string) terminalPermission {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.permissions[id]
}

func (s *TerminalPicks) setPermission(id string, pick terminalPermission) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if pick.mode == "" {
		delete(s.permissions, id)
		return
	}
	if s.permissions == nil {
		s.permissions = make(map[string]terminalPermission)
	}
	s.permissions[id] = pick
}

// leftMode is a session whose last change of mode failed after a key, and the mode its terminal showed then.
type leftMode struct{ id, shown string }

func (s *TerminalPicks) leftMode(pane string) leftMode {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.left[pane]
}

func (s *TerminalPicks) setLeftMode(pane string, left leftMode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if left.id == "" {
		delete(s.left, pane)
		return
	}
	if s.left == nil {
		s.left = make(map[string]leftMode)
	}
	s.left[pane] = left
}

// effortChange keeps a busy Claude Code's requested effort separate from its confirmed effort.
// Clients that can retain a refused send can wait for the confirmed choice.
type effortChange struct {
	target string
	pane   string
	failed bool
	pid    int
	start  string
}

type terminalEffort struct {
	pane  string
	value string
	at    time.Time
}

func (s *TerminalPicks) EffortChange(id string) effortChange {
	change, _ := s.terminalEfforts(id)
	return change
}

func (s *TerminalPicks) terminalEfforts(id string) (effortChange, terminalEffort) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.efforts[id], s.confirmed[id]
}

func (s *TerminalPicks) SetEffortChange(id string, change effortChange) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if change.target == "" {
		delete(s.efforts, id)
		return
	}
	if s.efforts == nil {
		s.efforts = make(map[string]effortChange)
	}
	s.efforts[id] = change
}

// The confirming picker can finish on a disconnected Node. Store its result and lift the barrier together so
// every subsequent connection can list the confirmed value, even if no Node was serving when the picker finished.
func (s *TerminalPicks) confirmTerminalEffort(id, pane, effort string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.confirmed == nil {
		s.confirmed = make(map[string]terminalEffort)
	}
	s.confirmed[id] = terminalEffort{pane: pane, value: effort, at: time.Now()}
	delete(s.efforts, id)
}

func (p terminalPermission) Mode() string { return p.mode }
func (p terminalPermission) Failed() bool { return p.failed }
func (c effortChange) Target() string     { return c.target }
func (c effortChange) Failed() bool       { return c.failed }
func NewEffortChange(target, pane string, failed bool) effortChange {
	return effortChange{target: target, pane: pane, failed: failed}
}

// EffortSnapshot returns the effective level only for the confirming pane.
func (s *TerminalPicks) EffortSnapshot(id, pane string) (string, time.Time) {
	_, confirmed := s.terminalEfforts(id)
	if confirmed.pane != pane {
		return "", time.Time{}
	}
	return confirmed.value, confirmed.at
}

// ProjectEffort reads pending and confirmed levels in the same critical section.
func (s *TerminalPicks) ProjectEffort(row *proto.Session) (string, time.Time) {
	change, confirmed := s.terminalEfforts(row.SessionID)
	if change.target != "" {
		row.PendingEffort = &change.target
		row.EffortChangeFailed = change.failed
	}
	if row.Agent != "claude" || row.PaneID != confirmed.pane {
		return "", time.Time{}
	}
	return confirmed.value, confirmed.at
}
