package node

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/compaction/discussion"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// stateFile remembers which sessions Persona started and with which launcher. It lives in the hub's Postgres:
// loaded with `state.load` when the node starts and written through with `state.put` events. A session in Sessions
// is Persona's (takesReport, close and decorate's StartedByPersona go by that): what the node only observes of the
// user's own sessions never goes in (ultracode.go keeps that in memory, #5510).
type stateFile struct {
	// persistMu orders each snapshot and Sessions mutation with its persist callback. Acquire it before mu and release
	// it only after persist returns; neither n.mu nor mu is held across persist. Node recovery/ultracode writers take
	// their recoveryPersistMu / ultracodeState.persistMu before this lock (releasing n.mu after their own snapshots),
	// and switchShare.drain releases switchShare.mu before adoptSwitch takes it.
	persistMu             sync.Mutex
	mu                    sync.Mutex
	visitorNotes          sync.Mutex              // noteVisitorProcesses alone, before the others
	Sessions              map[string]sessionState `json:"sessions"`
	olderStarts           map[string]bool
	startAliases          map[string]string
	provisionalGuestRooms map[string]string
	revokedGuests         map[string]revokedGuest
	revokedGuestRooms     map[string]revokedGuest
	// guestRooms indexes Sessions by non-empty GuestRoomID (room id -> session id) for hasGuestRoomID, which the session
	// list and the runtime host's events ask once per session: a scan of every record per call made those O(records x
	// sessions) under mu (#31687). Built by the first lookup; storeLocked and dropLocked set it to nil (rebuild) when a
	// write changes or removes a record's GuestRoomID, which only meeting rooms have.
	guestRooms      map[string]string
	pendingTaint    record.PendingTaintBook
	pendingBoundary record.PendingBoundaryBook
	persist         func(id string, v sessionState)
	onDelete        func(id string)
	// loading: the hub's copy has yet to come (Serve opens it before loadState runs, which closes it). Until then a
	// session missing from Sessions may still be Persona's. Nil once loaded.
	loading chan struct{}
}

type revokedGuest struct {
	kind string
	cwd  string
}

type sessionState struct {
	ModelSource modelhttp.Source `json:"model_source,omitzero"`
	// CodexGoalPause records that Persona, not the user, paused this goal and may resume it.
	CodexGoalPause *codexGoalPauseOwnership `json:"codex_goal_pause,omitempty"`

	VisitorProcess string `json:"visitor_process,omitempty"` // where Pi last ran a visitor's session
	SegmentRetired bool   `json:"segment_retired,omitempty"`
	// RetiredAtEpoch and MinSegmentEpoch are the segment's optional monotonic fence (#18578): the logical epoch its
	// last retirement named, and the lowest epoch a restore or send may still name once an activation sealed it.
	// A manager from before sends no segment_epoch and is never refused by them; neither ever goes down.
	RetiredAtEpoch         int64      `json:"retired_at_epoch,omitempty"`
	MinSegmentEpoch        int64      `json:"min_segment_epoch,omitempty"`
	SegmentOperation       string     `json:"segment_operation,omitempty"`
	SegmentInputs          []string   `json:"segment_inputs,omitempty"`
	TaskInstructions       string     `json:"task_instructions,omitempty"`
	TaskInstructionFile    string     `json:"task_instruction_file,omitempty"`
	TaskInstructionChannel string     `json:"task_instruction_channel,omitempty"`
	CreationID             string     `json:"creation_id,omitempty"`
	Incarnation            string     `json:"incarnation,omitempty"`
	TodoCreationID         string     `json:"todo_creation_id,omitempty"`
	Pane                   string     `json:"pane,omitempty"`
	paneRun                *time.Time // local to this node, a distinct identity per confirmed terminal launch
	ReclaimedHerdr         bool       `json:"reclaimed_herdr,omitempty"` // routing hint only, never a live binding
	// PersonaTab reports that Pane was opened by Persona itself (not adopted via Run Agent Here), so a herdr restart
	// that drops pane metadata tokens can safely restore persona_tab while the Agent is live there.
	PersonaTab        bool   `json:"persona_tab,omitempty"`
	Launcher          string `json:"launcher"`
	Model             string `json:"model,omitempty"`
	ModelFingerprint  string `json:"model_fingerprint,omitempty"`
	ModelEffort       string `json:"model_effort,omitempty"`
	CodexStartTier    string `json:"codex_start_tier,omitempty"`
	ModelFromRecovery bool   `json:"model_from_recovery,omitempty"` // Model came from automatic recovery, not an explicit pick (#15622)
	TaskExecution     bool   `json:"task_execution"`                // the last Assistant input used strict scheduled execution
	RuntimeAssistant  bool   `json:"runtime_assistant,omitempty"`   // the node started or addressed it as an assistant conversation
	Origin            string `json:"origin,omitempty"`              // manager-recorded conversation source, for model-call authorization
	OriginKnown       bool   `json:"origin_known,omitempty"`        // manager explicitly decided origin; false on pre-upgrade records
	Visitor           bool   `json:"visitor,omitempty"`             // manager-vouched visitor-tree session; sticky across reloads/restarts
	ConfigDir         string `json:"config_dir,omitempty"`
	Cwd               string `json:"cwd"`
	// MCPPolicy is the third-party MCP exposure this Agent started with. Nil on a row written before the policy keeps
	// the legacy inheritance behavior on resume; a non-nil policy is retained across restarts and launcher switches.
	MCPPolicy      *recordwire.MCPPolicy `json:"mcp_policy,omitempty"`
	TaskID         string                `json:"task_id,omitempty"`
	WorkspaceID    string                `json:"workspace_id,omitempty"`
	WorkspaceHost  string                `json:"workspace_host,omitempty"`
	WorkspaceLabel string                `json:"workspace_label,omitempty"`
	IsMain         bool                  `json:"is_main"`
	// IsLeader attests the conversation is a current direction lead (assistant.leaders) as the
	// manager decides, symmetric with IsMain. It gates the manager's idle/turn-end compaction
	// state on the node; a request that merely carries an idle_compaction policy cannot set it.
	IsLeader                bool                          `json:"is_leader,omitempty"`
	SupervisionInstructions string                        `json:"supervision_instructions,omitempty"`
	SupervisionRole         assistantwire.SupervisionRole `json:"supervision_role,omitempty"`
	StyleInstructions       string                        `json:"style_instructions,omitempty"`    // the tone card it runs with; never a guest's
	SessionProfile          string                        `json:"session_profile,omitempty"`       // manager-attested session profile ("router")
	SystemPrompt            string                        `json:"system_prompt,omitempty"`         // manager-attested router custom prompt; never a guest's
	Opening                 *record.OpeningRecord         `json:"opening_freeze,omitempty"`        // frozen per-conversation opening record; never a guest's or visitor's
	RouterPreassignedID     string                        `json:"router_preassigned_id,omitempty"` // preassigned router session id when runtime chose a different final id
	StartedAt               time.Time                     `json:"started_at"`
	ExternalResume          bool                          `json:"external_resume,omitempty"`
	LaunchTranscript        string                        `json:"launch_transcript,omitempty"`
	StopCause               proto.StopCause               `json:"stop_cause,omitempty"`
	StopCauseAt             int64                         `json:"stop_cause_at,omitempty"`

	// OrcaTerminal records the original terminal receipt for a Persona-opened Agent tab.
	OrcaTerminal *orcaTerminalOwner `json:"orca_terminal,omitempty"`
	// OrcaBackendWorkspace is restored from the node's durable backend session index.
	OrcaBackendWorkspace bool `json:"-"`
	// RanAt: when a node last saw the Agent run (unix seconds), written at most every ranAtEvery and when it takes a pane
	// over. One that ran until shortly before this node started and is gone was stopped by the restart (interrupted.go, #11441).
	RanAt int64 `json:"ran_at,omitempty"`
	// SideOf: this session is a side chat opened from that session (fork_side.go, #19005); the list names it as the
	// row's parent_agent_id while both are listed, so it folds under it.
	SideOf string `json:"side_of,omitempty"`
	// SidePromoted makes an explicit owner promotion retryable without accepting arbitrary ordinary sessions.
	SidePromoted bool `json:"side_promoted,omitempty"`
	// Explicit subagent provenance supplied on session.start (e.g. POST /api/v1/sessions with is_subagent=true).
	IsSubagent      bool   `json:"is_subagent,omitempty"`
	ParentSessionID string `json:"parent_session_id,omitempty"`
	ParentMachineID string `json:"parent_machine_id,omitempty"`
	SubagentOrigin  string `json:"subagent_origin,omitempty"`
	// AwaitingFirstMessage: an empty start reserved this conversation without sending
	// a model input. Runtime instructions and the idle state wait for actual delivery.
	AwaitingFirstMessage bool `json:"awaiting_first_message,omitempty"`
	// FreshFork: a branch nothing has started yet (fork.go), which its first message starts (stopped.go). Written
	// through like the rest, so a node restart between the fork and that message does not leave the branch read-only
	// as a stopped Agent (#23004); cleared once it has run.
	FreshFork bool `json:"fresh_fork,omitempty"`
	// MainCompactWindow: the window the main conversation or a leader conversation last ran with
	// (modelExecution.MainCompactWindow). The node keeps it in memory for a start that carries no execution,
	// such as a manual compaction with no process running (assistant_compact.go).
	MainCompactWindow int `json:"main_compact_window,omitempty"`
	// AppMode / AppEffort: the permission mode and effort set on an assistant conversation (modes.go). AppMode
	// also retains a terminal Codex start constraint and an agy start's permission mode for later resumes and restarts.
	// They win over what its transcript recorded and outlive the node: an old "default" there no longer locks it in.
	// AppModeExplicit distinguishes a deliberate per-conversation mode from a legacy/default value; on Claude Code only
	// an explicit one outranks the manager's current default, while other agents always retain their legacy AppMode
	// precedence.
	// PlanThen: the mode this session, started in plan mode, goes on in once its plan is approved (planthen.go).
	PlanThen                 string `json:"plan_then"`
	PlanSelfEntered          bool   `json:"plan_self_entered,omitempty"`
	DispatchReadonly         bool   `json:"dispatch_readonly,omitempty"` // hub-resolved readonly capability; survives resume/switch
	EnforceReadonlyRuntime   string `json:"enforce_readonly_runtime,omitempty"`
	EnforceReadonlyOSSandbox bool   `json:"enforce_readonly_os_sandbox,omitempty"`
	AppMode                  string `json:"app_mode,omitempty"`
	AppModeExplicit          bool   `json:"app_mode_explicit,omitempty"`
	AppModeAt                int64  `json:"app_mode_at,omitempty"`
	AutoDegraded             bool   `json:"auto_degraded,omitempty"`
	AppEffort                string `json:"app_effort,omitempty"`
	// DesktopImportPlan requires a plan-mode transcript before a pending Claude Desktop import.
	DesktopImportPlan bool `json:"desktop_import_plan"`
	// DesktopPendingModel / DesktopPendingEffort: requested initial Codex App settings still awaiting the owning
	// window's readback. They survive partial creation/restarts and must be confirmed before its first message.
	DesktopPendingModel  string `json:"desktop_pending_model,omitempty"`
	DesktopPendingEffort string `json:"desktop_pending_effort,omitempty"`
	// Queue-only seeds may retry a failed write (true) or only verify it (false). Other starts omit the flag.
	DesktopSeedRetry *bool `json:"desktop_seed_retry,omitempty"`
	// Tasks: the assistant conversation's background tasks and monitors running right now (node/assistant.go).
	Tasks []string `json:"tasks,omitempty"`
	// Compaction: the latest reported manual or idle compaction (assistant_compact.go).
	Compaction *proto.Compaction `json:"compaction,omitempty"`
	// AutomaticCompacts binds Persona requests to exact transcript boundary IDs.
	// Emit null when cleared; omission belongs to older nodes and preserves persisted provenance.
	AutomaticCompacts []automaticCompact `json:"automatic_compacts"`
	// RecoveryPending survives restarts until an input carrying this checkpoint is delivered.
	RecoveryPending     string                       `json:"recovery_pending,omitempty"`
	RecoveryHookPending bool                         `json:"recovery_hook_pending,omitempty"`
	DiscussionLedger    string                       `json:"discussion_ledger,omitempty"`
	CompactProfile      compaction.CompactionProfile `json:"compact_profile,omitzero"`
	CompactInstructions string                       `json:"compact_instructions,omitempty"`
	// IdleCompaction is the main chat's user-idle clock and unattended compaction latch.
	IdleCompaction *idleCompactionState `json:"idle_compaction,omitempty"`
	// AgyIdleUncompactable marks an Antigravity session whose idle auto-compaction hit a permanent unreadable/missing
	// session error, so node restarts do not re-trigger fruitless compactions until the session advances or drops below
	// its token threshold.
	AgyIdleUncompactable *agyIdleUncompactableState `json:"agy_idle_uncompactable,omitempty"`
	// AgyIdleCompacted records the last row timestamp at which idle auto-compaction already succeeded, so node
	// restarts do not immediately re-compact stale sessions whose reported context_tokens stay above threshold.
	AgyIdleCompacted *agyIdleCompactedState `json:"agy_idle_compacted,omitempty"`
	// Guest: a guest conversation's tools (assistant_guest.go): every process it runs in has no built-in tools and
	// only these of Persona's. Nil is an ordinary conversation; non-nil empty []string{} is a revoked/fail-closed guest.
	Guest []string `json:"guest"`
	// GuestKind is a guest conversation's kind: "" for an extension's, guestMeeting for a meeting's room
	// (assistant_guest.go), whose every process loads none of the owner's setup either.
	GuestKind string `json:"guest_kind,omitempty"`
	// GuestWebRead records whether a meeting room guest was explicitly granted WebFetch in addition to
	// WebSearch by the hub. Absent or false keeps meeting rooms on WebSearch only.
	GuestWebRead *bool `json:"guest_web_read,omitempty"`
	// GuestRoomID records the deterministic new_session_id pre-registered by the manager for a meeting room running
	// on a guest-isolated runtime under a runtime-owned session ID, so MCP calls resolve the room from turn 1.
	GuestRoomID string `json:"guest_room_id,omitempty"`
	// RevokedGuestRoomID is a restart-persistent tombstone for a revoked/deleted/aborted guest meeting room's
	// pre-registered GuestRoomID (while GuestRoomID itself is cleared to "" so byGuestRoom stays clear).
	RevokedGuestRoomID string `json:"revoked_guest_room_id,omitempty"`
	// Ultracode: what was last seen of ultracode in the process Persona runs this session in (ultracode.go). Written
	// by setUltracode only, which never makes a record for a session that has none.
	Ultracode *ultracodeRecord `json:"ultracode_process,omitempty"`
	// PendingSwitch: a switch to another launcher waiting for the next message (launcher_switch.go), kept with the
	// record so a node restart neither loses it nor carries it out without the message. Written by queueSwitch,
	// which never makes a record; cleared by the start that carries it out (which writes a new record).
	PendingSwitch *proto.PendingSwitch    `json:"pending_switch,omitempty"`
	PendingModel  *recordwire.QueuedModel `json:"pending_model,omitempty"`
	// ModelRecovery: the node's own bounded recovery has this protected conversation answering on another model, or
	// its chain was exhausted (#7824). Node-owned state, not a user preference: it never changes the configured model
	// and is cleared once the configured model runs again. Persisted so a node restart keeps the marker.
	ModelRecovery *proto.ModelRecovery `json:"model_recovery,omitempty"`
	// FollowsSetting marks a leader/supervisor conversation the manager sends with the main chat's model setting
	// (assistant/start.go). Together with IsMain it identifies the conversations the owner's recovery rule protects;
	// worker Agent conversations have neither flag.
	FollowsSetting bool `json:"follows_setting,omitempty"`
	// EngineHistory: the conversation's earlier stretches this session continues after a switch between Claude Code
	// and Codex (engine_switch.go, Session.engine_history), oldest first. Only the session running the conversation now
	// has it: the switch that moves the conversation on gives it to the next session and clears it here. A start that
	// resumes the session keeps it.
	EngineHistory []proto.EngineLeg `json:"engine_history,omitempty"`
	// PendingHandoff: the handoff of a switch to this session whose first message a dialog held back (engine_switch.go
	// startEngine): put in front of the next message sent to the session, then cleared (send.go).
	PendingHandoff *pendingHandoff `json:"pending_handoff,omitempty"`
	// EngineRuntime: the engine runtime (Paseo, Cindy) whose new start wrote this record (recordRuntimeStart). The
	// runtime keeps the Agent and none of its resumes writes the record again, so Cwd is where the Agent started; a
	// terminal start or resume writes a whole new record without it, and a launcher switch carries the switch's. An
	// extension's resume of a conversation its computer does not list passes on such a record alone, with no transcript
	// (resumeOutsideHealth, #10941).
	EngineRuntime string `json:"engine_runtime,omitempty"`
	// RemoteAgent latches true when the session has been associated with a remote assistant runtime
	// (caps.assistant && caps.remote_agent). Once latched, writes always require fresh confirmation across
	// disconnects, ownership changes, and restarts.
	RemoteAgent bool `json:"remote_agent,omitempty"`
	// RoundForkOf names the base background supervisor session when a supervision round's process forked a separate
	// Claude session id (assistant_round.go). Forked round branches inherit assistant identity and stay hidden from
	// the ordinary Agents list across node restarts.
	RoundForkOf string `json:"round_fork_of,omitempty"`
	// StartOpID is the X-Persona-Op-Id that started this session, kept so reconnect reconciliation after a mid-flight
	// disconnect or node restart can prove the start already ran (#10674).
	StartOpID string `json:"start_op_id,omitempty"`
	// StartTitle is the clipped first prompt of a Persona-started work agent pane (agytitle.go), shown before the
	// agent reports its conversation or generates its own title instead of the shell's agent-start-*.sh command.
	StartTitle string `json:"start_title,omitempty"`
	// InheritedTitle is the custom title carried by Clear Context and updated by later renames.
	InheritedTitle string `json:"inherited_title,omitempty"`
	// PendingRewindAnchor, PendingRewindCutUUID, and PendingRewindReset persist an assistant conversation
	// rewind until the next user message opens the replacement branch (assistant_rewind.go, #18238).
	PendingRewindAnchor  string `json:"pending_rewind_anchor,omitempty"`
	PendingRewindCutUUID string `json:"pending_rewind_cut_uuid,omitempty"`
	PendingRewindReset   bool   `json:"pending_rewind_reset,omitempty"`
	// PendingRewindCut is what a rewind waiting for its next message left out; RewindCuts the ones already followed by one
	// whose transcript does not show it by itself (transcript/rewind_point.go).
	PendingRewindCut    *assistantwire.RewindCut   `json:"pending_rewind_cut,omitempty"`
	RewindCuts          []assistantwire.RewindCut  `json:"rewind_cuts,omitempty"`
	RewindHeld          []assistantwire.RewindHeld `json:"rewind_held,omitempty"` // go in again before anything newer (sendHeld)
	ContentTaint        *proto.ContentTaint        `json:"content_taint,omitzero"`
	BoundaryConstraints *proto.BoundaryConstraints `json:"boundary_constraints,omitempty"`
	contentTaintCleared bool                       `json:"-"`
}

func newState() *stateFile { return &stateFile{Sessions: map[string]sessionState{}} }

// merge adds sessions loaded from the hub without overwriting ones touched since the node started.
// Callers holding persistMu (such as fetchState) invoke merge directly; persist callbacks run after releasing s.mu.
func (s *stateFile) merge(m map[string]sessionState) {
	type pendingWrite struct {
		id string
		v  sessionState
	}
	var overrides []pendingWrite
	s.mu.Lock()
	for id, v := range m {
		if observationOnly(v) {
			continue // not Persona's, and what it says of the user's session is not kept either (observationOnly)
		}
		if rev, revoked := s.revokedGuests[id]; revoked {
			changed := false
			if rev.cwd == "" && strings.TrimSpace(v.Cwd) != "" {
				rev.cwd = strings.TrimSpace(v.Cwd)
				changed = true
			}
			if sk := record.SpecificGuestKind(rev.kind, v.GuestKind); sk != "" && rev.kind != sk {
				rev.kind = sk
				changed = true
			}
			if changed {
				s.revokedGuests[id] = rev
			}
			if rid := cmp.Or(strings.TrimSpace(v.RevokedGuestRoomID), strings.TrimSpace(v.GuestRoomID)); rid != "" {
				if s.revokedGuestRooms == nil {
					s.revokedGuestRooms = map[string]revokedGuest{}
				}
				prevRoom := s.revokedGuestRooms[rid]
				effKind := cmp.Or(record.SpecificGuestKind(prevRoom.kind, rev.kind, v.GuestKind), guestMeeting)
				s.revokedGuestRooms[rid] = revokedGuest{kind: effKind, cwd: cmp.Or(prevRoom.cwd, rev.cwd, strings.TrimSpace(v.Cwd))}
			}
			continue
		}
		if cur, ok := s.Sessions[id]; !ok {
			if len(v.SegmentInputs) > 0 {
				v.SegmentInputs = assistant.Merge(nil, v.SegmentInputs)
			}
			if v.Guest != nil && len(v.Guest) == 0 {
				revRoomID := cmp.Or(strings.TrimSpace(v.RevokedGuestRoomID), strings.TrimSpace(v.GuestRoomID))
				effKind := record.SpecificGuestKind(v.GuestKind)
				v.Guest = []string{}
				v.GuestKind = cmp.Or(effKind, "revoked")
				v.GuestRoomID = ""
				v.RevokedGuestRoomID = revRoomID
				if s.revokedGuests == nil {
					s.revokedGuests = map[string]revokedGuest{}
				}
				s.revokedGuests[id] = revokedGuest{kind: v.GuestKind, cwd: strings.TrimSpace(v.Cwd)}
				if revRoomID != "" {
					if s.revokedGuestRooms == nil {
						s.revokedGuestRooms = map[string]revokedGuest{}
					}
					prevRoom := s.revokedGuestRooms[revRoomID]
					s.revokedGuestRooms[revRoomID] = revokedGuest{kind: cmp.Or(record.SpecificGuestKind(prevRoom.kind, effKind), guestMeeting), cwd: cmp.Or(prevRoom.cwd, strings.TrimSpace(v.Cwd))}
				}
			}
			if tainted, bounded := s.pendingTaint.Reconcile(id, &v.ContentTaint, &v.contentTaintCleared), s.pendingBoundary.Reconcile(id, &v.BoundaryConstraints); tainted || bounded {
				overrides = append(overrides, pendingWrite{id: id, v: v})
			}
			s.storeLocked(id, v)
		} else {
			cur.keepLaunchMetadata(v)
			cur.DiscussionLedger = discussion.Reconcile(id, v.DiscussionLedger, cur.DiscussionLedger)
			cur.SidePromoted = cur.SidePromoted || v.SidePromoted
			if cur.SidePromoted {
				cur.SideOf = ""
			} else {
				cur.SideOf = cmp.Or(cur.SideOf, v.SideOf)
			}
			if cur.CodexGoalPause == nil {
				cur.CodexGoalPause = v.CodexGoalPause
			}
			cur.SegmentOperation = cmp.Or(cur.SegmentOperation, v.SegmentOperation)
			if len(v.SegmentInputs) > 0 {
				cur.SegmentInputs = assistant.Merge(v.SegmentInputs, cur.SegmentInputs)
			}
			cur.LaunchTranscript = cmp.Or(cur.LaunchTranscript, v.LaunchTranscript)
			cur.TodoCreationID = cmp.Or(cur.TodoCreationID, v.TodoCreationID)
			cur.DispatchReadonly = cur.DispatchReadonly || v.DispatchReadonly
			cur.BoundaryConstraints = proto.MergeBoundaryConstraints(cur.BoundaryConstraints, v.BoundaryConstraints)
			record.MergeReadonlyBinding(&cur.EnforceReadonlyRuntime, &cur.EnforceReadonlyOSSandbox, v.EnforceReadonlyRuntime, v.EnforceReadonlyOSSandbox)
			if v.RuntimeAssistant && cur.Pane == "" {
				cur.RuntimeAssistant = true
			}
			if v.Guest != nil && len(v.Guest) == 0 {
				revRoomID := cmp.Or(strings.TrimSpace(cur.RevokedGuestRoomID), strings.TrimSpace(v.RevokedGuestRoomID), strings.TrimSpace(cur.GuestRoomID), strings.TrimSpace(v.GuestRoomID))
				effKind := record.SpecificGuestKind(cur.GuestKind, v.GuestKind)
				cur.Guest = []string{}
				cur.GuestKind = cmp.Or(effKind, "revoked")
				cur.GuestRoomID = ""
				cur.RevokedGuestRoomID = revRoomID
				if s.revokedGuests == nil {
					s.revokedGuests = map[string]revokedGuest{}
				}
				effCwd := cmp.Or(strings.TrimSpace(cur.Cwd), strings.TrimSpace(v.Cwd))
				s.revokedGuests[id] = revokedGuest{kind: cur.GuestKind, cwd: effCwd}
				if revRoomID != "" {
					if s.revokedGuestRooms == nil {
						s.revokedGuestRooms = map[string]revokedGuest{}
					}
					prevRoom := s.revokedGuestRooms[revRoomID]
					s.revokedGuestRooms[revRoomID] = revokedGuest{kind: cmp.Or(record.SpecificGuestKind(prevRoom.kind, effKind), guestMeeting), cwd: cmp.Or(prevRoom.cwd, effCwd)}
				}
			} else {
				if cur.Guest == nil && v.Guest != nil {
					cur.Guest = slices.Clone(v.Guest)
				}
				cur.GuestKind = cmp.Or(record.SpecificGuestKind(cur.GuestKind, v.GuestKind), cur.GuestKind, v.GuestKind)
				cur.GuestRoomID = cmp.Or(cur.GuestRoomID, v.GuestRoomID)
				cur.RevokedGuestRoomID = cmp.Or(cur.RevokedGuestRoomID, v.RevokedGuestRoomID)
			}
			cur.RemoteAgent = cur.RemoteAgent || v.RemoteAgent
			if tainted, bounded := s.pendingTaint.Reconcile(id, &cur.ContentTaint, &cur.contentTaintCleared), s.pendingBoundary.Reconcile(id, &cur.BoundaryConstraints); tainted || bounded {
				overrides = append(overrides, pendingWrite{id: id, v: cur})
			}
			s.storeLocked(id, cur)
		}
		s.indexStartAlias(id, s.Sessions[id].LaunchTranscript)
	}
	persist := s.persist
	s.mu.Unlock()
	if persist != nil {
		for _, ov := range overrides {
			persist(ov.id, ov.v)
		}
	}
}

func (v *sessionState) keepLaunchMetadata(previous sessionState) {
	if !v.CompactProfile.Known() {
		v.CompactProfile, v.CompactInstructions = previous.CompactProfile, previous.CompactInstructions
	}
	v.RetiredAtEpoch = max(v.RetiredAtEpoch, previous.RetiredAtEpoch)
	v.MinSegmentEpoch = max(v.MinSegmentEpoch, previous.MinSegmentEpoch)
	v.Cwd = cmp.Or(v.Cwd, previous.Cwd)
	v.Launcher = cmp.Or(v.Launcher, previous.Launcher)
	v.Visitor, v.VisitorProcess = v.Visitor || previous.Visitor, cmp.Or(v.VisitorProcess, previous.VisitorProcess)
	v.InheritedTitle = cmp.Or(v.InheritedTitle, previous.InheritedTitle)
	if v.StartedAt.IsZero() {
		v.StartedAt = previous.StartedAt
	}
	if v.MCPPolicy == nil {
		v.MCPPolicy = recordwire.CloneMCPPolicy(previous.MCPPolicy)
	}
	if !v.contentTaintCleared {
		v.ContentTaint = proto.MergeContentTaint(v.ContentTaint, previous.ContentTaint)
	}
	if v.Guest == nil && !v.Visitor {
		v.Opening = record.MergeOpening(previous.Opening, v.Opening)
	} else {
		v.Opening = nil
	}
	record.PreserveRouterState(&v.SessionProfile, &v.SystemPrompt, &v.RouterPreassignedID, &v.StartOpID, previous.SessionProfile, previous.SystemPrompt, previous.RouterPreassignedID, previous.StartOpID)
}

func (s *stateFile) mutateOrPend(id string, onMissing func(), onPresent func(*sessionState)) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	v, ok := s.Sessions[id]
	if !ok {
		onMissing()
		s.mu.Unlock()
		return
	}
	onPresent(&v)
	s.storeAndUnlock(id, v)
}

func (s *stateFile) boundaryConstraints(id string) *proto.BoundaryConstraints {
	if s == nil || id == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.Sessions[id]; ok {
		return v.BoundaryConstraints.Clone()
	}
	return s.pendingBoundary.Get(id)
}

func (s *stateFile) setBoundaryConstraints(id string, bc *proto.BoundaryConstraints) {
	if s == nil || id == "" || !bc.Active() {
		return
	}
	s.mutateOrPend(id, func() { s.pendingBoundary.Record(id, bc) }, func(v *sessionState) {
		s.pendingBoundary.Delete(id)
		v.BoundaryConstraints = bc.Clone() // storeLocked adds the record's own
	})
}

func (s *stateFile) contentTaint(id string) *proto.ContentTaint {
	if s == nil || id == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.Sessions[id]; ok {
		return v.ContentTaint.Clone()
	}
	return s.pendingTaint.Get(id)
}

func (s *stateFile) setContentTaint(id string, ct *proto.ContentTaint, clear bool) {
	if s == nil || id == "" || (!ct.Active() && !clear) {
		return
	}
	s.mutateOrPend(id, func() { s.pendingTaint.Record(id, ct, clear) }, func(v *sessionState) {
		s.pendingTaint.Delete(id)
		if ct.Active() {
			v.ContentTaint, v.contentTaintCleared = proto.MergeContentTaint(v.ContentTaint, ct), false
		} else if clear {
			v.ContentTaint, v.contentTaintCleared = nil, true
		}
	})
}

// observationOnly: a record holding nothing but an ultracode observation, as a node of #3782 wrote for a session the
// user started. Persona's own records always have a directory and a launcher (checkStart fills both in), and the hub
// gives back a zero start time only for a record stored without one next to an ultracode observation
// (db.PutNodeSession's started_at_unknown). Such a record is dropped when loaded, observation and all: nothing would
// ever write it again (the user's sessions get no record), so a resume notice dismissed now, or a value of a process
// long gone, would come back from it with every node restart. What the node sees of the session from then on stays in
// memory, as for any session the user started.
func observationOnly(v sessionState) bool {
	return v.Ultracode != nil && v.StartedAt.IsZero() && v.Launcher == "" && v.Cwd == ""
}

// beginLoad and endLoad bracket loading the hub's copy (loading).
func (s *stateFile) beginLoad() {
	s.mu.Lock()
	if s.loading == nil {
		s.loading = make(chan struct{})
	}
	s.mu.Unlock()
}

func (s *stateFile) endLoad() {
	s.mu.Lock()
	if s.loading != nil {
		close(s.loading)
		s.loading = nil
	}
	s.mu.Unlock()
}

func (s *stateFile) isLoading() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loading != nil
}

// loaded waits until the hub's copy is loaded (or failed to load: loadState gives up after 20 seconds).
func (s *stateFile) loaded(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	ch := s.loading
	s.mu.Unlock()
	if ch == nil {
		return nil
	}
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ultracode is the stored ultracode observation of a session Persona started.
func (s *stateFile) ultracode(id string) (ultracodeRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.Sessions[id]
	if !ok || v.Ultracode == nil {
		return ultracodeRecord{}, false
	}
	return *v.Ultracode, true
}

// setUltracode changes the ultracode observation of a session Persona started and nothing else of its record, under
// the lock, so a copy read before another writer's change is never written back over it. A session without a record
// is not Persona's, or not loaded yet: nothing is written for it (false).
func (s *stateFile) setUltracode(id string, rec ultracodeRecord) bool {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	v, ok := s.Sessions[id]
	if !ok {
		s.mu.Unlock()
		return false
	}
	v.Ultracode = &rec
	s.storeAndUnlock(id, v)
	return true
}

// queueSwitch records a launcher switch pick (nil cancels it) in the same write; the mutex rule is record.QueueLauncherSwitch.
func (s *stateFile) queueSwitch(id string, ps *proto.PendingSwitch) bool {
	return s.update(id, func(v *sessionState) bool {
		sw, model, changed := record.QueueLauncherSwitch(v.PendingSwitch, v.PendingModel, ps)
		v.PendingSwitch, v.PendingModel = sw, model
		return changed
	})
}

// queueModel records a model queue pick (nil cancels it) in the same write; the mutex rule is record.QueueModel.
func (s *stateFile) queueModel(id string, model *recordwire.QueuedModel) bool {
	return s.update(id, func(v *sessionState) bool {
		sw, queued, changed := record.QueueModel(v.PendingSwitch, v.PendingModel, model)
		v.PendingSwitch, v.PendingModel = sw, queued
		return changed
	})
}

// confirmModelEffort writes a terminal-confirmed effort, syncing AppEffort only when it was set.
func (s *stateFile) confirmModelEffort(id, effort string) {
	s.update(id, func(st *sessionState) bool {
		modelEffort, appEffort, changed := record.ConfirmModelEffort(st.ModelEffort, st.AppEffort, effort)
		st.ModelEffort, st.AppEffort = modelEffort, appEffort
		return changed
	})
}

// retargetStoppedLauncher always persists the stopped-session launcher/model retarget, clearing its fingerprint and pending switch.
func (s *stateFile) retargetStoppedLauncher(id, launcher, model string) {
	s.update(id, func(v *sessionState) bool {
		v.Launcher, v.Model, v.ModelFingerprint, v.PendingSwitch = launcher, model, "", nil
		return true
	})
}

// claimTerminalModel stores the running terminal's confirmed model and clears its fingerprint.
func (s *stateFile) claimTerminalModel(id, model string) bool {
	return s.update(id, func(v *sessionState) bool {
		nextModel, fingerprint, changed := record.ClaimTerminalModel(v.Model, v.ModelFingerprint, model)
		v.Model, v.ModelFingerprint = nextModel, fingerprint
		return changed
	})
}

// recordCursorModelEffort applies a Cursor runtime model/effort readback: model-only clears effort, effort-only keeps model.
func (s *stateFile) recordCursorModelEffort(id, model, effort string) bool {
	return s.update(id, func(st *sessionState) bool {
		nextModel, nextEffort, changed := runtimeextras.CursorModelEffortPatch(st.Model, st.ModelEffort, model, effort)
		st.Model, st.ModelEffort = nextModel, nextEffort
		return changed
	})
}

// recordDesktopStart records a new Claude Desktop chat's startup facts.
func (s *stateFile) recordDesktopStart(id string, st desktop.DesktopNewState) {
	s.put(id, sessionState{Launcher: st.Launcher(), Cwd: st.Cwd(), StartedAt: st.StartedAt(), DesktopImportPlan: st.ImportPlan(), PlanThen: st.PlanThen()})
}

// confirmDesktopPlan applies a resume import-plan confirmation under the lock.
func (s *stateFile) confirmDesktopPlan(id, askedThen string) {
	s.update(id, func(st *sessionState) bool {
		plan, then, changed := desktop.DesktopNewPlanTransition(st.DesktopImportPlan, st.PlanThen, askedThen)
		st.DesktopImportPlan, st.PlanThen = plan, then
		return changed
	})
}

// confirmDesktopPending clears the Codex App pending pair only while it matches the pair read before settings applied.
func (s *stateFile) confirmDesktopPending(id, model, effort string) {
	s.update(id, func(st *sessionState) bool {
		if st.DesktopPendingModel != model || st.DesktopPendingEffort != effort {
			return false
		}
		st.DesktopPendingModel, st.DesktopPendingEffort = "", ""
		return true
	})
}

// noteDesktopSeed records a seed acknowledgement (false retry flag) or verified readback (clear flag and pair).
func (s *stateFile) noteDesktopSeed(id, model, effort string, confirmed bool) {
	s.update(id, func(st *sessionState) bool {
		if st.DesktopPendingModel != model || st.DesktopPendingEffort != effort {
			return false
		}
		retry := false
		st.DesktopSeedRetry = &retry
		if confirmed {
			st.DesktopSeedRetry = nil
			st.DesktopPendingModel, st.DesktopPendingEffort = "", ""
		}
		return true
	})
}

// recordCodexAppStart records a new Codex App chat's startup facts; seedRetry keeps nil/false/true as three states.
func (s *stateFile) recordCodexAppStart(id, cwd string, startedAt time.Time, model, effort string, seedRetry *bool) {
	s.put(id, sessionState{Launcher: codexAppLauncher, Cwd: cwd, StartedAt: startedAt, DesktopPendingModel: model, DesktopPendingEffort: effort, DesktopSeedRetry: seedRetry})
}

// noteCodexGoalPause stores the goal sync book's ownership proof; a release stays a non-nil record.
func (s *stateFile) noteCodexGoalPause(id string, released bool, generation, digest string) {
	s.updateOrCreate(id, sessionState{Launcher: "codex"}, func(st *sessionState) bool {
		st.CodexGoalPause = &codexGoalPauseOwnership{Released: released, Generation: generation, Digest: digest}
		return true
	})
}

// restoreLaunch puts back what a start that failed to carry out a launcher switch wrote over (start writes a whole new
// record before the agent is up): the launcher, model, directory (and whose start it is), start time and plan mode of
// prev, the record as it was, with the rest as it is now (an ultracode observation made since stays), and no pending
// switch: a failed switch is dropped (launcher_switch.go). launcher is the one to put back when there was no record
// before (the start made one).
func (s *stateFile) restoreLaunch(id string, prev sessionState, had bool, launcher string) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	v, ok := s.Sessions[id]
	if !ok {
		s.mu.Unlock()
		return
	}
	if had {
		prev.keepLaunchMetadata(v)
		v.Launcher, v.Model, v.ModelFingerprint, v.ModelEffort = prev.Launcher, prev.Model, prev.ModelFingerprint, prev.ModelEffort
		v.Cwd, v.StartedAt, v.PlanThen, v.EngineRuntime = prev.Cwd, prev.StartedAt, prev.PlanThen, prev.EngineRuntime
		v.DispatchReadonly = v.DispatchReadonly || prev.DispatchReadonly
		v.BoundaryConstraints = proto.MergeBoundaryConstraints(v.BoundaryConstraints, prev.BoundaryConstraints)
		record.MergeReadonlyBinding(&v.EnforceReadonlyRuntime, &v.EnforceReadonlyOSSandbox, prev.EnforceReadonlyRuntime, prev.EnforceReadonlyOSSandbox)
		v.MCPPolicy = recordwire.CloneMCPPolicy(prev.MCPPolicy)
	} else {
		v.Launcher, v.Model, v.ModelFingerprint, v.ModelEffort = launcher, "", "", ""
	}
	v.PendingSwitch = nil
	s.storeAndUnlock(id, v)
}

// adoptSwitch takes v, what a launcher switch carried out on another Node wrote of session id (switch_share.go), and
// writes it through this Node's hub: the fields the switch owns (launcher, model, directory and the engine runtime whose
// start it is, start time, plan mode, pane, pending switch, the conversation's earlier stretches and a handoff waiting
// for the next message) over this Node's record, the rest of it as this Node has it (an ultracode observation the new
// claude's hooks made on this connection); v whole when there is no record.
func (s *stateFile) adoptSwitch(id string, v sessionState) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	if _, revoked := s.revokedGuests[id]; revoked {
		s.mu.Unlock()
		return
	}
	if cur, ok := s.Sessions[id]; ok {
		v.keepLaunchMetadata(cur)
		cur.ModelSource = v.ModelSource
		cur.Launcher, cur.Model, cur.ModelFingerprint, cur.ModelEffort = v.Launcher, v.Model, v.ModelFingerprint, v.ModelEffort
		cur.Cwd, cur.StartedAt, cur.PlanThen, cur.Pane, cur.PendingSwitch = v.Cwd, v.StartedAt, v.PlanThen, v.Pane, v.PendingSwitch
		cur.DispatchReadonly, cur.BoundaryConstraints = cur.DispatchReadonly || v.DispatchReadonly, proto.MergeBoundaryConstraints(cur.BoundaryConstraints, v.BoundaryConstraints)
		record.MergeReadonlyBinding(&cur.EnforceReadonlyRuntime, &cur.EnforceReadonlyOSSandbox, v.EnforceReadonlyRuntime, v.EnforceReadonlyOSSandbox)
		cur.PendingModel = v.PendingModel
		cur.EngineHistory, cur.PendingHandoff = v.EngineHistory, v.PendingHandoff // a switch to another engine (engine_switch.go)
		cur.MCPPolicy = recordwire.CloneMCPPolicy(v.MCPPolicy)
		cur.EngineRuntime = v.EngineRuntime
		cur.RemoteAgent, cur.Visitor = cur.RemoteAgent || v.RemoteAgent, cur.Visitor || v.Visitor
		if len(v.SegmentInputs) > 0 {
			cur.SegmentInputs = assistant.Merge(cur.SegmentInputs, v.SegmentInputs)
		}
		if v.ContentTaint.Active() {
			cur.ContentTaint, cur.contentTaintCleared = proto.MergeContentTaint(cur.ContentTaint, v.ContentTaint), false
		}
		v = cur
	}
	s.storeAndUnlock(id, v)
}

// update changes session id's record with change under the lock and writes it through when change says it changed;
// false when the session has no record: nothing is written for it.
func (s *stateFile) update(id string, change func(v *sessionState) bool) bool {
	return s.change(id, nil, change)
}

// assistantLaunch is a conversation and what its process was started with, for a record that names no launch.
type assistantLaunch struct{ id, cwd, launcher string }

// setAssistantTasks puts the background tasks of l's conversation on its record.
func (s *stateFile) setAssistantTasks(l assistantLaunch, tasks []string) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.setAssistantTasksPersistLocked(l, tasks)
}

func (s *stateFile) setAssistantTasksPersistLocked(l assistantLaunch, tasks []string) {
	s.updatePersistLocked(l.id, func(st *sessionState) bool {
		cwd, launcher := st.Cwd, st.Launcher
		st.Cwd, st.Launcher = cmp.Or(st.Cwd, l.cwd), cmp.Or(st.Launcher, l.launcher)
		if slices.Equal(st.Tasks, tasks) && st.Cwd == cwd && st.Launcher == launcher {
			return false
		}
		st.Tasks = tasks
		return true
	})
}

// forgetToldTasks clears the lost tasks the conversation was just told about (recoverAssistantTasks), only while the
// record still holds them: what the woken conversation re-armed in the meantime is its new list and stays.
func (s *stateFile) forgetToldTasks(id string, told []string) {
	s.update(id, func(v *sessionState) bool {
		if !slices.Equal(v.Tasks, told) {
			return false
		}
		v.Tasks = nil
		return true
	})
}

// commitAssistantTasks is the only way a process's list reaches its record: commit applies once, on the connection p is on
// (n while none is bound). persistMu comes before every lock the commit takes and is the only one held as the record is
// written, so lists reach the hub in the order they were committed.
func (n *Node) commitAssistantTasks(p *assistantProc, commit taskCommit) {
	for here := false; !here; {
		o := p.ownerOr(n)
		o.state.persistMu.Lock()
		_, recorded := o.state.get(p.id)
		tasks, save, applied := o.applyTaskCommit(p, n, commit, recorded)
		if here = applied; save {
			o.state.setAssistantTasksPersistLocked(p.launch(p.id), tasks)
		}
		o.state.persistMu.Unlock()
	}
}

// clearStoppedTasks clears the tasks of the conversations stopped before n had their records.
func (n *Node) clearStoppedTasks() {
	n.state.persistMu.Lock()
	defer n.state.persistMu.Unlock()
	for _, stopped := range n.takeStoppedTasks() {
		n.state.setAssistantTasksPersistLocked(stopped, nil)
	}
}

// claimVisitorThread installs the sticky mark before publishing a fresh
// Codex thread. Never rewrite a record that appeared during startup.
func (s *stateFile) claimVisitorThread(id, cwd, launcher string) bool {
	if s == nil || id == "" {
		return false
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	if _, exists := s.get(id); exists {
		return false
	}
	initial := sessionState{Visitor: true, Cwd: cwd, Launcher: launcher}
	return s.updateRecordPersistLocked(id, &initial, func(*sessionState) bool { return true })
}

func (s *stateFile) updateOrCreate(id string, initial sessionState, change func(v *sessionState) bool) {
	s.change(id, &initial, change)
}

func (s *stateFile) change(id string, initial *sessionState, change func(v *sessionState) bool) bool {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	return s.updateRecordPersistLocked(id, initial, change)
}

func (s *stateFile) updatePersistLocked(id string, change func(v *sessionState) bool) bool {
	return s.updateRecordPersistLocked(id, nil, change)
}

func (s *stateFile) updateRecordPersistLocked(id string, initial *sessionState, change func(v *sessionState) bool) bool {
	v, persist, exists := s.updateRecordLocked(id, initial, change)
	if persist != nil {
		persist(id, v)
	}
	return exists
}

// updateRecordLocked changes the local record under persistMu and returns its pending write.
func (s *stateFile) updateRecordLocked(id string, initial *sessionState, change func(v *sessionState) bool) (sessionState, func(string, sessionState), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, revoked := s.revokedGuests[id]; revoked {
		return sessionState{}, nil, false
	}
	v, ok := s.Sessions[id]
	if !ok {
		if initial == nil {
			return sessionState{}, nil, false
		}
		v = *initial
	}
	if !change(&v) {
		return sessionState{}, nil, true
	}
	return s.storeLocked(id, v), s.persist, true
}

// putBack puts session id's record back as it was (prev) before a start that did not come up wrote over it: a switch
// to the other engine resuming the conversation's earlier session (engine_switch.go). Without a record before (had
// false), the one the start made keeps no history and no switch: it names nothing the list would leave out.
func (s *stateFile) putBack(id string, prev sessionState, had bool) {
	if had {
		s.put(id, prev)
		return
	}
	s.update(id, func(v *sessionState) bool {
		if v.EngineHistory == nil && v.PendingSwitch == nil {
			return false
		}
		v.EngineHistory, v.PendingSwitch = nil, nil
		return true
	})
}

// setEngineHistory sets the conversation's earlier stretches on session id's record (nil: none), when it has one.
func (s *stateFile) setEngineHistory(id string, legs []proto.EngineLeg) {
	s.update(id, func(v *sessionState) bool {
		if proto.SameEngineHistory(v.EngineHistory, legs) {
			return false
		}
		v.EngineHistory = slices.Clone(legs)
		return true
	})
}

// engineHistories are the records that carry earlier stretches, by session id (nil when none does): one look for a
// whole session list (sessions.go).
func (s *stateFile) engineHistories() map[string][]proto.EngineLeg {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out map[string][]proto.EngineLeg
	for id, v := range s.Sessions {
		if len(v.EngineHistory) == 0 {
			continue
		}
		if out == nil {
			out = map[string][]proto.EngineLeg{}
		}
		out[id] = v.EngineHistory
	}
	return out
}

// The queries down to retained are what code outside this file reads of the records: copies, made under mu and used
// without it. A new reader adds one here (archguard's TestSessionRecordAccess). n.mu may be held.

func (s *stateFile) sessionIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Collect(maps.Keys(s.Sessions))
}

func (s *stateFile) queuedModelIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Collect(maps.Keys(nodekit.Select(s.Sessions, func(v sessionState) bool { return v.PendingModel != nil })))
}

func (s *stateFile) compactingIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Collect(maps.Keys(nodekit.Select(s.Sessions, func(v sessionState) bool { return v.Compaction.Running() })))
}

// ownsTaskSpace: a session of task was started in workspace id of this computer's own herdr.
func (s *stateFile) ownsTaskSpace(task, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(nodekit.Select(s.Sessions, func(v sessionState) bool {
		return v.WorkspaceHost == "" && v.TaskID == task && v.WorkspaceID == id
	})) > 0
}

// orcaTaskSpace is the panes of task's sessions in an Orca workspace, and what closing the terminals it opened reads.
func (s *stateFile) orcaTaskSpace(task, workspace string) (members map[string]bool, targets map[string]sessionState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	members, targets = map[string]bool{}, map[string]sessionState{}
	for id, v := range s.Sessions {
		if v.WorkspaceHost != host.Orca || v.TaskID != task || v.WorkspaceID != workspace {
			continue
		}
		members[v.Pane] = true
		if o := v.OrcaTerminal; o != nil && o.TaskID == task && o.Workspace == workspace && o.Pane == v.Pane {
			targets[id] = sessionState{Pane: v.Pane, Cwd: v.Cwd, TaskID: task, WorkspaceID: workspace, OrcaTerminal: new(*o)}
		}
	}
	return members, targets
}

// configDirs are the Claude config directories named by the records, one for each that names one.
func (s *stateFile) configDirs() (dirs []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.Sessions {
		if dir := s.Sessions[id].ConfigDir; dir != "" && dir != "default" {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// mainRuntimeCwds are the directories of the main conversations a runtime runs.
func (s *stateFile) mainRuntimeCwds() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	cwds := map[string]string{}
	for id, v := range s.Sessions {
		if v.IsMain && v.RuntimeAssistant && v.Origin != originInbox && v.Guest == nil && !v.SegmentRetired {
			cwds[id] = v.Cwd
		}
	}
	return cwds
}

// codexAssistantCwds are the directories ("" for one still to be found) of what may be the assistant's Codex sessions.
func (s *stateFile) codexAssistantCwds() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	cwds := map[string]string{}
	for id, v := range s.Sessions {
		if validID(id) && (v.Cwd != "" || canRestoreCodexAssistant(v)) {
			cwds[id] = v.Cwd
		}
	}
	return cwds
}

// interruptedWork is the directory and tasks of the sessions with background tasks, and who has messages a rewind took back.
func (s *stateFile) interruptedWork() (lost map[string]sessionState, held []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	lost = map[string]sessionState{}
	for id, v := range s.Sessions {
		if len(v.Tasks) > 0 {
			lost[id] = sessionState{Cwd: v.Cwd, Tasks: slices.Clone(v.Tasks)}
		}
		if len(v.RewindHeld) > 0 {
			held = append(held, id)
		}
	}
	return lost, held
}

func (s *stateFile) modelSessions() map[string]nodeassistant.W122ModelSession {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]nodeassistant.W122ModelSession, len(s.Sessions))
	for id, v := range s.Sessions {
		if v.ModelRecovery != nil {
			v.ModelRecovery = new(*v.ModelRecovery)
		}
		out[id] = nodeassistant.W122NewModelSession(true, v.Launcher, v.ModelFromRecovery, v.ModelRecovery)
	}
	return out
}

// retained is every record whole, for an update's check, and whether the hub's copy has yet to come.
func (s *stateFile) retained() (records map[string]sessionState, loading bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.Sessions), s.loading != nil
}

func (s *stateFile) get(id string) (sessionState, bool) {
	if s == nil {
		return sessionState{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.Sessions[id]
	return v, ok
}

func (s *stateFile) personaStart(id string) (sessionState, bool) {
	row, ok := s.get(id)
	if ok && row.Launcher == "" && (isCodexWaitID(id) || cursor.EIsCursorSessionID(id) || row.ExternalResume) {
		return sessionState{}, false // a manually discovered waiting/Cursor pane row or external stopped mode pick
	}
	return row, ok
}

func (s *stateFile) launchOrigin(id string) (owned, known bool) {
	if s == nil {
		return false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.olderStarts[id] {
		return true, true
	}
	if row, ok := s.Sessions[id]; ok && (!(isCodexWaitID(id) || cursor.EIsCursorSessionID(id)) || row.Launcher != "") {
		return !row.ExternalResume, true
	}
	if alias := s.startAliases[id]; alias != "" {
		if row, ok := s.Sessions[alias]; ok {
			return !row.ExternalResume, true
		}
	}
	return false, false
}

// indexStartAlias is called with mu held.
func (s *stateFile) indexStartAlias(id, transcript string) {
	if transcript == "" || transcript == id {
		return
	}
	if s.startAliases == nil {
		s.startAliases = make(map[string]string)
	}
	s.startAliases[transcript] = id
}

func (s *stateFile) rememberOlderStarts(ids []string) {
	if len(ids) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A state load that began before a live enable can arrive after its compact provenance.
	if s.olderStarts == nil {
		s.olderStarts = make(map[string]bool, len(ids))
	}
	for _, id := range ids {
		if !isCodexWaitID(id) {
			s.olderStarts[id] = true
		}
	}
}

func (s *stateFile) ownsLaunch(id string) bool {
	owned, _ := s.launchOrigin(id)
	return owned
}

// byStartOp finds the session started with opID, if any (#10674).
func (s *stateFile) byStartOp(opID string) (string, sessionState, bool) {
	if s == nil || opID == "" {
		return "", sessionState{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return lowestRecord(nodekit.Select(s.Sessions, func(v sessionState) bool { return v.StartOpID == opID }))
}

// bySegmentOperation finds the session prepared by operation, if any.
func (s *stateFile) bySegmentOperation(operation string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, _, ok := lowestRecord(nodekit.Select(s.Sessions, func(v sessionState) bool { return v.SegmentOperation == operation }))
	return id, ok
}

func lowestRecord(records map[string]sessionState) (string, sessionState, bool) {
	if len(records) == 0 {
		return "", sessionState{}, false
	}
	id := slices.Min(slices.Collect(maps.Keys(records)))
	return id, records[id], true
}

// hasGuestRoomID reports whether any session (including one with empty Guest tools or a provisional in-flight
// runtime room start) is bound to deterministic roomID.
func (s *stateFile) hasGuestRoomID(roomID string) (sessionState, bool) {
	if s == nil || roomID == "" {
		return sessionState{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guestRooms == nil {
		rooms := map[string]string{}
		for id := range s.Sessions {
			rid := s.Sessions[id].GuestRoomID
			if cur, seen := rooms[rid]; rid != "" && (!seen || id < cur) {
				rooms[rid] = id
			}
		}
		s.guestRooms = rooms
	}
	if id, ok := s.guestRooms[roomID]; ok {
		return s.Sessions[id], true
	}
	for _, rid := range s.provisionalGuestRooms {
		if rid == roomID {
			return sessionState{GuestKind: guestMeeting, GuestRoomID: roomID}, true
		}
	}
	if rev, ok := s.revokedGuestRooms[roomID]; ok {
		return sessionState{Guest: []string{}, GuestKind: cmp.Or(rev.kind, guestMeeting), Cwd: rev.cwd, GuestRoomID: roomID}, true
	}
	return sessionState{}, false
}

// keepRestrictions holds v to what old, the record it replaces, already restricts; only dropping the record ends that.
func (v *sessionState) keepRestrictions(old sessionState) {
	record.PreserveReadonlyBinding(&v.DispatchReadonly, &v.EnforceReadonlyRuntime, &v.EnforceReadonlyOSSandbox, old.DispatchReadonly, old.EnforceReadonlyRuntime, old.EnforceReadonlyOSSandbox)
	if !v.BoundaryConstraints.Equal(old.BoundaryConstraints) {
		v.BoundaryConstraints = proto.MergeBoundaryConstraints(v.BoundaryConstraints, old.BoundaryConstraints)
	}
	v.RemoteAgent, v.Visitor, v.GuestKind = v.RemoteAgent || old.RemoteAgent, v.Visitor || old.Visitor, cmp.Or(record.SpecificGuestKind(v.GuestKind, old.GuestKind), v.GuestKind, old.GuestKind)
	if old.Guest != nil && (v.Guest == nil || len(old.Guest) == 0) { // attestSessionGuest may give a live guest other tools
		v.Guest = slices.Clone(old.Guest)
	}
}

// storeLocked writes v, with what was pending for it and what the record already restricts, as session id's record (mu
// held), keeping guestRooms right. It returns the record it stored: persist that one, not v.
func (s *stateFile) storeLocked(id string, v sessionState) sessionState {
	old := s.Sessions[id]
	v.paneRun = nil
	if v.Pane != "" && old.Pane == v.Pane && old.StartedAt.Equal(v.StartedAt) && old.Incarnation == v.Incarnation {
		v.paneRun = old.paneRun
	}
	if old.GuestRoomID != v.GuestRoomID {
		s.guestRooms = nil
	}
	if !v.contentTaintCleared {
		s.pendingTaint.Reconcile(id, &v.ContentTaint, &v.contentTaintCleared)
	}
	s.pendingBoundary.Reconcile(id, &v.BoundaryConstraints)
	v.keepRestrictions(old)
	s.Sessions[id] = v
	return v
}

// storeAndUnlock ends an operation that holds persistMu and mu: it stores v, lets go of mu and sends the hub what it
// stored. It returns whether there was a way to send it.
func (s *stateFile) storeAndUnlock(id string, v sessionState) bool {
	v = s.storeLocked(id, v)
	persist := s.persist
	s.mu.Unlock()
	if persist != nil {
		persist(id, v)
	}
	return persist != nil
}

// dropLocked removes session id's record (mu held), keeping guestRooms right. It returns the record with what was
// pending for it, to persist as a tombstone; the pending entry stays, for reads of the id now without a record.
func (s *stateFile) dropLocked(id string) sessionState {
	old := s.Sessions[id]
	if old.GuestRoomID != "" {
		s.guestRooms = nil
	}
	delete(s.Sessions, id)
	old.ContentTaint = proto.MergeContentTaint(old.ContentTaint, s.pendingTaint.Get(id))
	old.BoundaryConstraints = proto.MergeBoundaryConstraints(old.BoundaryConstraints, s.pendingBoundary.Get(id))
	return old
}

// revokedGuestKind reports whether id was revoked/aborted/deleted as a guest session in this node process.
func (s *stateFile) revokedGuestKind(id string) (string, bool) {
	kind, _, ok := s.revokedGuestInfo(id)
	return kind, ok
}

// revokedGuestInfo reports whether id was revoked/aborted/deleted as a guest session along with its kind and cwd.
func (s *stateFile) revokedGuestInfo(id string) (string, string, bool) {
	if s == nil || id == "" {
		return "", "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rev, ok := s.revokedGuests[id]
	return rev.kind, rev.cwd, ok
}

// byGuestRoom finds a runtime guest room session previously created for the deterministic manager roomID (#20011).
func (s *stateFile) byGuestRoom(roomID string) (string, sessionState, bool) {
	if s == nil || roomID == "" {
		return "", sessionState{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return lowestRecord(nodekit.Select(s.Sessions, func(v sessionState) bool { return v.GuestRoomID == roomID && len(v.Guest) > 0 }))
}

// panes is the session each remembered pane was given to last, to bind it to again after a restart (herdr pane ids are not
// reused while the server lives). A record keeps the pane its session left, so several can name one: the last to start or
// to be seen running there has it.
func (s *stateFile) panes() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for id, v := range s.Sessions {
		cur, had := out[v.Pane], s.Sessions[out[v.Pane]]
		later := nodekit.LastSeen(v.StartedAt, v.RanAt).Compare(nodekit.LastSeen(had.StartedAt, had.RanAt))
		if v.Pane != "" && (cur == "" || cmp.Or(later, v.StartedAt.Compare(had.StartedAt), cmp.Compare(cur, id)) > 0) {
			out[v.Pane] = id
		}
	}
	return out
}

// confirmPaneRun follows actual readiness. Neither a restored binding nor a
// provisional start proves that this node ran the session.
func (s *stateFile) confirmPaneRun(id, pane string, boot time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.Sessions[id]; ok && pane != "" && v.Pane == pane {
		v.paneRun = &boot
		s.Sessions[id] = v
	}
}

func (s *stateFile) setPane(id, pane string) {
	s.update(id, func(v *sessionState) bool { return v.moveTo(pane) })
}

func (v *sessionState) moveTo(pane string) bool {
	if v.Pane == pane {
		return false
	}
	v.Pane, v.ReclaimedHerdr, v.OrcaTerminal = pane, false, nil
	return true
}

// runIn is moveTo for a session seen to run in pane at seen, zero when it was not.
func (v *sessionState) runIn(pane string, seen time.Time) bool {
	changed := v.moveTo(pane) || seen.Unix() > v.RanAt
	v.RanAt = max(v.RanAt, seen.Unix())
	return changed
}

// bindPane has bind give pane to session id under the bindings' lock and has id's record, if there is one, say the same.
// No other binding comes between the two, so the records reach the hub in the order of the bindings. bind returns when
// the session was seen to run there if the pane was another's before, else zero: that is RanAt too, which panes goes by.
func (s *stateFile) bindPane(id, pane string, bindings sync.Locker, bind func() (seen time.Time)) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	bindings.Lock()
	seen := bind()
	v, persist, _ := s.updateRecordLocked(id, nil, func(v *sessionState) bool { return v.runIn(pane, seen) })
	bindings.Unlock()
	if persist != nil {
		persist(id, v)
	}
}

// movePane writes what a scan found: pane is id's and not left's any more. A start record st goes over from left to id
// whatever became of the pane since: what it restricts goes with it. Only the pane follows the bindings, as bound tells them
// under their lock: who holds pane now, where id is ("" for nowhere) and when it was seen there. Without a record to hand
// over nothing is written once pane is another's. It keeps bindPane's order.
func (s *stateFile) movePane(id, pane string, st *sessionState, left []string, bindings sync.Locker, bound func() (holder, at string, seen time.Time)) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	var writes []func()
	stage := func(id string, initial *sessionState, change func(v *sessionState) bool) {
		if v, persist, _ := s.updateRecordLocked(id, initial, change); persist != nil {
			writes = append(writes, func() { persist(id, v) })
		}
	}
	bindings.Lock()
	if holder, at, seen := bound(); holder == id || st != nil && len(left) > 0 {
		stage(id, &sessionState{}, func(v *sessionState) bool {
			if st != nil {
				next := *st
				next.moveTo(at)
				*v, _ = s.preserveLocked(id, next)
				s.indexStartAlias(id, v.LaunchTranscript)
			}
			return v.runIn(at, seen) || st != nil
		})
		for _, old := range left {
			stage(old, nil, func(v *sessionState) bool {
				gone := old != id && old != holder && v.Pane == pane
				if gone {
					v.Pane = ""
				}
				return gone
			})
		}
	}
	bindings.Unlock()
	for _, write := range writes {
		write()
	}
}

// forgetPane takes pane off every record that names it (Node.forgetPane).
func (s *stateFile) forgetPane(pane string) {
	s.mu.Lock()
	bound := nodekit.Select(s.Sessions, func(v sessionState) bool { return v.Pane == pane })
	s.mu.Unlock()
	for id := range bound {
		s.update(id, func(v *sessionState) bool { return v.Pane == pane && v.moveTo("") }) // unless in another pane since
	}
}

// preserveLocked applies state.put's rules for an existing record to v (mu held).
func (s *stateFile) preserveLocked(id string, v sessionState) (sessionState, bool) {
	if _, revoked := s.revokedGuests[id]; revoked {
		return v, false
	}
	if !v.contentTaintCleared {
		s.pendingTaint.Reconcile(id, &v.ContentTaint, &v.contentTaintCleared)
	}
	if old, ok := s.Sessions[id]; ok {
		v.mergeExisting(old)
	} else if len(v.SegmentInputs) > 0 {
		v.SegmentInputs = assistant.Merge(nil, v.SegmentInputs)
	}
	return v, true
}
func (v *sessionState) mergeExisting(old sessionState) {
	if old.contentTaintCleared && !v.ContentTaint.Active() {
		v.contentTaintCleared = true
	}
	v.keepLaunchMetadata(old)
	v.ExternalResume = old.ExternalResume
	v.LaunchTranscript = cmp.Or(old.LaunchTranscript, v.LaunchTranscript)
	v.SegmentRetired = old.SegmentRetired
	v.SegmentOperation = cmp.Or(old.SegmentOperation, v.SegmentOperation)
	if len(old.SegmentInputs) > 0 {
		v.SegmentInputs = old.SegmentInputs
	} else if len(v.SegmentInputs) > 0 {
		v.SegmentInputs = assistant.Merge(nil, v.SegmentInputs)
	}
	// Owned by state.update: older process snapshots cannot replace the
	// idle clock, the latest compaction result, or the compaction latches.
	v.IdleCompaction, v.Compaction = old.IdleCompaction, old.Compaction
	v.AutomaticCompacts = old.AutomaticCompacts
	v.DiscussionLedger = old.DiscussionLedger
	v.CodexGoalPause = old.CodexGoalPause
	v.AgyIdleUncompactable = old.AgyIdleUncompactable
	v.AgyIdleCompacted = old.AgyIdleCompacted
	if old.IsSubagent && !v.IsSubagent {
		v.IsSubagent = true
		v.ParentSessionID = cmp.Or(v.ParentSessionID, old.ParentSessionID)
		v.ParentMachineID = cmp.Or(v.ParentMachineID, old.ParentMachineID)
		v.SubagentOrigin = cmp.Or(v.SubagentOrigin, old.SubagentOrigin)
	}
	if v.OrcaTerminal == nil && v.Pane == old.Pane {
		v.OrcaTerminal = old.OrcaTerminal
	}
	if v.Pane == old.Pane {
		v.OrcaBackendWorkspace = v.OrcaBackendWorkspace || old.OrcaBackendWorkspace
	}
	if old.CreationID != "" {
		v.CreationID, v.Incarnation = old.CreationID, old.Incarnation
	}
	v.TodoCreationID = cmp.Or(old.TodoCreationID, v.TodoCreationID)
	// A send can save its metadata after an interrupt recorded a newer Stop.
	if v.StopCauseAt < old.StopCauseAt {
		v.StopCause, v.StopCauseAt = old.StopCause, old.StopCauseAt
	}
	if v.RanAt == 0 {
		v.RanAt = old.RanAt // owned by recordRunning and bindPane
	}
	if old.RuntimeAssistant && v.Pane == "" {
		v.RuntimeAssistant = true // latch-only runtime assistant identity unless replaced by a terminal pane
	}
	if old.Guest != nil {
		v.Guest = slices.Clone(old.Guest) // a put does not alter the list either; attestSessionGuest may
	}
	v.GuestKind = cmp.Or(record.SpecificGuestKind(old.GuestKind, v.GuestKind), v.GuestKind)
	if old.GuestWebRead != nil {
		wr := *old.GuestWebRead
		v.GuestWebRead = &wr
	}
	v.GuestRoomID = cmp.Or(old.GuestRoomID, v.GuestRoomID)
	v.RevokedGuestRoomID = cmp.Or(old.RevokedGuestRoomID, v.RevokedGuestRoomID)
}

// put reports only whether its persistence callback was invoked, not whether the
// one-way notification reached durable storage.
func (s *stateFile) put(id string, v sessionState) bool {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	v, ok := s.preserveLocked(id, v)
	if !ok {
		s.mu.Unlock()
		return false
	}
	s.indexStartAlias(id, v.LaunchTranscript)
	return s.storeAndUnlock(id, v)
}

// setProvisionalGuestRoom remembers runtime session id -> deterministic room id in memory only during an in-flight
// guest session.start (before post-start verification promotes it into persisted GuestRoomID).
func (s *stateFile) setProvisionalGuestRoom(id, roomID string) {
	if s == nil || id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if roomID == "" {
		delete(s.provisionalGuestRooms, id)
		return
	}
	if _, revoked := s.revokedGuests[id]; revoked {
		return
	}
	if s.provisionalGuestRooms == nil {
		s.provisionalGuestRooms = map[string]string{}
	}
	s.provisionalGuestRooms[id] = roomID
}

func (s *stateFile) provisionalGuestRoom(id string) string {
	if s == nil || id == "" {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.provisionalGuestRooms[id]
}

// revokeGuest permanently revokes guest session id in memory and persists a fail-closed empty-tools record
// when persisted guest state existed, preventing aborted/escalated/deleted guest sessions from losing isolation.
func (s *stateFile) revokeGuest(id, kind string) {
	s.revokeGuestWithCwd(id, kind, "")
}

func (s *stateFile) revokeGuestWithCwd(id, kind, cwd string) {
	if s == nil || id == "" {
		return
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	old := s.Sessions[id]
	prevRev := s.revokedGuests[id]
	roomID := cmp.Or(strings.TrimSpace(old.GuestRoomID), strings.TrimSpace(s.provisionalGuestRooms[id]))
	old = s.dropLocked(id)
	delete(s.provisionalGuestRooms, id)
	effectiveKind := record.SpecificGuestKind(kind, old.GuestKind, prevRev.kind)
	tombstoneKind := cmp.Or(effectiveKind, "revoked")
	effectiveCwd := cmp.Or(strings.TrimSpace(cwd), strings.TrimSpace(old.Cwd), strings.TrimSpace(prevRev.cwd))
	if s.revokedGuests == nil {
		s.revokedGuests = map[string]revokedGuest{}
	}
	s.revokedGuests[id] = revokedGuest{kind: tombstoneKind, cwd: effectiveCwd}
	if roomID != "" {
		if s.revokedGuestRooms == nil {
			s.revokedGuestRooms = map[string]revokedGuest{}
		}
		prevRoom := s.revokedGuestRooms[roomID]
		s.revokedGuestRooms[roomID] = revokedGuest{kind: cmp.Or(record.SpecificGuestKind(prevRoom.kind, effectiveKind), guestMeeting), cwd: cmp.Or(prevRoom.cwd, effectiveCwd)}
	}
	persist := s.persist
	s.mu.Unlock()
	if persist != nil {
		old.Guest, old.GuestKind, old.GuestRoomID = []string{}, tombstoneKind, ""
		old.RevokedGuestRoomID = cmp.Or(roomID, strings.TrimSpace(old.RevokedGuestRoomID))
		old.Cwd = cmp.Or(old.Cwd, effectiveCwd)
		if old.StartedAt.IsZero() {
			old.StartedAt = time.Now().UTC()
		}
		persist(id, old)
	}
}

// delete removes session id from in-memory state (used when permanently deleting or aborting a guest meeting room).
// When the session carried any guest state (Guest, GuestKind, or GuestRoomID), it is recorded as revoked in memory
// and persisted with empty tools and a non-empty tombstone kind so subsequent RPCs and restarts stay fail-closed.
func (s *stateFile) delete(id string) {
	if s == nil || id == "" {
		return
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	old, had := s.Sessions[id]
	prevRev := s.revokedGuests[id]
	roomID := cmp.Or(strings.TrimSpace(old.GuestRoomID), strings.TrimSpace(s.provisionalGuestRooms[id]))
	old = s.dropLocked(id)
	delete(s.provisionalGuestRooms, id)
	wasGuest := (had && (old.Guest != nil || old.GuestKind != "" || old.GuestRoomID != "")) || roomID != ""
	effKind := record.SpecificGuestKind(old.GuestKind, prevRev.kind)
	tombstoneKind := cmp.Or(effKind, "revoked")
	effectiveCwd := cmp.Or(strings.TrimSpace(old.Cwd), strings.TrimSpace(prevRev.cwd))
	if wasGuest {
		if s.revokedGuests == nil {
			s.revokedGuests = map[string]revokedGuest{}
		}
		s.revokedGuests[id] = revokedGuest{kind: tombstoneKind, cwd: effectiveCwd}
		if roomID != "" {
			if s.revokedGuestRooms == nil {
				s.revokedGuestRooms = map[string]revokedGuest{}
			}
			prevRoom := s.revokedGuestRooms[roomID]
			s.revokedGuestRooms[roomID] = revokedGuest{kind: cmp.Or(record.SpecificGuestKind(prevRoom.kind, effKind), guestMeeting), cwd: cmp.Or(prevRoom.cwd, effectiveCwd)}
		}
	}
	persist, onDelete := s.persist, s.onDelete
	s.mu.Unlock()
	if wasGuest && persist != nil {
		old.Guest, old.GuestKind, old.GuestRoomID = []string{}, tombstoneKind, ""
		old.RevokedGuestRoomID = cmp.Or(roomID, strings.TrimSpace(old.RevokedGuestRoomID))
		old.Cwd = cmp.Or(old.Cwd, effectiveCwd)
		persist(id, old)
	} else if !wasGuest && onDelete != nil {
		onDelete(id)
	}
}
