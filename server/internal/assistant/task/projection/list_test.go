package projection

import (
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func readTaskListReply(t *testing.T, q url.Values, list assistantwire.TaskList) (assistantwire.TaskList, int) {
	t.Helper()
	page, err := assistantwire.ReadTaskPage(q)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := TaskListReply(page, list)
	if err != nil {
		t.Fatal(err)
	}
	var got assistantwire.TaskList
	if err := json.Unmarshal([]byte(reply), &got); err != nil {
		t.Fatal(err)
	}
	if got.Counts != list.Counts {
		t.Fatalf("counts = %+v, want %+v", got.Counts, list.Counts)
	}
	return got, len(reply)
}

func TestTaskListReplyPagesAllActiveTasks(t *testing.T) {
	list := assistantwire.TaskList{Counts: assistantwire.TaskListCounts{Open: 50}}
	for i := range 50 {
		list.Tasks = append(list.Tasks, assistantwire.TaskSummary{
			ID: assistantwire.TaskID(fmt.Sprintf("task-%02d", i)), Manager: "assistant",
			Title: assistantwire.TaskTitle(strings.Repeat("Review <A&B> 界 ", 4)),
			Phase: assistantwire.CoreTaskPhaseIdle, UpdatedAt: time.Unix(123, 0).UTC(),
		})
	}
	// A byte cut can also replace a cursor already set by the row limit.
	for _, q := range []url.Values{{}, {"limit": {"40"}}, {"limit": {"3"}}} {
		seen := 0
		for {
			got, size := readTaskListReply(t, q, list)
			n := len(got.Tasks)
			if size > 9000 || n == 0 || seen+n > len(list.Tasks) {
				t.Fatalf("after %d tasks: %d bytes, %d rows", seen, size, n)
			}
			if q.Get("limit") == "3" && n != min(3, len(list.Tasks)-seen) {
				t.Fatalf("limit 3 after %d tasks: got %d rows", seen, n)
			}
			if !reflect.DeepEqual(got.Tasks, list.Tasks[seen:seen+n]) {
				t.Fatalf("missing, repeated or changed row after %d tasks", seen)
			}
			seen += n
			if got.NextCursor == "" {
				break
			}
			q.Set("cursor", got.NextCursor.String())
		}
		if seen != 50 {
			t.Fatalf("read %d tasks, want 50", seen)
		}
	}
}

func TestTaskListReplyFitsEnvelope(t *testing.T) {
	at := time.Unix(123, 0).UTC()
	rows := []assistantwire.TaskSummary{
		{ID: "a", Manager: "m", Title: "test", UpdatedAt: at},
		{ID: "b", Manager: "m", Title: "test", UpdatedAt: at},
		{ID: "c", Manager: "m", Title: "test", UpdatedAt: at},
	}
	list := assistantwire.TaskList{Tasks: rows, Counts: assistantwire.TaskListCounts{Open: 3, Closed: 17}}
	q := url.Values{"q": {"test"}}
	page, err := assistantwire.ReadTaskPage(q)
	if err != nil {
		t.Fatal(err)
	}
	// Make the third row larger than the search-bound cursor, then fill
	// the first page to exactly 9000 bytes with the first two rows.
	want := list
	want.Tasks, want.NextCursor = page.Slice(rows[:2], true)
	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	rows[2].Title += assistantwire.TaskTitle(strings.Repeat("c", len(want.NextCursor)))
	rows[1].Title += assistantwire.TaskTitle(strings.Repeat("x", 9000-len(encoded)))
	got, size := readTaskListReply(t, q, list)
	if size != 9000 || len(got.Tasks) != 2 || got.NextCursor != want.NextCursor {
		t.Fatalf("exact fit: %d bytes, %d rows, cursor %q", size, len(got.Tasks), got.NextCursor)
	}

	// One more byte moves b to the final page, which omits the cursor.
	rows[1].Title += "x"
	got, size = readTaskListReply(t, q, list)
	if size > 9000 || len(got.Tasks) != 1 || got.Tasks[0].ID != "a" || got.NextCursor == "" {
		t.Fatalf("one byte over: %d bytes, %d rows, cursor %q", size, len(got.Tasks), got.NextCursor)
	}
	q.Set("cursor", got.NextCursor.String())
	last, size := readTaskListReply(t, q, list)
	if size > 9000 || len(last.Tasks) != 2 || last.Tasks[0].ID != "b" || last.Tasks[1].ID != "c" || last.NextCursor != "" {
		t.Fatalf("final page: %d bytes, %d rows, cursor %q", size, len(last.Tasks), last.NextCursor)
	}
}

func TestTaskListReplyOversizedRowAdvances(t *testing.T) {
	at := time.Unix(123, 0).UTC()
	title := assistantwire.TaskTitle(strings.Repeat("界", 3100))
	list := assistantwire.TaskList{Tasks: []assistantwire.TaskSummary{
		{ID: "a", Manager: "m", Title: title, UpdatedAt: at},
		{ID: "b", Manager: "m", Title: "next", UpdatedAt: at},
	}, Counts: assistantwire.TaskListCounts{Open: 2}}
	first, size := readTaskListReply(t, nil, list)
	if size <= 9000 || len(first.Tasks) != 1 || first.Tasks[0].Title != title || first.NextCursor == "" {
		t.Fatalf("oversized page: %d bytes, %d rows, cursor %q", size, len(first.Tasks), first.NextCursor)
	}
	last, _ := readTaskListReply(t, url.Values{"cursor": {first.NextCursor.String()}}, list)
	if len(last.Tasks) != 1 || last.Tasks[0].ID != "b" || last.NextCursor != "" {
		t.Fatalf("after oversized task: %d rows, cursor %q", len(last.Tasks), last.NextCursor)
	}
}
