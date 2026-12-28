package desk

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

// Inspect the JSON wire shape directly: unmarshaling into a slice and checking length cannot distinguish null, omitted fields, and [].
func TestEmptyProjectArrays(t *testing.T) {
	d, _ := setup(t)
	p := d.state.For("b")
	a := args{"project": p.ID}
	query := func(name string) json.RawMessage {
		t.Helper()
		r, err := d.Query(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{Query: name, Params: json.RawMessage(toJSON(a))}})
		must(t, err)
		return r.Data
	}
	type object = map[string]json.RawMessage
	decode := func(raw json.RawMessage) object {
		t.Helper()
		var obj object
		must(t, json.Unmarshal(raw, &obj))
		return obj
	}
	empty := func(obj object, keys ...string) {
		t.Helper()
		for _, key := range keys {
			if string(obj[key]) != "[]" {
				t.Errorf("%s 应为 []，实际为 %s", key, obj[key])
			}
		}
	}
	before := store.Hash(d.state)
	ws := decode(query("workspace"))
	overview := decode([]byte(tool(t, d, "overview", a, "")))
	for _, res := range []object{ws, overview} {
		empty(res, "records", "targets")
		empty(decode(res["team"]), "agents", "edges")
		empty(decode(res["digest"]), "outcomes", "active_threads")
		empty(decode(decode(res["digest"])["decisions"]), "high_risk_permissions", "urgent_blockers", "ready_to_accept", "proposals")
		empty(decode(res["profile"]), "aliases", "people", "keywords", "chats", "external_refs")
		empty(decode(res["settings"]), "repos", "contacts")
	}
	empty(ws, "nodes", "pending", "runs", "history", "tracks", "jobs")
	empty(overview, "routines")
	if before != store.Hash(d.state) {
		t.Fatal("只读查询不应改写持久化状态")
	}

	p.Agents = map[string]*store.AgentMeta{"plan/test": {Key: "plan/test", Title: "测试", Role: "planned"}}
	p.Records = []*store.Record{{ID: "old", Status: "superseded"}}
	ws = decode(query("workspace"))
	var agents []object
	must(t, json.Unmarshal(decode(ws["team"])["agents"], &agents))
	if len(agents) != 1 {
		t.Fatalf("预期 1 个 Agent，实际 %d", len(agents))
	}
	empty(agents[0], "interactions", "anomalies")
	empty(decode([]byte(tool(t, d, "overview", a, ""))), "records")
	var records []store.Record
	must(t, json.Unmarshal(ws["records"], &records))
	if len(records) != 1 || records[0].ID != "old" {
		t.Fatal("工作台应保留非活跃记录")
	}
}
