package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// maxDraftIDBytes reserves room for the "ui-approve:" / "ui-comment:" (11-byte)
	// request_id prefix so persisted UI write receipts never exceed maxRequestIDBytes.
	maxDraftIDBytes = maxRequestIDBytes - len("ui-approve:")
	maxListPages    = 5
)

type pageState struct {
	Owner   string `json:"o,omitempty"`
	Repo    string `json:"r,omitempty"`
	Page    int    `json:"p,omitempty"`
	PRID    int64  `json:"i,omitempty"`
	Mode    string `json:"m,omitempty"`
	DraftID string `json:"d,omitempty"`
	Body    string `json:"b,omitempty"`
}

func validMode(mode string) bool {
	switch mode {
	case "", "list", "detail", "comment", "review-comment":
		return true
	default:
		return false
	}
}

func validDraftID(id string) error {
	if len(id) == 0 || len(id) > maxDraftIDBytes || strings.TrimSpace(id) == "" || !utf8.ValidString(id) {
		return errors.New("invalid draft ID")
	}
	for _, r := range id {
		if unicode.IsControl(r) || isBiDiControl(r) || isLineBreakControl(r) {
			return errors.New("invalid draft ID")
		}
	}
	return nil
}

func cleanStateForMode(st pageState) pageState {
	switch st.Mode {
	case "", "list":
		st.PRID = 0
		st.DraftID = ""
		st.Body = ""
	case "detail":
		st.Body = ""
	}
	return st
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if r.State == "" {
		return st, nil
	}
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	if err := decodeStrictObject([]byte(r.State), wire.StateMost, &st); err != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if !validMode(st.Mode) || st.Page < 0 || st.Page > maxListPages || st.PRID < 0 || len([]rune(st.Body)) > maxCommentChars {
		return pageState{}, errors.New("invalid page state")
	}
	if (st.Owner != "" || st.Repo != "") && validRepo(st.Owner, st.Repo) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.DraftID != "" && validDraftID(st.DraftID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Body != "" && !utf8.ValidString(st.Body) {
		return pageState{}, errors.New("invalid page state")
	}
	if len(ext.EncodeState(st)) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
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
	case "scope":
		owner, repo := r.Values["owner"], r.Values["repo"]
		if q := strings.TrimSpace(r.Values["q"]); q != "" || (owner == "" && repo == "") {
			parts := strings.Split(q, "/")
			if len(parts) != 2 {
				return nil, errors.New("owner and repository must be single path segments")
			}
			owner, repo = strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		}
		if err := validRepo(owner, repo); err != nil {
			return nil, err
		}
		st = pageState{Owner: owner, Repo: repo, Page: 1, Mode: "list"}
	case "more":
		if (st.Mode != "" && st.Mode != "list") || validRepo(st.Owner, st.Repo) != nil {
			return nil, errors.New("load more requires an open pull request list")
		}
		if st.Page < 1 {
			st.Page = 1
		}
		if st.Page >= maxListPages {
			return nil, errors.New("pull request list reached the page limit")
		}
		st.Page++
		st.Mode = "list"
		st = cleanStateForMode(st)
	case "detail":
		if validRepo(st.Owner, st.Repo) != nil {
			return nil, errors.New("repository is required")
		}
		id, err := strconv.ParseInt(r.Values["id"], 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid PR number")
		}
		st.PRID, st.Mode, st.DraftID, st.Body = id, "detail", "", ""
	case "back":
		st = pageState{Owner: st.Owner, Repo: st.Repo, Page: st.Page, Mode: "list"}
	case "approve":
		if st.Mode != "detail" || st.PRID <= 0 || validRepo(st.Owner, st.Repo) != nil || validDraftID(st.DraftID) != nil {
			return nil, errors.New("PR and draft are required")
		}
		raw, err := json.Marshal(approveArgs{Owner: st.Owner, Repo: st.Repo, Number: st.PRID})
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, "ui-approve:"+st.DraftID, "gitea_approve", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out.Text, Pop: true}, nil
	case "comment":
		if st.PRID <= 0 || validRepo(st.Owner, st.Repo) != nil {
			return nil, errors.New("repository and PR number are required")
		}
		if st.Mode == "review-comment" {
			st.Mode = "comment"
			if validDraftID(st.DraftID) != nil {
				st.DraftID = randomID()
			}
		} else {
			st.Mode, st.DraftID, st.Body = "comment", randomID(), ""
		}
	case "review-comment":
		if st.PRID <= 0 || validRepo(st.Owner, st.Repo) != nil {
			return nil, errors.New("repository and PR number are required")
		}
		if err := validComment(r.Values["body"]); err != nil {
			return nil, err
		}
		if st.DraftID == "" {
			st.DraftID = randomID()
		} else if err := validDraftID(st.DraftID); err != nil {
			return nil, err
		}
		st.Body, st.Mode = r.Values["body"], "review-comment"
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("comment draft exceeds page state limit")
		}
	case "confirm-comment":
		if st.Mode != "review-comment" || st.PRID <= 0 || validRepo(st.Owner, st.Repo) != nil {
			return nil, errors.New("repository and PR number are required")
		}
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("missing draft ID")
		}
		if err := validComment(st.Body); err != nil {
			return nil, err
		}
		raw, err := json.Marshal(commentArgs{Owner: st.Owner, Repo: st.Repo, Number: st.PRID, Body: st.Body})
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, "ui-comment:"+st.DraftID, "gitea_comment", raw)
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
	if r == nil {
		r = &ext.UIRequest{}
	}
	t := textsFor(r.Locale)
	cli, _, _ := a.snapshot()
	if cli == nil || cli.base == "" || cli.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	switch st.Mode {
	case "detail", "comment", "review-comment":
		if st.PRID <= 0 || validRepo(st.Owner, st.Repo) != nil {
			return nil, errors.New("repository and PR number are required")
		}
		if st.Mode == "comment" {
			return commentView(r, st)
		}
		if st.Mode == "review-comment" {
			return reviewCommentView(r, st)
		}
		item, err := cli.pullRequest(ctx, st.Owner, st.Repo, st.PRID)
		a.recordFor(cli, err)
		if err != nil {
			return nil, err
		}
		comments, err := cli.comments(ctx, st.Owner, st.Repo, st.PRID)
		a.recordFor(cli, err)
		if err != nil {
			return nil, err
		}
		st = cleanStateForMode(st)
		st.DraftID = randomID()
		return detailView(r, st, item, comments), nil
	}
	if st.Mode != "" && st.Mode != "list" {
		return nil, errors.New("invalid review view")
	}
	st = cleanStateForMode(st)
	if st.Owner == "" && st.Repo == "" {
		return &wire.View{
			Title:    t.reviews,
			State:    ext.EncodeState(st),
			Search:   &wire.Search{Placeholder: "owner/repo", Value: "", Action: wire.Action{ID: "scope"}},
			Sections: []wire.Section{{Title: t.open, Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.chooseRepo}}}},
		}, nil
	}
	if err := validRepo(st.Owner, st.Repo); err != nil {
		return nil, err
	}
	if st.Page < 1 {
		st.Page = 1
	}
	if st.Page > maxListPages {
		st.Page = maxListPages
	}
	items, more, err := a.collectPullRequests(ctx, cli, st.Owner, st.Repo, st.Page)
	a.recordFor(cli, err)
	if err != nil {
		return nil, err
	}
	v := &wire.View{Title: t.reviews, State: ext.EncodeState(st), Search: &wire.Search{Placeholder: "owner/repo", Value: st.Owner + "/" + st.Repo, Action: wire.Action{ID: "scope"}}}
	section := wire.Section{Title: t.open}
	seen := map[int64]bool{}
	for _, item := range items {
		title := sanitizeSingleLine(item.Title)
		if item.Number <= 0 || title == "" || seen[item.Number] {
			continue
		}
		seen[item.Number] = true
		if len(section.Items) >= maxViewRecords {
			break
		}
		subtitle := sanitizeSingleLine(item.User.FullName) + " · " + sanitizeSingleLine(item.Head.Ref)
		section.Items = append(section.Items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "pr-" + strconv.FormatInt(item.Number, 10),
			Title:    fmt.Sprintf("#%d %s", item.Number, clipText(title, 1800)),
			Subtitle: clipText(subtitle, 1800),
			Action:   &wire.Action{ID: "detail", Values: map[string]string{"id": strconv.FormatInt(item.Number, 10)}},
		})
	}
	if len(section.Items) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noPRs})
	}
	if more && st.Page < maxListPages && len(section.Items) < maxViewRecords {
		section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
	}
	v.Sections = []wire.Section{section}
	return v, nil
}

const maxViewRecords = 250

// collectPullRequests reads page 1 through current so that Load more answers the whole list, longer. It stops at
// maxViewRecords to keep the view within the SDK's component limit, and reports whether another page can be loaded.
func (a *app) collectPullRequests(ctx context.Context, cli *client, owner, repo string, current int) ([]pullRequest, bool, error) {
	if current > maxListPages {
		current = maxListPages
	}
	var out []pullRequest
	last := 0
	for page := 1; page <= current && len(out) < maxViewRecords; page++ {
		batch, err := cli.pullRequests(ctx, owner, repo, page)
		if err != nil {
			return nil, false, err
		}
		last = len(batch)
		out = append(out, batch...)
		if last < 50 {
			break
		}
	}
	if len(out) > maxViewRecords {
		out = out[:maxViewRecords]
	}
	return out, last == 50 && len(out) < maxViewRecords, nil
}

func detailView(r *ext.UIRequest, st pageState, item pullRequest, comments []comment) *wire.View {
	t := textsFor(r.Locale)
	st = cleanStateForMode(st)
	number := item.Number
	if number <= 0 {
		number = st.PRID
	}
	cleanTitle := sanitizeSingleLine(item.Title)
	var items []wire.Component
	if title := clipText(cleanTitle, 1800); title != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: title})
	}
	authorLine := t.author + ": " + sanitizeSingleLine(item.User.FullName) + " · " + sanitizeSingleLine(item.Head.Ref) + " → " + sanitizeSingleLine(item.Base.Ref)
	items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(authorLine, 1800)})
	if link := safePRLink(item.HTMLURL); link != "" {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.openPR, URL: link})
	}
	confirmText := t.approve
	if cleanTitle != "" {
		confirmText = t.approve + "\n" + cleanTitle
	}
	items = append(items,
		wire.Component{Type: wire.ComponentButton, Title: t.approve, Action: &wire.Action{ID: "approve", Confirm: clipText(confirmText, wire.StringMost)}},
		wire.Component{Type: wire.ComponentButton, Title: t.comment, Action: &wire.Action{ID: "comment", Push: &wire.Push{Title: t.comment, State: ext.EncodeState(pageState{Owner: st.Owner, Repo: st.Repo, Page: st.Page, PRID: st.PRID, Mode: "comment", DraftID: randomID()})}}},
		wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	)
	v := &wire.View{Title: fmt.Sprintf("PR #%d", number), State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.reviews, Items: items}}}
	if body := sanitizeMultiline(item.Body); body != "" {
		v.Sections = append(v.Sections, wire.Section{Title: t.description, Items: capComponents(textComponents(clipText(body, 60000)), maxDescriptionItems)})
	}
	budget := maxViewItems - viewItemCount(v)
	section := wire.Section{Title: t.comments}
	if budget > 0 {
		for _, c := range comments {
			body := sanitizeMultiline(c.Body)
			if body == "" {
				continue
			}
			header := sanitizeSingleLine(c.User.FullName) + " (@" + sanitizeSingleLine(c.User.Login) + ")"
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(header, 1800), Style: wire.TextStyleSecondary})
			section.Items = append(section.Items, textComponents(clipText(body, 12000))...)
			if len(section.Items) > budget {
				break
			}
		}
		section.Items = capComponents(section.Items, budget)
	}
	if len(section.Items) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.noComments, Style: wire.TextStyleSecondary})
	}
	v.Sections = append(v.Sections, section)
	return v
}

const (
	// maxViewItems keeps the pull request view within the hub's 300 component limit, whatever the comments hold.
	maxViewItems = 250
	// maxDescriptionItems leaves the comments room in it.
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

func viewItemCount(v *wire.View) int {
	n := 0
	for _, section := range v.Sections {
		n += len(section.Items)
	}
	return n
}

func commentView(r *ext.UIRequest, st pageState) (*wire.View, error) {
	encoded := ext.EncodeState(st)
	if len(encoded) > wire.StateMost {
		return nil, errors.New("comment draft exceeds page state limit")
	}
	t := textsFor(r.Locale)
	return &wire.View{Title: t.comment, State: encoded, Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "body", Label: t.body, Value: clipText(st.Body, wire.StringMost)},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-comment", Submit: true}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}}}}, nil
}

func reviewCommentView(r *ext.UIRequest, st pageState) (*wire.View, error) {
	if err := validComment(st.Body); err != nil {
		return nil, err
	}
	encoded := ext.EncodeState(st)
	if len(encoded) > wire.StateMost {
		return nil, errors.New("comment draft exceeds page state limit")
	}
	t := textsFor(r.Locale)
	items := textComponents(st.Body)
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.save, Action: &wire.Action{ID: "confirm-comment", Confirm: clipText(t.save+"\n"+fmt.Sprintf("PR #%d", st.PRID), wire.StringMost)}}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "comment"}})
	return &wire.View{Title: t.review, State: encoded, Sections: []wire.Section{{Title: t.review, Items: items}}}, nil
}

func textComponents(text string) []wire.Component {
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 1800)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
			if len(out) >= 240 {
				out[len(out)-1].Text = clipText(out[len(out)-1].Text, 1700) + " […]"
				return out
			}
		}
	}
	if len(out) == 0 {
		out = append(out, wire.Component{Type: wire.ComponentText, Text: " ", Style: wire.TextStyleSecondary})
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
