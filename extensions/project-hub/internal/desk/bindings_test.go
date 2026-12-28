package desk

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

func TestDisplayBindingsRequireOneApprovedWrite(t *testing.T) {
	d, f := setup(t)
	a := args{"action": "bind_agents", "project": "a", "items": `[{"machine":"lab","session":"p"},{"machine":"lab","session":"c","parent_key":"lab/p"}]`}
	call := func(method, request string, a args) (any, error) {
		raw := toJSON(dto{"contribution": "projecthub_team", "request_id": request, "args": a})
		return d.Tool(t.Context(), method, []byte(raw))
	}
	before := store.Hash(d.state)
	card, err := call("describe", "", a)
	must(t, err)
	desc := card.(wire.MCPToolDescribeResult)
	if desc.ReadOnly || !strings.Contains(desc.Summary, "画布父子关系") || !strings.Contains(desc.Summary, toJSON(a)) {
		t.Fatal(desc)
	}
	for _, method := range []string{"call", "do"} {
		if _, err := call(method, "", a); err == nil {
			t.Fatal("绑定不能经只读调用或无请求号执行")
		}
	}
	if store.Hash(d.state) != before {
		t.Fatal("确认前发生了写入")
	}
	result, err := call("do", "approved", a)
	must(t, err)
	committed := store.Hash(d.state)
	replay, err := call("do", "approved", a)
	must(t, err)
	if toJSON(result) != toJSON(replay) || committed != store.Hash(d.state) {
		t.Fatal("重复请求应重放原结果")
	}
	p := d.state.For("a")
	if len(p.Agents) != 2 || !p.Agents["lab/p"].ManualPinned || p.Agents["lab/c"].ParentKey != "lab/p" || len(p.Relays) != 0 {
		t.Fatal("展示绑定不应建立接力")
	}
	var overview struct{ Team TeamView }
	must(t, json.Unmarshal([]byte(tool(t, d, "overview", args{"project": "a"}, "")), &overview))
	if !slices.ContainsFunc(overview.Team.Edges, func(e TeamEdge) bool {
		return e.From == "lab/p" && e.To == "lab/c" && e.Kind == "derive" && !e.Explicit
	}) {
		t.Fatal(overview.Team.Edges)
	}
	for _, invalid := range []string{
		`[{"machine":"lab","session":"x"},{"machine":"lab","session":"p","parent_key":"lab/c"}]`,
		`[{"machine":"lab","session":"x","after_agent":"lab/p"}]`,
		`[{"machine":"lab","session":"x","action":"launch_agent"}]`,
		`[{"machine":"lab","session":"x","parent_key":null}]`,
		`[{"machine":"lab","title":"预设"}]`,
	} {
		bad := args{"project": "a", "action": "bind_agents", "items": invalid}
		if _, err := call("do", store.ID(), bad); err == nil || store.Hash(d.state.For("a")) != store.Hash(p) {
			t.Fatalf("非法批次应整批拒绝：%s", invalid)
		}
	}
	params := json.RawMessage(`{"project":"a","machine":"lab","session":"c","parent_key":""}`)
	_, err = d.BundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Action: "add_agent_node", Params: params}})
	must(t, err)
	if d.state.For("a").Agents["lab/c"].ParentKey != "" || len(f.sent)+len(f.starts)+len(f.interrupted)+len(f.updates) != 0 {
		t.Fatal("解除展示关系失败或产生外部副作用")
	}
}

func TestTeamExecutionStillRequiresApproval(t *testing.T) {
	d, _ := setup(t)
	for _, a := range []args{
		{"action": "add_agent", "machine": "lab", "session": "c"},
		{"action": "link_relay", "from": "lab/p", "to": "lab/c", "auto_fire": "false"},
		{"action": "unlink_relay", "relay": "r"},
		{"action": "launch_agent", "title": "启动"},
		{"action": "send", "agent": "lab/c", "text": "继续"},
		{"action": "halt", "agent": "lab/c"},
		{"action": "accept", "agent": "lab/c"},
		{"action": "reject", "agent": "lab/c", "feedback": "补充测试"},
		{"action": "resolve_interaction", "interaction": "q"},
	} {
		a["project"] = "a"
		raw := []byte(toJSON(dto{"contribution": "projecthub_team", "args": a}))
		result, err := d.Tool(t.Context(), "describe", raw)
		if a["action"] == "add_agent" || strings.HasSuffix(a["action"], "_relay") {
			if err == nil {
				t.Fatal("仍接受旧参数", a)
			}
			continue
		}
		must(t, err)
		card := result.(wire.MCPToolDescribeResult)
		if card.ReadOnly || !strings.Contains(card.Summary, toJSON(a)) {
			t.Fatal(card)
		}
		for _, method := range []string{"call", "do"} {
			if _, err := d.Tool(t.Context(), method, raw); err == nil {
				t.Fatalf("%s 不应允许未授权 %s", a["action"], method)
			}
		}
	}
}
