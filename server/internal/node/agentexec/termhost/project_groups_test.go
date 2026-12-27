package termhost

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

type catalogHost struct {
	host.Host
	calls []proto.ProjectGroupsRequest
}

func (*catalogHost) Kind() string { return host.Orca }

func (h *catalogHost) ProjectGroups(ctx context.Context, r proto.ProjectGroupsRequest) (proto.ProjectGroupsResult, error) {
	h.calls = append(h.calls, r)
	return proto.ProjectGroupsResult{Revision: "new"}, nil
}

func TestProjectGroupRequestsRequireAnExplicitOperation(t *testing.T) {
	h := &catalogHost{}
	registry := host.NewRegistry(h)
	for _, op := range []string{
		`"op":"list"`,
		`"op":"create","name":"  Alpha  ","revision":"r"`,
		`"op":"create","name":"Beta","parent_id":"a","revision":"r"`,
		`"op":"rename","name":"Gamma","group_id":"a","revision":"r"`,
		`"op":"move","group_id":"a","project_id":"p","revision":"r"`,
		`"op":"ungroup","project_id":"p","revision":"r"`,
		`"op":"delete","confirm":true,"group_id":"a","revision":"r"`,
	} {
		raw := json.RawMessage(`{"kind":"orca","workspace_id":"checkout","locale":"ja",` + op + `}`)
		res, err := ProjectGroups(t.Context(), registry, false, raw)
		if err != nil || res.Revision != "new" {
			t.Fatalf("request %s: %+v %v", raw, res, err)
		}
	}
	if len(h.calls) != 7 || h.calls[1].Name != "Alpha" || h.calls[2].ParentID != "a" || !h.calls[6].Confirm {
		t.Fatalf("host requests: %+v", h.calls)
	}
}

func TestProjectGroupRefusalsDoNotReachHost(t *testing.T) {
	h := &catalogHost{}
	registry := host.NewRegistry(h)
	const start = `{"kind":"orca","workspace_id":"checkout",`
	for _, raw := range []string{
		`{}`, `{"workspace_id":"checkout","op":"list"}`, `{"kind":"orca","op":"list"}`,
		`{"kind":"herdr","workspace_id":"checkout","op":"list"}`,
		start + `"op":"list","name":"surprise"}`, start + `"op":"destroy","revision":"r"}`,
		start + `"op":"create","name":"name"}`, start + `"op":"rename","name":"name","revision":"r"}`,
		start + `"op":"delete","group_id":"a","revision":"r"}`,
		start + `"op":"delete","group_id":"a","revision":"r","confirm":"true"}`,
		start + `"op":"delete","group_id":"a","revision":"r","confirm":true,"parent_id":"other"}`,
		start + `"op":"move","revision":"r","project_id":"p"}`,
		start + `"op":"ungroup","revision":"r","project_id":"p","group_id":"a"}`,
		start + `"op":"create","name":" ","revision":"r"}`,
		start + `"op":"create","name":"bad\nname","revision":"r"}`,
		start + `"op":"create","name":"` + strings.Repeat("x", 121) + `","revision":"r"}`,
	} {
		if _, err := ProjectGroups(t.Context(), registry, false, json.RawMessage(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, op := range []string{`"op":"list"`, `"op":"create","name":"X","revision":"r"`} {
		if _, err := ProjectGroups(t.Context(), registry, true, json.RawMessage(start+op+"}")); err == nil {
			t.Errorf("accepted a session-scoped request %s", op)
		}
	}
	if len(h.calls) != 0 {
		t.Fatalf("host was called: %+v", h.calls)
	}
}
