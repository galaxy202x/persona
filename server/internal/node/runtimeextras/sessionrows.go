package runtimeextras

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/proto"
)

const maxTaskText = 500

var (
	sharedFalseBool = false
	sharedTrueBool  = true
)

// SplitChild splits a runtime session's subagent id, "<parent>@<child>", when both parts are valid runtime IDs.
func SplitChild(id string, validID func(string) bool) (parent, child string, ok bool) {
	parent, child, ok = strings.Cut(id, "@")
	return parent, child, ok && validID(parent) && validID(child)
}

// SanitizeSessionWork bounds the subagents and background tasks in a runtime row.
func SanitizeSessionWork(s *proto.Session, agy bool, preview func(id, text string) string, validID func(string) bool,
	maxSubagents, maxBackground, maxEnded int,
) {
	subs := s.Subagents[:0:0]
	seen := map[string]bool{}
	for _, a := range s.Subagents {
		if len(subs) == maxSubagents || !validID(a.ID) || seen[a.ID] {
			continue
		}
		seen[a.ID] = true
		a.SessionID = s.SessionID + "@" + a.ID
		a.Description = clipTaskText(a.Description)
		a.LastText = clipTaskText(preview(a.SessionID, a.LastText))
		a.Type, a.Model = clipTaskText(a.Type), clipTaskText(a.Model)
		subs = append(subs, a)
	}
	s.Subagents = subs
	if len(s.Subagents) == 0 {
		s.Subagents = nil
	}
	s.Background = BackgroundTasks(s.Background, maxBackground, agy)
	s.SetBackgroundEnded(BackgroundTasks(s.BackgroundEnded(), maxEnded, agy))
}

func clipTaskText(t string) string {
	if r := []rune(t); len(r) > maxTaskText {
		return string(r[:maxTaskText]) + "…"
	}
	return t
}

// PlanInfo bounds and normalizes a runtime-reported plan.
func PlanInfo(p *proto.PlanInfo) *proto.PlanInfo {
	if p == nil || p.Total <= 0 {
		return nil
	}
	cp := *p
	if cp.Done < 0 {
		cp.Done = 0
	} else if cp.Done > cp.Total {
		cp.Done = cp.Total
	}
	cp.Current = proto.ClipPlanLine(cp.Current)
	cp.Items = proto.SanitizePlanSteps(cp.Items)
	if !cp.At.IsZero() {
		cp.At = cp.At.UTC()
	}
	return &cp
}

// BackgroundTasks bounds and sanitizes task metadata from the runtime wire.
func BackgroundTasks(source []proto.BackgroundTask, limit int, agy bool) []proto.BackgroundTask {
	var bg []proto.BackgroundTask
	for _, t := range source {
		if len(bg) == limit {
			break
		}
		if strings.TrimSpace(string(t.ID)) == "" {
			continue
		}
		switch {
		case t.Kind == proto.BackgroundTaskKindAgent:
		case agy && (t.Kind == proto.BackgroundTaskKindMonitor || t.Kind == proto.BackgroundTaskKindWorkflow):
		default:
			t.Kind = proto.BackgroundTaskKindShell
		}
		t.ID, t.Description, t.Command, t.OutputFile = proto.BackgroundTaskID(clipTaskText(string(t.ID))), clipTaskText(t.Description), clipTaskText(t.Command), ""
		bg = append(bg, t)
	}
	return bg
}

// ScopedAlwaysKeys builds scoped always-allow keys for a local assistant environment runtime.
func ScopedAlwaysKeys(toolName string, toolInput json.RawMessage, inboxOrigin bool,
	isTruncated func(string) bool, fileScope func(json.RawMessage) string, knownTool func(string) bool,
) []string {
	if strings.EqualFold(toolName, "Bash") {
		if inboxOrigin {
			return nil
		}
		var bashIn struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(toolInput, &bashIn) != nil || strings.TrimSpace(bashIn.Command) == "" || isTruncated(bashIn.Command) {
			return nil
		}
		return []string{"tool:Bash"}
	}
	lower := strings.ToLower(toolName)
	switch lower {
	case "read", "edit", "write", "multiedit", "notebookedit":
		scope := fileScope(toolInput)
		if scope == "" {
			return nil
		}
		tool := "Edit"
		if lower == "read" {
			tool = "Read"
		}
		return []string{"tool:" + tool + "(" + scope + ")"}
	case "delete_file", "move_file", "remove_file", "rename_file", "copy_file",
		"multi_replace_file_content", "replace_file_content", "write_to_file", "write_file",
		"edit_file", "view_file", "read_file", "notebook_edit", "run_command", "execute_command", "shell":
		return nil
	}
	if !knownTool(toolName) && HasPathOrCommandInput(toolInput) {
		return nil
	}
	return []string{"tool:" + toolName}
}

func ShellLauncherNames(count int, item func(index int) (name string, runtimeFallback bool)) map[string]bool {
	names := make(map[string]bool, count)
	for i := 0; i < count; i++ {
		name, fallback := item(i)
		if !fallback {
			names[name] = true
		}
	}
	return names
}

// FileRuleScope extracts the directory rule for a runtime file tool call.
func FileRuleScope(input json.RawMessage, home string, truncated func(string) bool, realPath func(string) string) string {
	return runtimereg.FileRuleScope(input, home, truncated, func(p string) (bool, bool) {
		fi, err := os.Lstat(p)
		if err != nil {
			return false, false
		}
		return fi.Mode()&os.ModeSymlink != 0 || fi.IsDir(), true
	}, realPath)
}

// ParseSessionRowExtras decodes the extra fields of a runtime sessions push in one pass.
// ok is false when the push uses the legacy shape and the caller must use its field readers.
func ParseSessionRowExtras(params json.RawMessage, rows int, validRuntimeID, validTranscriptID func(string) bool,
	unlistedSet func([]string) map[string]bool, transcriptOK func(id, transcript string) bool, threadOK func(id, thread string) bool,
	conversation func(id, value string) (string, bool), cleanHeld func([]string) []string,
) (resume map[string][]string, transcripts map[string]string, earlier map[string][]string, threads map[string]string,
	agyConversations map[string]string, unlisted map[string]bool, unlistedSaid bool, held map[string][]string, ok bool,
) {
	type extras struct {
		SessionID       string   `json:"session_id"`
		ResumeArgv      []string `json:"resume_argv"`
		Transcript      string   `json:"transcript"`
		Earlier         []string `json:"earlier_transcripts"`
		CodexThread     string   `json:"codex_thread"`
		AgyConversation string   `json:"agy_conversation"`
		Held            []string `json:"background_held"`
	}
	var p struct {
		Sessions []extras `json:"sessions"`
		Unlisted []string `json:"unlisted_transcripts"`
	}
	p.Sessions = make([]extras, 0, rows)
	if json.Unmarshal(params, &p) != nil {
		return nil, nil, nil, nil, nil, nil, false, nil, false
	}
	resume = map[string][]string{}
	transcripts = map[string]string{}
	unlisted = unlistedSet(p.Unlisted)
	unlistedSaid = p.Unlisted != nil
	for _, s := range p.Sessions {
		if Resumable(s.SessionID, s.ResumeArgv, validRuntimeID) {
			resume[s.SessionID] = s.ResumeArgv
		}
		if transcriptOK(s.SessionID, s.Transcript) {
			transcripts[s.SessionID] = s.Transcript
			if e := CleanEarlier(s.Transcript, s.Earlier, validTranscriptID); e != nil {
				if earlier == nil {
					earlier = map[string][]string{}
				}
				earlier[s.SessionID] = e
			}
			if s.Held != nil {
				if held == nil {
					held = map[string][]string{}
				}
				held[s.SessionID] = cleanHeld(s.Held)
			}
		}
		if threadOK(s.SessionID, s.CodexThread) {
			if threads == nil {
				threads = map[string]string{}
			}
			threads[s.SessionID] = s.CodexThread
		}
		if conv, exists := conversation(s.SessionID, s.AgyConversation); exists {
			if agyConversations == nil {
				agyConversations = map[string]string{}
			}
			agyConversations[s.SessionID] = conv
		}
	}
	return resume, transcripts, earlier, threads, agyConversations, unlisted, unlistedSaid, held, true
}

// RuntimeAlwaysKeys computes hub-owned AlwaysKeys for a runtime permission card.
func RuntimeAlwaysKeys(ix *proto.Interaction, rt, cursorRuntimeID, assistantSid, origin, home string, inSpace, isAsstSession,
	keepAlways, remoteCap, connRemote, assistantEnvironment, inboxOrigin bool,
	isGuest func(string, string) bool, isRemoteSession func(string) bool,
	truncated func(string) bool, fileScope func(json.RawMessage) string,
	cursorAlways func(string, json.RawMessage, string, string, string) []string,
) []string {
	if ix.Kind != proto.IxPermission {
		return nil
	}
	if isGuest(assistantSid, ix.Cwd) {
		ix.AlwaysLabel = ""
		return nil
	}
	if ix.SessionID != assistantSid && isGuest(ix.SessionID, ix.Cwd) {
		ix.AlwaysLabel = ""
		return nil
	}
	if !keepAlways {
		return nil
	}
	if remoteCap || connRemote || isRemoteSession(assistantSid) ||
		(ix.SessionID != assistantSid && isRemoteSession(ix.SessionID)) {
		if isAsstSession {
			ix.AlwaysLabel = ""
		}
		return nil
	}
	toolName := strings.TrimSpace(ix.ToolName)
	if assistantEnvironment {
		if isAsstSession {
			ix.AlwaysLabel = ""
		} else if strings.TrimSpace(ix.AlwaysLabel) != "" {
			return nil
		}
		if toolName == "" || len(ix.Fields) > 0 || inSpace {
			return nil
		}
		return ScopedAlwaysKeys(toolName, ix.ToolInput, inboxOrigin, truncated, fileScope, runtimereg.IsKnownUnscopedAlwaysTool)
	}
	if strings.TrimSpace(ix.AlwaysLabel) == "" || toolName == "" || len(ix.Fields) > 0 || inSpace {
		return nil
	}
	if rt == cursorRuntimeID {
		return cursorAlways(toolName, ix.ToolInput, ix.Cwd, home, origin)
	}
	if strings.EqualFold(toolName, "Bash") && inboxOrigin {
		return nil
	}
	return []string{"runtime:" + rt + ":tool:" + toolName}
}

// NormalizeRuntimeRowIdentity fills the hub-owned identity and source fields of one runtime row.
func NormalizeRuntimeRowIdentity(s *proto.Session, rt, agent, label, profilePrefix string, daemon, ownWorkspaces,
	hostRuntime bool, stopped func(string) bool,
	personaLauncher func(string) (string, bool), quotaScope func(string, string) string,
) string {
	if agent == "" {
		agent = rt
	}
	if label == "" {
		label = rt
	}
	s.MachineID, s.State, s.PendingInteractions = "", "", 0
	s.StartedByPersona = s.StartedByPersona && !daemon
	s.Assistant = false
	if !s.IsSubagent && s.AgentIntroduced() && !s.StartedByPersona && identity.IsAssistantDir(s.Cwd) {
		s.IsSubagent = true
	}
	asking := s.AskingParentSessionID()
	s.SetFold("", "", "", nil)
	s.SetSubagentProvenance("", "", "")
	s.SetAskingParentSessionID("")
	if s.Agent == "" {
		s.Agent = agent
	}
	agy := agent == agyAgentID && s.Agent == agyAgentID && !daemon
	if agy && stopped(string(s.Status)) {
		s.Background = nil
	}
	if s.AgentLabel == "" && (s.Agent == rt || (agent != "" && s.Agent == agent && agent != "claude") || daemon && s.Agent != "claude") {
		s.AgentLabel = label
	}
	if s.SpaceKind == "" {
		s.SpaceKind = rt
	}
	s.SourceKind, s.SourceInstanceID, s.SourceThreadID, s.ParentThreadID = proto.SourceRuntime, rt, "", ""
	s.SetQuotaScope("")
	if agy && personaLauncher != nil {
		if stateLauncher, ok := personaLauncher(s.SessionID); ok && stateLauncher != "" {
			s.Launcher = stateLauncher
		}
	}
	if agy && strings.HasPrefix(s.Launcher, profilePrefix) {
		s.SetQuotaScope(proto.AgyAccountScope(s.Launcher, ""))
	} else if s.TurnErrorKind == proto.TurnErrorUsageLimit && !daemon && s.Launcher != "" && quotaScope != nil {
		s.SetQuotaScope(quotaScope(rt, s.Launcher))
	}
	if hostRuntime {
		s.Host = rt
	} else {
		s.Host = ""
	}
	return asking
}

// ApplyRuntimeRowCapabilities derives the hub-visible capabilities of one runtime row.
func ApplyRuntimeRowCapabilities(s *proto.Session, rt, agent, cursorAgent, paseoRuntimeID, subagentSep,
	defaultReadOnlyReason, rowNarrowedReadOnlyReason string, daemon, sub, forkAllowed, ownWorkspaces bool,
	send, interrupt, assistant, supervisionPolicy, closeCap, reversibleClose, rename, rewindCap, forkCap,
	queueEdit, queueSendNow, remoteAgent, modesCap, modelCap bool,
	validID, validPane func(string) bool, recordPane func(string, string),
	seen map[proto.SessionCapabilities]*proto.SessionCapabilities,
	setStopCause func(string, proto.StopCause), clearStopCause func(string),
) {
	var own proto.SessionCapabilities
	if s.Capabilities != nil {
		own = *s.Capabilities
	}
	rowReadOnly := defaultReadOnlyReason
	if send && own.Read && !own.Send && s.ReadOnlyReason != "" {
		rowReadOnly = rowNarrowedReadOnlyReason
	}
	canSend := send && rowReadOnly == ""
	keeps := func(c *bool) bool { return c == nil || *c }
	rewind := rewindCap && !sub && keeps(own.Rewind)
	rewindCode := rewind && own.RewindCode != nil && *own.RewindCode
	modes := modesCap && keeps(own.Modes) && !strings.Contains(s.SessionID, subagentSep)
	if !modes {
		s.Efforts = nil
	}
	claudeModes := modes && runtimereg.Modes(modesCap, rt, agent, *s, subagentSep, paseoRuntimeID)
	permissionModes := own.PermissionModes
	if !modes || (claudeModes && s.Agent != agyAgentID && agent != agyAgentID &&
		s.Agent != cursorAgent && agent != cursorAgent) {
		permissionModes = 0
	}
	model := modelCap && keeps(own.Model) && !strings.Contains(s.SessionID, subagentSep)
	capBool := func(v bool) *bool {
		if v {
			return &sharedTrueBool
		}
		return &sharedFalseBool
	}
	agy := agent == agyAgentID && s.Agent == agyAgentID && !daemon
	localAgy := agy && !remoteAgent && rt != AgyDesktopRuntimeID && rt != "desktop-agy" && rt != "agy-remote"
	rowCaps := proto.SessionCapabilities{
		Read:              true,
		Send:              canSend,
		Interrupt:         interrupt,
		Approve:           true,
		A2AWakeOnSend:     canSend && own.A2AWakeOnSend && !sub && !s.Archived,
		SupervisionPolicy: assistant && supervisionPolicy && !sub,
		Close:             capBool(closeCap),
		ReversibleClose:   closeCap && reversibleClose,
		Rename:            capBool(rename && !sub),
		Modes:             capBool(claudeModes),
		Rewind:            capBool(rewind),
		RewindCode:        capBool(rewindCode),
		EditInPlace:       rewind,
		Fork:              forkCap && !sub && forkAllowed,
		QueueEdit:         capBool(queueEdit && !sub && keeps(own.QueueEdit)),
		QueueSendNow:      capBool(queueSendNow && !sub && keeps(own.QueueSendNow)),
		Model:             capBool(model),
		ModelQueue:        model && own.ModelQueue,
		IdleCompactIfFull: own.IdleCompactIfFull && localAgy && canSend &&
			!sub && s.PaneID == "" && !s.Archived && !s.Starting &&
			(s.Status == proto.StatusIdle || s.Status == proto.StatusDone),
		PermissionModes: permissionModes,
		StopCause:       own.StopCause,
	}
	if own.StopCause != "" {
		setStopCause(s.SessionID, own.StopCause)
	} else if s.Status == proto.StatusWorking {
		clearStopCause(s.SessionID)
	}
	if s.Capabilities = seen[rowCaps]; s.Capabilities == nil {
		s.Capabilities = new(proto.SessionCapabilities)
		*s.Capabilities = rowCaps
		seen[rowCaps] = s.Capabilities
	}
	s.ReadOnlyReason, s.Attached, s.CodexRoute, s.CodexRouteNote = rowReadOnly, false, "", ""
	if s.PaneID != "" && validPane(s.PaneID) {
		recordPane(s.SessionID, s.PaneID)
	}
	s.PaneID, s.TabID = "", ""
	if !ownWorkspaces || !validID(s.WorkspaceID) {
		s.WorkspaceID = ""
	}
}

// PreviousUpdated collects the last update time of known sessions for rows that omit it.
func PreviousUpdated(sessions []proto.Session, needed bool) map[string]time.Time {
	if !needed || len(sessions) == 0 {
		return nil
	}
	prevUpdated := make(map[string]time.Time, len(sessions))
	for _, prev := range sessions {
		if !prev.UpdatedAt.IsZero() {
			prevUpdated[prev.SessionID] = prev.UpdatedAt
		}
	}
	return prevUpdated
}

// NormalizeRuntimeRows runs the complete row normalization pipeline and keeps the valid rows at the start of list.
func NormalizeRuntimeRows(list []proto.Session, panes map[string]string, prevUpdated map[string]time.Time,
	rt, agent, label, profilePrefix, cursorAgent, paseoRuntimeID, subagentSep string,
	daemon, ownWorkspaces, hostRuntime bool, noSendReason string,
	send, interrupt, assistant, supervisionPolicy, closeCap, reversibleClose, rename, rewindCap, forkCap,
	queueEdit, queueSendNow, remoteAgent, modesCap, modelCap bool,
	forkDenied map[string]bool, validID, validPane func(string) bool,
	personaLauncher func(string) (string, bool), quotaScope func(string, string) string,
	preview func(string, string) string, snippet func(string) string,
	maxSubagents, maxBackground, maxEnded int, stopped func(string) bool,
	setStopCause func(string, proto.StopCause), clearStopCause func(string),
) []proto.Session {
	readOnly := ""
	if !send {
		readOnly = noSendReason
	}
	seen := make(map[string]bool, len(list))
	capsByValue := map[proto.SessionCapabilities]*proto.SessionCapabilities{}
	out := list[:0]
	for _, s := range list {
		if !validID(s.SessionID) || seen[s.SessionID] {
			continue
		}
		seen[s.SessionID] = true
		if (s.Status == proto.StatusWorking || s.Status == proto.StatusIdle || s.Status == proto.StatusDone) &&
			(s.State == proto.StateNeedsYou || s.PendingInteractions > 0) {
			s.Status = proto.StatusBlocked
		} else if (s.Status == proto.StatusIdle || s.Status == proto.StatusDone) && s.State == proto.StateWorking {
			s.Status = proto.StatusWorking
		}
		asking := NormalizeRuntimeRowIdentity(&s, rt, agent, label, profilePrefix, daemon, ownWorkspaces,
			hostRuntime, stopped, personaLauncher, quotaScope)
		sub := s.IsSubagent || strings.Contains(s.SessionID, subagentSep)
		agy := agent == agyAgentID && s.Agent == agyAgentID && !daemon
		ApplyRuntimeRowCapabilities(
			&s, rt, agent, cursorAgent, paseoRuntimeID, subagentSep, readOnly, noSendReason, daemon, sub,
			ForkTarget(s) && !forkDenied[s.SessionID], ownWorkspaces, send, interrupt, assistant,
			supervisionPolicy, closeCap, reversibleClose, rename, rewindCap, forkCap,
			queueEdit, queueSendNow, remoteAgent, modesCap, modelCap, validID, validPane,
			func(id, pane string) { panes[id] = pane }, capsByValue, setStopCause, clearStopCause,
		)
		NormalizeBlockedRuntimeRow(&s, asking)
		FinalizeRuntimeRow(&s, prevUpdated, preview, snippet)
		SanitizeSessionWork(&s, agy, preview, validID, maxSubagents, maxBackground, maxEnded)
		out = append(out, s)
	}
	clear(list[len(out):])
	return out
}

// MarkTerminalModelQueue advertises model queue switching for an eligible terminal row.
func MarkTerminalModelQueue(s *proto.Session, guest bool) {
	if s.SourceKind != "" || s.Assistant || s.Archived || s.IsSubagent || s.Starting ||
		s.Status == proto.StatusOffline || guest {
		return
	}
	caps := proto.SessionCapabilities{Read: true, Send: true, Interrupt: true, Approve: true, Terminal: true}
	if s.Capabilities != nil {
		caps = *s.Capabilities
	}
	if caps.Send && (caps.Model == nil || *caps.Model) {
		caps.ModelQueue = true
		s.Capabilities = &caps
	}
}

// NormalizeBlockedRuntimeRow normalizes the parent fields of a blocked child row.
func NormalizeBlockedRuntimeRow(s *proto.Session, asking string) {
	switch s.Status {
	case proto.StatusWorking, proto.StatusDone, proto.StatusIdle, proto.StatusOffline:
	case proto.StatusBlocked:
		parent := s.ParentSessionID
		if parent == "" && s.RootSessionID != s.SessionID {
			parent = s.RootSessionID
		}
		s.SetAskingParentSessionID(cmp.Or(parent, asking))
		s.IsSubagent, s.ParentSessionID, s.RootSessionID = false, "", ""
	default:
		s.Status = proto.StatusUnknown
	}
	if s.Archived && s.Status == proto.StatusDone {
		s.Status = proto.StatusIdle
	}
}

// FinalizeRuntimeRow fills presentation and time fields after the runtime row is normalized.
func FinalizeRuntimeRow(s *proto.Session, prevUpdated map[string]time.Time,
	preview func(string, string) string, snippet func(string) string,
) {
	if s.Title == "" && s.Cwd != "" {
		s.Title = filepath.Base(s.Cwd)
	}
	if s.UpdatedAt.IsZero() {
		if prev := prevUpdated[s.SessionID]; !prev.IsZero() {
			s.UpdatedAt = prev
		} else {
			s.UpdatedAt = time.Now().UTC()
		}
	}
	s.UpdatedAt = s.UpdatedAt.UTC()
	if bd := s.ContextBreakdown().Sanitized(); bd != nil {
		if bd.Free == nil && s.ContextWindow > 0 && s.ContextTokens > 0 {
			bd.Free = proto.Int(max(int(s.ContextWindow)-int(s.ContextTokens), 0))
		}
		s.SetContextBreakdown(bd)
	} else if s.ContextBreakdown() != nil {
		s.SetContextBreakdown(nil)
	}
	s.LastText = preview(s.SessionID, s.LastText)
	runtimereg.LastText(s, snippet, closeout.AskOf)
	if s.Archived {
		s.Asks, s.AsksRead = "", true
	}
	s.Plan = PlanInfo(s.Plan)
}

// AskParentSID resolves the parent session id of a runtime interaction, from its "@child" id or the row's parent.
func AskParentSID(sessionID string, hasRow bool, row proto.Session, validID func(string) bool) string {
	if parent, _, ok := SplitChild(sessionID, validID); ok {
		return parent
	}
	if hasRow {
		return cmp.Or(row.ParentSessionID, row.AskingParentSessionID())
	}
	return ""
}

// ResolveAskAssistantContext finds the assistant session that owns a runtime interaction and the live row for it.
// State-backed nodes use the persisted assistant classification; lightweight nodes fall back to the assistant cwd.
func ResolveAskAssistantContext(sessionID string, row proto.Session, hasRow, stateAvailable bool,
	validID func(string) bool, rowOf func(string) (proto.Session, bool), isAssistant func(string) bool,
) (assistantSID string, isAssistantSession bool, resolvedRow proto.Session, resolvedHasRow bool, parentSID string) {
	assistantSID = sessionID
	parentSID = AskParentSID(sessionID, hasRow, row, validID)
	if stateAvailable {
		isAssistantSession = isAssistant(sessionID)
		if !isAssistantSession {
			if parent, _, ok := SplitChild(sessionID, validID); ok && isAssistant(parent) {
				isAssistantSession = true
				assistantSID = parent
			} else if hasRow {
				if parent := cmp.Or(row.ParentSessionID, row.AskingParentSessionID()); parent != "" && isAssistant(parent) {
					isAssistantSession = true
					assistantSID = parent
				}
			}
		}
	} else {
		if hasRow && identity.IsAssistantDir(row.Cwd) && !row.IsAssistantSubagent() {
			isAssistantSession = true
		} else if parent, _, ok := SplitChild(sessionID, validID); ok {
			if parentRow, ok := rowOf(parent); ok && identity.IsAssistantDir(parentRow.Cwd) && !parentRow.IsAssistantSubagent() {
				isAssistantSession = true
				assistantSID = parent
			}
		} else if hasRow {
			if parent := cmp.Or(row.ParentSessionID, row.AskingParentSessionID()); parent != "" {
				if parentRow, ok := rowOf(parent); ok && identity.IsAssistantDir(parentRow.Cwd) && !parentRow.IsAssistantSubagent() {
					isAssistantSession = true
					assistantSID = parent
				}
			}
		}
	}
	resolvedRow, resolvedHasRow = row, hasRow
	if !resolvedHasRow && assistantSID != sessionID {
		resolvedRow, resolvedHasRow = rowOf(assistantSID)
	}
	return
}

// ResolveAskCwd derives the card working directory: persisted state cwd wins over the row, and a relative exec cwd
// joins the session cwd.
func ResolveAskCwd(rowCwd, stateCwd, rawCwd, home string) (sessionCwd, execCwd, trimmedCwd string) {
	sessionCwd = rowCwd
	if stateCwd != "" {
		sessionCwd = stateCwd
	}
	raw := strings.TrimSpace(rawCwd)
	execCwd = raw
	if execCwd != "" {
		execCwd = proto.ExpandHome(execCwd, home)
	}
	if execCwd == "" {
		execCwd = sessionCwd
	} else if !filepath.IsAbs(execCwd) && sessionCwd != "" {
		execCwd = filepath.Join(sessionCwd, execCwd)
	}
	return sessionCwd, execCwd, raw
}

// ResolveAskCardIdentity fills the interaction's display agent/label from the handshake and the live row.
func ResolveAskCardIdentity(ix *proto.Interaction, helloAgent, helloName, runtimeID string, hasRow bool, row proto.Session) {
	agent, label := helloAgent, helloName
	if agent == "" {
		agent = runtimeID
	}
	if label == "" {
		label = runtimeID
	}
	if hasRow {
		if row.Agent != "" && row.Agent != agent {
			agent = row.Agent
		}
		if row.AgentLabel != "" {
			label = row.AgentLabel
		}
		if ix.SessionTitle == "" {
			ix.SessionTitle = row.Title
		}
	}
	if agent == "claude" {
		ix.Agent, ix.AgentLabel = "", ""
	} else {
		ix.Agent, ix.AgentLabel = agent, label
	}
}

// SanitizeAskInteraction clears caller-supplied card presentation fields and pins the cwd the apps display.
func SanitizeAskInteraction(ix proto.Interaction, isAssistantSession bool, sessionCwd, execCwd string) proto.Interaction {
	ix.MachineID, ix.Screen, ix.Dialog, ix.Secret, ix.OutwardWrite, ix.DecisionClass, ix.EditableText, ix.SenderOptions, ix.DefaultSender = "", "", nil, false, false, "", "", nil, ""
	ix.LintReport, ix.DraftSHA256 = nil, ""
	ix.GatedCommand, ix.ReadOnlyCommand, ix.ReadPathsUnconfirmed, ix.MessagePreview, ix.RequiresReview = nil, false, false, nil, false
	ix.LoopPathsVerified, ix.WorkspaceWriteVerified, ix.ReadPathsVerified, ix.ExternalReadVerified = false, false, false, false
	ix.PlanSelfEntered = false
	ix.ContextView = nil
	ix = ix.WithoutQuestionBodies()
	if isAssistantSession {
		if sessionCwd != "" && execCwd != "" {
			ix.Cwd = identity.CardCwd(sessionCwd, execCwd)
		} else if ix.Cwd == "" {
			ix.Cwd = execCwd
		}
	} else if ix.Cwd == "" {
		ix.Cwd = sessionCwd
	}
	return ix
}

// defaultTabPlaceholder matches unnamed placeholder tab labels (such as "persona", "persona-2", "agent-1", or pure
// numbers) that older managers may still send in both tab_name and title on session.start.
var defaultTabPlaceholder = lazyre.New(`^(persona(-\d+)?|\d+|agent-\d+)?$`)

// legacyLocalTabSlug matches the lowercase ASCII kebab slug shape emitted by titlelang.LocalTabName / TabSlug
// (1-24 ASCII lowercase letters/digits with single inner hyphens, containing at least one 3+ ASCII-letter word).
// Older managers send that slug in both tab_name and title without title_placeholder for unlinked starts.
var (
	legacyLocalTabSlugShape = lazyre.New(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	legacyLocalTabSlugWord  = lazyre.New(`(?:^|-)[a-z]{3,}(?:-|$)`)
)

// isLegacyLocalTabPlaceholder reports whether s could have been produced as a local placeholder by an N-1 manager's
// titlelang.LocalTabName or default tab label fallback.
func isLegacyLocalTabPlaceholder(s string) bool {
	if defaultTabPlaceholder.MatchString(s) {
		return true
	}
	return len(s) <= 24 && legacyLocalTabSlugShape.MatchString(s) && legacyLocalTabSlugWord.MatchString(s)
}

// ExplicitRuntimeTitle returns the caller-supplied title to forward to a runtime on session.start, or "" when no
// explicit title was given (including when title carries only a placeholder tab label).
//
// Rolling-upgrade contract for placeholder:
//   - *placeholder == true: explicit placeholder from a new manager -> drop ("").
//   - *placeholder == false: explicit title from a new manager -> preserve even if it matches tab_name or slug shape.
//   - placeholder == nil: N-1 manager or caller that does not send title_placeholder -> when title equals tab_name and
//     matches a default tab placeholder or a legacy LocalTabName ASCII slug, treat it as a placeholder so runtimes keep
//     automatic naming.
func ExplicitRuntimeTitle(title, tab *string, placeholder *bool) string {
	if title == nil {
		return ""
	}
	trimmed := strings.TrimSpace(*title)
	if trimmed == "" {
		return ""
	}
	if placeholder != nil {
		if *placeholder {
			return ""
		}
		return trimmed
	}
	if trimmed == strings.TrimSpace(DerefString(tab)) && isLegacyLocalTabPlaceholder(trimmed) {
		return ""
	}
	return trimmed
}

// DerefString returns *s, or "" when s is nil.
func DerefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// BuildRuntimeStartParams assembles the generic session.start parameters, omitting empty optional fields.
func BuildRuntimeStartParams(cwd, prompt, launcher, model, permissionMode, effort, title, workspaceID, resume,
	sessionID, agentType, clientMsgID string, images []proto.Image,
	shell, openElsewhere, deferMCP, enforceRO bool,
) map[string]any {
	params := map[string]any{"cwd": cwd, "prompt": prompt}
	for k, v := range map[string]string{
		"launcher": launcher, "model": model, "permission_mode": permissionMode,
		"effort": effort, "title": title, "workspace_id": workspaceID, "resume": resume,
		"session_id": sessionID, "agent_type": agentType, "client_msg_id": clientMsgID,
	} {
		if v != "" {
			params[k] = v
		}
	}
	if len(images) > 0 {
		params["images"] = images
	}
	if shell {
		params["shell_launcher"] = true
	}
	if openElsewhere {
		params["open_elsewhere"] = true
	}
	if deferMCP {
		params["defer_mcp"] = true
	}
	if enforceRO {
		params["enforce_readonly"] = true
	}
	return params
}

// InboxPermissionDecision evaluates the memory and secret policy for an Inbox permission card. The callbacks keep the
// node-specific path and agent data sources in the root package.
func InboxPermissionDecision(ix proto.Interaction, sessionCwd, execCwd, memoryMessage string,
	resolveBases func(rawCwd, sessionCwd string) ([]string, bool),
	memoryDenied func(tool string, input json.RawMessage, base, sessionCwd string) bool,
	secretPathDenied func(rawCwd, sessionCwd string) bool,
	secretStepsDenied func(bases []string) bool,
) (proto.Resolution, bool) {
	if ix.Kind != proto.IxPermission {
		return proto.Resolution{}, false
	}
	inboxRawCwd := ix.Cwd
	var inboxBases []string
	badRawCwd := false
	if inboxRawCwd != "" {
		inboxBases, badRawCwd = resolveBases(inboxRawCwd, sessionCwd)
	}
	if len(inboxBases) == 0 && execCwd != "" {
		inboxBases = []string{execCwd}
	}
	if len(inboxBases) == 0 {
		inboxBases = []string{""}
	}
	if !badRawCwd {
		for _, base := range inboxBases {
			if memoryDenied(ix.ToolName, ix.ToolInput, base, sessionCwd) {
				return proto.Resolution{
					Allow:   proto.Bool(false),
					Reason:  "inbox_memory_deny",
					Message: memoryMessage,
				}, true
			}
		}
	}
	secretDenied := badRawCwd || (inboxRawCwd != "" && secretPathDenied(inboxRawCwd, sessionCwd))
	if !secretDenied {
		secretDenied = secretStepsDenied(inboxBases)
	}
	if secretDenied {
		return proto.Resolution{
			Allow:   proto.Bool(false),
			Reason:  "inbox_secret_deny",
			Message: "Inbox conversations cannot access credential or secret files.",
		}, true
	}
	return proto.Resolution{}, false
}

// EnsureInteractionID preserves a runtime-chosen interaction id or derives a stable one from the tool call. It reports
// whether the id was already valid.
func EnsureInteractionID(ix *proto.Interaction, runtimeID, agyDataDir string, validID func(string) bool, newID func() string) bool {
	ownID := ix.ID != "" && validID(ix.ID)
	if ownID {
		return true
	}
	key := ix.ToolUseID
	var sum [32]byte
	if key != "" {
		sum = sha256.Sum256([]byte(runtimeID + "\x00" + agyDataDir + "\x00" + ix.SessionID + "\x00" + ix.Kind + "\x00" + key))
	} else {
		key = newID()
		sum = sha256.Sum256([]byte(runtimeID + "\x00" + agyDataDir + "\x00" + ix.SessionID + "\x00" + ix.Kind + "\x00" + ix.ToolName + "\x00" + string(ix.ToolInput) + "\x00" + key))
	}
	ix.ID = "ix_" + hex.EncodeToString(sum[:])[:16]
	return false
}

// AssistantBashBypassAllowed reports whether an assistant Bash card may bypass the command gate based on the
// node's current mode and the session row's mode. Antigravity's inventory push can lag behind a mode change: a
// request's own bypass mode replaces the row mode only when the node also has the conversation in bypass.
func AssistantBashBypassAllowed(isInbox, nonGuest bool, nodeMode, rowMode, requestMode string) bool {
	if !isInbox && requestMode != "" && (requestMode != proto.ModeBypass || nodeMode == proto.ModeBypass) {
		rowMode = requestMode
	}
	nodeBypass := nodeMode == proto.ModeBypass && (rowMode == "" || rowMode == proto.ModeBypass)
	rowFallbackBypass := !isInbox && (nodeMode == "" || nodeMode == "auto") && rowMode == proto.ModeBypass
	return nonGuest && (nodeBypass || rowFallbackBypass)
}

// StartTranscriptPath validates a transcript named by a started session and returns it when a local path exists.
func StartTranscriptPath(sessionID, transcript string, validName func(string, string) bool, pathOf func(string) string) string {
	if validName(sessionID, transcript) && pathOf(transcript) != "" {
		return transcript
	}
	return ""
}

// RuntimeInSpace reports whether an interaction's session or current row belongs to a space.
func RuntimeInSpace(ix proto.Interaction, row func(string) (proto.Session, bool)) bool {
	if identity.InSpace(ix.Cwd) {
		return true
	}
	s, ok := row(ix.SessionID)
	return ok && (s.Space != "" || identity.InSpace(s.Cwd))
}

// ClearForkCap clears the fork capability on a copied session capability value.
func ClearForkCap(s *proto.Session) {
	if s == nil || s.Capabilities == nil || !s.Capabilities.Fork {
		return
	}
	cp := *s.Capabilities
	cp.Fork = false
	s.Capabilities = &cp
}

var truncatedCommandNoteRe = lazyre.New(`\n…（已截断，共 [0-9]+ 字节）$`)

// IsTruncatedCommandNote reports whether a Bash command ends with the hub truncation suffix.
func IsTruncatedCommandNote(command string) bool {
	return truncatedCommandNoteRe.MatchString(command)
}

// ParseGateBashCommand decodes a Bash tool input and rejects empty or truncated commands, which the
// command gate fails closed on.
func ParseGateBashCommand(input json.RawMessage, isTruncated func(string) bool) (string, bool) {
	var bashIn struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(input, &bashIn) != nil || strings.TrimSpace(bashIn.Command) == "" || isTruncated(bashIn.Command) {
		return "", false
	}
	return bashIn.Command, true
}

// GateSessionInteraction copies an interaction onto the gate session and clears hub-owned always-allow
// fields so a gate verdict never widens the caller's card.
func GateSessionInteraction(ix proto.Interaction, sessionID string) proto.Interaction {
	gateIx := ix
	gateIx.SessionID = sessionID
	gateIx.AlwaysKeys, gateIx.AlwaysLabel = nil, ""
	return gateIx
}

// BashGateInteraction additionally pins the card identity and tool name for the Bash command gate.
func BashGateInteraction(ix proto.Interaction, sessionID string) proto.Interaction {
	gateIx := GateSessionInteraction(ix, sessionID)
	gateIx.Agent, gateIx.AgentLabel = "", ""
	gateIx.ToolName = "Bash"
	return gateIx
}

// GateCommandCwd returns the command working directory, falling back to the assistant directory.
func GateCommandCwd(execCwd, home string) string {
	if execCwd != "" {
		return execCwd
	}
	return identity.AssistantDir(home)
}

// GateInSpace reports whether the command's session or row belongs to a space.
func GateInSpace(sessionCwd string, hasRow bool, row proto.Session) bool {
	return identity.InSpace(sessionCwd) || (hasRow && (row.Space != "" || identity.InSpace(row.Cwd)))
}

// GateEditableText carries the edited command text only when the call was editable.
func GateEditableText(editable bool, original string) string {
	if editable {
		return original
	}
	return ""
}

// LarkCardWithInteractionID fills a missing card interaction id with the requesting interaction id.
func LarkCardWithInteractionID(card proto.LarkLetThrough, interactionID string) proto.LarkLetThrough {
	if card.InteractionID != "" {
		return card
	}
	card.InteractionID = interactionID
	return card
}

// CommandGateContinueResolution dismisses a continuation card whose one-use approval id no longer matches.
func CommandGateContinueResolution(continueApprovalID, approvalID string) (proto.Resolution, bool) {
	if continueApprovalID != "" && approvalID != continueApprovalID {
		return proto.Resolution{Dismiss: true}, true
	}
	return proto.Resolution{}, false
}

// CommandGateDenyResolution maps a command-gate deny outcome to the card resolution, distinguishing
// pending/dismissed waits, explicit user denials and configured rule denials.
func CommandGateDenyResolution(pending, dismiss, userDenied bool, approvalID, reasonCode, reason, userNote, writeBoundaryReason string) proto.Resolution {
	if pending {
		return proto.Resolution{Dismiss: true, Pending: true, ApprovalID: approvalID, Message: reason}
	}
	if dismiss {
		return proto.Resolution{Dismiss: true, ApprovalID: approvalID, Reason: reasonCode, Message: reason}
	}
	if userDenied {
		return proto.Resolution{Allow: proto.Bool(false), Message: userNote}
	}
	gateReason := "gate_rule"
	if reasonCode == writeBoundaryReason {
		gateReason = reasonCode
	}
	return proto.Resolution{Allow: proto.Bool(false), Message: reason, Reason: gateReason}
}

// CommandGateBypassDecision handles a continuation card and the non-guest bypass auto-allow after the gate
// declined to own the command. handled=false means the ordinary permission flow continues.
func CommandGateBypassDecision(continueApprovalID string, isInbox, nonGuest bool, nodeMode, rowMode, requestMode string) (proto.Resolution, bool) {
	if continueApprovalID != "" {
		return proto.Resolution{Dismiss: true}, true
	}
	if AssistantBashBypassAllowed(isInbox, nonGuest, nodeMode, rowMode, requestMode) {
		return proto.Resolution{Allow: proto.Bool(true)}, true
	}
	return proto.Resolution{}, false
}

// RowPermissionMode returns the permission mode of an existing session row, or empty without a row.
func RowPermissionMode(hasRow bool, row proto.Session) string {
	if hasRow {
		return row.PermissionMode
	}
	return ""
}

// CommandGateOutcomeResolution maps a completed command-gate outcome to the card resolution. The proxy-edit
// side effect is injected so the decision stays stateless. handled=false means the gate does not own the card
// (a guest's native approval, or no rule matched) and the ordinary permission flow continues.
func CommandGateOutcomeResolution(
	decision, continueApprovalID, approvalID, reason string, card proto.LarkLetThrough, interactionID string,
	pending, dismiss, userDenied bool, reasonCode, userNote, editedText, original string,
	nonGuest, editable bool, writeBoundaryReason, nodeMode, rowMode string, isInbox bool, requestMode string,
	applyEdit func(proto.LarkLetThrough, string) error,
) (proto.Resolution, bool) {
	switch decision {
	case "allow":
		if res, handled := CommandGateContinueResolution(continueApprovalID, approvalID); handled {
			return res, true
		}
		if !nonGuest && card.Kind != proto.LarkThroughCard {
			return proto.Resolution{}, false
		}
		if editable && editedText != "" && editedText != original {
			card = LarkCardWithInteractionID(card, interactionID)
			if err := applyEdit(card, editedText); err != nil {
				return proto.Resolution{Allow: proto.Bool(false), Message: err.Error(), Reason: "gate_rule"}, true
			}
		}
		return proto.Resolution{Allow: proto.Bool(true), ApprovalID: approvalID, Message: reason}, true
	case "deny":
		return CommandGateDenyResolution(pending, dismiss, userDenied, approvalID, reasonCode, reason, userNote, writeBoundaryReason), true
	}
	return CommandGateBypassDecision(continueApprovalID, isInbox, nonGuest, nodeMode, rowMode, requestMode)
}

// Independent-turn evidence is part of the runtime session-row projection.
type observedTurns map[string]int

// IndependentTurns captures evidence before normalization compacts the list in place.
// Only a local runtime supporting a native probe can make this assertion.
func IndependentTurns(list []proto.Session, eligible bool) observedTurns {
	if !eligible {
		return nil
	}
	var ids observedTurns
	for i := range list {
		s := &list[i]
		if s.Capabilities != nil && s.Capabilities.IndependentTurn && s.Status == proto.StatusWorking &&
			!s.StartedByPersona && !s.Assistant && s.SessionID != "" {
			if ids == nil {
				ids = make(observedTurns)
			}
			ids[s.SessionID] = 0
		}
	}
	// Never let a duplicate id transfer evidence to a different row.
	if len(ids) > 0 {
		for i := range list {
			id := list[i].SessionID
			if _, ok := ids[id]; ok {
				ids[id]++
			}
		}
	}
	return ids
}

// Apply restores evidence to the normalized rows without mutating shared capabilities.
func (ids observedTurns) Apply(out *[]proto.Session) {
	if len(ids) == 0 {
		return
	}
	rows := *out
	for i := range rows {
		s := &rows[i]
		if ids[s.SessionID] == 1 && s.Capabilities != nil && s.Status == proto.StatusWorking && !s.StartedByPersona && !s.Assistant {
			caps := *s.Capabilities
			caps.IndependentTurn = true
			s.Capabilities = &caps
		}
	}
}
