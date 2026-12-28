package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// pageLimit is how many bookmarks one page of the bookmarks view requests.
	pageLimit         = 50
	maxQueryChars     = 200
	maxViewItems      = 250
	maxNoteItems      = 40
	maxTextItems      = 120
	uiSavePrefix      = "ui-save:"
	uiFavouritePrefix = "ui-favourite:"
	uiArchivePrefix   = "ui-archive:"
	maxDraftIDBytes   = maxRequestIDBytes - len(uiFavouritePrefix)
)

type pageState struct {
	Query      string `json:"q,omitempty"`
	Cursor     string `json:"c,omitempty"`
	BookmarkID string `json:"b,omitempty"`
	Mode       string `json:"m,omitempty"`
	DraftID    string `json:"d,omitempty"`
	SaveURL    string `json:"u,omitempty"`
}

func validDraftID(id string) error {
	if len(id) == 0 || len(id) > maxDraftIDBytes || strings.TrimSpace(id) != id || !utf8.ValidString(id) {
		return errors.New("invalid draft ID")
	}
	for _, r := range id {
		if hasUnsafeInlineChar(r) || unicode.IsSpace(r) {
			return errors.New("invalid draft ID")
		}
	}
	return nil
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil || len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if r.State != "" {
		if err := decodeStrictNonNullObject([]byte(r.State), wire.StateMost, &st, "q", "c", "b", "m", "d", "u"); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	switch st.Mode {
	case "", "list", "detail", "save", "review-save":
	default:
		return pageState{}, errors.New("invalid page state")
	}
	if validQuery(st.Query) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Cursor != "" && validCursor(st.Cursor) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.BookmarkID != "" && validID(st.BookmarkID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.DraftID != "" && validDraftID(st.DraftID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.SaveURL != "" {
		if _, err := validHTTPURL(st.SaveURL); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	return st, nil
}

func encodeBoundedState(st pageState) (string, error) {
	encoded := ext.EncodeState(st)
	if len(encoded) > wire.StateMost {
		return "", errors.New("page state exceeds wire limit")
	}
	return encoded, nil
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	if a == nil {
		return nil, errors.New("Karakeep extension is not initialized")
	}
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return a.page(ctx, r, st)
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	if a == nil {
		return nil, errors.New("Karakeep extension is not initialized")
	}
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	switch r.Action {
	case "search":
		q := sanitizeSingleLine(r.Values["q"])
		st = pageState{Mode: "list", Query: clipText(q, maxQueryChars)}
	case "more":
		if (st.Mode != "" && st.Mode != "list") || st.Cursor == "" {
			return nil, errors.New("no further bookmarks")
		}
		st = pageState{Mode: "list", Query: st.Query, Cursor: st.Cursor}
	case "detail":
		if err := validID(r.Values["id"]); err != nil {
			return nil, err
		}
		st = pageState{Mode: "detail", Query: st.Query, BookmarkID: r.Values["id"], DraftID: randomID()}
	case "back":
		st = pageState{Mode: "list", Query: st.Query}
	case "save-form":
		st = pageState{Mode: "save", DraftID: randomID()}
	case "review-save":
		if st.Mode != "save" && st.Mode != "review-save" {
			return nil, errors.New("the save form expired")
		}
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("the save form expired")
		}
		u, err := validHTTPURL(r.Values["url"])
		if err != nil {
			return nil, err
		}
		st = pageState{Mode: "review-save", DraftID: st.DraftID, SaveURL: u}
		if _, err := encodeBoundedState(st); err != nil {
			return nil, errors.New("url exceeds page state limit")
		}
	case "save":
		if st.Mode != "review-save" {
			return nil, errors.New("the save form expired")
		}
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("the save form expired")
		}
		u, err := validHTTPURL(st.SaveURL)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(saveArgs{URL: u})
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, uiSavePrefix+st.DraftID, "karakeep_save", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: clipText(sanitizeSingleLine(out.Text), 500), Pop: true}, nil
	case "favourite", "archive":
		if st.Mode != "detail" {
			return nil, errors.New("the bookmark action form expired")
		}
		if err := validID(st.BookmarkID); err != nil {
			return nil, err
		}
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("the bookmark action form expired")
		}
		tVal := true
		args := updateArgs{ID: st.BookmarkID}
		prefix := uiFavouritePrefix
		if r.Action == "archive" {
			args.Archived = &tVal
			prefix = uiArchivePrefix
		} else {
			args.Favourited = &tVal
		}
		raw, err := json.Marshal(args)
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, prefix+st.DraftID, "karakeep_update", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: clipText(sanitizeSingleLine(out.Text), 500), Pop: true}, nil
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, err
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if a == nil || r == nil {
		return nil, errors.New("invalid page request")
	}
	t := textsFor(r.Locale)
	c, _, _ := a.deps()
	if c.base == "" || c.token == "" || !validAPIKey(c.token) {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	if st.Mode == "save" {
		if st.DraftID == "" {
			st.DraftID = randomID()
		}
		return saveView(r, pageState{Mode: "save", DraftID: st.DraftID}), nil
	}
	if st.Mode == "review-save" {
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("the save form expired")
		}
		u, err := validHTTPURL(st.SaveURL)
		if err != nil {
			return nil, err
		}
		clean := pageState{Mode: "review-save", DraftID: st.DraftID, SaveURL: u}
		if _, err := encodeBoundedState(clean); err != nil {
			return nil, errors.New("url exceeds page state limit")
		}
		return reviewSaveView(r, clean), nil
	}
	if st.Mode == "detail" {
		if err := validID(st.BookmarkID); err != nil {
			return nil, err
		}
		item, err := c.bookmark(ctx, st.BookmarkID)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		highlights, err := c.bookmarkHighlights(ctx, st.BookmarkID)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		if st.DraftID == "" {
			st.DraftID = randomID()
		}
		clean := pageState{Mode: "detail", Query: st.Query, BookmarkID: st.BookmarkID, DraftID: st.DraftID}
		if _, err := encodeBoundedState(clean); err != nil {
			return nil, err
		}
		return detailView(r, clean, item, highlights), nil
	}
	page, err := c.bookmarks(ctx, st.Query, st.Cursor, pageLimit)
	a.recordFor(c, err)
	if err != nil {
		return nil, err
	}
	listState := pageState{Mode: st.Mode, Query: st.Query, Cursor: st.Cursor}
	stateStr, err := encodeBoundedState(listState)
	if err != nil {
		return nil, err
	}
	v := &wire.View{Title: t.bookmarks, State: stateStr, Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}}
	section := wire.Section{Items: []wire.Component{{
		Type: wire.ComponentButton, Title: t.save, Action: &wire.Action{ID: "save-form", Push: &wire.Push{State: ext.EncodeState(pageState{Mode: "save", DraftID: randomID()}), Title: t.save}},
	}}}
	seenIDs := make(map[string]bool, len(page.Bookmarks))
	seenKeys := make(map[string]bool, len(page.Bookmarks))
	for _, item := range page.Bookmarks {
		if len(section.Items) >= maxViewItems {
			break
		}
		if validID(item.ID) != nil || seenIDs[item.ID] {
			continue
		}
		key := boundedKey("bookmark-", item.ID)
		if seenKeys[key] {
			continue
		}
		seenIDs[item.ID] = true
		seenKeys[key] = true
		section.Items = append(section.Items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      key,
			Title:    clipText(item.displayTitle(), 2000),
			Subtitle: clipText(sanitizeSingleLine(item.kind()), 2000),
			Action:   &wire.Action{ID: "detail", Values: map[string]string{"id": item.ID}},
		})
	}
	displayed := len(section.Items) - 1
	section.Title = fmt.Sprintf(t.results, displayed)
	if displayed == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noBookmarks})
	}
	if page.NextCursor != nil && *page.NextCursor != "" && validCursor(*page.NextCursor) == nil {
		nextState := pageState{Mode: listState.Mode, Query: listState.Query, Cursor: *page.NextCursor}
		if nextStateStr, err := encodeBoundedState(nextState); err == nil {
			v.State = nextStateStr
			section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
		}
	}
	v.Sections = []wire.Section{section}
	return v, nil
}

// boundedKey returns prefix+id when it fits the 128-character key limit, and a
// stable UTF-8-safe hashed key otherwise.
func boundedKey(prefix, id string) string {
	full := prefix + id
	if len(full) <= 128 && utf8.RuneCountInString(full) <= 128 {
		return full
	}
	sum := sha256.Sum256([]byte(id))
	suffix := "-" + hex.EncodeToString(sum[:8])
	keep := max(0, 128-len(prefix)-len(suffix))
	if keep > len(id) {
		keep = len(id)
	}
	for keep > 0 && !utf8.RuneStart(id[keep]) {
		keep--
	}
	return prefix + id[:keep] + suffix
}

// normalizedHTTPSLink validates raw as an https URL safe for wire.ComponentLink
// and normalizes an uppercase scheme to lowercase "https://".
func normalizedHTTPSLink(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 8192 || !utf8.ValidString(trimmed) || strings.Contains(trimmed, `\`) {
		return "", false
	}
	for _, r := range trimmed {
		if hasUnsafeInlineChar(r) || unicode.IsSpace(r) {
			return "", false
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" || u.User != nil || strings.HasSuffix(u.Host, ":") {
		return "", false
	}
	if port := u.Port(); port != "" && !validPortString(port) {
		return "", false
	}
	if strings.ToLower(u.Scheme) != "https" {
		return "", false
	}
	u.Scheme = "https"
	out := u.String()
	if !strings.HasPrefix(out, "https://") || wire.CheckHTTPS(out, "link") != nil {
		return "", false
	}
	return out, true
}

// httpsLink reports whether a link component can carry raw: the view check refuses the whole view for any other.
func httpsLink(raw string) bool {
	_, ok := normalizedHTTPSLink(raw)
	return ok
}

func detailView(r *ext.UIRequest, st pageState, item bookmark, highlights []highlight) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	items := []wire.Component{}
	title := clipText(item.displayTitle(), 2000)
	confirmTitle := clipText(sanitizeSingleLine(title), 1800)
	if kind := clipText(sanitizeSingleLine(item.kind()), 2000); kind != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: kind, Style: wire.TextStyleSecondary})
	}
	if link, ok := normalizedHTTPSLink(item.link()); ok {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.favourite, Action: &wire.Action{ID: "favourite", Confirm: t.favourite + "\n" + confirmTitle}})
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.archive, Action: &wire.Action{ID: "archive", Confirm: t.archive + "\n" + confirmTitle}})
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	v := &wire.View{Title: title, State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.read, Items: items}}}
	used := len(items)
	if note := capComponents(textComponents(sanitizeMultilineText(item.Note)), maxNoteItems); len(note) > 0 {
		used += len(note)
		v.Sections = append(v.Sections, wire.Section{Title: t.note, Items: note})
	}
	if body := capComponents(textComponents(sanitizeMultilineText(item.Content.Text)), maxTextItems); len(body) > 0 {
		used += len(body)
		v.Sections = append(v.Sections, wire.Section{Title: t.text, Items: body})
	}
	section := wire.Section{Title: t.highlights}
	highlightBudget := maxViewItems - used
	for _, h := range highlights {
		if h.BookmarkID != "" && h.BookmarkID != item.ID && h.BookmarkID != st.BookmarkID {
			continue
		}
		section.Items = append(section.Items, textComponents(sanitizeMultilineText(h.Text))...)
		section.Items = append(section.Items, textComponents(sanitizeMultilineText(h.Note))...)
		if len(section.Items) > highlightBudget {
			break
		}
	}
	section.Items = capComponents(section.Items, highlightBudget)
	if len(section.Items) > 0 {
		v.Sections = append(v.Sections, section)
	}
	return v
}

// capComponents keeps the first n components and shows the cut on the last one.
func capComponents(items []wire.Component, n int) []wire.Component {
	if n <= 0 || len(items) == 0 {
		return nil
	}
	if len(items) <= n {
		return items
	}
	items = items[:n]
	items[n-1].Text = clipText(items[n-1].Text, 1700) + " […]"
	return items
}

func saveView(r *ext.UIRequest, st pageState) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	return &wire.View{Title: t.save, State: ext.EncodeState(st), Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "url", Label: "URL", Placeholder: "https://example.com/article"},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-save", Submit: true}},
	}}}}
}

func reviewSaveView(r *ext.UIRequest, st pageState) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	displayURL := clipText(sanitizeSingleLine(st.SaveURL), 1800)
	if displayURL == "" {
		return saveView(r, pageState{Mode: "save", DraftID: st.DraftID})
	}
	return &wire.View{Title: t.review, State: ext.EncodeState(st), Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentText, Text: displayURL},
		{Type: wire.ComponentButton, Title: t.confirm, Action: &wire.Action{ID: "save", Confirm: t.save + "\n" + displayURL}},
	}}}}
}

func textComponents(text string) []wire.Component {
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
		for len(r) > 0 {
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
