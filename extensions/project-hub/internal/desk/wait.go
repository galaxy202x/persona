package desk

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/policy"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

// parseWaitUntil accepts RFC3339 absolute timestamps, YYYY-MM-DD dates, or relative durations (e.g. 2h / 24h / 72h / 30m / 3d).
func parseWaitUntil(raw string, now time.Time) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, nil
	}
	if strings.HasSuffix(s, "d") || strings.HasSuffix(s, "D") {
		n, err := strconv.Atoi(strings.TrimSpace(s[:len(s)-1]))
		if err != nil || n <= 0 || n > 365 {
			return time.Time{}, errors.New("等待天数需为 1–365d")
		}
		return now.Add(time.Duration(n) * 24 * time.Hour), nil
	}
	if d, err := time.ParseDuration(s); err == nil {
		if d < 5*time.Minute || d > 365*24*time.Hour {
			return time.Time{}, errors.New("相对等待时长需在 5m 到 365d 之间")
		}
		return now.Add(d), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation(time.DateOnly, s, now.Location()); err == nil {
		return t.Add(9*time.Hour + 30*time.Minute), nil
	}
	return time.Time{}, errors.New("到期时间格式需为相对时长（如 2h/72h/3d）、YYYY-MM-DD 或 RFC3339")
}

// setWait configures or clears a node's external wait or delayed review gate (Wait / Watch).
func (o *op) setWait(p project, a args) (string, error) {
	t, err := o.node(p, a["node"])
	if err != nil {
		return "", err
	}
	if a["clear"] == "true" || a["action"] == "unwait" {
		delete(p.Waits, t.ID)
		return t.ID, nil
	}
	kind := first(strings.TrimSpace(a["kind"]), "external")
	if kind != "time" && kind != "external" {
		return "", errors.New("等待类型仅支持 time（延时复核）或 external（等待外部人/审批）")
	}
	until, err := parseWaitUntil(a["until"], o.nowAt)
	if err != nil {
		return "", err
	}
	waitingOn := clip(strings.TrimSpace(a["waiting_on"]), 160)
	note := clip(strings.TrimSpace(a["note"]), 500)
	if kind == "time" && until.IsZero() {
		return "", errors.New("延时复核需指定到期时间或时长（如 24h / 72h）")
	}
	if kind == "external" && waitingOn == "" && until.IsZero() {
		return "", errors.New("等待外部需填写等待对象（waiting_on）或复查时长（until）")
	}
	if p.Waits == nil {
		p.Waits = map[string]store.WaitGate{}
	}
	p.Waits[t.ID] = store.WaitGate{
		Kind:      kind,
		Until:     until,
		WaitingOn: waitingOn,
		Note:      note,
	}
	return t.ID, nil
}

func waitDTO(w store.WaitGate, now time.Time) dto {
	expired := !w.Until.IsZero() && !w.Until.After(now)
	var remainSec int64
	if !w.Until.IsZero() {
		remainSec = int64(w.Until.Sub(now).Seconds())
	}
	out := dto{
		"kind":       w.Kind,
		"waiting_on": w.WaitingOn,
		"note":       w.Note,
		"expired":    expired,
		"woken":      !w.WokenAt.IsZero(),
	}
	if !w.Until.IsZero() {
		out["until"] = w.Until.Format(time.RFC3339)
		out["remain_sec"] = remainSec
	}
	return out
}

// checkWaits quietly checks expired Wait/Watch gates during heartbeat ticks, routing due items into the review queue and optionally waking the project's native direction lead.
func (o *op) checkWaits(p project) {
	if p.Status != "active" || len(p.Waits) == 0 {
		return
	}
	for nodeID, w := range p.Waits {
		if w.Until.IsZero() || w.Until.After(o.nowAt) || !w.WokenAt.IsZero() {
			continue
		}
		w.WokenAt = o.nowAt
		p.Waits[nodeID] = w
		title := nodeID
		if m := p.Agents[nodeID]; m != nil && m.Title != "" {
			title = m.Title
		} else if o.load() == nil {
			if t := o.findTodo(nodeID); t != nil {
				if graph.State(*t) == "已完成" {
					delete(p.Waits, nodeID)
					continue
				}
				title = t.Title
			}
		}
		desc := first(w.Note, w.WaitingOn, "延时复核窗口已到，请核对指标或外部回执")
		ref := "wait_due:" + nodeID + ":" + w.Until.Format("200601021504")
		o.propose(p, "check", "到期复核："+clip(title, 60), desc, ref, nodeID, "")
		if p.Settings.Autonomous && p.Settings.Leader != "" && p.Settings.LeaderAutoSupervise {
			_, _ = o.nudgeLeader(p, "", "等待门禁到期，请复核「"+clip(title, 40)+"」（"+clip(desc, 60)+"）", true)
		}
	}
}

// nodeEvidence fetches a high-signal delivery evidence card for a single node (PR, native conclusion, active decisions, latest attached agent output, and stage artifacts) for fast acceptance review.
func (o *op) nodeEvidence(p project, nodeID string) (dto, error) {
	t, err := o.node(p, nodeID)
	if err != nil {
		return nil, err
	}
	decisions := []dto{}
	if rows, err := o.c.Decisions(o, t.ID); err == nil {
		for _, d := range rows {
			if d.SupersededBy == "" {
				decisions = append(decisions, dto{"id": d.ID, "question": d.Question, "choice": d.Choice, "reason": d.Reason})
			}
		}
	}
	replies := []dto{}
	for _, a := range t.Agents {
		if !activeAgent(a) {
			continue
		}
		item := dto{"machine": a.MachineID, "session": a.SessionID, "title": first(a.Title, a.SessionID)}
		if text, err := o.c.Reply(o, a.MachineID, a.SessionID); err == nil {
			item["reply"] = clip(text, 1600)
		}
		replies = append(replies, item)
	}
	stage := []*store.Record{}
	for _, r := range p.Records {
		if r.Status == "active" && r.Node == t.ID {
			stage = append(stage, r)
		}
	}
	out := dto{
		"node":        t.ID,
		"title":       t.Title,
		"state":       graph.State(*t),
		"pr_url":      t.PRURL,
		"done_reason": t.DoneReason,
		"done_by":     t.DoneBy,
		"decisions":   decisions,
		"replies":     replies,
		"stage":       stage,
	}
	if w, ok := p.Waits[t.ID]; ok {
		out["wait"] = waitDTO(w, o.nowAt)
	}
	return out, nil
}

// acceptNode performs one-click operator acceptance: marks done, clears waits, optionally records the acceptance note, auto-relays downstream in autonomous mode, and syncs progress with the direction lead.
func (o *op) acceptNode(p project, a args) (string, error) {
	t, err := o.node(p, a["node"])
	if err != nil {
		return "", err
	}
	note := strings.TrimSpace(a["note"])
	if note != "" && (policy.Red(note) || policy.Scope(note)) {
		return "", o.block(p, "验收备注触发红灯："+clip(note, 60), store.Hash("accept", t.ID, note), t.ID)
	}
	delete(p.Waits, t.ID)
	if graph.State(*t) != "已完成" {
		if _, err := o.change(p, "done", args{"node": t.ID}); err != nil {
			return "", err
		}
	}
	if note != "" {
		_, _ = o.record(p, "record", args{
			"column":      "stage",
			"node":        t.ID,
			"title":       "指挥官验收结论",
			"content":     note,
			"source_type": "manual",
		})
	}
	// Automatically close pending review/launch proposals targeting this node to keep the review queue clean.
	for _, q := range p.Pending {
		if q.Node == t.ID && q.Status == "pending" && (q.Kind == "check" || q.Kind == "launch") {
			q.Status = "accepted"
		}
	}
	adv := emptyAdvanceReport()
	if a["advance"] != "false" && p.Status == "active" && p.Settings.Autonomous {
		adv, _ = o.advanceReady(p, a["allow_yellow"] == "true", a["machine"], a["launcher"], a["mode"])
	}
	if p.Settings.Leader != "" {
		_, _ = o.syncLeaderProgress(p)
	}
	return toJSON(dto{"node": t.ID, "accepted": true, "advance": adv}), nil
}

// rejectNode returns a node for rework with an operator note: reopens the node, records the rejection feedback, sends it directly to the running agent in place when available, or wakes the project direction lead if no session exists.
func (o *op) rejectNode(p project, a args) (string, error) {
	t, err := o.node(p, a["node"])
	if err != nil {
		return "", err
	}
	feedback := strings.TrimSpace(a["feedback"])
	if feedback == "" {
		return "", errors.New("打回重做请填写简短批注意见")
	}
	if len([]rune(feedback)) > 2000 {
		return "", errors.New("打回批注过长（最多 2000 字）")
	}
	if policy.Red(feedback) || policy.Scope(feedback) || o.level(p, t.ID) == "red" {
		return "", o.block(p, "打回批注触发红灯："+clip(feedback, 60), store.Hash("reject", t.ID, feedback), t.ID)
	}
	delete(p.Waits, t.ID)
	if graph.State(*t) == "已完成" {
		if _, err := o.change(p, "reopen", args{"node": t.ID}); err != nil {
			return "", err
		}
	}
	_, _ = o.record(p, "record", args{
		"column":      "stage",
		"node":        t.ID,
		"title":       "指挥官验收打回",
		"content":     feedback,
		"source_type": "manual",
	})

	routedTo := "recorded"
	var target ext.TodoAgent
	for _, ag := range t.Agents {
		if activeAgent(ag) {
			target = ag
			break
		}
	}
	if target.SessionID != "" {
		msg := fmt.Sprintf("【指挥官验收打回 · 原位返工】节点「%s」（%s）\n打回批注：%s\n请按上述批注直接修正并补齐验证证据。", t.Title, t.ID, feedback)
		msgID := "ph-rej-" + store.Hash("reject", t.ID, target.SessionID, feedback, o.nowAt.Unix()/60)[:22]
		if err := o.c.SendMessage(o, target.MachineID, target.SessionID, msg, msgID); err == nil {
			routedTo = "agent:" + target.MachineID + "/" + target.SessionID
		}
	} else if p.Settings.Leader != "" {
		prompt := fmt.Sprintf("节点「%s」（%s）已被指挥官验收打回，批注：%s。请安排返工并在修复验证后汇报。", t.Title, t.ID, feedback)
		if _, err := o.nudgeLeader(p, prompt, "指挥官验收打回返工", false); err == nil {
			routedTo = "leader:" + p.Settings.Leader
		}
	}
	return toJSON(dto{"node": t.ID, "rejected": true, "routed_to": routedTo}), nil
}
