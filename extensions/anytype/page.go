package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// maxViewObjects keeps the accumulated list within the SDK's component limit.
	maxViewObjects  = 250
	maxCollectPages = 20
	uiCreatePrefix  = "ui-create:"
	maxDraftIDBytes = maxRequestIDBytes - len(uiCreatePrefix)
)

type pageState struct {
	Mode      string `json:"m,omitempty"`
	SpaceID   string `json:"s,omitempty"`
	SpaceName string `json:"n,omitempty"`
	ObjectID  string `json:"i,omitempty"`
	Offset    int    `json:"o,omitempty"`
	Query     string `json:"q,omitempty"`
	DraftID   string `json:"d,omitempty"`
	Name      string `json:"a,omitempty"`
	Body      string `json:"b,omitempty"`
	TypeKey   string `json:"t,omitempty"`
}

func validDraftID(id string) error {
	if len(id) == 0 || len(id) > maxDraftIDBytes || strings.TrimSpace(id) != id || !utf8.ValidString(id) {
		return errors.New("invalid draft ID")
	}
	for _, r := range id {
		if hasUnsafeInlineChar(r) {
			return errors.New("invalid draft ID")
		}
	}
	return nil
}

func validInlineField(value string, maxRunes int) bool {
	if !utf8.ValidString(value) || len([]rune(value)) > maxRunes {
		return false
	}
	for _, r := range value {
		if hasUnsafeInlineChar(r) {
			return false
		}
	}
	return true
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil || len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if r.State != "" {
		if err := decodeStrictObject([]byte(r.State), wire.StateMost, &st, "m", "s", "n", "i", "o", "q", "d", "a", "b", "t"); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	switch st.Mode {
	case "", "objects", "detail", "search", "create", "review-create":
	default:
		return pageState{}, errors.New("invalid page state")
	}
	if validOffset(st.Offset) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.SpaceID != "" && validObjectID(st.SpaceID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.ObjectID != "" && validObjectID(st.ObjectID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.DraftID != "" && validDraftID(st.DraftID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.TypeKey != "" && st.TypeKey != "page" && st.TypeKey != "note" {
		return pageState{}, errors.New("invalid page state")
	}
	if !validInlineField(st.SpaceName, maxNameChars) || !validInlineField(st.Query, maxQueryChars) || !validInlineField(st.Name, maxNameChars) {
		return pageState{}, errors.New("invalid page state")
	}
	if !utf8.ValidString(st.Body) || len([]rune(st.Body)) > maxBodyChars {
		return pageState{}, errors.New("invalid page state")
	}
	for _, rn := range st.Body {
		if hasUnsafeBodyChar(rn) {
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
		return nil, errors.New("Anytype extension is not initialized")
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
		return nil, errors.New("Anytype extension is not initialized")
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
		rawQ := r.Values["q"]
		if strings.TrimSpace(rawQ) == "" {
			st = pageState{}
		} else {
			if !utf8.ValidString(rawQ) {
				return nil, errors.New("search text must be valid UTF-8")
			}
			for _, rn := range rawQ {
				if hasUnsafeInlineChar(rn) {
					return nil, errors.New("search text contains unsupported control characters")
				}
			}
			st = pageState{Mode: "search", Query: clipText(rawQ, maxQueryChars)}
		}
	case "space":
		if err := validObjectID(r.Values["id"]); err != nil {
			return nil, err
		}
		name := r.Values["name"]
		if strings.TrimSpace(name) == "" || !validInlineField(name, maxNameChars) {
			return nil, errors.New("invalid space name")
		}
		st = pageState{Mode: "objects", SpaceID: r.Values["id"], SpaceName: name}
	case "spaces":
		st = pageState{}
	case "more":
		if st.Mode != "" && st.Mode != "objects" && st.Mode != "search" {
			return nil, errors.New("cannot load more in this view")
		}
		if st.Offset > maxOffset-50 {
			return nil, errors.New("offset exceeds limit")
		}
		st.Offset += 50
	case "detail":
		if err := validObjectID(r.Values["id"]); err != nil {
			return nil, err
		}
		spaceID := st.SpaceID
		spaceName := st.SpaceName
		if r.Values["space"] != "" {
			if err := validObjectID(r.Values["space"]); err != nil {
				return nil, err
			}
			if r.Values["space"] != spaceID {
				spaceName = ""
			}
			spaceID = r.Values["space"]
		}
		if err := validObjectID(spaceID); err != nil {
			return nil, err
		}
		st = pageState{Mode: "detail", SpaceID: spaceID, SpaceName: spaceName, ObjectID: r.Values["id"]}
	case "create":
		if err := validObjectID(st.SpaceID); err != nil {
			return nil, err
		}
		if st.Mode == "review-create" && validDraftID(st.DraftID) == nil {
			st = pageState{Mode: "create", SpaceID: st.SpaceID, SpaceName: st.SpaceName, TypeKey: selectedType(st.TypeKey), DraftID: st.DraftID, Name: st.Name, Body: st.Body}
		} else {
			st = pageState{Mode: "create", SpaceID: st.SpaceID, SpaceName: st.SpaceName, TypeKey: "page", DraftID: randomID()}
		}
	case "back":
		if st.SpaceID == "" {
			st = pageState{}
		} else {
			st = pageState{Mode: "objects", SpaceID: st.SpaceID, SpaceName: st.SpaceName}
		}
	case "review-create":
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("draft ID is required")
		}
		in := createArgs{SpaceID: st.SpaceID, TypeKey: r.Values["type_key"], Name: r.Values["name"], Body: r.Values["body"]}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st = pageState{Mode: "review-create", SpaceID: st.SpaceID, SpaceName: st.SpaceName, TypeKey: in.TypeKey, DraftID: st.DraftID, Name: in.Name, Body: in.Body}
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("object draft exceeds page state limit")
		}
	case "confirm-create":
		if st.Mode != "review-create" {
			return nil, errors.New("confirm-create requires a reviewed draft")
		}
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("draft ID is required")
		}
		raw, err := json.Marshal(createArgs{SpaceID: st.SpaceID, TypeKey: st.TypeKey, Name: st.Name, Body: st.Body})
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, uiCreatePrefix+st.DraftID, "anytype_create_object", raw)
		if err != nil {
			return nil, err
		}
		toast, _ := out["text"].(string)
		return &wire.ActionResult{Toast: clipText(sanitizeSingleLine(toast), 500), Pop: true}, nil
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
	if c.base == "" || c.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	if st.Mode == "create" || st.Mode == "review-create" {
		return a.createView(ctx, r, st)
	}
	if st.Mode == "search" {
		if strings.TrimSpace(st.Query) == "" {
			st = pageState{}
		} else {
			return a.searchView(ctx, c, r, st)
		}
	}
	if st.Mode == "detail" {
		if _, err := encodeBoundedState(st); err != nil {
			return nil, err
		}
		item, err := c.object(ctx, st.SpaceID, st.ObjectID)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		return detailView(r, st, item), nil
	}
	if st.Mode == "objects" {
		if err := validObjectID(st.SpaceID); err != nil {
			return nil, err
		}
		objects, more, err := a.collectObjects(ctx, c, st.SpaceID, st.Offset)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		section := wire.Section{}
		seen := make(map[string]bool, len(objects))
		for _, item := range objects {
			cleanName := sanitizeSingleLine(item.Name)
			if validObjectID(item.ID) != nil || cleanName == "" {
				continue
			}
			key := rowKey("object", "object-"+item.ID)
			if seen[key] {
				continue
			}
			seen[key] = true
			subtitle := clipText(sanitizeSingleLine(item.Type.Name)+" · "+sanitizeSingleLine(item.Snippet), 1800)
			section.Items = append(section.Items, wire.Component{
				Type:     wire.ComponentRow,
				Key:      key,
				Title:    clipText(cleanName, 1800),
				Subtitle: subtitle,
				Action:   &wire.Action{ID: "detail", Values: map[string]string{"id": item.ID, "space": st.SpaceID}},
			})
		}
		section.Title = fmt.Sprintf(t.objects, len(section.Items))
		if len(section.Items) == 0 {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noObjects})
		}
		if more {
			section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
		}
		stateStr, err := encodeBoundedState(st)
		if err != nil {
			return nil, err
		}
		pushState, err := encodeBoundedState(pageState{Mode: "create", SpaceID: st.SpaceID, SpaceName: st.SpaceName, TypeKey: "page", DraftID: randomID()})
		if err != nil {
			return nil, err
		}
		v := &wire.View{Title: clipText(sanitizeSingleLine(st.SpaceName), 1800), State: stateStr, Sections: []wire.Section{section, {Title: t.objects, Items: []wire.Component{
			{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "create", Push: &wire.Push{Title: t.create, State: pushState}}},
			{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "spaces"}},
		}}}}
		return v, nil
	}
	if st.Mode != "" {
		return nil, errors.New("invalid knowledge view")
	}
	spaces, more, err := a.collectSpaces(ctx, c, st.Offset)
	a.recordFor(c, err)
	if err != nil {
		return nil, err
	}
	section := wire.Section{Title: t.spaces}
	seen := make(map[string]bool, len(spaces))
	for _, item := range spaces {
		cleanName := sanitizeSingleLine(item.Name)
		if validObjectID(item.ID) != nil || cleanName == "" {
			continue
		}
		key := rowKey("space", "space-"+item.ID)
		if seen[key] {
			continue
		}
		seen[key] = true
		section.Items = append(section.Items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      key,
			Title:    clipText(cleanName, 1800),
			Subtitle: clipText(item.ID, 1800),
			Action:   &wire.Action{ID: "space", Values: map[string]string{"id": item.ID, "name": clipText(cleanName, maxNameChars)}},
		})
	}
	if len(section.Items) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noSpaces})
	}
	if more {
		section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
	}
	stateStr, err := encodeBoundedState(st)
	if err != nil {
		return nil, err
	}
	return &wire.View{Title: t.knowledge, State: stateStr, Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}, Sections: []wire.Section{section}}, nil
}

// collectObjects reads batches from offset 0 through offset so that Load more extends the list instead of
// replacing it, and reports whether Anytype has more objects that the cap still leaves room to show.
func (a *app) collectObjects(ctx context.Context, c *client, spaceID string, offset int) ([]knowledgeObject, bool, error) {
	if err := validOffset(offset); err != nil {
		return nil, false, err
	}
	if c == nil {
		c, _, _ = a.deps()
	}
	var out []knowledgeObject
	seen := map[string]bool{}
	more := false
	pages := 0
	for pos := 0; pos <= offset && len(out) < maxViewObjects && pages < maxCollectPages; pos += 50 {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
		}
		pages++
		batch, err := c.objects(ctx, spaceID, pos)
		if err != nil {
			return nil, false, err
		}
		if len(batch.Data) == 0 {
			more = false
			break
		}
		for _, item := range batch.Data {
			if validObjectID(item.ID) != nil || sanitizeSingleLine(item.Name) == "" {
				continue
			}
			key := rowKey("object", "object-"+item.ID)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, item)
			if len(out) >= maxViewObjects {
				break
			}
		}
		more = batch.Pagination.HasMore
		if !more {
			break
		}
	}
	return out, more && len(out) < maxViewObjects && pages < maxCollectPages, nil
}

// collectSpaces reads batches from offset 0 through offset so that Load more extends the spaces list instead of
// replacing it, and reports whether Anytype has more spaces that the cap still leaves room to show.
func (a *app) collectSpaces(ctx context.Context, c *client, offset int) ([]space, bool, error) {
	if err := validOffset(offset); err != nil {
		return nil, false, err
	}
	if c == nil {
		c, _, _ = a.deps()
	}
	var out []space
	seen := map[string]bool{}
	more := false
	pages := 0
	for pos := 0; pos <= offset && len(out) < maxViewObjects && pages < maxCollectPages; pos += 50 {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
		}
		pages++
		batch, err := c.spaces(ctx, pos)
		if err != nil {
			return nil, false, err
		}
		if len(batch.Data) == 0 {
			more = false
			break
		}
		for _, item := range batch.Data {
			if validObjectID(item.ID) != nil || sanitizeSingleLine(item.Name) == "" {
				continue
			}
			key := rowKey("space", "space-"+item.ID)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, item)
			if len(out) >= maxViewObjects {
				break
			}
		}
		more = batch.Pagination.HasMore
		if !more {
			break
		}
	}
	return out, more && len(out) < maxViewObjects && pages < maxCollectPages, nil
}

// collectSearch reads batches from offset 0 through offset so that Load more extends the results instead of
// replacing them, and reports whether Anytype has more matches that the cap still leaves room to show.
func (a *app) collectSearch(ctx context.Context, c *client, query string, offset int) ([]knowledgeObject, bool, error) {
	if err := validOffset(offset); err != nil {
		return nil, false, err
	}
	if c == nil {
		c, _, _ = a.deps()
	}
	var out []knowledgeObject
	seen := map[string]bool{}
	more := false
	pages := 0
	for pos := 0; pos <= offset && len(out) < maxViewObjects && pages < maxCollectPages; pos += 50 {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
		}
		pages++
		batch, err := c.search(ctx, query, pos)
		if err != nil {
			return nil, false, err
		}
		if len(batch.Data) == 0 {
			more = false
			break
		}
		for _, item := range batch.Data {
			if validObjectID(item.ID) != nil || validObjectID(item.SpaceID) != nil || sanitizeSingleLine(item.Name) == "" {
				continue
			}
			key := rowKey("object", "object-"+item.SpaceID+"-"+item.ID)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, item)
			if len(out) >= maxViewObjects {
				break
			}
		}
		more = batch.Pagination.HasMore
		if !more {
			break
		}
	}
	return out, more && len(out) < maxViewObjects && pages < maxCollectPages, nil
}

func (a *app) searchView(ctx context.Context, c *client, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	results, more, err := a.collectSearch(ctx, c, st.Query, st.Offset)
	a.recordFor(c, err)
	if err != nil {
		return nil, err
	}
	section := wire.Section{}
	seen := make(map[string]bool, len(results))
	for _, item := range results {
		cleanName := sanitizeSingleLine(item.Name)
		if validObjectID(item.ID) != nil || validObjectID(item.SpaceID) != nil || cleanName == "" {
			continue
		}
		key := rowKey("object", "object-"+item.SpaceID+"-"+item.ID)
		if seen[key] {
			continue
		}
		seen[key] = true
		subtitle := clipText(sanitizeSingleLine(item.Type.Name)+" · "+sanitizeSingleLine(item.Snippet), 1800)
		section.Items = append(section.Items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      key,
			Title:    clipText(cleanName, 1800),
			Subtitle: subtitle,
			Action:   &wire.Action{ID: "detail", Values: map[string]string{"id": item.ID, "space": item.SpaceID}},
		})
	}
	section.Title = fmt.Sprintf(t.objects, len(section.Items))
	if len(section.Items) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noObjects})
	}
	if more {
		section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
	}
	stateStr, err := encodeBoundedState(st)
	if err != nil {
		return nil, err
	}
	return &wire.View{Title: t.search, State: stateStr, Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}, Sections: []wire.Section{section, {Items: []wire.Component{{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "spaces"}}}}}}, nil
}

func (a *app) createView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	stateStr, err := encodeBoundedState(st)
	if err != nil {
		return nil, err
	}
	if st.Mode == "review-create" {
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("draft ID is required")
		}
		in := createArgs{SpaceID: st.SpaceID, TypeKey: st.TypeKey, Name: st.Name, Body: st.Body}
		if err := in.validate(); err != nil {
			return nil, err
		}
		items := []wire.Component{{Type: wire.ComponentText, Text: clipText(st.Name, 1800)}}
		items = append(items, textComponents(st.Body)...)
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "confirm-create", Confirm: t.create + "\n" + clipText(st.Name, 1800)}}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "create"}})
		return &wire.View{Title: t.review, State: stateStr, Sections: []wire.Section{{Title: t.create, Items: items}}}, nil
	}
	if err := validObjectID(st.SpaceID); err != nil {
		return nil, err
	}
	return &wire.View{Title: t.create, State: stateStr, Sections: []wire.Section{{Title: clipText(sanitizeSingleLine(st.SpaceName), 1800), Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "name", Label: t.name, Value: clipText(st.Name, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "body", Label: t.body, Value: clipText(st.Body, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "choice", Name: "type_key", Label: t.typeLabel, Value: selectedType(st.TypeKey), Choices: []wire.Choice{{Value: "page", Title: t.pageType}, {Value: "note", Title: t.noteType}}},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}}}}, nil
}

func detailView(r *ext.UIRequest, st pageState, item knowledgeObject) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	meta := clipText(sanitizeSingleLine(item.Type.Name)+" · "+sanitizeSingleLine(item.Snippet), 1800)
	items := []wire.Component{{Type: wire.ComponentText, Text: meta}, {Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}}}
	title := clipText(sanitizeSingleLine(item.Name), 1800)
	if title == "" {
		title = clipText(sanitizeSingleLine(st.ObjectID), 1800)
	}
	v := &wire.View{Title: title, State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.objects, Items: items}}}
	if text := sanitizeMultilineText(objectText(item)); text != "" {
		v.Sections = append(v.Sections, wire.Section{Title: t.body, Items: textComponents(clipText(text, 60000))})
	}
	return v
}

func selectedType(value string) string {
	if value == "note" {
		return "note"
	}
	return "page"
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

func rowKey(prefix, raw string) string {
	if len(raw) <= 128 && len([]rune(raw)) <= 128 {
		return raw
	}
	sum := sha256.Sum256([]byte(raw))
	return prefix + "-" + hex.EncodeToString(sum[:16])
}

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
