package desk

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/policy"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

type LeaderProgressDTO struct {
	Reached  string    `json:"reached,omitempty"`
	Doing    string    `json:"doing,omitempty"`
	NeedsYou string    `json:"needs_you,omitempty"`
	Links    []string  `json:"links"`
	At       time.Time `json:"at,omitempty"`
}

type LeaderStatus struct {
	Bound         bool               `json:"bound"`
	ID            string             `json:"id,omitempty"`
	Title         string             `json:"title,omitempty"`
	Project       string             `json:"project,omitempty"`
	External      bool               `json:"external,omitempty"`
	Ended         bool               `json:"ended,omitempty"`
	Machine       string             `json:"machine,omitempty"`
	Session       string             `json:"session,omitempty"`
	SessionState  string             `json:"session_state,omitempty"`
	DirectPath    string             `json:"direct_path,omitempty"`
	AutoSupervise bool               `json:"auto_supervise"`
	CanNudge      bool               `json:"can_nudge"`
	Progress      *LeaderProgressDTO `json:"progress"`
}

// leaderDirectPath returns the native Persona leader chat path /persona/<leader_or_session_id>, never the invalid /sessions path.
func leaderDirectPath(leaderID, sessionID string) string {
	convID := strings.TrimSpace(first(sessionID, leaderID))
	if convID == "" || strings.ContainsAny(convID, "/\\\r\n\x00") {
		return ""
	}
	return "/persona/" + url.PathEscape(convID)
}

// resolveLeaderTarget resolves the chat-capable (machine, session) target for a project's bound native direction leader.
func (o *op) resolveLeaderTarget(p project) (leader *ext.Leader, machine, session string) {
	id := strings.TrimSpace(p.Settings.Leader)
	if id == "" {
		return nil, strings.TrimSpace(p.Settings.LeaderMachine), strings.TrimSpace(p.Settings.LeaderSession)
	}
	if ls, err := o.leaders(); err == nil {
		for i := range ls {
			if ls[i].ID == id {
				leader = &ls[i]
				break
			}
		}
	}
	machine = strings.TrimSpace(p.Settings.LeaderMachine)
	session = strings.TrimSpace(p.Settings.LeaderSession)
	if leader != nil {
		if leader.MachineID != "" {
			machine = leader.MachineID
		}
		if leader.SessionID != "" {
			session = leader.SessionID
		} else if !leader.External && session == "" {
			// A chat-based native direction leader's ID is its session ID on the assistant machine.
			session = leader.ID
		}
	}
	if session != "" && machine == "" {
		if av, err := o.assistant(); err == nil {
			machine = first(av.MachineID, av.MainMachineID)
		}
	}
	return leader, machine, session
}

// leaderStatus aggregates the full live status of the project's native direction leader for the frontend top bar and oversight panel.
func (o *op) leaderStatus(p project, cat Catalog) LeaderStatus {
	st := LeaderStatus{
		ID:            p.Settings.Leader,
		AutoSupervise: p.Settings.LeaderAutoSupervise,
	}
	leader, machine, session := o.resolveLeaderTarget(p)
	st.Machine = machine
	st.Session = session
	st.Bound = st.ID != "" || (machine != "" && session != "")
	if leader != nil {
		st.Title = first(leader.Title, leader.Name, leader.ID)
		st.Project = leader.Project
		st.External = leader.External
		st.Ended = leader.Ended
		if leader.Progress != nil {
			st.Progress = &LeaderProgressDTO{
				Reached:  leader.Progress.Reached,
				Doing:    leader.Progress.Doing,
				NeedsYou: leader.Progress.NeedsYou,
				Links:    nonNil(leader.Progress.Links),
				At:       leader.Progress.At,
			}
		}
	} else if st.ID != "" {
		st.Title = st.ID
	} else if st.Session != "" {
		st.Title = p.Name + " · 专属督办主管"
	}
	if machine != "" && session != "" {
		for _, s := range cat.Sessions {
			if s.Machine == machine && s.Session == session {
				st.SessionState = s.State
				if st.Title == "" || st.Title == st.ID {
					st.Title = first(s.Title, st.Title)
				}
				break
			}
		}
	}
	st.CanNudge = !st.Ended && machine != "" && session != ""
	if st.Bound {
		st.DirectPath = leaderDirectPath(st.ID, st.Session)
	}
	return st
}

// LeaderMessage represents a single message inside the leader chat drawer.
type LeaderMessage struct {
	Role string `json:"role"`
	Kind string `json:"kind"`
	Text string `json:"text"`
	At   string `json:"at,omitempty"`
}

// leaderConversation performs a read-only fetch of the project's bound leader session, recent turns, latest progress, and direct path (reusing only agents.read / leaders.read).
func (o *op) leaderConversation(p project, a args) (dto, error) {
	cat := o.summaryCatalog()
	st := o.leaderStatus(p, cat)
	turns := 8
	if raw := strings.TrimSpace(a["turns"]); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			turns = min(20, n)
		}
	}
	msgs := []LeaderMessage{}
	degradedNote := ""
	if st.Bound && st.Machine != "" && st.Session != "" {
		items, err := o.c.Transcript(o, st.Machine, st.Session, turns)
		if err == nil && len(items) > 0 {
			if len(items) > 24 {
				items = items[len(items)-24:]
			}
			for _, it := range items {
				msgs = append(msgs, LeaderMessage{
					Role: it.Role,
					Kind: first(it.Kind, "text"),
					Text: clip(it.Text, 2400),
					At:   it.At,
				})
			}
		} else {
			if reply, rErr := o.c.Reply(o, st.Machine, st.Session); rErr == nil && strings.TrimSpace(reply) != "" {
				msgs = append(msgs, LeaderMessage{
					Role: "assistant",
					Kind: "text",
					Text: clip(strings.TrimSpace(reply), 2400),
				})
			} else if err != nil {
				degradedNote = "暂未能读取历史消息，可直接发消息给主管或在 Persona 左侧边栏打开主管对话。"
			}
		}
	}
	return dto{
		"project":       dto{"id": p.ID, "name": p.Name},
		"leader":        st,
		"messages":      msgs,
		"direct_path":   st.DirectPath,
		"open_hint":     "可在 Persona 左侧边栏打开主管对话，或点击顶栏切换至标准视图直达。",
		"fetched_at":    o.nowAt.Format(time.RFC3339),
		"degraded_note": degradedNote,
	}, nil
}

// leaderBrief generates a dense, structured appointment charter or oversight status brief for the project direction leader.
func (o *op) leaderBrief(p project, customPrompt, reason string, isInit bool) string {
	_ = o.load()
	var running, blocked, ready, doneTitles []string
	doneMap := map[string]bool{}
	for _, t := range o.ts {
		doneMap[t.ID] = graph.State(t) == "已完成"
	}
	for _, t := range o.ts {
		if o.state.NodeProject[t.ID] != p.ID {
			continue
		}
		st := graph.State(t)
		switch st {
		case "已完成":
			doneTitles = append(doneTitles, t.Title)
		case "已阻塞", "等你拍板":
			blocked = append(blocked, fmt.Sprintf("- [%s] %s（%s）", t.ID, t.Title, st))
		default:
			hasAg := false
			for _, a := range t.Agents {
				if activeAgent(a) {
					hasAg = true
					running = append(running, fmt.Sprintf("- [%s] %s（@%s/%s）", t.ID, t.Title, a.MachineID, a.SessionID))
					break
				}
			}
			if !hasAg {
				ok := len(t.PrerequisiteBlockers) == 0
				for _, prev := range t.After {
					if !doneMap[prev] {
						ok = false
						break
					}
				}
				if ok {
					ready = append(ready, fmt.Sprintf("- [%s] %s", t.ID, t.Title))
				}
			}
		}
	}
	var pendingLines []string
	for _, q := range p.Pending {
		if q.Status == "pending" {
			pendingLines = append(pendingLines, fmt.Sprintf("- [%s] %s：%s", q.Kind, q.Title, clip(q.Text, 80)))
		}
	}
	var records []string
	for _, r := range p.Records {
		if r.Status == "active" && r.Node == "" && r.Inject {
			records = append(records, fmt.Sprintf("- [%s] %s：%s", r.Column, r.Title, clip(r.Content, 100)))
		}
	}

	cat := o.catalog()
	tv := o.buildTeamView(p, cat)
	var b strings.Builder
	if isInit {
		fmt.Fprintf(&b, "你是项目「%s」（%s）的方向主管。用 projecthub_overview 查看原则、成果、指标和待拍板项。围绕目标推进，给出自验结果和证据。不得代批权限、越权或绕过红线。\n", p.Name, p.ID)
	} else {
		fmt.Fprintf(&b, "【项目工作台协调主管唤醒】项目「%s」（`%s`）", p.Name, p.ID)
		if reason != "" {
			fmt.Fprintf(&b, " · 触发原因：%s", reason)
		}
		b.WriteString("\n")
	}
	if p.Goal != "" {
		fmt.Fprintf(&b, "核心目标：%s\n", clip(p.Goal, 240))
	}
	if p.Settings.Redlines != "" {
		fmt.Fprintf(&b, "口径红线：%s\n", clip(p.Settings.Redlines, 240))
	}
	digest := o.digest(p, tv)
	fmt.Fprintf(&b, "近期成果 %d 项 · 推进中 %d 项 · 等你拍板 %d 项\n", len(digest.Outcomes), len(digest.ActiveThreads), digest.Metrics["needs_decision"])
	var teamActive, teamAlert []string
	for _, ag := range tv.Agents {
		if ag.Role == "coordinator" {
			continue
		}
		if ag.State == "needs_you" || ag.ReviewVerdict == "conflict" || len(ag.Anomalies) > 0 {
			teamAlert = append(teamAlert, fmt.Sprintf("- [%s] %s（%s%s）", ag.Key, ag.Title, ag.State, func() string {
				if len(ag.Anomalies) > 0 {
					return " · 告警:" + ag.Anomalies[0].Message
				}
				return ""
			}()))
		} else if ag.State == "working" || ag.State == "unread" {
			teamActive = append(teamActive, fmt.Sprintf("- [%s] %s（%s @%s）", ag.Key, ag.Title, ag.State, ag.Machine))
		}
	}
	if len(teamAlert) > 0 {
		b.WriteString("\n【需优先纠偏/互查分歧/空转告警】\n" + strings.Join(teamAlert[:min(8, len(teamAlert))], "\n") + "\n")
	}
	if len(teamActive) > 0 {
		b.WriteString("\n【当前活跃 Agent 团队】\n" + strings.Join(teamActive[:min(8, len(teamActive))], "\n") + "\n")
	}
	if len(blocked) > 0 {
		b.WriteString("\n【关联阻塞/待拍板项】\n" + strings.Join(blocked[:min(6, len(blocked))], "\n") + "\n")
	}
	if len(ready) > 0 {
		b.WriteString("\n【就绪待派】\n" + strings.Join(ready[:min(6, len(ready))], "\n") + "\n")
	}
	if len(running) > 0 && len(teamActive) == 0 {
		b.WriteString("\n【并行在跑 Agent】\n" + strings.Join(running[:min(6, len(running))], "\n") + "\n")
	}
	if len(pendingLines) > 0 {
		b.WriteString("\n【等你拍板】\n" + strings.Join(pendingLines[:min(6, len(pendingLines))], "\n") + "\n")
	}
	if isInit && len(records) > 0 {
		b.WriteString("\n【核心常驻沉淀】\n" + strings.Join(records[:min(8, len(records))], "\n") + "\n")
	}
	if strings.TrimSpace(customPrompt) != "" {
		fmt.Fprintf(&b, "\n【本次要求】\n%s\n", strings.TrimSpace(customPrompt))
	} else {
		b.WriteString("\n请按项目原则推进，汇总成果、验证证据与需要用户决策的事项。\n")
	}
	return clip(b.String(), 6000)
}

// spawnLeader starts a dedicated Persona assistant side session for the current project and registers it as a native Persona direction leader.
func (o *op) spawnLeader(p project, a args) (string, error) {
	if p.Status != "active" {
		return "", errors.New("仅活跃项目可启用方向主管")
	}
	if p.Settings.Leader != "" && a["force"] != "true" {
		if existing, _, _ := o.resolveLeaderTarget(p); existing != nil && !existing.Ended {
			return "", errors.New("本项目已绑定活跃方向主管，如需替换请勾选覆盖重建")
		}
	}
	title := first(strings.TrimSpace(a["title"]), p.Name+" · 方向主管")
	custom := strings.TrimSpace(a["prompt"])
	if custom != "" && (policy.Red(custom) || policy.Scope(custom)) {
		return "", o.block(p, "方向主管初始指示触发红灯："+clip(custom, 60), store.Hash("spawn_leader", p.ID, custom), "")
	}
	brief := o.leaderBrief(p, custom, "初始化项目方向主管", true)

	// 1. Launch a native Persona assistant side session from the same source as the main conversation.
	sess, err := o.c.StartAssistantConversation(o, hub.StartConversation{
		Prompt:      brief,
		Launcher:    strings.TrimSpace(a["launcher"]),
		ReportTasks: true,
	})
	if err != nil {
		return "", fmt.Errorf("启动原生方向主管对话失败：%w", err)
	}
	machine := sess.Machine
	if machine == "" {
		if av, e := o.assistant(); e == nil {
			machine = first(av.MachineID, av.MainMachineID)
		}
	}

	// 2. Register as a native Persona direction leader: prefer promoting the assistant side session to a chat direction, falling back to official SDK CreateDirection if unsupported.
	kbProj := ""
	if len(p.LinkedKBProjects) > 0 {
		kbProj = p.LinkedKBProjects[0]
	}
	var leaderID string
	var warning string
	if made, err := o.c.MakeDirection(o, sess.ID, kbProj, title); err == nil && made.ID != "" {
		leaderID = made.ID
	} else {
		created, cErr := o.c.CreateDirection(o, ext.CreateDirectionRequest{
			Name:      title,
			Project:   kbProj,
			MachineID: machine,
			SessionID: sess.ID,
		})
		if cErr == nil && created.ID != "" {
			leaderID = created.ID
		} else {
			warning = "已启动专属督办助理会话，但注册原生方向主管记录未完成（请核对 leaders.write 权限）"
		}
	}

	// 3. Pin the leader session in the Persona sidebar by default and pin the corresponding local workbench project.
	wantPin := a["pin"] != "false"
	pinned := false
	pinNote := ""
	if wantPin {
		p.Profile.Pinned = true
		if pinErr := o.c.PinAssistantConversation(o, sess.ID); pinErr == nil {
			pinned = true
			pinNote = "已自动在 Persona 侧边栏与工作台置顶"
		} else {
			var httpErr *ext.HubHTTPError
			if errors.As(pinErr, &httpErr) && (httpErr.StatusCode == 401 || httpErr.StatusCode == 403 || httpErr.StatusCode == 404 || httpErr.StatusCode == 405) {
				pinNote = "主管会话已建好，但 Persona 暂未向扩展放行自动置顶权限，请去左侧对话右键置顶"
			} else {
				pinNote = "主管会话已建好，自动置顶未完成，请去左侧对话右键置顶"
			}
		}
	} else {
		pinNote = "已按选项跳过自动置顶"
	}

	p.Settings.Leader = first(leaderID, sess.ID)
	p.Settings.LeaderMachine = machine
	p.Settings.LeaderSession = sess.ID
	if a["auto_supervise"] != "false" {
		p.Settings.LeaderAutoSupervise = true
	}
	p.Profile.UpdatedAt = o.nowAt
	o.cache.leaders.clear()

	return toJSON(dto{
		"leader":         p.Settings.Leader,
		"machine":        machine,
		"session":        sess.ID,
		"title":          title,
		"direct_path":    leaderDirectPath(p.Settings.Leader, sess.ID),
		"auto_supervise": p.Settings.LeaderAutoSupervise,
		"pinned":         pinned,
		"pin_note":       pinNote,
		"warning":        warning,
	}), nil
}

// nudgeLeader sends a live status brief and oversight prompt to the bound native direction leader session to trigger active coordination.
func (o *op) nudgeLeader(p project, prompt, reason string, auto bool) (string, error) {
	if p.Status != "active" {
		return "", errors.New("仅活跃项目支持唤醒方向主管")
	}
	if prompt != "" && (policy.Red(prompt) || policy.Scope(prompt)) {
		return "", o.block(p, "向方向主管发送敏感指令："+clip(prompt, 60), store.Hash("nudge_leader", p.ID, prompt), "")
	}
	if o.level(p, "") == "red" && auto {
		return "", errors.New("项目处于红灯模式，停止自动唤醒方向主管")
	}
	leader, machine, session := o.resolveLeaderTarget(p)
	if leader != nil && leader.Ended {
		return "", errors.New("所绑定的方向主管已结束，请重新绑定或创建")
	}
	if machine == "" || session == "" {
		return "", errors.New("当前项目尚未绑定可对话的原生方向主管会话，请先一键启用或绑定对话型主管")
	}
	if auto {
		// 10-minute per-project anti-spam cooldown deduplication.
		bucket := o.nowAt.Unix() / 600
		coolKey := fmt.Sprintf("leader_nudge:%s:%d", p.ID, bucket)
		if o.state.Receipts[coolKey] != "" {
			return "cooled", nil
		}
		o.state.Receipts[coolKey] = reason
	}
	brief := o.leaderBrief(p, prompt, reason, false)
	msgID := "ph-ld-" + store.Hash("nudge", p.ID, session, reason, prompt, o.nowAt.Unix()/60)[:22]
	if err := o.c.SendMessage(o, machine, session, brief, msgID); err != nil {
		return "", err
	}
	return toJSON(dto{"leader": p.Settings.Leader, "machine": machine, "session": session, "nudged": true}), nil
}

// syncLeaderProgress writes current workbench deliveries, running tasks, and red-light decisions back to the native Persona direction leader progress card.
func (o *op) syncLeaderProgress(p project) (string, error) {
	id := strings.TrimSpace(p.Settings.Leader)
	if id == "" {
		return "", errors.New("本项目尚未绑定原生方向主管")
	}
	if err := o.load(); err != nil {
		return "", err
	}
	var doneTitles, doingTitles, needTitles, links []string
	for _, t := range o.ts {
		if o.state.NodeProject[t.ID] != p.ID {
			continue
		}
		if t.PRURL != "" && !slices.Contains(links, t.PRURL) && len(links) < 5 {
			links = append(links, t.PRURL)
		}
		switch graph.State(t) {
		case "已完成":
			doneTitles = append(doneTitles, t.Title)
		case "等你拍板", "已阻塞":
			needTitles = append(needTitles, t.Title)
		default:
			doingTitles = append(doingTitles, t.Title)
		}
	}
	for _, q := range p.Pending {
		if q.Status == "pending" && (q.Kind == "red" || q.Kind == "launch" || q.Kind == "alarm") {
			needTitles = append(needTitles, q.Title)
		}
	}
	summarizeList := func(prefix string, items []string) string {
		if len(items) == 0 {
			return ""
		}
		shown := items[:min(4, len(items))]
		tail := ""
		if len(items) > 4 {
			tail = fmt.Sprintf(" 等 %d 项", len(items))
		}
		return clip(prefix+strings.Join(shown, "、")+tail, 280)
	}
	req := ext.DirectionProgressRequest{
		Reached:  summarizeList("已交付：", doneTitles),
		Doing:    summarizeList("推进中：", doingTitles),
		NeedsYou: summarizeList("待拍板：", needTitles),
		Links:    links,
	}
	if req.Reached == "" && req.Doing == "" && req.NeedsYou == "" {
		req.Doing = fmt.Sprintf("工作台项目「%s」已就绪，等待拆解任务。", p.Name)
	}
	updated, err := o.c.ReportDirectionProgress(o, id, req)
	if err != nil {
		return "", err
	}
	o.cache.leaders.clear()
	return toJSON(dto{"leader": updated.ID, "progress": updated.Progress}), nil
}
