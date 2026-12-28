package main

import (
	"encoding/json"
	"strconv"
	"strings"
)

const codexModelLimit = 128

var codexToolTypes = map[string]bool{
	"CommandExecution": true,
	"McpToolCall":      true,
	"FileChange":       true,
	"ImageView":        true,
}

type codexToolEntry struct {
	Turn     string
	Start    int64
	End      int64
	Trusted  int64
	ItemHash string
}

func codexBoundedStr(value any) string {
	s, ok := value.(string)
	if !ok || s == "" {
		return ""
	}
	if len(s) > codexModelLimit {
		return s[:codexModelLimit]
	}
	return s
}

func codexSessionID(state map[string]any, payload map[string]any) string {
	raw := payload["id"]
	if raw == nil || raw == "" {
		raw = payload["session_id"]
	}
	if raw != nil {
		if s := scalarString(raw); s != "" {
			return UID("codex-session", s)
		}
	}
	fileRef := asString(state["file"])
	if fileRef == "" {
		fileRef = "unknown-file"
	}
	return UID("codex-session-file", fileRef)
}

func scalarString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number, float64, int, int64:
		if i, ok := StrictInt(x); ok {
			return intToStr(i)
		}
		return ""
	default:
		return ""
	}
}

func intToStr(n int64) string {
	return strconv.FormatInt(n, 10)
}

func codexTurnID(sid string, rawTurn any) string {
	if rawTurn != nil {
		if s := scalarString(rawTurn); s != "" {
			return UID("codex-turn", sid, s)
		}
	}
	return UID("codex-turn", sid, UnknownLabel)
}

func codexSetTurn(state map[string]any, sid string, rawTurn any) {
	if rawTurn != nil && scalarString(rawTurn) != "" {
		state["turn"] = codexTurnID(sid, rawTurn)
	} else if _, ok := state["turn"]; !ok || asString(state["turn"]) == "" {
		state["turn"] = codexTurnID(sid, nil)
	}
}

func codexResetStep(state map[string]any) {
	state["tools"] = []any{}
	state["think_visible"] = int64(0)
}

func codexHasVisibleText(item map[string]any) bool {
	for _, key := range []string{"summary_text", "raw_content"} {
		val := item[key]
		switch x := val.(type) {
		case []any:
			for _, chunk := range x {
				if s, ok := chunk.(string); ok && strings.TrimSpace(s) != "" {
					return true
				}
				if m, ok := chunk.(map[string]any); ok {
					if s, ok := m["text"].(string); ok && strings.TrimSpace(s) != "" {
						return true
					}
				}
			}
		case string:
			if strings.TrimSpace(x) != "" {
				return true
			}
		}
	}
	return false
}

func codexReadTools(state map[string]any) []codexToolEntry {
	raw := asSlice(state["tools"])
	out := make([]codexToolEntry, 0, len(raw))
	for _, item := range raw {
		arr := asSlice(item)
		if len(arr) < 5 {
			continue
		}
		start, _ := StrictInt(arr[1])
		end, _ := StrictInt(arr[2])
		trusted, _ := StrictInt(arr[3])
		out = append(out, codexToolEntry{
			Turn:     asString(arr[0]),
			Start:    start,
			End:      end,
			Trusted:  trusted,
			ItemHash: asString(arr[4]),
		})
	}
	return out
}

func codexWriteTools(state map[string]any, tools []codexToolEntry) {
	out := make([]any, 0, len(tools))
	for _, t := range tools {
		out = append(out, []any{t.Turn, t.Start, t.End, t.Trusted, t.ItemHash})
	}
	state["tools"] = out
}

func codexHandleItemCompleted(state map[string]any, sid string, payload map[string]any) {
	item := asMap(payload["item"])
	if item == nil {
		return
	}
	itemType := asString(item["type"])
	if itemType == "Reasoning" {
		if codexHasVisibleText(item) {
			state["think_visible"] = int64(1)
		}
		return
	}
	if !codexToolTypes[itemType] {
		return
	}

	turn := codexTurnID(sid, payload["turn_id"])
	codexSetTurn(state, sid, payload["turn_id"])

	var itemHash string
	if rawID := item["id"]; rawID != nil {
		if s := scalarString(rawID); s != "" {
			itemHash = UID("codex-item", sid, s)
		}
	}
	tools := codexReadTools(state)
	if itemHash != "" {
		for _, entry := range tools {
			if entry.ItemHash == itemHash {
				return
			}
		}
	}

	start, hasStart := StrictInt(payload["started_at_ms"])
	end, hasEnd := StrictInt(payload["completed_at_ms"])
	trusted := int64(0)
	if hasStart && hasEnd && start > 0 && end >= start {
		trusted = 1
	}
	tools = append(tools, codexToolEntry{
		Turn:     turn,
		Start:    start,
		End:      end,
		Trusted:  trusted,
		ItemHash: itemHash,
	})
	codexWriteTools(state, tools)
}

func codexSig(usage map[string]any) [4]any {
	keys := [4]string{"input_tokens", "output_tokens", "reasoning_output_tokens", "total_tokens"}
	var sig [4]any
	for i, k := range keys {
		if usage != nil {
			if v, ok := StrictInt(usage[k]); ok {
				sig[i] = v
			}
		}
	}
	return sig
}

func codexSigEqual(stored any, sig [4]any) bool {
	arr := asSlice(stored)
	if len(arr) != 4 {
		return false
	}
	for i := 0; i < 4; i++ {
		if arr[i] == nil && sig[i] == nil {
			continue
		}
		if arr[i] == nil || sig[i] == nil {
			return false
		}
		a, okA := StrictInt(arr[i])
		b, okB := StrictInt(sig[i])
		if !okA || !okB || a != b {
			return false
		}
	}
	return true
}

func codexHasOverlap(intervals [][2]int64) int64 {
	for i := 0; i < len(intervals); i++ {
		for j := i + 1; j < len(intervals); j++ {
			if max(intervals[i][0], intervals[j][0]) < min(intervals[i][1], intervals[j][1]) {
				return 1
			}
		}
	}
	return 0
}

func codexHandleTokenCount(state map[string]any, sid string, at int64, payload map[string]any, emit EmitFunc) {
	info := asMap(payload["info"])
	if info == nil {
		return
	}
	last := asMap(info["last_token_usage"])
	if last == nil {
		return
	}
	outVal, hasOut := StrictInt(last["output_tokens"])
	if !hasOut || !validCounter(outVal) {
		return
	}
	total := asMap(info["total_token_usage"])

	cumSig := codexSig(total)
	lastSig := codexSig(last)
	hasCumulative := cumSig[0] != nil || cumSig[1] != nil || cumSig[2] != nil || cumSig[3] != nil
	if hasCumulative {
		if codexSigEqual(state["cum_sig"], cumSig) {
			return
		}
		state["cum_sig"] = []any{cumSig[0], cumSig[1], cumSig[2], cumSig[3]}
	} else if codexSigEqual(state["last_sig"], lastSig) {
		return
	}
	state["last_sig"] = []any{lastSig[0], lastSig[1], lastSig[2], lastSig[3]}

	if rawTurn := payload["turn_id"]; rawTurn != nil && scalarString(rawTurn) != "" {
		state["turn"] = codexTurnID(sid, rawTurn)
	}
	turn := asString(state["turn"])
	if turn == "" {
		turn = codexTurnID(sid, nil)
	}

	tools := codexReadTools(state)
	n := int64(len(tools))

	c := Counters{Steps: 1}

	start, _ := StrictInt(state["step_start"])
	stop, _ := StrictInt(state["call_sent"])
	delete(state, "call_sent")
	if stop == 0 {
		if len(tools) > 0 {
			for _, t := range tools {
				if t.Start > 0 && (stop == 0 || t.Start < stop) {
					stop = t.Start
				}
			}
		} else {
			stop = at
		}
	}
	state["step_start"] = at
	if start > 0 && stop-start > 0 && stop-start <= MaxIntervalMs && stop <= at && outVal > 0 {
		c.EstimateN = 1
		c.EstimateTokens = outVal
		c.EstimateMs = stop - start
	}

	c.OutN = 1
	c.Out = outVal

	if reason, hasReason := StrictInt(last["reasoning_output_tokens"]); hasReason {
		if validCounter(reason) {
			c.ReasonN = 1
			c.Active = boolToInt64(reason > 0)
			c.Reason = reason
			c.Long4 = boolToInt64(reason >= 4000)
			c.Long8 = boolToInt64(reason >= 8000)
		}
	} else {
		tv, _ := StrictInt(state["think_visible"])
		c.VisibleN = 1
		c.Visible = boolToInt64(tv == 1)
	}

	c.ToolN = 1
	c.ToolSteps = boolToInt64(n > 0)
	c.Tools = n
	c.Multi = boolToInt64(n >= 2)
	c.Peak = n

	trusted := make([][2]int64, 0, len(tools))
	for _, t := range tools {
		if t.Trusted == 1 {
			trusted = append(trusted, [2]int64{t.Start, t.End})
		}
	}
	if n >= 2 && int64(len(trusted)) == n {
		c.TimedMulti = 1
		c.Overlap = codexHasOverlap(trusted)
	}

	key := UID(
		"codex-step", sid, turn,
		"cum", cumSig[0], cumSig[1], cumSig[2], cumSig[3],
		"last", lastSig[0], lastSig[1], lastSig[2], lastSig[3],
	)
	model := asString(state["model"])
	if model == "" {
		model = UnknownLabel
	}
	effort := asString(state["effort"])
	if effort == "" {
		effort = UnknownLabel
	}
	emit(key, at, model, effort, c)
	codexResetStep(state)
}

func codexHandleTaskComplete(state map[string]any, sid string, at int64, payload map[string]any, emit EmitFunc) {
	turn := asString(state["turn"])
	if rawTurn := payload["turn_id"]; rawTurn != nil && scalarString(rawTurn) != "" {
		turn = codexTurnID(sid, rawTurn)
	} else if turn == "" {
		turn = codexTurnID(sid, nil)
	}
	ttft, ok := StrictInt(payload["time_to_first_token_ms"])
	if !ok || ttft <= 0 || !validCounter(ttft) {
		return
	}
	if at <= 0 {
		at = ParseTS(payload["completed_at"])
	}
	key := UID("codex-ttft", sid, turn)
	model := asString(state["model"])
	if model == "" {
		model = UnknownLabel
	}
	effort := asString(state["effort"])
	if effort == "" {
		effort = UnknownLabel
	}
	emit(key, at, model, effort, Counters{TTFTN: 1, TTFTMs: ttft})
}

// ParseCodex decodes one Codex rollout JSONL record and emits zero or more facts.
func ParseCodex(rec map[string]any, state map[string]any, emit EmitFunc) {
	if rec == nil || state == nil {
		return
	}
	payload := asMap(rec["payload"])
	if payload == nil {
		return
	}

	at := ParseTS(rec["timestamp"])
	recordType := asString(rec["type"])

	if recordType == "session_meta" {
		sid := codexSessionID(state, payload)
		if asString(state["sid"]) != sid {
			state["sid"] = sid
			delete(state, "turn")
			delete(state, "cum_sig")
			delete(state, "last_sig")
			codexResetStep(state)
		} else {
			state["sid"] = sid
		}
		return
	}

	sid := asString(state["sid"])
	if sid == "" {
		sid = codexSessionID(state, payload)
	}
	state["sid"] = sid

	if recordType == "turn_context" {
		codexSetTurn(state, sid, payload["turn_id"])
		if m := strings.TrimSpace(codexBoundedStr(payload["model"])); m != "" {
			state["model"] = SafeLabel(m, false)
		}
		if e := strings.TrimSpace(codexBoundedStr(payload["effort"])); e != "" {
			state["effort"] = SafeLabel(e, true)
		}
		return
	}

	if recordType == "response_item" {
		pType := asString(payload["type"])
		if (pType == "function_call_output" || pType == "custom_tool_call_output") && at > 0 {
			cs, _ := StrictInt(state["call_sent"])
			if cs == 0 {
				prev, _ := StrictInt(state["step_start"])
				if at > prev {
					state["step_start"] = at
				}
			}
		}
		if (pType == "function_call" || pType == "custom_tool_call") && at > 0 {
			if cs, _ := StrictInt(state["call_sent"]); cs == 0 {
				state["call_sent"] = at
			}
		}
		if pType == "configuration_update" {
			if reasoning := asMap(payload["reasoning"]); reasoning != nil {
				if e := strings.TrimSpace(codexBoundedStr(reasoning["effort"])); e != "" {
					state["effort"] = SafeLabel(e, true)
				}
			}
		}
		return
	}

	if recordType != "event_msg" {
		return
	}

	switch asString(payload["type"]) {
	case "task_started":
		codexResetStep(state)
		state["step_start"] = at
		delete(state, "call_sent")
		rawTurn := payload["turn_id"]
		if rawTurn == nil || scalarString(rawTurn) == "" {
			rawTurn = payload["root_turn_id"]
		}
		codexSetTurn(state, sid, rawTurn)
	case "configuration_update":
		if reasoning := asMap(payload["reasoning"]); reasoning != nil {
			if e := strings.TrimSpace(codexBoundedStr(reasoning["effort"])); e != "" {
				state["effort"] = SafeLabel(e, true)
			}
		}
	case "thread_settings_applied":
		if settings := asMap(payload["thread_settings"]); settings != nil {
			if m := strings.TrimSpace(codexBoundedStr(settings["model"])); m != "" {
				state["model"] = SafeLabel(m, false)
			}
			if e := strings.TrimSpace(codexBoundedStr(settings["reasoning_effort"])); e != "" {
				state["effort"] = SafeLabel(e, true)
			}
		}
	case "item_completed":
		codexHandleItemCompleted(state, sid, payload)
	case "token_count":
		codexHandleTokenCount(state, sid, at, payload, emit)
	case "task_complete":
		delete(state, "step_start")
		delete(state, "call_sent")
		codexHandleTaskComplete(state, sid, at, payload, emit)
	}
}
