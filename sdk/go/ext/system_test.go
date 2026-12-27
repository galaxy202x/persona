package ext

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestUIRequestWidgetAndFamily(t *testing.T) {
	var nilReq *UIRequest
	if nilReq.Widget() {
		t.Fatal("nil UIRequest must not be a widget")
	}
	if got := nilReq.Family(); got != "" {
		t.Fatalf("nil UIRequest.Family() = %q, want empty", got)
	}

	tests := []struct {
		name       string
		req        *UIRequest
		wantWidget bool
		wantFamily string
	}{
		{
			name:       "widget with medium family",
			req:        &UIRequest{UIParams: wire.UIParams{Placement: wire.PlacementWidget, Size: "medium"}},
			wantWidget: true,
			wantFamily: "medium",
		},
		{
			name:       "widget with accessory_circular family",
			req:        &UIRequest{UIParams: wire.UIParams{Placement: wire.PlacementWidget, Size: "accessory_circular"}},
			wantWidget: true,
			wantFamily: "accessory_circular",
		},
		{
			name:       "widget with empty size",
			req:        &UIRequest{UIParams: wire.UIParams{Placement: wire.PlacementWidget}},
			wantWidget: true,
			wantFamily: "",
		},
		{
			name:       "non-widget placement ignores size",
			req:        &UIRequest{UIParams: wire.UIParams{Placement: "nav_page", Size: "large"}},
			wantWidget: false,
			wantFamily: "",
		},
		{
			name:       "zero value request",
			req:        &UIRequest{},
			wantWidget: false,
			wantFamily: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.req.Widget(); got != tc.wantWidget {
				t.Errorf("Widget() = %v, want %v", got, tc.wantWidget)
			}
			if got := tc.req.Family(); got != tc.wantFamily {
				t.Errorf("Family() = %q, want %q", got, tc.wantFamily)
			}
		})
	}
}

func TestValidateQuickEnvelope(t *testing.T) {
	zero := int64(0)
	fortyTwo := int64(42)
	validOpMin := wire.QuickOperationID("12345678")
	validOpMax := wire.QuickOperationID(strings.Repeat("a", 128))
	validOpChars := wire.QuickOperationID("op.2026_12-26:run")

	tests := []struct {
		name        string
		req         *wire.QuickRequest
		wantErrPart string
	}{
		{
			name: "snapshot clean",
			req:  &wire.QuickRequest{Mode: wire.QuickModeSnapshot},
		},
		{
			name:        "snapshot rejects operation_id",
			req:         &wire.QuickRequest{Mode: wire.QuickModeSnapshot, OperationID: validOpMin},
			wantErrPart: "snapshot takes no",
		},
		{
			name:        "snapshot rejects ticket",
			req:         &wire.QuickRequest{Mode: wire.QuickModeSnapshot, Ticket: "ticket_one"},
			wantErrPart: "snapshot takes no",
		},
		{
			name:        "snapshot rejects occurrence_ref",
			req:         &wire.QuickRequest{Mode: wire.QuickModeSnapshot, OccurrenceRef: "occurrence_one"},
			wantErrPart: "snapshot takes no",
		},
		{
			name:        "snapshot rejects input",
			req:         &wire.QuickRequest{Mode: wire.QuickModeSnapshot, Input: &wire.QuickInput{}},
			wantErrPart: "snapshot takes no",
		},
		{
			name: "prepare min length operation_id with empty input",
			req:  &wire.QuickRequest{Mode: wire.QuickModePrepare, OperationID: validOpMin, Input: &wire.QuickInput{}},
		},
		{
			name: "execute max length operation_id with option_id",
			req:  &wire.QuickRequest{Mode: wire.QuickModeExecute, OperationID: validOpMax, Ticket: "tk", Input: &wire.QuickInput{OptionID: "option_one"}},
		},
		{
			name: "receipt with allowed punctuation and zero integer input",
			req:  &wire.QuickRequest{Mode: wire.QuickModeReceipt, OperationID: validOpChars, Input: &wire.QuickInput{Integer: &zero}},
		},
		{
			name: "prepare with max length valid UTF-8 text (8192 bytes)",
			req:  &wire.QuickRequest{Mode: wire.QuickModePrepare, OperationID: validOpMin, Input: &wire.QuickInput{Text: strings.Repeat("x", 8192)}},
		},
		{
			name:        "prepare rejects short operation_id (7 chars)",
			req:         &wire.QuickRequest{Mode: wire.QuickModePrepare, OperationID: "1234567"},
			wantErrPart: "operation id is invalid",
		},
		{
			name:        "execute rejects long operation_id (129 chars)",
			req:         &wire.QuickRequest{Mode: wire.QuickModeExecute, OperationID: wire.QuickOperationID(strings.Repeat("a", 129))},
			wantErrPart: "operation id is invalid",
		},
		{
			name:        "receipt rejects illegal chars in operation_id",
			req:         &wire.QuickRequest{Mode: wire.QuickModeReceipt, OperationID: "op/with space"},
			wantErrPart: "operation id is invalid",
		},
		{
			name:        "unknown mode rejected",
			req:         &wire.QuickRequest{Mode: "cancel", OperationID: validOpMin},
			wantErrPart: "unknown quick mode",
		},
		{
			name:        "empty mode rejected",
			req:         &wire.QuickRequest{Mode: ""},
			wantErrPart: "unknown quick mode",
		},
		{
			name:        "input rejects option_id and integer together",
			req:         &wire.QuickRequest{Mode: wire.QuickModePrepare, OperationID: validOpMin, Input: &wire.QuickInput{OptionID: "a", Integer: &zero}},
			wantErrPart: "one valid value",
		},
		{
			name:        "input rejects integer and text together",
			req:         &wire.QuickRequest{Mode: wire.QuickModeExecute, OperationID: validOpMin, Input: &wire.QuickInput{Integer: &fortyTwo, Text: "hi"}},
			wantErrPart: "one valid value",
		},
		{
			name:        "input rejects option_id and text together",
			req:         &wire.QuickRequest{Mode: wire.QuickModeExecute, OperationID: validOpMin, Input: &wire.QuickInput{OptionID: "a", Text: "hi"}},
			wantErrPart: "one valid value",
		},
		{
			name:        "input rejects invalid UTF-8 text",
			req:         &wire.QuickRequest{Mode: wire.QuickModeExecute, OperationID: validOpMin, Input: &wire.QuickInput{Text: string([]byte{0xff, 0xfe})}},
			wantErrPart: "one valid value",
		},
		{
			name:        "input rejects text over 8192 bytes",
			req:         &wire.QuickRequest{Mode: wire.QuickModeExecute, OperationID: validOpMin, Input: &wire.QuickInput{Text: strings.Repeat("x", 8193)}},
			wantErrPart: "one valid value",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateQuickEnvelope(tc.req)
			if tc.wantErrPart == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			var e *Error
			if !errors.As(err, &e) || e.Code != "invalid" || !strings.Contains(e.Message, tc.wantErrPart) {
				t.Fatalf("err = %#v, want invalid error containing %q", err, tc.wantErrPart)
			}
		})
	}
}

func TestShortcutDispatchBoundariesAndConcurrency(t *testing.T) {
	var quickCalled atomic.Bool
	h, _ := startWithHub(t, Program{
		ID:      "example",
		Version: "1.0.0",
		Shortcuts: map[string]Shortcut{
			"nil_result": func(_ context.Context, r *ShortcutRequest) (*wire.ShortcutResult, error) {
				if r.Values == nil {
					return nil, errors.New("Values must be initialized to non-nil map")
				}
				if r.Hub == nil {
					return nil, errors.New("Hub must be injected")
				}
				return nil, nil
			},
			"err_shortcut": func(_ context.Context, _ *ShortcutRequest) (*wire.ShortcutResult, error) {
				return nil, &Error{Code: "rate_limited", Message: "slow down"}
			},
			"quick_echo": func(_ context.Context, r *ShortcutRequest) (*wire.ShortcutResult, error) {
				quickCalled.Store(true)
				if r.Quick == nil {
					return &wire.ShortcutResult{Text: "plain:" + r.Values["k"]}, nil
				}
				return &wire.ShortcutResult{Text: r.Quick.Mode + ":" + string(r.Quick.OperationID)}, nil
			},
			"notify_hub": func(_ context.Context, r *ShortcutRequest) (*wire.ShortcutResult, error) {
				if err := r.Hub.Invalidate("widget_home"); err != nil {
					return nil, err
				}
				return &wire.ShortcutResult{Text: "notified"}, nil
			},
			"nil_handler": nil,
		},
	})

	// 1. Unknown method on shortcut namespace.
	h.send(`{"id":"1","method":"shortcut.describe","params":{"contribution":"quick_echo"}}`)
	if f := h.answers(1)["1"]; f.Error == nil || f.Error.Code != wire.ErrorCodeUnknownMethod {
		t.Fatalf("unknown method = %+v", f)
	}

	// 2. Malformed JSON params.
	h.send(`{"id":"2","method":"shortcut.run","params":{"contribution":123}}`)
	if f := h.answers(1)["2"]; f.Error == nil || f.Error.Code != "invalid" {
		t.Fatalf("malformed params = %+v", f)
	}

	// 3. Unknown contribution and nil handler both return no_contribution without panic.
	h.send(
		`{"id":"3","method":"shortcut.run","params":{"contribution":"missing"}}`,
		`{"id":"4","method":"shortcut.run","params":{"contribution":"nil_handler"}}`,
	)
	ans := h.answers(2)
	if ans["3"].Error == nil || ans["3"].Error.Code != wire.ErrorCodeNoContribution {
		t.Fatalf("missing contribution = %+v", ans["3"])
	}
	if ans["4"].Error == nil || ans["4"].Error.Code != wire.ErrorCodeNoContribution {
		t.Fatalf("nil handler = %+v", ans["4"])
	}

	// 4. Nil values map is initialized and nil (*ShortcutResult, nil) becomes {}.
	h.send(`{"id":"5","method":"shortcut.run","params":{"contribution":"nil_result"}}`)
	if f := h.answers(1)["5"]; f.Error != nil || string(f.Result) != "{}" {
		t.Fatalf("nil_result = %+v (result=%s)", f, f.Result)
	}

	// 5. Handler error propagates with code.
	h.send(`{"id":"6","method":"shortcut.run","params":{"contribution":"err_shortcut"}}`)
	if f := h.answers(1)["6"]; f.Error == nil || f.Error.Code != "rate_limited" || f.Error.Message != "slow down" {
		t.Fatalf("err_shortcut = %+v", f)
	}

	// 6. Invalid quick envelope rejected before handler runs.
	h.send(`{"id":"7","method":"shortcut.run","params":{"contribution":"quick_echo","quick":{"mode":"snapshot","ticket":"bad"}}}`)
	if f := h.answers(1)["7"]; f.Error == nil || f.Error.Code != "invalid" {
		t.Fatalf("invalid quick = %+v", f)
	}
	if quickCalled.Load() {
		t.Fatal("handler must not be called when quick envelope is invalid")
	}

	// 7. Valid quick envelope reaches handler.
	h.send(`{"id":"8","method":"shortcut.run","params":{"contribution":"quick_echo","quick":{"mode":"execute","operation_id":"operation_12345678"}}}`)
	if f := h.answers(1)["8"]; f.Error != nil {
		t.Fatalf("valid quick = %+v", f)
	} else {
		var res wire.ShortcutResult
		if err := json.Unmarshal(f.Result, &res); err != nil || res.Text != "execute:operation_12345678" {
			t.Fatalf("valid quick result = %s, err=%v", f.Result, err)
		}
	}

	// 8. Handler can use injected Hub.
	h.send(`{"id":"9","method":"shortcut.run","params":{"contribution":"notify_hub"}}`)
	var gotEvent bool
	var gotAnswer frame
	for !gotEvent || gotAnswer.ID == "" {
		f := h.next()
		if f.Event == "ui.invalidate" {
			gotEvent = true
			assertJSONRawEqual(t, f.Params, `{"contribution":"widget_home"}`)
		} else if f.ID == "9" {
			gotAnswer = f
		}
	}
	if gotAnswer.Error != nil || !strings.Contains(string(gotAnswer.Result), `"notified"`) {
		t.Fatalf("notify_hub answer = %+v (result=%s)", gotAnswer, gotAnswer.Result)
	}

	// 9. Concurrent shortcut.run requests (-race check).
	const n = 12
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		id := "c" + string(rune('a'+i))
		go func(id string) {
			defer wg.Done()
			h.send(`{"id":"` + id + `","method":"shortcut.run","params":{"contribution":"quick_echo","values":{"k":"` + id + `"}}}`)
		}(id)
	}
	wg.Wait()
	got := h.answers(n)
	for i := range n {
		id := "c" + string(rune('a'+i))
		f := got[id]
		if f.Error != nil || !strings.Contains(string(f.Result), `"plain:`+id+`"`) {
			t.Fatalf("concurrent %s = %+v (result=%s)", id, f, f.Result)
		}
	}
}
