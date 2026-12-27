package ext

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestInboxScopesContractAndBoundaries(t *testing.T) {
	var (
		mu             sync.Mutex
		seenListParams []wire.InboxScopeListParams
		seenChanParams []wire.InboxScopeChannelsParams
	)

	h, _ := startWithHub(t, Program{
		ID:      "example",
		Version: "1.0.0",
		InboxScopes: map[string]InboxScopes{
			"agents": {
				List: func(_ context.Context, req wire.InboxScopeListParams) (wire.InboxScopeListResult, error) {
					mu.Lock()
					seenListParams = append(seenListParams, req)
					mu.Unlock()
					return wire.InboxScopeListResult{
						Scopes: []wire.InboxScope{
							{
								ID:   "reviewer",
								Name: "Reviewer",
								Session: &wire.InboxScopeSession{
									MachineID: "host_example",
									SessionID: "session_one",
								},
							},
							{
								ID:   "triage",
								Name: "Triage",
							},
						},
					}, nil
				},
				Channels: func(_ context.Context, req wire.InboxScopeChannelsParams) (wire.InboxScopeChannelsResult, error) {
					mu.Lock()
					seenChanParams = append(seenChanParams, req)
					mu.Unlock()
					if req.Scope == "unknown" {
						return wire.InboxScopeChannelsResult{}, &Error{Code: "not_found", Message: "unknown scope"}
					}
					return wire.InboxScopeChannelsResult{
						Channels: []wire.InboxScopeChannel{
							{Source: "mail", ID: "channel_one"},
							{Source: "chat"},
						},
					}, nil
				},
			},
			"list_only": {
				List: func(_ context.Context, _ wire.InboxScopeListParams) (wire.InboxScopeListResult, error) {
					return wire.InboxScopeListResult{}, nil
				},
			},
			"channels_only": {
				Channels: func(_ context.Context, _ wire.InboxScopeChannelsParams) (wire.InboxScopeChannelsResult, error) {
					return wire.InboxScopeChannelsResult{}, nil
				},
			},
			"failing": {
				List: func(_ context.Context, _ wire.InboxScopeListParams) (wire.InboxScopeListResult, error) {
					return wire.InboxScopeListResult{}, errors.New("backend unavailable")
				},
				Channels: func(_ context.Context, _ wire.InboxScopeChannelsParams) (wire.InboxScopeChannelsResult, error) {
					return wire.InboxScopeChannelsResult{}, &Error{Code: "permission_denied", Message: "denied"}
				},
			},
		},
	})

	t.Run("list encodes scopes with and without session", func(t *testing.T) {
		h.send(`{"id":"req_list_one","method":"inbox_scope.list","params":{"contribution":"agents"}}`)
		f := h.answers(1)["req_list_one"]
		if f.Error != nil {
			t.Fatalf("list error: %+v", f.Error)
		}
		var res wire.InboxScopeListResult
		if err := json.Unmarshal(f.Result, &res); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		want := wire.InboxScopeListResult{
			Scopes: []wire.InboxScope{
				{ID: "reviewer", Name: "Reviewer", Session: &wire.InboxScopeSession{MachineID: "host_example", SessionID: "session_one"}},
				{ID: "triage", Name: "Triage"},
			},
		}
		if !reflect.DeepEqual(res, want) {
			t.Fatalf("list result = %+v, want %+v", res, want)
		}
	})

	t.Run("empty list result omits scopes field", func(t *testing.T) {
		h.send(`{"id":"req_list_two","method":"inbox_scope.list","params":{"contribution":"list_only"}}`)
		f := h.answers(1)["req_list_two"]
		if f.Error != nil || string(f.Result) != "{}" {
			t.Fatalf("empty list = %+v (result=%s)", f, f.Result)
		}
	})

	t.Run("channels encodes specific and source-wide channels", func(t *testing.T) {
		h.send(`{"id":"req_chan_one","method":"inbox_scope.channels","params":{"contribution":"agents","scope":"reviewer"}}`)
		f := h.answers(1)["req_chan_one"]
		if f.Error != nil {
			t.Fatalf("channels error: %+v", f.Error)
		}
		var res wire.InboxScopeChannelsResult
		if err := json.Unmarshal(f.Result, &res); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		want := wire.InboxScopeChannelsResult{
			Channels: []wire.InboxScopeChannel{
				{Source: "mail", ID: "channel_one"},
				{Source: "chat"},
			},
		}
		if !reflect.DeepEqual(res, want) {
			t.Fatalf("channels result = %+v, want %+v", res, want)
		}
	})

	t.Run("error cases and nil sub-handlers", func(t *testing.T) {
		tests := []struct {
			id       string
			line     string
			wantCode string
		}{
			{"req_err_01", `{"id":"req_err_01","method":"inbox_scope.list","params":{"contribution":123}}`, "invalid"},
			{"req_err_02", `{"id":"req_err_02","method":"inbox_scope.channels","params":{"contribution":"agents","scope":123}}`, "invalid"},
			{"req_err_03", `{"id":"req_err_03","method":"inbox_scope.list","params":{"contribution":"missing"}}`, wire.ErrorCodeNoContribution},
			{"req_err_04", `{"id":"req_err_04","method":"inbox_scope.channels","params":{"contribution":"missing","scope":"s"}}`, wire.ErrorCodeNoContribution},
			{"req_err_05", `{"id":"req_err_05","method":"inbox_scope.list","params":{"contribution":"channels_only"}}`, wire.ErrorCodeNoContribution},
			{"req_err_06", `{"id":"req_err_06","method":"inbox_scope.channels","params":{"contribution":"list_only","scope":"s"}}`, wire.ErrorCodeNoContribution},
			{"req_err_07", `{"id":"req_err_07","method":"inbox_scope.channels","params":{"contribution":"agents","scope":"unknown"}}`, "not_found"},
			{"req_err_08", `{"id":"req_err_08","method":"inbox_scope.list","params":{"contribution":"failing"}}`, ""},
			{"req_err_09", `{"id":"req_err_09","method":"inbox_scope.channels","params":{"contribution":"failing","scope":"s"}}`, "permission_denied"},
			{"req_err_10", `{"id":"req_err_10","method":"inbox_scope.items","params":{"contribution":"agents"}}`, wire.ErrorCodeUnknownMethod},
			{"req_err_11", `{"id":"req_err_11","method":"inbox_scope.","params":{"contribution":"agents"}}`, wire.ErrorCodeUnknownMethod},
		}
		for _, tc := range tests {
			h.send(tc.line)
			f := h.answers(1)[tc.id]
			if f.Error == nil {
				t.Fatalf("%s expected error, got result=%s", tc.id, f.Result)
			}
			if tc.wantCode != "" && f.Error.Code != tc.wantCode {
				t.Fatalf("%s code = %q, want %q (err=%+v)", tc.id, f.Error.Code, tc.wantCode, f.Error)
			}
		}
	})

	t.Run("concurrent list and channels calls", func(t *testing.T) {
		const n = 12
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			id := "p" + string(rune('a'+i))
			go func(i int, id string) {
				defer wg.Done()
				if i%2 == 0 {
					h.send(`{"id":"` + id + `","method":"inbox_scope.list","params":{"contribution":"agents"}}`)
				} else {
					h.send(`{"id":"` + id + `","method":"inbox_scope.channels","params":{"contribution":"agents","scope":"reviewer"}}`)
				}
			}(i, id)
		}
		wg.Wait()
		ans := h.answers(n)
		for i := range n {
			id := "p" + string(rune('a'+i))
			if ans[id].Error != nil {
				t.Fatalf("concurrent %s failed: %+v", id, ans[id].Error)
			}
		}
	})

	mu.Lock()
	defer mu.Unlock()
	if len(seenListParams) == 0 || len(seenChanParams) == 0 {
		t.Fatalf("expected recorded calls, got list=%d channels=%d", len(seenListParams), len(seenChanParams))
	}
}

func TestInboxScopesNilMapReturnsUnknownMethod(t *testing.T) {
	h, _ := startWithHub(t, Program{ID: "example", Version: "1.0.0"})
	h.send(`{"id":"1","method":"inbox_scope.list","params":{"contribution":"agents"}}`)
	if f := h.answers(1)["1"]; f.Error == nil || f.Error.Code != wire.ErrorCodeUnknownMethod {
		t.Fatalf("nil InboxScopes map = %+v, want unknown_method", f)
	}
}
