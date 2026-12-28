package desk

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

func (d *Desk) Event(ctx context.Context, topic string, data json.RawMessage) error {
	switch topic {
	case "todo.changed", "todo.decision":
		d.cache.todos.clear()
		d.cache.history.clear()
	case "kb.changed":
		d.cache.kb.clear()
	case "leader.changed":
		d.cache.leaders.clear()
	}
	return d.with(ctx, true, func(o *op) error { e := o.event(topic, data); o.warn(e); return e })
}

func (d *Desk) Schedule(ctx context.Context, p wire.ScheduleRunParams) error {
	if p.Contribution.String() != "pulse" {
		return ext.NoContribution(p.Contribution.String())
	}
	return d.with(ctx, true, func(o *op) error {
		key := "schedule:" + p.Contribution.String()
		if p.Run == "" {
			return errors.New("缺少运行标识")
		}
		if o.state.Receipts[key] == p.Run {
			return nil
		}
		e := o.tick()
		if e == nil {
			o.state.Receipts[key] = p.Run
		}
		o.warn(e)
		return e
	})
}

var writes = map[string]string{
	"projecthub_kb_sync":   "反写原生知识库：目录及日志只追加，空旧目标或摘要只能解锁，解锁 pinned 会清空。请先核对差异与目标。",
	"projecthub_project":   "维护本地工作台项目与执行边界",
	"projecthub_record":    "写入或替代沉淀，默认随新会话注入",
	"projecthub_autopilot": "配置项目、方向主管或例行维护",
	"projecthub_team":      "变更项目团队",
}

func (d *Desk) Tool(ctx context.Context, method string, data json.RawMessage) (any, error) {
	var call wire.MCPToolDoParams
	if err := json.Unmarshal(data, &call); err != nil {
		return nil, ext.Unsupported("参数无效")
	}
	tool := call.Contribution.String()
	desc, write := writes[tool]
	if !write && !slices.Contains([]string{"projecthub_kb_preview", "projecthub_overview"}, tool) {
		return nil, ext.NoContribution(tool)
	}
	raw := json.RawMessage(call.Args)
	if tool == "projecthub_project" && len(raw) < 64<<10 {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) == nil {
			if rows := fields["targets"]; len(rows) > 0 && rows[0] == '[' {
				fields["targets"], _ = json.Marshal(string(rows))
				raw, _ = json.Marshal(fields)
			}
		}
	}
	a, err := bundleArgs(raw, 64<<10)
	if err != nil {
		return nil, err
	}
	if tool == "projecthub_kb_sync" {
		if a["project"] == "" {
			return nil, ext.Unsupported("请指定工作台项目")
		}
		switch a["action"] {
		case "apply":
			if a["target"] == "" || a["fields"] == "" || a["revision"] == "" {
				return nil, ext.Unsupported("请预览后指定目标、字段与版本")
			}
		case "undo":
			if a["history"] == "" || (a["mode"] != "restore" && a["mode"] != "unlock") {
				return nil, ext.Unsupported("请指定反写记录和撤回方式")
			}
		case "put_doc":
			if a["revision"] == "" || a["target"] != "" {
				return nil, ext.Unsupported("请先预览独立简报")
			}
		default:
			return nil, ext.Unsupported("无效反写操作")
		}
	}
	if tool == "projecthub_project" {
		if e := checkProjectArgs(a); e != nil {
			return nil, ext.Unsupported(e.Error())
		}
	}
	if tool == "projecthub_autopilot" {
		if e := checkAutopilotArgs(a); e != nil {
			return nil, ext.Unsupported(e.Error())
		}
	}
	if tool == "projecthub_team" {
		if e := checkTeamArgs(a); e != nil {
			return nil, ext.Unsupported(e.Error())
		}
		desc = teamSummary(a)
	}
	summary := desc + "：" + toJSON(a)
	if tool == "projecthub_project" && a["targets"] != "" && len([]rune(summary)) > 1950 {
		summary = projectApproval(desc, a)
	}
	if write && len([]rune(summary)) > 1950 {
		return nil, ext.Unsupported("参数过长，无法完整展示确认内容")
	}
	if method == "describe" && write {
		return wire.MCPToolDescribeResult{Summary: summary}, nil
	}
	if method != "do" && method != "call" && method != "describe" {
		return nil, ext.UnknownMethod(method)
	}
	if write && (method != "do" || call.RequestID == "") || !write && method != "call" {
		return nil, ext.Unsupported("请通过 Hub 的正确授权流程调用")
	}
	var result string
	err = d.with(ctx, write, func(o *op) error {
		if !write {
			r, e := o.readTool(tool, a)
			result = r
			return e
		}
		key := "request:" + call.RequestID.String()
		fingerprint := store.Hash(tool, a)
		if old := o.state.Receipts["args:"+key]; old != "" && old != fingerprint {
			return errors.New("请求标识已用于其他参数")
		}
		if prev := o.state.Receipts[key]; prev != "" {
			if prev == "pending" {
				return errors.New("请求已受理，结果请在原生现场核实")
			}
			result = prev
			return nil
		}
		o.state.Receipts["args:"+key] = fingerprint
		if e := o.claim(key); e != nil {
			return e
		}
		var e error
		switch tool {
		case "projecthub_kb_sync":
			cmd := map[string]string{"apply": "kb_writeback_apply", "undo": "kb_writeback_undo", "put_doc": "kb_put_doc"}[a["action"]]
			result, e = o.invoke(cmd, a)
		case "projecthub_project":
			result, e = o.projectAction(a)
		case "projecthub_autopilot":
			result, e = o.autopilotTool(a)
		case "projecthub_team":
			result, e = o.teamTool(a)
		case "projecthub_record":
			p, err := o.profile(a["project"])
			if err != nil {
				return err
			}
			a["source_type"] = "assistant"
			result, e = o.record(p, "record", a)
		default:
			return ext.NoContribution(tool)
		}
		if e == nil {
			o.state.Receipts[key] = result
		}
		return e
	})
	if err != nil {
		return nil, ext.Unsupported(publicError(err))
	}
	return wire.MCPToolCallResult{Text: result}, nil
}

// Convert nil slices to empty arrays only at the response boundary without mutating persisted state or revision hashes.
func nonNil[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

func responseProfile(p store.Profile) store.Profile {
	p.Dirs, p.Chats, p.People = nonNil(p.Dirs), nonNil(p.Chats), nonNil(p.People)
	p.Aliases, p.Keywords = nonNil(p.Aliases), nonNil(p.Keywords)
	p.LinkedKBProjects, p.ExternalRefs = nonNil(p.LinkedKBProjects), nonNil(p.ExternalRefs)
	return p
}

func responseSettings(s store.Settings) store.Settings {
	s.Repos, s.Contacts = nonNil(s.Repos), nonNil(s.Contacts)
	return s
}

func (o *op) previewData() (any, error) {
	plan, revision, e := o.preview()
	out := map[string]any{"plan": plan, "revision": revision, "open": o.openCount()}
	if len(o.profiles) == 0 {
		out["message"] = "先建工作台项目再归类，或恢复活跃项目"
	}
	return out, e
}

func (o *op) readTool(tool string, a args) (string, error) {
	switch tool {
	case "projecthub_kb_preview":
		out, e := o.query("kb_writeback_preview", a)
		return toJSON(out), e
	case "projecthub_overview":
		for k, v := range a {
			if k != "project" && (!slices.Contains([]string{"include_catalog", "include_history", "include_charter_body", "include_usage"}, k) || (v != "true" && v != "false")) {
				return "", errors.New("无效的总览参数")
			}
		}
		return o.overview(a)
	default:
		return "", ext.NoContribution(tool)
	}
}
