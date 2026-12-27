package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// codexWire is a Codex app server's queue. Every entry carries a tag in an input of its own, which stays with it when
// it is added again under a new id.
type codexWire struct {
	entries []CodexQueueEntry
	writes  []string
	added   int
}

func wireEntry(tag, text string) CodexQueueEntry {
	inputs := []json.RawMessage{json.RawMessage(fmt.Sprintf(`{"type":"image","url":%q}`, tag))}
	if text != "" {
		raw, _ := json.Marshal(map[string]string{"type": "text", "text": text})
		inputs = append(inputs, raw)
	}
	return NewCodexQueueEntry("id-"+tag, "", inputs)
}

func wireTag(e CodexQueueEntry) string {
	var in struct{ URL string }
	_ = json.Unmarshal(e.Inputs()[0], &in)
	return in.URL
}

func wireTags(entries []CodexQueueEntry) []string {
	tags := make([]string, len(entries))
	for i, e := range entries {
		tags[i] = wireTag(e)
	}
	return tags
}

func (w *codexWire) call(_ context.Context, method string, params json.RawMessage, out any) error {
	var p struct {
		ID    string            `json:"queuedSubmissionId"`
		Input []json.RawMessage `json:"input"`
	}
	_ = json.Unmarshal(params, &p)
	switch method {
	case "thread/queue/list":
		type item struct {
			ID    string            `json:"id"`
			Input []json.RawMessage `json:"input"`
		}
		page := struct {
			Data []item `json:"data"`
		}{Data: []item{}}
		for _, e := range w.entries {
			page.Data = append(page.Data, item{e.ID(), e.Inputs()})
		}
		raw, _ := json.Marshal(page)
		return json.Unmarshal(raw, out)
	case "thread/queue/delete":
		w.writes = append(w.writes, "delete")
		n := len(w.entries)
		w.entries = slices.DeleteFunc(w.entries, func(e CodexQueueEntry) bool { return e.ID() == p.ID })
		return json.Unmarshal(fmt.Appendf(nil, `{"deleted":%v}`, len(w.entries) < n), out)
	case "thread/queue/add":
		w.writes = append(w.writes, "add")
		w.added++
		w.entries = append(w.entries, NewCodexQueueEntry(fmt.Sprint("again-", w.added), "", p.Input))
		return nil
	}
	return errors.New("unknown method " + method)
}

func (w *codexWire) RefreshQueue(string)                   {}
func (w *codexWire) RememberQueue(context.Context, string) {}
func (w *codexWire) NotifySessions()                       {}

// listed is what the session list shows of the queue: the projection the clients choose their edits on.
func (w *codexWire) listed() (shown []string, tags []string) {
	for _, e := range w.entries {
		raw, _ := json.Marshal(map[string]any{"id": e.ID(), "input": e.Inputs()})
		var entry codexqueue.Entry
		_ = json.Unmarshal(raw, &entry)
		if texts, _ := codexqueue.ExtractSnapshot([]codexqueue.Entry{entry}); len(texts) == 1 {
			shown, tags = append(shown, codexqueue.DisplayText(texts[0])), append(tags, wireTag(e))
		}
	}
	return shown, tags
}

func refusalCode(err error) string {
	var refused *rpc.Error
	if errors.As(err, &refused) {
		return refused.Code
	}
	return ""
}

// A message without words is not in the session list, so an edit chosen there neither names nor touches it.
func TestCodexQueueEditLeavesUnlistedMessages(t *testing.T) {
	for _, c := range []struct {
		name     string
		queue    []string // the words; "" is a picture alone
		keep     []int
		expected []string
		want     []string // tags
	}{
		{"delete the only listed one", []string{"", "A"}, []int{}, []string{"A"}, []string{"0"}},
		{"delete the only listed one, an older client", []string{"", "A"}, []int{}, nil, []string{"0"}},
		{"delete before a picture", []string{"A", "", "B"}, []int{1}, []string{"A", "B"}, []string{"1", "2"}},
		{"delete after a picture, an older client", []string{"A", "", "B"}, []int{0}, nil, []string{"0", "1"}},
		{"keep all", []string{"", "A", "", "B"}, []int{0, 1}, []string{"A", "B"}, []string{"0", "1", "2", "3"}},
		{"reorder around a picture", []string{"A", "", "B"}, []int{1, 0}, []string{"A", "B"}, []string{"2", "1", "0"}},
		{"reorder and delete", []string{"A", "", "B", "C"}, []int{2, 1}, []string{"A", "B", "C"}, []string{"1", "3", "2"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := &codexWire{}
			for i, text := range c.queue {
				w.entries = append(w.entries, wireEntry(fmt.Sprint(i), text))
			}
			listed, _ := w.listed()
			edit, err := CodexEditQueue(t.Context(), w.call, w, "thread", c.keep, c.expected, func() string { return "new" })
			if got := wireTags(w.entries); err != nil || !slices.Equal(got, c.want) {
				t.Fatalf("edit = %v, queue %q; want %q", err, got, c.want)
			}
			if !slices.Equal(edit.Queue, listed) {
				t.Fatalf("answered %q, listed %q", edit.Queue, listed)
			}
		})
	}
	w := &codexWire{entries: []CodexQueueEntry{wireEntry("0", "")}}
	if _, err := CodexEditQueue(t.Context(), w.call, w, "thread", []int{}, nil, nil); refusalCode(err) != "nothing_queued" || len(w.writes) != 0 {
		t.Fatalf("a queue that lists nothing = %v, writes %q", err, w.writes)
	}
}

// drawEdit draws what a client may ask of the listed queue: positions in and out of range, also twice, and the queue it
// saw, which it may not name (nil), or name empty, stale or right.
func drawEdit(t *rapid.T, listed []string) (keep []int, expected []string) {
	n := len(listed)
	switch rapid.IntRange(0, 3).Draw(t, "keep kind") {
	case 0:
		keep = rapid.SliceOfN(rapid.IntRange(-1, n), 0, n+1).Draw(t, "keep")
	default:
		all := make([]int, n)
		for i := range all {
			all[i] = i
		}
		keep = rapid.Permutation(all).Draw(t, "order")[:rapid.IntRange(0, n).Draw(t, "kept")]
		if rapid.Bool().Draw(t, "in order") {
			slices.Sort(keep)
		}
	}
	switch rapid.IntRange(0, 4).Draw(t, "expected kind") {
	case 0:
		return keep, nil
	case 1:
		return keep, []string{}
	case 2:
		return keep, rapid.SliceOfN(rapid.SampledFrom([]string{"A", "B", ""}), 0, 5).Draw(t, "expected")
	}
	return keep, append([]string{}, listed...)
}

// refusedEdit says, apart from the code, whether an edit has to be refused.
func refusedEdit(listed []string, keep []int, expected []string) bool {
	seen := map[int]bool{}
	for _, k := range keep {
		if k < 0 || k >= len(listed) || seen[k] {
			return true
		}
		seen[k] = true
	}
	return expected != nil && !slices.Equal(expected, listed)
}

func pick(tags []string, keep []int) []string {
	out := []string{}
	for _, k := range keep {
		out = append(out, tags[k])
	}
	return out
}

// Any Codex queue, any edit: a refused one writes nothing. Any other leaves exactly the kept messages in the order
// asked for, and every unlisted one where it was among them.
func TestCodexQueueEditProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		words := rapid.SampledFrom([]string{"", "", "A", "A", "B", "<persona-context>\nc\n</persona-context>", "<persona-context>\nc\n</persona-context>\nB"})
		w := &codexWire{}
		for i, text := range rapid.SliceOfN(words, 0, 7).Draw(t, "queue") {
			w.entries = append(w.entries, wireEntry(fmt.Sprint(i), text))
		}
		listed, tags := w.listed()
		before := wireTags(w.entries)
		keep, expected := drawEdit(t, listed)
		_, err := CodexEditQueue(t.Context(), w.call, w, "thread", keep, expected, func() string { return "new" })
		after := wireTags(w.entries)
		want := ""
		if len(listed) == 0 {
			want = "nothing_queued"
		} else if refusedEdit(listed, keep, expected) {
			want = "queue_changed"
		}
		if want != "" {
			if refusalCode(err) != want || len(w.writes) != 0 {
				t.Fatalf("keep %v of %q, expected %q = %v, writes %q; want %s", keep, listed, expected, err, w.writes, want)
			}
			return
		}
		if err != nil {
			t.Fatalf("keep %v of %q, expected %q = %v", keep, listed, expected, err)
		}
		kept := pick(tags, keep)
		// What is left of the queue, with the kept messages in the listed places in the order asked for.
		left, next := []string{}, 0
		for _, tag := range before {
			switch {
			case !slices.Contains(tags, tag):
				left = append(left, tag)
			case slices.Contains(kept, tag):
				left = append(left, kept[next])
				next++
			}
		}
		if !slices.Equal(after, left) {
			t.Fatalf("keep %v of %q (all %q) left %q, want %q", keep, tags, before, after, left)
		}
		if slices.IsSorted(keep) && slices.Contains(w.writes, "add") {
			t.Fatalf("keep %v moves nothing, writes %q", keep, w.writes)
		}
	})
}

// The same for Claude Code's queue, where every message is listed.
func TestQueueEditProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		q := &expectedQueue{}
		listed := rapid.SliceOfN(rapid.SampledFrom([]string{"A", "B", ""}), 0, 6).Draw(t, "queue")
		for i, text := range listed {
			q.queue = append(q.queue, NewW122QueueItem(fmt.Sprint(i), text, nil, false, nil))
		}
		before := q.ids()
		keep, expected := drawEdit(t, listed)
		_, err := W122QueueEdit(q, t.Context(), "s", keep, expected)
		want, code := pick(before, nil), ""
		switch {
		case len(listed) == 0:
			code = "nothing_queued"
		case refusedEdit(listed, keep, expected):
			want, code = before, "queue_changed"
		default:
			want = pick(before, keep)
		}
		if refusalCode(err) != code || !slices.Equal(q.ids(), want) || (err == nil) != (code == "") {
			t.Fatalf("keep %v of %q, expected %q = %v, left %q; want %q %s", keep, listed, expected, err, q.ids(), want, code)
		}
	})
}
