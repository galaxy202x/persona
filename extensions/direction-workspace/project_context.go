package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

// validProjectID matches the Hub's canonical KB project slug grammar so one
// invalid binding cannot make the host reject every published workspace.
func validProjectID(raw string) bool {
	if len(raw) == 0 || len(raw) > 120 || !utf8.ValidString(raw) {
		return false
	}
	if raw[0] == '.' || raw[0] == '_' || raw[len(raw)-1] == '.' || raw[len(raw)-1] == '_' {
		return false
	}
	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			continue
		}
		switch r {
		case '.', '_', '@', '+', '-':
		default:
			return false
		}
	}
	return true
}

type publicationBinding struct {
	Workspace string `json:"workspace_id"`
	Project   string `json:"project_id"`
	Revision  int    `json:"binding_revision"`
}

func (w *workspace) publicationBinding() publicationBinding {
	return publicationBinding{w.ID, w.Project, w.Revision}
}

type publication struct {
	Binding    publicationBinding  `json:"binding"`
	Published  publicationBinding  `json:"published"`
	Authorized bool                `json:"authorized"`
	Brief      string              `json:"brief"`
	Decisions  []publishedDecision `json:"decisions,omitempty"`
	Artifacts  []publishedArtifact `json:"artifacts,omitempty"`
}

type publishedDecision struct {
	Text   string `json:"text"`
	Status string `json:"status"`
}

type publishedArtifact struct {
	Summary string `json:"summary"`
	Public  bool   `json:"public"`
}

// projectContext is a host-only read. Ordinary MCP reads still require a bearer
// grant. A missing KB stamp (including all older grants) never opts a project in.
func (a *app) projectContext(ctx context.Context, raw json.RawMessage) (any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	s, _ := a.snapshot()
	if ext.Contribution(raw) != projectionTool || s == "" {
		return nil, refused
	}
	entries, err := os.ReadDir(filepath.Join(string(s), "directions"))
	if errors.Is(err, os.ErrNotExist) {
		return []publication{}, nil
	}
	if err != nil {
		return nil, refused
	}
	rows := []publication{}
	for _, e := range entries {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !e.IsDir() || !validID.MatchString(e.Name()) {
			continue
		}
		w, err := s.load(e.Name())
		g := w.Projection
		if err != nil || g == nil || g.Digest == "" || g.KB == nil || *g.KB != w.publicationBinding() || w.Project == "" || !validProjectID(w.Project) || w.Revision <= 0 {
			continue
		}
		view := w.selectedBrief(access{Project: w.Project, Revision: w.Revision}, g.selection, true)
		row := publication{Binding: w.publicationBinding(), Published: *g.KB, Authorized: true, Brief: view.Brief}
		for _, d := range view.Decisions {
			row.Decisions = append(row.Decisions, publishedDecision{d.Text, d.Status})
		}
		for _, summary := range view.Artifacts {
			row.Artifacts = append(row.Artifacts, publishedArtifact{summary, true})
		}
		rows = append(rows, row)
	}
	return rows, nil
}
