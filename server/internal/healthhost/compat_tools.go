package healthhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
)

// Private CLAIMED-plugin tool endpoints. The host keeps the historical health_intake/health_strength tool names
// and their model-facing contract; only the implementation moves behind these routes.
const (
	compatToolsIntakeSuffix    = "/tools/intake"
	compatToolsStrengthSuffix  = "/tools/strength"
	compatCardsActionSuffix    = "/cards/action"
	compatWorkoutsReportSuffix = "/workouts/report"
)

// CompatHTTPError is a plugin-reported private-surface failure. Status carries the HTTP status so the assistant can
// map card outcomes (404 not_found, 400 invalid_draft) without parsing messages.
type CompatHTTPError struct {
	status  int
	code    string
	message string
}

func (e *CompatHTTPError) Error() string {
	if e.message != "" {
		return e.message
	}
	return fmt.Sprintf("health plugin returned HTTP %d (%s)", e.status, e.code)
}

// Status is the plugin HTTP status.
func (e *CompatHTTPError) Status() int { return e.status }

// ToolCompat is the host-side client for the claimed plugin's tool, card and report endpoints.
type ToolCompat struct {
	transport CompatTransport
}

// NewToolCompat adapts the extension transport; a nil transport fails every call closed.
func NewToolCompat(source any) ToolCompat {
	transport, _ := source.(CompatTransport)
	return ToolCompat{transport: transport}
}

func (c ToolCompat) post(ctx context.Context, suffix string, body any) ([]byte, int, error) {
	if c.transport == nil {
		return nil, 0, errors.New("claimed Health plugin transport is unavailable")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, 0, err
	}
	req, err := newCompatRequest(ctx, http.MethodPost, suffix, bytes.NewReader(raw))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	answer := httptest.NewRecorder()
	if err := dispatchCompat(c.transport, answer, req, suffix); err != nil {
		return nil, 0, err
	}
	if answer.Code >= 400 {
		var failure struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		_ = json.Unmarshal(answer.Body.Bytes(), &failure)
		return nil, answer.Code, &CompatHTTPError{status: answer.Code, code: failure.Code, message: failure.Error}
	}
	return answer.Body.Bytes(), answer.Code, nil
}

// toolCallRequest is the envelope for the legacy health_intake/health_strength tools. args stays the exact legacy
// argument object; the host never interprets or re-derives space/conversation/installation from it.
type toolCallRequest struct {
	Action         string          `json:"action"`
	Args           json.RawMessage `json:"args"`
	ConversationID string          `json:"conversation_id"`
	Locale         string          `json:"locale"`
}

type toolCallResponse struct {
	OK     bool           `json:"ok"`
	Result string         `json:"result"`
	Draft  *toolCardDraft `json:"draft,omitempty"`
	Error  string         `json:"error"`
	Code   string         `json:"code"`
}

// toolCardDraft is the strength card projection the plugin asks the host to display. The host owns the live
// assistant_views row so later actions can CAS-update it.
type toolCardDraft struct {
	DraftID        string          `json:"draft_id"`
	CardID         string          `json:"card_id"`
	Version        int64           `json:"version"`
	ConversationID string          `json:"conversation_id"`
	View           json.RawMessage `json:"view"`
}

// ToolCardDraft is the host-side card projection; fields stay private to keep the domain package record-free.
type ToolCardDraft struct {
	draft toolCardDraft
}

// CardID is the Manager-owned Assistant view id.
func (d ToolCardDraft) CardID() string { return d.draft.CardID }

// DraftID is the plugin-owned draft id.
func (d ToolCardDraft) DraftID() string { return d.draft.DraftID }

// Version is the draft's view version.
func (d ToolCardDraft) Version() int64 { return d.draft.Version }

// ConversationID is the conversation the plugin scoped the draft to.
func (d ToolCardDraft) ConversationID() string { return d.draft.ConversationID }

// View is the raw Assistant view JSON.
func (d ToolCardDraft) View() json.RawMessage { return d.draft.View }

// ToolCallResult is the model-facing output plus an optional card projection.
type ToolCallResult struct {
	result string
	draft  *ToolCardDraft
}

// Result is the model-facing tool output.
func (r ToolCallResult) Result() string { return r.result }

// Draft is the optional card projection.
func (r ToolCallResult) Draft() *ToolCardDraft { return r.draft }

// InvokeTool forwards one legacy tool call and returns its model-facing string and optional card.
func (c ToolCompat) InvokeTool(ctx context.Context, suffix, conversationID, locale string, args json.RawMessage) (ToolCallResult, error) {
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	var action struct {
		Action string `json:"action"`
	}
	_ = json.Unmarshal(args, &action)
	body, status, err := c.post(ctx, suffix, toolCallRequest{
		Action: action.Action, Args: args, ConversationID: conversationID, Locale: locale,
	})
	if err != nil {
		return ToolCallResult{}, err
	}
	var out toolCallResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return ToolCallResult{}, fmt.Errorf("health plugin tool response is invalid (HTTP %d): %w", status, err)
	}
	if !out.OK {
		if out.Error != "" {
			return ToolCallResult{}, &CompatHTTPError{status: status, code: out.Code, message: out.Error}
		}
		return ToolCallResult{}, fmt.Errorf("health plugin tool failed (HTTP %d)", status)
	}
	var draft *ToolCardDraft
	if out.Draft != nil {
		draft = &ToolCardDraft{draft: *out.Draft}
	}
	return ToolCallResult{result: out.Result, draft: draft}, nil
}

// InvokeNamedTool maps a historical host tool name to its claimed plugin endpoint.
func (c ToolCompat) InvokeNamedTool(ctx context.Context, toolName, conversationID, locale string, args json.RawMessage) (ToolCallResult, error) {
	suffix := compatToolsIntakeSuffix
	if toolName == StrengthTool {
		suffix = compatToolsStrengthSuffix
	}
	return c.InvokeTool(ctx, suffix, conversationID, locale, args)
}

// cardActionRequest settles one declared strength card action in the plugin.
type cardActionRequest struct {
	CardID         string `json:"card_id"`
	ConversationID string `json:"conversation_id"`
	Action         string `json:"action"`
	Version        int64  `json:"version"`
	ClientMsgID    string `json:"client_msg_id"`
	Declared       bool   `json:"declared"`
	Locale         string `json:"locale"`
}

// CardActionRequest is the host-owned settlement input.
type CardActionRequest struct {
	cardID         string
	conversationID string
	action         string
	version        int64
	clientMsgID    string
	declared       bool
	locale         string
}

// NewCardActionRequest builds a settlement request from verified host facts.
func NewCardActionRequest(cardID, conversationID, action string, version int64, clientMsgID string, declared bool, locale string) CardActionRequest {
	return CardActionRequest{
		cardID: cardID, conversationID: conversationID, action: action, version: version,
		clientMsgID: clientMsgID, declared: declared, locale: locale,
	}
}

// cardSettlementWire is the plugin's receipt and projected view JSON.
type cardSettlementWire struct {
	Outcome   string          `json:"outcome"`
	Action    string          `json:"action"`
	CommandID string          `json:"command_id"`
	At        string          `json:"at"`
	Version   int64           `json:"version"`
	Receipt   json.RawMessage `json:"receipt"`
	View      json.RawMessage `json:"view"`
}

// CardSettlement is the plugin's receipt and the full projected view the host CAS-persists.
type CardSettlement struct {
	wire cardSettlementWire
}

// Outcome is done/answered/changed/invalid_draft/not_found.
func (s CardSettlement) Outcome() string { return s.wire.Outcome }

// Action is the settled action id.
func (s CardSettlement) Action() string { return s.wire.Action }

// CommandID is the plugin command id used as the action row client id.
func (s CardSettlement) CommandID() string { return s.wire.CommandID }

// At is the settlement timestamp (RFC3339).
func (s CardSettlement) At() string { return s.wire.At }

// Version is the settled view version.
func (s CardSettlement) Version() int64 { return s.wire.Version }

// View is the projected view JSON (nil when the plugin changed no view).
func (s CardSettlement) View() json.RawMessage { return s.wire.View }

// NewCardSettlement builds a settlement from receipt values (host adapters and tests).
func NewCardSettlement(outcome, action, commandID, at string, version int64, view json.RawMessage) CardSettlement {
	return CardSettlement{wire: cardSettlementWire{
		Outcome: outcome, Action: action, CommandID: commandID, At: at, Version: version, View: view,
	}}
}

// SettleCard posts the card action and returns the settlement and projected view.
func (c ToolCompat) SettleCard(ctx context.Context, in CardActionRequest) (CardSettlement, error) {
	body, _, err := c.post(ctx, compatCardsActionSuffix, cardActionRequest{
		CardID: in.cardID, ConversationID: in.conversationID, Action: in.action, Version: in.version,
		ClientMsgID: in.clientMsgID, Declared: in.declared, Locale: in.locale,
	})
	if err != nil {
		return CardSettlement{}, err
	}
	var out cardSettlementWire
	if err := json.Unmarshal(body, &out); err != nil {
		return CardSettlement{}, fmt.Errorf("health plugin card response is invalid: %w", err)
	}
	return CardSettlement{wire: out}, nil
}

// workoutReportRequest asks the plugin to render the scheduled workout report.
type workoutReportRequest struct {
	WorkoutID string `json:"workout_id"`
	Locale    string `json:"locale"`
}

// workoutReportWire is the rendered prompt and the scheduled start day.
type workoutReportWire struct {
	Prompt   string `json:"prompt"`
	StartDay string `json:"start_day"`
	Found    bool   `json:"found"`
}

// WorkoutReportResult is the host-side report answer.
type WorkoutReportResult struct {
	wire workoutReportWire
}

// Prompt is the rendered report text.
func (r WorkoutReportResult) Prompt() string { return r.wire.Prompt }

// StartDay is the scheduled day (YYYY-MM-DD).
func (r WorkoutReportResult) StartDay() string { return r.wire.StartDay }

// Found says whether the workout exists in the plugin.
func (r WorkoutReportResult) Found() bool { return r.wire.Found }

// WorkoutReport renders one workout report through the claimed plugin.
func (c ToolCompat) WorkoutReport(ctx context.Context, workoutID, locale string) (WorkoutReportResult, error) {
	body, _, err := c.post(ctx, compatWorkoutsReportSuffix, workoutReportRequest{WorkoutID: workoutID, Locale: locale})
	if err != nil {
		return WorkoutReportResult{}, err
	}
	var out workoutReportWire
	if err := json.Unmarshal(body, &out); err != nil {
		return WorkoutReportResult{}, fmt.Errorf("health plugin report response is invalid: %w", err)
	}
	return WorkoutReportResult{wire: out}, nil
}
