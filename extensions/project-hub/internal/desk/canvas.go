package desk

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/policy"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

// saveLayout persists manually dragged node coordinates; reset=true clears custom coordinates to restore automatic layered layout.
func (o *op) saveLayout(p project, a args) (string, error) {
	if a["reset"] == "true" {
		p.Layout = nil
		return "reset", nil
	}
	raw := strings.TrimSpace(a["positions"])
	if raw == "" {
		return "", errors.New("缺少画布坐标数据")
	}
	var pts map[string]store.Point
	if err := json.Unmarshal([]byte(raw), &pts); err != nil {
		return "", errors.New("画布坐标格式无效")
	}
	if len(pts) > 500 {
		return "", errors.New("单次保存坐标数量超限")
	}
	if p.Layout == nil {
		p.Layout = map[string]store.Point{}
	}
	updated := 0
	for id, pt := range pts {
		isLegacyNode := o.state.NodeProject[id] == p.ID
		isAgentNode := strings.Contains(id, "/") && len(id) <= 200
		if !isLegacyNode && !isAgentNode {
			continue
		}
		if math.IsNaN(pt.X) || math.IsInf(pt.X, 0) || math.IsNaN(pt.Y) || math.IsInf(pt.Y, 0) {
			return "", errors.New("画布坐标数值无效")
		}
		if pt.X < -40000 || pt.X > 40000 || pt.Y < -40000 || pt.Y > 40000 {
			return "", errors.New("画布坐标超出范围")
		}
		p.Layout[id] = store.Point{X: math.Round(pt.X), Y: math.Round(pt.Y)}
		updated++
	}
	if updated == 0 {
		return "", errors.New("没有可更新的本项目节点坐标")
	}
	return "saved", nil
}

// linkNodes creates a native after dependency between two nodes in the same project via canvas ports, checking for cycles and assigning tracks as needed.
func (o *op) linkNodes(p project, a args) (string, error) {
	from := strings.TrimSpace(a["from"])
	to := strings.TrimSpace(a["to"])
	if from == "" || to == "" {
		return "", errors.New("请指定起点和终点节点")
	}
	if from == to {
		return "", errors.New("不能连接节点自身")
	}
	if err := o.load(); err != nil {
		return "", err
	}
	o.includeParents(p.ID)
	src := o.findTodo(from)
	dst := o.findTodo(to)
	if src == nil || dst == nil || o.state.NodeProject[from] != p.ID || o.state.NodeProject[to] != p.ID {
		return "", errors.New("只能连接当前项目内的节点")
	}
	if slices.Contains(dst.After, from) {
		return to, nil
	}
	next := *dst
	next.After = append(slices.Clone(dst.After), from)

	// Run strict cycle detection first.
	if err := graph.NewIndex(o.ts).Check(o.state.NodeProject, p.ID, next); err != nil {
		return "", err
	}

	// Handle track membership smartly: prefer the same track, attach a standalone node to the tracked side, promote two standalone nodes to a new track, and prompt clearly on unmerged cross-track links.
	srcTrack := p.Membership[from]
	dstTrack := p.Membership[to]
	targetTrack := ""
	if srcTrack != "" && dstTrack != "" && srcTrack != dstTrack {
		if a["merge"] != "true" {
			return "", errors.New("两节点分属不同主线，请先调整主线后再连接")
		}
		targetTrack = srcTrack
	} else {
		targetTrack = first(srcTrack, dstTrack)
	}

	planned := *p.Project
	planned.Tracks = slices.Clone(p.Tracks)
	planned.Membership = map[string]string{}
	for k, v := range p.Membership {
		planned.Membership[k] = v
	}
	if srcTrack != "" && dstTrack != "" && srcTrack != dstTrack && a["merge"] == "true" {
		// Merge the entire target track into the source track to avoid cross-track conflicts.
		for nid, tid := range planned.Membership {
			if tid == dstTrack {
				planned.Membership[nid] = srcTrack
			}
		}
	}
	tr, ids, err := graph.Plan(&planned, o.state.NodeProject, next, o.ts, targetTrack, false)
	if err != nil {
		return "", err
	}

	after := next.After
	if _, err := o.patch(to, ext.UpdateTodoRequest{After: &after}); err != nil {
		return "", err
	}
	if srcTrack != "" && dstTrack != "" && srcTrack != dstTrack && a["merge"] == "true" {
		for nid, tid := range p.Membership {
			if tid == dstTrack {
				p.Membership[nid] = srcTrack
			}
		}
	}
	graph.Apply(p.Project, tr, ids)
	return to, nil
}

// unlinkNodes removes an after or part_of dependency between two nodes in the same project on the canvas.
func (o *op) unlinkNodes(p project, a args) (string, error) {
	from := strings.TrimSpace(a["from"])
	to := strings.TrimSpace(a["to"])
	kind := strings.TrimSpace(a["kind"])
	if from == "" || to == "" {
		return "", errors.New("请指定要断开的起点和终点")
	}
	if err := o.load(); err != nil {
		return "", err
	}
	dst := o.findTodo(to)
	if dst == nil || o.state.NodeProject[to] != p.ID || o.state.NodeProject[from] != p.ID {
		return "", errors.New("只能断开当前项目内的依赖")
	}
	var u ext.UpdateTodoRequest
	if kind == "part_of" {
		if dst.PartOf != from {
			return to, nil
		}
		empty := ""
		u.PartOf = &empty
	} else {
		if !slices.Contains(dst.After, from) {
			return to, nil
		}
		after := slices.DeleteFunc(slices.Clone(dst.After), func(id string) bool { return id == from })
		u.After = &after
	}
	if _, err := o.patch(to, u); err != nil {
		return "", err
	}
	return to, nil
}

// sendAgent sends a follow-up instruction to an active Agent session attached to a node, enforced by red-light policy checks.
func (o *op) sendAgent(p project, a args) (string, error) {
	t, err := o.node(p, a["node"])
	if err != nil {
		return "", err
	}
	machine := strings.TrimSpace(a["machine"])
	session := strings.TrimSpace(a["session"])
	text := strings.TrimSpace(a["text"])
	if text == "" {
		return "", errors.New("指令内容不能为空")
	}
	if len([]rune(text)) > 4000 {
		return "", errors.New("指令内容过长（最多 4000 字）")
	}
	if machine == "" || session == "" {
		// When unspecified, auto-select the node's sole active attached session.
		var active []ext.TodoAgent
		for _, ag := range t.Agents {
			if activeAgent(ag) {
				active = append(active, ag)
			}
		}
		if len(active) == 1 {
			machine, session = active[0].MachineID, active[0].SessionID
		} else if len(active) == 0 {
			return "", errors.New("该节点尚未挂接活跃会话")
		} else {
			return "", errors.New("该节点挂接了多个会话，请指定具体机器与会话")
		}
	}
	if !bound(*t, machine, session) {
		return "", errors.New("仅能向本节点已挂接的会话发送指令")
	}
	if policy.Red(text) || policy.Scope(text) || o.level(p, t.ID) == "red" {
		return "", o.block(p, "向 Agent 发送敏感指令："+clip(text, 60), store.Hash("send", t.ID, session, text), t.ID)
	}
	msgID := first(strings.TrimSpace(a["msg_id"]), "ph-"+store.Hash("msg", t.ID, session, text, o.nowAt.Unix())[:24])
	if err := o.c.SendMessage(o, machine, session, text, msgID); err != nil {
		return "", err
	}
	return session, nil
}
