package models

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"strings"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// maxReportedModelLen bounds ProviderModel.ReportedModel in runes.
const maxReportedModelLen = 256

// checkReportedModel validates a user- or probe-supplied upstream echoed model ID.
// Empty is valid (it clears or leaves the expectation unset).
func checkReportedModel(modelID, raw string) error {
	if hasControlRune(raw) {
		return i18n.Err("assistant-models_launchers.err_model_reported_invalid", i18n.Args{"model": modelID, "max": maxReportedModelLen})
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if len([]rune(s)) > maxReportedModelLen {
		return i18n.Err("assistant-models_launchers.err_model_reported_invalid", i18n.Args{"model": modelID, "max": maxReportedModelLen})
	}
	return nil
}

func hasControlRune(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// sanitizeReportedModel normalizes a model ID observed in an upstream probe response.
// Returns "" when absent, a placeholder (such as "<synthetic>"), over-long, or containing control characters.
func sanitizeReportedModel(raw string) string {
	if hasControlRune(raw) {
		return ""
	}
	s := strings.TrimSpace(raw)
	if s == "" || len([]rune(s)) > maxReportedModelLen {
		return ""
	}
	if len(s) >= 2 && s[0] == '<' && s[len(s)-1] == '>' {
		return ""
	}
	return s
}

// extractMessagesReportedModel extracts the upstream echoed model ID from a successful Anthropic Messages probe body.
// Gateways normally return a JSON message object, though some proxies return SSE even when stream is omitted.
// Missing or unparseable payloads return "" and never fail a passing probe.
func extractMessagesReportedModel(raw []byte) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	if trimmed[0] == '{' {
		var doc struct {
			Model   string `json:"model"`
			Message struct {
				Model string `json:"model"`
			} `json:"message"`
		}
		if json.Unmarshal(trimmed, &doc) == nil {
			if m := sanitizeReportedModel(cmp.Or(doc.Model, doc.Message.Model)); m != "" {
				return m
			}
		}
		return ""
	}
	var reported string
	_ = ai.SSEEvents(bytes.NewReader(trimmed), func(data string) bool {
		var ev struct {
			Type    string `json:"type"`
			Model   string `json:"model"`
			Message struct {
				Model string `json:"model"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			return false
		}
		if m := sanitizeReportedModel(cmp.Or(ev.Message.Model, ev.Model)); m != "" {
			reported = m
			return true
		}
		return false
	})
	return reported
}

// responsesProbeResult reads a Responses API SSE stream for both completion and any echoed response model ID.
func responsesProbeResult(body io.Reader) (ok bool, reported string) {
	completed := false
	err := ai.SSEEvents(io.LimitReader(body, 8<<20), func(data string) bool {
		var event struct {
			Type     string `json:"type"`
			Model    string `json:"model"`
			Response struct {
				Model string `json:"model"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(data), &event) != nil {
			return false
		}
		if m := sanitizeReportedModel(cmp.Or(event.Response.Model, event.Model)); m != "" {
			reported = m
		}
		switch event.Type {
		case "response.completed":
			completed = true
			return true
		case "response.failed", "response.incomplete", "error":
			return true
		}
		return false
	})
	if err != nil || !completed {
		return false, ""
	}
	return true, reported
}

// chatProbeResult follows a Chat Completions SSE stream's first choice to a terminal event and captures any echoed model ID.
func chatProbeResult(body io.Reader) (ok bool, reported string) {
	sc := bufio.NewScanner(io.LimitReader(body, 8<<20))
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	finished, hasText := false, false
	var lines []string
	// An SSE event can span several data lines. A terminal result returns stop=true.
	consume := func() (stop, success bool) {
		if len(lines) == 0 {
			return false, false
		}
		data := strings.Join(lines, "\n")
		lines = nil
		if strings.TrimSpace(data) == "[DONE]" {
			return true, hasText
		}
		var event struct {
			Model   string          `json:"model"`
			Error   json.RawMessage `json:"error"`
			Choices []struct {
				Index        int    `json:"index"`
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content string `json:"content"`
					Refusal string `json:"refusal"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(data), &event) != nil || len(event.Error) > 0 && string(event.Error) != "null" {
			return true, false
		}
		if m := sanitizeReportedModel(event.Model); m != "" {
			reported = m
		}
		for _, choice := range event.Choices {
			if choice.Index != 0 {
				continue
			}
			if choice.FinishReason == "content_filter" || choice.Delta.Refusal != "" {
				return true, false
			}
			hasText = hasText || strings.TrimSpace(choice.Delta.Content) != ""
			finished = finished || choice.FinishReason != ""
		}
		return false, false
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if stop, success := consume(); stop {
				if !success {
					return false, ""
				}
				return true, reported
			}
			continue
		}
		if data, ok := strings.CutPrefix(line, "data:"); ok {
			lines = append(lines, strings.TrimPrefix(data, " "))
		}
	}
	if sc.Err() != nil {
		return false, ""
	}
	if stop, success := consume(); stop {
		if !success {
			return false, ""
		}
		return true, reported
	}
	if !hasText || !finished {
		return false, ""
	}
	return true, reported
}

// launcherReportedModels collects configured pick -> expected upstream echoed model mappings for l.
// Returns nil when no model on l declares ReportedModel.
func launcherReportedModels(l StoredLauncher) map[string]string {
	var out map[string]string
	for _, m := range l.Models {
		id := strings.TrimSpace(m.ID)
		rep := sanitizeReportedModel(m.ReportedModel)
		if id == "" || rep == "" {
			continue
		}
		if out == nil {
			out = make(map[string]string)
		}
		out[id] = rep
	}
	if len(out) == 0 {
		return nil
	}
	lookup := func(target string) string {
		target = strings.TrimSpace(target)
		if target == "" {
			return ""
		}
		if rep, ok := out[target]; ok {
			return rep
		}
		trimmed := proto.TrimModelWindow(target)
		if trimmed != target {
			if rep, ok := out[trimmed]; ok {
				return rep
			}
		}
		for id, rep := range out {
			if strings.EqualFold(id, target) || (trimmed != target && strings.EqualFold(id, trimmed)) {
				return rep
			}
		}
		return ""
	}
	for _, slot := range [][2]string{
		{"default", l.Model},
		{"opus", l.OpusModel},
		{"sonnet", l.SonnetModel},
		{"haiku", l.HaikuModel},
		{"fable", l.FableModel},
	} {
		if _, exists := out[slot[0]]; exists {
			continue
		}
		if rep := lookup(slot[1]); rep != "" {
			out[slot[0]] = rep
		}
	}
	return out
}

// PrepareAssistantModel attaches a conversation's persisted pick and reconciles its requested model and folded effort.
func PrepareAssistantModel(sess *proto.Session, pick *proto.ModelPick) {
	sess.ModelPick = pick
	FillRequestedModel(sess)
	ReconcileFoldedEffort(sess)
}

// DecorateReportedModels attaches each session launcher's configured pick -> reported_model map to list (#43195).
// Covers both Assistant conversations and ordinary Agent sessions without touching RequestedModel or Item.Model.
// Sessions whose launcher has no configured reported_model remain unallocated (Hierarchy untouched when empty).
func (c *Component) DecorateReportedModels(ctx context.Context, list []proto.Session) {
	if len(list) == 0 {
		return
	}
	view, ok := c.managedLaunchersView(ctx)
	if !ok {
		return
	}
	for i := range list {
		list[i].SetReportedModels(view.reportedModelsFor(list[i].Launcher))
	}
}
