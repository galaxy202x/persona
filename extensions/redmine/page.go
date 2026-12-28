package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxProjectNameChars = 500
	maxViewRecords      = 250
	maxCollectPages     = 20
	maxViewOffset       = (maxCollectPages - 1) * 50
)

type pageState struct {
	Mode        string `json:"m,omitempty"`
	IssueID     int64  `json:"i,omitempty"`
	Offset      int    `json:"o,omitempty"`
	ProjectID   int64  `json:"p,omitempty"`
	ProjectName string `json:"n,omitempty"`
	DraftID     string `json:"d,omitempty"`
	Subject     string `json:"a,omitempty"`
	Description string `json:"b,omitempty"`
}

func validMode(mode string) bool {
	switch mode {
	case "", "projects", "detail", "create", "review-create":
		return true
	default:
		return false
	}
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("missing UI request")
	}
	var st pageState
	if r.State != "" {
		if len(r.State) > wire.StateMost {
			return pageState{}, errors.New("invalid page state")
		}
		raw := []byte(r.State)
		if checkStrictJSONObject(raw, wire.StateMost, true, true) != nil {
			return pageState{}, errors.New("invalid page state")
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&st); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
		if _, err := dec.Token(); err != io.EOF {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if !validMode(st.Mode) ||
		st.IssueID < 0 ||
		st.Offset < 0 || st.Offset > maxViewOffset ||
		st.ProjectID < 0 ||
		validText(st.ProjectName, maxProjectNameChars, false) != nil ||
		(st.DraftID != "" && validDraftID(st.DraftID) != nil) ||
		validText(st.Subject, maxSubjectChars, false) != nil ||
		validText(st.Description, maxDescriptionChars, true) != nil {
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
	case "more":
		if st.Mode != "" {
			return nil, errors.New("cannot paginate outside the issue list")
		}
		nextOffset := st.Offset + 50
		if rawOffset := strings.TrimSpace(r.Values["offset"]); rawOffset != "" {
			parsed, err := strconv.Atoi(rawOffset)
			if err != nil || parsed <= st.Offset || parsed > maxViewOffset {
				return nil, errors.New("invalid pagination offset")
			}
			nextOffset = parsed
		}
		if nextOffset > maxViewOffset {
			return nil, errors.New("pagination offset exceeds view limit")
		}
		st.Offset = nextOffset
	case "detail":
		id, err := parseID(r.Values["id"])
		if err != nil {
			return nil, err
		}
		st = pageState{Mode: "detail", IssueID: id, Offset: st.Offset}
	case "projects":
		st = pageState{Mode: "projects"}
	case "create":
		if st.ProjectID <= 0 {
			return nil, errors.New("project ID must be positive")
		}
		if st.Mode != "review-create" {
			st = pageState{Mode: "create", ProjectID: st.ProjectID, ProjectName: st.ProjectName, DraftID: randomID()}
		} else {
			st.Mode = "create"
			if validDraftID(st.DraftID) != nil {
				st.DraftID = randomID()
			}
		}
	case "back":
		st = pageState{Offset: st.Offset}
	case "review-create":
		in := createArgs{ProjectID: st.ProjectID, Subject: r.Values["subject"], Description: r.Values["description"]}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st.Subject, st.Description, st.Mode = in.Subject, in.Description, "review-create"
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("issue draft exceeds page state limit")
		}
	case "confirm-create":
		if err := validDraftID(st.DraftID); err != nil {
			return nil, err
		}
		raw, _ := json.Marshal(createArgs{ProjectID: st.ProjectID, Subject: st.Subject, Description: st.Description})
		out, err := a.doAction(ctx, "ui-create:"+st.DraftID, "redmine_create_issue", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out.Text, Pop: true}, nil
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	if err != nil {
		return nil, err
	}
	return &wire.ActionResult{View: v}, nil
}

// collectIssues reads the batches from the start through the one at offset so that Load more answers the whole list,
// longer. It deduplicates and filters invalid rows while collecting, stops immediately on an empty server batch or
// after maxCollectPages fetches, caps at maxViewRecords, and reports whether another batch can be loaded or whether
// more server items were omitted by the view cap.
func (a *app) collectIssues(ctx context.Context, offset int) ([]issue, bool, bool, int, error) {
	c, _, _, _ := a.snapshot()
	return collectIssuesWithClient(ctx, c, offset)
}

func collectIssuesWithClient(ctx context.Context, c *client, offset int) ([]issue, bool, bool, int, error) {
	items, _, canLoadMore, capped, totalCount, err := collectIssuesPage(ctx, c, offset)
	return items, canLoadMore, capped, totalCount, err
}

func collectIssuesPage(ctx context.Context, c *client, offset int) ([]issue, int, bool, bool, int, error) {
	if offset < 0 {
		offset = 0
	}
	if offset > maxViewOffset {
		offset = maxViewOffset
	}
	var out []issue
	seen := map[int64]bool{}
	more := false
	totalCount := 0
	fetched := 0
	hitCap := false
	nextOffset := 0
	for pos := 0; pos <= offset && len(out) < maxViewRecords && fetched < maxCollectPages; {
		fetched++
		page, err := c.issues(ctx, pos)
		if err != nil {
			return nil, 0, false, false, 0, err
		}
		if page.TotalCount > totalCount {
			totalCount = page.TotalCount
		}
		if len(page.Issues) == 0 {
			more = false
			break
		}
		for _, item := range page.Issues {
			if item.ID <= 0 || sanitizeInline(item.Subject) == "" || seen[item.ID] {
				continue
			}
			if len(out) >= maxViewRecords {
				hitCap = true
				break
			}
			seen[item.ID] = true
			out = append(out, item)
		}
		step := page.Offset + len(page.Issues)
		if step <= pos {
			step = pos + len(page.Issues)
		}
		nextOffset = step
		more = step < page.TotalCount
		if !more {
			break
		}
		pos = step
	}
	canLoadMore := more && len(out) < maxViewRecords && fetched < maxCollectPages && nextOffset > offset && nextOffset <= maxViewOffset
	capped := !canLoadMore && (more || hitCap || totalCount > len(out)) && (len(out) >= maxViewRecords || fetched >= maxCollectPages || hitCap || nextOffset > maxViewOffset)
	return out, nextOffset, canLoadMore, capped, totalCount, nil
}

func truncationNotice(shown, total int, withTotal, withoutTotal string) string {
	if total > shown {
		return fmt.Sprintf(withTotal, shown, total)
	}
	return fmt.Sprintf(withoutTotal, shown)
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if r == nil {
		return nil, errors.New("missing UI request")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	t := textsFor(r.Locale)
	c, _, _, gen := a.snapshot()
	if c == nil || !c.configured() {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	if st.Mode == "create" || st.Mode == "review-create" {
		return a.createView(r, st), nil
	}
	if st.Mode == "projects" {
		page, err := c.projects(ctx, 0)
		a.record(gen, err)
		if err != nil {
			return nil, err
		}
		section := wire.Section{Title: t.projects}
		seen := map[int64]bool{}
		hitCap := false
		for _, item := range page.Projects {
			cleanName := sanitizeInline(item.Name)
			if item.ID <= 0 || cleanName == "" || seen[item.ID] {
				continue
			}
			if len(section.Items) >= maxViewRecords {
				hitCap = true
				break
			}
			seen[item.ID] = true
			section.Items = append(section.Items, wire.Component{
				Type:     wire.ComponentRow,
				Key:      "project-" + strconv.FormatInt(item.ID, 10),
				Title:    clipText(cleanName, 1800),
				Subtitle: strconv.FormatInt(item.ID, 10),
				Action: &wire.Action{
					ID: "create",
					Push: &wire.Push{
						Title: t.create,
						State: ext.EncodeState(pageState{
							Mode:        "create",
							ProjectID:   item.ID,
							ProjectName: clipText(cleanName, maxProjectNameChars),
							DraftID:     randomID(),
						}),
					},
				},
			})
		}
		if len(section.Items) == 0 {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noProjects})
		}
		footerItems := []wire.Component{}
		moreProjects := hitCap || (len(page.Projects) > 0 && page.Offset+len(page.Projects) < page.TotalCount)
		if moreProjects {
			footerItems = append(footerItems, wire.Component{
				Type:  wire.ComponentText,
				Text:  clipText(truncationNotice(len(seen), page.TotalCount, t.projectsCapped, t.projectsCappedMore), 1800),
				Style: wire.TextStyleSecondary,
			})
		}
		footerItems = append(footerItems, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
		return &wire.View{Title: t.projects, State: ext.EncodeState(st), Sections: []wire.Section{section, {Items: footerItems}}}, nil
	}
	if st.Mode == "detail" {
		item, err := c.issue(ctx, st.IssueID)
		a.record(gen, err)
		if err != nil {
			return nil, err
		}
		return detailView(r, st, item), nil
	}
	if st.Mode != "" {
		return nil, errors.New("invalid issue view")
	}
	issues, nextOffset, more, capped, totalCount, err := collectIssuesPage(ctx, c, st.Offset)
	a.record(gen, err)
	if err != nil {
		return nil, err
	}
	section := wire.Section{Title: t.issues}
	for _, item := range issues {
		cleanSubject := sanitizeInline(item.Subject)
		subtitle := clipText(
			sanitizeInline(item.Project.Name)+" · "+sanitizeInline(item.Status.Name)+" · "+sanitizeInline(item.Priority.Name),
			1800,
		)
		section.Items = append(section.Items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "issue-" + strconv.FormatInt(item.ID, 10),
			Title:    clipText(cleanSubject, 1800),
			Subtitle: subtitle,
			Action:   &wire.Action{ID: "detail", Values: map[string]string{"id": strconv.FormatInt(item.ID, 10)}},
		})
	}
	if len(section.Items) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noIssues})
	}
	if more {
		section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more", Values: map[string]string{"offset": strconv.Itoa(nextOffset)}}}
	}
	actionItems := []wire.Component{}
	if capped {
		actionItems = append(actionItems, wire.Component{
			Type:  wire.ComponentText,
			Text:  clipText(truncationNotice(len(issues), totalCount, t.issuesCapped, t.issuesCappedMore), 1800),
			Style: wire.TextStyleSecondary,
		})
	}
	actionItems = append(actionItems, wire.Component{
		Type:   wire.ComponentButton,
		Title:  t.create,
		Action: &wire.Action{ID: "projects", Push: &wire.Push{Title: t.projects, State: ext.EncodeState(pageState{Mode: "projects"})}},
	})
	v := &wire.View{Title: t.issues, State: ext.EncodeState(st), Sections: []wire.Section{section, {Title: t.issues, Items: actionItems}}}
	return v, nil
}

func (a *app) createView(r *ext.UIRequest, st pageState) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	if st.Mode == "review-create" {
		in := createArgs{ProjectID: st.ProjectID, Subject: st.Subject, Description: st.Description}
		if err := in.validate(); err != nil {
			return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: err.Error()}}}}}
		}
		cleanSubject := sanitizeInline(st.Subject)
		items := []wire.Component{{Type: wire.ComponentText, Text: clipText(cleanSubject, 1800)}}
		if desc := sanitizeBody(st.Description); desc != "" {
			items = append(items, capComponents(textComponents(desc), maxViewItems-3)...)
		}
		items = append(items,
			wire.Component{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "confirm-create", Confirm: clipText(t.create+"\n"+cleanSubject, wire.StringMost)}},
			wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "create"}},
		)
		return &wire.View{Title: t.review, State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.create, Items: items}}}
	}
	if st.ProjectID <= 0 {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: "project ID must be positive"}}}}}
	}
	return &wire.View{Title: t.create, State: ext.EncodeState(st), Sections: []wire.Section{{Title: clipText(sanitizeInline(st.ProjectName), 1800), Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "subject", Label: t.subject, Value: clipText(st.Subject, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "description", Label: t.description, Value: clipText(st.Description, wire.StringMost)},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}}}}
}

func detailView(r *ext.UIRequest, st pageState, item issue) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	items := []wire.Component{
		{Type: wire.ComponentText, Text: clipText(t.project+": "+sanitizeInline(item.Project.Name)+" · "+sanitizeInline(item.Status.Name)+" · "+sanitizeInline(item.Priority.Name), 1800)},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}
	title := clipText(sanitizeInline(item.Subject), 1800)
	if title == "" {
		title = fmt.Sprintf("#%d", item.ID)
	}
	v := &wire.View{Title: title, State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.issues, Items: items}}}
	if desc := sanitizeBody(item.Description); strings.TrimSpace(desc) != "" {
		v.Sections = append(v.Sections, wire.Section{Title: t.description, Items: capComponents(textComponents(clipText(desc, 60000)), maxDescriptionItems)})
	}
	budget := maxViewItems - viewItemCount(v)
	section := wire.Section{Title: t.journals}
	for _, entry := range item.Journals {
		notes := sanitizeBody(entry.Notes)
		if strings.TrimSpace(notes) == "" {
			continue
		}
		if len(section.Items) > budget {
			break
		}
		section.Items = append(section.Items, wire.Component{
			Type:  wire.ComponentText,
			Text:  clipText(sanitizeInline(entry.User.Name)+" · "+sanitizeInline(entry.CreatedOn), 1800),
			Style: wire.TextStyleSecondary,
		})
		if len(section.Items) > budget {
			break
		}
		section.Items = append(section.Items, textComponents(clipText(notes, 12000))...)
	}
	section.Items = capComponents(section.Items, budget)
	if len(section.Items) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.noJournals, Style: wire.TextStyleSecondary})
	}
	v.Sections = append(v.Sections, section)
	return v
}

const (
	// maxViewItems keeps the issue view within the hub's 300 component limit, whatever the journals hold.
	maxViewItems = 250
	// maxDescriptionItems leaves the journals room in it.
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

func parseID(value string) (int64, error) {
	if len(value) == 0 || len(value) > 19 {
		return 0, errors.New("invalid issue ID")
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return 0, errors.New("invalid issue ID")
		}
	}
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("invalid issue ID")
	}
	return id, nil
}
