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
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const maxDraftIDBytes = maxRequestIDBytes - len("ui-create:")

type pageState struct {
	Mode            string `json:"m,omitempty"`
	StoryID         int64  `json:"i,omitempty"`
	Next            string `json:"n,omitempty"`
	DraftID         string `json:"d,omitempty"`
	Name            string `json:"a,omitempty"`
	Description     string `json:"b,omitempty"`
	WorkflowStateID int64  `json:"s,omitempty"`
	StoryType       string `json:"t,omitempty"`
	Deadline        string `json:"e,omitempty"`
}

func validMode(mode string) bool {
	switch mode {
	case "", "detail", "create", "review-create", "edit", "review-edit":
		return true
	default:
		return false
	}
}

func validDraftID(id string) error {
	if len(id) == 0 || len(id) > maxDraftIDBytes || strings.TrimSpace(id) == "" {
		return errors.New("invalid draft ID")
	}
	return validRequestID("ui-create:" + id)
}

func stateForMode(st pageState) pageState {
	switch st.Mode {
	case "":
		return pageState{Next: st.Next}
	case "detail":
		return pageState{Mode: "detail", StoryID: st.StoryID, Next: st.Next, DraftID: st.DraftID}
	case "edit", "review-edit":
		return pageState{Mode: st.Mode, StoryID: st.StoryID, Next: st.Next, DraftID: st.DraftID, WorkflowStateID: st.WorkflowStateID}
	case "create", "review-create":
		return pageState{
			Mode:            st.Mode,
			Next:            st.Next,
			DraftID:         st.DraftID,
			Name:            st.Name,
			Description:     st.Description,
			WorkflowStateID: st.WorkflowStateID,
			StoryType:       st.StoryType,
			Deadline:        st.Deadline,
		}
	default:
		return pageState{}
	}
}

func encodePageState(st pageState) (string, error) {
	encoded := ext.EncodeState(stateForMode(st))
	if len(encoded) > wire.StateMost {
		return "", errors.New("page state exceeds limit")
	}
	return encoded, nil
}

func readState(r *ext.UIRequest) (pageState, error) {
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if err := r.DecodeState(&st); err != nil || !validMode(st.Mode) || st.StoryID < 0 || st.WorkflowStateID < 0 || utf8.RuneCountInString(st.Name) > maxNameChars || utf8.RuneCountInString(st.Description) > maxDescriptionChars || len(st.Next) > 2048 || len(st.StoryType) > 32 || len(st.Deadline) > 32 {
		return pageState{}, errors.New("invalid page state")
	}
	if st.DraftID != "" && validDraftID(st.DraftID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Next != "" && validNext(st.Next) != nil {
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
	case "more":
		nextRaw := r.Values["next"]
		if nextRaw == "" || utf8.RuneCountInString(nextRaw) > wire.StringMost {
			return nil, errors.New("invalid next token")
		}
		tok, err := nextToken(nextRaw)
		if err != nil {
			return nil, errors.New("invalid next token")
		}
		if st.Next != "" {
			if prevTok, err := nextToken(st.Next); err == nil && prevTok == tok {
				return nil, errors.New("invalid next token")
			}
		}
		st = pageState{Next: nextRaw}
	case "detail":
		id, err := strconv.ParseInt(r.Values["id"], 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid story ID")
		}
		st = pageState{Mode: "detail", StoryID: id, Next: st.Next}
	case "create":
		if st.Mode != "review-create" {
			st = pageState{Mode: "create", DraftID: randomID()}
		} else {
			st.Mode = "create"
		}
	case "edit":
		st = pageState{Mode: "edit", StoryID: st.StoryID, Next: st.Next, DraftID: st.DraftID, WorkflowStateID: st.WorkflowStateID}
		if st.DraftID == "" {
			st.DraftID = randomID()
		}
	case "back":
		st = pageState{Next: st.Next}
	case "review-create":
		in := createArgs{Name: r.Values["name"], Description: r.Values["description"], StoryType: r.Values["story_type"], Deadline: r.Values["deadline"]}
		in.WorkflowStateID, err = strconv.ParseInt(r.Values["state_id"], 10, 64)
		if err != nil {
			return nil, errors.New("invalid workflow state")
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		if st.DraftID == "" {
			st.DraftID = randomID()
		}
		st.Name, st.Description, st.WorkflowStateID, st.StoryType, st.Deadline = in.Name, in.Description, in.WorkflowStateID, in.StoryType, in.Deadline
		st.Mode = "review-create"
		if _, err := encodePageState(st); err != nil {
			return nil, errors.New("story draft exceeds page state limit")
		}
	case "review-edit":
		stateID, err := strconv.ParseInt(r.Values["state_id"], 10, 64)
		if err != nil || stateID <= 0 {
			return nil, errors.New("invalid workflow state")
		}
		st = pageState{Mode: "review-edit", StoryID: st.StoryID, Next: st.Next, DraftID: st.DraftID, WorkflowStateID: stateID}
		if st.DraftID == "" {
			st.DraftID = randomID()
		}
		if _, err := encodePageState(st); err != nil {
			return nil, errors.New("state draft exceeds page state limit")
		}
	case "confirm-create":
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("missing or invalid draft ID")
		}
		in := createArgs{Name: st.Name, Description: st.Description, WorkflowStateID: st.WorkflowStateID, StoryType: st.StoryType, Deadline: st.Deadline}
		raw, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		text, err := a.doActionText(ctx, "ui-create:"+st.DraftID, "shortcut_create_story", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: text, Pop: true}, nil
	case "confirm-edit":
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("missing or invalid draft ID")
		}
		in := updateArgs{StoryID: st.StoryID, WorkflowStateID: st.WorkflowStateID}
		raw, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		text, err := a.doActionText(ctx, "ui-edit:"+st.DraftID, "shortcut_update_story_state", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: text, Pop: true}, nil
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
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	switch st.Mode {
	case "", "detail", "create", "review-create", "edit", "review-edit":
	default:
		return nil, errors.New("invalid story view")
	}
	if st.Mode == "create" || st.Mode == "review-create" {
		return a.createView(ctx, r, st)
	}
	if st.Mode == "" {
		me, err := cl.member(ctx)
		if err != nil {
			a.recordFor(cl, err)
			return nil, err
		}
		page, err := cl.stories(ctx, me.MentionName, st.Next)
		a.recordFor(cl, err)
		if err != nil {
			return nil, err
		}
		section := wire.Section{Title: t.stories}
		seen := map[int64]bool{}
		for _, item := range page.Data {
			if item.ID <= 0 || item.Name == "" || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			if len(section.Items) >= maxViewItems {
				break
			}
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentRow, Key: "story-" + fmt.Sprint(item.ID), Title: clipText(item.Name, 1800), Subtitle: clipText(joinNonEmpty(fmt.Sprintf("#%d", item.ID), item.StoryType, item.Deadline), 1800), Action: &wire.Action{ID: "detail", Values: map[string]string{"id": fmt.Sprint(item.ID)}}})
		}
		if len(section.Items) == 0 {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noStories})
		}
		currentNextToken := ""
		if st.Next != "" {
			currentNextToken, _ = nextToken(st.Next)
		}
		if page.Next != "" && utf8.RuneCountInString(page.Next) <= wire.StringMost {
			if tok, err := nextToken(page.Next); err == nil && tok != currentNextToken {
				section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more", Values: map[string]string{"next": page.Next}}}
			}
		}
		encoded, err := encodePageState(st)
		if err != nil {
			return nil, err
		}
		v := &wire.View{Title: t.stories, State: encoded, Sections: []wire.Section{section, {Title: t.stories, Items: []wire.Component{
			{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "create", Push: &wire.Push{Title: t.create, State: ext.EncodeState(pageState{Mode: "create", DraftID: randomID()})}}},
		}}}}
		return v, nil
	}
	if st.StoryID <= 0 {
		return nil, errors.New("story ID is required")
	}
	item, err := cl.story(ctx, st.StoryID)
	a.recordFor(cl, err)
	if err != nil {
		return nil, err
	}
	workflows, err := cl.workflows(ctx)
	a.recordFor(cl, err)
	if err != nil {
		return nil, err
	}
	if st.Mode == "edit" || st.Mode == "review-edit" {
		if st.Mode == "edit" && st.WorkflowStateID == 0 {
			st.WorkflowStateID = item.WorkflowStateID
		}
		if st.Mode == "review-edit" && (item.WorkflowID <= 0 || !validState(workflows, item.WorkflowID, st.WorkflowStateID)) {
			return nil, errors.New("state must belong to the story's current workflow")
		}
		if _, err := encodePageState(st); err != nil {
			return nil, err
		}
		return editView(r, st, item, workflows), nil
	}
	st.DraftID = randomID()
	if _, err := encodePageState(st); err != nil {
		return nil, err
	}
	return detailView(r, st, item, workflows), nil
}

func (a *app) createView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	encoded, err := encodePageState(st)
	if err != nil {
		return nil, err
	}
	if st.Mode == "review-create" {
		in := createArgs{Name: st.Name, Description: st.Description, WorkflowStateID: st.WorkflowStateID, StoryType: st.StoryType, Deadline: st.Deadline}
		if err := in.validate(); err != nil {
			return nil, err
		}
		items := []wire.Component{{Type: wire.ComponentText, Text: clipText(st.Name, 1800)}}
		if st.Description != "" {
			items = append(items, capComponents(textComponents(st.Description), maxViewItems-4)...)
		}
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(joinNonEmpty(fmt.Sprintf("%s: %d", t.state, st.WorkflowStateID), metaField(t.deadline, st.Deadline)), 1800)}, wire.Component{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "confirm-create", Confirm: clipText(t.create+"\n"+st.Name, wire.StringMost)}}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "create"}})
		return &wire.View{Title: t.review, State: encoded, Sections: []wire.Section{{Title: t.create, Items: items}}}, nil
	}
	cl, _, _ := a.snapshot()
	workflows, err := cl.workflows(ctx)
	a.recordFor(cl, err)
	if err != nil {
		return nil, err
	}
	choices := stateChoices(workflows, 0)
	if len(choices) == 0 {
		return nil, errors.New("no Shortcut workflow state is available")
	}
	items := []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "name", Label: t.name, Value: clipText(st.Name, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "description", Label: t.description, Value: clipText(st.Description, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "choice", Name: "state_id", Label: t.state, Value: selectedState(st.WorkflowStateID, choices), Choices: choices},
		{Type: wire.ComponentField, Kind: "choice", Name: "story_type", Label: t.typeLabel, Value: selectedType(st.StoryType), Choices: []wire.Choice{{Value: "feature", Title: t.feature}, {Value: "bug", Title: t.bug}, {Value: "chore", Title: t.chore}}},
		{Type: wire.ComponentField, Kind: "text", Name: "deadline", Label: t.deadline, Value: clipText(st.Deadline, wire.StringMost)},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}
	return &wire.View{Title: t.create, State: encoded, Sections: []wire.Section{{Items: items}}}, nil
}

func workflowStateLabel(workflows []workflow, workflowID, stateID int64) string {
	for _, workflow := range workflows {
		if workflow.ID != workflowID {
			continue
		}
		for _, state := range workflow.States {
			if state.ID == stateID {
				return clipText(joinNonEmpty(workflow.Name, state.Name), 100)
			}
		}
	}
	return ""
}

func editView(r *ext.UIRequest, st pageState, item story, workflows []workflow) *wire.View {
	t := textsFor(r.Locale)
	if item.WorkflowID <= 0 {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.state}}}}}
	}
	choices := stateChoices(workflows, item.WorkflowID)
	if len(choices) == 0 {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.state}}}}}
	}
	encoded := ext.EncodeState(pageState{Mode: st.Mode, StoryID: st.StoryID, Next: st.Next, DraftID: st.DraftID, WorkflowStateID: st.WorkflowStateID})
	if st.Mode == "review-edit" {
		stateName := workflowStateLabel(workflows, item.WorkflowID, st.WorkflowStateID)
		return &wire.View{Title: t.review, State: encoded, Sections: []wire.Section{{Items: []wire.Component{
			{Type: wire.ComponentText, Text: clipText(t.state+": "+stateName, 1800)},
			{Type: wire.ComponentButton, Title: t.save, Action: &wire.Action{ID: "confirm-edit", Confirm: clipText(t.save+"\n"+item.Name+"\n"+t.state+": "+stateName, wire.StringMost)}},
			{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "edit"}},
		}}}}
	}
	return &wire.View{Title: t.edit, State: encoded, Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "choice", Name: "state_id", Label: t.state, Value: selectedState(st.WorkflowStateID, choices), Choices: choices},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-edit", Submit: true}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}}}}
}

func detailView(r *ext.UIRequest, st pageState, item story, workflows []workflow) *wire.View {
	t := textsFor(r.Locale)
	stateName := ""
	for _, workflow := range workflows {
		if workflow.ID == item.WorkflowID {
			for _, state := range workflow.States {
				if state.ID == item.WorkflowStateID {
					stateName = state.Name
				}
			}
		}
	}
	metaLine := joinNonEmpty(metaField(t.state, stateName), metaField(t.typeLabel, item.StoryType), metaField(t.deadline, item.Deadline))
	items := []wire.Component{}
	if metaLine != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(metaLine, 1800)})
	}
	if link := safeStoryLink(item.AppURL); link != "" {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
	}
	items = append(items,
		wire.Component{Type: wire.ComponentButton, Title: t.edit, Action: &wire.Action{ID: "edit", Push: &wire.Push{Title: t.edit, State: ext.EncodeState(pageState{Mode: "edit", StoryID: st.StoryID, WorkflowStateID: item.WorkflowStateID, DraftID: randomID()})}}},
		wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	)
	sections := []wire.Section{{Title: fmt.Sprintf("#%d", item.ID), Items: items}}
	used := len(items)
	if item.Description != "" {
		description := capComponents(textComponents(clipText(item.Description, 60000)), maxDescriptionItems)
		used += len(description)
		sections = append(sections, wire.Section{Title: t.description, Items: description})
	}
	comments := wire.Section{Title: t.comments}
	commentLimit := maxViewItems - used
	for _, comment := range item.Comments {
		if comment.Deleted || comment.Text == "" {
			continue
		}
		comments.Items = append(comments.Items, textComponents(clipText(comment.Text, 12000))...)
		if len(comments.Items) > commentLimit {
			break
		}
	}
	comments.Items = capComponents(comments.Items, commentLimit)
	if len(comments.Items) == 0 {
		comments.Items = append(comments.Items, wire.Component{Type: wire.ComponentText, Text: t.noComments, Style: wire.TextStyleSecondary})
	}
	sections = append(sections, comments)
	title := clipText(item.Name, 1800)
	if title == "" {
		title = fmt.Sprintf("#%d", item.ID)
	}
	return &wire.View{Title: title, State: ext.EncodeState(pageState{Mode: st.Mode, StoryID: st.StoryID, Next: st.Next, DraftID: st.DraftID}), Sections: sections}
}

const (
	// maxViewItems keeps the story view within the SDK's 300 component limit, whatever the story holds.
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

func stateChoices(workflows []workflow, workflowID int64) []wire.Choice {
	out := []wire.Choice{}
	seen := map[int64]bool{}
	for _, workflow := range workflows {
		if workflowID != 0 && workflow.ID != workflowID {
			continue
		}
		for _, state := range workflow.States {
			if state.ID > 0 && strings.TrimSpace(state.Name) != "" && !seen[state.ID] && len(out) < 50 {
				seen[state.ID] = true
				out = append(out, wire.Choice{Value: fmt.Sprint(state.ID), Title: clipText(joinNonEmpty(workflow.Name, state.Name), 100)})
			}
		}
	}
	return out
}

func selectedState(value int64, choices []wire.Choice) string {
	for _, choice := range choices {
		if choice.Value == fmt.Sprint(value) {
			return choice.Value
		}
	}
	return choices[0].Value
}

func selectedType(value string) string {
	if value == "feature" || value == "bug" || value == "chore" {
		return value
	}
	return "feature"
}

func textComponents(text string) []wire.Component {
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 1800)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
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

// joinNonEmpty joins the non-blank fragments with " · ". Blank fragments are
// dropped so an unset field never leaves a dangling separator. Non-blank
// fragments are kept byte-for-byte.
func joinNonEmpty(parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if strings.TrimSpace(part) != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, " · ")
}

// metaField renders a "label: value" fragment, or an empty fragment when value
// is blank, so joinNonEmpty omits the whole labeled field.
func metaField(label, value string) string {
	if strings.TrimSpace(value) == "" {
		return ""
	}
	return label + ": " + value
}
