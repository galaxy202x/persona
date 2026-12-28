package desk

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/policy"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

type advanceReport struct {
	Launched []string `json:"launched"`
	Proposed []string `json:"proposed"`
	Blocked  []string `json:"blocked"`
	Skipped  int      `json:"skipped"`
}

func emptyAdvanceReport() advanceReport {
	return advanceReport{Launched: []string{}, Proposed: []string{}, Blocked: []string{}}
}

// advanceReady scans all ready nodes in a project that have no unfinished predecessors and no active Agent attached, advancing them in batch per autonomy policy.
// allowYellow=true permits yellow-light write tasks only on explicit user click or user-approved assistant execution; background auto-relay always passes false.
func (o *op) advanceReady(p project, allowYellow bool, machine, launcher, mode string) (advanceReport, error) {
	rep := emptyAdvanceReport()
	if p.Status != "active" {
		return rep, errors.New("仅活跃项目支持推进就绪节点")
	}
	if err := o.load(); err != nil {
		return rep, err
	}
	o.includeParents(p.ID)
	for _, x := range o.ts {
		if o.state.NodeProject[x.ID] != p.ID || graph.State(x) != "进行中" {
			continue
		}
		// Nodes with an active Wait/Watch gate remain silent until cleared and do not auto-dispatch coding Agents.
		if _, waiting := p.Waits[x.ID]; waiting {
			rep.Skipped++
			continue
		}
		// Skip nodes that already have an active attached session to avoid duplicate dispatch.
		hasAgent := false
		for _, ag := range x.Agents {
			if ag.ReleasedAt == nil && ag.DismissedAt == nil {
				hasAgent = true
				break
			}
		}
		if hasAgent {
			rep.Skipped++
			continue
		}
		// Verify that all native predecessors are completed and meet acceptance requirements.
		ready := len(x.PrerequisiteBlockers) == 0
		for _, prevID := range x.After {
			prev := graph.Find(o.ts, prevID)
			if prev == nil || o.state.NodeProject[prev.ID] != p.ID || !accepted(*prev, x.RequireAcceptedAfter) {
				ready = false
				break
			}
		}
		if !ready {
			rep.Skipped++
			continue
		}
		ref := "ready:" + x.ID
		lvl := o.level(p, x.ID)
		light := policy.Light(lvl, x.Title, x.Notes)
		if light == "red" || policy.Scope(x.Title+x.Notes) {
			_ = o.block(p, x.Title, ref, x.ID)
			rep.Blocked = append(rep.Blocked, x.ID)
			continue
		}
		// Launch green-light tasks immediately; under yellow-light policy, auto-launch safe read-only tasks, and require allowYellow for write tasks or queue them for decision.
		safeAuto := light == "green" || (lvl == "yellow" && policy.SafeTask(x.Title) && strings.TrimSpace(x.Notes) == "")
		if safeAuto || allowYellow {
			launchArgs := args{"node": x.ID, "machine": machine, "launcher": launcher, "mode": first(mode, "plan")}
			if _, err := o.agent(p, "launch", launchArgs, !allowYellow); err != nil {
				o.propose(p, "launch", x.Title, "自动起工未完成，请核对机器配置后拍板："+err.Error(), ref, x.ID, "")
				rep.Proposed = append(rep.Proposed, x.ID)
				continue
			}
			o.state.Receipts["started:"+x.ID] = "ok"
			rep.Launched = append(rep.Launched, x.ID)
		} else {
			o.propose(p, "launch", x.Title, first(x.Notes, "前驱已就绪，等待指挥官一键拍板起工"), ref, x.ID, "")
			rep.Proposed = append(rep.Proposed, x.ID)
		}
	}
	return rep, nil
}

// ---------- Legacy todo action compatibility ----------

func checkDispatchArgs(a args) error {
	allowed := []string{"action", "project", "node", "machine", "launcher", "mode", "cwd", "session", "text", "kind", "until", "waiting_on", "note", "feedback", "advance", "allow_yellow"}
	for k, v := range a {
		if !slices.Contains(allowed, k) {
			return errors.New("未知调度参数：" + k)
		}
		if k != "text" && k != "feedback" && k != "note" && len([]rune(v)) > 500 {
			return errors.New("参数过长：" + k)
		}
	}
	if strings.TrimSpace(a["project"]) == "" {
		return errors.New("请指定工作台项目 ID")
	}
	switch a["action"] {
	case "launch":
		if len(split(a["node"])) == 0 {
			return errors.New("请指定要派发 Agent 的节点 ID（支持英文逗号分隔多个）")
		}
		if m := a["mode"]; m != "" && m != "plan" && m != "default" {
			return errors.New("mode 仅支持 plan 或 default")
		}
	case "attach", "detach", "interrupt":
		if strings.TrimSpace(a["node"]) == "" || strings.TrimSpace(a["machine"]) == "" || strings.TrimSpace(a["session"]) == "" {
			return errors.New("请指定 node、machine 与 session")
		}
	case "send":
		if strings.TrimSpace(a["node"]) == "" || strings.TrimSpace(a["text"]) == "" {
			return errors.New("发送指令需指定 node 和 text")
		}
	case "done", "reopen":
		if len(split(a["node"])) == 0 {
			return errors.New("请指定节点 ID")
		}
	case "wait", "unwait", "accept":
		if strings.TrimSpace(a["node"]) == "" {
			return errors.New("请指定目标节点 ID（node）")
		}
	case "reject":
		if strings.TrimSpace(a["node"]) == "" || strings.TrimSpace(a["feedback"]) == "" {
			return errors.New("打回重做需指定 node 和 feedback")
		}
	default:
		return errors.New("action 需为 launch/attach/send/detach/interrupt/done/reopen/wait/unwait/accept/reject")
	}
	return nil
}

func (o *op) dispatchTool(a args) (string, error) {
	if err := checkDispatchArgs(a); err != nil {
		return "", err
	}
	p, err := o.profile(a["project"])
	if err != nil {
		return "", err
	}
	switch a["action"] {
	case "launch":
		nodes := split(a["node"])
		if len(nodes) > 10 {
			return "", errors.New("单次批量派发最多 10 个节点")
		}
		launched := []dto{}
		failed := []dto{}
		for _, nid := range nodes {
			sid, e := o.agent(p, "launch", args{
				"node":     nid,
				"machine":  a["machine"],
				"launcher": a["launcher"],
				"mode":     first(a["mode"], "plan"),
				"cwd":      a["cwd"],
			}, false)
			if e != nil {
				failed = append(failed, dto{"node": nid, "error": e.Error()})
			} else {
				launched = append(launched, dto{"node": nid, "session": sid})
			}
		}
		if len(launched) == 0 && len(failed) > 0 {
			return "", errors.New(fmt.Sprint(failed[0]["error"]))
		}
		return toJSON(dto{"project": p.ID, "launched": launched, "failed": failed}), nil
	case "attach", "detach", "interrupt":
		sid, err := o.agent(p, a["action"], a, false)
		if err != nil {
			return "", err
		}
		return toJSON(dto{"project": p.ID, "node": a["node"], "session": sid, "action": a["action"]}), nil
	case "send":
		sid, err := o.sendAgent(p, a)
		if err != nil {
			return "", err
		}
		return toJSON(dto{"project": p.ID, "node": a["node"], "session": sid, "sent": true}), nil
	case "wait", "unwait":
		id, err := o.setWait(p, a)
		if err != nil {
			return "", err
		}
		return toJSON(dto{"project": p.ID, "node": id, "action": a["action"]}), nil
	case "accept":
		return o.acceptNode(p, a)
	case "reject":
		return o.rejectNode(p, a)
	case "done", "reopen":
		nodes := split(a["node"])
		updated := []string{}
		for _, nid := range nodes {
			if _, err := o.change(p, a["action"], args{"node": nid}); err != nil {
				return "", err
			}
			updated = append(updated, nid)
			if a["action"] == "done" && p.Settings.Autonomous {
				if t := o.findTodo(nid); t != nil {
					_ = o.advance(p, *t)
				}
			}
		}
		return toJSON(dto{"project": p.ID, "action": a["action"], "nodes": updated}), nil
	}
	return "", errors.New("不支持的调度操作")
}

// ---------- Legacy blueprint compatibility ----------

type blueprintNode struct {
	Key   string   `json:"key"`
	Title string   `json:"title"`
	Notes string   `json:"notes,omitempty"`
	After []string `json:"after,omitempty"`
	Due   string   `json:"due,omitempty"`
}

func parseBlueprint(raw string) ([]blueprintNode, error) {
	var nodes []blueprintNode
	if err := json.Unmarshal([]byte(raw), &nodes); err != nil {
		return nil, errors.New("plan 需为 JSON 数组，元素含 key/title/after/notes")
	}
	if len(nodes) == 0 || len(nodes) > 20 {
		return nil, errors.New("单次蓝图节点数量需在 1–20 之间")
	}
	seen := map[string]bool{}
	for i := range nodes {
		nodes[i].Key = strings.TrimSpace(nodes[i].Key)
		nodes[i].Title = strings.TrimSpace(nodes[i].Title)
		if nodes[i].Key == "" {
			nodes[i].Key = fmt.Sprintf("step%d", i+1)
		}
		if nodes[i].Title == "" {
			return nil, errors.New("蓝图节点标题不能为空：" + nodes[i].Key)
		}
		if seen[nodes[i].Key] {
			return nil, errors.New("蓝图节点 key 重复：" + nodes[i].Key)
		}
		seen[nodes[i].Key] = true
	}
	return nodes, nil
}

func topoSortBlueprint(nodes []blueprintNode) ([]blueprintNode, map[string]int, error) {
	byKey := map[string]blueprintNode{}
	for _, n := range nodes {
		byKey[n.Key] = n
	}
	state := map[string]int{} // 0=unvisited, 1=visiting, 2=done
	depth := map[string]int{}
	var order []blueprintNode
	var visit func(string) error
	visit = func(key string) error {
		switch state[key] {
		case 1:
			return errors.New("蓝图存在循环依赖：" + key)
		case 2:
			return nil
		}
		state[key] = 1
		n := byKey[key]
		d := 0
		for _, dep := range n.After {
			if _, internal := byKey[dep]; internal {
				if err := visit(dep); err != nil {
					return err
				}
				if depth[dep]+1 > d {
					d = depth[dep] + 1
				}
			}
		}
		depth[key] = d
		state[key] = 2
		order = append(order, n)
		return nil
	}
	for _, n := range nodes {
		if err := visit(n.Key); err != nil {
			return nil, nil, err
		}
	}
	return order, depth, nil
}

func checkBlueprintArgs(a args) error {
	allowed := []string{"project", "track", "track_name", "plan", "auto_launch", "machine", "launcher", "mode"}
	for k := range a {
		if !slices.Contains(allowed, k) {
			return errors.New("未知蓝图参数：" + k)
		}
	}
	if strings.TrimSpace(a["project"]) == "" {
		return errors.New("请指定工作台项目 ID")
	}
	if a["track"] != "" && a["track_name"] != "" {
		return errors.New("track 和 track_name 只能指定一种")
	}
	if v := a["auto_launch"]; v != "" && v != "true" && v != "false" {
		return errors.New("auto_launch 需为 true 或 false")
	}
	if m := a["mode"]; m != "" && m != "plan" && m != "default" {
		return errors.New("mode 仅支持 plan 或 default")
	}
	nodes, err := parseBlueprint(a["plan"])
	if err != nil {
		return err
	}
	_, _, err = topoSortBlueprint(nodes)
	return err
}

func (o *op) blueprintTool(a args) (string, error) {
	if err := checkBlueprintArgs(a); err != nil {
		return "", err
	}
	p, err := o.profile(a["project"])
	if err != nil {
		return "", err
	}
	if err := o.load(); err != nil {
		return "", err
	}
	nodes, err := parseBlueprint(a["plan"])
	if err != nil {
		return "", err
	}
	ordered, depths, err := topoSortBlueprint(nodes)
	if err != nil {
		return "", err
	}

	// Verify that externally referenced predecessors belong to the current project.
	internalKeys := map[string]bool{}
	for _, n := range ordered {
		internalKeys[n.Key] = true
	}
	for _, n := range ordered {
		for _, dep := range n.After {
			if internalKeys[dep] {
				continue
			}
			if o.state.NodeProject[dep] != p.ID {
				return "", errors.New("外部前驱不属于当前项目：" + dep)
			}
		}
	}

	// Resolve or create the target track.
	staged := *p.Project
	staged.Tracks = slices.Clone(p.Tracks)
	staged.Membership = maps.Clone(p.Membership)
	trackID := strings.TrimSpace(a["track"])
	if trackID != "" {
		if graph.Track(&staged, trackID) == nil {
			return "", errors.New("主线不存在")
		}
	} else if name := strings.TrimSpace(a["track_name"]); name != "" {
		trackID, err = namedTrack(&staged, name)
		if err != nil {
			return "", err
		}
		p.Tracks = staged.Tracks
	}

	// Create native todos and wire dependencies one by one in topological order.
	created := map[string]string{}
	createdOrder := []string{}
	for _, n := range ordered {
		var afterIDs []string
		for _, dep := range n.After {
			if id, ok := created[dep]; ok {
				afterIDs = append(afterIDs, id)
			} else {
				afterIDs = append(afterIDs, dep)
			}
		}
		req := args{
			"title": n.Title,
			"notes": n.Notes,
			"track": trackID,
			"after": strings.Join(afterIDs, ","),
		}
		if n.Due != "" {
			if strings.Contains(n.Due, "T") {
				req["due_at"] = n.Due
			} else {
				req["due"] = n.Due
			}
		}
		id, e := o.change(p, "create", req)
		if e != nil {
			return "", fmt.Errorf("创建节点 %s 失败：%w", n.Key, e)
		}
		created[n.Key] = id
		createdOrder = append(createdOrder, id)
	}

	// Assign clean initial layered canvas coordinates to the new nodes below the existing layout.
	if p.Layout == nil {
		p.Layout = map[string]store.Point{}
	}
	baseY := 40.0
	for _, pt := range p.Layout {
		if pt.Y+150 > baseY {
			baseY = pt.Y + 150
		}
	}
	colCounts := map[int]int{}
	for _, n := range ordered {
		d := depths[n.Key]
		row := colCounts[d]
		colCounts[d] = row + 1
		p.Layout[created[n.Key]] = store.Point{
			X: 40 + float64(d)*284,
			Y: baseY + float64(row)*132,
		}
	}

	launched := []dto{}
	if a["auto_launch"] == "true" {
		for _, n := range ordered {
			if len(n.After) > 0 {
				continue
			}
			nid := created[n.Key]
			sid, e := o.agent(p, "launch", args{
				"node":     nid,
				"machine":  a["machine"],
				"launcher": a["launcher"],
				"mode":     first(a["mode"], "plan"),
			}, false)
			if e == nil {
				launched = append(launched, dto{"key": n.Key, "node": nid, "session": sid})
			}
		}
	}
	return toJSON(dto{
		"project":  p.ID,
		"track":    trackID,
		"created":  created,
		"nodes":    createdOrder,
		"launched": launched,
	}), nil
}

// ---------- Direction leader and routine maintenance ----------

func checkAutopilotArgs(a args) error {
	allowed := []string{"action", "project", "autonomous", "policy", "machine", "launcher", "leader", "leader_auto_supervise", "redlines", "preset", "job", "title", "rule", "kind", "task", "alert", "prompt", "reason", "force", "auto_supervise"}
	for k, v := range a {
		if !slices.Contains(allowed, k) {
			return errors.New("未知自治参数：" + k)
		}
		if len([]rune(v)) > 2000 {
			return errors.New("参数过长：" + k)
		}
	}
	if strings.TrimSpace(a["project"]) == "" {
		return errors.New("请指定工作台项目 ID")
	}
	switch a["action"] {
	case "configure":
		if v := a["autonomous"]; v != "" && v != "true" && v != "false" {
			return errors.New("autonomous 需为 true 或 false")
		}
		if v := a["leader_auto_supervise"]; v != "" && v != "true" && v != "false" {
			return errors.New("leader_auto_supervise 需为 true 或 false")
		}
		if v := a["policy"]; v != "" && !policy.Valid(v) {
			return errors.New("policy 需为 green/yellow/red")
		}
	case "spawn_leader":
		if v := a["force"]; v != "" && v != "true" && v != "false" {
			return errors.New("force 需为 true 或 false")
		}
		if v := a["auto_supervise"]; v != "" && v != "true" && v != "false" {
			return errors.New("auto_supervise 需为 true 或 false")
		}
		if v := a["pin"]; v != "" && v != "true" && v != "false" {
			return errors.New("pin 需为 true 或 false")
		}
	case "nudge_leader", "sync_leader":
		// Requires only project (nudge_leader accepts optional prompt/reason).
	case "save_job":
		if err := presetDefaults(a); err != nil {
			return err
		}
		if strings.TrimSpace(a["title"]) == "" || strings.TrimSpace(a["rule"]) == "" {
			return errors.New("save_job 需指定 title 和 rule")
		}
	case "toggle_job", "run_job", "delete_job":
		if strings.TrimSpace(a["job"]) == "" {
			return errors.New("请指定定时任务 ID（job）")
		}
	default:
		return errors.New("action 需为 configure/spawn_leader/nudge_leader/sync_leader/save_job/toggle_job/run_job/delete_job")
	}
	return nil
}

func (o *op) autopilotTool(a args) (string, error) {
	if err := checkAutopilotArgs(a); err != nil {
		return "", err
	}
	p, err := o.profile(a["project"])
	if err != nil {
		return "", err
	}
	switch a["action"] {
	case "configure":
		patch := args{}
		for _, k := range []string{"autonomous", "policy", "machine", "launcher", "leader", "leader_auto_supervise", "redlines"} {
			if v, ok := a[k]; ok {
				patch[k] = v
			}
		}
		if err := o.settings(p, patch); err != nil {
			return "", err
		}
		return toJSON(dto{"project": p.ID, "settings": settingsDTO(p.Settings)}), nil
	case "spawn_leader":
		return o.spawnLeader(p, a)
	case "nudge_leader":
		return o.nudgeLeader(p, a["prompt"], first(a["reason"], "主对话督办调度"), false)
	case "sync_leader":
		return o.syncLeaderProgress(p)
	case "save_job":
		jobArgs := args{
			"preset":   a["preset"],
			"job":      a["job"],
			"title":    a["title"],
			"rule":     a["rule"],
			"kind":     first(a["kind"], "agent"),
			"task":     a["task"],
			"alert":    a["alert"],
			"machine":  a["machine"],
			"launcher": a["launcher"],
		}
		id, err := o.job(p, "job", jobArgs)
		if err != nil {
			return "", err
		}
		return toJSON(dto{"project": p.ID, "job": id}), nil
	case "toggle_job", "run_job", "delete_job":
		cmd := strings.TrimSuffix(a["action"], "_job")
		id, err := o.job(p, cmd, args{"job": a["job"]})
		if err != nil {
			return "", err
		}
		return toJSON(dto{"project": p.ID, "job": id, "action": a["action"]}), nil
	}
	return "", errors.New("不支持的自治操作")
}
