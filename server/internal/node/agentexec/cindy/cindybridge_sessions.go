package cindy

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentjson"
	"github.com/nwverse/persona/server/internal/node/agentexec/agentutil"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// cindyModes maps Cindy's permission_mode values to Persona's (Claude Code's).
var cindyToPersonaMode = map[string]string{
	"ask":               "default",
	"default":           "default",
	"acceptEdits":       "acceptEdits",
	"plan":              "plan",
	"auto":              "auto",
	"bypassPermissions": proto.ModeBypass,
}

var personaToCindyMode = map[string]string{
	"default":        "ask",
	"acceptEdits":    "acceptEdits",
	"plan":           "plan",
	"auto":           "auto",
	proto.ModeBypass: "bypassPermissions",
}

func cindyAgentName(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "codex":
		return "codex"
	case "pi":
		return "pi"
	default:
		return "claude"
	}
}

func cindyPersonaSessionID(r cindyDBRow) (sid, transcript string) {
	agent := cindyAgentName(r.AgentKind)
	sdk := strings.TrimSpace(r.SDKSessionID)
	if agent == "claude" && validID(sdk) {
		return sdk, sdk
	}
	id := strings.TrimSpace(r.ID)
	if id == "" {
		return "", ""
	}
	if strings.HasPrefix(id, "cindy-") && runtimeIDRe.MatchString(id) {
		return id, ""
	}
	cand := "cindy-" + id
	if runtimeIDRe.MatchString(cand) {
		return cand, ""
	}
	return "", ""
}

// maxCindyEpochMs is 9999-12-31T23:59:59.999Z, the upper bound of RFC 3339
// timestamps accepted by Go's time.Time.MarshalJSON.
const maxCindyEpochMs = 253_402_300_799_999

func cindyEpochIntMillis(n int64) (int64, bool) {
	if n <= 0 {
		return 0, false
	}
	if n < 1e11 {
		n *= 1000
	}
	if n <= 0 || n > maxCindyEpochMs {
		return 0, false
	}
	return n, true
}

func cindyEpochFloatMillis(n float64) (int64, bool) {
	if math.IsNaN(n) || math.IsInf(n, 0) || n <= 0 || n > maxCindyEpochMs {
		return 0, false
	}
	if n < 1e11 {
		n *= 1000
	}
	ms := int64(math.Round(n))
	if ms <= 0 || ms > maxCindyEpochMs {
		return 0, false
	}
	return ms, true
}

func parseCindyTime(raw json.RawMessage, fallbackMs int64) (time.Time, int64) {
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && string(trimmed) != "null" {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			s = strings.TrimSpace(s)
			if s != "" {
				if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
					return t.UTC(), t.UnixMilli()
				}
				if n, err := strconv.ParseInt(s, 10, 64); err == nil {
					if ms, ok := cindyEpochIntMillis(n); ok {
						return time.UnixMilli(ms).UTC(), ms
					}
				} else if f, err := strconv.ParseFloat(s, 64); err == nil {
					if ms, ok := cindyEpochFloatMillis(f); ok {
						return time.UnixMilli(ms).UTC(), ms
					}
				}
			}
		}
		var n int64
		if json.Unmarshal(trimmed, &n) == nil {
			if ms, ok := cindyEpochIntMillis(n); ok {
				return time.UnixMilli(ms).UTC(), ms
			}
		} else {
			var f float64
			if json.Unmarshal(trimmed, &f) == nil {
				if ms, ok := cindyEpochFloatMillis(f); ok {
					return time.UnixMilli(ms).UTC(), ms
				}
			}
		}
	}
	if ms, ok := cindyEpochIntMillis(fallbackMs); ok {
		return time.UnixMilli(ms).UTC(), ms
	}
	now := time.Now().UTC()
	return now, now.UnixMilli()
}

func cindySessionCWD(r cindyDBRow) string {
	return cmp.Or(strings.TrimSpace(r.WorktreePath), strings.TrimSpace(r.WorkingDir), strings.TrimSpace(r.ProjectDir))
}

func cindySessionTitle(title, cwd string) string {
	title = strings.TrimSpace(title)
	if title == "" || title == "New Maker" {
		if cwd != "" {
			return agentutil.FirstNonEmpty(filepath.Base(cwd), "Cindy")
		}
		return "Cindy"
	}
	return title
}

func cindyResumedTranscript(agent, sdkSessionID, resume string) string {
	if agent != "claude" {
		return ""
	}
	if sdk := strings.TrimSpace(sdkSessionID); validID(sdk) {
		return sdk
	}
	if r := strings.TrimSpace(resume); validID(r) {
		return r
	}
	return ""
}

func mapCindySessionRow(r cindyDBRow, isRunning, isBlocked bool, aliases map[string]string) (agentjson.Object, string) {
	sid, transcript := cindyPersonaSessionID(r)
	if sid == "" {
		return nil, ""
	}
	agent := cindyAgentName(r.AgentKind)
	cwd := cindySessionCWD(r)
	spaceDir := agentutil.FirstNonEmpty(strings.TrimSpace(r.ProjectDir), strings.TrimSpace(r.WorkingDir), strings.TrimSpace(r.WorktreePath))
	title := cindySessionTitle(r.Title, cwd)
	status := proto.StatusIdle
	switch {
	case isBlocked:
		status = proto.StatusBlocked
	case isRunning:
		status = proto.StatusWorking
	case r.LastActivityAt > 0 || r.UserSendAt > 0 || strings.TrimSpace(r.ListPreview) != "":
		status = proto.StatusDone
	}
	updated, rev := parseCindyTime(r.UpdatedAt, max(r.LastActivityAt, r.UserSendAt))
	row := agentjson.Object{
		"session_id": sid,
		"title":      title,
		"cwd":        cwd,
		"status":     status,
		"updated_at": updated,
		"rev":        rev,
		"agent":      agent,
	}
	if transcript != "" {
		row["transcript"] = transcript
	}
	if r.WorkspaceKind != "dialogue" && spaceDir != "" {
		row["space_id"] = spaceDir
		row["space_name"] = agentutil.FirstNonEmpty(aliases[spaceDir], filepath.Base(spaceDir))
	}
	if wt, proj := strings.TrimSpace(r.WorktreePath), strings.TrimSpace(r.ProjectDir); wt != "" && proj != "" && wt != proj {
		row["repo_root"] = proj
	}
	if m := strings.TrimSpace(r.Model); m != "" {
		row["model"] = m
	}
	if e := strings.TrimSpace(r.Effort); e != "" && validModes("", e) == nil {
		row["effort"] = e
	}
	mode := cindyToPersonaMode[strings.TrimSpace(r.PermissionMode)]
	if r.PlanModeEnabled {
		mode = "plan"
	}
	if mode != "" {
		row["permission_mode"] = mode
	}
	if prev := strings.TrimSpace(r.ListPreview); prev != "" {
		row["last_text"] = bridgePreview(prev)
	}
	return row, sid
}

type cindyMessageRow struct {
	ID        string          `json:"id"`
	Role      string          `json:"role"`
	Content   string          `json:"content"`
	ToolUseID string          `json:"toolUseId"`
	CreatedAt json.RawMessage `json:"createdAt"`
	seq       int
}

func (b *cindyBridge) sessionItems(ctx context.Context, cindyID string, limit int, beforeSeq *int) (any, error) {
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	var msgs []cindyMessageRow
	toSeq := 0
	rewound := 0
	hasMore := false
	fromSQLite := false
	if b.writable() {
		var wrapped struct {
			Messages []cindyMessageRow `json:"messages"`
		}
		if err := b.postJSON(ctx, "/api/sessions/messages", agentjson.Object{"sessionId": cindyID, "limit": 500}, &wrapped); err == nil {
			msgs = wrapped.Messages
		} else if ctx.Err() != nil {
			return nil, err
		} else if err2 := b.postJSON(ctx, "/api/messages/list", agentjson.Object{"sessionId": cindyID, "limit": 500}, &msgs); err2 != nil {
			return nil, errors.Join(err, err2)
		}
		toSeq = len(msgs)
	} else if b.ep != nil && b.ep.DBPath != "" {
		fromSQLite = true
		var err error
		msgs, toSeq, rewound, hasMore, err = readCindySQLiteMessages(ctx, b.ep.DBPath, cindyID, limit, beforeSeq)
		if err != nil {
			return nil, err
		}
	} else {
		return nil, &rpc.Error{Code: "runtime_away", Message: "Cindy is not running"}
	}
	items := make([]proto.Item, 0, len(msgs))
	for i, m := range msgs {
		ts, _ := parseCindyTime(m.CreatedAt, 0)
		seq := m.seq
		if seq <= 0 {
			seq = i + 1
		}
		it := proto.Item{ID: m.ID, Seq: seq, TS: ts}
		text := unwrapCindyMessageContent(m.Content)
		switch m.Role {
		case "user":
			it.Role, it.Kind, it.Text = "user", proto.KindText, text
		case "assistant":
			it.Role, it.Kind, it.Text = "assistant", proto.KindText, text
		case "tool_use":
			it.Role, it.Kind, it.ToolName, it.ToolUseID, it.Text = "assistant", proto.KindToolUse, "Tool", m.ToolUseID, text
		case "tool_result":
			it.Role, it.Kind, it.ToolUseID, it.Text = "user", proto.KindToolResult, m.ToolUseID, text
		case "error":
			it.Role, it.Kind, it.Text, it.IsError = "assistant", proto.KindText, text, true
		default:
			continue
		}
		items = append(items, it)
	}
	if !fromSQLite {
		if beforeSeq != nil {
			filtered := make([]proto.Item, 0, len(items))
			for _, it := range items {
				if it.Seq < *beforeSeq {
					filtered = append(filtered, it)
				}
			}
			items = filtered
		}
		if len(items) > limit {
			items = items[len(items)-limit:]
			hasMore = true
		}
	}
	history := "cindy:" + cindyID
	if rewound > 0 {
		history = fmt.Sprintf("cindy:%s.r%d", cindyID, rewound)
	}
	return agentjson.Object{
		"items":    items,
		"to_seq":   toSeq,
		"has_more": hasMore,
		"history":  history,
	}, nil
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func unwrapCindyMessageContent(raw string) string {
	s := strings.TrimSpace(strings.TrimPrefix(raw, "\xef\xbb\xbf"))
	if !strings.HasPrefix(s, "{") && !strings.HasPrefix(s, "[") {
		return raw
	}
	var obj struct {
		Text    string `json:"text"`
		Message string `json:"message"`
		Content string `json:"content"`
	}
	if json.Unmarshal([]byte(s), &obj) == nil {
		if v := firstNonEmptyString(obj.Text, obj.Message, obj.Content); v != "" {
			return v
		}
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal([]byte(s), &parts) == nil && len(parts) > 0 {
		var texts []string
		for _, p := range parts {
			if p.Text != "" {
				texts = append(texts, p.Text)
			}
		}
		if len(texts) > 0 {
			return strings.Join(texts, "\n")
		}
	}
	return raw
}

func readCindySQLiteSessions(ctx context.Context, dbPath string) ([]cindyDBRow, error) {
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	q := `SELECT id, title, COALESCE(working_dir, '') AS workingDir, COALESCE(project_dir, '') AS projectDir, ` +
		`COALESCE(workspace_kind, 'project') AS workspaceKind, COALESCE(worktree_path, '') AS worktreePath, ` +
		`COALESCE(model, '') AS model, COALESCE(effort, '') AS effort, COALESCE(permission_mode, '') AS permissionMode, ` +
		`COALESCE(status, 'active') AS status, COALESCE(sdk_session_id, '') AS sdkSessionId, ` +
		`COALESCE(agent_kind, 'cc') AS agentKind, COALESCE(provider_id, '') AS providerId, ` +
		`COALESCE(last_activity_at, 0) AS lastActivityAt, COALESCE(user_send_at, 0) AS userSendAt, ` +
		`COALESCE(updated_at, 0) AS updatedAt, COALESCE(list_preview, '') AS listPreview ` +
		`FROM sessions WHERE status = 'active' AND hidden_at IS NULL ` +
		`ORDER BY COALESCE(last_activity_at, user_send_at, updated_at) DESC LIMIT 300`
	out, err := exec.CommandContext(cctx, sqlite, "-readonly", "-bail", "-json", "-cmd", ".timeout 2000", dbPath, q).Output()
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, nil
	}
	var rows []cindyDBRow
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func readCindySQLiteMessages(ctx context.Context, dbPath, sessionID string, limit int, beforeSeq *int) ([]cindyMessageRow, int, int, bool, error) {
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	if strings.ContainsAny(sessionID, "'\"\x00") {
		return nil, 0, 0, false, errors.New("invalid Cindy session id")
	}
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		return nil, 0, 0, false, err
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	beforeClause := ""
	if beforeSeq != nil {
		beforeClause = fmt.Sprintf(" AND seq < %d", *beforeSeq)
	}
	q := fmt.Sprintf(`WITH ordered AS (`+
		`SELECT id, role, COALESCE(content, '') AS content, COALESCE(tool_use_id, '') AS toolUseId, `+
		`COALESCE(created_at, 0) AS createdAt, rewind_at, `+
		`ROW_NUMBER() OVER (ORDER BY COALESCE(created_at, 0) ASC, rowid ASC) AS seq `+
		`FROM messages WHERE session_id = '%s'`+
		`), page AS (`+
		`SELECT id, role, content, toolUseId, createdAt, seq FROM ordered `+
		`WHERE rewind_at IS NULL AND role IN ('user', 'assistant', 'tool_use', 'tool_result', 'error')%s `+
		`ORDER BY seq DESC LIMIT %d`+
		`) `+
		`SELECT '' AS id, '__meta__' AS role, '' AS content, '' AS toolUseId, 0 AS createdAt, 0 AS seq, `+
		`(SELECT COUNT(*) FROM ordered) AS total, `+
		`(SELECT COALESCE(SUM(CASE WHEN rewind_at IS NOT NULL THEN 1 ELSE 0 END), 0) FROM ordered) AS rewound `+
		`UNION ALL `+
		`SELECT id, role, content, toolUseId, createdAt, seq, 0 AS total, 0 AS rewound FROM page `+
		`ORDER BY seq ASC`, sessionID, beforeClause, limit+1)
	out, err := exec.CommandContext(cctx, sqlite, "-readonly", "-bail", "-json", "-cmd", ".timeout 2000", dbPath, q).Output()
	if err != nil || len(bytes.TrimSpace(out)) == 0 {
		return nil, 0, 0, false, err
	}
	var rawRows []struct {
		cindyMessageRow
		Seq     int `json:"seq"`
		Total   int `json:"total"`
		Rewound int `json:"rewound"`
	}
	if err := json.Unmarshal(out, &rawRows); err != nil {
		return nil, 0, 0, false, err
	}
	total, rewound := 0, 0
	msgs := make([]cindyMessageRow, 0, len(rawRows))
	for _, r := range rawRows {
		if r.Seq == 0 && r.Role == "__meta__" {
			total, rewound = r.Total, r.Rewound
			continue
		}
		row := r.cindyMessageRow
		row.seq = r.Seq
		msgs = append(msgs, row)
	}
	hasMore := false
	if len(msgs) > limit {
		hasMore = true
		msgs = msgs[len(msgs)-limit:]
	}
	return msgs, total, rewound, hasMore, nil
}
