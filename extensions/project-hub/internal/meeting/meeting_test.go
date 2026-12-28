package meeting

import (
	"encoding/json"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/policy"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
	"slices"
	"testing"
	"time"
)

func TestAttribution(t *testing.T) {
	ps := []policy.Profile{{ID: "a", Name: "方舟", People: []string{"协作方"}}, {ID: "b", Name: "星云"}}
	s := &store.State{Projects: map[string]*store.Project{}}
	s.For("b").Records = []*store.Record{{Status: "active", Column: "pinned", Content: "https://example.org/plan"}}
	m := Meeting{Title: "方舟星云周会", Lines: []Line{{Text: "方舟结论"}, {Text: "星云结论"}, {Text: "口径调整"}, {Text: "后续工作"}}}
	if got := Route(m, ps, s, map[int]string{0: "b", 2: "a", 3: "unknown"}); !slices.Equal(got, []string{"a", "b", "a", "a"}) {
		t.Fatal(got)
	}
	m = Meeting{People: []string{"协作方"}, Lines: []Line{{Text: "周会结论"}}}
	if Route(m, ps, s, nil)[0] != "a" {
		t.Fatal("未匹配参会人")
	}
	m.People = nil
	m.URL = "https://example.org/plan"
	if Route(m, ps, s, nil)[0] != "b" {
		t.Fatal("未匹配附件")
	}
}
func TestEndedOnly(t *testing.T) {
	now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for _, raw := range []string{`{"at":"2026-01-03T09:30:00Z"}`, `{"at":"2025-11-01T09:30:00Z"}`, `{"ended_at":"2026-01-03T09:30:00Z"}`} {
		if _, ok := Decode(wire.KBEntry{Kind: "events", Updated: now}, wire.KBDetail{Meta: json.RawMessage(raw)}, now, wire.KBOwner{}); ok {
			t.Error(raw)
		}
	}
}
func TestOwnerOnly(t *testing.T) {
	m, ok := Decode(wire.KBEntry{Kind: "meetings", Updated: time.Now().Add(-time.Hour)}, wire.KBDetail{Meta: json.RawMessage(`{}`), Minutes: json.RawMessage(`{"actions":[{"who":"协作者","what":"我负责查数"},{"who":"我","what":"查数"},{"who":"我","what":"已绑定","todo_id":"demo"}]}`)}, time.Now(), wire.KBOwner{})
	if !ok || len(m.Lines) != 2 || m.Lines[0].Owned || !m.Lines[1].Owned {
		t.Fatal(m)
	}
}

func TestLarkCalendarAndTasks(t *testing.T) {
	now := time.Date(2026, 5, 6, 10, 0, 0, 0, time.UTC)
	entry := wire.KBEntry{Kind: "events", ID: "e"}
	detail := wire.KBDetail{Meta: json.RawMessage(`{"source":"lark","content":"开始：2026-05-06 17:00 CST；结束：2026-05-06 18:00 CST\n## Meeting Correlation\n- meeting_number: 123456\n- meeting_id: m1"}`)}
	owner := wire.KBOwner{Name: "张三", Aliases: []string{"小张"}}
	if _, ok := Changed(entry, detail, now.Add(-time.Second), owner); ok {
		t.Fatal("未来日程")
	}
	cal, ok := Changed(entry, detail, now, owner)
	if !ok || !cal.At.Equal(now) || cal.Number != "123456" || !slices.Equal(cal.Refs, []string{"meetings/m1"}) || len(cal.Lines) != 0 {
		t.Fatal(cal)
	}
	detail.Meta = json.RawMessage(`{"ended_at":"2026-05-07T10:00:00Z","content":"结束：2026-05-06 18:00 CST"}`)
	if _, ok := Changed(entry, detail, now, owner); ok {
		t.Fatal("ended_at 应优先")
	}
	detail.Meta = json.RawMessage(`{"content":"## Summary\n- [ ] 只读检查进度 @小张\n- [ ] 归档 @张三。\n- [x] 已办 @张三\n- [ ] 我来核对 @张三丰\n- [ ] 任务 @其他 @小张\n- [ ] 无主任务"}`)
	m, ok := Changed(wire.KBEntry{Kind: "meetings", ID: "m"}, detail, now, owner)
	if !ok || len(m.Lines) != 5 || m.Lines[0].Who != "小张" || m.Lines[0].Text != "只读检查进度" {
		t.Fatal(m)
	}
	for i, l := range m.Lines {
		if l.Kind != "action" || l.Owned != (i < 2) {
			t.Fatal(i, l)
		}
	}
}
