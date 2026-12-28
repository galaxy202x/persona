package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pageState struct {
	Project string `json:"p,omitempty"`
	Repo    string `json:"r,omitempty"`
	Query   string `json:"q,omitempty"`
	Start   int    `json:"s,omitempty"`
	PRID    int64  `json:"i,omitempty"`
	Mode    string `json:"m,omitempty"`
	DraftID string `json:"d,omitempty"`
}

const (
	maxQueryChars = 200
	maxViewStart  = 1000
	maxListPages  = 10
	maxDraftIDLen = maxRequestIDBytes - len("ui-unapprove:")
)

func validMode(mode string) bool {
	switch mode {
	case "", "list", "detail":
		return true
	default:
		return false
	}
}

func validDraftID(id string) bool {
	if len(id) == 0 || len(id) > maxDraftIDLen || strings.TrimSpace(id) == "" || !utf8.ValidString(id) {
		return false
	}
	for _, r := range id {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return false
		}
	}
	return true
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("missing UI request")
	}
	if r.State == "" {
		return pageState{}, nil
	}
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	raw := bytes.TrimSpace([]byte(r.State))
	if err := checkStrictJSONObject(raw, wire.StateMost, true, true); err != nil {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if !validMode(st.Mode) ||
		!utf8.ValidString(st.Query) || utf8.RuneCountInString(st.Query) > maxQueryChars ||
		st.Start < 0 || st.Start > maxViewStart ||
		st.PRID < 0 ||
		(st.Project != "" && !validRepoSegment(st.Project)) ||
		(st.Repo != "" && !validRepoSegment(st.Repo)) ||
		(st.DraftID != "" && !validDraftID(st.DraftID)) {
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
	if ctx == nil {
		ctx = context.Background()
	}
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	switch r.Action {
	case "search":
		st.Query, st.Start, st.Mode, st.PRID, st.DraftID = clipText(sanitizeInline(r.Values["q"]), maxQueryChars), 0, "list", 0, ""
	case "scope":
		if err := validProjectRepo(r.Values["project"], r.Values["repo"]); err != nil {
			return nil, err
		}
		st.Project, st.Repo, st.Start, st.Mode, st.PRID, st.DraftID = r.Values["project"], r.Values["repo"], 0, "list", 0, ""
	case "more":
		if st.Start < maxViewStart {
			st.Start = min(st.Start+50, maxViewStart)
		}
	case "detail":
		id, err := strconv.ParseInt(r.Values["id"], 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid PR ID")
		}
		st.PRID, st.Mode = id, "detail"
	case "back":
		st.Mode, st.PRID, st.DraftID = "list", 0, ""
	case "approve", "unapprove":
		if st.PRID <= 0 || !validDraftID(st.DraftID) {
			return nil, errors.New("PR ID and draft ID are required")
		}
		if err := validProjectRepo(st.Project, st.Repo); err != nil {
			return nil, err
		}
		raw, err := json.Marshal(reviewArgs{Project: st.Project, Repo: st.Repo, ID: st.PRID})
		if err != nil {
			return nil, err
		}
		actCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		out, err := a.doAction(actCtx, "ui-"+r.Action+":"+st.DraftID, "bitbucket_"+r.Action, raw)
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

// maxViewPullRequests keeps the accumulated list within the SDK's component limit.
const maxViewPullRequests = 250

// collectPullRequests reads pages from start 0 through start following Bitbucket's
// nextPageStart cursor so that Load more extends the list without skipping items
// when the server page limit is smaller than 50, while bounding total requests.
func (a *app) collectPullRequests(ctx context.Context, project, repo string, start int) ([]pullRequest, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validProjectRepo(project, repo); err != nil {
		return nil, false, err
	}
	if start < 0 || start > maxViewStart {
		return nil, false, errors.New("invalid pagination start")
	}
	c, _, _ := a.snapshot()
	var out []pullRequest
	more := false
	pos := 0
	pages := 0
	for pos <= start && len(out) < maxViewPullRequests && pages < maxListPages {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		page, err := c.pullRequests(ctx, project, repo, pos)
		if err != nil {
			return nil, false, err
		}
		pages++
		out = append(out, page.Values...)
		if page.IsLastPage || page.NextPageStart == nil {
			more = false
			break
		}
		next := *page.NextPageStart
		if next <= pos {
			return nil, false, errors.New("Bitbucket returned a non-advancing pagination cursor")
		}
		more = true
		pos = next
	}
	if len(out) > maxViewPullRequests {
		out = out[:maxViewPullRequests]
	}
	return out, more && len(out) < maxViewPullRequests && pages < maxListPages && pos <= maxViewStart, nil
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if r == nil {
		return nil, errors.New("missing UI request")
	}
	t := textsFor(r.Locale)
	c, _, _ := a.snapshot()
	if c == nil || !c.configured() {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	if st.Mode == "detail" {
		if err := validProjectRepo(st.Project, st.Repo); err != nil {
			return nil, errors.New("project and repository are required for PR details")
		}
		if st.PRID <= 0 {
			return nil, errors.New("invalid PR ID")
		}
		item, err := c.pullRequest(ctx, st.Project, st.Repo, st.PRID)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		activities, err := c.activities(ctx, st.Project, st.Repo, st.PRID)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		st.DraftID = randomID()
		return detailView(r, st, item, activities), nil
	}
	if err := validProjectRepo(st.Project, st.Repo); err != nil {
		return nil, errors.New("project and repository are required")
	}
	items, more, err := a.collectPullRequests(ctx, st.Project, st.Repo, st.Start)
	a.recordFor(c, err)
	if err != nil {
		return nil, err
	}
	v := &wire.View{Title: t.reviews, State: ext.EncodeState(st), Search: &wire.Search{Placeholder: t.search, Value: clipText(sanitizeInline(st.Query), maxQueryChars), Action: wire.Action{ID: "search"}}}
	section := wire.Section{Title: fmt.Sprintf(t.results, len(items))}
	seen := map[int64]bool{}
	cleanQuery := strings.ToLower(sanitizeInline(st.Query))
	for _, item := range items {
		if item.ID <= 0 || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		if cleanQuery != "" && !strings.Contains(strings.ToLower(sanitizeInline(item.Title)), cleanQuery) {
			continue
		}
		if len(section.Items) >= maxViewPullRequests {
			break
		}
		rowTitle := clipText(fmt.Sprintf("#%d %s", item.ID, sanitizeInline(item.Title)), 1800)
		rowSubtitle := clipText(sanitizeInline(item.Author.User.DisplayName)+" · "+sanitizeInline(item.FromRef.DisplayID), 1800)
		section.Items = append(section.Items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "pr-" + strconv.FormatInt(item.ID, 10),
			Title:    rowTitle,
			Subtitle: rowSubtitle,
			Action:   &wire.Action{ID: "detail", Values: map[string]string{"id": strconv.FormatInt(item.ID, 10)}},
		})
	}
	if len(section.Items) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noPRs})
	}
	if more {
		section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
	}
	v.Sections = []wire.Section{section}
	return v, nil
}

// httpsLink reports whether a link component can carry raw: the view schema requires lowercase https:// and no credentials.
func httpsLink(raw string) bool {
	if !strings.HasPrefix(raw, "https://") || !utf8.ValidString(raw) || utf8.RuneCountInString(raw) > wire.StringMost {
		return false
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return false
		}
	}
	return wire.CheckHTTPS(raw, "link") == nil
}

func detailView(r *ext.UIRequest, st pageState, item pullRequest, activities []activity) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	cleanTitle := sanitizeInline(item.Title)
	var items []wire.Component
	if title := clipText(cleanTitle, 1800); title != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: title})
	}
	items = append(items, wire.Component{
		Type: wire.ComponentText,
		Text: clipText(t.author+": "+sanitizeInline(item.Author.User.DisplayName)+" · "+sanitizeInline(item.FromRef.DisplayID)+" → "+sanitizeInline(item.ToRef.DisplayID), 1800),
	})
	if len(item.Links.Self) > 0 && httpsLink(item.Links.Self[0].Href) {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.openPR, URL: item.Links.Self[0].Href})
	}
	items = append(items,
		wire.Component{Type: wire.ComponentButton, Title: t.approve, Action: &wire.Action{ID: "approve", Confirm: clipText(t.approve+"\n"+cleanTitle, wire.StringMost)}},
		wire.Component{Type: wire.ComponentButton, Title: t.unapprove, Action: &wire.Action{ID: "unapprove", Confirm: clipText(t.unapprove+"\n"+cleanTitle, wire.StringMost)}},
		wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	)
	v := &wire.View{Title: fmt.Sprintf("PR #%d", item.ID), State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.reviews, Items: items}}}
	used := len(items)
	if desc := sanitizeBody(item.Description); desc != "" {
		description := capComponents(textComponents(desc, maxDescriptionItems+1), maxDescriptionItems)
		if len(description) > 0 {
			used += len(description)
			v.Sections = append(v.Sections, wire.Section{Title: t.description, Items: description})
		}
	}
	if len(item.Reviewers) > 0 {
		section := wire.Section{Title: t.reviewers}
		for _, reviewer := range item.Reviewers {
			if len(section.Items) >= maxReviewerItems {
				break
			}
			name := sanitizeInline(reviewer.User.DisplayName)
			if name == "" {
				name = sanitizeInline(reviewer.User.Name)
			}
			if name == "" {
				name = t.reviewers
			}
			section.Items = append(section.Items, wire.Component{
				Type:     wire.ComponentRow,
				Title:    clipText(name, 1800),
				Subtitle: clipText(fmt.Sprintf("approved=%v · %s", reviewer.Approved, sanitizeInline(reviewer.Status)), 1800),
			})
		}
		used += len(section.Items)
		v.Sections = append(v.Sections, section)
	}
	if len(activities) > 0 && maxViewItems > used {
		remaining := maxViewItems - used
		section := wire.Section{Title: t.comments}
		for _, activity := range activities {
			if len(section.Items) > remaining {
				break
			}
			bodyText := sanitizeBody(activity.Comment.Text)
			if bodyText == "" {
				continue
			}
			budget := remaining + 1 - len(section.Items)
			body := textComponents(bodyText, budget)
			if len(body) == 0 {
				continue
			}
			author := sanitizeInline(activity.Comment.Author.DisplayName)
			if author == "" {
				author = sanitizeInline(activity.Comment.Author.Name)
			}
			if author != "" {
				section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(author, 1800), Style: wire.TextStyleSecondary})
			}
			section.Items = append(section.Items, body...)
		}
		if len(section.Items) > 0 {
			section.Items = capComponents(section.Items, remaining)
			if len(section.Items) > 0 {
				v.Sections = append(v.Sections, section)
			}
		}
	}
	return v
}

const (
	// maxViewItems keeps the pull request view within the SDK's 300 component limit, whatever the pull request holds.
	maxViewItems = 250
	// maxDescriptionItems and maxReviewerItems leave the comments room when the description or the reviewers are many.
	maxDescriptionItems = 100
	maxReviewerItems    = 20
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

func textComponents(text string, limit int) []wire.Component {
	if limit <= 0 {
		return nil
	}
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), wire.StringMost)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			if len(out) >= limit {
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
