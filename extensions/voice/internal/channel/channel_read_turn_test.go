package channel

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/transcript"
)

type turnPage struct {
	items   []proto.Item
	more    bool
	toSeq   int
	history string
	err     error
}

type turnSource struct {
	mu          sync.Mutex
	pages       map[int]turnPage
	afterCalls  []int
	full        map[string]proto.Item
	fullErrs    map[string]error
	fullCalls   []string
	onAfter     func(ctx context.Context, after int) (turnPage, bool)
	beforeAfter func(ctx context.Context, after int) error
}

func (s *turnSource) ItemsAfter(ctx context.Context, after int) ([]proto.Item, bool, int, string, error) {
	s.mu.Lock()
	s.afterCalls = append(s.afterCalls, after)
	s.mu.Unlock()
	if s.beforeAfter != nil {
		if err := s.beforeAfter(ctx, after); err != nil {
			return nil, false, 0, "", err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, false, 0, "", err
	}
	if s.onAfter != nil {
		if p, ok := s.onAfter(ctx, after); ok {
			return p.items, p.more, p.toSeq, p.history, p.err
		}
	}
	p, ok := s.pages[after]
	if !ok {
		return nil, false, after, "", nil
	}
	return p.items, p.more, p.toSeq, p.history, p.err
}

func (s *turnSource) Full(ctx context.Context, id string) (proto.Item, error) {
	s.mu.Lock()
	s.fullCalls = append(s.fullCalls, id)
	s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return proto.Item{}, err
	}
	if err, ok := s.fullErrs[id]; ok {
		return proto.Item{}, err
	}
	return s.full[id], nil
}

func (s *turnSource) calls() ([]int, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int(nil), s.afterCalls...), append([]string(nil), s.fullCalls...)
}

func readItem(seq int, id, role, kind, text string) proto.Item {
	return proto.Item{Seq: seq, ID: id, Role: role, Kind: kind, Text: text}
}

func TestReadTurnNamedMessageAndAnswer(t *testing.T) {
	t0 := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	r := &Run{Base: 0, MsgIDs: []string{"m1"}, Probe: "hello"}
	snapshot := *r
	src := &turnSource{pages: map[int]turnPage{
		0: {
			items: []proto.Item{
				{Seq: 0, ID: "a0", Role: "assistant", Kind: proto.KindText, Text: "earlier"},
				{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, ClientMsgID: "m1", Text: "hello", TS: t0},
				{Seq: 2, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "final answer", TS: t1},
			},
			toSeq: 2, history: "h1",
		},
	}}
	rd, err := ReadTurn(context.Background(), src, r)
	if err != nil {
		t.Fatalf("ReadTurn: %v", err)
	}
	if !rd.Found || rd.Answer != "final answer" || rd.Last != 2 || rd.History != "h1" || rd.Rescanned || !rd.Words || rd.Completed || rd.InFlight || rd.Stopped != "" || rd.Mixed {
		t.Errorf("Reading = %+v", rd)
	}
	if !reflect.DeepEqual(rd.Requests, []string{"hello"}) {
		t.Errorf("Requests = %v, want [hello]", rd.Requests)
	}
	if !rd.LastItemAt.Equal(t1) {
		t.Errorf("LastItemAt = %v, want %v", rd.LastItemAt, t1)
	}
	after, full := src.calls()
	if !reflect.DeepEqual(after, []int{0}) || len(full) != 0 {
		t.Errorf("source calls = after %v full %v", after, full)
	}
	if !reflect.DeepEqual(*r, snapshot) {
		t.Errorf("ReadTurn mutated run: got %+v want %+v", *r, snapshot)
	}
}

func TestReadTurnProbeAndFullItems(t *testing.T) {
	t.Run("full probe and full answer", func(t *testing.T) {
		r := &Run{Probe: "needle"}
		src := &turnSource{
			pages: map[int]turnPage{0: {items: []proto.Item{
				{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, Text: "cut...", FullSize: 50},
				{Seq: 2, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "partial", FullSize: 80},
			}, toSeq: 2, history: "h"}},
			full: map[string]proto.Item{
				"u1": {ID: "u1", Text: "the full needle body"},
				"a1": {ID: "a1", Text: "complete answer\n"},
			},
		}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "complete answer" {
			t.Errorf("Reading = %+v, want found with full answer", rd)
		}
		_, full := src.calls()
		if !reflect.DeepEqual(full, []string{"u1", "a1"}) {
			t.Errorf("Full calls = %v, want [u1 a1]", full)
		}
	})
	t.Run("answer full error falls back to partial", func(t *testing.T) {
		r := &Run{Probe: "needle"}
		src := &turnSource{
			pages: map[int]turnPage{0: {items: []proto.Item{
				{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, Text: "needle"},
				{Seq: 2, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "partial answer", FullSize: 80},
			}, toSeq: 2}},
			fullErrs: map[string]error{"a1": errors.New("full failed")},
		}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "partial answer" {
			t.Errorf("Reading = %+v, want partial answer", rd)
		}
	})
	t.Run("answer full empty falls back to partial", func(t *testing.T) {
		r := &Run{Probe: "needle"}
		src := &turnSource{
			pages: map[int]turnPage{0: {items: []proto.Item{
				{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, Text: "needle"},
				{Seq: 2, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "partial answer", FullSize: 80},
			}, toSeq: 2}},
			full: map[string]proto.Item{"a1": {ID: "a1", Text: ""}},
		}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "partial answer" {
			t.Errorf("Reading = %+v, want partial answer", rd)
		}
	})
	t.Run("probe full error does not match", func(t *testing.T) {
		r := &Run{Probe: "needle"}
		src := &turnSource{
			pages: map[int]turnPage{0: {items: []proto.Item{
				{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, Text: "cut...", FullSize: 50},
			}, toSeq: 1}},
			fullErrs: map[string]error{"u1": errors.New("full failed")},
		}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if rd.Found || rd.Answer != "" {
			t.Errorf("Reading = %+v, want not found", rd)
		}
		_, full := src.calls()
		if !reflect.DeepEqual(full, []string{"u1"}) {
			t.Errorf("Full calls = %v, want [u1]", full)
		}
	})
	t.Run("full not called without full size", func(t *testing.T) {
		r := &Run{Probe: "needle"}
		src := &turnSource{
			pages: map[int]turnPage{0: {items: []proto.Item{
				{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, Text: "needle"},
				{Seq: 2, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "answer"},
			}, toSeq: 2}},
			fullErrs: map[string]error{"u1": errors.New("should not be called"), "a1": errors.New("should not be called")},
		}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "answer" {
			t.Errorf("Reading = %+v", rd)
		}
		if _, full := src.calls(); len(full) != 0 {
			t.Errorf("Full calls = %v, want none", full)
		}
	})
}

func TestReadTurnRescanOnHistoryChangeAndShrink(t *testing.T) {
	t0 := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	t.Run("history change rescans from zero", func(t *testing.T) {
		r := &Run{Base: 10, BaseHistory: "h1", MsgIDs: []string{"m1"}}
		src := &turnSource{pages: map[int]turnPage{
			10: {items: []proto.Item{}, toSeq: 12, history: "h2"},
			0: {items: []proto.Item{
				{Seq: 2, ID: "u2", Role: "user", Kind: proto.KindText, ClientMsgID: "m1", Text: "old request"},
				{Seq: 3, ID: "a3", Role: "assistant", Kind: proto.KindText, Text: "recovered answer"},
			}, toSeq: 3, history: "h2"},
		}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "recovered answer" || !rd.Rescanned || rd.History != "h2" || rd.Last != 3 {
			t.Errorf("Reading = %+v", rd)
		}
		after, _ := src.calls()
		if !reflect.DeepEqual(after, []int{10, 0}) {
			t.Errorf("after calls = %v, want [10 0]", after)
		}
	})
	t.Run("seq shrink rescans without history change", func(t *testing.T) {
		r := &Run{Base: 10, MsgIDs: []string{"m1"}}
		src := &turnSource{pages: map[int]turnPage{
			10: {items: []proto.Item{}, toSeq: 5},
			0: {items: []proto.Item{
				{Seq: 2, ID: "u2", Role: "user", Kind: proto.KindText, ClientMsgID: "m1", Text: "request"},
				{Seq: 3, ID: "a3", Role: "assistant", Kind: proto.KindText, Text: "answer"},
			}, toSeq: 3},
		}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "answer" || !rd.Rescanned {
			t.Errorf("Reading = %+v", rd)
		}
		after, _ := src.calls()
		if !reflect.DeepEqual(after, []int{10, 0}) {
			t.Errorf("after calls = %v, want [10 0]", after)
		}
	})
	t.Run("same history and no shrink does not rescan", func(t *testing.T) {
		r := &Run{Base: 10, BaseHistory: "h1", MsgIDs: []string{"m1"}}
		src := &turnSource{pages: map[int]turnPage{
			10: {items: []proto.Item{}, toSeq: 15, history: "h1"},
		}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if rd.Found || rd.Rescanned || rd.Last != 15 {
			t.Errorf("Reading = %+v, want not found at 15", rd)
		}
		after, _ := src.calls()
		if !reflect.DeepEqual(after, []int{10}) {
			t.Errorf("after calls = %v, want [10]", after)
		}
	})
	t.Run("base zero never rescans", func(t *testing.T) {
		r := &Run{Base: 0, MsgIDs: []string{"m1"}}
		src := &turnSource{pages: map[int]turnPage{
			0: {items: []proto.Item{}, toSeq: 5, history: "h2"},
		}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if rd.Found || rd.Rescanned || rd.Last != 5 {
			t.Errorf("Reading = %+v", rd)
		}
		after, _ := src.calls()
		if !reflect.DeepEqual(after, []int{0}) {
			t.Errorf("after calls = %v, want [0]", after)
		}
	})
	t.Run("head never rescans", func(t *testing.T) {
		r := &Run{Head: true, Base: 10, BaseHistory: "h1", MsgIDs: []string{"m1"}}
		src := &turnSource{pages: map[int]turnPage{
			10: {items: []proto.Item{{Seq: 11, ID: "a", Role: "assistant", Kind: proto.KindText, Text: "x"}}, toSeq: 15, history: "h2"},
		}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if rd.Found || rd.Rescanned || rd.Last != 15 || rd.History != "h2" {
			t.Errorf("Reading = %+v", rd)
		}
		after, _ := src.calls()
		if !reflect.DeepEqual(after, []int{10}) {
			t.Errorf("after calls = %v, want [10]", after)
		}
	})
	t.Run("rescan error returns base last", func(t *testing.T) {
		r := &Run{Base: 10, BaseHistory: "h1", MsgIDs: []string{"m1"}}
		boom := errors.New("rescan failed")
		src := &turnSource{pages: map[int]turnPage{
			10: {items: []proto.Item{}, toSeq: 12, history: "h2"},
			0:  {err: boom},
		}}
		rd, err := ReadTurn(context.Background(), src, r)
		if !errors.Is(err, boom) {
			t.Fatalf("ReadTurn error = %v, want %v", err, boom)
		}
		if !reflect.DeepEqual(rd, Reading{Last: 10}) {
			t.Errorf("Reading = %+v, want Last 10 only", rd)
		}
	})
	t.Run("probe-only rescan filters candidates", func(t *testing.T) {
		r := &Run{Base: 10, BaseHistory: "h1", Probe: "needle", Started: t0}
		src := &turnSource{pages: map[int]turnPage{
			10: {items: []proto.Item{}, toSeq: 12, history: "h2"},
			0: {items: []proto.Item{
				{Seq: 2, ID: "a", Role: "user", Kind: proto.KindText, ClientMsgID: "tagged", Text: "needle", TS: t0},
				{Seq: 3, ID: "b", Role: "user", Kind: proto.KindText, Text: "needle", TS: t0.Add(-time.Minute)},
				{Seq: 4, ID: "c", Role: "user", Kind: proto.KindText, Text: "needle"},
				{Seq: 5, ID: "d", Role: "assistant", Kind: proto.KindText, Text: "needle"},
				{Seq: 6, ID: "e", Role: "user", Kind: proto.KindImage, Text: "needle"},
				{Seq: 11, ID: "f", Role: "user", Kind: proto.KindText, Text: "needle", TS: t0.Add(-time.Hour)},
				{Seq: 12, ID: "g", Role: "assistant", Kind: proto.KindText, Text: "found it"},
			}, toSeq: 12, history: "h2"},
		}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "found it" || !rd.Rescanned {
			t.Errorf("Reading = %+v", rd)
		}
		if !reflect.DeepEqual(rd.Requests, []string{"needle"}) {
			t.Errorf("Requests = %v, want [needle]", rd.Requests)
		}
	})
	t.Run("probe-only rescan accepts old seq with new timestamp", func(t *testing.T) {
		r := &Run{Base: 10, BaseHistory: "h1", Probe: "needle", Started: t0}
		src := &turnSource{pages: map[int]turnPage{
			10: {items: []proto.Item{}, toSeq: 12, history: "h2"},
			0: {items: []proto.Item{
				{Seq: 5, ID: "f", Role: "user", Kind: proto.KindText, Text: "needle", TS: t0.Add(time.Minute)},
				{Seq: 6, ID: "g", Role: "assistant", Kind: proto.KindText, Text: "answer"},
			}, toSeq: 12, history: "h2"},
		}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "answer" || !rd.Rescanned {
			t.Errorf("Reading = %+v", rd)
		}
	})
	t.Run("probe-only rescan with zero wait from skips old seq", func(t *testing.T) {
		r := &Run{Base: 10, BaseHistory: "h1", Probe: "needle"}
		src := &turnSource{pages: map[int]turnPage{
			10: {items: []proto.Item{}, toSeq: 12, history: "h2"},
			0: {items: []proto.Item{
				{Seq: 5, ID: "old", Role: "user", Kind: proto.KindText, Text: "needle", TS: t0},
				{Seq: 11, ID: "new", Role: "user", Kind: proto.KindText, Text: "needle"},
				{Seq: 12, ID: "a", Role: "assistant", Kind: proto.KindText, Text: "answer"},
			}, toSeq: 12, history: "h2"},
		}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "answer" || !rd.Rescanned || !reflect.DeepEqual(rd.Requests, []string{"needle"}) {
			t.Errorf("Reading = %+v", rd)
		}
	})
}

func TestReadTurnHeadBehavior(t *testing.T) {
	t0 := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	t.Run("head named missing returns early", func(t *testing.T) {
		r := &Run{Head: true, MsgIDs: []string{"m1"}}
		src := &turnSource{pages: map[int]turnPage{
			0: {items: []proto.Item{{Seq: 1, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "hello"}}, toSeq: 1, history: "h1"},
		}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if rd.Found || rd.Answer != "" || rd.Last != 1 || rd.History != "h1" || rd.Rescanned {
			t.Errorf("Reading = %+v", rd)
		}
	})
	t.Run("head named present answers", func(t *testing.T) {
		r := &Run{Head: true, MsgIDs: []string{"m1"}}
		src := &turnSource{pages: map[int]turnPage{
			0: {items: []proto.Item{
				{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, ClientMsgID: "m1", Text: "hello"},
				{Seq: 2, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "answer"},
			}, toSeq: 2, history: "h1"},
		}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "answer" || rd.Last != 2 {
			t.Errorf("Reading = %+v", rd)
		}
	})
	t.Run("head probe present answers", func(t *testing.T) {
		r := &Run{Head: true, Probe: "needle", Started: t0}
		src := &turnSource{pages: map[int]turnPage{
			0: {items: []proto.Item{
				{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, Text: "needle start"},
				{Seq: 2, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "answer"},
			}, toSeq: 2, history: "h1"},
		}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "answer" || !reflect.DeepEqual(rd.Requests, []string{"needle start"}) {
			t.Errorf("Reading = %+v", rd)
		}
	})
	t.Run("head probe missing returns early", func(t *testing.T) {
		r := &Run{Head: true, Probe: "needle", Started: t0}
		src := &turnSource{pages: map[int]turnPage{
			0: {items: []proto.Item{
				{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, Text: "other"},
				{Seq: 2, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "answer"},
			}, toSeq: 2, history: "h1"},
		}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if rd.Found || rd.Answer != "" || rd.Last != 2 || rd.History != "h1" {
			t.Errorf("Reading = %+v", rd)
		}
	})
	t.Run("head unnamed answers from first input", func(t *testing.T) {
		r := &Run{Head: true}
		src := &turnSource{pages: map[int]turnPage{
			0: {items: []proto.Item{
				{Seq: 1, ID: "n1", Role: "assistant", Kind: proto.KindNotice, Text: "notice"},
				{Seq: 2, ID: "u1", Role: "user", Kind: proto.KindText, Text: "start"},
				{Seq: 3, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "answer"},
			}, toSeq: 3, history: "h1"},
		}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "answer" || rd.Last != 3 {
			t.Errorf("Reading = %+v", rd)
		}
	})
}

func TestReadTurnHeldUnrelated(t *testing.T) {
	t.Run("ordinary user input marks held run unrelated", func(t *testing.T) {
		r := &Run{Held: true}
		src := &turnSource{pages: map[int]turnPage{
			0: {items: []proto.Item{
				{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, Text: "hello"},
				{Seq: 2, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "answer"},
			}, toSeq: 2, history: "h1"},
		}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || !rd.Unrelated || rd.Answer != "" || rd.Last != 2 || rd.History != "h1" {
			t.Errorf("Reading = %+v", rd)
		}
	})
	t.Run("tool result image is not ordinary input", func(t *testing.T) {
		r := &Run{Held: true}
		src := &turnSource{pages: map[int]turnPage{
			0: {items: []proto.Item{
				{Seq: 1, ID: "i1", Role: "user", Kind: proto.KindImage, ToolUseID: "t1"},
				{Seq: 2, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "answer"},
			}, toSeq: 2, history: "h1"},
		}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Unrelated || rd.Answer != "answer" {
			t.Errorf("Reading = %+v", rd)
		}
	})
	t.Run("named held run skips unrelated check", func(t *testing.T) {
		r := &Run{Held: true, MsgIDs: []string{"m1"}}
		src := &turnSource{pages: map[int]turnPage{
			0: {items: []proto.Item{
				{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, ClientMsgID: "m1", Text: "hello"},
				{Seq: 2, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "answer"},
			}, toSeq: 2, history: "h1"},
		}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Unrelated || rd.Answer != "answer" {
			t.Errorf("Reading = %+v", rd)
		}
	})
}

func TestReadTurnUnnamedWindowAndCaps(t *testing.T) {
	thinkingItems := func(startSeq, count int) []proto.Item {
		items := make([]proto.Item, count)
		for i := range items {
			items[i] = readItem(startSeq+i, "t"+strconv.Itoa(startSeq+i), "assistant", proto.KindThinking, "thinking")
		}
		return items
	}
	t.Run("keeps last 1000 items", func(t *testing.T) {
		first := append([]proto.Item{readItem(0, "early", "assistant", proto.KindText, "EARLY")}, thinkingItems(1, 599)...)
		second := thinkingItems(600, 401)
		src := &turnSource{pages: map[int]turnPage{
			0:   {items: first, more: true, toSeq: 599, history: "h"},
			599: {items: second, more: false, toSeq: 1000, history: "h"},
		}}
		rd, err := ReadTurn(context.Background(), src, &Run{})
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "" || rd.Last != 1000 || rd.History != "h" {
			t.Errorf("Reading = %+v, want early item trimmed", rd)
		}
		after, _ := src.calls()
		if !reflect.DeepEqual(after, []int{0, 599}) {
			t.Errorf("after calls = %v, want [0 599]", after)
		}
	})
	t.Run("keeps exactly 1000 items", func(t *testing.T) {
		first := append([]proto.Item{readItem(0, "early", "assistant", proto.KindText, "EARLY")}, thinkingItems(1, 599)...)
		second := thinkingItems(600, 400)
		src := &turnSource{pages: map[int]turnPage{
			0:   {items: first, more: true, toSeq: 599, history: "h"},
			599: {items: second, more: false, toSeq: 999, history: "h"},
		}}
		rd, err := ReadTurn(context.Background(), src, &Run{})
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "EARLY" || rd.Last != 999 {
			t.Errorf("Reading = %+v, want EARLY retained", rd)
		}
	})
	t.Run("page cap is 100", func(t *testing.T) {
		src := &turnSource{onAfter: func(ctx context.Context, after int) (turnPage, bool) {
			return turnPage{items: []proto.Item{readItem(after+1, "x", "assistant", proto.KindThinking, "t")}, more: true, toSeq: after + 1, history: "h"}, true
		}}
		rd, err := ReadTurn(context.Background(), src, &Run{})
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Last != 100 || rd.Answer != "" {
			t.Errorf("Reading = %+v, want Last 100", rd)
		}
		after, _ := src.calls()
		if len(after) != readPagesMost {
			t.Errorf("ItemsAfter calls = %d, want %d", len(after), readPagesMost)
		}
		if after[0] != 0 || after[len(after)-1] != readPagesMost-1 {
			t.Errorf("after calls endpoints = %v..%v", after[0], after[len(after)-1])
		}
	})
	t.Run("no progress breaks even when more is true", func(t *testing.T) {
		src := &turnSource{onAfter: func(ctx context.Context, after int) (turnPage, bool) {
			return turnPage{items: nil, more: true, toSeq: 0, history: "h"}, true
		}}
		rd, err := ReadTurn(context.Background(), src, &Run{})
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Last != 0 || rd.Answer != "" {
			t.Errorf("Reading = %+v", rd)
		}
		after, _ := src.calls()
		if len(after) != 1 {
			t.Errorf("ItemsAfter calls = %v, want one", after)
		}
	})
	t.Run("last item seq advances past low to seq", func(t *testing.T) {
		src := &turnSource{pages: map[int]turnPage{
			0: {items: []proto.Item{
				readItem(5, "t5", "assistant", proto.KindThinking, "t"),
				readItem(6, "t6", "assistant", proto.KindThinking, "t"),
			}, more: true, toSeq: 2, history: "h"},
			6: {items: []proto.Item{readItem(7, "a7", "assistant", proto.KindText, "answer")}, more: false, toSeq: 10, history: "h"},
		}}
		rd, err := ReadTurn(context.Background(), src, &Run{})
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "answer" || rd.Last != 10 {
			t.Errorf("Reading = %+v", rd)
		}
		after, _ := src.calls()
		if !reflect.DeepEqual(after, []int{0, 6}) {
			t.Errorf("after calls = %v, want [0 6]", after)
		}
	})
}

func TestReadTurnErrorAndContextCancellation(t *testing.T) {
	t.Run("first page error", func(t *testing.T) {
		r := &Run{Base: 3}
		boom := errors.New("read fail")
		src := &turnSource{pages: map[int]turnPage{3: {err: boom}}}
		rd, err := ReadTurn(context.Background(), src, r)
		if !errors.Is(err, boom) {
			t.Fatalf("error = %v, want %v", err, boom)
		}
		if rd.Last != 3 || rd.Found || rd.Answer != "" {
			t.Errorf("Reading = %+v, want Last 3", rd)
		}
	})
	t.Run("second page error resets last to base", func(t *testing.T) {
		r := &Run{Base: 3}
		boom := errors.New("page two failed")
		src := &turnSource{pages: map[int]turnPage{
			3: {items: []proto.Item{readItem(4, "t4", "assistant", proto.KindThinking, "t")}, more: true, toSeq: 5, history: "h"},
			5: {err: boom},
		}}
		rd, err := ReadTurn(context.Background(), src, r)
		if !errors.Is(err, boom) {
			t.Fatalf("error = %v, want %v", err, boom)
		}
		if rd.Last != 3 {
			t.Errorf("Reading.Last = %d, want base 3", rd.Last)
		}
	})
	t.Run("canceled context propagates", func(t *testing.T) {
		r := &Run{Base: 7}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		rd, err := ReadTurn(ctx, &turnSource{}, r)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
		if rd.Last != 7 || rd.Found {
			t.Errorf("Reading = %+v, want Last 7", rd)
		}
	})
	t.Run("cancellation during pagination", func(t *testing.T) {
		r := &Run{Base: 0}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		src := &turnSource{
			pages: map[int]turnPage{
				0: {items: []proto.Item{readItem(5, "t5", "assistant", proto.KindThinking, "t")}, more: true, toSeq: 5, history: "h"},
			},
			beforeAfter: func(ctx context.Context, after int) error {
				if after == 5 {
					cancel()
				}
				return nil
			},
		}
		rd, err := ReadTurn(ctx, src, r)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
		if rd.Last != 0 {
			t.Errorf("Reading.Last = %d, want 0", rd.Last)
		}
		after, _ := src.calls()
		if !reflect.DeepEqual(after, []int{0, 5}) {
			t.Errorf("after calls = %v, want [0 5]", after)
		}
	})
	t.Run("full error is ignored for answer fallback", func(t *testing.T) {
		r := &Run{Probe: "needle"}
		src := &turnSource{
			pages: map[int]turnPage{0: {items: []proto.Item{
				{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, Text: "needle"},
				{Seq: 2, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "partial", FullSize: 10},
			}, toSeq: 2}},
			fullErrs: map[string]error{"a1": context.Canceled},
		}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "partial" {
			t.Errorf("Reading = %+v, want partial answer", rd)
		}
	})
	t.Run("canceled full falls back to partial answer", func(t *testing.T) {
		r := &Run{Probe: "needle"}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		src := &turnSource{onAfter: func(ctx context.Context, after int) (turnPage, bool) {
			cancel()
			return turnPage{items: []proto.Item{
				{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, Text: "needle"},
				{Seq: 2, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "partial", FullSize: 10},
			}, toSeq: 2}, true
		}}
		rd, err := ReadTurn(ctx, src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "partial" {
			t.Errorf("Reading = %+v, want partial answer", rd)
		}
		if _, full := src.calls(); !reflect.DeepEqual(full, []string{"a1"}) {
			t.Errorf("Full calls = %v, want [a1]", full)
		}
	})
}

func TestReadTurnReceiptPending(t *testing.T) {
	t.Run("unbounded wordless answer resolves", func(t *testing.T) {
		r := &Run{MsgIDs: []string{"m1"}, ReceiptPending: true}
		src := &turnSource{pages: map[int]turnPage{0: {items: []proto.Item{
			{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, ClientMsgID: "m1", Text: "hello"},
			{Seq: 2, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "partial"},
		}, toSeq: 2, history: "h"}}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "partial" || !rd.receiptTail || rd.receiptLastID != "a1" {
			t.Errorf("Reading = %+v receiptTail=%v receiptLastID=%q", rd, rd.receiptTail, rd.receiptLastID)
		}
	})
	t.Run("bounded non-completed answer does not resolve", func(t *testing.T) {
		r := &Run{MsgIDs: []string{"m1"}, ReceiptPending: true}
		src := &turnSource{pages: map[int]turnPage{0: {items: []proto.Item{
			{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, ClientMsgID: "m1", Text: "hello"},
			{Seq: 2, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "partial"},
			{Seq: 3, ID: "u2", Role: "user", Kind: proto.KindText, Text: "next"},
		}, toSeq: 3, history: "h"}}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if rd.Found || rd.Answer != "" || rd.receiptTail || rd.receiptLastID != "" || rd.Last != 3 {
			t.Errorf("Reading = %+v receiptTail=%v receiptLastID=%q", rd, rd.receiptTail, rd.receiptLastID)
		}
	})
	t.Run("unbounded duration without matching user id does not resolve", func(t *testing.T) {
		r := &Run{MsgIDs: []string{"m1"}, ReceiptPending: true}
		src := &turnSource{pages: map[int]turnPage{0: {items: []proto.Item{
			{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, ClientMsgID: "m1", Text: "hello"},
			{Seq: 2, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "partial"},
			{Seq: 3, ID: "d1", Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 1, Source: "native", UserItemID: "other"}},
		}, toSeq: 3, history: "h"}}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if rd.Found || rd.Answer != "" || !rd.receiptTail || rd.receiptLastID != "d1" {
			t.Errorf("Reading = %+v receiptTail=%v receiptLastID=%q", rd, rd.receiptTail, rd.receiptLastID)
		}
	})
	t.Run("completed duration resolves", func(t *testing.T) {
		r := &Run{MsgIDs: []string{"m1"}, ReceiptPending: true}
		src := &turnSource{pages: map[int]turnPage{0: {items: []proto.Item{
			{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, ClientMsgID: "m1", Text: "hello"},
			{Seq: 2, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "done"},
			{Seq: 3, ID: "d1", Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 1, Source: "native"}},
		}, toSeq: 3, history: "h"}}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "done" || !rd.receiptTail || rd.receiptLastID != "d1" {
			t.Errorf("Reading = %+v receiptTail=%v receiptLastID=%q", rd, rd.receiptTail, rd.receiptLastID)
		}
	})
}

func TestReadTurnWordlessEndings(t *testing.T) {
	notice := func(seq int, id, text string) proto.Item {
		return proto.Item{Seq: seq, ID: id, Role: "system", Kind: proto.KindNotice, Text: text}
	}
	duration := func(seq int, id string) proto.Item {
		return proto.Item{Seq: seq, ID: id, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 1, Source: "native"}}
	}
	userMsg := func(seq int, id string) proto.Item {
		return proto.Item{Seq: seq, ID: id, Role: "user", Kind: proto.KindText, ClientMsgID: "m1", Text: "hello"}
	}
	cases := []struct {
		name       string
		items      []proto.Item
		wantFound  bool
		wantAnswer string
		wantStop   string
	}{
		{"interrupted", []proto.Item{userMsg(1, "u1"), notice(2, "n1", transcript.InterruptedNotice)}, true, "", transcript.InterruptedNotice},
		{"duration only", []proto.Item{userMsg(1, "u1"), duration(2, "d1")}, true, "", ""},
		{"api error not retrying", []proto.Item{userMsg(1, "u1"), notice(2, "n1", transcript.APIErrorPrefix+"boom")}, true, "", transcript.APIErrorPrefix + "boom"},
		{"api error retrying", []proto.Item{userMsg(1, "u1"), notice(2, "n1", transcript.APIErrorPrefix+"boom"+transcript.APIRetrying)}, false, "", ""},
		{"queued first item", []proto.Item{{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, ClientMsgID: "m1", Text: "hello", Queued: true}, duration(2, "d1")}, false, "", ""},
		{"tool tail still working", []proto.Item{userMsg(1, "u1"), {Seq: 2, ID: "t1", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1"}}, true, "", ""},
		{"blank assistant text resolves empty", []proto.Item{userMsg(1, "u1"), {Seq: 2, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "   "}}, true, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &Run{MsgIDs: []string{"m1"}}
			src := &turnSource{pages: map[int]turnPage{0: {items: tc.items, toSeq: len(tc.items), history: "h"}}}
			rd, err := ReadTurn(context.Background(), src, r)
			if err != nil {
				t.Fatalf("ReadTurn: %v", err)
			}
			if rd.Found != tc.wantFound || rd.Answer != tc.wantAnswer || rd.Stopped != tc.wantStop {
				t.Errorf("Reading = %+v, want found=%v answer=%q stopped=%q", rd, tc.wantFound, tc.wantAnswer, tc.wantStop)
			}
			if tc.name == "tool tail still working" && !rd.InFlight {
				t.Errorf("Reading = %+v, want InFlight true", rd)
			}
		})
	}
	t.Run("bounded wordless resolves", func(t *testing.T) {
		r := &Run{MsgIDs: []string{"m1"}}
		src := &turnSource{pages: map[int]turnPage{0: {items: []proto.Item{
			{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, ClientMsgID: "m1", Text: "hello"},
			{Seq: 2, ID: "u2", Role: "user", Kind: proto.KindText, Text: "next"},
		}, toSeq: 2, history: "h"}}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "" || rd.Stopped != "" {
			t.Errorf("Reading = %+v, want bounded wordless found", rd)
		}
	})
}

func TestReadTurnMixedAndOpenSeq(t *testing.T) {
	t.Run("mixed queued elsewhere sets mixed", func(t *testing.T) {
		r := &Run{MsgIDs: []string{"m1"}}
		src := &turnSource{pages: map[int]turnPage{0: {items: []proto.Item{
			{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, ClientMsgID: "m1", Text: "hello"},
			{Seq: 2, ID: "u2", Role: "user", Kind: proto.KindText, ClientMsgID: "other", Text: "elsewhere", Queued: true},
			{Seq: 3, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "answer"},
		}, toSeq: 3, history: "h"}}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "answer" || !rd.Mixed || !reflect.DeepEqual(rd.Requests, []string{"hello"}) {
			t.Errorf("Reading = %+v", rd)
		}
	})
	t.Run("open queued own message records open seq", func(t *testing.T) {
		r := &Run{MsgIDs: []string{"m1"}}
		src := &turnSource{pages: map[int]turnPage{0: {items: []proto.Item{
			{Seq: 4, ID: "u1", Role: "user", Kind: proto.KindText, ClientMsgID: "m1", Text: "hello", Queued: true},
			{Seq: 5, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "answer"},
		}, toSeq: 5, history: "h"}}}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil {
			t.Fatalf("ReadTurn: %v", err)
		}
		if !rd.Found || rd.Answer != "answer" || rd.Mixed || rd.openSeq != 4 {
			t.Errorf("Reading = %+v openSeq=%d, want 4", rd, rd.openSeq)
		}
	})
}

func TestReadTurnConcurrentRace(t *testing.T) {
	const workers, iterations = 16, 20
	r := &Run{Base: 0, MsgIDs: []string{"m1"}, Probe: "hello"}
	snapshot := *r
	start := make(chan struct{})
	errCh := make(chan string, workers)
	var done atomic.Int64
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			src := &turnSource{pages: map[int]turnPage{
				0: {items: []proto.Item{
					{Seq: 1, ID: "u1", Role: "user", Kind: proto.KindText, ClientMsgID: "m1", Text: "hello"},
					{Seq: 2, ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "answer"},
				}, toSeq: 2, history: "h1"},
			}}
			for i := 0; i < iterations; i++ {
				rd, err := ReadTurn(context.Background(), src, r)
				if err != nil {
					errCh <- "ReadTurn error: " + err.Error()
					return
				}
				if !rd.Found || rd.Answer != "answer" || rd.Last != 2 || rd.History != "h1" || rd.Rescanned {
					errCh <- "unexpected reading"
					return
				}
				if !reflect.DeepEqual(rd.Requests, []string{"hello"}) {
					errCh <- "unexpected requests"
					return
				}
				if got := Answer([]proto.Item{userText("hi"), assistantText("ok")}); len(got) != 1 || got[0].Text != "ok" {
					errCh <- "Answer mismatch"
					return
				}
				done.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Error(msg)
	}
	if got, want := done.Load(), int64(workers*iterations); got != want {
		t.Fatalf("completed iterations = %d, want %d", got, want)
	}
	if !reflect.DeepEqual(*r, snapshot) {
		t.Errorf("concurrent ReadTurn mutated run: got %+v want %+v", *r, snapshot)
	}
}
