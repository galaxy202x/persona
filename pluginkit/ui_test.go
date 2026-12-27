package pluginkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRatio(t *testing.T) {
	var used, limit float64 // 0 of 0: an unused or unlimited quota window
	for _, c := range []struct {
		in, want float64
	}{{0.25, 0.25}, {0, 0}, {1, 1}, {math.Copysign(0, -1), 0}, {-1, 0}, {2, 1}, {math.Inf(1), 1}, {math.Inf(-1), 0}, {used / limit, 0}} {
		if got := *Ratio(c.in); got != c.want {
			t.Errorf("Ratio(%v) = %v, want %v", c.in, got, c.want)
		}
	}
	v := View{Sections: []Section{{Items: []Item{{Type: "progress", Ratio: Ratio(used / limit)}}}}}
	if _, err := json.Marshal(v); err != nil {
		t.Errorf("a progress item for 0 of 0 does not encode: %v", err)
	}
}

func TestUIRequestLocation(t *testing.T) {
	cases := []struct {
		name     string
		tz       string
		wantName string
		wantLoc  *time.Location
	}{
		{name: "empty falls back to local", tz: "", wantLoc: time.Local},
		{name: "invalid falls back to local", tz: "Invalid/Nowhere", wantLoc: time.Local},
		{name: "utc", tz: "UTC", wantName: "UTC"},
		{name: "asia shanghai", tz: "Asia/Shanghai", wantName: "Asia/Shanghai"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := (UIRequest{TZ: tc.tz}).Location()
			if tc.wantLoc != nil {
				if got != tc.wantLoc {
					t.Errorf("Location() = %v, want %v", got, tc.wantLoc)
				}
				return
			}
			if got == nil || got.String() != tc.wantName {
				t.Errorf("Location() = %v, want %q", got, tc.wantName)
			}
		})
	}
}

func TestUIRequestDraws(t *testing.T) {
	cases := []struct {
		uiVersion int
		ask       int
		want      bool
	}{
		{uiVersion: 0, ask: 0, want: true},
		{uiVersion: 0, ask: 1, want: false},
		{uiVersion: 1, ask: 1, want: true},
		{uiVersion: 1, ask: 2, want: false},
		{uiVersion: UIVersion, ask: 1, want: true},
		{uiVersion: UIVersion, ask: UIVersion, want: true},
		{uiVersion: UIVersion, ask: 3, want: false},
		{uiVersion: 3, ask: 3, want: true},
		{uiVersion: 3, ask: 4, want: false},
	}

	for _, tc := range cases {
		if got := (UIRequest{UIVersion: tc.uiVersion}).Draws(tc.ask); got != tc.want {
			t.Errorf("UIRequest{UIVersion:%d}.Draws(%d) = %v, want %v", tc.uiVersion, tc.ask, got, tc.want)
		}
	}
}

func TestUIRequestGateway(t *testing.T) {
	// Nil Launcher returns zero QuotaQuery.
	if got := (UIRequest{Contribution: "panel", TZ: "UTC"}).Gateway(); got != (QuotaQuery{}) {
		t.Fatalf("Gateway() with nil Launcher = %+v, want zero value", got)
	}

	// Non-nil Launcher projects Contribution, QueryID and BaseURL onto QuotaQuery.
	var req UIRequest
	raw := `{"contribution":"launcher-panel","tz":"UTC","launcher":{"name":"gw","base_url":"https://gateway.example.test","query_id":"lq-7"}}`
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatalf("unmarshal UIRequest: %v", err)
	}
	gw := req.Gateway()
	want := QuotaQuery{Contribution: "launcher-panel", QueryID: "lq-7", BaseURL: "https://gateway.example.test"}
	if gw != want {
		t.Fatalf("Gateway() = %+v, want %+v", gw, want)
	}

	// Verify the returned QuotaQuery works end-to-end with Serve + Send using KeyPlaceholder.
	var gotAuth string
	var gotQueryID string
	h := startRPCHarness(t, Plugin{
		ID: "ui-gw",
		Handlers: map[string]Handler{
			"ui.render": func(ctx context.Context, hub *Hub, params json.RawMessage) (any, error) {
				var r UIRequest
				if err := json.Unmarshal(params, &r); err != nil {
					return nil, err
				}
				resp, err := r.Gateway().Send(ctx, hub, http.MethodGet, "/v1/me", map[string]string{
					"Authorization": "Bearer " + KeyPlaceholder,
				}, "")
				if err != nil {
					return nil, err
				}
				return View{Title: resp.Body, Sections: []Section{}}, nil
			},
		},
	}, func(method string, params json.RawMessage) (any, *Error) {
		var p struct {
			QueryID string            `json:"query_id"`
			Headers map[string]string `json:"headers"`
		}
		_ = json.Unmarshal(params, &p)
		gotQueryID = p.QueryID
		gotAuth = p.Headers["Authorization"]
		return Response{Status: http.StatusOK, Body: "Ready"}, nil
	})

	if resp := h.call("initialize", map[string]any{"protocol": Protocol}); resp.Error != nil {
		t.Fatalf("initialize: %+v", resp.Error)
	}
	renderResp := h.call("ui.render", json.RawMessage(raw))
	if renderResp.Error != nil {
		t.Fatalf("ui.render error: %+v", renderResp.Error)
	}
	if gotQueryID != "lq-7" || gotAuth != "Bearer ${launcher_key}" {
		t.Fatalf("gateway call got query_id=%q auth=%q", gotQueryID, gotAuth)
	}
	var view View
	if err := json.Unmarshal(renderResp.Result, &view); err != nil || view.Title != "Ready" {
		t.Fatalf("render view = %s (%v)", renderResp.Result, err)
	}
}

func TestHubBadge(t *testing.T) {
	t.Run("writer mode sets and clears badge", func(t *testing.T) {
		var buf bytes.Buffer
		hub := &Hub{w: &buf}
		if err := hub.Badge("inbox_nav", "3", "caution"); err != nil {
			t.Fatalf("Badge set: %v", err)
		}
		if err := hub.Badge("inbox_nav", "", ""); err != nil {
			t.Fatalf("Badge clear: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
		if len(lines) != 2 {
			t.Fatalf("lines = %d, want 2: %s", len(lines), buf.String())
		}
		want0 := `{"event":"ui.badge","params":{"contribution":"inbox_nav","text":"3","tone":"caution"}}`
		want1 := `{"event":"ui.badge","params":{"contribution":"inbox_nav","text":"","tone":""}}`
		if lines[0] != want0 || lines[1] != want1 {
			t.Fatalf("got:\n%s\nwant:\n%s\n%s", buf.String(), want0, want1)
		}
	})

	t.Run("connected Serve hub emits ui.badge event", func(t *testing.T) {
		h := startRPCHarness(t, Plugin{
			ID: "badge-demo",
			Handlers: map[string]Handler{
				"ui.action": func(_ context.Context, hub *Hub, _ json.RawMessage) (any, error) {
					if err := hub.Badge("home", "9+", "positive"); err != nil {
						return nil, err
					}
					return ActionResult{Toast: "updated"}, nil
				},
			},
		}, nil)
		if resp := h.call("initialize", map[string]any{"protocol": Protocol}); resp.Error != nil {
			t.Fatalf("initialize: %+v", resp.Error)
		}
		resp := h.call("ui.action", UIRequest{Contribution: "home", Action: "refresh"})
		if resp.Error != nil {
			t.Fatalf("ui.action: %+v", resp.Error)
		}
		ev := h.nextEvent()
		if ev.Event != "ui.badge" {
			t.Fatalf("event = %q, want ui.badge", ev.Event)
		}
		var payload map[string]string
		if err := json.Unmarshal(ev.Params, &payload); err != nil {
			t.Fatalf("unmarshal badge params: %v", err)
		}
		if payload["contribution"] != "home" || payload["text"] != "9+" || payload["tone"] != "positive" {
			t.Fatalf("badge payload = %+v", payload)
		}
	})

	t.Run("nil hub fails safely", func(t *testing.T) {
		var nilHub *Hub
		var pe *Error
		if err := nilHub.Badge("home", "1", "caution"); !errors.As(err, &pe) || pe.Code != CodeNotInitialized {
			t.Fatalf("nilHub.Badge = %v, want code %s", err, CodeNotInitialized)
		}
	})
}

func TestUIWireTypesJSON(t *testing.T) {
	started := time.Date(2026, 12, 26, 8, 30, 0, 0, time.UTC)
	req := UIRequest{
		Contribution: "main",
		State:        "tab=all",
		Action:       "search",
		Values:       map[string]string{"q": "alerts"},
		Placement:    "inbox_item",
		Size:         SizeFull,
		UIVersion:    3,
		TZ:           "UTC",
		Locale:       "en-US",
		Platform:     "web",
		Machine:      &UIMachine{ID: "m1", Name: "workstation", OS: "linux", Online: true},
		Item: &UIInboxItem{
			ID:        "item-1",
			Title:     "Build failed",
			Summary:   "CI step failed",
			Tier:      string(TierAction),
			Reason:    "rule match",
			Done:      false,
			Count:     2,
			StartedAt: started,
			Meta:      json.RawMessage(`{"rev":1}`),
			Extra:     map[string]json.RawMessage{"connector": json.RawMessage(`{"id":"gh"}`)},
		},
	}
	rawReq, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal UIRequest: %v", err)
	}
	var gotReq UIRequest
	if err := json.Unmarshal(rawReq, &gotReq); err != nil {
		t.Fatalf("unmarshal UIRequest: %v", err)
	}
	if !reflect.DeepEqual(gotReq, req) {
		t.Fatalf("UIRequest round-trip mismatch:\ngot  %+v\nwant %+v", gotReq, req)
	}

	res := ActionResult{
		Toast:   "saved",
		OpenURL: "https://example.com/details",
		View: &View{
			Title:        "Overview",
			State:        "v2",
			RefreshAfter: 60,
			Search: &Search{
				Placeholder: "Filter",
				Value:       "alerts",
				Action:      UIAction{ID: "filter", Submit: true},
			},
			Sections: []Section{
				{
					Title:  "Metrics",
					Footer: "Updated just now",
					Items: []Item{
						{
							Type:    "chart",
							Kind:    "bar",
							Unit:    "req",
							Stacked: true,
							Series: []ChartSeries{{
								Name:   "2xx",
								Tone:   "positive",
								Points: []ChartPoint{{Label: "10:00", Value: 12, Display: "12"}},
							}},
						},
						{
							Type: "stat_grid",
							Stats: []Stat{{
								Label:  "Errors",
								Value:  "0",
								Detail: "clean",
								Tone:   "positive",
							}},
						},
						{
							Type:    "segmented",
							Name:    "range",
							Value:   "24h",
							Choices: []Choice{{Value: "24h", Title: "24h"}, {Value: "7d", Title: "7d"}},
							Action:  &UIAction{ID: "switch_range", Confirm: "Switch?"},
						},
						{
							Type:  "row",
							Title: "Status",
							Badge: &Badge{Text: "OK", Tone: "positive"},
							Ratio: Ratio(0.5),
						},
					},
				},
			},
		},
	}
	rawRes, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal ActionResult: %v", err)
	}
	var gotRes ActionResult
	if err := json.Unmarshal(rawRes, &gotRes); err != nil {
		t.Fatalf("unmarshal ActionResult: %v", err)
	}
	if !reflect.DeepEqual(gotRes, res) {
		t.Fatalf("ActionResult round-trip mismatch:\ngot  %+v\nwant %+v", gotRes, res)
	}
}
