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
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pageState struct {
	Query    string     `json:"q,omitempty"`
	Token    string     `json:"t,omitempty"`
	History  []string   `json:"h,omitempty"`
	IssueKey string     `json:"k,omitempty"`
	Mode     string     `json:"m,omitempty"`
	DraftID  string     `json:"d,omitempty"`
	Create   createArgs `json:"c,omitempty"`
}

const (
	maxQueryChars   = 200
	uiCreatePrefix  = "ui-create:"
	maxDraftIDBytes = maxRequestIDBytes - len(uiCreatePrefix)
)

func validMode(mode string) bool {
	switch mode {
	case "", "list", "detail", "create", "review":
		return true
	default:
		return false
	}
}

func validDraftID(id string) bool {
	return id != "" && len(id) <= maxDraftIDBytes && validRequestID(uiCreatePrefix+id) == nil
}

func boundedKey(prefix, id string) string {
	key := prefix + id
	if len(key) <= 128 && utf8.RuneCountInString(key) <= 128 {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return "k-" + hex.EncodeToString(sum[:16])
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil || len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if r.State != "" {
		if err := decodeStrictStruct([]byte(r.State), &st, "invalid page state"); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if !validMode(st.Mode) ||
		utf8.RuneCountInString(st.Query) > maxQueryChars ||
		hasControlOrBiDi(st.Query) ||
		validPageToken(st.Token) != nil ||
		utf8.RuneCountInString(st.Token) > wire.StringMost ||
		len(st.History) >= maxViewPages {
		return pageState{}, errors.New("invalid page state")
	}
	if st.IssueKey != "" && validKey(st.IssueKey) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Mode == "detail" && validKey(st.IssueKey) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.DraftID != "" && !validDraftID(st.DraftID) {
		return pageState{}, errors.New("invalid page state")
	}
	if len(st.History) > 0 && st.Token == "" {
		return pageState{}, errors.New("invalid page state")
	}
	seenTokens := make(map[string]struct{}, len(st.History)+1)
	for _, h := range st.History {
		if validPageToken(h) != nil || utf8.RuneCountInString(h) > wire.StringMost {
			return pageState{}, errors.New("invalid page state")
		}
		if _, dup := seenTokens[h]; dup {
			return pageState{}, errors.New("invalid page state")
		}
		seenTokens[h] = struct{}{}
	}
	if st.Token != "" {
		if _, dup := seenTokens[st.Token]; dup {
			return pageState{}, errors.New("invalid page state")
		}
	}
	return st, nil
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	return a.page(ctx, r, st)
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	switch r.Action {
	case "search":
		q := clipText(r.Values["q"], maxQueryChars)
		if hasControlOrBiDi(q) {
			return nil, errors.New("invalid search query")
		}
		st = pageState{Query: q, Mode: "list"}
	case "more":
		token := r.Values["token"]
		if token == "" || validPageToken(token) != nil || token == st.Token || slices.Contains(st.History, token) || utf8.RuneCountInString(token) > wire.StringMost {
			return nil, errors.New("invalid page token")
		}
		st = pageState{
			Query:   st.Query,
			History: append(slices.Clone(st.History), st.Token),
			Token:   token,
			Mode:    "list",
		}
		if len(st.History) >= maxViewPages || len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("pagination state exceeds page limit")
		}
	case "detail":
		if err := validKey(r.Values["id"]); err != nil {
			return nil, err
		}
		st = pageState{
			Query:    st.Query,
			Token:    st.Token,
			History:  st.History,
			IssueKey: r.Values["id"],
			Mode:     "detail",
		}
		if len(ext.EncodeState(st)) > wire.StateMost {
			st.Token, st.History = "", nil
		}
	case "back":
		st = pageState{
			Query:   st.Query,
			Token:   st.Token,
			History: st.History,
			Mode:    "list",
		}
	case "create":
		st = pageState{Mode: "create", DraftID: randomID()}
	case "review-create":
		draftID := st.DraftID
		if !validDraftID(draftID) {
			draftID = randomID()
		}
		in := createArgs{ProjectID: r.Values["project_id"], IssueTypeID: r.Values["issuetype_id"], Summary: r.Values["summary"], Description: r.Values["description"]}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st = pageState{Mode: "review", DraftID: draftID, Create: in}
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("issue draft exceeds page state limit")
		}
	case "confirm-create":
		if !validDraftID(st.DraftID) {
			return nil, errors.New("the create form expired")
		}
		raw, err := json.Marshal(st.Create)
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, uiCreatePrefix+st.DraftID, "jira_create", raw)
		if err != nil {
			return nil, err
		}
		toast, _ := out["text"].(string)
		return &wire.ActionResult{Toast: clipText(toast, wire.StringMost), Pop: true}, nil
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, err
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	cli, _, _ := a.snapshot()
	if cli.base == "" || cli.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	if st.Mode == "create" {
		return a.createView(ctx, cli, r, st)
	}
	if st.Mode == "review" {
		return a.reviewCreateView(ctx, r, st)
	}
	if st.Mode == "detail" {
		if err := validKey(st.IssueKey); err != nil {
			return nil, err
		}
		item, err := cli.issue(ctx, st.IssueKey)
		a.recordFor(cli, err)
		if err != nil {
			return nil, err
		}
		return detailView(r, st, item), nil
	}
	issues, next, err := a.collectIssues(ctx, cli, st)
	a.recordFor(cli, err)
	if err != nil {
		return nil, err
	}
	v := &wire.View{Title: t.issues, State: ext.EncodeState(st), Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}}
	section := wire.Section{Title: t.recent, Items: []wire.Component{{
		Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "create", Push: &wire.Push{State: ext.EncodeState(pageState{Mode: "create", DraftID: randomID()}), Title: t.create}},
	}}}
	for _, item := range issues {
		if strings.TrimSpace(item.Key) == "" {
			continue
		}
		if st.Query != "" && !strings.Contains(strings.ToLower(item.Fields.Summary+" "+item.Key), strings.ToLower(st.Query)) {
			continue
		}
		title := clipText(strings.TrimSpace(item.Key+" "+item.Fields.Summary), 1800)
		if title == "" {
			title = clipText(strings.TrimSpace(item.Key), 1800)
		}
		row := wire.Component{Type: wire.ComponentRow, Key: boundedKey("issue-", item.Key), Title: title, Subtitle: clipText(item.Fields.Project.Key+" · "+item.Fields.Status.Name, 1800)}
		if validKey(item.Key) == nil {
			row.Action = &wire.Action{ID: "detail", Values: map[string]string{"id": item.Key}}
		}
		section.Items = append(section.Items, row)
	}
	if len(section.Items) == 1 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noIssues})
	}
	if next != "" && validPageToken(next) == nil && next != st.Token && !slices.Contains(st.History, next) && utf8.RuneCountInString(next) <= wire.StringMost {
		nextState := pageState{
			Query:   st.Query,
			History: append(slices.Clone(st.History), st.Token),
			Token:   next,
			Mode:    "list",
		}
		if len(nextState.History) < maxViewPages && len(ext.EncodeState(nextState)) <= wire.StateMost {
			section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more", Values: map[string]string{"token": next}}}
		}
	}
	v.Sections = []wire.Section{section}
	return v, nil
}

const (
	maxViewIssues = 250
	maxViewPages  = 10
)

// collectIssues reads the pages the view has gone through, the tokens in History and then Token, so that Load more
// answers the whole list, longer. It stops at maxViewIssues to keep the view within the SDK's component limit, and
// returns a next token only while another page can be loaded. An issue that moved between two reads (the query orders
// by update time) is listed once.
func (a *app) collectIssues(ctx context.Context, cli *client, st pageState) ([]issue, string, error) {
	var out []issue
	seen := map[string]bool{}
	next := ""
	for _, token := range append(slices.Clone(st.History), st.Token) {
		if len(out) >= maxViewIssues {
			break
		}
		batch, err := cli.search(ctx, token)
		if err != nil {
			return nil, "", err
		}
		for _, item := range batch.Issues {
			if !seen[item.Key] {
				seen[item.Key] = true
				out = append(out, item)
			}
		}
		next = batch.next()
	}
	if len(out) > maxViewIssues {
		out = out[:maxViewIssues]
	}
	if len(out) >= maxViewIssues || len(st.History)+1 >= maxViewPages {
		next = ""
	}
	return out, next, nil
}

// httpsLink reports whether a link component can carry raw: the view check refuses the whole view for any other.
func httpsLink(raw string) bool {
	if raw == "" || !strings.HasPrefix(raw, "https://") || utf8.RuneCountInString(raw) > wire.StringMost {
		return false
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return false
		}
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Opaque == "" && u.Hostname() != "" && u.User == nil && wire.CheckHTTPS(raw, "link") == nil
}

func detailView(r *ext.UIRequest, st pageState, item issue) *wire.View {
	t := textsFor(r.Locale)
	var items []wire.Component
	if summary := clipText(strings.TrimSpace(item.Fields.Summary), 1800); summary != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: summary})
	}
	items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.project+": "+item.Fields.Project.Name+" · "+t.status+": "+item.Fields.Status.Name, 1800)})
	if item.Fields.Assignee != nil {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.assignee+": "+item.Fields.Assignee.DisplayName, 1800)})
	}
	if httpsLink(item.URL) {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: item.URL})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	title := clipText(strings.TrimSpace(item.Key), 1800)
	if title == "" {
		title = t.issues
	}
	v := &wire.View{Title: title, State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.issues, Items: items}}}
	used := len(items)
	if text := richText(item.Fields.Description); text != "" {
		description := capComponents(textComponentsCapped(text, maxDescriptionItems), maxDescriptionItems)
		if len(description) > 0 {
			used += len(description)
			v.Sections = append(v.Sections, wire.Section{Title: t.description, Items: description})
		}
	}
	if len(item.Fields.Comment.Comments) > 0 && maxViewItems > used {
		limit := maxViewItems - used
		section := wire.Section{Title: t.comments}
		for _, c := range item.Fields.Comment.Comments {
			if len(section.Items) > limit {
				break
			}
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(c.Author.DisplayName+" · "+c.Created, 1800), Style: wire.TextStyleSecondary})
			if len(section.Items) > limit {
				break
			}
			remaining := limit - len(section.Items) + 1
			section.Items = append(section.Items, textComponentsCapped(richText(c.Body), remaining)...)
		}
		section.Items = capComponents(section.Items, limit)
		if len(section.Items) > 0 {
			v.Sections = append(v.Sections, section)
		}
	}
	return v
}

const (
	// maxViewItems keeps the issue view within the SDK's 300 component limit, whatever the issue holds.
	maxViewItems = 250
	// maxDescriptionItems leaves the comments room when the description is long.
	maxDescriptionItems = 100
)

// capComponents keeps the first n components and shows the cut on the last one.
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

func (a *app) createView(ctx context.Context, cli *client, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	projects, err := cli.projects(ctx)
	a.recordFor(cli, err)
	if err != nil {
		return nil, err
	}
	choices := []wire.Choice{}
	seen := map[string]bool{}
	for _, project := range projects {
		id := strings.TrimSpace(project.ID)
		if id == "" || validID(id, 64) != nil || seen[id] {
			continue
		}
		seen[id] = true
		name := strings.TrimSpace(project.Name)
		if name == "" {
			name = id
		}
		choices = append(choices, wire.Choice{Value: id, Title: clipText(name, 200)})
		if len(choices) >= 50 {
			break
		}
	}
	if len(choices) == 0 {
		return nil, errors.New("no accessible Jira project")
	}
	items := []wire.Component{
		{Type: wire.ComponentField, Kind: "choice", Name: "project_id", Label: t.project, Value: choices[0].Value, Choices: choices},
		{Type: wire.ComponentField, Kind: "text", Name: "issuetype_id", Label: "Issue type ID"},
		{Type: wire.ComponentField, Kind: "text", Name: "summary", Label: t.issues},
		{Type: wire.ComponentField, Kind: "text", Name: "description", Label: t.description},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}},
	}
	return &wire.View{Title: t.create, State: ext.EncodeState(st), Sections: []wire.Section{{Items: items}}}, nil
}

func (a *app) reviewCreateView(_ context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if err := st.Create.validate(); err != nil {
		return nil, err
	}
	t := textsFor(r.Locale)
	items := []wire.Component{
		{Type: wire.ComponentText, Text: clipText(st.Create.Summary, 1800)},
		{Type: wire.ComponentText, Text: clipText(t.project+": "+st.Create.ProjectID+" · "+st.Create.IssueTypeID, 1800)},
	}
	if st.Create.AssigneeID != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.assignee+": "+st.Create.AssigneeID, 1800)})
	}
	if st.Create.Description != "" {
		descLimit := maxViewItems - len(items) - 1
		items = append(items, capComponents(textComponentsCapped(st.Create.Description, descLimit), descLimit)...)
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.confirm, Action: &wire.Action{ID: "confirm-create", Confirm: clipText(t.create+"\n"+st.Create.Summary, wire.StringMost)}})
	return &wire.View{Title: t.review, State: ext.EncodeState(st), Sections: []wire.Section{{Items: items}}}, nil
}

func textComponentsCapped(text string, limit int) []wire.Component {
	if limit <= 0 {
		return nil
	}
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 2000)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			if len(out) > limit {
				return out
			}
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
