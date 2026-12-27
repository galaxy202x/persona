package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type historyTool string

const (
	compareTool  historyTool = "weeklyreview_compare"
	trendsTool   historyTool = "weeklyreview_trends"
	followupTool historyTool = "weeklyreview_followups"
	projectTool  historyTool = "weeklyreview_projects"
)

type historyOptions struct {
	query      historyQuery
	showLabels bool
}

var errHistoryArgs = errors.New("use named weeks and the options advertised for this tool")

// Parse only the literal fields defined for this read. Duplicate keys,
// case aliases and nulls must not turn a numerical request into a named one.
func readOptions(tool historyTool, raw json.RawMessage) (historyOptions, error) {
	var options historyOptions
	options.query.length = defaultHistoryWeeks
	if tool == compareTool || tool == projectTool {
		options.query.length = 2
	}
	if len(raw) == 0 {
		return options, nil
	}
	if len(raw) > 1024 {
		return historyOptions{}, errHistoryArgs
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if first, err := decoder.Token(); err != nil || first != json.Delim('{') {
		return historyOptions{}, errHistoryArgs
	}
	seen := map[string]bool{}
	for decoder.More() {
		k, err := decoder.Token()
		key, ok := k.(string)
		if err != nil || !ok || seen[key] {
			return historyOptions{}, errHistoryArgs
		}
		seen[key] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil || bytes.Equal(value, []byte("null")) {
			return historyOptions{}, errHistoryArgs
		}
		switch key {
		case "end_week", "against":
			if key == "against" && tool != compareTool && tool != projectTool {
				return historyOptions{}, errHistoryArgs
			}
			var id string
			if json.Unmarshal(value, &id) != nil || !validWeek(id) {
				return historyOptions{}, errBadPeriod
			}
			if key == "end_week" {
				options.query.end = weekID(id)
			} else {
				options.query.against = weekID(id)
			}
		case "weeks":
			if tool == compareTool || json.Unmarshal(value, &options.query.length) != nil {
				return historyOptions{}, errHistoryArgs
			}
			if options.query.length < 2 || options.query.length > maxHistoryWeeks {
				return historyOptions{}, errBadPeriod
			}
		case "show_titles":
			if tool != followupTool || json.Unmarshal(value, &options.showLabels) != nil {
				return historyOptions{}, errHistoryArgs
			}
		case "show_projects":
			if tool != projectTool || json.Unmarshal(value, &options.showLabels) != nil {
				return historyOptions{}, errHistoryArgs
			}
		default:
			return historyOptions{}, errHistoryArgs
		}
	}
	if last, err := decoder.Token(); err != nil || last != json.Delim('}') {
		return historyOptions{}, errHistoryArgs
	}
	if _, err := decoder.Token(); err != io.EOF {
		return historyOptions{}, errHistoryArgs
	}
	if seen["weeks"] && seen["against"] {
		return historyOptions{}, errHistoryArgs
	}
	if options.query.against.String() != "" && options.query.end.String() != "" && options.query.against.String() >= options.query.end.String() {
		return historyOptions{}, errBadPeriod
	}
	return options, nil
}

// Keep the owner-facing answer independent of model output and the data
// sources used to create the reviews. The only optional capability is an
// inline view for specifically requested labels saved in those reviews.
func (svc *service) historyCall(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if method != "call" {
		return nil, ext.UnknownMethod(ext.MCPToolsNamespace + "." + method)
	}
	var request wire.MCPToolCallParams
	if err := json.Unmarshal(params, &request); err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: errHistoryArgs.Error()}
	}
	tool := historyTool(request.Contribution)
	switch tool {
	case compareTool, trendsTool, followupTool, projectTool:
	default:
		return nil, ext.NoContribution(string(request.Contribution))
	}
	opts, err := readOptions(tool, json.RawMessage(request.Args))
	if err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: err.Error()}
	}
	select {
	case <-svc.ready:
	default:
		return nil, &ext.Error{Code: "unavailable", Message: "Weekly review is starting."}
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	lang := language(svc.lang)
	canDisplay := false
	if info, err := svc.hub.RuntimeInfo(ctx); err == nil {
		lang = language(info.Locale)
		canDisplay = slices.Contains(info.Capabilities, "tool_views")
	}
	points, err := loadHistory(ctx, svc, opts.query)
	if err != nil {
		if errors.Is(err, errBadPeriod) {
			return nil, &ext.Error{Code: "invalid_params", Message: errBadPeriod.Error()}
		}
		if errors.Is(err, errNoHistory) {
			return wire.MCPToolCallResult{Text: textFor(lang, "history_empty")}, nil
		}
		// Do not echo storage errors. They can contain blob keys and raw
		// transport diagnostics that the model does not need.
		return nil, &ext.Error{Code: "unavailable", Message: "Weekly review archive: " + historyFailure(err)}
	}
	return renderHistory(lang, tool, points, opts.showLabels, canDisplay), nil
}
