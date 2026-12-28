package main

import (
	"slices"
	"strings"
)

const claudeMaxCacheEntries = 64

var claudeCompleteStopReasons = map[string]bool{
	"end_turn":      true,
	"max_tokens":    true,
	"stop_sequence": true,
	"error":         true,
	"refusal":       true,
}

func claudeFileRef(state map[string]any) string {
	if ref := asString(state["file"]); ref != "" {
		return ref
	}
	return UID("claude-code", "unknown-file")
}

func claudeSafeModel(value any) string {
	s, ok := value.(string)
	if !ok {
		return UnknownLabel
	}
	return SafeLabel(strings.TrimSpace(s), false)
}

func claudeSafeEffort(value any) string {
	s, ok := value.(string)
	if !ok {
		return UnknownLabel
	}
	return SafeLabel(s, true)
}

func claudeValidInterval(start, end int64) bool {
	if start <= 0 || end <= 0 || end <= start {
		return false
	}
	return end-start <= MaxIntervalMs
}

func claudeIsSynthetic(record map[string]any) bool {
	if asString(record["requestedModel"]) == "<synthetic>" {
		return true
	}
	if msg := asMap(record["message"]); msg != nil && asString(msg["model"]) == "<synthetic>" {
		return true
	}
	if params := asMap(record["params"]); params != nil && asString(params["model"]) == "<synthetic>" {
		return true
	}
	return false
}

func claudeSession(record map[string]any) string {
	if s := asString(record["sessionId"]); s != "" {
		return s
	}
	if s := asString(record["session_id"]); s != "" {
		return s
	}
	return "-"
}

func claudeEventKey(kind, fileRef, session string, parts ...any) string {
	if session != "-" {
		args := make([]any, 0, 3+len(parts))
		args = append(args, "claude", kind, session)
		args = append(args, parts...)
		return UID(args...)
	}
	args := make([]any, 0, 4+len(parts))
	args = append(args, fileRef, "claude", kind, session)
	args = append(args, parts...)
	return UID(args...)
}

func claudeTurnKey(fileRef, session string, requestRef, messageID any) string {
	reqStr := "-"
	if s, ok := requestRef.(string); ok {
		reqStr = s
	}
	msgStr := "-"
	if s, ok := messageID.(string); ok {
		msgStr = s
	}
	return claudeEventKey("turn", fileRef, session, reqStr, msgStr)
}

func claudeRequestKey(fileRef, session, requestID string) string {
	if requestID == "" {
		requestID = "-"
	}
	return claudeEventKey("request", fileRef, session, requestID)
}

func claudeToolKey(fileRef, session, toolID string) string {
	if toolID == "" {
		toolID = "-"
	}
	return claudeEventKey("tool", fileRef, session, toolID)
}

func claudeNewGroup() map[string]any {
	return map[string]any{
		"model":      UnknownLabel,
		"effort":     UnknownLabel,
		"request_at": int64(0),
		"last_at":    int64(0),
		"ttft_ms":    nil,
		"out":        nil,
		"reason":     nil,
		"visible":    nil,
		"tool_keys":  map[string]any{},
		"intervals":  map[string]any{},
		"tool_known": false,
	}
}

func claudeStore(state map[string]any) map[string]any {
	s := asMap(state["claude_events"])
	if s == nil {
		s = map[string]any{
			"requests":             map[string]any{},
			"requests_order":       []any{},
			"groups":               map[string]any{},
			"groups_order":         []any{},
			"tools":                map[string]any{},
			"tools_order":          []any{},
			"request_groups":       map[string]any{},
			"request_groups_order": []any{},
		}
		state["claude_events"] = s
	}
	for _, k := range []string{"requests", "groups", "tools", "request_groups"} {
		if asMap(s[k]) == nil {
			s[k] = map[string]any{}
		}
		if asSlice(s[k+"_order"]) == nil {
			s[k+"_order"] = []any{}
		}
	}
	return s
}

func claudePutBounded(store map[string]any, bucket, key string, val any) {
	m := asMap(store[bucket])
	order := asSlice(store[bucket+"_order"])
	if _, exists := m[key]; !exists {
		order = append(order, key)
	}
	m[key] = val
	for len(m) > claudeMaxCacheEntries && len(order) > 0 {
		oldest := asString(order[0])
		order = order[1:]
		delete(m, oldest)
	}
	store[bucket] = m
	store[bucket+"_order"] = order
}

func claudeDeleteKey(store map[string]any, bucket, key string) {
	m := asMap(store[bucket])
	if _, ok := m[key]; !ok {
		return
	}
	delete(m, key)
	order := asSlice(store[bucket+"_order"])
	order = slices.DeleteFunc(order, func(v any) bool { return asString(v) == key })
	store[bucket+"_order"] = order
}

func claudeGetGroup(store map[string]any, key string) map[string]any {
	groups := asMap(store["groups"])
	g := asMap(groups[key])
	if g == nil {
		g = claudeNewGroup()
		claudePutBounded(store, "groups", key, g)
	}
	if asMap(g["tool_keys"]) == nil {
		g["tool_keys"] = map[string]any{}
	}
	if asMap(g["intervals"]) == nil {
		g["intervals"] = map[string]any{}
	}
	return g
}

func claudeUpdateUsage(group map[string]any, message map[string]any) {
	usage := asMap(message["usage"])
	if usage == nil {
		return
	}
	if out, ok := StrictInt(usage["output_tokens"]); ok && validCounter(out) {
		prev, hasPrev := StrictInt(group["out"])
		if !hasPrev || out > prev {
			group["out"] = out
		}
	}
	details := asMap(usage["output_tokens_details"])
	if details != nil {
		if raw, exists := details["thinking_tokens"]; exists {
			if thinking, ok := StrictInt(raw); ok && validCounter(thinking) {
				prev, hasPrev := StrictInt(group["reason"])
				if !hasPrev || thinking > prev {
					group["reason"] = thinking
				}
			}
		}
	}
}

func claudeHasOverlap(intervals map[string]any) int64 {
	items := make([][2]int64, 0, len(intervals))
	for _, raw := range intervals {
		arr := asSlice(raw)
		if len(arr) != 2 {
			continue
		}
		s, okS := StrictInt(arr[0])
		e, okE := StrictInt(arr[1])
		if okS && okE {
			items = append(items, [2]int64{s, e})
		}
	}
	return codexHasOverlap(items)
}

func claudeFindFirstTokenMs(record, message map[string]any) (int64, bool) {
	keys := []string{"firstTokenMs", "time_to_first_token_ms", "timeToFirstTokenMs", "ttft_ms", "ttftMs"}
	containers := []map[string]any{record, message, asMap(message["usage"])}
	for _, container := range containers {
		if container == nil {
			continue
		}
		for _, k := range keys {
			if v, ok := StrictNumber(container[k]); ok && v > 0 && v <= MaxIntervalMs {
				return int64(v), true
			}
		}
	}
	return 0, false
}

func claudeBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func claudeBuildMetrics(group map[string]any) Counters {
	c := Counters{Steps: 1}

	if out, ok := StrictInt(group["out"]); ok && validCounter(out) {
		c.OutN = 1
		c.Out = out
	}

	vis, hasVis := StrictInt(group["visible"])
	if reason, ok := StrictInt(group["reason"]); ok && validCounter(reason) {
		if !(reason == 0 && hasVis && vis == 1) {
			c.ReasonN = 1
			c.Active = boolToInt64(reason > 0)
			c.Reason = reason
			c.Long4 = boolToInt64(reason >= 4000)
			c.Long8 = boolToInt64(reason >= 8000)
		}
	}

	if hasVis {
		c.VisibleN = 1
		c.Visible = vis
	}

	toolKeys := asMap(group["tool_keys"])
	toolCount := int64(len(toolKeys))
	if claudeBool(group["tool_known"]) {
		c.ToolN = 1
		c.ToolSteps = boolToInt64(toolCount > 0)
		c.Tools = toolCount
		c.Multi = boolToInt64(toolCount >= 2)
		c.Peak = toolCount
	}

	requestAt, _ := StrictInt(group["request_at"])
	lastAt, _ := StrictInt(group["last_at"])

	if ttft, ok := StrictInt(group["ttft_ms"]); ok {
		c.TTFTN = 1
		c.TTFTMs = ttft
	}

	if out, hasOut := StrictInt(group["out"]); hasOut && validCounter(out) && requestAt > 0 && lastAt > 0 && claudeValidInterval(requestAt, lastAt) {
		c.EstimateN = 1
		c.EstimateTokens = out
		c.EstimateMs = lastAt - requestAt
	}

	intervals := asMap(group["intervals"])
	if toolCount >= 2 && int64(len(intervals)) == toolCount {
		allValid := true
		for _, raw := range intervals {
			arr := asSlice(raw)
			if len(arr) != 2 {
				allValid = false
				break
			}
			s, okS := StrictInt(arr[0])
			e, okE := StrictInt(arr[1])
			if !okS || !okE || !claudeValidInterval(s, e) {
				allValid = false
				break
			}
		}
		if allValid {
			c.TimedMulti = 1
			c.Overlap = claudeHasOverlap(intervals)
		}
	}

	return c
}

func claudeEmitGroup(key string, group map[string]any, emit EmitFunc) {
	at, _ := StrictInt(group["last_at"])
	model := asString(group["model"])
	if model == "" {
		model = UnknownLabel
	}
	effort := asString(group["effort"])
	if effort == "" {
		effort = UnknownLabel
	}
	emit(key, at, model, effort, claudeBuildMetrics(group))
}

func claudeHandleRequest(record map[string]any, fileRef string, store map[string]any, emit EmitFunc) {
	session := claudeSession(record)
	requestID := asString(record["id"])
	if requestID == "" {
		requestID = asString(record["requestId"])
	}
	at := ParseTS(record["timestamp"])
	model := UnknownLabel
	effort := UnknownLabel
	if params := asMap(record["params"]); params != nil {
		model = claudeSafeModel(params["model"])
		if oc := asMap(params["output_config"]); oc != nil {
			effort = claudeSafeEffort(oc["effort"])
		}
	}

	if requestID == "" {
		return
	}
	reqKey := claudeRequestKey(fileRef, session, requestID)
	claudePutBounded(store, "requests", reqKey, map[string]any{
		"at":     at,
		"model":  model,
		"effort": effort,
	})

	reqGroups := asMap(store["request_groups"])
	if groupKey := asString(reqGroups[reqKey]); groupKey != "" {
		if group := asMap(asMap(store["groups"])[groupKey]); group != nil {
			if at > 0 {
				group["request_at"] = at
			}
			if model != UnknownLabel {
				group["model"] = model
			}
			if effort != UnknownLabel {
				group["effort"] = effort
			}
			claudeEmitGroup(groupKey, group, emit)
			claudeDeleteKey(store, "requests", reqKey)
		}
	}
}

func claudeHandleAssistant(record map[string]any, fileRef string, store map[string]any, emit EmitFunc) {
	message := asMap(record["message"])
	if message == nil {
		return
	}
	session := claudeSession(record)
	requestRef := record["requestRef"]
	if asString(requestRef) == "" {
		requestRef = record["requestId"]
	}
	messageID := message["id"]
	if asString(messageID) == "" && asString(requestRef) == "" {
		if u := asString(record["uuid"]); u != "" {
			messageID = u
		} else {
			messageID = UID("fallback", record["timestamp"], record["apiBlockIndex"])
		}
	}
	key := claudeTurnKey(fileRef, session, requestRef, messageID)
	group := claudeGetGroup(store, key)
	at := ParseTS(record["timestamp"])

	var req map[string]any
	if reqStr := asString(requestRef); reqStr != "" {
		reqKey := claudeRequestKey(fileRef, session, reqStr)
		claudePutBounded(store, "request_groups", reqKey, key)
		reqs := asMap(store["requests"])
		if r := asMap(reqs[reqKey]); r != nil {
			req = r
			claudeDeleteKey(store, "requests", reqKey)
		}
	}

	reqModel := UnknownLabel
	reqEffort := UnknownLabel
	if req != nil {
		if reqAt, ok := StrictInt(req["at"]); ok && reqAt > 0 {
			group["request_at"] = reqAt
		}
		if m := asString(req["model"]); m != "" {
			reqModel = m
		}
		if e := asString(req["effort"]); e != "" {
			reqEffort = e
		}
	}

	msgModel := claudeSafeModel(message["model"])
	if reqModel != UnknownLabel {
		group["model"] = reqModel
	} else if asString(group["model"]) == UnknownLabel && msgModel != UnknownLabel {
		group["model"] = msgModel
	}

	assistEffort := claudeSafeEffort(record["effort"])
	if reqEffort != UnknownLabel {
		group["effort"] = reqEffort
	} else if asString(group["effort"]) == UnknownLabel && assistEffort != UnknownLabel {
		group["effort"] = assistEffort
	}

	prevLastAt, _ := StrictInt(group["last_at"])
	if at > prevLastAt {
		group["last_at"] = at
	}

	if ft, ok := claudeFindFirstTokenMs(record, message); ok {
		group["ttft_ms"] = ft
	}

	claudeUpdateUsage(group, message)

	if content := asSlice(message["content"]); content != nil {
		if group["visible"] == nil {
			group["visible"] = int64(0)
		}
		toolKeys := asMap(group["tool_keys"])
		for idx, rawBlock := range content {
			block := asMap(rawBlock)
			if block == nil {
				continue
			}
			switch asString(block["type"]) {
			case "thinking":
				text, ok := block["thinking"].(string)
				if !ok {
					text, ok = block["text"].(string)
				}
				if ok {
					vis := boolToInt64(strings.TrimSpace(text) != "")
					prev, _ := StrictInt(group["visible"])
					if vis > prev {
						group["visible"] = vis
					}
				}
			case "tool_use":
				toolID := asString(block["id"])
				if toolID == "" {
					toolID = "no-id-" + intToStr(int64(idx))
				}
				toolKey := claudeToolKey(fileRef, session, toolID)
				toolKeys[toolKey] = int64(1)
				group["tool_known"] = true
				tools := asMap(store["tools"])
				tool := asMap(tools[toolKey])
				if tool == nil {
					tool = map[string]any{"g": key, "call_start": int64(0), "end": int64(0)}
					claudePutBounded(store, "tools", toolKey, tool)
				} else {
					tool["g"] = key
				}
			}
		}
	}

	if claudeCompleteStopReasons[asString(message["stop_reason"])] {
		group["tool_known"] = true
	}

	claudeEmitGroup(key, group, emit)
}

func claudeHandleCallStarted(record map[string]any, fileRef string, store map[string]any) {
	session := claudeSession(record)
	toolID := asString(record["toolUseId"])
	if toolID == "" {
		return
	}
	at := ParseTS(record["timestamp"])
	if at <= 0 {
		return
	}
	toolKey := claudeToolKey(fileRef, session, toolID)
	tools := asMap(store["tools"])
	tool := asMap(tools[toolKey])
	if tool == nil {
		tool = map[string]any{"g": "", "call_start": at, "end": int64(0)}
		claudePutBounded(store, "tools", toolKey, tool)
		return
	}
	prev, _ := StrictInt(tool["call_start"])
	if prev == 0 || at < prev {
		tool["call_start"] = at
	}
}

func claudeIntervalForTool(tool map[string]any) ([]any, bool) {
	end, _ := StrictInt(tool["end"])
	start, _ := StrictInt(tool["call_start"])
	if start <= 0 || end <= 0 || end <= start || end-start > MaxIntervalMs {
		return nil, false
	}
	return []any{start, end}, true
}

func claudeHandleUser(record map[string]any, fileRef string, store map[string]any, emit EmitFunc) {
	message := asMap(record["message"])
	if message == nil {
		return
	}
	session := claudeSession(record)
	content := asSlice(message["content"])
	if content == nil {
		return
	}
	resultCount := 0
	for _, rawBlock := range content {
		if b := asMap(rawBlock); b != nil && asString(b["type"]) == "tool_result" {
			resultCount++
		}
	}
	batch := resultCount > 1

	changedGroups := make([]string, 0)
	seenChanged := map[string]bool{}
	tools := asMap(store["tools"])
	groups := asMap(store["groups"])

	for _, rawBlock := range content {
		block := asMap(rawBlock)
		if block == nil || asString(block["type"]) != "tool_result" {
			continue
		}
		toolID := asString(block["tool_use_id"])
		if toolID == "" {
			continue
		}
		toolKey := claudeToolKey(fileRef, session, toolID)
		tool := asMap(tools[toolKey])
		if tool == nil {
			continue
		}
		end := ParseTS(block["completed_at_ms"])
		if end == 0 {
			end = ParseTS(block["timestamp"])
		}
		if end == 0 && !batch {
			end = ParseTS(record["timestamp"])
		}
		if end > 0 {
			prevEnd, _ := StrictInt(tool["end"])
			if prevEnd == 0 || end < prevEnd {
				tool["end"] = end
			}
		}
		if interval, ok := claudeIntervalForTool(tool); ok {
			groupKey := asString(tool["g"])
			if group := asMap(groups[groupKey]); group != nil {
				intervals := asMap(group["intervals"])
				intervals[toolKey] = interval
				if !seenChanged[groupKey] {
					seenChanged[groupKey] = true
					changedGroups = append(changedGroups, groupKey)
				}
				claudeDeleteKey(store, "tools", toolKey)
			}
		}
	}

	for _, gk := range changedGroups {
		if group := asMap(groups[gk]); group != nil {
			claudeEmitGroup(gk, group, emit)
		}
	}
}

// ParseClaude decodes one Claude Code JSONL record and emits zero or more facts.
func ParseClaude(record map[string]any, state map[string]any, emit EmitFunc) {
	if record == nil || state == nil || claudeIsSynthetic(record) {
		return
	}
	fileRef := claudeFileRef(state)
	store := claudeStore(state)
	switch asString(record["type"]) {
	case "api-request":
		claudeHandleRequest(record, fileRef, store, emit)
	case "assistant":
		claudeHandleAssistant(record, fileRef, store, emit)
	case "call-started":
		claudeHandleCallStarted(record, fileRef, store)
	case "user":
		claudeHandleUser(record, fileRef, store, emit)
	}
}
