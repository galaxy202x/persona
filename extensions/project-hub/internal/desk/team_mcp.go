package desk

import (
	"errors"
	"slices"
	"strings"
)

func checkTeamArgs(a args) error {
	allowed := strings.Fields("action project agent machine title prompt launcher mode cwd parent_key topic text note feedback interaction approve kind until waiting_on items")
	for k, v := range a {
		if !slices.Contains(allowed, k) {
			return errors.New("未知团队参数：" + k)
		}
		if k != "prompt" && k != "text" && k != "feedback" && k != "note" && k != "items" && len([]rune(v)) > 600 {
			return errors.New("参数过长：" + k)
		}
	}
	if strings.TrimSpace(a["project"]) == "" {
		return errors.New("请指定工作台项目 ID")
	}
	switch a["action"] {
	case "bind_agents":
		_, err := parseBindings(a)
		return err
	case "remove_agent", "accept", "halt", "wait", "unwait":
		if strings.TrimSpace(a["agent"]) == "" {
			return errors.New("请指定目标 Agent Key（agent）")
		}
	case "launch_agent":
		if strings.TrimSpace(a["agent"]) == "" && strings.TrimSpace(a["title"]) == "" {
			return errors.New("请指定预设节点 agent 或新任务 title")
		}
	case "send":
		if strings.TrimSpace(a["agent"]) == "" || strings.TrimSpace(a["text"]) == "" {
			return errors.New("发送指令需指定 agent 和 text")
		}
	case "reject":
		if strings.TrimSpace(a["agent"]) == "" || strings.TrimSpace(a["feedback"]) == "" {
			return errors.New("打回返工需指定 agent 和 feedback")
		}
	case "resolve_interaction":
		if strings.TrimSpace(a["interaction"]) == "" {
			return errors.New("回复交互卡需指定 interaction ID")
		}
	default:
		return errors.New("不支持的团队操作")
	}
	return nil
}

// Describe only the current call; never mix display bindings with execution actions like launch or send on the same card.
func teamSummary(a args) string {
	switch a["action"] {
	case "bind_agents":
		return "批量收录已有会话，更新画布父子关系；不建接力、不发送消息、不启动或中断会话"
	case "launch_agent":
		return "启动项目会话"
	case "send":
		return "向 Agent 发送指令"
	case "halt":
		return "中断 Agent 并停用其待触发接力"
	case "accept":
		return "验收会话交付"
	case "reject":
		return "打回交付并发送返工反馈"
	case "resolve_interaction":
		return "回复 Agent 交互卡，不代批权限"
	default:
		return "变更项目团队：" + a["action"]
	}
}

func (o *op) teamTool(a args) (string, error) {
	p, err := o.profile(a["project"])
	if err != nil {
		return "", err
	}
	switch a["action"] {
	case "bind_agents":
		return o.bindAgents(p, a)
	case "remove_agent":
		id, err := o.removeAgentNode(p, a)
		if err != nil {
			return "", err
		}
		return toJSON(dto{"project": p.ID, "removed": id}), nil
	case "launch_agent":
		return o.launchTeamAgent(p, a)
	case "send":
		id, err := o.sendTeamAgent(p, a)
		if err != nil {
			return "", err
		}
		return toJSON(dto{"project": p.ID, "agent": id, "sent": true}), nil
	case "accept":
		return o.acceptAgent(p, a)
	case "reject":
		return o.rejectAgent(p, a)
	case "resolve_interaction":
		id, err := o.resolveInteraction(p, a)
		if err != nil {
			return "", err
		}
		return toJSON(dto{"project": p.ID, "interaction": id, "resolved": true}), nil
	case "halt":
		return o.haltAgent(p, a)
	case "wait", "unwait":
		id, err := o.saveAgentWait(p, a)
		if err != nil {
			return "", err
		}
		return toJSON(dto{"project": p.ID, "agent": id, "action": a["action"]}), nil
	}
	return "", errors.New("不支持的团队操作")
}
