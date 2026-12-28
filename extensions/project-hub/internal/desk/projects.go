package desk

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/policy"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

var slug = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,79}$`)

const projectFields = "action project targets name goal note status category pinned dirs chats people aliases keywords linked_kb_projects external_refs repos leader leader_auto_supervise machine launcher policy redlines contacts locked autonomous " + charterFields

func checkProjectArgs(a args) error {
	targetOp := a["action"] == "save_target" || a["action"] == "delete_target"
	known := strings.Fields(projectFields)
	if targetOp {
		known = strings.Fields("action project target_id name baseline current target unit status command")
	}
	for key, v := range a {
		if !slices.Contains(known, key) || key != "targets" && len([]rune(v)) > 2000 {
			return errors.New("项目参数未知或过长")
		}
		if (key == "locked" || key == "autonomous" || key == "leader_auto_supervise" || key == "pinned") && v != "true" && v != "false" {
			return errors.New("开关需为 true 或 false")
		}
		if key == "category" && v != "" && v != "warroom" && v != "patrol" {
			return errors.New("项目分区仅支持 warroom（核心战役）、patrol（常态巡检）或留空")
		}
	}
	if raw, ok := a["targets"]; ok {
		if _, err := parseTargets(raw); err != nil {
			return err
		}
	}
	switch a["action"] {
	case "create":
		if strings.TrimSpace(a["name"]) == "" {
			return errors.New("请输入工作台项目名称")
		}
		if a["project"] != "" && !slug.MatchString(a["project"]) {
			return errors.New("项目 ID 需为字母或数字开头的 1–80 位英文、数字、下划线或连字符")
		}
	case "save_target", "delete_target":
		if a["project"] == "" {
			return errors.New("请指定项目")
		}
		if a["action"] == "delete_target" && (a["target_id"] == "" || len(a) != 3) {
			return errors.New("移除指标只接受项目和 target_id")
		}
		return checkTarget(a)
	case "update", "archive":
		if a["project"] == "" {
			return errors.New("请指定工作台项目 ID")
		}
		if a["action"] == "archive" && len(a) != 2 {
			return errors.New("归档只接受项目 ID")
		}
	default:
		return errors.New("无效的工作台项目动作")
	}
	return nil
}

func (o *op) projectAction(a args) (string, error) {
	if err := checkProjectArgs(a); err != nil {
		return "", err
	}
	id := a["project"]
	if a["action"] == "create" {
		if id == "" {
			id = store.ID()
		}
		if o.state.Projects[id] != nil {
			return "", errors.New("工作台项目 ID 已存在")
		}
		p := o.state.For(id)
		p.CreatedAt = o.nowAt
		if err := o.settings(project{p}, a); err != nil {
			delete(o.state.Projects, id)
			return "", err
		}
		return id, nil
	}
	p, err := o.profile(id)
	if err != nil {
		return "", err
	}
	if a["action"] == "save_target" || a["action"] == "delete_target" {
		return o.target(p, a)
	}
	if a["action"] == "archive" {
		a = args{"status": "archived"}
	}
	return id, o.settings(p, a)
}

func formatRefs(refs []store.ExternalRef) string {
	var lines []string
	for _, r := range refs {
		lines = append(lines, strings.TrimRight(strings.Join([]string{r.Kind, r.ID, r.URL, r.Label}, "|"), "|"))
	}
	return strings.Join(lines, "\n")
}

// UI and assistant share patch semantics: omitted fields are preserved, explicit empty values clear optional fields, and assignments happen atomically after all checks pass.
func (o *op) settings(p project, a args) error {
	if rev, ok := a["revision"]; ok && rev != store.Hash(p.Profile, p.Settings) {
		return errors.New("档案已变更，请刷新再编辑")
	}
	targets := p.Targets
	if raw, ok := a["targets"]; ok {
		rows, err := parseTargets(raw)
		if err != nil {
			return err
		}
		targets, err = o.upsertTargets(p.Targets, rows)
		if err != nil {
			return err
		}
	}
	next, s := p.Profile, p.Settings
	patchCharter(&next, a)
	for k, dst := range map[string]*string{"name": &next.Name, "goal": &next.Goal, "note": &next.Note, "status": &next.Status, "category": &next.Category, "machine": &s.Machine, "launcher": &s.Launcher, "leader": &s.Leader, "policy": &s.Policy, "redlines": &s.Redlines} {
		if v, ok := a[k]; ok {
			*dst = strings.TrimSpace(v)
		}
	}
	if v, ok := a["pinned"]; ok {
		next.Pinned = v == "true"
	}
	if next.Name == "" || len([]rune(next.Name)) > 160 {
		return errors.New("项目名称需为 1–160 字")
	}
	if !slices.Contains([]string{"active", "paused", "archived"}, next.Status) || !policy.Valid(s.Policy) {
		return errors.New("请选择有效状态和推进策略")
	}
	if s.Locked && (next.Goal != p.Goal || s.Redlines != p.Settings.Redlines) {
		return o.block(p, "变更锁定的目标或红线", store.Hash(a), "")
	}
	for k, dst := range map[string]*[]string{"dirs": &next.Dirs, "chats": &next.Chats, "people": &next.People, "aliases": &next.Aliases, "keywords": &next.Keywords, "linked_kb_projects": &next.LinkedKBProjects, "repos": &s.Repos, "contacts": &s.Contacts} {
		if v, ok := a[k]; ok {
			*dst = append([]string{}, split(v)...)
		}
	}
	for _, id := range next.LinkedKBProjects {
		if len([]rune(id)) > 180 || strings.ContainsAny(id, " /\\\r\t") {
			return errors.New("请填写原生项目 ID，不要填写路径或链接")
		}
	}
	for _, d := range next.Dirs {
		m, path, ok := strings.Cut(d, ":")
		if hasTraversal(d) || hasTraversal(path) || !strings.HasPrefix(d, "/") && (!ok || m == "" || !strings.HasPrefix(path, "/")) {
			return errors.New("目录需使用 机器:绝对路径")
		}
	}
	if raw, ok := a["external_refs"]; ok {
		next.ExternalRefs = []store.ExternalRef{}
		for _, line := range split(raw) {
			parts := strings.Split(line, "|")
			if len(parts) < 2 || len(parts) > 4 {
				return errors.New("外部引用格式：类型|ID|网址|标签")
			}
			var fields [4]string
			for i, v := range parts {
				fields[i] = strings.TrimSpace(v)
			}
			if fields[0] == "" || fields[1] == "" && fields[2] == "" {
				return errors.New("外部引用需指定类型和 ID 或网址")
			}
			next.ExternalRefs = append(next.ExternalRefs, store.ExternalRef{Kind: fields[0], ID: fields[1], URL: fields[2], Label: fields[3]})
		}
	}
	if s.Leader != "" && (s.Leader != p.Settings.Leader || !slices.Equal(next.LinkedKBProjects, p.LinkedKBProjects)) {
		ls, e := o.c.ListLeaders(o)
		if e != nil {
			return e
		}
		valid := false
		var matched *ext.Leader
		for i := range ls {
			l := ls[i]
			if l.ID == s.Leader && !l.Ended && (l.Project == "" || slices.Contains(next.LinkedKBProjects, l.Project)) {
				valid = true
				matched = &ls[i]
				break
			}
		}
		if !valid {
			return errors.New("方向无效、已结束或未关联对应原生项目")
		}
		if s.Leader != p.Settings.Leader && matched != nil {
			s.LeaderMachine = matched.MachineID
			s.LeaderSession = matched.SessionID
			if s.LeaderSession == "" && !matched.External {
				s.LeaderSession = matched.ID
			}
		}
	}
	if s.Leader == "" && p.Settings.Leader != "" {
		s.LeaderMachine = ""
		s.LeaderSession = ""
		s.LeaderAutoSupervise = false
	}
	if v, ok := a["leader_auto_supervise"]; ok {
		s.LeaderAutoSupervise = v == "true"
	}
	if v, ok := a["locked"]; ok {
		s.Locked = v == "true"
	}
	if v, ok := a["autonomous"]; ok {
		s.Autonomous = v == "true"
	}
	if s.Autonomous && (!p.Settings.Autonomous || p.Status != next.Status || !slices.Equal(s.Contacts, p.Settings.Contacts) || !slices.Equal(next.Chats, p.Chats)) {
		s.Since = o.nowAt
	}
	next.UpdatedAt = o.nowAt
	p.Profile, p.Settings, p.Targets = next, s, targets
	return nil
}

func checkTarget(a args) error {
	if a["target_id"] == "" && (strings.TrimSpace(a["name"]) == "" || strings.TrimSpace(a["target"]) == "") {
		return errors.New("请填写指标名称和目标值")
	}
	if st, ok := a["status"]; ok && !slices.Contains([]string{"improving", "on_track", "at_risk", "achieved"}, st) {
		return errors.New("无效的指标状态")
	}
	return nil
}

func (o *op) target(p project, a args) (string, error) {
	id := a["target_id"]
	idx := slices.IndexFunc(p.Targets, func(t store.MetricTarget) bool { return t.ID == id })
	if id != "" && idx < 0 && a["action"] != "upsert" {
		return "", errors.New("指标不存在")
	}
	if a["action"] == "delete_target" {
		p.Targets = slices.Delete(p.Targets, idx, idx+1)
		return id, nil
	}
	t := store.MetricTarget{Status: "improving"}
	if idx >= 0 {
		t = p.Targets[idx]
	} else {
		t.ID = id
		if id == "" {
			t.ID = store.ID()
		}
	}
	for k, dst := range map[string]*string{"name": &t.Name, "baseline": &t.Baseline, "current": &t.Current, "target": &t.Target, "unit": &t.Unit, "status": &t.Status, "command": &t.Command} {
		if val, ok := a[k]; ok {
			*dst = strings.TrimSpace(val)
		}
	}
	if t.Name == "" || t.Target == "" {
		return "", errors.New("请填写指标名称和目标值")
	}
	t.UpdatedAt = o.nowAt
	if idx >= 0 {
		p.Targets[idx] = t
	} else {
		p.Targets = append(p.Targets, t)
	}
	return t.ID, nil
}

// Batch updates enforce the same field and status validation as single updates; omitted fields are preserved and timestamps are server-assigned.
func parseTargets(raw string) ([]args, error) {
	var rows []json.RawMessage
	if json.Unmarshal([]byte(raw), &rows) != nil || rows == nil || len(rows) > 16 {
		return nil, errors.New("targets 必须是最多 16 项的 JSON 数组")
	}
	out := make([]args, 0, len(rows))
	for _, row := range rows {
		item, err := bundleArgs(row, 16<<10)
		if err != nil {
			return nil, errors.New("指标必须是字符串字段对象")
		}
		for key := range item {
			if !slices.Contains(strings.Fields("id name baseline current target unit status command updated_at"), key) || len([]rune(item[key])) > 2000 {
				return nil, errors.New("未知指标字段")
			}
		}
		if id := item["id"]; id != "" && !slug.MatchString(id) {
			return nil, errors.New("无效的指标 ID")
		}
		delete(item, "updated_at")
		item["target_id"] = item["id"]
		delete(item, "id")
		if err := checkTarget(item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (o *op) upsertTargets(current []store.MetricTarget, rows []args) ([]store.MetricTarget, error) {
	// Apply the entire batch on a separate slice first so any row failure leaves the project, principles, and prior metrics untouched.
	draft := project{&store.Project{Targets: slices.Clone(current)}}
	seen := map[string]bool{}
	for _, item := range rows {
		if item["target_id"] == "" {
			name := strings.TrimSpace(item["name"])
			for _, t := range draft.Targets {
				if t.Name == name {
					if item["target_id"] != "" {
						return nil, errors.New("指标名称不唯一，请指定 ID")
					}
					item["target_id"] = t.ID
				}
			}
		}
		item["action"] = "upsert"
		id, err := o.target(draft, item)
		if err != nil {
			return nil, err
		}
		if seen[id] {
			return nil, errors.New("同一批次重复更新指标")
		}
		seen[id] = true
	}
	return draft.Targets, nil
}

// 16 full metrics can exceed the host card limit due to repeated field names; render all input values in columns.
// null means omitted and an empty string explicitly clears the field; oversized content is still rejected rather than truncating approval details.
func projectApproval(desc string, a args) string {
	fields := args{}
	for k, v := range a {
		if k != "targets" {
			fields[k] = v
		}
	}
	var rows []args
	if err := json.Unmarshal([]byte(a["targets"]), &rows); err != nil {
		return desc + "：" + toJSON(a)
	}
	keys := []string{}
	for _, key := range strings.Fields("id name baseline current target unit status command updated_at") {
		if slices.ContainsFunc(rows, func(r args) bool { _, ok := r[key]; return ok }) {
			keys = append(keys, key)
		}
	}
	text := desc + "：" + toJSON(fields) + "\n合并指标（null 表示未传）：" + toJSON(keys)
	for _, row := range rows {
		values := make([]any, len(keys))
		for i, key := range keys {
			if value, ok := row[key]; ok {
				values[i] = value
			}
		}
		text += "\n" + toJSON(values)
	}
	return text
}
