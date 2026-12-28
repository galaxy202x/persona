package mcpserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/policy"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

var (
	slugRe        = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,79}$`)
	recordColumns = []string{"decisions", "metrics", "facts", "pinned", "explainers"}
	targetStatus  = []string{"improving", "on_track", "at_risk", "achieved"}
)

func decodeStrict(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("参数不合法或包含禁止字段：%w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("参数包含多余内容")
	}
	return nil
}

func clipText(text string, n int) string {
	r := []rune(text)
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return text
}

func splitList(text string) []string {
	var out []string
	for _, v := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(",，\n", r) }) {
		v = strings.TrimSpace(v)
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

func hasTraversal(path string) bool {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if part == ".." {
			return true
		}
	}
	return false
}

func agentKey(machine, session string) string {
	m, s := strings.TrimSpace(machine), strings.TrimSpace(session)
	if m == "" || s == "" {
		return ""
	}
	return m + "/" + s
}

func isValidSessionKey(key string) bool {
	key = strings.TrimSpace(key)
	if key == "" || strings.HasPrefix(key, "plan/") || strings.HasPrefix(key, "todo/") {
		return false
	}
	m, s, ok := strings.Cut(key, "/")
	return ok && strings.TrimSpace(m) != "" && strings.TrimSpace(s) != "" && !strings.Contains(m, "/")
}

// flexStringList accepts either a comma/newline-delimited string or a native JSON string array.
type flexStringList struct {
	Set   bool
	Items []string
}

func (f *flexStringList) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if string(trimmed) == "null" {
		return errors.New("列表字段不接受 null，清空请传空字符串或空数组")
	}
	f.Set = true
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var arr []string
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			return errors.New("列表字段需为字符串数组")
		}
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			item = strings.TrimSpace(item)
			if item != "" && !slices.Contains(out, item) {
				out = append(out, item)
			}
		}
		f.Items = out
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return errors.New("列表字段需为字符串或字符串数组")
	}
	if len([]rune(s)) > 2000 {
		return errors.New("列表字段过长")
	}
	f.Items = splitList(s)
	return nil
}

// flexBool accepts a JSON bool or a "true"/"false" string.
type flexBool struct {
	Set bool
	Val bool
}

func (f *flexBool) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if string(trimmed) == "null" {
		return errors.New("布尔开关不接受 null")
	}
	f.Set = true
	var b bool
	if err := json.Unmarshal(trimmed, &b); err == nil {
		f.Val = b
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		switch strings.TrimSpace(s) {
		case "true":
			f.Val = true
			return nil
		case "false":
			f.Val = false
			return nil
		}
	}
	return errors.New("布尔开关需为 true 或 false")
}

// flexFloat accepts a JSON number or a numeric string.
type flexFloat struct {
	Set bool
	Val float64
}

func (f *flexFloat) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if string(trimmed) == "null" {
		return errors.New("数值字段不接受 null")
	}
	f.Set = true
	var n float64
	if err := json.Unmarshal(trimmed, &n); err == nil {
		f.Val = n
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil {
			return errors.New("缩放值格式错误")
		}
		f.Val = v
		return nil
	}
	return errors.New("缩放值需为数字")
}

// ---------- 1. canvas_link ----------

var validCanvasRelations = []string{
	"blocks", "spawns", "rework", "handoff", "review", "note_ref", "context", "timeline",
}

func canvasLinkSchema() map[string]any {
	edgeProps := map[string]any{
		"from":     map[string]any{"type": "string", "description": "上游会话 machine/session"},
		"strength": map[string]any{"type": "string", "enum": []string{"causal", "inferred"}, "description": "关系强弱：causal（确凿因果）或 inferred（语义推断/上下文关联）"},
		"relation": map[string]any{"type": "string", "enum": validCanvasRelations, "description": "语义子类型：blocks/spawns/rework/handoff/review/note_ref/context/timeline"},
		"label":    map[string]any{"type": "string", "description": "具体业务关系短名词，如 前置解锁/方案落地/拆解执行/缺陷返工/接力续跑/互查复核/合并收口/结论触发/验证支撑/路线转向/口径更正/范围扩充/同题延续"},
		"basis":    map[string]any{"type": "string", "description": "一句大白话依据，说明为什么从上游连到当前节点"},
	}
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"project", "items"},
		"properties": map[string]any{
			"project": map[string]any{"type": "string", "description": "已存在的工作台项目 ID"},
			"items": map[string]any{
				"type":        "array",
				"description": "1–32 项已有会话的画布连线与标题更新项（也兼容 JSON 数组字符串）",
				"minItems":    1,
				"maxItems":    32,
				"items": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"machine", "session"},
					"properties": map[string]any{
						"machine":    map[string]any{"type": "string", "description": "会话所在机器 ID"},
						"session":    map[string]any{"type": "string", "description": "已有会话 ID"},
						"title":      map[string]any{"type": "string", "description": "可选：补充或修正节点中文展示标题"},
						"parent_key": map[string]any{"type": "string", "description": "可选：主上游会话 machine/session；传空字符串 \"\" 清除已有主上游连线"},
						"strength":   map[string]any{"type": "string", "enum": []string{"", "causal", "inferred"}, "description": "可选：主上游关系强弱（causal | inferred）"},
						"relation":   map[string]any{"type": "string", "enum": append([]string{""}, validCanvasRelations...), "description": "可选：主上游语义子类型"},
						"label":      map[string]any{"type": "string", "description": "可选：主上游业务关系短名词（最多 32 字）"},
						"basis":      map[string]any{"type": "string", "description": "可选：主上游一句人话依据（最多 240 字）"},
						"links": map[string]any{
							"type":        "array",
							"maxItems":    16,
							"description": "可选：多上游合流关联列表（最多 16 条，传空数组 [] 清除）",
							"items": map[string]any{
								"type":                 "object",
								"additionalProperties": false,
								"required":             []string{"from"},
								"properties":           edgeProps,
							},
						},
					},
				},
			},
		},
	}
}

type canvasLinkInput struct {
	Project string          `json:"project"`
	Items   json.RawMessage `json:"items"`
}

type canvasLinkEdge struct {
	From     string `json:"from"`
	Strength string `json:"strength,omitempty"`
	Relation string `json:"relation,omitempty"`
	Label    string `json:"label,omitempty"`
	Basis    string `json:"basis,omitempty"`
}

type canvasLinkItem struct {
	Machine   string            `json:"machine"`
	Session   string            `json:"session"`
	Title     *string           `json:"title"`
	ParentKey *string           `json:"parent_key"`
	Strength  *string           `json:"strength"`
	Relation  *string           `json:"relation"`
	Label     *string           `json:"label"`
	Basis     *string           `json:"basis"`
	Links     *[]canvasLinkEdge `json:"links"`
}

func validateCanvasEdgeMeta(strength, relation, label, basis string) (string, string, string, string, error) {
	s := strings.ToLower(strings.TrimSpace(strength))
	if s != "" && s != "causal" && s != "inferred" {
		return "", "", "", "", errors.New("strength 仅支持 causal 或 inferred")
	}
	r := strings.ToLower(strings.TrimSpace(relation))
	if r != "" && !slices.Contains(validCanvasRelations, r) {
		return "", "", "", "", errors.New("relation 仅支持 blocks/spawns/rework/handoff/review/note_ref/context/timeline")
	}
	l := strings.TrimSpace(label)
	if len([]rune(l)) > 32 {
		return "", "", "", "", errors.New("关系短名词 label 最长 32 字")
	}
	b := strings.TrimSpace(basis)
	if len([]rune(b)) > 240 {
		return "", "", "", "", errors.New("关系依据 basis 最长 240 字")
	}
	return s, r, l, b, nil
}

func parseCanvasLinkItems(raw json.RawMessage) ([]canvasLinkItem, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, errors.New("items 需为 1–32 项已有会话数组")
	}
	// Backward compatibility: accept items wrapped as a JSON-encoded array string.
	if trimmed[0] == '"' {
		var inner string
		if err := json.Unmarshal(trimmed, &inner); err != nil {
			return nil, errors.New("items JSON 字符串格式无效")
		}
		trimmed = bytes.TrimSpace([]byte(inner))
	}
	var rawRows []json.RawMessage
	if err := json.Unmarshal(trimmed, &rawRows); err != nil || len(rawRows) == 0 || len(rawRows) > 32 {
		return nil, errors.New("items 需为 1–32 项已有会话的 JSON 数组")
	}
	items := make([]canvasLinkItem, 0, len(rawRows))
	seen := map[string]bool{}
	for _, row := range rawRows {
		if len(row) > 12288 {
			return nil, errors.New("单条画布绑定项过长")
		}
		// Explicitly reject null values (e.g. {"parent_key": null}); callers must pass "" or [] to clear.
		var rawMap map[string]json.RawMessage
		if err := json.Unmarshal(row, &rawMap); err != nil || rawMap == nil {
			return nil, errors.New("items 每项必须是 JSON 对象")
		}
		for k, v := range rawMap {
			if string(bytes.TrimSpace(v)) == "null" {
				return nil, fmt.Errorf("画布绑定字段 %s 不接受 null", k)
			}
		}
		var item canvasLinkItem
		if err := decodeStrict(row, &item); err != nil {
			return nil, err
		}
		item.Machine = strings.TrimSpace(item.Machine)
		item.Session = strings.TrimSpace(item.Session)
		key := agentKey(item.Machine, item.Session)
		if key == "" || !isValidSessionKey(key) || strings.Contains(item.Machine, "/") || seen[key] {
			return nil, errors.New("请提供不重复的已有会话 machine 和 session")
		}
		if item.Title != nil {
			t := strings.TrimSpace(*item.Title)
			if len([]rune(t)) > 600 {
				return nil, errors.New("节点标题过长")
			}
			item.Title = &t
		}
		if item.ParentKey != nil {
			pk := strings.TrimSpace(*item.ParentKey)
			if pk != "" && (!isValidSessionKey(pk) || pk == key) {
				return nil, errors.New("父节点 parent_key 应是另一已有会话的 machine/session，或空字符串清除")
			}
			item.ParentKey = &pk
		}
		sVal, rVal, lVal, bVal := "", "", "", ""
		if item.Strength != nil {
			sVal = *item.Strength
		}
		if item.Relation != nil {
			rVal = *item.Relation
		}
		if item.Label != nil {
			lVal = *item.Label
		}
		if item.Basis != nil {
			bVal = *item.Basis
		}
		ns, nr, nl, nb, err := validateCanvasEdgeMeta(sVal, rVal, lVal, bVal)
		if err != nil {
			return nil, err
		}
		if item.Strength != nil {
			item.Strength = &ns
		}
		if item.Relation != nil {
			item.Relation = &nr
		}
		if item.Label != nil {
			item.Label = &nl
		}
		if item.Basis != nil {
			item.Basis = &nb
		}
		if item.Links != nil {
			if len(*item.Links) > 16 {
				return nil, errors.New("links 最多支持 16 条上游关联")
			}
			cleaned := make([]canvasLinkEdge, 0, len(*item.Links))
			seenFrom := map[string]bool{}
			for _, lk := range *item.Links {
				from := strings.TrimSpace(lk.From)
				if from == "" || !isValidSessionKey(from) || from == key {
					return nil, errors.New("links.from 应是另一已有会话的 machine/session")
				}
				if seenFrom[from] {
					continue
				}
				es, er, el, eb, err := validateCanvasEdgeMeta(lk.Strength, lk.Relation, lk.Label, lk.Basis)
				if err != nil {
					return nil, err
				}
				seenFrom[from] = true
				cleaned = append(cleaned, canvasLinkEdge{
					From:     from,
					Strength: es,
					Relation: er,
					Label:    el,
					Basis:    eb,
				})
			}
			item.Links = &cleaned
		}
		seen[key] = true
		items = append(items, item)
	}
	return items, nil
}

func runCanvasLink(dir string, now time.Time, raw json.RawMessage) (any, error) {
	var in canvasLinkInput
	if err := decodeStrict(raw, &in); err != nil {
		return nil, err
	}
	projID := strings.TrimSpace(in.Project)
	if projID == "" {
		return nil, errors.New("请指定工作台项目 ID")
	}
	items, err := parseCanvasLinkItems(in.Items)
	if err != nil {
		return nil, err
	}

	var keys []string
	_, _, err = store.Update(dir, func(s *store.State) error {
		p := s.Projects[projID]
		if p == nil {
			return errors.New("工作台项目不存在")
		}
		// Full directed graph cycle detection (merging parent_key and links across all nodes; rejects the whole batch on any cycle).
		upstreams := map[string][]string{}
		for key, m := range p.Agents {
			if m == nil {
				continue
			}
			if m.ParentKey != "" {
				upstreams[key] = append(upstreams[key], m.ParentKey)
			}
			for _, lk := range m.Links {
				if lk.From != "" && !slices.Contains(upstreams[key], lk.From) {
					upstreams[key] = append(upstreams[key], lk.From)
				}
			}
		}
		keys = make([]string, 0, len(items))
		for _, item := range items {
			key := agentKey(item.Machine, item.Session)
			keys = append(keys, key)
			curParent := ""
			var curLinks []string
			if old := p.Agents[key]; old != nil {
				curParent = old.ParentKey
				for _, lk := range old.Links {
					if lk.From != "" {
						curLinks = append(curLinks, lk.From)
					}
				}
			}
			if item.ParentKey != nil {
				curParent = *item.ParentKey
			}
			if item.Links != nil {
				curLinks = curLinks[:0]
				for _, lk := range *item.Links {
					curLinks = append(curLinks, lk.From)
				}
			}
			merged := []string{}
			if curParent != "" {
				merged = append(merged, curParent)
			}
			for _, f := range curLinks {
				if f != "" && !slices.Contains(merged, f) {
					merged = append(merged, f)
				}
			}
			upstreams[key] = merged
		}
		state := map[string]int{} // 0=unvisited, 1=visiting, 2=done
		var hasCycle func(string) bool
		hasCycle = func(node string) bool {
			if state[node] == 1 {
				return true
			}
			if state[node] == 2 {
				return false
			}
			state[node] = 1
			for _, parent := range upstreams[node] {
				if hasCycle(parent) {
					return true
				}
			}
			state[node] = 2
			return false
		}
		for _, key := range keys {
			if hasCycle(key) {
				return errors.New("父子关系不能成环")
			}
		}
		if p.Agents == nil {
			p.Agents = map[string]*store.AgentMeta{}
		}
		for _, item := range items {
			key := agentKey(item.Machine, item.Session)
			m := p.Agents[key]
			if m == nil {
				// Never fabricate CreatedAt/UpdatedAt, so offline legacy tasks are not disguised as freshly completed outcomes in digest.outcomes.
				m = &store.AgentMeta{Key: key, Machine: item.Machine, Session: item.Session}
				p.Agents[key] = m
			}
			m.Hidden = false
			m.ManualPinned = true
			if m.Role == "" {
				m.Role = "worker"
			}
			if item.Title != nil && *item.Title != "" {
				m.Title = clipText(*item.Title, 160)
			}
			if item.ParentKey != nil && *item.ParentKey != key {
				m.ParentKey = *item.ParentKey
				if m.ParentKey == "" {
					m.EdgeStrength, m.EdgeRelation, m.EdgeLabel, m.EdgeBasis = "", "", "", ""
				}
			}
			if item.Strength != nil {
				m.EdgeStrength = *item.Strength
			}
			if item.Relation != nil {
				m.EdgeRelation = *item.Relation
			}
			if item.Label != nil {
				m.EdgeLabel = *item.Label
			}
			if item.Basis != nil {
				m.EdgeBasis = *item.Basis
			}
			if item.Links != nil {
				links := make([]store.AgentLink, 0, len(*item.Links))
				for _, lk := range *item.Links {
					links = append(links, store.AgentLink{
						From:     lk.From,
						Strength: lk.Strength,
						Relation: lk.Relation,
						Label:    lk.Label,
						Basis:    lk.Basis,
						Auto:     false,
					})
				}
				m.Links = links
			}
			// Record only the layout metadata update timestamp; never overwrite business activity time UpdatedAt.
			m.LayoutUpdatedAt = now
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"project": projID,
		"agents":  keys,
		"count":   len(keys),
	}, nil
}

// ---------- 2. local_project ----------

func localProjectSchema() map[string]any {
	strProp := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	listProp := func(desc string) map[string]any {
		return map[string]any{"description": desc, "type": "string"}
	}
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"action"},
		"properties": map[string]any{
			"action":                map[string]any{"type": "string", "enum": []string{"create", "update"}, "description": "仅支持 create 或 update（禁止 archive/delete/remove）"},
			"project":               strProp("项目 ID（update 必填；create 可选 slug）"),
			"name":                  strProp("项目名称（1–160 字）"),
			"goal":                  strProp("项目目标（项目已锁定时拒绝修改）"),
			"note":                  strProp("项目背景备注"),
			"status":                map[string]any{"type": "string", "enum": []string{"active", "paused"}, "description": "仅支持 active 或 paused（归档必须走需审批工具）"},
			"category":              map[string]any{"type": "string", "enum": []string{"", "warroom", "patrol"}, "description": "项目分区"},
			"pinned":                map[string]any{"type": "boolean", "description": "是否置顶项目（兼容 true/false 字符串）"},
			"dirs":                  listProp("工作目录（机器:绝对路径，逗号/换行分隔或字符串数组）"),
			"chats":                 listProp("关联群列表"),
			"people":                listProp("关键协作者列表"),
			"aliases":               listProp("项目别名列表"),
			"keywords":              listProp("关键词列表"),
			"linked_kb_projects":    listProp("显式关联的原生知识库项目 ID 列表"),
			"external_refs":         listProp("外部引用列表（每项 类型|ID|网址|标签）"),
			"repos":                 listProp("关联代码仓库列表"),
			"contacts":              listProp("归档联系人白名单"),
			"machine":               strProp("默认执行机器 ID"),
			"launcher":              strProp("默认启动器"),
			"leader":                strProp("绑定的方向主管 ID（传空串解除）"),
			"leader_auto_supervise": map[string]any{"type": "boolean", "description": "方向主管自动监督标记"},
			"policy":                map[string]any{"type": "string", "enum": []string{"green", "yellow", "red"}, "description": "推进策略"},
			"redlines":              strProp("项目红线说明（项目已锁定时拒绝修改）"),
			"north_star":            strProp("北极星文档路径（项目内 .md/.txt）"),
			"product_doc":           strProp("产品原则路径（项目内 .md/.txt）"),
			"design_doc":            strProp("设计原则路径（项目内 .md/.txt）"),
			"security_doc":          strProp("威胁模型路径（项目内 .md/.txt）"),
			"verify_skill":          strProp("端到端自验文档路径（项目内 .md/.txt）"),
			"charter": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"description":          "可选：以对象形式批量更新原则文档路径",
				"properties": map[string]any{
					"north_star":   strProp("北极星文档路径"),
					"product_doc":  strProp("产品原则路径"),
					"design_doc":   strProp("设计原则路径"),
					"security_doc": strProp("威胁模型路径"),
					"verify_skill": strProp("自验技能路径"),
				},
			},
		},
	}
}

type charterPatchInput struct {
	NorthStar   *string `json:"north_star"`
	ProductDoc  *string `json:"product_doc"`
	DesignDoc   *string `json:"design_doc"`
	SecurityDoc *string `json:"security_doc"`
	VerifySkill *string `json:"verify_skill"`
}

type localProjectInput struct {
	Action              string             `json:"action"`
	Project             string             `json:"project"`
	Name                *string            `json:"name"`
	Goal                *string            `json:"goal"`
	Note                *string            `json:"note"`
	Status              *string            `json:"status"`
	Category            *string            `json:"category"`
	Pinned              flexBool           `json:"pinned"`
	Dirs                flexStringList     `json:"dirs"`
	Chats               flexStringList     `json:"chats"`
	People              flexStringList     `json:"people"`
	Aliases             flexStringList     `json:"aliases"`
	Keywords            flexStringList     `json:"keywords"`
	LinkedKBProjects    flexStringList     `json:"linked_kb_projects"`
	ExternalRefs        flexStringList     `json:"external_refs"`
	Repos               flexStringList     `json:"repos"`
	Contacts            flexStringList     `json:"contacts"`
	Machine             *string            `json:"machine"`
	Launcher            *string            `json:"launcher"`
	Leader              *string            `json:"leader"`
	LeaderAutoSupervise flexBool           `json:"leader_auto_supervise"`
	Policy              *string            `json:"policy"`
	Redlines            *string            `json:"redlines"`
	NorthStar           *string            `json:"north_star"`
	ProductDoc          *string            `json:"product_doc"`
	DesignDoc           *string            `json:"design_doc"`
	SecurityDoc         *string            `json:"security_doc"`
	VerifySkill         *string            `json:"verify_skill"`
	Charter             *charterPatchInput `json:"charter"`
}

func checkMaxRune(label string, p *string, limit int) error {
	if p != nil && len([]rune(*p)) > limit {
		return fmt.Errorf("参数 %s 过长（上限 %d 字）", label, limit)
	}
	return nil
}

func runLocalProject(dir string, now time.Time, raw json.RawMessage) (any, error) {
	var in localProjectInput
	if err := decodeStrict(raw, &in); err != nil {
		return nil, err
	}
	action := strings.TrimSpace(in.Action)
	switch action {
	case "create", "update":
	case "archive", "delete", "remove":
		return nil, errors.New("归档或删除项目属于破坏性操作，本地免审批工具物理拒绝；请使用需审批的 projecthub_project")
	default:
		return nil, errors.New("action 仅支持 create 或 update")
	}

	for label, ptr := range map[string]*string{
		"name": in.Name, "goal": in.Goal, "note": in.Note, "machine": in.Machine,
		"launcher": in.Launcher, "leader": in.Leader, "policy": in.Policy, "redlines": in.Redlines,
		"north_star": in.NorthStar, "product_doc": in.ProductDoc, "design_doc": in.DesignDoc,
		"security_doc": in.SecurityDoc, "verify_skill": in.VerifySkill,
	} {
		if err := checkMaxRune(label, ptr, 2000); err != nil {
			return nil, err
		}
	}
	if in.Status != nil {
		st := strings.TrimSpace(*in.Status)
		if st == "archived" {
			return nil, errors.New("归档项目属于破坏性操作，本地免审批工具物理拒绝；请使用需审批的 projecthub_project")
		}
		if st != "active" && st != "paused" {
			return nil, errors.New("status 仅支持 active 或 paused")
		}
	}
	if in.Category != nil {
		cat := strings.TrimSpace(*in.Category)
		if cat != "" && cat != "warroom" && cat != "patrol" {
			return nil, errors.New("项目分区仅支持 warroom、patrol 或留空")
		}
	}

	projID := strings.TrimSpace(in.Project)
	if action == "create" {
		if in.Name == nil || strings.TrimSpace(*in.Name) == "" {
			return nil, errors.New("新建项目请提供 name")
		}
		if projID != "" && !slugRe.MatchString(projID) {
			return nil, errors.New("项目 ID 需为字母或数字开头的 1–80 位英文、数字、下划线或连字符")
		}
	} else if projID == "" {
		return nil, errors.New("更新项目请指定 project ID")
	}

	var outName, outStatus string
	_, _, err := store.Update(dir, func(s *store.State) error {
		var p *store.Project
		if action == "create" {
			if projID == "" {
				projID = store.ID()
			}
			if s.Projects[projID] != nil {
				return errors.New("工作台项目 ID 已存在")
			}
			p = s.For(projID)
			p.CreatedAt = now
		} else {
			p = s.Projects[projID]
			if p == nil {
				return errors.New("工作台项目不存在")
			}
		}

		next, set := p.Profile, p.Settings
		if in.Name != nil {
			next.Name = strings.TrimSpace(*in.Name)
		}
		if in.Goal != nil {
			next.Goal = strings.TrimSpace(*in.Goal)
		}
		if in.Note != nil {
			next.Note = strings.TrimSpace(*in.Note)
		}
		if in.Status != nil {
			next.Status = strings.TrimSpace(*in.Status)
		}
		if in.Category != nil {
			next.Category = strings.TrimSpace(*in.Category)
		}
		if in.Pinned.Set {
			next.Pinned = in.Pinned.Val
		}
		if in.Machine != nil {
			set.Machine = strings.TrimSpace(*in.Machine)
		}
		if in.Launcher != nil {
			set.Launcher = strings.TrimSpace(*in.Launcher)
		}
		if in.Leader != nil {
			set.Leader = strings.TrimSpace(*in.Leader)
		}
		if set.Leader == "" && p.Settings.Leader != "" {
			set.LeaderMachine = ""
			set.LeaderSession = ""
			set.LeaderAutoSupervise = false
		}
		if in.LeaderAutoSupervise.Set {
			set.LeaderAutoSupervise = in.LeaderAutoSupervise.Val
		}
		if in.Policy != nil {
			set.Policy = strings.TrimSpace(*in.Policy)
		}
		if in.Redlines != nil {
			set.Redlines = strings.TrimSpace(*in.Redlines)
		}

		// Merge charter (supports both nested object and flat fields).
		var ch store.CharterConfig
		if next.Charter != nil {
			ch = *next.Charter
		}
		applyCharter := func(dst *string, v *string) {
			if v != nil {
				*dst = strings.TrimSpace(*v)
			}
		}
		if in.Charter != nil {
			applyCharter(&ch.NorthStar, in.Charter.NorthStar)
			applyCharter(&ch.ProductDoc, in.Charter.ProductDoc)
			applyCharter(&ch.DesignDoc, in.Charter.DesignDoc)
			applyCharter(&ch.SecurityDoc, in.Charter.SecurityDoc)
			applyCharter(&ch.VerifySkill, in.Charter.VerifySkill)
		}
		applyCharter(&ch.NorthStar, in.NorthStar)
		applyCharter(&ch.ProductDoc, in.ProductDoc)
		applyCharter(&ch.DesignDoc, in.DesignDoc)
		applyCharter(&ch.SecurityDoc, in.SecurityDoc)
		applyCharter(&ch.VerifySkill, in.VerifySkill)
		if ch == (store.CharterConfig{}) {
			next.Charter = nil
		} else {
			next.Charter = &ch
		}

		if next.Name == "" || len([]rune(next.Name)) > 160 {
			return errors.New("项目名称需为 1–160 字")
		}
		if !slices.Contains([]string{"active", "paused"}, next.Status) || !policy.Valid(set.Policy) {
			return errors.New("请选择有效的项目状态和推进策略")
		}
		// Enforce the lock guardrail: when a project is locked, never allow unapproved changes to goals or guardrails.
		if p.Settings.Locked && (next.Goal != p.Goal || set.Redlines != p.Settings.Redlines) {
			return errors.New("项目目标与红线已锁定，本地免审批工具禁止变更")
		}

		if in.Dirs.Set {
			next.Dirs = append([]string{}, in.Dirs.Items...)
		}
		if in.Chats.Set {
			next.Chats = append([]string{}, in.Chats.Items...)
		}
		if in.People.Set {
			next.People = append([]string{}, in.People.Items...)
		}
		if in.Aliases.Set {
			next.Aliases = append([]string{}, in.Aliases.Items...)
		}
		if in.Keywords.Set {
			next.Keywords = append([]string{}, in.Keywords.Items...)
		}
		if in.LinkedKBProjects.Set {
			next.LinkedKBProjects = append([]string{}, in.LinkedKBProjects.Items...)
		}
		if in.Repos.Set {
			set.Repos = append([]string{}, in.Repos.Items...)
		}
		if in.Contacts.Set {
			set.Contacts = append([]string{}, in.Contacts.Items...)
		}

		for _, id := range next.LinkedKBProjects {
			if len([]rune(id)) > 180 || strings.ContainsAny(id, " /\\\r\t") {
				return errors.New("linked_kb_projects 需填写原生项目 ID，不要填写路径或链接")
			}
		}
		for _, d := range next.Dirs {
			m, path, ok := strings.Cut(d, ":")
			if hasTraversal(d) || hasTraversal(path) || !strings.HasPrefix(d, "/") && (!ok || m == "" || !strings.HasPrefix(path, "/")) {
				return errors.New("目录需使用 机器:绝对路径")
			}
		}
		if in.ExternalRefs.Set {
			next.ExternalRefs = []store.ExternalRef{}
			for _, line := range in.ExternalRefs.Items {
				parts := strings.Split(line, "|")
				if len(parts) < 2 || len(parts) > 4 {
					return errors.New("外部引用格式：类型|ID|网址|标签")
				}
				var fields [4]string
				for i, v := range parts {
					fields[i] = strings.TrimSpace(v)
				}
				if fields[0] == "" || (fields[1] == "" && fields[2] == "") {
					return errors.New("外部引用需指定类型和 ID 或网址")
				}
				next.ExternalRefs = append(next.ExternalRefs, store.ExternalRef{
					Kind: fields[0], ID: fields[1], URL: fields[2], Label: fields[3],
				})
			}
		}

		next.UpdatedAt = now
		p.Profile, p.Settings = next, set
		outName, outStatus = p.Name, p.Status
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"project": projID,
		"action":  action,
		"name":    outName,
		"status":  outStatus,
	}, nil
}

// ---------- 3. local_record ----------

func localRecordSchema() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"project", "column", "title", "content"},
		"properties": map[string]any{
			"project":    map[string]any{"type": "string", "description": "已存在的工作台项目 ID"},
			"column":     map[string]any{"type": "string", "enum": []string{"decisions", "metrics", "facts", "pinned", "explainers", "stage"}, "description": "沉淀栏目"},
			"title":      map[string]any{"type": "string", "description": "沉淀标题（1–200 字）"},
			"content":    map[string]any{"type": "string", "description": "沉淀正文"},
			"node":       map[string]any{"type": "string", "description": "仅 column=stage 时必填：归属于本项目的待办节点 ID"},
			"replace":    map[string]any{"type": "string", "description": "可选：以新记录可逆替代本栏同层级的有效记录 ID"},
			"source_ref": map[string]any{"type": "string", "description": "可选：来源标识"},
			"inject":     map[string]any{"type": "boolean", "description": "是否随新会话注入（默认 true；stage 恒为 false）"},
		},
	}
}

type localRecordInput struct {
	Project   string   `json:"project"`
	Column    string   `json:"column"`
	Title     string   `json:"title"`
	Content   string   `json:"content"`
	Node      string   `json:"node"`
	Replace   string   `json:"replace"`
	SourceRef string   `json:"source_ref"`
	Inject    flexBool `json:"inject"`
}

func runLocalRecord(dir string, now time.Time, raw json.RawMessage) (any, error) {
	var in localRecordInput
	if err := decodeStrict(raw, &in); err != nil {
		return nil, err
	}
	projID := strings.TrimSpace(in.Project)
	col := strings.TrimSpace(in.Column)
	title := strings.TrimSpace(in.Title)
	content := strings.TrimSpace(in.Content)
	node := strings.TrimSpace(in.Node)
	replaceID := strings.TrimSpace(in.Replace)
	sourceRef := strings.TrimSpace(in.SourceRef)

	if projID == "" {
		return nil, errors.New("请指定工作台项目 ID")
	}
	if title == "" || content == "" {
		return nil, errors.New("标题和内容不能为空")
	}
	if len([]rune(title)) > 200 {
		return nil, errors.New("标题过长（上限 200 字）")
	}
	if len([]rune(content)) > 32768 {
		return nil, errors.New("内容过长（上限 32768 字）")
	}
	if len([]rune(sourceRef)) > 600 {
		return nil, errors.New("来源标识过长")
	}
	if col != "stage" && (!slices.Contains(recordColumns, col) || node != "") {
		return nil, errors.New("请选择正确的沉淀栏或节点")
	}
	if col == "stage" && node == "" {
		return nil, errors.New("stage 栏目必须指定归属于本项目的 node")
	}

	var recID string
	_, _, err := store.Update(dir, func(s *store.State) error {
		p := s.Projects[projID]
		if p == nil {
			return errors.New("工作台项目不存在")
		}
		if col == "stage" && s.NodeProject[node] != projID {
			return errors.New("指定节点不属于当前项目")
		}
		var old *store.Record
		if replaceID != "" {
			for _, r := range p.Records {
				if r != nil && r.ID == replaceID {
					old = r
					break
				}
			}
			if old == nil || old.Status != "active" || old.Column != col || old.Node != node {
				return errors.New("仅可替代本栏同一层级的有效条目")
			}
		}
		recID = store.ID()
		inject := true
		if in.Inject.Set {
			inject = in.Inject.Val
		}
		if col == "stage" {
			inject = false
		}
		r := &store.Record{
			ID:         recID,
			Column:     col,
			Node:       node,
			Title:      title,
			Content:    content,
			SourceType: "assistant",
			SourceRef:  sourceRef,
			RecordedAt: now,
			Status:     "active",
			Inject:     inject,
		}
		if old != nil {
			old.Status = "superseded"
			old.SupersededBy = recID
			old.Inject = false
		}
		p.Records = append(p.Records, r)
		return nil
	})
	if err != nil {
		return nil, err
	}
	res := map[string]any{
		"project": projID,
		"id":      recID,
		"column":  col,
	}
	if replaceID != "" {
		res["replaced"] = replaceID
	}
	return res, nil
}

// ---------- 4. local_target ----------

func localTargetSchema() map[string]any {
	strProp := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	statusProp := map[string]any{"type": "string", "enum": targetStatus, "description": "指标状态"}
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"project"},
		"properties": map[string]any{
			"project":   strProp("已存在的工作台项目 ID"),
			"target_id": strProp("可选：更新已有指标 ID 或新建指定 slug ID"),
			"name":      strProp("指标名称（新建必填）"),
			"baseline":  strProp("基线值"),
			"current":   strProp("当前值"),
			"target":    strProp("目标值（新建必填）"),
			"unit":      strProp("单位"),
			"status":    statusProp,
			"command":   strProp("可选：复测命令提示（仅记录，绝不执行）"),
			"targets": map[string]any{
				"type":        "array",
				"description": "可选：一次批量 upsert 最多 16 个指标（不删除未列出指标）",
				"maxItems":    16,
				"items": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"properties": map[string]any{
						"id":       strProp("指标 ID"),
						"name":     strProp("指标名称"),
						"baseline": strProp("基线值"),
						"current":  strProp("当前值"),
						"target":   strProp("目标值"),
						"unit":     strProp("单位"),
						"status":   statusProp,
						"command":  strProp("复测命令提示（仅记录）"),
					},
				},
			},
		},
	}
}

type targetPatchRow struct {
	ID       *string `json:"id"`
	Name     *string `json:"name"`
	Baseline *string `json:"baseline"`
	Current  *string `json:"current"`
	Target   *string `json:"target"`
	Unit     *string `json:"unit"`
	Status   *string `json:"status"`
	Command  *string `json:"command"`
}

type localTargetInput struct {
	Project  string          `json:"project"`
	TargetID *string         `json:"target_id"`
	Name     *string         `json:"name"`
	Baseline *string         `json:"baseline"`
	Current  *string         `json:"current"`
	Target   *string         `json:"target"`
	Unit     *string         `json:"unit"`
	Status   *string         `json:"status"`
	Command  *string         `json:"command"`
	Targets  json.RawMessage `json:"targets"`
}

func parseTargetRows(in localTargetInput) ([]targetPatchRow, bool, error) {
	hasSingle := in.TargetID != nil || in.Name != nil || in.Baseline != nil || in.Current != nil || in.Target != nil || in.Unit != nil || in.Status != nil || in.Command != nil
	hasBatch := len(bytes.TrimSpace(in.Targets)) > 0 && string(bytes.TrimSpace(in.Targets)) != "null"
	if hasSingle && hasBatch {
		return nil, false, errors.New("单项指标参数与 targets 批量数组不能同时混用")
	}
	if !hasSingle && !hasBatch {
		return nil, false, errors.New("请提供指标字段或 targets 数组")
	}
	if hasSingle {
		row := targetPatchRow{
			ID:       in.TargetID,
			Name:     in.Name,
			Baseline: in.Baseline,
			Current:  in.Current,
			Target:   in.Target,
			Unit:     in.Unit,
			Status:   in.Status,
			Command:  in.Command,
		}
		if err := validateTargetRow(row); err != nil {
			return nil, false, err
		}
		return []targetPatchRow{row}, false, nil
	}

	trimmed := bytes.TrimSpace(in.Targets)
	if trimmed[0] == '"' {
		var inner string
		if err := json.Unmarshal(trimmed, &inner); err != nil {
			return nil, false, errors.New("targets JSON 字符串格式无效")
		}
		trimmed = bytes.TrimSpace([]byte(inner))
	}
	var rawRows []json.RawMessage
	if err := json.Unmarshal(trimmed, &rawRows); err != nil || len(rawRows) == 0 || len(rawRows) > 16 {
		return nil, false, errors.New("targets 需为 1–16 项的 JSON 数组")
	}
	rows := make([]targetPatchRow, 0, len(rawRows))
	for _, rawRow := range rawRows {
		var row targetPatchRow
		if err := decodeStrict(rawRow, &row); err != nil {
			return nil, false, err
		}
		if err := validateTargetRow(row); err != nil {
			return nil, false, err
		}
		rows = append(rows, row)
	}
	return rows, true, nil
}

func validateTargetRow(r targetPatchRow) error {
	for label, p := range map[string]*string{
		"id": r.ID, "name": r.Name, "baseline": r.Baseline, "current": r.Current,
		"target": r.Target, "unit": r.Unit, "status": r.Status, "command": r.Command,
	} {
		if err := checkMaxRune(label, p, 2000); err != nil {
			return err
		}
	}
	if r.ID != nil && strings.TrimSpace(*r.ID) != "" && !slugRe.MatchString(strings.TrimSpace(*r.ID)) {
		return errors.New("无效的指标 ID")
	}
	if r.Status != nil && !slices.Contains(targetStatus, strings.TrimSpace(*r.Status)) {
		return errors.New("无效的指标状态，仅支持 improving/on_track/at_risk/achieved")
	}
	return nil
}

func runLocalTarget(dir string, now time.Time, raw json.RawMessage) (any, error) {
	var in localTargetInput
	if err := decodeStrict(raw, &in); err != nil {
		return nil, err
	}
	projID := strings.TrimSpace(in.Project)
	if projID == "" {
		return nil, errors.New("请指定工作台项目 ID")
	}
	rows, isBatch, err := parseTargetRows(in)
	if err != nil {
		return nil, err
	}

	var savedIDs []string
	_, _, err = store.Update(dir, func(s *store.State) error {
		p := s.Projects[projID]
		if p == nil {
			return errors.New("工作台项目不存在")
		}
		draft := slices.Clone(p.Targets)
		seen := map[string]bool{}
		savedIDs = make([]string, 0, len(rows))
		for _, row := range rows {
			id := ""
			if row.ID != nil {
				id = strings.TrimSpace(*row.ID)
			}
			idx := -1
			if id != "" {
				idx = slices.IndexFunc(draft, func(t store.MetricTarget) bool { return t.ID == id })
			} else if row.Name != nil {
				name := strings.TrimSpace(*row.Name)
				for i, t := range draft {
					if t.Name == name {
						if idx >= 0 {
							return errors.New("指标名称不唯一，请指定 target_id")
						}
						idx = i
						id = t.ID
					}
				}
			}
			t := store.MetricTarget{Status: "improving"}
			if idx >= 0 {
				t = draft[idx]
			} else {
				t.ID = id
				if t.ID == "" {
					t.ID = store.ID()
				}
			}
			apply := func(dst *string, src *string) {
				if src != nil {
					*dst = strings.TrimSpace(*src)
				}
			}
			apply(&t.Name, row.Name)
			apply(&t.Baseline, row.Baseline)
			apply(&t.Current, row.Current)
			apply(&t.Target, row.Target)
			apply(&t.Unit, row.Unit)
			apply(&t.Status, row.Status)
			apply(&t.Command, row.Command)
			if t.Name == "" || t.Target == "" {
				return errors.New("请填写指标名称（name）和目标值（target）")
			}
			if seen[t.ID] {
				return errors.New("同一批次重复更新同一指标")
			}
			seen[t.ID] = true
			t.UpdatedAt = now
			if idx >= 0 {
				draft[idx] = t
			} else {
				draft = append(draft, t)
			}
			savedIDs = append(savedIDs, t.ID)
		}
		p.Targets = draft
		return nil
	})
	if err != nil {
		return nil, err
	}
	res := map[string]any{
		"project":    projID,
		"target_ids": savedIDs,
		"count":      len(savedIDs),
	}
	if !isBatch && len(savedIDs) == 1 {
		res["id"] = savedIDs[0]
	}
	return res, nil
}

// ---------- 5. local_prefs ----------

func localPrefsSchema() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"last_subview":  map[string]any{"type": "string", "enum": []string{"topology", "overview", "charter", "routines", "knowledge"}, "description": "默认子视图"},
			"topology_mode": map[string]any{"type": "string", "enum": []string{"canvas", "list"}, "description": "拓扑显示模式"},
			"canvas_filter": map[string]any{"type": "string", "enum": []string{"", "active", "needs_you", "error", "waiting"}, "description": "画布状态筛选"},
			"canvas_zoom":   map[string]any{"type": "number", "description": "画布缩放比例（0 表示默认，非零钳制至 0.25–2.0）"},
		},
	}
}

type localPrefsInput struct {
	LastSubview  *string   `json:"last_subview"`
	TopologyMode *string   `json:"topology_mode"`
	CanvasFilter *string   `json:"canvas_filter"`
	CanvasZoom   flexFloat `json:"canvas_zoom"`
}

func runLocalPrefs(dir string, now time.Time, raw json.RawMessage) (any, error) {
	var in localPrefsInput
	if err := decodeStrict(raw, &in); err != nil {
		return nil, err
	}
	if in.LastSubview == nil && in.TopologyMode == nil && in.CanvasFilter == nil && !in.CanvasZoom.Set {
		return nil, errors.New("请提供至少一项视图偏好")
	}
	var zoomPtr *float64
	if in.CanvasZoom.Set {
		v := in.CanvasZoom.Val
		zoomPtr = &v
	}
	us := store.NewUsageStore(dir)
	prefs, err := us.PatchUIPrefs(now, in.LastSubview, in.TopologyMode, in.CanvasFilter, zoomPtr)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ui_prefs": prefs}, nil
}
