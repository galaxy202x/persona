package nodekit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var sentListT0 = time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)

type sentWireRec struct {
	mu    sync.Mutex
	lines [][]byte
}

func (w *sentWireRec) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lines = append(w.lines, bytes.Clone(b))
	return len(b), nil
}

func (w *sentWireRec) changed() [][]byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out [][]byte
	for _, l := range w.lines {
		if bytes.HasPrefix(l, []byte(`{"event":"sessions.changed"`)) {
			out = append(out, l)
		}
	}
	return out
}

func sentTestRows(rows int) []proto.Session {
	list := make([]proto.Session, rows)
	reply := strings.Repeat("The build passes and every test is green; the branch is ready for review. ", 3)[:200]
	for i := range list {
		list[i] = proto.Session{
			SessionID:     fmt.Sprintf("0e000000-0000-4000-8000-%012d", i),
			Agent:         "claude",
			Launcher:      "claude",
			Host:          "herdr",
			Status:        proto.StatusIdle,
			PaneID:        fmt.Sprintf("w%d:p%d", i/8, i),
			Title:         fmt.Sprintf("Fix the flaky upload test %d", i),
			Cwd:           fmt.Sprintf("/work/repo%d", i%6),
			RepoRoot:      fmt.Sprintf("/work/repo%d", i%6),
			Worktree:      fmt.Sprintf("/work/repo%d", i%6),
			Branch:        "main",
			Model:         "claude-sonnet-4-5",
			LastText:      reply,
			AsksRead:      true,
			ContextTokens: int32(41000 + i),
			ContextWindow: 200000,
			UpdatedAt:     sentListT0.Add(time.Duration(i) * time.Second),
			Rev:           int64(20000 + 37*i),
		}
	}
	return list
}

func BenchmarkSendSessions(b *testing.B) {
	for _, rows := range []int{80, 300} {
		b.Run(fmt.Sprint(rows), func(b *testing.B) {
			var s SentList
			peer := rpc.New("n", io.Discard)
			list := sentTestRows(rows)
			s.Send(peer, list, false, false, false, nil, 0)
			b.ReportAllocs()
			for b.Loop() {
				s.Send(peer, list, false, false, false, nil, 0)
			}
		})
	}
}

func BenchmarkSendSessionsChanged(b *testing.B) {
	for _, rows := range []int{80, 300} {
		b.Run(fmt.Sprint(rows), func(b *testing.B) {
			var s SentList
			peer := rpc.New("n", io.Discard)
			list := sentTestRows(rows)
			s.Send(peer, list, false, false, false, nil, 0)
			b.ReportAllocs()
			for b.Loop() {
				list[0].Rev++
				s.Send(peer, list, false, false, false, nil, 0)
			}
		})
	}
}

func TestSessionsChangedSkipAllocatesNothing(t *testing.T) {
	var s SentList
	peer := rpc.New("n", io.Discard)
	list := sentTestRows(80)
	s.Send(peer, list, false, false, false, nil, 0)
	if a := testing.AllocsPerRun(20, func() { s.Send(peer, list, false, false, false, nil, 0) }); a != 0 {
		t.Errorf("a list held already allocates %.0f times, want none", a)
	}
}

func TestSessionsChangedBytesAreJSONMarshal(t *testing.T) {
	var s SentList
	w := &sentWireRec{}
	peer := rpc.New("n", w)
	escapes := sentTestRows(3)
	escapes[0].Title = `<b>fix</b> & "ship" \ it`
	escapes[1].LastText = "line\u2028next\u2029end \x00\x1f\u007f"
	escapes[2].Title = "bad \xff\xfe utf-8 \xe2\x82"
	farOff := sentTestRows(2)
	farOff[1].UpdatedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, c := range []struct {
		list []proto.Session
		sent bool
	}{
		{nil, true},
		{[]proto.Session{}, true},
		{escapes, true},
		{sentTestRows(40), true},
		{farOff, false},
		{sentTestRows(40), true},
	} {
		before := len(w.changed())
		s.Send(peer, c.list, false, false, false, nil, 0)
		got := w.changed()
		if sent := len(got) > before; sent != c.sent {
			t.Fatalf("list %d: sent %v, want %v", i, sent, c.sent)
		}
		if !c.sent {
			continue
		}
		params, err := json.Marshal(map[string]any{"sessions": c.list})
		if err != nil {
			t.Fatal(err)
		}
		if want := `{"event":"sessions.changed","params":` + string(params) + "}\n"; string(got[len(got)-1]) != want {
			t.Fatalf("list %d: wrote\n%s\nwant\n%s", i, got[len(got)-1], want)
		}
	}
}

func TestSessionsChangedIncompleteWireAndTransitionToComplete(t *testing.T) {
	var s SentList
	w := &sentWireRec{}
	peer := rpc.New("n", w)
	list := sentTestRows(2)

	// Incomplete list carries incomplete:true and never establishes a patch base.
	s.Send(peer, list, true, true, false, nil, 0)
	// Same rows becoming complete must publish a whole sessions.changed without incomplete.
	s.Send(peer, list, false, true, false, nil, 0)

	got := w.changed()
	if len(got) != 2 {
		t.Fatalf("wrote %d sessions.changed events, want 2", len(got))
	}
	if !bytes.Contains(got[0], []byte(`"incomplete":true`)) {
		t.Fatalf("incomplete list missing incomplete flag: %s", got[0])
	}
	if bytes.Contains(got[1], []byte(`"incomplete"`)) {
		t.Fatalf("complete list should omit incomplete flag: %s", got[1])
	}
	if ListKeyWithCompleteness(list, 0, true) == ListKeyWithCompleteness(list, 0, false) {
		t.Fatal("ListKeyWithCompleteness must distinguish incomplete from complete lists")
	}
}

func TestSessionsChangedExitPreservesInventory(t *testing.T) {
	var s SentList
	w := &sentWireRec{}
	peer := rpc.New("n", w)
	row := proto.Session{SessionID: "active", Assistant: true, Status: proto.StatusWorking}
	list := []proto.Session{row, {SessionID: "other", Status: proto.StatusIdle}}
	s.Send(peer, list, false, true, false, nil, 0)
	snapshot := func() []proto.Session { return list }
	s.SendExit(peer, func() []proto.Session { return nil }, "active", "failed", "")
	s.SendExit(peer, snapshot, "other", "failed", "")
	s.SendExit(peer, snapshot, "missing", "failed", "")
	s.SendExit(peer, snapshot, "active", "failed", "")
	s.Send(peer, list, false, true, false, nil, 0)
	got := w.changed()
	if len(got) != 3 || !bytes.Equal(got[0], got[2]) || bytes.Contains(got[1], []byte(`"incomplete"`)) || !bytes.Contains(got[1], []byte("other")) || !bytes.Contains(got[1], []byte(`"turn_error":"failed"`)) {
		t.Fatalf("unexpected publications: %s", got)
	}
	if list[0].TurnError != "" || list[0].Status != proto.StatusWorking {
		t.Fatal("mutated the published snapshot")
	}
}

func TestSessionsChangedOverlappingExits(t *testing.T) {
	var sent SentList
	w := &sentWireRec{}
	peer := rpc.New("fixture", w)
	list := []proto.Session{
		{SessionID: "first", Assistant: true, Status: proto.StatusWorking},
		{SessionID: "second", Assistant: true, Status: proto.StatusWorking},
	}
	snapshot := func() []proto.Session { return list }
	sent.SendExit(peer, snapshot, "first", "first failure", "")
	sent.SendExit(peer, snapshot, "second", "second failure", "")
	sent.Send(peer, list, false, true, false, nil, 0)
	sent.SendExit(peer, snapshot, "second", "new failure", "")
	got := w.changed()
	if len(got) != 4 || bytes.Count(got[1], []byte(`"turn_error"`)) != 2 || bytes.Contains(got[3], []byte("first failure")) {
		t.Fatalf("exit projection lost a sibling or outlived the refresh: %s", got)
	}
}
