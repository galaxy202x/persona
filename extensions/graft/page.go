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

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pageState struct {
	Owner   string `json:"o,omitempty"`
	Repo    string `json:"r,omitempty"`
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

func readState(r *ext.UIRequest) (pageState, error) {
	var st pageState
	if err := r.DecodeState(&st); err != nil || !validMode(st.Mode) || st.PRID < 0 ||
		len(st.Owner) > 128 || len(st.Repo) > 128 || len(st.DraftID) > 64 || len([]rune(st.Body)) > maxCommentChars {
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
		st.Owner, st.Repo, st.PRID, st.Mode = owner, repo, 0, "list"
	case "detail":
		id, err := strconv.ParseInt(r.Values["id"], 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid PR number")
		}
		st.PRID, st.Mode = id, "detail"
	case "back":
		st.Mode, st.PRID = "list", 0
	case "comment":
		if st.Mode == "review-comment" {
			st.Mode = "comment"
		} else {
			st.Mode, st.DraftID, st.Body = "comment", randomID(), ""
		}
	case "review-comment":
		if err := validComment(r.Values["body"]); err != nil {
			return nil, err
		}
		if len([]rune(r.Values["body"])) > wire.StringMost {
			return nil, fmt.Errorf("comment draft in UI must be at most %d characters", wire.StringMost)
		}
		st.Body, st.Mode = r.Values["body"], "review-comment"
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("comment draft exceeds page state limit")
		}
	case "confirm-comment":
		if strings.TrimSpace(st.DraftID) == "" {
			return nil, errors.New("missing draft ID")
		}
		raw, _ := json.Marshal(commentArgs{Owner: st.Owner, Repo: st.Repo, Number: st.PRID, Body: st.Body})
		out, err := a.doAction(ctx, "ui-comment:"+st.DraftID, "graft_comment", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out["text"].(string), Pop: true}, nil
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, err
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	if a.client.base == "" || a.client.token == "" {
		return &wire.View{
			Title:    t.title,
			Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}},
		}, nil
	}
	switch st.Mode {
	case "detail", "comment", "review-comment":
		if st.PRID <= 0 || validRepo(st.Owner, st.Repo) != nil {
			return nil, errors.New("repository and PR number are required")
		}
		if st.Mode == "comment" {
			return commentView(r, st), nil
		}
		if st.Mode == "review-comment" {
			return reviewCommentView(r, st)
		}
		item, err := a.client.pullRequest(ctx, st.Owner, st.Repo, st.PRID)
		a.record(err)
		if err != nil {
			return nil, err
		}
		comments, err := a.client.comments(ctx, st.Owner, st.Repo, st.PRID)
		if err != nil {
			return nil, err
		}
		st.DraftID = randomID()
		return detailView(r, st, item, comments), nil
	}
	if st.Mode != "" && st.Mode != "list" {
		return nil, errors.New("invalid radar view")
	}
	if st.Owner == "" && st.Repo == "" {
		return &wire.View{
			Title:    t.title,
			State:    ext.EncodeState(st),
			Search:   &wire.Search{Placeholder: "owner/repo", Value: "", Action: wire.Action{ID: "scope"}},
			Sections: []wire.Section{{Title: t.open, Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.chooseRepo}}}},
		}, nil
	}
	items, err := a.client.pullRequests(ctx, st.Owner, st.Repo, "open")
	a.record(err)
	if err != nil {
		return nil, err
	}
	radar, radarErr := a.client.radar(ctx, st.Owner, st.Repo)
	return listView(r, st, items, radar, radarErr == nil), nil
}

const (
	// maxViewItems keeps every view comfortably under the Hub's 300-component limit.
	maxViewItems    = 240
	maxRadarRows    = 20
	maxOpenPRRows   = 180
	maxCommentItems = 140
)

func listView(r *ext.UIRequest, st pageState, items []pullRequest, radar radarReport, hasRadar bool) *wire.View {
	t := textsFor(r.Locale)
	v := &wire.View{
		Title:  t.title,
		State:  ext.EncodeState(st),
		Search: &wire.Search{Placeholder: "owner/repo", Value: st.Owner + "/" + st.Repo, Action: wire.Action{ID: "scope"}},
	}
	if hasRadar {
		var rItems []wire.Component
		rItems = append(rItems, wire.Component{
			Type: wire.ComponentText,
			Text: clipText(fmt.Sprintf("%s: %d · %s: %d · %s: %d",
				t.activeChanges, radar.ActiveChanges, t.overlaps, len(radar.PairOverlaps),
				t.hotspots, len(radar.HotspotContention)), 1800),
		})
		for i, p := range radar.PairOverlaps {
			if i >= maxRadarRows {
				break
			}
			tag := t.overlapTag
			if p.MergeConflict {
				tag = t.conflictTag
			}
			rItems = append(rItems, wire.Component{
				Type:  wire.ComponentText,
				Text:  clipText(fmt.Sprintf("#%d ↔ #%d [%s] %s", p.ChangeA, p.ChangeB, tag, strings.Join(p.SharedPaths, ", ")), 1800),
				Style: wire.TextStyleSecondary,
			})
		}
		if len(radar.PairOverlaps) == 0 {
			rItems = append(rItems, wire.Component{Type: wire.ComponentText, Text: t.noOverlaps, Style: wire.TextStyleSecondary})
		}
		v.Sections = append(v.Sections, wire.Section{Title: t.radar, Items: rItems})
	}

	section := wire.Section{Title: t.open}
	seen := map[int64]bool{}
	for _, item := range items {
		num := int64(item.Number)
		if num <= 0 || strings.TrimSpace(item.Title) == "" || seen[num] {
			continue
		}
		seen[num] = true
		if len(section.Items) >= maxOpenPRRows {
			break
		}
		sub := fmt.Sprintf("%s · %s · %s · %s", item.Mergeable, gateLabel(item.DeliveryGate), item.Author, item.HeadRef)
		section.Items = append(section.Items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "pr-" + strconv.FormatInt(num, 10),
			Title:    fmt.Sprintf("#%d %s", num, clipText(item.Title, 1800)),
			Subtitle: clipText(sub, 1800),
			Action:   &wire.Action{ID: "detail", Values: map[string]string{"id": strconv.FormatInt(num, 10)}},
		})
	}
	if len(section.Items) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noPRs})
	}
	v.Sections = append(v.Sections, section)
	return v
}

func detailView(r *ext.UIRequest, st pageState, item pullRequest, comments []comment) *wire.View {
	t := textsFor(r.Locale)
	var items []wire.Component
	if title := clipText(strings.TrimSpace(item.Title), 1800); title != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: title})
	}
	items = append(items, wire.Component{
		Type: wire.ComponentText,
		Text: clipText(fmt.Sprintf("%s: %s · %s → %s", t.author, item.Author, item.HeadRef, item.BaseRef), 1800),
	})
	items = append(items, wire.Component{
		Type: wire.ComponentText,
		Text: clipText(fmt.Sprintf("%s: %s · %s: %s", t.mergeable, item.Mergeable, t.gate, gateLabel(item.DeliveryGate)), 1800),
	})
	if item.MergeProof != nil {
		items = append(items, wire.Component{
			Type:  wire.ComponentText,
			Text:  clipText(fmt.Sprintf("%s: base=%s head=%s tree=%s", t.proof, shortOID(item.MergeProof.BaseOID), shortOID(item.MergeProof.HeadOID), shortOID(item.MergeProof.MergeTreeOID)), 1800),
			Style: wire.TextStyleSecondary,
		})
	}
	if len(item.BlastModules) > 0 {
		items = append(items, wire.Component{
			Type:  wire.ComponentText,
			Text:  clipText(t.blastModules+": "+strings.Join(item.BlastModules, ", "), 1800),
			Style: wire.TextStyleSecondary,
		})
	}
	if len(item.HotspotHits) > 0 {
		items = append(items, wire.Component{
			Type:  wire.ComponentText,
			Text:  clipText(t.hotspots+": "+strings.Join(item.HotspotHits, ", "), 1800),
			Style: wire.TextStyleSecondary,
		})
	}
	if link := safePRLink(item.CanonicalURL); link != "" {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.openPR, URL: link})
	}
	items = append(items,
		wire.Component{
			Type:  wire.ComponentButton,
			Title: t.comment,
			Action: &wire.Action{
				ID: "comment",
				Push: &wire.Push{
					Title: t.comment,
					State: ext.EncodeState(pageState{Owner: st.Owner, Repo: st.Repo, PRID: st.PRID, Mode: "comment", DraftID: randomID()}),
				},
			},
		},
		wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	)

	v := &wire.View{
		Title:    fmt.Sprintf("PR #%d", int64(item.Number)),
		State:    ext.EncodeState(st),
		Sections: []wire.Section{{Title: t.summary, Items: items}},
	}
	budget := min(maxCommentItems, maxViewItems-viewItemCount(v))
	cSection := wire.Section{Title: t.comments}
	for _, c := range comments {
		if strings.TrimSpace(c.Body) == "" {
			continue
		}
		cSection.Items = append(cSection.Items, wire.Component{
			Type:  wire.ComponentText,
			Text:  clipText(c.Author.display(), 1800),
			Style: wire.TextStyleSecondary,
		})
		cSection.Items = append(cSection.Items, textComponents(clipText(c.Body, 12000))...)
	}
	cSection.Items = capComponents(cSection.Items, budget)
	if len(cSection.Items) == 0 {
		cSection.Items = append(cSection.Items, wire.Component{Type: wire.ComponentText, Text: t.noComments, Style: wire.TextStyleSecondary})
	}
	v.Sections = append(v.Sections, cSection)
	return v
}

func commentView(r *ext.UIRequest, st pageState) *wire.View {
	t := textsFor(r.Locale)
	return &wire.View{
		Title: t.comment,
		State: ext.EncodeState(st),
		Sections: []wire.Section{{Items: []wire.Component{
			{Type: wire.ComponentField, Kind: "text", Name: "body", Label: t.body, Value: clipText(st.Body, wire.StringMost)},
			{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-comment", Submit: true}},
			{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
		}}},
	}
}

func reviewCommentView(r *ext.UIRequest, st pageState) (*wire.View, error) {
	if err := validComment(st.Body); err != nil {
		return nil, err
	}
	t := textsFor(r.Locale)
	items := textComponents(st.Body)
	items = append(items,
		wire.Component{
			Type:   wire.ComponentButton,
			Title:  t.save,
			Action: &wire.Action{ID: "confirm-comment", Confirm: clipText(t.save+"\n"+fmt.Sprintf("PR #%d", st.PRID), wire.StringMost)},
		},
		wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "comment"}},
	)
	return &wire.View{
		Title:    t.review,
		State:    ext.EncodeState(st),
		Sections: []wire.Section{{Title: t.review, Items: items}},
	}, nil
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
			if len(out) >= 120 {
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
