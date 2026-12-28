package conversationhistory

import (
	"context"
	"errors"
	"fmt"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
	"pgregory.net/rapid"
)

func expectedOwnTitle(c proto.Session) string {
	title := strings.TrimSpace(c.Title)
	if title == "" || title == "Claude Code" || title == path.Base(c.Cwd) {
		return ""
	}
	return title
}

func expectedPageItem(o Options, c proto.Session) assistantwire.AssistantConversation {
	item := assistantwire.AssistantConversation{
		ID:       c.SessionID,
		Title:    expectedOwnTitle(c),
		Main:     c.SessionID == o.main,
		Archived: c.Archived,
		Origin:   c.Origin,
		Updated:  c.UpdatedAt,
		Space:    c.Space,
	}
	if item.Main {
		item.Space = ""
	}
	if o.origins != nil {
		if origin, ok := o.origins(c.SessionID); ok && item.Origin == "" {
			item.Origin = origin
		}
	}
	if item.Origin == "" {
		item.Origin = DefaultOrigin
	}
	return item
}

// Page's window filter, newest-first stable order and offset/limit walk are checked against an independent model.
// Walking every page visits each conversation exactly once, reports a strictly advancing cursor and never mutates
// the input slice; titles with multibyte text survive byte for byte.
func TestPagePaginationAndOrderProperties(t *testing.T) {
	base := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	titles := []string{"", "   ", "Claude Code", "app", "\u6574\u7406\u4f1a\u8bae\u7eaa\u8981 \U0001f4dd", "\u666e\u901a\u5bf9\u8bdd", "  padded title  "}
	cwds := []string{"/w/app", "/w/\u5176\u4ed6", ""}
	spaces := []string{"", "health", "work"}
	sawEmpty, sawSingle, sawTie, sawMultiPage, sawHiddenTitle, sawKeptTitle := false, false, false, false, false, false
	{
		opts := Options{limit: 1}
		if res := Page(opts, nil); res.Total != 0 || len(res.Items) != 0 || res.NextOffset != nil || res.Items == nil {
			t.Fatalf("empty page = %+v", res)
		}
		sawEmpty = true
		single := []proto.Session{{SessionID: "only", Title: "app", Cwd: "/w/app", UpdatedAt: base}}
		res := Page(opts, single)
		if len(res.Items) != 1 || res.Items[0].Title != "" {
			t.Fatalf("single hidden-title page = %+v", res)
		}
		sawSingle, sawHiddenTitle = true, true
		kept := []proto.Session{{SessionID: "keep", Title: "Keep", Cwd: "/w/app", UpdatedAt: base}}
		res = Page(opts, kept)
		if len(res.Items) != 1 || res.Items[0].Title != "Keep" {
			t.Fatalf("kept-title page = %+v", res)
		}
		sawKeptTitle = true
		tie := []proto.Session{{SessionID: "t1", UpdatedAt: base}, {SessionID: "t2", UpdatedAt: base}}
		res = Page(Options{limit: 2}, tie)
		if len(res.Items) != 2 || res.Items[0].ID != "t1" || res.Items[1].ID != "t2" {
			t.Fatalf("tie page = %+v", res)
		}
		sawTie = true
		multi := []proto.Session{{SessionID: "m1", UpdatedAt: base.Add(time.Minute)}, {SessionID: "m2", UpdatedAt: base}}
		res = Page(opts, multi)
		if res.NextOffset == nil || *res.NextOffset != 1 {
			t.Fatalf("multi-page next = %v", res.NextOffset)
		}
		sawMultiPage = true
	}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 24).Draw(rt, "sessions")
		list := make([]proto.Session, n)
		for i := range list {
			list[i] = proto.Session{
				SessionID: fmt.Sprintf("chat-%02d", i),
				Title:     rapid.SampledFrom(titles).Draw(rt, "title"),
				Cwd:       rapid.SampledFrom(cwds).Draw(rt, "cwd"),
				Space:     rapid.SampledFrom(spaces).Draw(rt, "space"),
				Origin:    rapid.SampledFrom([]string{"", "user", "task", "spawned"}).Draw(rt, "origin"),
				Archived:  rapid.Bool().Draw(rt, "archived"),
				UpdatedAt: base.Add(-time.Duration(rapid.IntRange(0, 5).Draw(rt, "dur1")) * time.Minute),
			}
		}
		since := base.Add(-time.Duration(rapid.IntRange(0, 6).Draw(rt, "dur2")) * time.Minute)
		limit := rapid.IntRange(1, 7).Draw(rt, "limit")
		main := ""
		if n > 0 && rapid.Bool().Draw(rt, "has_main") {
			main = list[rapid.IntRange(0, n-1).Draw(rt, "main_index")].SessionID
		}
		opts := Options{
			since: since, limit: limit, main: main,
			origins: func(id string) (string, bool) {
				if id == "chat-00" {
					return "inbox", true
				}
				return "", false
			},
		}

		snapshot := slices.Clone(list)
		expected := make([]proto.Session, 0, len(list))
		for _, c := range list {
			if !c.UpdatedAt.Before(since) {
				expected = append(expected, c)
			}
		}
		slices.SortStableFunc(expected, func(a, b proto.Session) int {
			return b.UpdatedAt.Compare(a.UpdatedAt)
		})
		for i := 1; i < len(expected); i++ {
			if expected[i].UpdatedAt.Equal(expected[i-1].UpdatedAt) {
				sawTie = true
			}
		}

		var got []assistantwire.AssistantConversation
		offset := 0
		pages := 0
		for {
			pageOpts := opts
			pageOpts.offset = offset
			res := Page(pageOpts, list)
			if res.Items == nil {
				rt.Fatalf("Items must be non-nil even when empty (offset %d)", offset)
			}
			if res.Total != len(expected) {
				rt.Fatalf("total = %d, want %d", res.Total, len(expected))
			}
			wantEnd := min(offset+limit, len(expected))
			wantLen := 0
			if offset < len(expected) {
				wantLen = wantEnd - offset
			}
			if len(res.Items) != wantLen {
				rt.Fatalf("offset %d limit %d: page size = %d, want %d", offset, limit, len(res.Items), wantLen)
			}
			if wantEnd < len(expected) {
				if res.NextOffset == nil || *res.NextOffset != wantEnd {
					rt.Fatalf("offset %d: next = %v, want %d", offset, res.NextOffset, wantEnd)
				}
			} else if res.NextOffset != nil {
				rt.Fatalf("offset %d: unexpected next = %d", offset, *res.NextOffset)
			}
			got = append(got, res.Items...)
			pages++
			if res.NextOffset == nil {
				break
			}
			if *res.NextOffset <= offset {
				rt.Fatalf("next offset did not advance: %d -> %d", offset, *res.NextOffset)
			}
			offset = *res.NextOffset
			if pages > len(expected)+2 {
				rt.Fatalf("pagination did not terminate after %d pages", pages)
			}
		}
		if pages < 1 {
			rt.Fatalf("no page was read")
		}
		if len(expected) > limit {
			sawMultiPage = true
		}
		if len(got) != len(expected) {
			rt.Fatalf("walked %d items, want %d", len(got), len(expected))
		}
		for i, want := range expected {
			gotItem := got[i]
			wantItem := expectedPageItem(opts, want)
			if !reflect.DeepEqual(gotItem, wantItem) {
				rt.Fatalf("item %d = %+v, want %+v", i, gotItem, wantItem)
			}
			if !utf8.ValidString(gotItem.Title) || !utf8.ValidString(gotItem.ID) {
				rt.Fatalf("item %d lost UTF-8 validity: %+v", i, gotItem)
			}
			if wantItem.Title == "" {
				sawHiddenTitle = true
			} else {
				sawKeptTitle = true
			}
		}

		beyond := opts
		beyond.offset = len(expected) + 3
		res := Page(beyond, list)
		if res.Total != len(expected) || len(res.Items) != 0 || res.NextOffset != nil || res.Items == nil {
			rt.Fatalf("past-end page = total %d items %d next %v", res.Total, len(res.Items), res.NextOffset)
		}
		if !reflect.DeepEqual(snapshot, list) {
			rt.Fatalf("Page mutated its input list")
		}
		if len(list) == 0 {
			sawEmpty = true
		}
		if len(list) == 1 {
			sawSingle = true
		}
	})
	if !sawEmpty || !sawSingle || !sawTie || !sawMultiPage || !sawHiddenTitle || !sawKeptTitle {
		t.Fatalf("property coverage missing: empty=%v single=%v tie=%v multi=%v hidden=%v kept=%v",
			sawEmpty, sawSingle, sawTie, sawMultiPage, sawHiddenTitle, sawKeptTitle)
	}
}

// The until bound excludes conversations whose known start time is at or after the bound, while unknown and zero
// start times stay visible. since and until boundaries are inclusive and exclusive respectively.
func TestPageUntilBoundaryProperties(t *testing.T) {
	base := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	sawBefore, sawEqual, sawAfter, sawZero, sawUnknown := false, false, false, false, false
	{
		until := base
		list := []proto.Session{
			{SessionID: "before", UpdatedAt: base},
			{SessionID: "equal", UpdatedAt: base},
			{SessionID: "after", UpdatedAt: base},
			{SessionID: "zero", UpdatedAt: base},
			{SessionID: "unknown", UpdatedAt: base},
		}
		started := map[string]time.Time{
			"before": base.Add(-time.Minute),
			"equal":  base,
			"after":  base.Add(time.Minute),
			"zero":   time.Time{},
		}
		known := map[string]bool{"before": true, "equal": true, "after": true, "zero": true}
		opts := Options{since: base.Add(-time.Hour), until: until, limit: 64,
			startedAt: func(id string) (time.Time, bool) { return started[id], known[id] }}
		res := Page(opts, list)
		ids := map[string]bool{}
		for _, it := range res.Items {
			ids[it.ID] = true
		}
		if !ids["before"] || ids["equal"] || ids["after"] || !ids["zero"] || !ids["unknown"] {
			t.Fatalf("until deterministic page = %v", ids)
		}
		sawBefore, sawEqual, sawAfter, sawZero, sawUnknown = true, true, true, true, true
	}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 16).Draw(rt, "sessions")
		until := base.Add(-time.Duration(rapid.IntRange(0, 4).Draw(rt, "dur3")) * time.Minute)
		list := make([]proto.Session, n)
		started := map[string]time.Time{}
		known := map[string]bool{}
		for i := range list {
			id := fmt.Sprintf("s-%02d", i)
			list[i] = proto.Session{SessionID: id, UpdatedAt: base.Add(time.Duration(i) * time.Minute)}
			switch rapid.IntRange(0, 4).Draw(rt, "start_kind") {
			case 0:
				started[id] = until.Add(-time.Duration(rapid.IntRange(1, 3).Draw(rt, "dur4")) * time.Minute)
				known[id] = true
			case 1:
				started[id] = until
				known[id] = true
			case 2:
				started[id] = until.Add(time.Duration(rapid.IntRange(1, 3).Draw(rt, "dur5")) * time.Minute)
				known[id] = true
			case 3:
				started[id] = time.Time{}
				known[id] = true
			}
		}
		opts := Options{
			since: base.Add(-time.Hour), until: until, limit: 64,
			startedAt: func(id string) (time.Time, bool) {
				return started[id], known[id]
			},
		}
		res := Page(opts, list)
		var wantIDs []string
		for _, c := range list {
			st, has := started[c.SessionID]
			if known[c.SessionID] {
				has = true
			}
			if has && !st.IsZero() && !st.Before(until) {
				if st.Equal(until) {
					sawEqual = true
				} else {
					sawAfter = true
				}
				continue
			}
			if has && st.IsZero() {
				sawZero = true
			}
			if !has {
				sawUnknown = true
			}
			if known[c.SessionID] && st.Before(until) {
				sawBefore = true
			}
			wantIDs = append(wantIDs, c.SessionID)
		}
		// Newest-first order reverses the increasing UpdatedAt input.
		slices.Reverse(wantIDs)
		var gotIDs []string
		for _, it := range res.Items {
			gotIDs = append(gotIDs, it.ID)
		}
		if !slices.Equal(gotIDs, wantIDs) {
			rt.Fatalf("until=%v ids = %v, want %v", until, gotIDs, wantIDs)
		}
		if res.Total != len(wantIDs) {
			rt.Fatalf("total = %d, want %d", res.Total, len(wantIDs))
		}
	})
	if !sawBefore || !sawEqual || !sawAfter || !sawZero || !sawUnknown {
		t.Fatalf("until coverage missing: before=%v equal=%v after=%v zero=%v unknown=%v",
			sawBefore, sawEqual, sawAfter, sawZero, sawUnknown)
	}
}

func TestParseTimeParamProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		method := rapid.StringMatching(`[a-zA-Z.]{1,12}`).Draw(rt, "method")
		name := rapid.StringMatching(`[a-z_]{1,10}`).Draw(rt, "name")
		required := rapid.Bool().Draw(rt, "required")

		when := time.Unix(rapid.Int64Range(0, 4_000_000_000).Draw(rt, "sec"), rapid.Int64Range(0, 999_999_999).Draw(rt, "nsec")).UTC()
		text := when.Format(time.RFC3339Nano)
		got, err := ParseTimeParam(method, name, text, required)
		if err != nil || !got.Equal(when) {
			rt.Fatalf("ParseTimeParam(%q) = %v, %v; want %v", text, got, err, when)
		}

		zero, err := ParseTimeParam(method, name, "", required)
		if required {
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != bus.CodeInvalidParams ||
				!strings.Contains(re.Message, method) || !strings.Contains(re.Message, name) {
				rt.Fatalf("required empty error = %v, want invalid_params naming %s/%s", err, method, name)
			}
			if !zero.IsZero() {
				rt.Fatalf("required empty time = %v, want zero", zero)
			}
		} else if err != nil || !zero.IsZero() {
			rt.Fatalf("optional empty = %v, %v; want zero, nil", zero, err)
		}

		bad := "not-a-time-" + rapid.StringMatching(`[a-z]{1,6}`).Draw(rt, "bad")
		if _, err := ParseTimeParam(method, name, bad, false); err == nil {
			rt.Fatalf("ParseTimeParam(%q) accepted invalid input", bad)
		} else {
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != bus.CodeInvalidParams ||
				!strings.Contains(re.Message, method) || !strings.Contains(re.Message, name) {
				rt.Fatalf("invalid error = %v, want invalid_params naming %s/%s", err, method, name)
			}
		}
	})
}

func TestOwnTitleProperties(t *testing.T) {
	titles := []string{"", " ", "Claude Code", "  Claude Code  ", "app", "app ", "\u6574\u7406\u4f1a\u8bae\u7eaa\u8981 \U0001f4dd", "a/b"}
	cwds := []string{"", "/w/app", "/w/app/", "/", "/w/\u5176\u4ed6", "app"}
	sawHidden, sawKept := false, false
	for _, title := range titles {
		for _, cwd := range cwds {
			c := proto.Session{Title: title, Cwd: cwd}
			got := OwnTitle(c)
			want := expectedOwnTitle(c)
			if got != want {
				t.Fatalf("OwnTitle(title=%q, cwd=%q) = %q, want %q", title, cwd, got, want)
			}
			if !utf8.ValidString(got) {
				t.Fatalf("OwnTitle(title=%q, cwd=%q) returned invalid UTF-8 %q", title, cwd, got)
			}
			if got == "" {
				sawHidden = true
			} else {
				sawKept = true
			}
		}
	}
	if !sawHidden || !sawKept {
		t.Fatalf("OwnTitle coverage missing: hidden=%v kept=%v", sawHidden, sawKept)
	}
}

// FetchMachine follows cursors until the node stops, caps one scan at maxHistoryPages, and always sends the
// assistant-only full-page request with the exact RFC 3339 window. The cursor chain is validated on every call.
func TestFetchMachineCursorPaginationProperties(t *testing.T) {
	base := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	sawEmpty, sawMulti, sawCapped := false, false, false
	{
		calls := 0
		call := func(_ context.Context, _, _ string, _, out any) error {
			if calls > 0 {
				t.Fatalf("empty scenario called %d times", calls+1)
			}
			calls++
			out.(*historywire.Answer).Rows = nil
			return nil
		}
		rows, err := FetchMachine(context.Background(), call, "m1", base.Add(-time.Hour), time.Time{})
		if err != nil || len(rows) != 0 || calls != 1 {
			t.Fatalf("empty FetchMachine = %d rows, %v, calls %d", len(rows), err, calls)
		}
		sawEmpty = true
		calls = 0
		call = func(_ context.Context, _, _ string, params, out any) error {
			cursor, _ := params.(map[string]any)["cursor"].(string)
			ans := out.(*historywire.Answer)
			switch cursor {
			case "":
				ans.Rows = []historywire.Row{testRow("d0", base, nil)}
				ans.NextCursor = "c1"
			case "c1":
				ans.Rows = []historywire.Row{testRow("d1", base, nil)}
			default:
				t.Fatalf("unexpected cursor %q", cursor)
			}
			calls++
			return nil
		}
		rows, err = FetchMachine(context.Background(), call, "m1", base.Add(-time.Hour), time.Time{})
		if err != nil || len(rows) != 2 || calls != 2 {
			t.Fatalf("multi FetchMachine = %d rows, %v, calls %d", len(rows), err, calls)
		}
		sawMulti = true
		calls = 0
		call = func(_ context.Context, _, _ string, _, out any) error {
			ans := out.(*historywire.Answer)
			ans.Rows = []historywire.Row{testRow(fmt.Sprintf("cap-%d", calls), base, nil)}
			ans.NextCursor = fmt.Sprintf("cap-%d", calls+1)
			calls++
			return nil
		}
		rows, err = FetchMachine(context.Background(), call, "m1", base.Add(-time.Hour), time.Time{})
		if err != nil || len(rows) != maxHistoryPages || calls != maxHistoryPages {
			t.Fatalf("capped FetchMachine = %d rows, %v, calls %d", len(rows), err, calls)
		}
		sawCapped = true
	}

	rapid.Check(t, func(rt *rapid.T) {
		pages := rapid.IntRange(0, 25).Draw(rt, "pages")
		pageRows := make([][]historywire.Row, pages)
		for i := range pageRows {
			count := rapid.IntRange(0, 3).Draw(rt, "rows")
			pageRows[i] = make([]historywire.Row, count)
			for j := range pageRows[i] {
				pageRows[i][j] = testRow(fmt.Sprintf("p%d-r%d", i, j), base.Add(-time.Duration(i*10+j)*time.Second), nil)
			}
		}
		since := base.Add(-48 * time.Hour)
		var until time.Time
		if rapid.Bool().Draw(rt, "has_until") {
			until = base.Add(time.Duration(rapid.IntRange(0, 120).Draw(rt, "dur6")) * time.Minute)
		}
		calls := 0
		call := func(_ context.Context, machine, method string, params, out any) error {
			if machine != "m1" || method != "sessions.history" {
				rt.Fatalf("unexpected call %s/%s", machine, method)
			}
			p, ok := params.(map[string]any)
			if !ok {
				rt.Fatalf("params type %T", params)
			}
			if p["since"] != since.UTC().Format(time.RFC3339Nano) {
				rt.Fatalf("since = %v, want %s", p["since"], since.UTC().Format(time.RFC3339Nano))
			}
			if p["assistant"] != true || p["limit"] != historywire.MaxLimit {
				rt.Fatalf("assistant/limit = %v/%v", p["assistant"], p["limit"])
			}
			if until.IsZero() {
				if _, present := p["until"]; present {
					rt.Fatalf("zero until must be omitted, got %v", p["until"])
				}
			} else if p["until"] != until.UTC().Format(time.RFC3339Nano) {
				rt.Fatalf("until = %v, want %s", p["until"], until.UTC().Format(time.RFC3339Nano))
			}
			wantCursor := ""
			if calls > 0 {
				wantCursor = fmt.Sprintf("c%d", calls)
			}
			cursor, _ := p["cursor"].(string)
			if cursor != wantCursor {
				rt.Fatalf("call %d cursor = %q, want %q", calls, cursor, wantCursor)
			}
			if calls >= len(pageRows) {
				if len(pageRows) == 0 && calls == 0 {
					out.(*historywire.Answer).Rows = nil
					calls++
					return nil
				}
				rt.Fatalf("call %d past %d scripted pages", calls, len(pageRows))
			}
			ans := out.(*historywire.Answer)
			ans.Rows = pageRows[calls]
			if calls+1 < len(pageRows) {
				ans.NextCursor = fmt.Sprintf("c%d", calls+1)
			}
			calls++
			return nil
		}

		rows, err := FetchMachine(context.Background(), call, "m1", since, until)
		if err != nil {
			rt.Fatalf("FetchMachine error = %v", err)
		}
		consumed := len(pageRows)
		if consumed > maxHistoryPages {
			consumed = maxHistoryPages
		}
		if pages == 0 {
			consumed = 1
		}
		if calls != consumed {
			rt.Fatalf("calls = %d, want %d for %d scripted pages", calls, consumed, pages)
		}
		var wantRows []historywire.Row
		for i := 0; i < len(pageRows) && i < maxHistoryPages; i++ {
			wantRows = append(wantRows, pageRows[i]...)
		}
		if !reflect.DeepEqual(rows, wantRows) {
			rt.Fatalf("rows = %d, want %d", len(rows), len(wantRows))
		}
		if pages == 0 {
			sawEmpty = true
		}
		if pages >= 2 && pages <= maxHistoryPages {
			sawMulti = true
		}
		if pages > maxHistoryPages {
			sawCapped = true
		}
	})
	if !sawEmpty || !sawMulti || !sawCapped {
		t.Fatalf("FetchMachine coverage missing: empty=%v multi=%v capped=%v", sawEmpty, sawMulti, sawCapped)
	}
}

func TestFetchMachineStopsOnRepeatedCursorAndKeepsRowsBeforeError(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

	t.Run("repeated cursor stops after appending that page", func(t *testing.T) {
		calls := 0
		call := func(_ context.Context, _, _ string, params, out any) error {
			p := params.(map[string]any)
			cursor, _ := p["cursor"].(string)
			calls++
			ans := out.(*historywire.Answer)
			switch cursor {
			case "":
				ans.Rows = []historywire.Row{testRow("a", now, nil)}
				ans.NextCursor = "loop"
			case "loop":
				ans.Rows = []historywire.Row{testRow("b", now, nil)}
				ans.NextCursor = "loop"
			default:
				t.Fatalf("unexpected cursor %q", cursor)
			}
			return nil
		}
		rows, err := FetchMachine(ctx, call, "m1", now.Add(-time.Hour), time.Time{})
		if err != nil || calls != 2 || len(rows) != 2 || rows[0].Session.SessionID != "a" || rows[1].Session.SessionID != "b" {
			t.Fatalf("rows=%v calls=%d err=%v, want [a b] in 2 calls", rows, calls, err)
		}
	})

	t.Run("error returns rows from earlier pages", func(t *testing.T) {
		sentinel := errors.New("node offline")
		calls := 0
		call := func(_ context.Context, _, _ string, params, out any) error {
			p := params.(map[string]any)
			cursor, _ := p["cursor"].(string)
			calls++
			ans := out.(*historywire.Answer)
			switch cursor {
			case "":
				ans.Rows = []historywire.Row{testRow("a", now, nil)}
				ans.NextCursor = "p2"
				return nil
			case "p2":
				ans.Rows = []historywire.Row{testRow("dropped", now, nil)}
				return sentinel
			default:
				t.Fatalf("unexpected cursor %q", cursor)
				return nil
			}
		}
		rows, err := FetchMachine(ctx, call, "m1", now, time.Time{})
		if !errors.Is(err, sentinel) || calls != 2 || len(rows) != 1 || rows[0].Session.SessionID != "a" {
			t.Fatalf("rows=%v calls=%d err=%v, want [a] then sentinel", rows, calls, err)
		}
	})
}
