package desk

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/hub"
)

type tracedKB struct {
	hub.RPC
	mu          sync.Mutex
	gets, lists []string
}

func (c *tracedKB) KBGet(ctx context.Context, p wire.KBGetParams) (wire.KBGetResult, error) {
	c.mu.Lock()
	c.gets = append(c.gets, p.Kind+"/"+p.ID)
	c.mu.Unlock()
	return c.RPC.KBGet(ctx, p)
}
func (c *tracedKB) KBList(ctx context.Context, p wire.KBListParams) (wire.KBListResult, error) {
	c.mu.Lock()
	c.lists = append(c.lists, p.Kind)
	c.mu.Unlock()
	return c.RPC.KBList(ctx, p)
}

func TestMeetingEventPointReads(t *testing.T) {
	d, f := setup(t)
	trace := &tracedKB{RPC: f}
	d.c.RPC = trace
	cal := `{"source":"lark","title":"方舟周会","content":"开始：2026-05-06 17:00 CST；结束：2026-05-06 18:00 CST\n## Meeting Correlation\n- meeting_number: 456\n- meeting_id: m"}`
	f.kb["events/e"] = wire.KBDetail{Meta: json.RawMessage(cal)}
	detail := wire.KBDetail{Meta: json.RawMessage(`{"source":"lark","content":"## Summary\n结论：数据已对齐\nhttps://example.test/minutes/demo\n- [ ] 只读查数 @测试本人\n- [ ] 只读核对 @他人"}`), Links: []wire.KBEntry{{Kind: "events", ID: "e"}}}
	f.kb["meetings/m"] = detail
	emit := func(kind, id string, want ...string) {
		t.Helper()
		trace.gets = nil
		event(t, d, "kb.changed", wire.KBChangedEvent{ID: id, Kind: kind, What: "updated"})
		if len(trace.lists) != 0 || !slices.Equal(trace.gets, want) {
			t.Fatalf("越界读取：%v %v", trace.gets, trace.lists)
		}
	}
	f.now = f.now.Add(-time.Hour)
	emit("events", "e", "events/e")
	if len(f.calls) > 0 || len(d.state.For("a").Records) > 0 {
		t.Fatal("日程尚未结束")
	}
	f.now = f.now.Add(time.Hour)
	emit("events", "e", "events/e", "meetings/m")
	p := d.state.For("a")
	if len(p.Records) != 1 || p.Records[0].Column != "decisions" || !strings.Contains(p.Records[0].SourceRef, "events/e") || len(f.list) != 1 || f.list[0].Title != "只读查数" || len(f.starts) != 0 {
		t.Fatal(toJSON(p), f.list)
	}
	calls := len(f.calls)
	f.now = f.now.Add(time.Minute)
	emit("meetings", "m", "meetings/m", "events/e")
	emit("events", "e", "events/e", "meetings/m")
	if len(f.calls) != calls || len(f.list) != 1 || len(d.state.For("a").Records) != 1 {
		t.Fatal("重复事件未按版本去重", f.calls)
	}
	detail.Meta = json.RawMessage(strings.Replace(string(detail.Meta), "数据已对齐", `数据已对齐\n指标：95%`, 1))
	f.kb["meetings/m"] = detail
	emit("meetings", "m", "meetings/m", "events/e")
	if len(d.state.For("a").Records) != 2 || len(f.list) != 1 {
		t.Fatal("增量去重错误")
	}
	f.kb["recordings/r"] = wire.KBDetail{Meta: json.RawMessage(`{"kind":"meeting","meeting_id":"m"}`), Minutes: json.RawMessage(`{"decisions":[{"text":"结论：数据已对齐"},{"text":"决定：保留样本"}]}`)}
	emit("recordings", "r", "recordings/r", "meetings/m", "events/e")
	if len(d.state.For("a").Records) != 3 {
		t.Fatal("录音未复用日程上下文或重复分发")
	}
	f.kb["events/solo"] = wire.KBDetail{Meta: json.RawMessage(`{"ended_at":"2026-05-06T09:00:00Z","projects":["b"],"content":"## Summary\n决定：核对口径"}`)}
	emit("events", "solo", "events/solo")
	if len(d.state.For("b").Records) != 1 {
		t.Fatal("遗漏日程自身的会议内容")
	}
}

func TestMeetingGatesAndManualScan(t *testing.T) {
	d, f := setup(t)
	trace := &tracedKB{RPC: f}
	d.c.RPC = trace
	for _, v := range []struct {
		raw string
		on  bool
	}{
		{`{}`, true},
		{`{"scan_minutes":true}`, true},
		{`{"scan_minutes":false}`, false},
	} {
		var cfg Config
		must(t, json.Unmarshal([]byte(v.raw), &cfg))
		if cfg.MeetingEvents != v.on {
			t.Fatal(v)
		}
	}
	for _, v := range []struct{ kind, raw string }{
		{"events", `{"title":"方舟","content":"例会安排\n## Meeting Correlation\nmeeting_number: 123","ended_at":"2026-05-06T09:00:00Z"}`},
		{"events", `{"title":"方舟","content":"## Summary\n结论：无结束时间"}`},
		{"meetings", `{"sensitive":true,"content":"方舟结论"}`},
		{"recordings", `{"kind":"note","content":"方舟记录"}`},
		{"recordings", `{"recording_kind":"day","content":"方舟记录"}`},
	} {
		f.kb[v.kind+"/x"] = wire.KBDetail{Meta: json.RawMessage(v.raw)}
		event(t, d, "kb.changed", wire.KBChangedEvent{Kind: v.kind, ID: "x"})
	}
	if len(trace.gets) != 5 || len(trace.lists) != 0 || len(f.calls) != 0 {
		t.Fatal(trace, f.calls)
	}
	trace.gets = nil
	for _, kind := range []string{"events", "meetings", "recordings"} {
		event(t, d, "kb.changed", wire.KBChangedEvent{Kind: kind, ID: "gone", What: "deleted"})
	}
	d.state.For("a").Status = "paused"
	d.state.For("b").Status = "archived"
	event(t, d, "kb.changed", wire.KBChangedEvent{Kind: "meetings", ID: "silent"})
	d.state.For("a").Status = "active"
	must(t, json.Unmarshal([]byte(`{"classify":true,"lark_intake":true,"scan_minutes":false,"use_model":true}`), &d.config))
	if !d.config.Classify || !d.config.Lark || !d.config.AI {
		t.Fatal("未保留 0.2.0 的其他开关")
	}
	for _, kind := range []string{"events", "meetings", "recordings"} {
		event(t, d, "kb.changed", wire.KBChangedEvent{Kind: kind, ID: "silent"})
	}
	if len(trace.gets) != 0 || len(trace.lists) != 0 {
		t.Fatal(trace)
	}
	if d.Schedule(t.Context(), wire.ScheduleRunParams{Contribution: "minutes", Run: "old"}) == nil {
		t.Fatal("旧调度未移除")
	}
	f.entries["meetings"] = []wire.KBEntry{{Kind: "meetings", ID: "manual", Updated: f.now.Add(-time.Hour)}}
	f.kb["meetings/manual"] = wire.KBDetail{Meta: json.RawMessage(`{"content":"方舟结论：补扫"}`)}
	must(t, d.with(t.Context(), true, func(o *op) error { _, e := o.invoke("scan_minutes", args{}); return e }))
	if !slices.Equal(trace.lists, []string{"events", "meetings", "recordings"}) || len(d.state.For("a").Records) != 1 {
		t.Fatal(trace)
	}
}

func TestRecordingBeforeMinutes(t *testing.T) {
	d, f := setup(t)
	f.kb["recordings/r"] = wire.KBDetail{Meta: json.RawMessage(`{"kind":"meeting","meeting_id":"m"}`), Minutes: json.RawMessage(`{"actions":[{"who":"测试本人","what":"只读检查数据"}]}`)}
	f.kb["meetings/m"] = wire.KBDetail{Meta: json.RawMessage(`{"title":"方舟例会","content":"## Summary\n- [ ] 只读检查数据 @测试本人"}`)}
	event(t, d, "kb.changed", wire.KBChangedEvent{Kind: "recordings", ID: "r"})
	if len(f.list) != 1 {
		t.Fatal("未提取录音行动项")
	}
	event(t, d, "kb.changed", wire.KBChangedEvent{Kind: "meetings", ID: "m"})
	if len(f.list) != 1 {
		t.Fatal("同一行动项被重复创建")
	}
}
