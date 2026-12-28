package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxViewRecords  = 250
	maxDraftIDBytes = maxRequestIDBytes - len("ui-create:")
)

func boundedKey(prefix, raw string) string {
	key := prefix + raw
	if len(key) <= 128 {
		return key
	}
	sum := sha256.Sum256([]byte(raw))
	return prefix + hex.EncodeToString(sum[:])
}

func fileTitle(displayName, relPath string) string {
	if s := sanitizeSingleLine(displayName); s != "" {
		return s
	}
	if base := sanitizeSingleLine(path.Base(relPath)); base != "" && base != "." && base != "/" {
		return base
	}
	if s := sanitizeSingleLine(relPath); s != "" {
		return s
	}
	return "File"
}

type pageState struct {
	Mode    string `json:"m,omitempty"`
	Query   string `json:"q,omitempty"`
	Path    string `json:"p,omitempty"`
	DraftID string `json:"d,omitempty"`
	Text    string `json:"t,omitempty"`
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

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil || len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if r.State != "" {
		if err := decodeStrictObject([]byte(r.State), wire.StateMost, &st, "m", "q", "p", "d", "t"); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if len(st.Mode) > 30 || len(st.Path) > 500 || !utf8.ValidString(st.Path) || len(st.Text) > 10000 || !utf8.ValidString(st.Text) {
		return pageState{}, errors.New("invalid page state")
	}
	switch st.Mode {
	case "", "detail", "create", "review-create":
	default:
		return pageState{}, errors.New("invalid page state")
	}
	if st.Query != "" {
		if _, err := validQuery(st.Query); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if st.DraftID != "" {
		if err := validDraftID(st.DraftID); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if st.Path != "" {
		for _, rn := range st.Path {
			if hasUnsafeInlineChar(rn) {
				return pageState{}, errors.New("invalid page state")
			}
		}
		if (st.Mode == "detail" || st.Mode == "review-create") && !validRemotePath(st.Path) {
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
		rawQ := r.Values["q"]
		if !utf8.ValidString(rawQ) {
			return nil, errors.New("filename search must be valid UTF-8")
		}
		for _, rn := range rawQ {
			if rn == '%' || hasUnsafeInlineChar(rn) {
				return nil, errors.New("filename search must be at most 100 characters without wildcards")
			}
		}
		st = pageState{Mode: "", Query: clipText(strings.TrimSpace(rawQ), maxQueryChars)}
	case "detail":
		if !validRemotePath(r.Values["path"]) {
			return nil, errors.New("invalid file path")
		}
		st = pageState{Mode: "detail", Query: st.Query, Path: r.Values["path"]}
	case "back":
		st = pageState{Query: st.Query}
	case "create":
		if st.Mode == "review-create" && validDraftID(st.DraftID) == nil {
			st = pageState{Mode: "create", DraftID: st.DraftID, Path: st.Path, Text: st.Text}
		} else {
			st = pageState{Mode: "create", DraftID: randomID()}
		}
	case "review-create":
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("a valid reviewed note draft is required")
		}
		in := createArgs{Path: strings.TrimSpace(r.Values["path"]), Text: strings.TrimSpace(r.Values["text"])}
		if err := in.validate(); err != nil || len(in.Text) > 10000 {
			return nil, errors.New("the Web note must have a new .md path and at most 10000 UTF-8 bytes")
		}
		st = pageState{Mode: "review-create", DraftID: st.DraftID, Path: in.Path, Text: in.Text}
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("note draft exceeds page state limit; use the nextcloud_create_note action")
		}
	case "confirm-create":
		in := createArgs{Path: st.Path, Text: st.Text}
		if err := in.validate(); err != nil || st.Mode != "review-create" || validDraftID(st.DraftID) != nil || len(st.Text) > 10000 {
			return nil, errors.New("a valid reviewed note draft is required")
		}
		raw, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, "ui-create:"+st.DraftID, "nextcloud_create_note", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: clipText(out.Text, wire.StringMost), Pop: true}, nil
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, err
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if r == nil {
		return nil, errors.New("invalid page request")
	}
	t := textsFor(r.Locale)
	cl, _, _ := a.snapshot()
	if cl == nil || cl.base == "" || cl.username == "" || cl.password == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	if st.Mode == "create" || st.Mode == "review-create" {
		if st.Mode == "create" && st.DraftID == "" {
			st.DraftID = randomID()
		}
		if st.Mode == "review-create" {
			if err := (createArgs{Path: st.Path, Text: st.Text}).validate(); err != nil || validDraftID(st.DraftID) != nil || len(st.Text) > 10000 {
				return nil, errors.New("a valid reviewed note draft is required")
			}
		}
		clean := pageState{Mode: st.Mode, DraftID: st.DraftID, Path: st.Path, Text: st.Text}
		if len(ext.EncodeState(clean)) > wire.StateMost {
			return nil, errors.New("note draft exceeds page state limit; use the nextcloud_create_note action")
		}
		return createView(r, clean), nil
	}
	if st.Mode == "detail" {
		if !validRemotePath(st.Path) {
			return nil, errors.New("invalid file path")
		}
		item, text, err := cl.file(ctx, cl.username, st.Path)
		a.noteOutcome(cl, err)
		if err != nil {
			return nil, err
		}
		clean := pageState{Mode: "detail", Query: st.Query, Path: st.Path}
		return detailView(r, clean, item, text), nil
	}
	if st.Mode != "" {
		return nil, errors.New("invalid file view")
	}
	clean := pageState{Query: st.Query}
	v := &wire.View{Title: t.files, State: ext.EncodeState(clean), Search: &wire.Search{Placeholder: t.search, Value: clean.Query, Action: wire.Action{ID: "search"}}}
	section := wire.Section{Title: t.files}
	if clean.Query == "" {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.searchHint})
	} else {
		items, err := cl.search(ctx, cl.username, clean.Query)
		a.noteOutcome(cl, err)
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		prefix := "/remote.php/dav/files/" + cl.username + "/"
		for _, item := range items {
			if item.Href == "" || seen[item.Href] {
				continue
			}
			seen[item.Href] = true
			relPath := strings.TrimPrefix(item.Href, prefix)
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentRow, Key: boundedKey("file-", item.Href), Title: clipText(fileTitle(item.DisplayName, relPath), 1800), Subtitle: fileMetadata(item), Action: &wire.Action{ID: "detail", Values: map[string]string{"path": relPath}}})
			if len(section.Items) >= maxViewRecords {
				break
			}
		}
		if len(section.Items) == 0 {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noFiles})
		}
	}
	v.Sections = []wire.Section{section, {Items: []wire.Component{{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "create", Push: &wire.Push{Title: t.create, State: ext.EncodeState(pageState{Mode: "create", DraftID: randomID()})}}}}}}
	return v, nil
}

func createView(r *ext.UIRequest, st pageState) *wire.View {
	t := textsFor(r.Locale)
	if st.Mode == "review-create" {
		items := []wire.Component{{Type: wire.ComponentText, Text: clipText(st.Path, 1800)}, {Type: wire.ComponentText, Text: t.noOverwrite}}
		items = append(items, textComponents(st.Text)...)
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "confirm-create", Confirm: clipText(t.create+"\n"+st.Path+"\n"+t.noOverwrite, wire.StringMost)}}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "create"}})
		return &wire.View{Title: t.review, State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.create, Items: items}}}
	}
	return &wire.View{Title: t.create, State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.noOverwrite, Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "path", Label: t.path, Value: clipText(st.Path, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "text", Label: t.text, Value: clipText(st.Text, wire.StringMost)},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}}}}
}

func fileMetadata(item fileEntry) string {
	var parts []string
	if kind := sanitizeSingleLine(item.ContentType); kind != "" {
		parts = append(parts, kind)
	}
	parts = append(parts, fileSize(item.ContentLength))
	if modified := sanitizeSingleLine(item.LastModified); modified != "" {
		parts = append(parts, modified)
	}
	return clipText(strings.Join(parts, " · "), 1800)
}

func fileSize(n int64) string {
	if n < 0 {
		n = 0
	}
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := [...]string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	size := float64(n) / 1024
	i := 0
	// Promote a rounded 1024 to the next unit.
	for math.Round(size*10) >= 10240 {
		size /= 1024
		i++
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", size), ".0") + " " + units[i]
}

func detailView(r *ext.UIRequest, st pageState, item fileEntry, text []byte) *wire.View {
	t := textsFor(r.Locale)
	v := &wire.View{Title: clipText(fileTitle(item.DisplayName, st.Path), 1800), State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.files, Items: []wire.Component{
		{Type: wire.ComponentText, Text: fileMetadata(item)},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}}}}
	v.Sections = append(v.Sections, wire.Section{Title: t.text, Items: textComponents(clipText(sanitizeMultilineText(string(text)), 40000))})
	return v
}

func textComponents(text string) []wire.Component {
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 1800)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
			if len(out) >= 200 {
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
