package agy

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/agentutil"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
)

// SettingView is one editable AGY or OMP setting with its current value.
// Fields stay unexported so the library adds no app-exported-record count; the
// node adapter maps accessors onto its shared ClaudeSetting record.
type SettingView struct {
	key     string
	title   string
	detail  string
	typ     string
	options []string
	def     any
	value   any
}

// Key is the setting key (dotted for a nested object leaf).
func (v SettingView) Key() string { return v.key }

// Title is the row title.
func (v SettingView) Title() string { return v.title }

// Detail is the row description.
func (v SettingView) Detail() string { return v.detail }

// Type is bool, enum, or string.
func (v SettingView) Type() string { return v.typ }

// Options are the enum choices.
func (v SettingView) Options() []string { return slices.Clone(v.options) }

// Default is the default value.
func (v SettingView) Default() any { return v.def }

// Value is the current value (nil when unset).
func (v SettingView) Value() any { return v.value }

// YAMLEntry is one key-value pair parsed from a simple two-level YAML config.
type YAMLEntry struct {
	key   string
	value any
}

// Key is the flat or dotted YAML key.
func (e YAMLEntry) Key() string { return e.key }

// Value is the parsed YAML scalar value.
func (e YAMLEntry) Value() any { return e.value }

func agySettingSpecs() []SettingView {
	return []SettingView{
		{key: "model", title: "默认模型", detail: "没有指定模型时使用 Antigravity 自己的默认模型", typ: "string", def: ""},
		{key: "orchestrator.planner", title: "Orchestrator Planner", detail: "Model used for planning when an Orchestrator model is selected", typ: "string", def: ""},
		{key: "orchestrator.executor", title: "Orchestrator Executor", detail: "Model used for execution when an Orchestrator model is selected", typ: "string", def: ""},
		{key: "agentMode", title: "执行模式", detail: "改文件、跑命令时的默认模式；auto 自动放行安全操作，需要时仍会询问", typ: "enum", options: []string{"default", "accept-edits", "auto", "plan"}, def: "default"},
		{key: "toolPermission", title: "工具权限", detail: "调用工具或跑命令前要不要问你；选 always-proceed 会自动放行所有权限检查（全部放行）", typ: "enum", options: []string{"ask", "always-proceed"}, def: "ask"},
		{key: "showFeedbackSurvey", title: "显示反馈问卷", detail: "在终端里偶尔弹出反馈调查", typ: "bool", def: true},
	}
}

func ompSettingSpecs() []SettingView {
	return []SettingView{
		{key: "modelRoles.default", title: "默认模型", detail: "omp 默认使用的模型，如 google-antigravity/gemini-4-argon:high", typ: "string", def: ""},
		{key: "defaultThinkingLevel", title: "思考强度", detail: "默认思考等级；auto 由模型自己决定", typ: "enum", options: []string{"auto", "off", "minimal", "low", "medium", "high", "xhigh", "max"}, def: "auto"},
		{key: "steeringMode", title: "插话模式", detail: "模型正在工作时发消息怎么排队", typ: "enum", options: []string{"one-at-a-time", "immediate", "after-turn"}, def: "one-at-a-time"},
		{key: "hideThinkingBlock", title: "隐藏思考过程", detail: "在终端里折叠思考块（不影响模型思考）", typ: "bool", def: false},
		{key: "computer.enabled", title: "操控电脑 (Computer Use)", detail: "允许 omp 在 eval 中使用桌面自动化工具", typ: "bool", def: true},
		{key: "github.enabled", title: "GitHub 工具", detail: "启用内置 GitHub issue / PR / 代码工具", typ: "bool", def: true},
		{key: "astGrep.enabled", title: "AST Grep 工具", detail: "启用语法树结构搜索与重构工具", typ: "bool", def: true},
		{key: "autolearn.enabled", title: "自动学习 (Autolearn)", detail: "会话结束后自动提炼记忆", typ: "bool", def: false},
	}
}

func checkSettingValue(def SettingView, value any) error {
	if value == nil {
		return nil
	}
	switch def.typ {
	case "bool":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("%s must be true or false", def.key)
		}
	case "enum":
		s, _ := value.(string)
		if !slices.Contains(def.options, s) {
			return fmt.Errorf("%s must be one of %v", def.key, def.options)
		}
	case "string":
		if _, ok := value.(string); !ok {
			return fmt.Errorf("%s must be a string", def.key)
		}
	}
	return nil
}

var utf8BOMBytes = []byte{0xEF, 0xBB, 0xBF}

const utf8BOM = "\xef\xbb\xbf"

func parseJSONObjectRaw(path string, b []byte) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(b, utf8BOMBytes))
	if len(trimmed) == 0 {
		return map[string]json.RawMessage{}, nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON: %w", path, err)
	}
	if raw == nil {
		return map[string]json.RawMessage{}, nil
	}
	return raw, nil
}

func decodeRawSettingValue(raw map[string]json.RawMessage, key string) any {
	if obj, leaf, nested := strings.Cut(key, "."); nested {
		parentBytes, ok := raw[obj]
		if !ok {
			return nil
		}
		var nestedMap map[string]json.RawMessage
		if json.Unmarshal(parentBytes, &nestedMap) != nil {
			return nil
		}
		leafBytes, ok := nestedMap[leaf]
		if !ok {
			return nil
		}
		var val any
		if json.Unmarshal(leafBytes, &val) != nil {
			return nil
		}
		return val
	}
	valBytes, ok := raw[key]
	if !ok {
		return nil
	}
	var val any
	if json.Unmarshal(valBytes, &val) != nil {
		return nil
	}
	return val
}

// BuildAgySettings projects settings.json bytes and optional runtime model
// catalog entries into editable AGY setting views.
func BuildAgySettings(path string, data []byte, catalog []proto.AgentModel, hasCatalog bool) ([]SettingView, error) {
	raw, err := parseJSONObjectRaw(path, data)
	if err != nil {
		return nil, err
	}
	specs := agySettingSpecs()
	out := make([]SettingView, len(specs))
	for i, s := range specs {
		s.value = decodeRawSettingValue(raw, s.key)
		isOrchRole := s.key == "orchestrator.planner" || s.key == "orchestrator.executor"
		if (s.key == "model" || isOrchRole) && hasCatalog && len(catalog) > 0 {
			s.typ = "enum"
			for _, model := range catalog {
				if isOrchRole && panebind.AgyCatalogIsOrchestrator(model.ID, catalog) {
					continue
				}
				s.options = append(s.options, cmp.Or(model.Name, model.ID))
			}
			if value, ok := s.value.(string); ok && strings.TrimSpace(value) != "" && !slices.Contains(s.options, value) {
				s.options = append(s.options, value)
			}
		}
		out[i] = s
	}
	return out, nil
}

// EditAgySettingJSON validates, normalizes, and applies one setting update to
// AGY settings.json bytes while preserving unrelated keys and cleaning up an
// empty orchestrator object when its last role is cleared.
func EditAgySettingJSON(path string, data []byte, key string, value any, catalog []proto.AgentModel) ([]byte, error) {
	if key == "agentMode" && value == "bypassPermissions" {
		value = "auto" // older clients used Persona's permission name in the native settings field
	}
	specs := agySettingSpecs()
	var def *SettingView
	for i := range specs {
		if specs[i].key == key {
			def = &specs[i]
			break
		}
	}
	if def == nil {
		return nil, fmt.Errorf("setting %q is not editable from the app", key)
	}
	isOrchRole := key == "orchestrator.planner" || key == "orchestrator.executor"
	clearing := value == nil
	if isOrchRole {
		if s, ok := value.(string); ok {
			s = strings.TrimSpace(s)
			if s == "" {
				value = ""
				clearing = true
			} else {
				if panebind.AgyCatalogIsOrchestrator(s, catalog) {
					return nil, fmt.Errorf("%s cannot be an Orchestrator model (%q)", key, s)
				}
				value = panebind.AgyResolveRoleName(s, catalog)
			}
		}
	}
	if err := checkSettingValue(*def, value); err != nil {
		return nil, err
	}
	raw, err := parseJSONObjectRaw(path, data)
	if err != nil {
		return nil, err
	}
	remove := value == nil || value == ""
	if obj, leaf, nested := strings.Cut(key, "."); nested {
		var m map[string]json.RawMessage
		if existing, ok := raw[obj]; ok {
			_ = json.Unmarshal(existing, &m)
		}
		if remove {
			if m != nil {
				delete(m, leaf)
				if len(m) == 0 && isOrchRole && clearing {
					delete(raw, obj)
				} else {
					b, err := json.Marshal(m)
					if err != nil {
						return nil, err
					}
					raw[obj] = b
				}
			}
		} else {
			if m == nil {
				m = map[string]json.RawMessage{}
			}
			encoded, err := json.Marshal(value)
			if err != nil {
				return nil, err
			}
			m[leaf] = encoded
			b, err := json.Marshal(m)
			if err != nil {
				return nil, err
			}
			raw[obj] = b
		}
	} else if remove {
		delete(raw, key)
	} else {
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		raw[key] = encoded
	}
	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// BuildOmpSettings projects OMP config.yml text into editable setting views.
func BuildOmpSettings(text string) []SettingView {
	entries := YAMLSimpleParse(text)
	byKey := make(map[string]int, len(entries))
	for i, e := range entries {
		byKey[e.key] = i
	}
	specs := ompSettingSpecs()
	out := make([]SettingView, len(specs))
	for i, s := range specs {
		if idx, ok := byKey[s.key]; ok {
			s.value = entries[idx].value
		}
		out[i] = s
	}
	return out
}

// EditOmpSettingYAML validates and applies one OMP config.yml setting edit
// while preserving unrelated keys, comments, indentation, and line endings.
func EditOmpSettingYAML(existing []byte, key string, value any) ([]byte, error) {
	specs := ompSettingSpecs()
	var def *SettingView
	for i := range specs {
		if specs[i].key == key {
			def = &specs[i]
			break
		}
	}
	if def == nil {
		return nil, fmt.Errorf("setting %q is not editable from the app", key)
	}
	if err := checkSettingValue(*def, value); err != nil {
		return nil, err
	}
	return []byte(YAMLSimpleSet(string(existing), key, value)), nil
}

// YAMLSimpleParse parses top-level and two-level nested YAML key-value entries.
func YAMLSimpleParse(text string) []YAMLEntry {
	text = strings.TrimPrefix(text, utf8BOM)
	var out []YAMLEntry
	indexByKey := map[string]int{}
	set := func(k string, v any) {
		if idx, ok := indexByKey[k]; ok {
			out[idx].value = v
			return
		}
		indexByKey[k] = len(out)
		out = append(out, YAMLEntry{key: k, value: v})
	}
	var section string
	childIndent := 0 // the indent of the current section's keys: its first key's (2, 4, …)
	for _, line := range strings.Split(text, "\n") {
		indent, k, v, ok := agentutil.YAMLLine(line)
		if !ok {
			continue
		}
		if indent == 0 {
			section, childIndent = "", 0
			if v == "" {
				section = k
				continue
			}
			if v == "{}" {
				continue
			}
			if parsed, ok := agentutil.YAMLScalar(v); ok {
				set(k, parsed)
			}
			continue
		}
		if section == "" {
			continue
		}
		if childIndent == 0 {
			childIndent = indent
		}
		if indent == childIndent && v != "" {
			if parsed, ok := agentutil.YAMLScalar(v); ok {
				set(section+"."+k, parsed)
			}
		}
	}
	return out
}

// YAMLSimpleSet updates or removes key in text while preserving unrelated YAML
// lines, comments, section indentation, and CRLF/LF line endings.
func YAMLSimpleSet(text, key string, value any) string {
	text = strings.TrimPrefix(text, utf8BOM)
	eol := "\n"
	if strings.Contains(text, "\r\n") {
		eol = "\r\n"
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	joinLines := func(ls []string) string {
		return strings.Join(ls, eol) + eol
	}
	remove := value == nil || value == ""
	parent, child, nested := strings.Cut(key, ".")
	if !nested {
		for i, line := range lines {
			if indent, k, _, ok := agentutil.YAMLLine(line); ok && indent == 0 && k == key {
				if remove {
					lines = append(lines[:i], lines[i+1:]...)
				} else {
					lines[i] = key + ": " + agentutil.YAMLFormatScalar(value)
				}
				return joinLines(lines)
			}
		}
		if !remove {
			lines = append(lines, key+": "+agentutil.YAMLFormatScalar(value))
		}
		return joinLines(lines)
	}

	secIdx := -1
	secFlowEmpty := false
	for i, line := range lines {
		if indent, k, v, ok := agentutil.YAMLLine(line); ok && indent == 0 && k == parent && (v == "" || v == "{}") {
			secIdx = i
			secFlowEmpty = v == "{}"
			break
		}
	}
	if secIdx >= 0 {
		if secFlowEmpty {
			if remove {
				return joinLines(lines)
			}
			lines[secIdx] = parent + ":"
			next := append([]string{}, lines[:secIdx+1]...)
			next = append(next, "  "+child+": "+agentutil.YAMLFormatScalar(value))
			next = append(next, lines[secIdx+1:]...)
			return joinLines(next)
		}
		endIdx := len(lines)
		childIndent := 0 // the section's own indent, so a 4-space block stays 4-space
		for j := secIdx + 1; j < len(lines); j++ {
			indent, k, _, ok := agentutil.YAMLLine(lines[j])
			if !ok {
				continue
			}
			if indent == 0 {
				endIdx = j
				break
			}
			if childIndent == 0 {
				childIndent = indent
			}
			if indent == childIndent && k == child {
				if remove {
					lines = append(lines[:j], lines[j+1:]...)
				} else {
					lines[j] = strings.Repeat(" ", indent) + child + ": " + agentutil.YAMLFormatScalar(value)
				}
				return joinLines(lines)
			}
		}
		if childIndent == 0 {
			childIndent = 2
		}
		if !remove {
			next := append([]string{}, lines[:endIdx]...)
			next = append(next, strings.Repeat(" ", childIndent)+child+": "+agentutil.YAMLFormatScalar(value))
			next = append(next, lines[endIdx:]...)
			lines = next
		}
		return joinLines(lines)
	}
	if !remove {
		lines = append(lines, parent+":", "  "+child+": "+agentutil.YAMLFormatScalar(value))
	}
	return joinLines(lines)
}
