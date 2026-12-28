package main

import (
	"strings"
)

var agyEfforts = []string{"xhigh", "max", "high", "medium", "low"}

func agyFileRef(state map[string]any) string {
	if ref := asString(state["file"]); ref != "" {
		return ref
	}
	return UID("antigravity", "unknown-file")
}

func agyEffortAndModel(model string) (string, string) {
	for _, effort := range agyEfforts {
		suffix := "-" + effort
		if strings.HasSuffix(model, suffix) {
			return strings.TrimSuffix(model, suffix), effort
		}
	}
	return model, UnknownLabel
}

func agyPositiveInterval(start, end int64) bool {
	if start <= 0 || end <= 0 || end <= start {
		return false
	}
	return end-start <= MaxIntervalMs
}

// agyStepType normalizes Cortex enum values such as CORTEX_STEP_TYPE_PLANNER_RESPONSE
// to the bare step type used by Antigravity transcripts.
func agyStepType(record map[string]any) string {
	s := strings.ToUpper(strings.TrimSpace(asString(record["type"])))
	return strings.TrimPrefix(s, "CORTEX_STEP_TYPE_")
}

func agyUserIdle(record map[string]any) bool {
	source := strings.ToUpper(asString(record["source"]))
	kind := agyStepType(record)
	return source == "USER_EXPLICIT" || kind == "USER_INPUT"
}

// agyStatusOK accepts the terminal success statuses in both bare and Cortex-prefixed forms,
// including an empty status (the producer omitted it).
func agyStatusOK(status any) bool {
	if status == nil {
		return true
	}
	s := strings.ToUpper(strings.TrimSpace(asString(status)))
	s = strings.TrimPrefix(s, "CORTEX_STEP_STATUS_")
	switch s {
	case "", "DONE", "COMPLETED", "SUCCESS", "FINISHED":
		return true
	default:
		return false
	}
}

func agyResponseKey(fileRef string, record map[string]any, rawTS any) string {
	step, hasStep := record["step_index"]
	tsVal := rawTS
	if tsVal == nil {
		tsVal = record["created_at"]
	}
	hasTS := tsVal != nil && (asString(tsVal) != "" || ParseTS(tsVal) > 0)
	if (!hasStep || step == nil) && !hasTS {
		return UID(fileRef, "agy", "anonymous")
	}
	stepVal := any("-")
	if hasStep && step != nil {
		if n, ok := StrictInt(step); ok {
			stepVal = n
		} else {
			stepVal = step
		}
	}
	return UID(fileRef, "agy", stepVal, tsVal)
}

func agyBaseMetrics(output int64, hasOut bool, visible int64, toolCount int64) Counters {
	c := Counters{
		Steps:     1,
		VisibleN:  1,
		Visible:   visible,
		ToolN:     1,
		ToolSteps: boolToInt64(toolCount > 0),
		Tools:     toolCount,
		Multi:     boolToInt64(toolCount >= 2),
		Peak:      toolCount,
	}
	if hasOut {
		c.OutN = 1
		c.Out = output
	}
	return c
}

// ParseAntigravity decodes one Antigravity transcript JSONL record and emits zero or more facts.
func ParseAntigravity(record map[string]any, state map[string]any, emit EmitFunc) {
	if record == nil || state == nil {
		return
	}
	fileRef := agyFileRef(state)
	rawTS := record["created_at"]
	now := ParseTS(rawTS)
	if now == 0 {
		rawTS = record["updated_at"]
		now = ParseTS(rawTS)
	}

	if pending := asMap(state["agy_pending"]); pending != nil {
		start, _ := StrictInt(pending["at"])
		outVal, hasOut := StrictInt(pending["out"])
		if agyStatusOK(record["status"]) && !agyUserIdle(record) && hasOut && validCounter(outVal) && agyPositiveInterval(start, now) {
			c := agyCountersFromMap(asMap(pending["metrics"]))
			c.EstimateN = 1
			c.EstimateTokens = outVal
			c.EstimateMs = now - start
			model := asString(pending["model"])
			if model == "" {
				model = UnknownLabel
			}
			effort := asString(pending["effort"])
			if effort == "" {
				effort = UnknownLabel
			}
			emit(asString(pending["key"]), start, model, effort, c)
		}
		delete(state, "agy_pending")
	}

	if agyStepType(record) != "PLANNER_RESPONSE" {
		return
	}
	if !agyStatusOK(record["status"]) {
		return
	}

	rawOut, exists := record["output_tokens"]
	if !exists || rawOut == nil {
		if usage := asMap(record["usage"]); usage != nil {
			rawOut = usage["output_tokens"]
		}
	}
	output, hasOut := StrictInt(rawOut)
	if hasOut && !validCounter(output) {
		hasOut = false
		output = 0
	}

	thinking, ok := record["thinking"].(string)
	visible := boolToInt64(ok && strings.TrimSpace(thinking) != "")

	var toolCount int64
	if tools := asSlice(record["tool_calls"]); tools != nil {
		toolCount = int64(len(tools))
	}

	rawModel := strings.TrimSpace(asString(record["model"]))
	model, effort := agyEffortAndModel(rawModel)
	model = SafeLabel(model, false)
	effort = SafeLabel(effort, true)
	key := agyResponseKey(fileRef, record, rawTS)
	metrics := agyBaseMetrics(output, hasOut, visible, toolCount)

	emit(key, now, model, effort, metrics)

	if hasOut && toolCount > 0 {
		state["agy_pending"] = map[string]any{
			"key":     key,
			"at":      now,
			"model":   model,
			"effort":  effort,
			"out":     output,
			"metrics": agyCountersToMap(metrics),
		}
	} else {
		delete(state, "agy_pending")
	}
}

func agyCountersToMap(c Counters) map[string]any {
	return map[string]any{
		"steps":      c.Steps,
		"out_n":      c.OutN,
		"out":        c.Out,
		"visible_n":  c.VisibleN,
		"visible":    c.Visible,
		"tool_n":     c.ToolN,
		"tool_steps": c.ToolSteps,
		"tools":      c.Tools,
		"multi":      c.Multi,
		"peak":       c.Peak,
	}
}

func agyCountersFromMap(m map[string]any) Counters {
	if m == nil {
		return Counters{}
	}
	get := func(k string) int64 {
		v, _ := StrictInt(m[k])
		return v
	}
	return Counters{
		Steps:     get("steps"),
		OutN:      get("out_n"),
		Out:       get("out"),
		VisibleN:  get("visible_n"),
		Visible:   get("visible"),
		ToolN:     get("tool_n"),
		ToolSteps: get("tool_steps"),
		Tools:     get("tools"),
		Multi:     get("multi"),
		Peak:      get("peak"),
	}
}
