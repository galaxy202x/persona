package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxViewItems    = 250
	maxDraftIDBytes = maxRequestIDBytes - len("ui-create:")
)

type pageState struct {
	Query    string `json:"q,omitempty"`
	Cursor   string `json:"c,omitempty"`
	PageID   string `json:"p,omitempty"`
	Mode     string `json:"m,omitempty"`
	DraftID  string `json:"d,omitempty"`
	Title    string `json:"t,omitempty"`
	Content  string `json:"b,omitempty"`
	ParentID string `json:"r,omitempty"`
	Kind     string `json:"k,omitempty"`
}

func validDraftID(id string) error {
	if len(id) == 0 || len(id) > maxDraftIDBytes || strings.TrimSpace(id) != id || !utf8.ValidString(id) {
		return errors.New("invalid draft ID")
	}
	for _, r := range id {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return errors.New("invalid draft ID")
		}
	}
	return nil
}

func validMode(mode string) bool {
	switch mode {
	case "", "list", "detail", "create", "review", "append", "review-append":
		return true
	default:
		return false
	}
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil || len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if r.State != "" {
		raw := []byte(r.State)
		if err := checkStrictJSONObject(raw, wire.StateMost, true); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
		dec := json.NewDecoder(strings.NewReader(r.State))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&st); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
		if _, err := dec.Token(); err != io.EOF {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if !validMode(st.Mode) ||
		validQuery(st.Query) != nil ||
		!utf8.ValidString(st.Title) || utf8.RuneCountInString(st.Title) > 500 ||
		!utf8.ValidString(st.Content) || utf8.RuneCountInString(st.Content) > 2000 ||
		(st.Cursor != "" && validCursor(st.Cursor) != nil) ||
		(st.PageID != "" && validNotionID(st.PageID) != nil) ||
		(st.DraftID != "" && validDraftID(st.DraftID) != nil) ||
		(st.ParentID != "" && validNotionID(st.ParentID) != nil) ||
		(st.Kind != "" && st.Kind != "paragraph" && st.Kind != "todo") {
		return pageState{}, errors.New("invalid page state")
	}
	return st, nil
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return a.page(ctx, r, st)
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	switch r.Action {
	case "search":
		if err := validQuery(r.Values["q"]); err != nil {
			return nil, err
		}
		st = pageState{Mode: "list", Query: r.Values["q"]}
	case "more":
		if st.Cursor == "" {
			return nil, errors.New("no further page")
		}
		st = pageState{Mode: "list", Query: st.Query, Cursor: st.Cursor}
	case "detail":
		if err := validNotionID(r.Values["id"]); err != nil {
			return nil, err
		}
		st = pageState{Mode: "detail", Query: st.Query, Cursor: st.Cursor, PageID: r.Values["id"]}
	case "back":
		st = pageState{Mode: "list", Query: st.Query, Cursor: st.Cursor}
	case "create":
		st = pageState{Mode: "create", DraftID: randomID()}
	case "review-create":
		if err := validNotionID(r.Values["parent_id"]); err != nil {
			return nil, err
		}
		if err := validTitle(r.Values["title"], 500); err != nil {
			return nil, err
		}
		if r.Values["content"] != "" {
			if err := validNote(r.Values["content"], 2000); err != nil {
				return nil, err
			}
		}
		st = pageState{
			Mode:     "review",
			DraftID:  st.DraftID,
			ParentID: r.Values["parent_id"],
			Title:    r.Values["title"],
			Content:  r.Values["content"],
		}
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("page draft exceeds page state limit")
		}
	case "confirm-create":
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("the create form expired")
		}
		raw, err := json.Marshal(createArgs{ParentID: st.ParentID, Title: st.Title, Content: st.Content})
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, "ui-create:"+st.DraftID, "notion_create", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out.Text, Pop: true}, nil
	case "append":
		if err := validNotionID(st.PageID); err != nil {
			return nil, err
		}
		st = pageState{Mode: "append", PageID: st.PageID, DraftID: randomID()}
	case "review-append":
		if err := validNotionID(st.PageID); err != nil {
			return nil, err
		}
		if r.Values["kind"] != "paragraph" && r.Values["kind"] != "todo" {
			return nil, errors.New("choose paragraph or todo")
		}
		if err := validNote(r.Values["text"], 2000); err != nil {
			return nil, err
		}
		st = pageState{
			Mode:    "review-append",
			PageID:  st.PageID,
			DraftID: st.DraftID,
			Kind:    r.Values["kind"],
			Content: r.Values["text"],
		}
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("note draft exceeds page state limit")
		}
	case "confirm-append":
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("the note form expired")
		}
		raw, err := json.Marshal(appendArgs{PageID: st.PageID, Kind: st.Kind, Text: st.Content})
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, "ui-append:"+st.DraftID, "notion_append", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out.Text, Pop: true}, nil
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, err
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	cl, _, _ := a.snapshot()
	if cl == nil || cl.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingToken}}}}}, nil
	}
	if st.Mode == "create" {
		return a.createView(ctx, r, pageState{Mode: "create", DraftID: st.DraftID}, cl)
	}
	if st.Mode == "append" {
		if err := validNotionID(st.PageID); err != nil {
			return nil, err
		}
		return a.appendView(r, pageState{Mode: "append", PageID: st.PageID, DraftID: st.DraftID}), nil
	}
	if st.Mode == "review-append" {
		if err := validNotionID(st.PageID); err != nil {
			return nil, err
		}
		if st.Kind != "paragraph" && st.Kind != "todo" {
			return nil, errors.New("choose paragraph or todo")
		}
		if err := validNote(st.Content, 2000); err != nil {
			return nil, err
		}
		clean := pageState{Mode: "review-append", PageID: st.PageID, DraftID: st.DraftID, Kind: st.Kind, Content: st.Content}
		if len(ext.EncodeState(clean)) > wire.StateMost {
			return nil, errors.New("note draft exceeds page state limit")
		}
		return a.reviewAppendView(r, clean), nil
	}
	if st.Mode == "review" {
		if err := validNotionID(st.ParentID); err != nil {
			return nil, err
		}
		if err := validTitle(st.Title, 500); err != nil {
			return nil, err
		}
		if st.Content != "" {
			if err := validNote(st.Content, 2000); err != nil {
				return nil, err
			}
		}
		clean := pageState{Mode: "review", DraftID: st.DraftID, ParentID: st.ParentID, Title: st.Title, Content: st.Content}
		if len(ext.EncodeState(clean)) > wire.StateMost {
			return nil, errors.New("page draft exceeds page state limit")
		}
		return a.reviewView(r, clean), nil
	}
	if st.Mode == "detail" {
		if err := validNotionID(st.PageID); err != nil {
			return nil, err
		}
		page, err := cl.page(ctx, st.PageID)
		if err != nil {
			a.recordFor(cl, err)
			return nil, err
		}
		lines, err := readBlocksWithClient(ctx, cl, st.PageID, 0)
		a.recordFor(cl, err)
		if err != nil {
			return nil, err
		}
		clean := pageState{Mode: "detail", Query: st.Query, Cursor: st.Cursor, PageID: st.PageID}
		return detailView(r, clean, page, lines), nil
	}
	page, err := cl.search(ctx, st.Query, st.Cursor)
	a.recordFor(cl, err)
	if err != nil {
		return nil, err
	}
	listState := pageState{Mode: "list", Query: st.Query, Cursor: st.Cursor}
	v := &wire.View{Title: t.pages, State: ext.EncodeState(listState), Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}}
	maxRows := maxViewItems - 1
	rows := make([]wire.Component, 0, min(len(page.Results), maxRows))
	seen := map[string]bool{}
	seenKeys := map[string]bool{}
	for _, item := range page.Results {
		if len(rows) >= maxRows {
			break
		}
		if validNotionID(item.ID) != nil || seen[item.ID] {
			continue
		}
		key := boundedKey("page-", item.ID)
		if seenKeys[key] {
			continue
		}
		seen[item.ID] = true
		seenKeys[key] = true
		rows = append(rows, wire.Component{
			Type:     wire.ComponentRow,
			Key:      key,
			Title:    clipText(pageTitle(item), 2000),
			Subtitle: clipText(item.LastEditedTime, 2000),
			Action:   &wire.Action{ID: "detail", Values: map[string]string{"id": item.ID}},
		})
	}
	section := wire.Section{Title: fmt.Sprintf(t.results, len(rows)), Items: []wire.Component{{
		Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "create", Push: &wire.Push{State: ext.EncodeState(pageState{Mode: "create", DraftID: randomID()}), Title: t.create}},
	}}}
	section.Items = append(section.Items, rows...)
	if len(rows) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noPages})
	}
	if page.HasMore && page.NextCursor != nil && *page.NextCursor != "" && *page.NextCursor != st.Cursor && validCursor(*page.NextCursor) == nil {
		nextState := pageState{Mode: "list", Query: st.Query, Cursor: *page.NextCursor}
		if encoded := ext.EncodeState(nextState); len(encoded) <= wire.StateMost {
			v.State = encoded
			section.More = &wire.More{Title: "Load more", Action: wire.Action{ID: "more"}}
		}
	}
	v.Sections = []wire.Section{section}
	return v, nil
}

func safeNotionLink(raw string) string {
	if raw == "" || !utf8.ValidString(raw) || utf8.RuneCountInString(raw) > wire.StringMost {
		return ""
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return ""
		}
	}
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" || u.User != nil || u.Port() != "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || strings.HasPrefix(host, ".") || strings.Contains(host, "..") {
		return ""
	}
	if host != "notion.so" && !strings.HasSuffix(host, ".notion.so") && !strings.HasSuffix(host, ".notion.site") {
		return ""
	}
	u.Scheme = "https"
	u.Host = host
	out := u.String()
	if !strings.HasPrefix(out, "https://") || utf8.RuneCountInString(out) > wire.StringMost || wire.CheckHTTPS(out, "link") != nil {
		return ""
	}
	return out
}

func detailView(r *ext.UIRequest, st pageState, page notionPage, lines []string) *wire.View {
	t := textsFor(r.Locale)
	items := []wire.Component{}
	if link := safeNotionLink(page.URL); link != "" {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
	}
	items = append(items,
		wire.Component{Type: wire.ComponentButton, Title: t.append, Action: &wire.Action{ID: "append", Push: &wire.Push{State: ext.EncodeState(pageState{Mode: "append", PageID: st.PageID, DraftID: randomID()}), Title: t.append}}},
		wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	)
	limit := maxViewItems - len(items)
	var body []wire.Component
	for _, line := range lines {
		if len(body) > limit {
			break
		}
		body = appendTextComponents(body, line, limit+1)
	}
	body = capComponents(body, limit)
	if len(body) == 0 {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: t.noContent, Style: wire.TextStyleSecondary})
	} else {
		items = append(items, body...)
	}
	return &wire.View{Title: clipText(pageTitle(page), 2000), State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.read, Items: items}}}
}

func (a *app) createView(ctx context.Context, r *ext.UIRequest, st pageState, cl *client) (*wire.View, error) {
	t := textsFor(r.Locale)
	pages, err := cl.search(ctx, "", "")
	a.recordFor(cl, err)
	if err != nil {
		return nil, err
	}
	choices := make([]wire.Choice, 0, min(len(pages.Results), maxViewItems))
	seen := map[string]bool{}
	for _, item := range pages.Results {
		if len(choices) >= maxViewItems {
			break
		}
		if validNotionID(item.ID) != nil || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		choices = append(choices, wire.Choice{Value: item.ID, Title: clipText(pageTitle(item), 2000)})
	}
	if len(choices) == 0 {
		return nil, errors.New("no shared Notion page can be a parent")
	}
	return &wire.View{Title: t.create, State: ext.EncodeState(st), Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "choice", Name: "parent_id", Label: t.parent, Value: choices[0].Value, Choices: choices},
		{Type: wire.ComponentField, Kind: "text", Name: "title", Label: t.title},
		{Type: wire.ComponentField, Kind: "text", Name: "content", Label: t.content},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}},
	}}}}, nil
}

func (a *app) appendView(r *ext.UIRequest, st pageState) *wire.View {
	t := textsFor(r.Locale)
	return &wire.View{Title: t.append, State: ext.EncodeState(st), Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "choice", Name: "kind", Label: t.content, Value: "paragraph", Choices: []wire.Choice{{Value: "paragraph", Title: t.paragraph}, {Value: "todo", Title: t.todo}}},
		{Type: wire.ComponentField, Kind: "text", Name: "text", Label: t.append},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-append", Submit: true}},
	}}}}
}

func (a *app) reviewAppendView(r *ext.UIRequest, st pageState) *wire.View {
	t := textsFor(r.Locale)
	limit := maxViewItems - 2
	items := capComponents(appendTextComponents(nil, st.Content, limit+1), limit)
	items = append(items,
		wire.Component{Type: wire.ComponentText, Text: clipText(t.parent+": "+st.PageID, 2000)},
		wire.Component{Type: wire.ComponentButton, Title: t.save, Action: &wire.Action{ID: "confirm-append", Confirm: clipText(t.append+"\n"+st.Content, 1800)}},
	)
	return &wire.View{Title: t.append, State: ext.EncodeState(st), Sections: []wire.Section{{Items: items}}}
}

func (a *app) reviewView(r *ext.UIRequest, st pageState) *wire.View {
	t := textsFor(r.Locale)
	title := clipText(strings.TrimSpace(st.Title), 2000)
	if title == "" {
		title = t.create
	}
	items := []wire.Component{
		{Type: wire.ComponentText, Text: title},
		{Type: wire.ComponentText, Text: clipText(t.parent+": "+st.ParentID, 2000)},
	}
	limit := maxViewItems - len(items) - 1
	items = append(items, capComponents(appendTextComponents(nil, st.Content, limit+1), limit)...)
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.confirm, Action: &wire.Action{ID: "confirm-create", Confirm: clipText(t.create+"\n"+title, 1800)}})
	return &wire.View{Title: t.review, State: ext.EncodeState(st), Sections: []wire.Section{{Items: items}}}
}

func capComponents(items []wire.Component, n int) []wire.Component {
	if n <= 0 {
		return nil
	}
	if len(items) <= n {
		return items
	}
	items = items[:n]
	items[n-1].Text = clipText(items[n-1].Text, 1700) + " […]"
	return items
}

func boundedKey(prefix, id string) string {
	key := prefix + id
	if len(key) <= 128 {
		return key
	}
	sum := sha256.Sum256([]byte(id))
	return prefix + hex.EncodeToString(sum[:16])
}

func appendTextComponents(out []wire.Component, text string, maxItems int) []wire.Component {
	for _, line := range strings.Split(text, "\n") {
		if len(out) >= maxItems {
			break
		}
		r := []rune(line)
		for len(r) > 0 {
			if len(out) >= maxItems {
				break
			}
			n := min(len(r), 2000)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
		}
	}
	return out
}

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
