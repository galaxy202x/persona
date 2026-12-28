package desk

import (
	"encoding/json"
	"errors"
	"strings"
)

// Display relationships update only canvas metadata of existing sessions; do not dispatch batches to general team instructions or relay pipelines.
func parseBindings(a args) ([]args, error) {
	for k := range a {
		if k != "project" && k != "action" && k != "items" {
			return nil, errors.New("画布绑定仅接受 project 和 items")
		}
	}
	var rows []json.RawMessage
	if json.Unmarshal([]byte(a["items"]), &rows) != nil || len(rows) == 0 || len(rows) > 32 {
		return nil, errors.New("items 需为 1–32 项已有会话的 JSON 数组")
	}
	bindings := make([]args, 0, len(rows))
	seen := map[string]bool{}
	for _, row := range rows {
		item, err := bundleArgs(row, 4096)
		if err != nil {
			return nil, err
		}
		for k, v := range item {
			switch k {
			case "machine", "session", "title", "parent_key", "strength", "relation", "label", "basis":
				item[k] = strings.TrimSpace(v)
			default:
				return nil, errors.New("画布绑定不支持字段：" + k)
			}
		}
		key := agentKey(item["machine"], item["session"])
		if key == "" || isPlannedKey(key) || strings.Contains(item["machine"], "/") || seen[key] {
			return nil, errors.New("请提供不重复的已有会话 machine 和 session")
		}
		if parent := item["parent_key"]; parent != "" {
			m, _, _ := parseAgentKey(parent)
			if m == "" || parent == key {
				return nil, errors.New("父节点应是另一已有会话的 machine/session")
			}
		}
		seen[key] = true
		bindings = append(bindings, item)
	}
	return bindings, nil
}

func (o *op) bindAgents(p project, a args) (string, error) {
	items, err := parseBindings(a)
	if err != nil {
		return "", err
	}
	keys, err := o.pinSessions(p, items)
	if err != nil {
		return "", err
	}
	return toJSON(dto{"project": p.ID, "agents": keys}), nil
}

func (o *op) pinSessions(p project, items []args) ([]string, error) {
	// Validate the merged parent-child chain first so a mid-batch failure does not leave partial bindings behind.
	parents := map[string]string{}
	for key, m := range p.Agents {
		if m != nil {
			parents[key] = m.ParentKey
		}
	}
	keys := make([]string, 0, len(items))
	for _, item := range items {
		key := agentKey(item["machine"], item["session"])
		keys = append(keys, key)
		if parent, ok := item["parent_key"]; ok {
			parents[key] = strings.TrimSpace(parent)
		}
	}
	for _, key := range keys {
		seen := map[string]bool{}
		for k := key; k != ""; k = parents[k] {
			if seen[k] {
				return nil, errors.New("父子关系不能成环")
			}
			seen[k] = true
		}
	}
	for _, item := range items {
		o.pinSession(p, item)
	}
	return keys, nil
}
