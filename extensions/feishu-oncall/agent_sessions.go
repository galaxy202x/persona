package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
)

const agentSessionsLimit = 60

func formatAgentCaseTitle(c oncallCase) string {
	tag := nonEmpty(c.Severity, "P1")
	if c.NeedsCodeChange && c.Status != "closed" {
		tag += "·需改码"
	} else if c.Status == "investigating" {
		tag += "·排查中"
	} else if c.Status == "closed" {
		tag += "·已闭环"
	}
	return fmt.Sprintf("#%d [%s] %s", c.Seq, tag, nonEmpty(c.Title, nonEmpty(c.ChatName, c.ID)))
}

func (s *oncallStore) agentSessionCount() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, fmt.Errorf("store closed")
	}
	var count int
	err := s.db.QueryRow("SELECT COUNT(*) FROM (SELECT 1 FROM oncall_cases ORDER BY updated_at DESC LIMIT ?)", agentSessionsLimit).Scan(&count)
	return count, err
}

func (s *oncallStore) agentSessions(cfg extConfig, read map[string]int64) ([]map[string]any, error) {
	cases, err := s.ListCases(agentSessionsLimit, "")
	if err != nil {
		return nil, err
	}
	sessions := make([]map[string]any, 0, len(cases))
	for _, c := range cases {
		unread := 0
		if isActionableCase(c, false) && read[c.ID] < c.UpdatedAt {
			unread = 1
		}
		preview := nonEmpty(c.RootCause, nonEmpty(c.Summary, "排查中"))
		item := map[string]any{
			"sessionKey":    c.ID,
			"accountId":     cfg.AppID,
			"provider":      agentProvider,
			"title":         truncRunes(formatAgentCaseTitle(c), 120),
			"kind":          "group",
			"canSend":       c.ChatID != "",
			"unreadCount":   unread,
			"rankTimeMs":    c.UpdatedAt,
			"previewText":   truncRunes(preview, 180),
			"previewIsMine": false,
			"model":         "persona-managed",
		}
		if c.NeedsCodeChange && c.Status != "closed" {
			item["onTopRankTimeMs"] = c.UpdatedAt
		}
		sessions = append(sessions, item)
	}
	return sessions, nil
}

// Resolve a single oncall_cases row by case_id (1 Case = 1 Session).
// Legacy chat_id:thread_id session keys return a clear not_found error.
func (s *oncallStore) agentCaseForSessionKey(key string) (*oncallCase, error) {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return nil, &ext.Error{Code: "invalid", Message: "session_key is required"}
	}
	if strings.Contains(clean, ":") {
		return nil, &ext.Error{Code: "not_found", Message: "unknown case session (legacy chat_id:thread_id session_key is no longer supported; use case_id)"}
	}
	c, err := s.GetCase(clean)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, &ext.Error{Code: "not_found", Message: "case not found: " + clean}
	}
	return c, nil
}

func (s *oncallStore) loadJobTriggersForCase(caseID string) map[string]string {
	out := map[string]string{}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return out
	}
	rows, err := s.db.Query("SELECT run_id, COALESCE(trigger_text,'') FROM persona_jobs WHERE case_id = ?", caseID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var runID, txt string
		if rows.Scan(&runID, &txt) == nil && runID != "" && txt != "" {
			out[runID] = txt
		}
	}
	return out
}

// Message 1 is the overview. Run n contributes positions 2n and 2n+1.
// Keep cursors relative to the oldest run so appending a run between pages
// does not shift earlier positions. Read only the runs covering this page.
func (s *oncallStore) messageRuns(caseID string, before, limit int) ([]oncallRun, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, 0, fmt.Errorf("store closed")
	}
	var count int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM oncall_runs WHERE case_id = ?", caseID).Scan(&count); err != nil {
		return nil, 0, err
	}
	end := 2*count + 1
	if before > 0 {
		end = min(end, before-1)
	}
	skip := max(0, (end-limit-1)/2)
	last := end / 2
	runs, err := s.listRunsLocked(caseID, last-skip, count-last)
	return runs, 2 * skip, err
}

func (s *oncallStore) agentMessages(key, cursor string, limit int, dataDir string) (map[string]any, error) {
	c, err := s.agentCaseForSessionKey(key)
	if err != nil {
		return nil, err
	}
	before := 0
	if cursor != "" {
		before, err = strconv.Atoi(cursor)
		if err != nil || before <= 0 {
			return nil, &ext.Error{Code: "invalid", Message: "invalid cursor"}
		}
	}
	if limit <= 0 {
		limit = 60
	}
	limit = min(limit, 200)

	runs, offset, err := s.messageRuns(c.ID, before, limit)
	if err != nil {
		return nil, err
	}
	jobTriggers := s.loadJobTriggersForCase(c.ID)
	reportMD := ""
	if len(runs) == 0 && strings.TrimSpace(dataDir) != "" {
		_, reportMD = readCaseReportMarkdown(dataDir, c.ID)
	}

	all := make([]map[string]any, 0, len(runs)*2+2)
	summaryLines := []string{
		fmt.Sprintf("**诊断助手 #%d · %s**", c.Seq, nonEmpty(c.Title, c.ID)),
		fmt.Sprintf("- 状态：`%s` ｜ 级别：`%s` ｜ 需改代码/变更：`%t`", c.Status, c.Severity, c.NeedsCodeChange),
		fmt.Sprintf("- 来源群：%s（`%s`） ｜ Service：`%s` ｜ 站点：`%s`", nonEmpty(c.ChatName, c.ChatID), c.ChatID, nonEmpty(c.Service, "待定"), nonEmpty(c.Region, "待定")),
	}
	if chatURL := feishuChatApplink(c.ChatID); chatURL != "" {
		summaryLines = append(summaryLines, fmt.Sprintf("- 群链接：[打开飞书群聊](%s)", chatURL))
	}
	if len(c.BusinessIDs) > 0 {
		summaryLines = append(summaryLines, "- 业务标识: `"+strings.Join(c.BusinessIDs, "`, `")+"`")
	}
	if len(c.LogIDs) > 0 {
		summaryLines = append(summaryLines, "- Log IDs: `"+strings.Join(c.LogIDs, "`, `")+"`")
	}
	if c.RootCause != "" {
		summaryLines = append(summaryLines, "- **根因结论**："+c.RootCause)
	}
	if c.RecommendedAction != "" {
		summaryLines = append(summaryLines, "- **建议动作**："+c.RecommendedAction)
	}
	all = append(all, map[string]any{
		"externalId":   c.ID + ":overview",
		"sessionKey":   c.ID,
		"role":         "assistant",
		"createTimeMs": c.CreatedAt,
		"blocks":       []map[string]any{{"type": "text", "text": strings.Join(summaryLines, "\n")}},
	})

	for _, run := range runs {
		triggerText := fmt.Sprintf("触发人：%s（消息 %s）", nonEmpty(run.SenderName, "群成员"), nonEmpty(run.TriggerMessageID, "-"))
		if q := strings.TrimSpace(jobTriggers[run.ID]); q != "" {
			q, _ = splitAttachmentsSection(q)
			if q = strings.TrimSpace(q); q != "" {
				triggerText += "\n" + truncRunes(q, 2000)
			}
		}
		all = append(all, map[string]any{
			"externalId":   run.ID + ":trigger",
			"sessionKey":   c.ID,
			"role":         "user",
			"createTimeMs": run.StartedAt,
			"blocks":       []map[string]any{{"type": "text", "text": triggerText}},
		})

		reply := strings.TrimSpace(run.OutputText)
		if reply == "" && run.Error != "" {
			reply = "排查失败：" + run.Error
		}
		if reply == "" {
			reply = fmt.Sprintf("正在由主 Agent 调度 %s 只读排查中…", nonEmpty(run.Model, "persona-managed"))
		}
		ts := run.StartedAt
		if run.FinishedAt != nil && *run.FinishedAt > 0 {
			ts = *run.FinishedAt
		}
		all = append(all, map[string]any{
			"externalId":   run.ID + ":reply",
			"sessionKey":   c.ID,
			"role":         "assistant",
			"createTimeMs": ts,
			"blocks":       []map[string]any{{"type": "text", "text": truncRunes(reply, 12000)}},
		})
	}

	if len(runs) == 0 && strings.TrimSpace(reportMD) != "" {
		all = append(all, map[string]any{
			"externalId":   c.ID + ":report",
			"sessionKey":   c.ID,
			"role":         "assistant",
			"createTimeMs": c.UpdatedAt,
			"blocks":       []map[string]any{{"type": "text", "text": truncRunes(reportMD, 12000)}},
		})
	}

	for i := range all {
		all[i]["position"] = offset + i + 1
	}

	end := len(all)
	if before > 0 {
		end = min(end, before-1-offset)
	}
	start := 0
	more := false
	if end > limit {
		start = end - limit
		more = true
	}
	page := make([]map[string]any, end-start)
	copy(page, all[start:end])

	out := map[string]any{"messages": page, "hasMore": more}
	if more && len(page) > 0 {
		out["nextCursor"] = strconv.Itoa(page[0]["position"].(int))
	}
	return out, nil
}

func (s *oncallStore) agentSearch(q string) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	const searchSQL = `WITH items(case_id, seq, severity, status, needs_code_change, chat_name, case_title, external, role, at, body) AS (
  SELECT c.id, c.seq, c.severity, c.status, c.needs_code_change, c.chat_name, c.title,
         r.id||':trigger', 'user', r.started_at,
         COALESCE(NULLIF(j.trigger_text,''), c.title)
  FROM oncall_cases c
  JOIN oncall_runs r ON r.case_id = c.id
  LEFT JOIN persona_jobs j ON j.case_id = c.id AND j.run_id = r.id
  UNION ALL
  SELECT c.id, c.seq, c.severity, c.status, c.needs_code_change, c.chat_name, c.title,
         r.id||':reply', 'assistant', COALESCE(r.finished_at, r.started_at),
         CASE WHEN r.output_text!='' THEN r.output_text WHEN r.error!='' THEN '排查失败：'||r.error ELSE '排查中…' END
  FROM oncall_cases c
  JOIN oncall_runs r ON r.case_id = c.id
  UNION ALL
  SELECT c.id, c.seq, c.severity, c.status, c.needs_code_change, c.chat_name, c.title,
         c.id||':overview', 'assistant', c.updated_at,
         COALESCE(NULLIF(c.root_cause,''), NULLIF(c.summary,''), c.title)
  FROM oncall_cases c
)
SELECT case_id, seq, severity, status, needs_code_change, chat_name, case_title, external, role, at, body
FROM items
WHERE instr(oncall_lower(body), oncall_lower(?1)) > 0
   OR instr(oncall_lower(case_title), oncall_lower(?1)) > 0
   OR instr(oncall_lower(chat_name), oncall_lower(?1)) > 0
ORDER BY at DESC, external DESC
LIMIT 20`
	rows, err := s.db.Query(searchSQL, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hits := make([]map[string]any, 0)
	for rows.Next() {
		var caseID, severity, status, chatName, caseTitle, external, role, body string
		var seq, needsCode int
		var at int64
		if err := rows.Scan(&caseID, &seq, &severity, &status, &needsCode, &chatName, &caseTitle, &external, &role, &at, &body); err != nil {
			return nil, err
		}
		if role == "user" {
			body, _ = splitAttachmentsSection(body)
		}
		c := oncallCase{
			ID:              caseID,
			Seq:             seq,
			Severity:        severity,
			Status:          status,
			NeedsCodeChange: needsCode != 0,
			ChatName:        chatName,
			Title:           caseTitle,
		}
		hits = append(hits, map[string]any{
			"externalId":   external,
			"sessionKey":   caseID,
			"role":         role,
			"createTimeMs": at,
			"text":         truncRunes(body, 240),
			"title":        truncRunes(formatAgentCaseTitle(c), 120),
			"provider":     agentProvider,
		})
	}
	return map[string]any{"hits": hits}, rows.Err()
}
