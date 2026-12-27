package runtimeextras

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type clientMsgIDKey struct{}

// WithClientMsgID attaches the app or channel message id that produced the current send.
func WithClientMsgID(ctx context.Context, id string) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, clientMsgIDKey{}, id)
}

// ClientMsgIDFrom returns the message id attached to ctx, if any.
func ClientMsgIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(clientMsgIDKey{}).(string)
	return id
}

// PolicyRotates reports whether a runtime carrying the input policy starts a new native session when the
// sent text differs from the conversation's running text.
func PolicyRotates(rotating, carriesPolicy bool, sending, running string) bool {
	return rotating && carriesPolicy && sending != running
}

// FileExists reports whether path names an existing file, using presence when supplied.
func FileExists(path string, presence func(string) (bool, error)) bool {
	if presence == nil {
		info, err := os.Stat(path)
		return err == nil && !info.IsDir()
	}
	isDir, err := presence(path)
	return err == nil && !isDir
}

// SettleDownstreamArchived marks a resting session archived in its downstream harness as archived and idle,
// clearing any pending question markers so decorateAwaits / archiveread.Settle never leave it unread or awaiting reply (#23113).
func SettleDownstreamArchived(s *proto.Session) {
	if s.Status == proto.StatusDone {
		s.Status = proto.StatusIdle
	}
	s.Archived = true
	s.Asks, s.AsksRead = "", true
	s.CanFork = false
	ClearForkCap(s)
}

// SortNewestFirst sorts list by UpdatedAt, newest first, ties in coming order (stable): it sorts the rows' positions and
// moves each row once, instead of moving each 1,520-byte row over and over (250 us -> 50 us on a 300-row list).
func SortNewestFirst(list []proto.Session) {
	order := make([]int32, len(list))
	for i := range order {
		order[i] = int32(i)
	}
	slices.SortStableFunc(order, func(a, b int32) int {
		return cmp.Or(list[b].UpdatedAt.Compare(list[a].UpdatedAt), cmp.Compare(list[a].SessionID, list[b].SessionID))
	})
	// Row i takes the row at order[i]: each cycle of the permutation is followed once, its first row held aside.
	for i := range order {
		if order[i] < 0 || int(order[i]) == i {
			continue
		}
		held := list[i]
		j := i
		for {
			k := int(order[j])
			order[j] = -1 // in place
			if k == i {
				list[j] = held
				break
			}
			list[j] = list[k]
			j = k
		}
	}
}

// AppendEditedExecutionErrorNotice appends the edited-command error notice to a tool result, cloning content first.
func AppendEditedExecutionErrorNotice(res proto.ToolResult, editedText string) proto.ToolResult {
	if !res.IsError {
		return res
	}
	notice := proto.EditedExecutionErrorNotice(editedText)
	if notice == "" {
		return res
	}
	if len(res.Content) == 0 {
		res.Content = []proto.Content{{Type: "text", Text: notice}}
		return res
	}
	res.Content = slices.Clone(res.Content)
	for i := len(res.Content) - 1; i >= 0; i-- {
		if res.Content[i].Type == "text" {
			if strings.TrimSpace(res.Content[i].Text) == "" {
				res.Content[i].Text = notice
			} else {
				res.Content[i].Text = strings.TrimRight(res.Content[i].Text, "\n") + "\n\n" + notice
			}
			return res
		}
	}
	res.Content = append(res.Content, proto.Content{Type: "text", Text: notice})
	return res
}

// ClosedSessionsToKeep filters a runtime's closed-marked rows against its latest list. Rows that are still
// starting or active are stale closed marks and their stop causes are returned for cleanup; idle/done non-archived
// rows remain closed.
func ClosedSessionsToKeep(list []proto.Session, closed map[string]bool) (keep map[string]bool, clearStopCauses []string) {
	keep = make(map[string]bool, len(closed))
	for _, s := range list {
		if !closed[s.SessionID] {
			continue
		}
		if s.Starting || s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked {
			clearStopCauses = append(clearStopCauses, s.SessionID)
			continue
		}
		if !s.Archived && (s.Status == proto.StatusIdle || s.Status == proto.StatusDone) {
			keep[s.SessionID] = true
		}
	}
	return keep, clearStopCauses
}

// BuildSessionModesParams constructs the session.modes request, omitting empty optional fields by passing them as
// empty strings and adding queue/orchestrator overrides only when present.
func BuildSessionModesParams(sessionID, permissionMode, model, effort string, cancelQueued bool, orchestrator *proto.OrchestratorConfig) map[string]any {
	params := map[string]any{
		"session_id":      sessionID,
		"permission_mode": permissionMode,
		"effort":          effort,
		"model":           model,
	}
	if cancelQueued {
		params["cancel_queued_model"] = true
	}
	if orch := orchestrator.Normalized(); orch != nil {
		params["orchestrator"] = orch
	}
	return params
}

// CursorModelEffortPatch applies a Cursor runtime's reported model/effort to the cached row. When both reported
// fields are empty, the row is unchanged.
func CursorModelEffortPatch(currentModel, currentEffort, reportedModel, reportedEffort string) (model, effort string, changed bool) {
	model, effort = strings.TrimSpace(reportedModel), strings.TrimSpace(reportedEffort)
	if model == "" && effort == "" {
		return currentModel, currentEffort, false
	}
	if model == "" {
		model = currentModel
	}
	return model, effort, model != currentModel || effort != currentEffort
}

// RuntimeSettledMode is the permission mode a runtime's session.send answer says the turn runs in, else sent.
func RuntimeSettledMode(said json.RawMessage, sent string) string {
	var r struct {
		PermissionMode string `json:"permission_mode"`
	}
	if len(said) > 0 && json.Unmarshal(said, &r) == nil && r.PermissionMode != "" {
		return r.PermissionMode
	}
	return sent
}

// SpecificGuestKind returns the first trimmed non-empty guest kind that is not the generic "revoked" fallback.
func SpecificGuestKind(kinds ...string) string {
	for _, k := range kinds {
		k = strings.TrimSpace(k)
		if k != "" && k != "revoked" {
			return k
		}
	}
	return ""
}

// FilterLaunchers keeps at most maxCount entries whose name is a shell or runtime id and whose agent is a valid
// runtime id, deduplicating by name. prepare clips each accepted entry in place before it is appended.
func FilterLaunchers[T any](list []T, maxCount int, shellNameValid, idValid func(string) bool, fields func(T) (name, agent string), prepare func(*T)) []T {
	out := make([]T, 0, min(len(list), maxCount))
	seen := map[string]bool{}
	for i := range list {
		if len(out) == maxCount {
			break
		}
		name, agent := fields(list[i])
		if seen[name] || (!shellNameValid(name) && !idValid(name)) || (agent != "" && !idValid(agent)) {
			continue
		}
		seen[name] = true
		prepare(&list[i])
		out = append(out, list[i])
	}
	return out
}

// ClipText trims surrounding whitespace and truncates s to at most n runes.
func ClipText(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// PreviewTextIndex maps every session and subagent id to its last text so the previous snapshot can fill rows
// that report only the botmux sentinel without holding an extra lock on every preview lookup.
func PreviewTextIndex(sessions []proto.Session) map[string]string {
	index := make(map[string]string, len(sessions))
	for i := range sessions {
		s := &sessions[i]
		index[s.SessionID] = s.LastText
		for _, a := range s.Subagents {
			index[a.SessionID] = a.LastText
		}
	}
	return index
}

// CleanLauncherModels filters launcher models to the bounded, valid set, clipping text through clip and validating
// mode/effort pairs through valid.
func CleanLauncherModels(in []proto.AgentModel, maxModels, maxText int, clip func(string, int) string, valid func(string, string) error) []proto.AgentModel {
	clipModel := func(s string) string { return clip(s, maxText) }
	models := make([]proto.AgentModel, 0, min(len(in), maxModels))
	for _, m := range in {
		if len(models) == maxModels {
			break
		}
		if m.ID = clipModel(m.ID); m.ID == "" {
			continue
		}
		m.Name, m.Description, m.Resolved, m.DefaultEffort = clipModel(m.Name), clipModel(m.Description), clipModel(m.Resolved), clipModel(m.DefaultEffort)
		efforts := m.Efforts[:0:0]
		for _, e := range m.Efforts {
			if e != "" && valid("", e) == nil {
				efforts = append(efforts, e)
			}
		}
		m.Efforts = efforts
		models = append(models, m)
	}
	return models
}

// UnheldBackgroundEndTimes collects shell/monitor background tasks of a resting runtime session that are no longer
// held by the runtime, mapped to their last sign of life.
func UnheldBackgroundEndTimes(s *proto.Session, held []string, at time.Time, lastOutput func([]proto.BackgroundTask) time.Time) map[proto.BackgroundTaskID]time.Time {
	if s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked || len(s.Background) == 0 {
		return nil
	}
	gone := map[proto.BackgroundTaskID]time.Time{}
	for _, t := range s.Background {
		if t.ID == "" || t.Kind != proto.BackgroundTaskKindShell && t.Kind != proto.BackgroundTaskKindMonitor ||
			slices.Contains(held, string(t.ID)) {
			continue
		}
		end := at
		if !t.StartedAt.IsZero() && end.Before(t.StartedAt) {
			end = t.StartedAt
		}
		if out := lastOutput([]proto.BackgroundTask{t}); out.After(end) {
			end = out
		}
		gone[t.ID] = end
	}
	return gone
}

// MergeUniqueBackground appends entries from extra whose IDs are not already present in base.
func MergeUniqueBackground(base, extra []proto.BackgroundTask) []proto.BackgroundTask {
	seen := make(map[proto.BackgroundTaskID]bool, len(base)+len(extra))
	for _, task := range base {
		seen[task.ID] = true
	}
	for _, task := range extra {
		if !seen[task.ID] {
			base = append(base, task)
			seen[task.ID] = true
		}
	}
	return base
}

// Lineage returns pid and its ancestors, nearest first, up to limit entries (stopping at init/errors/cycles).
func Lineage(pid, limit int, parent func(int) (int, error)) []int {
	var out []int
	for range limit {
		out = append(out, pid)
		next, err := parent(pid)
		if err != nil || next <= 1 || next == pid {
			break
		}
		pid = next
	}
	return out
}

// OutermostEnv returns key from the ancestor closest to the root in line.
func OutermostEnv(line []int, key string, envOf func(int) map[string]string) string {
	for i := len(line) - 1; i >= 0; i-- {
		if v := envOf(line[i])[key]; v != "" {
			return v
		}
	}
	return ""
}

// FirstMapMatch returns the first value in m matching an element of pids.
func FirstMapMatch(pids []int, m map[int]string) (string, bool) {
	for _, p := range pids {
		if id, ok := m[p]; ok {
			return id, true
		}
	}
	return "", false
}

// StrictDescendant reports whether pid strictly descends from ancestor within limit hops.
func StrictDescendant(pid, ancestor, limit int, parent func(int) (int, error)) bool {
	if pid <= 1 || ancestor <= 1 || pid == ancestor {
		return false
	}
	return slices.Contains(Lineage(pid, limit, parent)[1:], ancestor)
}

// VerifiedSessionRequiredMsg returns the verified-session error message for name.
func VerifiedSessionRequiredMsg(name string) string {
	if assistantwire.IsA2ATool(name) {
		return "A2A requires a verified local session"
	}
	if name == assistantwire.ArtifactToolName {
		return WebPublishVerifiedSessionRequiredMsg()
	}
	return name + " requires a verified local Persona session"
}

// FirstMatchingPaneSession returns the first non-empty session returned by match for reqPane (when set) or any pane in panes.
func FirstMatchingPaneSession(panes []string, reqPane string, match func(string) string) string {
	if len(panes) == 0 {
		return ""
	}
	if reqPane != "" {
		if !slices.Contains(panes, reqPane) {
			return ""
		}
		return match(reqPane)
	}
	for _, pane := range panes {
		if id := match(pane); id != "" {
			return id
		}
	}
	return ""
}

// AssistantWorkerEntry describes one tracked runtime assistant worker for nearest-first caller matching.
type AssistantWorkerEntry struct {
	pid, runtimePID int
	host            any
	session         string
}

// NewAssistantWorkerEntry constructs an AssistantWorkerEntry for OtherAssistantWorker.
func NewAssistantWorkerEntry(host any, pid, runtimePID int, session string) AssistantWorkerEntry {
	return AssistantWorkerEntry{pid: pid, runtimePID: runtimePID, host: host, session: session}
}

// OtherAssistantWorker reports whether the nearest tracked worker of rt in line runs a conversation other than session.
func OtherAssistantWorker(workers []AssistantWorkerEntry, rt any, rtPID int, line []int, same func(worker string) bool) bool {
	for _, pid := range line {
		matchedSelf, matchedOther := false, false
		for _, w := range workers {
			if w.pid != pid || (w.host != rt && (rtPID <= 0 || w.runtimePID != rtPID)) {
				continue
			}
			if same(w.session) {
				matchedSelf = true
			} else {
				matchedOther = true
			}
		}
		if matchedOther {
			return true
		}
		if matchedSelf {
			return false
		}
	}
	return false
}
