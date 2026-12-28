package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type checklistTransport func(*http.Request) (*http.Response, error)

func (f checklistTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func checklistFixture(t *testing.T, respond func(string, url.Values) (int, string)) *app {
	t.Helper()
	a := &app{client: newClient("https://memos.example.com", testToken), username: "reader", creator: "users/reader", receipts: newWriteStore("")}
	a.client.http.Transport = checklistTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer "+testToken || r.URL.Host != "memos.example.com" ||
			strings.Contains(r.URL.String(), testToken) || r.Body != nil {
			t.Fatal("unexpected personal request")
		}
		status, data := respond(r.URL.Path, r.URL.Query())
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	return a
}

func notePayload(t *testing.T, id, body string, pinned bool) string {
	t.Helper()
	raw, err := json.Marshal(memo{Name: "memos/" + id, Creator: "users/reader", Content: body, Pinned: pinned, State: "NORMAL",
		Visibility: "PRIVATE", Snippet: "Hidden snippet", UpdateTime: "2028-02-29T10:00:00Z", Tags: []string{"Hidden tag"}})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func readChecklist(t *testing.T, a *app, input string) (checklistAnswer, string) {
	t.Helper()
	raw, err := a.callTool(t.Context(), checklistTool, []byte(input))
	if err != nil {
		t.Fatal(err)
	}
	var r checklistAnswer
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{testToken, "Hidden", "private-link", "users/reader", "next-page", "secret title"} {
		if strings.Contains(raw, secret) {
			t.Fatal("unexpected source data", secret)
		}
	}
	return r, raw
}

func TestChecklistPaginationAndPrivateViews(t *testing.T) {
	var tokens []string
	a := checklistFixture(t, func(path string, q url.Values) (int, string) {
		if path != "/api/memos" || q.Get("filter") != `creator == "users/reader" && has_task_list == true` ||
			q.Get("pageSize") != "25" || q.Get("state") != "NORMAL" || q.Get("orderBy") != "pinned desc, create_time desc, name asc" {
			t.Fatal(path, q)
		}
		tokens = append(tokens, q.Get("pageToken"))
		if q.Get("pageToken") == "" {
			note := notePayload(t, "first", "# secret title\n- [x] Parent\n  - [ ] Child\n- [ ] Other\n  - [x] Finished", true)
			return 200, `{"memos":[` + note + `],"nextPageToken":"next-page"}`
		}
		note := notePayload(t, "second", "- [ ] [Read](https://example.com/private-link)\n"+strings.Repeat("- [ ] Check\n", 13), false)
		return 200, `{"memos":[` + note + `],"nextPageToken":"still-more"}`
	})
	got, raw := readChecklist(t, a, "{}")
	if got.Pages != 2 || got.Notes != 2 || got.WithTasks != 2 || !got.More || got.Totals.Total != 18 || got.Totals.Open != 16 ||
		got.Totals.Ready != 15 || got.Totals.ChildrenDone != 1 || got.Totals.CheckedWithOpen != 1 || got.Totals.OpenUnderChecked != 1 ||
		len(got.Rows) != 0 || len(got.Summaries) != 0 || len(got.Revision) != 64 || strings.Contains(raw, "Child") || strings.Contains(raw, `"memo_id"`) ||
		!slices.Equal(tokens, []string{"", "next-page", "", "next-page"}) {
		t.Fatal(raw, tokens)
	}
	notes, _ := readChecklist(t, a, `{"section":"notes"}`)
	if notes.Matches != 2 || !notes.Summaries[0].Pinned || notes.Summaries[0].Totals.Total != 4 || notes.Summaries[1].Totals.Open != 14 {
		t.Fatal(notes)
	}
	first, raw := readChecklist(t, a, `{"section":"ready"}`)
	if first.Matches != 15 || len(first.Rows) != 12 || first.Next != 12 || first.Rows[0].Line != 3 || first.Rows[0].MemoID != "first" ||
		first.Rows[0].Parent != 2 || !first.Rows[0].CheckedAbove || strings.Contains(raw, "Check") || strings.Contains(raw, "Child") {
		t.Fatal(raw)
	}
	page, raw := readChecklist(t, a, fmt.Sprintf(`{"section":"ready","offset":12,"revision":%q}`, first.Revision))
	if page.Next != 0 || len(page.Rows) != 3 || page.Rows[0].Line != 12 || page.Rows[2].Line != 14 || !reflect.DeepEqual(page.Totals, got.Totals) {
		t.Fatal(raw)
	}
	details, raw := readChecklist(t, a, `{"section":"ready","include_text":true}`)
	if details.Rows[0].Excerpt != "Child" || details.Rows[1].Excerpt != "Read" || details.Revision == first.Revision {
		t.Fatal(raw)
	}
	review, _ := readChecklist(t, a, `{"section":"review"}`)
	if review.Matches != 2 || review.Rows[0].Line != 2 || review.Rows[1].Line != 4 {
		t.Fatal(review)
	}
	for _, selection := range []struct {
		mode  string
		count int
	}{{"open", 16}, {"checked", 2}, {"all", 18}} {
		reply, _ := readChecklist(t, a, fmt.Sprintf(`{"section":%q}`, selection.mode))
		if reply.Matches != selection.count {
			t.Fatal(selection, reply)
		}
	}
	if a.status()["state"] != "ok" || a.status()["last_sync"] == nil {
		t.Fatal(a.status())
	}
}

func TestExplicitMemoAndEscapedFilterNeverChangeScope(t *testing.T) {
	search := `buy "paper" || true`
	var paths []string
	a := checklistFixture(t, func(path string, q url.Values) (int, string) {
		paths = append(paths, path)
		note := notePayload(t, "own", "- [ ] One\n- [x] Two", true)
		if path == "/api/memos/own" {
			if len(q) != 0 {
				t.Fatal(q)
			}
			return 200, note
		}
		if path != "/api/memos" || q.Get("filter") != `creator == "users/reader" && has_task_list == true && pinned == true && content.contains("buy \"paper\" || true")` {
			t.Fatal(path, q)
		}
		return 200, `{"memos":[` + note + `]}`
	})
	one, _ := readChecklist(t, a, `{"memo_id":"own","section":"open"}`)
	raw, _ := json.Marshal(checklistQuery{Query: search, Pinned: true, Pages: 1, Section: "open"})
	few, _ := readChecklist(t, a, string(raw))
	if one.Matches != 1 || one.Rows[0].MemoID != "own" || few.Matches != 1 || one.Revision == few.Revision ||
		!slices.Equal(paths, []string{"/api/memos/own", "/api/memos/own", "/api/memos", "/api/memos"}) {
		t.Fatal(paths, one, few)
	}
}

func TestNoPartialChecklistAfterAccountChangeUnreadableNoteOrInterruptedPage(t *testing.T) {
	for _, mode := range []string{"foreign", "missing", "state", "missing_content", "revision", "account", "cancel", "rate", "denied",
		"bad_token", "repeated_token", "repeated_memo", "wrong_case", "duplicate", "too_many", "over_budget", "empty", "wrong_id"} {
		t.Run(mode, func(t *testing.T) {
			var a *app
			calls := 0
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			a = checklistFixture(t, func(path string, q url.Values) (int, string) {
				calls++
				good := notePayload(t, "a", "- [ ] Private work", false)
				if mode == "wrong_id" {
					return 200, good
				}
				extra := ""
				switch mode {
				case "foreign":
					good = strings.Replace(good, "users/reader", "users/other", 1)
				case "missing":
					return 200, `{"nextPageToken":"x"}`
				case "state":
					good = strings.Replace(good, "NORMAL", "ARCHIVED", 1)
				case "missing_content":
					good = strings.Replace(good, `"content":`, `"preview":`, 1)
				case "revision":
					if calls == 2 {
						good = strings.Replace(good, "Private work", "Private edit", 1)
					}
				case "account":
					a.mu.Lock()
					a.gen++
					a.creator = "users/other"
					a.mu.Unlock()
				case "cancel":
					cancel()
				case "denied", "rate":
					extra = `,"nextPageToken":"next"`
					if calls == 2 {
						if mode == "denied" {
							return 403, "private access error"
						}
						return 429, "private rate error"
					}
				case "bad_token":
					extra = `,"nextPageToken":"hidden\nvalue"`
				case "repeated_token":
					extra = `,"nextPageToken":"next"`
					if calls > 1 {
						good = notePayload(t, "b", "- [ ] Private work", false)
					}
				case "repeated_memo":
					if calls == 1 {
						extra = `,"nextPageToken":"next"`
					}
				case "wrong_case":
					good = strings.Replace(good, "creator", "Creator", 1)
				case "duplicate":
					good = strings.Replace(good, `"creator":`, `"creator":"users/other","creator":`, 1)
				case "too_many":
					good = strings.Repeat(good+",", 25) + good
				case "over_budget":
					good = notePayload(t, "a", strings.Repeat("x", maxTaskNoteBytes+1), false)
				case "empty":
					return 204, ""
				}
				return 200, `{"memos":[` + good + `]` + extra + "}"
			})
			input := `{"section":"open","include_text":true}`
			if mode == "wrong_id" {
				input = `{"memo_id":"different"}`
			}
			text, err := a.callTool(ctx, checklistTool, []byte(input))
			if err == nil || text != "" || strings.Contains(strings.ToLower(err.Error()), "private") || a.status()["last_sync"] != nil {
				t.Fatal(text, err, a.status())
			}
			switch mode {
			case "denied":
				if a.status()["state"] != "not_signed_in" {
					t.Fatal(a.status())
				}
			case "rate":
				if a.status()["state"] != "rate_limited" {
					t.Fatal(a.status())
				}
			case "account":
				if calls != 1 {
					t.Fatal("used old client", calls)
				}
			case "cancel":
				if calls != 1 || !errors.Is(err, context.Canceled) {
					t.Fatal(calls, err)
				}
			}
		})
	}
}

func TestChecklistReadOnlyDiscoveryAndStrictParameters(t *testing.T) {
	a := checklistFixture(t, func(_ string, _ url.Values) (int, string) { t.Fatal("invalid request reached Memos"); return 500, "" })
	for _, method := range []string{"tools.list", "actions.list"} {
		result, err := a.connector(t.Context(), method, []byte("{}"))
		if err != nil {
			t.Fatal(err)
		}
		tools := result.(map[string]any)["tools"].([]tool)
		if slices.ContainsFunc(tools, func(item tool) bool { return item.Name == checklistTool }) != (method == "tools.list") {
			t.Fatal(method)
		}
	}
	for _, input := range []string{
		`null`, `{}{}`, `{"memo_id":"../bad"}`, `{"memo_id":"x","pages":1}`, `{"memo_id":"x","pinned_only":true}`, `{"memo_id":"x","query":"text"}`,
		`{"pages":0}`, `{"pages":5}`, `{"pages":1.5}`, `{"query":" "}`, `{"include_text":true}`, `{"section":"notes","include_text":true}`,
		`{"section":"future"}`, `{"section":"open","offset":12}`, `{"offset":-1}`, `{"Section":"all"}`, `{"offset":null}`,
		`{"revision":"short"}`, `{"section":"all","section":"open"}`, `{"creator":"users/other"}`, `{"filter":"true"}`,
	} {
		for _, lang := range []string{"en", "ja", "zh-Hans"} {
			a.client.locale = lang
			text, err := a.callTool(t.Context(), checklistTool, []byte(input))
			if text != "" || err == nil || err.Error() != textsFor(lang).taskInput {
				t.Error(input, err)
			}
		}
	}
}
