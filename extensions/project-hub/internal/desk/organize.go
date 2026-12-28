package desk

import (
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

func checkOrganize(a args) error {
	for k, v := range a {
		if !slices.Contains([]string{"action", "project", "node", "proposal", "track", "track_name", "after", "parent"}, k) {
			return errors.New("未知整理参数")
		}
		if v != "" && strings.TrimSpace(v) == "" {
			return errors.New("参数不能只包含空白")
		}
	}
	if a["track"] != "" && a["track_name"] != "" {
		return errors.New("主线 ID 和名称只能指定一种")
	}
	if strings.ContainsAny(a["parent"], ",，\n") || a["after"] != "" && len(split(a["after"])) == 0 {
		return errors.New("请检查父项或前驱 ID")
	}
	switch a["action"] {
	case "approve":
		if a["proposal"] == "" || a["node"] != "" {
			return errors.New("只可指定一条待归类建议")
		}
	case "move", "adopt":
		if a["project"] == "" || len(split(a["node"])) == 0 || a["proposal"] != "" {
			return errors.New("请指定工作台项目和待办 ID")
		}
		if a["action"] == "move" && first(a["track"], a["track_name"]) == "" {
			return errors.New("移动需指定目标主线")
		}
	default:
		return errors.New("无效整理动作")
	}
	return nil
}

// Resolve track names only on the shadow profile so a later validation failure never leaves empty tracks behind.
func namedTrack(p *store.Project, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("主线名称不能为空")
	}
	id := ""
	for _, tr := range p.Tracks {
		if strings.EqualFold(strings.TrimSpace(tr.Name), name) {
			if id != "" {
				return "", errors.New("存在同名主线，请改用主线 ID")
			}
			id = tr.ID
		}
	}
	if id == "" {
		id = store.ID()
		p.Tracks = append(slices.Clone(p.Tracks), store.Track{ID: id, Name: name})
	}
	return id, nil
}

func (o *op) classification(id string) (*store.Proposal, string, error) {
	for pid, p := range o.state.Projects {
		for _, q := range p.Pending {
			if q.ID == id && q.Status == "pending" && q.Kind == "classify" && q.Node != "" {
				return q, pid, nil
			}
		}
	}
	return nil, "", errors.New("归类建议已处理或不存在")
}

func (o *op) organize(a args) (string, error) {
	pid, ids := a["project"], split(a["node"])
	var proposal *store.Proposal
	if a["action"] == "approve" {
		q, source, err := o.classification(a["proposal"])
		if err != nil {
			return "", err
		}
		proposal, pid, ids = q, first(pid, source), []string{q.Node}
	}
	p, err := o.profile(pid)
	if err != nil {
		return "", err
	}
	if err = o.load(); err != nil {
		return "", err
	}
	o.includeHistory(ids...)
	o.includeHistory(append(split(a["after"]), a["parent"])...)
	for _, id := range ids {
		if t := graph.Find(o.ts, id); t != nil {
			o.includeHistory(graph.Parents(*t)...)
		}
	}
	// Run cycle and cross-track checks on the final batch snapshot first, including reverse-ordered predecessors and co-moved linked nodes.
	staged := *p.Project
	staged.Membership = maps.Clone(p.Membership)
	staged.Tracks = slices.Clone(p.Tracks)
	owner := maps.Clone(o.state.NodeProject)
	todos := slices.Clone(o.ts)
	index := graph.NewIndex(todos)
	track := a["track"]
	if a["track_name"] != "" {
		track, err = namedTrack(&staged, a["track_name"])
		if err != nil {
			return "", err
		}
	}
	updates := map[string]ext.UpdateTodoRequest{}
	for _, id := range ids {
		t := index[id]
		if t == nil {
			return "", errors.New("未找到待办")
		}
		if a["action"] == "move" {
			if owner[id] != pid {
				return "", errors.New("节点不属于当前项目")
			}
		} else if owner[id] != "" || graph.State(*t) == "已完成" {
			return "", errors.New("只可收编未归属的开放待办")
		}
		owner[id] = pid
		if track != "" {
			staged.Membership[id] = track
		}
		var u ext.UpdateTodoRequest
		if v, ok := a["after"]; ok {
			t.After = append([]string{}, split(v)...)
			u.After = &t.After
		}
		if v, ok := a["parent"]; ok {
			t.PartOf = v
			u.PartOf = &t.PartOf
		}
		updates[id] = u
	}
	for _, id := range ids {
		tr, members, e := graph.Plan(&staged, owner, *index[id], todos, track, track != "")
		if e != nil {
			return "", e
		}
		graph.Apply(&staged, tr, members)
	}
	// Hub has no cross-todo transactions; pre-validate before writing explicitly requested dependencies and never retry uncertain remote outcomes.
	for _, id := range ids {
		if u := updates[id]; u != (ext.UpdateTodoRequest{}) {
			if _, e := o.patch(id, u); e != nil {
				return "", errors.New("原生依赖可能部分写入，未提交本地归类，请刷新核对")
			}
		}
	}
	p.Tracks, p.Membership = staged.Tracks, staged.Membership
	membership := args{}
	for _, id := range ids {
		if a["action"] != "move" {
			o.adopted(p, id)
		}
		membership[id] = p.Membership[id]
	}
	if proposal != nil {
		proposal.Status = "accepted"
	}
	return toJSON(dto{"project": pid, "membership": membership}), nil
}
