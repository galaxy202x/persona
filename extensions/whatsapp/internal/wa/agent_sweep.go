package wa

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	agentBackgroundWaitGrace = 5 * time.Minute
	agentTodoReadTTL         = 30 * time.Second
	agentItemsBackfillPages  = 4
)

type hubUndelivered struct {
	ID    string `json:"id"`
	State string `json:"state"`
	Error string `json:"error"`
}

type hubRunningRef struct {
	Running bool `json:"running"`
}

type hubCompaction struct {
	State string `json:"state"`
}

type hubSession struct {
	MachineID            string            `json:"machine_id"`
	SessionID            string            `json:"session_id"`
	Status               string            `json:"status"`
	State                string            `json:"state"`
	Starting             bool              `json:"starting"`
	PendingInteractions  int               `json:"pending_interactions"`
	BackgroundWorking    bool              `json:"background_working"`
	BackgroundCount      int               `json:"background_count"`
	BackgroundTasksCount int               `json:"background_tasks_count"`
	RunningSubagents     int               `json:"running_subagents"`
	RunningWorkflows     int               `json:"running_workflows"`
	Background           []json.RawMessage `json:"background"`
	Subagents            []hubRunningRef   `json:"subagents,omitempty"`
	Workflows            []hubRunningRef   `json:"workflows,omitempty"`
	Queued               []string          `json:"queued,omitempty"`
	QueuedRelayed        int               `json:"queued_relayed,omitempty"`
	Undelivered          []hubUndelivered  `json:"undelivered,omitempty"`
	Compaction           *hubCompaction    `json:"compaction,omitempty"`
	TurnError            string            `json:"turn_error,omitempty"`
	Rev                  int64             `json:"rev"`
	UpdatedAt            time.Time         `json:"updated_at"`
	WokeByTask           bool              `json:"woke_by_task"`
	ContextTokens        int               `json:"context_tokens,omitempty"`
	ContextWindow        int               `json:"context_window,omitempty"`
}

// busy reports whether the session still has active foreground or background work
// (excluding coarse loop-waiting flags that can stay true indefinitely for /loop).
func (s hubSession) busy() bool {
	if s.Status == "working" ||
		s.Status == "blocked" ||
		s.State == "working" ||
		s.Starting ||
		s.PendingInteractions > 0 ||
		s.BackgroundWorking ||
		s.BackgroundCount > 0 ||
		s.BackgroundTasksCount > 0 ||
		s.RunningSubagents > 0 ||
		s.RunningWorkflows > 0 ||
		len(s.Background) > 0 ||
		(s.Compaction != nil && s.Compaction.State == "running") {
		return true
	}
	for _, sub := range s.Subagents {
		if sub.Running {
			return true
		}
	}
	for _, wf := range s.Workflows {
		if wf.Running {
			return true
		}
	}
	return false
}

// hasPendingDelivery reports whether the session's full row still holds undelivered or queued
// messages that can delay clientMsgID from entering /items, or whether clientMsgID explicitly failed.
// Only a waiting record for this exact message can trigger a queue notice.
func (s hubSession) hasPendingDelivery(clientMsgID string) (waiting bool, failedErr string, matchingWait bool) {
	if clientMsgID != "" {
		for _, u := range s.Undelivered {
			if u.ID != clientMsgID {
				continue
			}
			if u.State == "failed" {
				msg := strings.TrimSpace(u.Error)
				if msg == "" {
					msg = "消息未能送达"
				}
				return false, msg, false
			}
			return true, "", u.State == "waiting"
		}
	}
	for _, u := range s.Undelivered {
		if u.State != "failed" {
			return true, "", false
		}
	}
	if len(s.Queued) > 0 || s.QueuedRelayed > 0 {
		return true, "", false
	}
	return false, "", false
}

// statusUnknown reports whether the session's live status is temporarily undetermined
// (for example during runtime summary lag), so sweep() must not treat it as settled.
func (s hubSession) statusUnknown() bool {
	return s.Status == "unknown" || s.State == "unknown"
}

type hubTodo struct {
	ID          string     `json:"id"`
	Origin      string     `json:"origin"`
	DoneAt      *time.Time `json:"done_at"`
	CancelledAt *time.Time `json:"cancelled_at"`
	Supervision *struct {
		Supervisor string `json:"supervisor"`
		State      string `json:"state"`
	} `json:"supervision"`
}

type hubNoticeTask struct {
	Kind   string `json:"kind"`
	Status string `json:"status"`
	Title  string `json:"title"`
	TaskID string `json:"task_id"`
	Detail string `json:"detail"`
}

type hubStoredItem struct {
	Complete bool `json:"complete"`
}

type hubTurnDuration struct {
	UserItemID string `json:"user_item_id"`
}

type hubTurnItem struct {
	TS                time.Time        `json:"ts,omitzero"`
	Stored            *hubStoredItem   `json:"stored,omitempty"`
	TurnDuration      *hubTurnDuration `json:"turn_duration,omitempty"`
	ID                string           `json:"id"`
	Seq               int              `json:"seq"`
	Role              string           `json:"role"`
	Kind              string           `json:"kind"`
	Text              string           `json:"text"`
	ClientMsgID       string           `json:"client_msg_id"`
	ToolUseID         string           `json:"tool_use_id"`
	ToolName          string           `json:"tool_name"`
	ToolInput         json.RawMessage  `json:"tool_input"`
	IsError           bool             `json:"is_error"`
	FullSize          int              `json:"full_size"`
	Narration         bool             `json:"narration,omitempty"`
	Quiet             bool             `json:"codex_heartbeat_quiet,omitempty"`
	Withdrawn         bool             `json:"withdrawn,omitempty"`
	SourceFingerprint string           `json:"source_fingerprint,omitempty"`
	Wake              bool             `json:"wake"`
	Injected          json.RawMessage  `json:"injected,omitempty"`
	Task              *hubNoticeTask   `json:"task,omitempty"`
}

func (it hubTurnItem) isInjected() bool {
	trimmed := strings.TrimSpace(string(it.Injected))
	return trimmed != "" && trimmed != "null"
}

type sweepTurnResult struct {
	answer            string
	answerItem        *hubTurnItem
	anchored          bool
	hasNextUserTurn   bool
	closedFailure     bool
	pendingBackground bool
	namedLaunch       bool
	historyTruncated  bool
	maxSeq            int
	turnStart         int
	turnEnd           int
	turnHasInput      bool
}

const bgTaskStartPrefix = "Tool is running as a background task with task id:"

var (
	bgTaskIDTokenRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)
	bgShortTaskIDRe     = regexp.MustCompile(`^task-[0-9]+$`)
	bgTaskOutputRe      = regexp.MustCompile(`(?im)^[ \t]*(?:log )?output:`)
	bgTaskResultEndRe   = regexp.MustCompile(`(?i)^(?:Task(?: id)?[:=]?[ \t]+)?["']?([A-Za-z0-9][A-Za-z0-9._:/-]{0,127})["']?[ \t]+(?:was )?(?:finished|completed|done|failed|canceled|cancelled|killed|stopped)\b`)
	bgTaskStatusBlockRe = regexp.MustCompile(`(?im)^Task(?: id)?:\s*(\S+)\r?\nStatus:\s*([A-Za-z_]+)\b`)
	bgServerRestartRe   = regexp.MustCompile(`(?i)^(?:\[Notice\]\s+)?All your subagents and background tasks have been stopped`)
	bgSubagentIdleRe    = regexp.MustCompile(`(?i)^Subagent ([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) has gone idle\b`)
)

func isSweepUserPrompt(it hubTurnItem) bool {
	return it.Role == "user" && (it.Kind == "text" || it.Kind == "image") && !it.isInjected()
}

func isSweepWakeNotice(it hubTurnItem) bool {
	return it.Wake || (it.Role == "system" && it.Kind == "notice" && strings.Contains(it.Text, "后台任务有更新"))
}

func isNoticeAgentKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "agent", "subagent":
		return true
	default:
		return false
	}
}

func isNoticeTaskKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", "task", "workflow":
		return true
	default:
		return false
	}
}

func isTerminalNoticeTaskStatus(kind, status string) bool {
	st := strings.ToLower(strings.Trim(strings.TrimSpace(status), `.,;:!"'`))
	switch st {
	case "completed", "done", "finished", "failed", "error", "stopped", "cancelled", "canceled", "killed":
		return true
	case "idle":
		return isNoticeAgentKind(kind)
	default:
		return false
	}
}

func isActiveNoticeTaskStatus(status string) bool {
	st := strings.ToLower(strings.Trim(strings.TrimSpace(status), `.,;:!"'`))
	switch st {
	case "running", "queued", "pending", "started", "in_progress":
		return true
	default:
		return false
	}
}

func isReadOnlySearchTool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "read", "grep", "glob", "read_file", "view_file", "view_file_outline", "view_code_item", "grep_search", "find_by_name", "list_dir", "ls":
		return true
	default:
		return false
	}
}

func stripTimestampHeaders(text string) string {
	s := strings.TrimSpace(text)
	timed := strings.HasPrefix(s, "Created At:") || strings.HasPrefix(s, "Completed At:")
	for _, hdr := range []string{"Created At:", "Completed At:"} {
		if strings.HasPrefix(s, hdr) {
			nl := strings.IndexByte(s, '\n')
			if nl < 0 {
				return ""
			}
			s = strings.TrimSpace(s[nl+1:])
		}
	}
	if timed {
		s = strings.TrimSpace(strings.TrimPrefix(s, "Output:"))
	}
	return s
}

func extractStartedBackgroundTaskID(text string) string {
	s := stripTimestampHeaders(text)
	if !strings.HasPrefix(s, bgTaskStartPrefix) {
		return ""
	}
	rest := strings.TrimSpace(s[len(bgTaskStartPrefix):])
	if rest == "" {
		return ""
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return ""
	}
	id := strings.Trim(fields[0], `"'.,;:`)
	if !bgTaskIDTokenRe.MatchString(id) {
		return ""
	}
	return id
}

func addPendingTask(pending map[string]taskOrigin, id string, origin taskOrigin) {
	id = strings.Trim(strings.TrimSpace(id), `"'.,;:`)
	if id == "" {
		return
	}
	if slash := strings.LastIndexByte(id, '/'); slash >= 0 {
		if base := id[slash+1:]; base != "" {
			origin = max(origin, pending[base])
			delete(pending, base)
		}
		pending[id] = max(pending[id], origin)
		return
	}
	suffix := "/" + id
	var match string
	for k := range pending {
		if strings.HasSuffix(k, suffix) {
			if match != "" {
				return
			}
			match = k
		}
	}
	if match != "" {
		pending[match] = max(pending[match], origin)
		return
	}
	pending[id] = max(pending[id], origin)
}

func deletePendingTask(pending map[string]taskOrigin, id, title string) bool {
	deleteByToken := func(tok string) bool {
		tok = strings.Trim(strings.TrimSpace(tok), `"'.,;:`)
		if tok == "" {
			return false
		}
		deleted := false
		if pending[tok] != 0 {
			delete(pending, tok)
			deleted = true
		}
		if slash := strings.LastIndexByte(tok, '/'); slash >= 0 {
			if base := tok[slash+1:]; base != "" && pending[base] != 0 {
				delete(pending, base)
				deleted = true
			}
			return deleted
		}
		suffix := "/" + tok
		var matchKey string
		matches := 0
		for k := range pending {
			if strings.HasSuffix(k, suffix) {
				matchKey = k
				matches++
			}
		}
		if matches == 1 {
			delete(pending, matchKey)
			deleted = true
		}
		return deleted
	}
	if deleteByToken(id) {
		return true
	}
	return !strings.Contains(id, "/") && !bgShortTaskIDRe.MatchString(strings.TrimSpace(id)) && deleteByToken(title)
}

func completedTaskIDs(text string) []string {
	var ids []string
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		match := bgTaskResultEndRe.FindStringSubmatch(line)
		if len(match) != 2 {
			break
		}
		ids = append(ids, match[1])
		if strings.Trim(line[len(match[0]):], ".! ") != "" {
			break
		}
	}
	return ids
}

func looksLikeManageTaskOutput(text string) bool {
	s := stripTimestampHeaders(text)
	return strings.HasPrefix(s, "Task:") || strings.HasPrefix(strings.ToLower(s), "task id:") ||
		strings.HasPrefix(s, "No background tasks") ||
		strings.HasPrefix(s, "Background tasks") ||
		strings.HasPrefix(s, "Active background tasks") ||
		strings.HasPrefix(s, "Running background tasks")
}

func parseWorkflowResult(text string) (taskID string, pending bool) {
	s := stripTimestampHeaders(text)
	if idx := strings.IndexByte(s, '{'); idx >= 0 {
		var payload struct {
			Status     string `json:"status"`
			State      string `json:"state"`
			TaskID     string `json:"taskId"`
			TaskIDAlt  string `json:"task_id"`
			WorkflowID string `json:"workflowId"`
			WFIDAlt    string `json:"workflow_id"`
			ID         string `json:"id"`
		}
		if json.NewDecoder(strings.NewReader(s[idx:])).Decode(&payload) == nil {
			st := strings.TrimSpace(payload.Status)
			if st == "" {
				st = strings.TrimSpace(payload.State)
			}
			tid := strings.Trim(strings.TrimSpace(payload.TaskID), `"'.,;:`)
			if tid == "" {
				tid = strings.Trim(strings.TrimSpace(payload.TaskIDAlt), `"'.,;:`)
			}
			if tid == "" {
				tid = strings.Trim(strings.TrimSpace(payload.WorkflowID), `"'.,;:`)
			}
			if tid == "" {
				tid = strings.Trim(strings.TrimSpace(payload.WFIDAlt), `"'.,;:`)
			}
			if tid == "" {
				tid = strings.Trim(strings.TrimSpace(payload.ID), `"'.,;:`)
			}
			if st != "" {
				if isTerminalNoticeTaskStatus("task", st) {
					return "", false
				}
				switch strings.ToLower(st) {
				case "running", "queued", "pending", "started", "in_progress":
					return tid, true
				}
			}
		}
	}
	lower := strings.ToLower(s)
	if strings.Contains(lower, "running in the background") ||
		strings.Contains(lower, "background task") ||
		strings.Contains(lower, "status: running") ||
		strings.Contains(lower, "status: queued") ||
		strings.Contains(lower, "status: pending") ||
		strings.Contains(lower, "workflow queued") ||
		strings.Contains(lower, "workflow started") {
		if !strings.Contains(lower, "completed") &&
			!strings.Contains(lower, "finished") &&
			!strings.Contains(lower, "failed") &&
			!strings.Contains(lower, "cancelled") &&
			!strings.Contains(lower, "canceled") {
			return "", true
		}
	}
	return "", false
}

func extractCreatedSubagentID(text string) string {
	const prefix = "Created the following subagent:"
	s := stripTimestampHeaders(text)
	idx := strings.Index(s, prefix)
	if idx < 0 {
		return ""
	}
	raw := strings.TrimSpace(s[idx+len(prefix):])
	var payload struct {
		ConversationID string `json:"conversationId"`
	}
	if err := json.NewDecoder(strings.NewReader(raw)).Decode(&payload); err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(payload.ConversationID))
}

func isManageTaskListEmpty(text string) bool {
	trimmed := stripTimestampHeaders(text)
	return strings.HasPrefix(trimmed, "No background tasks are currently running.")
}

func isManageSubagentsListEmpty(text string) bool {
	trimmed := stripTimestampHeaders(text)
	return trimmed == "[]" || strings.HasPrefix(trimmed, "No active subagents") || strings.HasPrefix(trimmed, "No subagents")
}

func extractTagToken(s string) string {
	s = strings.TrimLeft(s, " \t")
	end := strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(`）)，,。"'<>[]{}();；、`, r)
	})
	if end >= 0 {
		s = s[:end]
	}
	return strings.TrimSpace(s)
}

func sweepRunTag(text string, r *AgentRun) (tagged, matches bool) {
	if before, tail, ok := strings.Cut(text, "request 填 "); ok {
		if r.MainSession && strings.TrimSpace(before) != "" &&
			!strings.HasSuffix(before, "whatsapp_agent_reply 回复（") && !strings.HasSuffix(before, "whatsapp_agent_reply（") {
			return true, false
		}
		return true, r.MessageID != "" && extractTagToken(tail) == r.MessageID
	}
	if before, tail, ok := strings.Cut(text, "请求消息 id "); ok {
		if r.MainSession && strings.TrimSpace(before) != "" && !strings.HasSuffix(before, "；") {
			return true, false
		}
		return true, r.MessageID != "" && extractTagToken(tail) == r.MessageID
	}
	return false, false
}

func itemBelongsToOtherRun(it hubTurnItem, r *AgentRun) bool {
	if r == nil {
		return false
	}
	if r.ClientMsgID != "" && it.ClientMsgID != "" && it.ClientMsgID != r.ClientMsgID {
		return true
	}
	tagged, matches := sweepRunTag(it.Text, r)
	return tagged && !matches
}

func sweepUserMatchesRun(it hubTurnItem, r *AgentRun, allowWeakSuffix bool) bool {
	if r == nil || !isSweepUserPrompt(it) {
		return false
	}
	if r.ClientMsgID != "" && it.ClientMsgID != "" {
		return it.ClientMsgID == r.ClientMsgID
	}
	if it.Kind != "text" || strings.TrimSpace(it.Text) == "" {
		return false
	}
	if tagged, matches := sweepRunTag(it.Text, r); tagged {
		return matches
	}
	if !allowWeakSuffix || r.MainSession || it.ClientMsgID != "" {
		return false
	}
	if task := strings.TrimSpace(r.Task); task != "" && strings.HasSuffix(strings.TrimSpace(it.Text), task) {
		return true
	}
	return false
}

func hasPendingBackgroundInTurn(items []hubTurnItem, turnStart, endIdx int) bool {
	pending, _ := turnBackground(items, turnStart, endIdx)
	return pending
}

func turnBackground(items []hubTurnItem, turnStart, endIdx int) (pending, launched bool) {
	pendingTasks := map[string]taskOrigin{}
	pendingSubagents := map[string]taskOrigin{}
	pendingAnonSubagents := 0
	inFlightWorkflows := map[string]bool{}
	inFlightSubagents := map[string]bool{}
	inFlightBgAgents := map[string]bool{}
	toolUseNames := map[string]string{}
	type manageSubagentCall struct {
		action string
		ids    []string
	}
	manageSubagentCalls := map[string]manageSubagentCall{}
	pendingAnonLaunch := false
	namedWakePending := false

	clearAll := func() {
		clear(pendingTasks)
		clear(pendingSubagents)
		pendingAnonSubagents = 0
		clear(inFlightWorkflows)
		clear(inFlightSubagents)
		clear(inFlightBgAgents)
		clear(toolUseNames)
		clear(manageSubagentCalls)
		pendingAnonLaunch = false
		namedWakePending = false
	}

	resolveSubagent := func(id string) bool {
		id = strings.ToLower(strings.TrimSpace(id))
		if id != "" {
			if pendingSubagents[id] != 0 {
				delete(pendingSubagents, id)
				return true
			}
			return false
		}
		if pendingAnonSubagents > 0 {
			pendingAnonSubagents--
			return true
		}
		return false
	}

	noteCompletion := func(matched bool) {
		if matched || len(pendingTasks) > 0 || len(pendingSubagents) > 0 ||
			len(inFlightWorkflows) > 0 || len(inFlightSubagents) > 0 || len(inFlightBgAgents) > 0 {
			namedWakePending = true
		}
	}

	for i := turnStart; i < endIdx; i++ {
		it := items[i]
		if it.Role == "system" && it.Kind == "notice" {
			identified := it.Task != nil && strings.TrimSpace(it.Task.TaskID) != ""
			if !identified && (bgServerRestartRe.MatchString(it.Text) || (it.Task != nil && bgServerRestartRe.MatchString(it.Task.Detail))) {
				clearAll()
				continue
			}
			noticeTaskRunning := false
			switch {
			case it.Task != nil && isTerminalNoticeTaskStatus(it.Task.Kind, it.Task.Status):
				if isNoticeAgentKind(it.Task.Kind) {
					if identified {
						noteCompletion(resolveSubagent(it.Task.TaskID))
					} else {
						resolveSubagent("")
					}
				} else {
					noteCompletion(deletePendingTask(pendingTasks, it.Task.TaskID, it.Task.Title))
				}
			case it.Task != nil && isActiveNoticeTaskStatus(it.Task.Status):
				noticeTaskRunning = true
				if isNoticeAgentKind(it.Task.Kind) {
					if tid := strings.ToLower(strings.TrimSpace(it.Task.TaskID)); tid != "" {
						pendingSubagents[tid] = max(pendingSubagents[tid], taskObserved)
					}
				} else if isNoticeTaskKind(it.Task.Kind) {
					addPendingTask(pendingTasks, it.Task.TaskID, taskObserved)
				}
			default:
				texts := []string{it.Text}
				if it.Task != nil && it.Task.Detail != "" {
					texts = append(texts, it.Task.Detail)
				}
				for _, text := range texts {
					if m := bgSubagentIdleRe.FindStringSubmatch(text); len(m) == 2 {
						noteCompletion(resolveSubagent(m[1]))
						break
					}
					if ids := completedTaskIDs(text); len(ids) > 0 {
						for _, id := range ids {
							noteCompletion(deletePendingTask(pendingTasks, id, ""))
						}
						break
					}
				}
			}
			if isSweepWakeNotice(it) {
				if noticeTaskRunning {
					continue
				}
				if namedWakePending {
					clear(manageSubagentCalls)
					namedWakePending = false
				} else {
					clearAll()
				}
			}
			continue
		}
		if isSweepWakeNotice(it) {
			if namedWakePending {
				clear(manageSubagentCalls)
				namedWakePending = false
			} else {
				clearAll()
			}
			continue
		}
		if it.Kind == "tool_use" {
			if it.ToolUseID != "" && it.ToolName != "" {
				toolUseNames[it.ToolUseID] = it.ToolName
			}
			switch it.ToolName {
			case "invoke_subagent":
				if it.ToolUseID != "" {
					inFlightSubagents[it.ToolUseID] = true
				} else {
					pendingAnonSubagents++
				}
			case "run_workflow":
				if it.ToolUseID != "" {
					inFlightWorkflows[it.ToolUseID] = true
				} else {
					pendingAnonLaunch = true
				}
			case "Agent":
				var in struct {
					RunInBackground bool `json:"run_in_background"`
				}
				if json.Unmarshal(it.ToolInput, &in) == nil && in.RunInBackground {
					if it.ToolUseID != "" {
						inFlightBgAgents[it.ToolUseID] = true
					} else {
						pendingAnonLaunch = true
					}
				}
			case "manage_subagents":
				var in struct {
					Action          string   `json:"Action"`
					ConversationIds []string `json:"ConversationIds"`
				}
				if json.Unmarshal(it.ToolInput, &in) == nil {
					act := strings.ToLower(strings.TrimSpace(in.Action))
					if it.ToolUseID != "" {
						manageSubagentCalls[it.ToolUseID] = manageSubagentCall{action: act, ids: in.ConversationIds}
					}
				}
			}
			continue
		}
		if it.Kind == "tool_result" {
			toolName := ""
			if it.ToolUseID != "" {
				toolName = toolUseNames[it.ToolUseID]
			}
			origin := taskLaunched
			if it.Withdrawn || it.Quiet || it.FullSize > 0 || (it.Stored != nil && !it.Stored.Complete) {
				origin = taskObserved
			}
			startedID := ""
			if !it.IsError && !isReadOnlySearchTool(toolName) {
				startedID = extractStartedBackgroundTaskID(it.Text)
			}
			if it.ToolUseID != "" && inFlightWorkflows[it.ToolUseID] {
				delete(inFlightWorkflows, it.ToolUseID)
				if startedID != "" {
					addPendingTask(pendingTasks, startedID, origin)
					continue
				}
				if !it.IsError {
					if wfID, wfPending := parseWorkflowResult(it.Text); wfPending {
						if wfID != "" {
							addPendingTask(pendingTasks, wfID, origin)
						} else {
							pendingAnonLaunch = true
						}
					}
				}
				continue
			}
			if it.ToolUseID != "" && inFlightSubagents[it.ToolUseID] {
				delete(inFlightSubagents, it.ToolUseID)
				if !it.IsError {
					if subID := extractCreatedSubagentID(it.Text); subID != "" {
						pendingSubagents[subID] = max(pendingSubagents[subID], origin)
					} else {
						pendingAnonSubagents++
					}
				}
				continue
			}
			if it.ToolUseID != "" && inFlightBgAgents[it.ToolUseID] {
				delete(inFlightBgAgents, it.ToolUseID)
				if startedID != "" {
					addPendingTask(pendingTasks, startedID, origin)
					continue
				}
				if !it.IsError {
					pendingAnonLaunch = true
				}
				continue
			}
			if it.ToolUseID != "" {
				if call, ok := manageSubagentCalls[it.ToolUseID]; ok {
					delete(manageSubagentCalls, it.ToolUseID)
					if !it.IsError {
						switch call.action {
						case "kill_all":
							clear(pendingSubagents)
							pendingAnonSubagents = 0
						case "kill":
							for _, cid := range call.ids {
								if resolveSubagent(cid) {
									namedWakePending = true
								}
							}
						case "list":
							if isManageSubagentsListEmpty(it.Text) {
								clear(pendingSubagents)
								pendingAnonSubagents = 0
							}
						}
					}
					continue
				}
			}
			if startedID != "" {
				addPendingTask(pendingTasks, startedID, origin)
				continue
			}
			if it.IsError || isReadOnlySearchTool(toolName) {
				continue
			}
			if (toolName == "" || toolName == "manage_task") && isManageTaskListEmpty(it.Text) {
				clear(pendingTasks)
				continue
			}
			if toolName == "" || toolName == "manage_task" {
				text := stripTimestampHeaders(it.Text)
				if ids := completedTaskIDs(text); len(ids) > 0 {
					for _, id := range ids {
						noteCompletion(deletePendingTask(pendingTasks, id, ""))
					}
					continue
				}
				if toolName == "" && !looksLikeManageTaskOutput(text) {
					continue
				}
				if output := bgTaskOutputRe.FindStringIndex(text); output != nil {
					text = text[:output[0]]
				}
				for _, m := range bgTaskStatusBlockRe.FindAllStringSubmatch(text, -1) {
					switch {
					case isActiveNoticeTaskStatus(m[2]):
						addPendingTask(pendingTasks, m[1], taskObserved)
					case isTerminalNoticeTaskStatus("task", m[2]):
						noteCompletion(deletePendingTask(pendingTasks, m[1], ""))
					}
				}
			}
		}
	}
	pending = len(pendingTasks) > 0 ||
		len(pendingSubagents) > 0 ||
		pendingAnonSubagents > 0 ||
		len(inFlightWorkflows) > 0 ||
		len(inFlightSubagents) > 0 ||
		len(inFlightBgAgents) > 0 ||
		pendingAnonLaunch
	return pending, hasLaunchedTask(pendingTasks) || hasLaunchedTask(pendingSubagents)
}

func sweepMaxWorkSeq(items []hubTurnItem) int {
	maxSeq := 0
	for _, it := range items {
		if it.Role == "system" && it.Kind == "notice" {
			if !isSweepWakeNotice(it) || (it.Task != nil && isActiveNoticeTaskStatus(it.Task.Status)) {
				continue
			}
		}
		if it.Seq > maxSeq {
			maxSeq = it.Seq
		}
	}
	return maxSeq
}

func extractSweepTurn(items []hubTurnItem, r *AgentRun, allowUnanchored, soleRunInSession bool) sweepTurnResult {
	res := sweepTurnResult{maxSeq: sweepMaxWorkSeq(items)}
	needsAnchor := r != nil && (r.MainSession || r.ClientMsgID != "" || !allowUnanchored)
	if needsAnchor {
		matchIdx := -1
		if r.ClientMsgID != "" {
			for i := len(items) - 1; i >= 0; i-- {
				if isSweepUserPrompt(items[i]) && items[i].ClientMsgID == r.ClientMsgID {
					matchIdx = i
					break
				}
			}
		}
		if matchIdx < 0 {
			for i, it := range items {
				if sweepUserMatchesRun(it, r, false) {
					if matchIdx >= 0 {
						return res
					}
					matchIdx = i
				}
			}
		}
		if matchIdx < 0 && !r.MainSession && soleRunInSession {
			weakMatches := 0
			weakIdx := -1
			for i, it := range items {
				if sweepUserMatchesRun(it, r, true) {
					weakMatches++
					weakIdx = i
				}
			}
			if weakMatches == 1 {
				matchIdx = weakIdx
			}
		}
		if matchIdx < 0 && !r.MainSession && soleRunInSession && strings.TrimSpace(r.Task) == "" {
			userTurns := 0
			singleIdx := -1
			for i, it := range items {
				if !isSweepUserPrompt(it) {
					continue
				}
				if i > 0 && isSweepUserPrompt(items[i-1]) &&
					((it.Seq > 0 && items[i-1].Seq == it.Seq) ||
						(it.Kind == "image" &&
							((items[i-1].ClientMsgID != "" && it.ClientMsgID == items[i-1].ClientMsgID) ||
								(it.ClientMsgID == "" && (it.Seq == 0 || items[i-1].Seq == 0 || it.Seq == items[i-1].Seq+1))))) {
					continue
				}
				userTurns++
				singleIdx = i
			}
			if userTurns == 1 && !itemBelongsToOtherRun(items[singleIdx], r) {
				matchIdx = singleIdx
			}
		}
		if matchIdx >= 0 {
			res.anchored = true
			turnStart := matchIdx + 1
			for turnStart < len(items) && isSweepUserPrompt(items[turnStart]) &&
				((items[matchIdx].Seq > 0 && items[turnStart].Seq == items[matchIdx].Seq) ||
					(items[turnStart].Kind == "image" &&
						((items[matchIdx].ClientMsgID != "" && items[turnStart].ClientMsgID == items[matchIdx].ClientMsgID) ||
							(items[turnStart].ClientMsgID == "" && (items[turnStart].Seq == 0 || items[turnStart-1].Seq == 0 || items[turnStart].Seq == items[turnStart-1].Seq+1))))) {
				turnStart++
			}
			endIdx := len(items)
			for j := turnStart; j < len(items); j++ {
				if isSweepUserPrompt(items[j]) {
					endIdx = j
					res.hasNextUserTurn = true
					break
				}
			}
			res.pendingBackground, res.namedLaunch = turnBackground(items, turnStart, endIdx)
			res.turnStart, res.turnEnd, res.turnHasInput = turnStart, endIdx, true
			res.selectAnswer(items[turnStart:endIdx])
			return res
		}
		if r.MainSession {
			return res
		}
		for _, it := range items {
			if isSweepUserPrompt(it) {
				return res
			}
		}
		if !allowUnanchored {
			return res
		}
	}
	if !allowUnanchored {
		return res
	}
	turnStart := 0
	turnHasInput := false
	for i := len(items) - 1; i >= 0; i-- {
		if isSweepUserPrompt(items[i]) {
			turnStart = i + 1
			turnHasInput = true
			break
		}
	}
	res.pendingBackground = hasPendingBackgroundInTurn(items, turnStart, len(items))
	res.turnStart, res.turnEnd, res.turnHasInput = turnStart, len(items), turnHasInput
	res.selectAnswer(items[turnStart:])
	return res
}

// recordWaitBaselineLocked stores a settled turn's session rev/timestamp on a waiting run.
// Caller must hold a.mu.
func recordWaitBaselineLocked(r *AgentRun, s hubSession) bool {
	changed := false
	if r.WaitBaselinePending {
		r.WaitBaselinePending = false
		changed = true
	}
	if r.WaitObservedBusy {
		r.WaitObservedBusy = false
		changed = true
	}
	if s.Rev > 0 && r.WaitRev != s.Rev {
		r.WaitRev = s.Rev
		changed = true
	}
	if !s.UpdatedAt.IsZero() && (r.WaitUpdatedAt == nil || !r.WaitUpdatedAt.Equal(s.UpdatedAt)) {
		t := s.UpdatedAt.UTC()
		r.WaitUpdatedAt = &t
		changed = true
	}
	return changed
}

// waitTurnAdvancedLocked reports whether the session has completed a new turn after r's waiting baseline.
// Caller must hold a.mu.
func waitTurnAdvancedLocked(r *AgentRun, s hubSession) bool {
	if r.WaitObservedBusy {
		return true
	}
	if s.Rev > 0 || r.WaitRev > 0 {
		return s.Rev > 0 && s.Rev != r.WaitRev
	}
	if !s.UpdatedAt.IsZero() || r.WaitUpdatedAt != nil {
		return !s.UpdatedAt.IsZero() && (r.WaitUpdatedAt == nil || !s.UpdatedAt.Equal(*r.WaitUpdatedAt))
	}
	if s.WokeByTask {
		return true
	}
	return r.WaitOpenTodos && r.Replies == 0
}

// turnHadInterimReply reports whether the fetched turn itself invoked whatsapp_agent_reply(final=false) for r.
func (a *agentRunner) turnHadInterimReply(items []hubTurnItem, r *AgentRun) bool {
	for _, it := range items {
		if it.Kind != "tool_use" {
			continue
		}
		if it.ToolName != "whatsapp_agent_reply" && !strings.HasSuffix(it.ToolName, "__whatsapp_agent_reply") {
			continue
		}
		var in struct {
			Request string `json:"request"`
			Final   *bool  `json:"final"`
		}
		if json.Unmarshal(it.ToolInput, &in) != nil || in.Final == nil || *in.Final {
			continue
		}
		if strings.TrimSpace(in.Request) == r.MessageID {
			return true
		}
	}
	return false
}

func (a *agentRunner) fetchSession(ctx context.Context, r *AgentRun) (hubSession, bool) {
	return a.fetchSessionScoped(ctx, r, true)
}

func (a *agentRunner) fetchSessionDetail(ctx context.Context, r *AgentRun) (hubSession, bool) {
	return a.fetchSessionScoped(ctx, r, false)
}

func (a *agentRunner) fetchSessionScoped(ctx context.Context, r *AgentRun, summary bool) (hubSession, bool) {
	if a.hub == nil || r == nil || strings.TrimSpace(r.MachineID) == "" || strings.TrimSpace(r.SessionID) == "" {
		return hubSession{}, false
	}
	var list struct {
		Sessions []hubSession `json:"sessions"`
	}
	q := url.Values{"machine_id": {r.MachineID}, "session_id": {r.SessionID}}
	if summary {
		q.Set("summary", "1")
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err := a.hub.call(cctx, http.MethodGet, "/api/v1/sessions", q, &list)
	cancel()
	if err == nil {
		for _, s := range list.Sessions {
			if s.MachineID == r.MachineID && s.SessionID == r.SessionID {
				return s, true
			}
		}
		return hubSession{}, false
	}
	var he *hubError
	if !errors.As(err, &he) || he.status < 400 || he.status >= 500 ||
		he.status == http.StatusUnauthorized || he.status == http.StatusForbidden || he.status == http.StatusTooManyRequests {
		return hubSession{}, false
	}
	list.Sessions = nil
	cctx, cancel = context.WithTimeout(ctx, 10*time.Second)
	err = a.hub.call(cctx, http.MethodGet, "/api/v1/sessions", nil, &list)
	cancel()
	if err != nil {
		return hubSession{}, false
	}
	for _, s := range list.Sessions {
		if s.MachineID == r.MachineID && s.SessionID == r.SessionID {
			return s, true
		}
	}
	return hubSession{}, false
}

func minPositiveSeq(items []hubTurnItem) int {
	minSeq := 0
	for _, it := range items {
		if it.Seq > 0 && (minSeq == 0 || it.Seq < minSeq) {
			minSeq = it.Seq
		}
	}
	return minSeq
}

func (a *agentRunner) fetchSweepPage(ctx context.Context, r *AgentRun, turns, beforeSeq int) ([]hubTurnItem, bool, error) {
	if a.hub == nil {
		return nil, false, errors.New("hub unavailable")
	}
	basePath := fmt.Sprintf("/api/v1/sessions/%s/%s/items", url.PathEscape(r.MachineID), url.PathEscape(r.SessionID))
	var res struct {
		Items   []hubTurnItem `json:"items"`
		HasMore bool          `json:"has_more"`
	}
	q := url.Values{"turns": {fmt.Sprintf("%d", turns)}}
	if beforeSeq > 0 {
		q.Set("before_seq", fmt.Sprintf("%d", beforeSeq))
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	err := a.hub.call(cctx, http.MethodGet, basePath, q, &res)
	cancel()
	return res.Items, res.HasMore, err
}

func (a *agentRunner) fetchSweepItems(ctx context.Context, r *AgentRun, turns int, allowUnanchored, soleRunInSession bool) ([]hubTurnItem, sweepTurnResult, error) {
	items, hasMore, err := a.fetchSweepPage(ctx, r, turns, 0)
	if err != nil {
		return nil, sweepTurnResult{}, err
	}
	tr := extractSweepTurn(items, r, allowUnanchored, soleRunInSession)
	minSeq := minPositiveSeq(items)
	needsAnchor := r != nil && (r.MainSession || r.ClientMsgID != "" || !allowUnanchored)
	if !needsAnchor || tr.anchored || !hasMore {
		tr.historyTruncated = hasMore || minSeq > 1
		return items, tr, nil
	}

	for page := 0; page < agentItemsBackfillPages && hasMore && minSeq > 1; page++ {
		older, more, err := a.fetchSweepPage(ctx, r, turns, minSeq)
		if err != nil || len(older) == 0 {
			break
		}
		olderMin := minPositiveSeq(older)
		if olderMin == 0 || olderMin >= minSeq {
			break
		}
		items = append(older, items...)
		hasMore = more
		minSeq = olderMin
		tr = extractSweepTurn(items, r, allowUnanchored, soleRunInSession)
		if tr.anchored {
			break
		}
	}
	tr.historyTruncated = hasMore || minSeq > 1
	return items, tr, nil
}

// captureWaitBaseline snapshots the session's turn/rev baseline right after a final=false progress reply.
func (a *agentRunner) captureWaitBaseline(ctx context.Context, run *AgentRun) {
	sess, ok := a.fetchSession(ctx, run)
	a.mu.Lock()
	if run.State != "waiting" {
		a.mu.Unlock()
		return
	}
	changed := false
	if ok && !sess.busy() && !sess.statusUnknown() {
		changed = recordWaitBaselineLocked(run, sess)
	} else {
		if !run.WaitBaselinePending {
			run.WaitBaselinePending = true
			changed = true
		}
		if run.WaitObservedBusy {
			run.WaitObservedBusy = false
			changed = true
		}
		if ok && sess.Rev > 0 && run.WaitRev != sess.Rev {
			run.WaitRev = sess.Rev
			changed = true
		}
		if ok && !sess.UpdatedAt.IsZero() && (run.WaitUpdatedAt == nil || !run.WaitUpdatedAt.Equal(sess.UpdatedAt)) {
			t := sess.UpdatedAt.UTC()
			run.WaitUpdatedAt = &t
			changed = true
		}
	}
	a.mu.Unlock()
	if changed {
		a.save()
	}
}

// hubTaskRow is one flat row of GET /api/v1/tasks. The list projection leaves supervision
// review state out; that is read on demand for a task this sweep can relate to.
type hubTaskRow struct {
	ID          string     `json:"id"`
	Origin      string     `json:"origin"`
	Supervisor  string     `json:"supervisor"`
	DoneAt      *time.Time `json:"done_at"`
	CancelledAt *time.Time `json:"cancelled_at"`
}

type hubTaskPage struct {
	Tasks      []hubTaskRow `json:"tasks"`
	NextCursor string       `json:"next_cursor"`
}

type hubTaskDetail struct {
	Task struct {
		Supervision *struct {
			State string `json:"state"`
		} `json:"supervision"`
	} `json:"task"`
}

// taskListLimit is the hub's maximum page size.
const taskListLimit = "200"

// openTodoSessions returns the session IDs that currently own an open task relevant to the
// sessions this sweep runs for, and whether every relevant task detail was read. The Core Tasks
// domain is read with include=owner_rows so standalone concerns and ask rows stay visible exactly
// as the mixed /todos ledger showed them; a peer that does not honor the marker, or whose task
// route never reached a handler, gets one strict legacy /todos read. A detail failure leaves
// complete=false: the caller falls back to session state and must not cache that session as
// having no open task. A task that disappears between the list and its detail (404) is ended.
func (a *agentRunner) openTodoSessions(ctx context.Context, involved map[string]bool) (open map[string]bool, complete bool) {
	if a.hub == nil || len(involved) == 0 {
		return map[string]bool{}, true
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	q := url.Values{
		"filter":  {"active"},
		"limit":   {taskListLimit},
		"include": {ext.TaskIncludeOwnerRows},
	}
	var page hubTaskPage
	_, header, err := a.hub.callWithHeaders(cctx, http.MethodGet, "/api/v1/tasks", nil, q, &page)
	if err != nil {
		var he *hubError
		if errors.As(err, &he) && ext.ExtensionRouteAbsent(he.status, he.code, he.text, he.body) {
			return a.legacyOpenTodoSessions(ctx), true
		}
		if !errors.As(err, &he) || (he.status != http.StatusNotFound && he.status != http.StatusForbidden) {
			a.logf("whatsapp agent: read open tasks (falling back to session state): %s", safeHubMessage(err))
		}
		return nil, false
	}
	if header.Get(ext.TaskOwnerRowsHeader) != "1" {
		// The peer ignored include=owner_rows and answered the default-pure set: the mixed ledger
		// is the only complete answer, so read it once.
		return a.legacyOpenTodoSessions(ctx), true
	}

	tasks := make([]hubTaskRow, 0, len(page.Tasks))
	for {
		tasks = append(tasks, page.Tasks...)
		if page.NextCursor == "" {
			break
		}
		q.Set("cursor", page.NextCursor)
		var next hubTaskPage
		_, nextHeader, err := a.hub.callWithHeaders(cctx, http.MethodGet, "/api/v1/tasks", nil, q, &next)
		if err != nil {
			// The route answered the first page; a later page failure is a transport/business
			// error, never a reason to replay the legacy ledger.
			var he *hubError
			if !errors.As(err, &he) || (he.status != http.StatusNotFound && he.status != http.StatusForbidden) {
				a.logf("whatsapp agent: page open tasks (falling back to session state): %s", safeHubMessage(err))
			}
			return nil, false
		}
		if nextHeader.Get(ext.TaskOwnerRowsHeader) != "1" {
			return a.legacyOpenTodoSessions(ctx), true
		}
		page = next
	}

	open = map[string]bool{}
	complete = true
	for _, t := range tasks {
		if t.DoneAt != nil || t.CancelledAt != nil {
			continue
		}
		origin := strings.TrimSpace(t.Origin)
		supervisor := strings.TrimSpace(t.Supervisor)
		originIn := origin != "" && involved[origin]
		supervisorIn := supervisor != "" && involved[supervisor]
		if !originIn && !supervisorIn {
			continue
		}
		// A supervised task whose review has ended holds neither session, as on the legacy ledger.
		// The list projection omits that state.
		if supervisor != "" {
			state := ""
			var detail hubTaskDetail
			if _, err := a.hub.callWithStatus(cctx, http.MethodGet, "/api/v1/tasks/"+url.PathEscape(t.ID), nil, &detail); err != nil {
				var he *hubError
				if errors.As(err, &he) && he.status == http.StatusNotFound {
					continue // gone between list and detail: ended, so neither session waits on it
				}
				complete = false
				supervisorIn = false // state unverified: fall back to session state
				a.logf("whatsapp agent: read task supervision (falling back to session state): %s", safeHubMessage(err))
			} else if detail.Task.Supervision != nil {
				state = strings.TrimSpace(detail.Task.Supervision.State)
			}
			switch state {
			case "accepted", "cancelled", "timed_out":
				continue
			}
		}
		if originIn {
			open[origin] = true
		}
		if supervisorIn {
			open[supervisor] = true
		}
	}
	return open, complete
}

// legacyOpenTodoSessions reads the mixed /api/v1/todos ledger once for a peer without the strict
// task contract. It keeps the original behavior, including its supervision-state filter.
func (a *agentRunner) legacyOpenTodoSessions(ctx context.Context) map[string]bool {
	var list struct {
		Todos []hubTodo `json:"todos"`
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	err := a.hub.call(cctx, http.MethodGet, "/api/v1/todos", url.Values{"closed_limit": {"1"}}, &list)
	if err != nil {
		var he *hubError
		if !errors.As(err, &he) || (he.status != http.StatusNotFound && he.status != http.StatusForbidden) {
			a.logf("whatsapp agent: read open todos (falling back to session state): %s", safeHubMessage(err))
		}
		return nil
	}
	open := map[string]bool{}
	for _, t := range list.Todos {
		if t.DoneAt != nil || t.CancelledAt != nil {
			continue
		}
		if t.Supervision != nil {
			switch t.Supervision.State {
			case "accepted", "cancelled", "timed_out":
				continue
			}
			if t.Supervision.Supervisor != "" {
				open[t.Supervision.Supervisor] = true
			}
		}
		if t.Origin != "" {
			open[t.Origin] = true
		}
	}
	return open
}

func runJoinedAt(r *AgentRun) time.Time {
	if r.JoinedAt != nil {
		return *r.JoinedAt
	}
	return r.StartedAt
}

func (a *agentRunner) sameChatRun(x, y *AgentRun) bool {
	if x == nil || y == nil || x.ChatJID == "" || y.ChatJID == "" {
		return false
	}
	return a.sameChatID(x.ChatJID, y.ChatJID)
}

func (a *agentRunner) supersededByNewerRun(r *AgentRun) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.supersededByNewerRunLocked(r)
}

func (a *agentRunner) supersededByNewerRunLocked(r *AgentRun) bool {
	if r == nil || r.SessionID == "" {
		return false
	}
	idx := -1
	for i, other := range a.runs {
		if other == r {
			idx = i
			break
		}
	}
	rAt := runJoinedAt(r)
	for i, other := range a.runs {
		if other == nil || other == r || other.MachineID != r.MachineID || other.SessionID != r.SessionID {
			continue
		}
		if r.MainSession && !a.sameChatRun(r, other) {
			continue
		}
		oAt := runJoinedAt(other)
		if oAt.After(rAt) || (oAt.Equal(rAt) && idx >= 0 && i > idx) {
			return true
		}
	}
	return false
}

// supersededSameChat reports whether r has a newer follow-up in the same WhatsApp chat on the same
// (MachineID, SessionID), whether that follow-up chain has settled, whether a newer same-chat run
// replied cleanly, and the successor's ID.
func (a *agentRunner) supersededSameChat(r *AgentRun) (hasNewer, settled, newerReplied bool, mergedInto string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.supersededSameChatLocked(r)
}

func (a *agentRunner) supersededSameChatLocked(r *AgentRun) (hasNewer, settled, newerReplied bool, mergedInto string) {
	if r == nil || r.SessionID == "" {
		return false, false, false, ""
	}
	idx := -1
	for i, other := range a.runs {
		if other == r {
			idx = i
			break
		}
	}
	rAt := runJoinedAt(r)
	allTerminal := true
	repliedTarget := ""
	latestTarget := ""
	for i, other := range a.runs {
		if other == nil || other == r || other.MachineID != r.MachineID || other.SessionID != r.SessionID {
			continue
		}
		if !a.sameChatRun(r, other) {
			continue
		}
		oAt := runJoinedAt(other)
		if !(oAt.After(rAt) || (oAt.Equal(rAt) && idx >= 0 && i > idx)) {
			continue
		}
		hasNewer = true
		latestTarget = other.MessageID
		if other.State == "replied" && (other.Replies > 0 || other.MergedInto != "") {
			newerReplied = true
			if other.Replies > 0 {
				repliedTarget = other.MessageID
			} else if repliedTarget == "" {
				repliedTarget = other.MergedInto
			}
		}
		if other.isOpen() {
			allTerminal = false
		}
	}
	if !hasNewer {
		return false, false, false, ""
	}
	if repliedTarget != "" {
		mergedInto = repliedTarget
	} else {
		mergedInto = latestTarget
	}
	return true, newerReplied || allTerminal, newerReplied, mergedInto
}

// settleMergedRun finalizes an older run whose prompt was merged into a newer same-chat follow-up
// without emitting a separate chat reply or failure notice.
func (a *agentRunner) settleMergedRun(ctx context.Context, r *AgentRun, expectedState string, expectedReplies int, answered bool, mergedInto string, now time.Time) {
	a.mu.Lock()
	still := a.runActiveLocked(r) && r.State == expectedState && r.Replies == expectedReplies
	if still {
		end := now.UTC()
		if answered {
			r.State = "replied"
		} else {
			r.State = "failed"
			r.Error = "已合并至同聊天后续请求"
		}
		r.MergedInto = mergedInto
		r.EndedAt = &end
		r.DeliveryPending = false
		r.EmptySince = nil
		r.BackgroundWaitSince = nil
		r.WaitBaselinePending = false
		r.WaitRev = 0
		r.WaitUpdatedAt = nil
		r.WaitObservedBusy = false
		r.WaitOpenTodos = false
	}
	a.mu.Unlock()
	if !still {
		return
	}
	a.save()
	a.retireLiveProgress(ctx, r)
}

func (a *agentRunner) postSweepAnswer(ctx context.Context, run *AgentRun, text string, byModel bool, observed sweepReplySnapshot) error {
	if !byModel {
		return a.postReplyOpts(ctx, run, text, true, false, "failed", text, &observed)
	}
	return a.postReplyOpts(ctx, run, text, true, true, "replied", "", &observed)
}

// sweep checks all open /agent runs, refreshes live progress, delivers fallback answers when a
// session finishes without calling whatsapp_agent_reply, settles merged runs, and retries failed deliveries.
func (a *agentRunner) sweep(ctx context.Context, now time.Time) {
	a.sweepMu.Lock()
	defer a.sweepMu.Unlock()
	a.stoppedInApp(ctx)

	a.mu.Lock()
	var running []*AgentRun
	var liveCleanup []*AgentRun
	for _, r := range a.runs {
		if r == nil {
			continue
		}
		if !r.isOpen() && r.LiveMessageID != "" {
			liveCleanup = append(liveCleanup, r)
		}
		if r.isOpen() && (r.SessionID != "" || r.PendingFallbackBody != "") && (r.PostRetryAt == nil || !now.Before(*r.PostRetryAt)) {
			running = append(running, r)
		}
	}
	a.mu.Unlock()
	for _, r := range liveCleanup {
		a.retireLiveProgress(ctx, r)
	}
	if len(running) == 0 {
		return
	}

	allowed := running[:0]
	for _, r := range running {
		a.mu.Lock()
		if !a.runActiveLocked(r) {
			a.mu.Unlock()
			continue
		}
		age := now.Sub(r.StartedAt)
		hasFallback := r.PendingFallbackBody != ""
		if age > agentKeep {
			ended := now.UTC()
			r.State = "failed"
			r.EndedAt = &ended
			r.StopPending = false
			r.PendingFallbackBody, r.PendingFallbackError = "", ""
		}
		a.mu.Unlock()
		if age > agentKeep {
			a.save()
			a.retireLiveProgress(ctx, r)
			continue
		}
		if hasFallback {
			a.postPendingFallback(ctx, r, now)
			continue
		}
		allowed = append(allowed, r)
	}
	running = allowed
	if len(running) == 0 {
		return
	}

	type sessionKey struct{ machine, session string }
	sessions := map[sessionKey]hubSession{}
	seen := map[sessionKey]bool{}
	needLegacy := false
	for _, r := range running {
		if strings.TrimSpace(r.MachineID) == "" || strings.TrimSpace(r.SessionID) == "" {
			needLegacy = true
			continue
		}
		k := sessionKey{r.MachineID, r.SessionID}
		if seen[k] {
			continue
		}
		seen[k] = true
		var list struct {
			Sessions []hubSession `json:"sessions"`
		}
		q := url.Values{"machine_id": {r.MachineID}, "session_id": {r.SessionID}, "summary": {"1"}}
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := a.hub.call(cctx, http.MethodGet, "/api/v1/sessions", q, &list)
		cancel()
		if err != nil {
			var he *hubError
			if errors.As(err, &he) && he.status >= 400 && he.status < 500 &&
				he.status != http.StatusUnauthorized && he.status != http.StatusForbidden && he.status != http.StatusTooManyRequests {
				needLegacy = true
			}
			continue
		}
		for _, s := range list.Sessions {
			if s.MachineID == r.MachineID && s.SessionID == r.SessionID {
				sessions[k] = s
				break
			}
		}
	}
	if needLegacy && a.hub != nil {
		var list struct {
			Sessions []hubSession `json:"sessions"`
		}
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := a.hub.call(cctx, http.MethodGet, "/api/v1/sessions", nil, &list)
		cancel()
		if err == nil {
			for _, s := range list.Sessions {
				k := sessionKey{s.MachineID, s.SessionID}
				if _, exists := sessions[k]; !exists {
					sessions[k] = s
				}
			}
		}
	}

	// Only non-main runs consult the open-task gate; their session IDs bound the
	// per-task detail reads so the sweep does not hydrate every task.
	involvedSessions := map[string]bool{}
	for _, r := range running {
		if r.SessionID != "" && !r.MainSession {
			involvedSessions[r.SessionID] = true
		}
	}

	todosFetched := false
	hasOpenTodos := func(r *AgentRun, sess hubSession) bool {
		if r.SessionID == "" {
			return false
		}
		a.mu.Lock()
		gen := a.accountGen
		refresh := false
		if !todosFetched {
			age := now.Sub(a.todoReadAt)
			refresh = a.todoReadAt.IsZero() || age < 0 || age >= agentTodoReadTTL
			if !refresh {
				knownBaseline := r.WaitRev > 0 || r.WaitUpdatedAt != nil
				unchangedTime := sess.UpdatedAt.IsZero() || (r.WaitUpdatedAt != nil && sess.UpdatedAt.Equal(*r.WaitUpdatedAt))
				refresh = r.State != "waiting" || r.WaitBaselinePending || waitTurnAdvancedLocked(r, sess) ||
					!unchangedTime || (!r.WaitOpenTodos && (!knownBaseline || a.todoCache[r.SessionID]))
			}
		}
		cached := a.todoCache[r.SessionID]
		a.mu.Unlock()
		if refresh {
			fetched, complete := a.openTodoSessions(ctx, involvedSessions)
			a.mu.Lock()
			if a.isAccountGenLocked(gen) {
				if complete {
					a.todoCache = fetched
				}
				// Throttle the next read even when incomplete, but keep the previous
				// authoritative cache: a failed detail read is not "no open task".
				a.todoReadAt = now
			}
			a.mu.Unlock()
			todosFetched = true
			if fetched == nil {
				return false
			}
			return fetched[r.SessionID]
		}
		return cached
	}

	for _, r := range running {
		a.mu.Lock()
		if !a.runActiveLocked(r) || !r.isOpen() {
			a.mu.Unlock()
			continue
		}
		state, replies, age, working, mainSession, clientMsgID := r.State, r.Replies, now.Sub(r.StartedAt), r.Working, r.MainSession, r.ClientMsgID
		observed := sweepReplySnapshot{state: state, replies: replies}
		graceAge := age
		var earlyJoin time.Time
		if r.JoinedAt != nil && !r.JoinedAt.Before(r.StartedAt) && r.JoinedAt.Sub(r.StartedAt) < 5*time.Minute {
			graceAge = now.Sub(*r.JoinedAt)
			if r.MatchedPrefix != "" && clientMsgID != "" && !r.DeliveryPending &&
				replies == 0 && len(r.PendingChunkIDs) == 0 && r.PendingFallbackBody == "" {
				earlyJoin = *r.JoinedAt
			}
		}
		if age > agentKeep {
			ended := now.UTC()
			r.State = "failed"
			r.EndedAt = &ended
			r.StopPending = false
			r.PendingFallbackBody, r.PendingFallbackError = "", ""
		}
		a.mu.Unlock()
		if age > agentKeep {
			a.save()
			a.retireLiveProgress(ctx, r)
			continue
		}

		superseded := a.supersededByNewerRun(r)
		sess, ok := sessions[sessionKey{r.MachineID, r.SessionID}]
		if !working && replies == 0 && !superseded &&
			(age > agentWorkingAfter && (!ok || sess.statusUnknown() || state == "waiting") ||
				age >= agentBusyFeedbackAfter && ok && !sess.statusUnknown() && sess.busy()) {
			a.mu.Lock()
			unlocated := (mainSession || clientMsgID != "") && !r.AnchorSeen
			unrelated := unlocated && r.EmptySince != nil && !r.DeliveryPending
			waiting := !ok || sess.statusUnknown() || r.DeliveryPending || unlocated
			a.mu.Unlock()
			if !unrelated || age > agentWorkingAfter {
				a.working(ctx, r, now, waiting)
			}
		}
		if !ok || sess.statusUnknown() {
			continue
		}
		if sess.busy() {
			a.mu.Lock()
			changed := false
			requiresAnchor := mainSession || clientMsgID != ""
			ownsBusy := (!requiresAnchor || r.AnchorSeen) && !r.DeliveryPending
			if ownsBusy && r.EmptySince != nil {
				r.EmptySince = nil
				changed = true
			}
			if ownsBusy && r.BackgroundWaitSince != nil {
				r.BackgroundWaitSince = nil
				changed = true
			}
			if ownsBusy && sess.Rev > 0 && r.LastObservedRev != sess.Rev {
				r.LastObservedRev = sess.Rev
				changed = true
			}
			if !mainSession && !r.DeliveryPending && r.State == "waiting" && !r.WaitBaselinePending && !r.WaitObservedBusy {
				r.WaitObservedBusy = true
				changed = true
			}
			a.mu.Unlock()
			if changed {
				a.save()
			}
			a.updateLiveProgress(ctx, r, now, mainSession, superseded)
			continue
		}

		startup := state == "running" && graceAge < 30*time.Second
		superseded = a.supersededByNewerRun(r)
		if startup && (superseded || !ok || !sess.completedAfter(earlyJoin, now)) {
			continue
		}
		sameChatSuperseded, sameChatSettled, sameChatReplied, sameChatTarget := a.supersededSameChat(r)
		if superseded && !mainSession && clientMsgID == "" && !sameChatSuperseded {
			continue
		}
		if !mainSession && hasOpenTodos(r, sess) {
			a.mu.Lock()
			changed := false
			if r.State == "running" {
				r.State = "waiting"
				changed = true
			}
			if r.State == "waiting" {
				if !r.WaitOpenTodos {
					r.WaitOpenTodos = true
					changed = true
				}
				if recordWaitBaselineLocked(r, sess) {
					changed = true
				}
			}
			a.mu.Unlock()
			if changed {
				a.save()
			}
			continue
		}
		a.mu.Lock()
		if r.State == "waiting" {
			if r.WaitBaselinePending {
				changed := recordWaitBaselineLocked(r, sess)
				a.mu.Unlock()
				if changed {
					a.save()
				}
				continue
			}
			if !waitTurnAdvancedLocked(r, sess) && !(sameChatSuperseded && sameChatSettled) {
				a.mu.Unlock()
				continue
			}
		}
		a.mu.Unlock()

		soleRun := !mainSession && a.soleRunInSession(r)
		var items []hubTurnItem
		var tr sweepTurnResult
		if startup {
			var proven bool
			items, tr, proven = a.readCompletedStartup(ctx, r, sess, earlyJoin, now)
			if !proven {
				continue
			}
		} else {
			turns := 1
			if mainSession {
				turns = 10
			} else if clientMsgID != "" || sameChatSuperseded {
				turns = 6
			}
			var err error
			items, tr, err = a.fetchSweepItems(ctx, r, turns, !superseded, soleRun)
			if err != nil {
				continue
			}
		}
		if sameChatSuperseded && tr.closedFailure {
			a.postClosedFailure(ctx, r, observed, now)
			continue
		}
		if state == "waiting" && sameChatSuperseded &&
			((tr.anchored && tr.hasNextUserTurn) || (!tr.anchored && tr.historyTruncated && !mainSession)) {
			sameChatSuperseded, sameChatSettled, sameChatReplied, sameChatTarget = a.supersededSameChat(r)
			if sameChatSuperseded && sameChatSettled {
				a.settleMergedRun(ctx, r, state, replies, sameChatReplied || replies > 0, sameChatTarget, now)
			}
			continue
		}
		if state == "waiting" && a.turnHadInterimReply(items, r) {
			a.mu.Lock()
			changed := r.State == "waiting" && recordWaitBaselineLocked(r, sess)
			a.mu.Unlock()
			if changed {
				a.save()
			}
			continue
		}

		needsAnchor := mainSession || clientMsgID != "" || sameChatSuperseded
		turnOwnsTail := !tr.hasNextUserTurn && (!needsAnchor || tr.anchored)
		a.mu.Lock()
		firstAnchored := tr.anchored && !r.AnchorSeen
		revProgressed := false
		seqProgressed := false
		metaChanged := false
		if firstAnchored {
			r.AnchorSeen = true
			metaChanged = true
		}
		if sess.Rev > 0 && r.LastObservedRev != sess.Rev {
			if r.LastObservedRev > 0 {
				revProgressed = true
			}
			r.LastObservedRev = sess.Rev
			metaChanged = true
		}
		if tr.maxSeq > 0 && r.LastObservedSeq != tr.maxSeq {
			if r.LastObservedSeq > 0 || tr.anchored {
				seqProgressed = true
			}
			r.LastObservedSeq = tr.maxSeq
			metaChanged = true
		}
		if turnOwnsTail {
			if (firstAnchored || revProgressed || seqProgressed) && r.EmptySince != nil {
				r.EmptySince = nil
				metaChanged = true
			}
			if (seqProgressed || (tr.maxSeq == 0 && revProgressed)) && r.BackgroundWaitSince != nil {
				r.BackgroundWaitSince = nil
				metaChanged = true
			}
		}
		if tr.anchored && r.DeliveryPending {
			r.DeliveryPending = false
			metaChanged = true
		}
		a.mu.Unlock()
		if metaChanged {
			a.save()
		}

		answer := tr.answer
		a.mu.Lock()
		lostProjection := needsAnchor && !tr.anchored && r.AnchorSeen
		a.mu.Unlock()
		if lostProjection {
			answer = ""
		}

		turnErr := ""
		if turnOwnsTail && (tr.anchored || soleRun) && (sess.UpdatedAt.IsZero() || !sess.UpdatedAt.Before(r.StartedAt)) {
			turnErr = strings.TrimSpace(sess.TurnError)
		}
		if turnErr == "" && (tr.answerItem == nil || tr.answerItem.FullSize == 0) && nativeFailureText(answer) {
			turnErr = "agent execution failed"
		}
		if turnErr != "" {
			answer = ""
		}
		if turnErr == "" && tr.pendingBackground && !tr.hasNextUserTurn && (!mainSession || tr.anchored) {
			if a.waitBackground(ctx, r, observed, tr, items, now) {
				continue
			}
		}

		allowSettledTailFallback := false
		if answer == "" {
			if superseded {
				sameChatSuperseded, sameChatSettled, sameChatReplied, sameChatTarget = a.supersededSameChat(r)
				switch {
				case tr.anchored && tr.hasNextUserTurn:
					if sameChatSuperseded {
						if sameChatSettled {
							a.settleMergedRun(ctx, r, state, replies, sameChatReplied, sameChatTarget, now)
						}
						continue
					}
					allowSettledTailFallback = true
				case tr.anchored && !tr.hasNextUserTurn:
					if !sameChatSuperseded || sameChatSettled {
						allowSettledTailFallback = true
					} else {
						continue
					}
				case needsAnchor && !tr.anchored:
					// Fall through to inspect full session undelivered/queued state first.
				default:
					continue
				}
			}

			if needsAnchor && !tr.anchored {
				detail, detailOK := a.fetchSessionDetail(ctx, r)
				if !detailOK {
					a.mu.Lock()
					pending := r.DeliveryPending
					a.mu.Unlock()
					if pending {
						continue
					}
				} else {
					if detail.statusUnknown() || detail.busy() {
						a.mu.Lock()
						ownsDetailBusy := (!needsAnchor || r.AnchorSeen) && !r.DeliveryPending
						changed := ownsDetailBusy && r.EmptySince != nil
						if ownsDetailBusy {
							r.EmptySince = nil
						}
						a.mu.Unlock()
						if changed {
							a.save()
						}
						continue
					}
					if waiting, failedErr, matchingWait := detail.hasPendingDelivery(clientMsgID); waiting {
						a.mu.Lock()
						changed := !r.DeliveryPending || r.EmptySince != nil
						r.DeliveryPending = true
						r.EmptySince = nil
						a.mu.Unlock()
						if changed {
							a.save()
						}
						if matchingWait && !working && age >= agentBusyFeedbackAfter {
							a.working(ctx, r, now, true)
						}
						continue
					} else if failedErr != "" {
						a.mu.Lock()
						still := r.State == state && r.Replies == replies && (clientMsgID != "" || !a.supersededByNewerRunLocked(r))
						a.mu.Unlock()
						if !still {
							continue
						}
						a.logf("whatsapp agent: delivery failed for %s: %s", r.MessageID, scrubError(errors.New(failedErr)))
						failText := waDeliveryErrorText(failedErr)
						if err := a.postReplyOpts(ctx, r, failText, true, false, "failed", failText, &observed); err != nil {
							a.postFailed(ctx, r, err, now)
						}
						continue
					}
				}
				if superseded && sameChatSuperseded {
					if !detailOK && clientMsgID != "" {
						continue
					}
					a.mu.Lock()
					anchorSeen, deliveryPending := r.AnchorSeen, r.DeliveryPending
					a.mu.Unlock()
					canSettleUnanchoredMerge := anchorSeen || (!deliveryPending && tr.historyTruncated && !mainSession)
					if canSettleUnanchoredMerge {
						sameChatSuperseded, sameChatSettled, sameChatReplied, sameChatTarget = a.supersededSameChat(r)
						if sameChatSuperseded && sameChatSettled {
							a.settleMergedRun(ctx, r, state, replies, sameChatReplied || replies > 0, sameChatTarget, now)
						}
						continue
					}
				}
				a.mu.Lock()
				if r.State != state || r.Replies != replies || (clientMsgID == "" && a.supersededByNewerRunLocked(r)) {
					a.mu.Unlock()
					continue
				}
				if detailOK && r.DeliveryPending {
					r.DeliveryPending = false
				}
				if r.EmptySince == nil {
					t := now.UTC()
					r.EmptySince = &t
					a.mu.Unlock()
					a.save()
					continue
				}
				waited := now.Sub(*r.EmptySince)
				a.mu.Unlock()
				if waited < agentNotDeliveredGrace {
					continue
				}
				failText := "这次请求长时间未进入会话，暂未收到回复。请先核对原任务，避免重复执行。"
				if lostProjection {
					if age < agentReceiptWindow {
						if !superseded && !working && replies == 0 {
							a.working(ctx, r, now, true)
						}
						continue
					}
					failText = agentUnconfirmedAnswer
				}
				if err := a.postReplyOpts(ctx, r, failText, true, false, "failed", "delivery unconfirmed", &observed); err != nil {
					a.postFailed(ctx, r, err, now)
				}
				continue
			}

			a.mu.Lock()
			if r.State != state || r.Replies != replies || (!allowSettledTailFallback && a.supersededByNewerRunLocked(r)) {
				a.mu.Unlock()
				continue
			}
			if r.EmptySince == nil {
				t := now.UTC()
				r.EmptySince = &t
				a.mu.Unlock()
				a.save()
				continue
			}
			waited := now.Sub(*r.EmptySince)
			a.mu.Unlock()
			grace := agentEmptyGrace
			if turnErr != "" {
				grace = min(grace, 10*time.Second)
			}
			if waited < grace {
				continue
			}
		} else if tr.answerItem != nil && tr.answerItem.FullSize > 0 {
			full, ready := a.readSweepAnswer(ctx, r, *tr.answerItem, observed, now)
			if !ready {
				continue
			}
			answer = full
			if nativeFailureText(full) {
				answer = ""
				turnErr = "agent execution failed"
			}
		}

		a.mu.Lock()
		still := a.runActiveLocked(r) && r.State == state && r.Replies == replies && (tr.anchored || !a.supersededByNewerRunLocked(r))
		if still {
			r.EmptySince = nil
			r.BackgroundWaitSince = nil
		}
		a.mu.Unlock()
		if !still {
			continue
		}
		byModel := true
		if answer == "" {
			byModel = false
			if turnErr != "" {
				answer = waTurnErrorText(turnErr)
			} else {
				answer = agentEmptyAnswer + "请先核对原任务的进展，避免重复执行。"
			}
		}
		if err := a.postSweepAnswer(ctx, r, answer, byModel, observed); err != nil {
			a.postFailed(ctx, r, err, now)
		}
	}
}
