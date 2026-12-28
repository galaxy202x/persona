package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

var validID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,95}$`)
var denied = errors.New("invalid or revoked workspace grant")

type binding struct {
	Project  string `json:"project_id"`
	Name     string `json:"project_name,omitempty"`
	Revision int    `json:"binding_revision"`
}

type decision struct {
	ID         string `json:"id"`
	Text       string `json:"text"`
	Status     string `json:"status"`
	Reason     string `json:"reason"`
	Supersedes string `json:"supersedes_id,omitempty"`
}

type artifact struct {
	ID      string `json:"id"`
	Summary string `json:"summary"`
	Source  string `json:"source"`
	Status  string `json:"status"`
	Date    string `json:"date"`
	Public  bool   `json:"public,omitempty"`
}

type candidate struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Text   string `json:"text"`
	Reason string `json:"reason,omitempty"`
	Source string `json:"source,omitempty"`
	Date   string `json:"date,omitempty"`
}

type submission struct {
	candidate
	Scope string `json:"scope"`
}

type selection struct {
	Brief     string   `json:"brief"`
	Decisions []string `json:"decision_ids,omitempty"`
	Artifacts []string `json:"artifact_ids,omitempty"`
}

type grant struct {
	selection
	Digest string              `json:"digest"`
	KB     *publicationBinding `json:"kb,omitempty"`
}

type workspace struct {
	ID    string `json:"workspace_id"`
	Title string `json:"title"`
	binding
	Current    string           `json:"current"`
	Decisions  []decision       `json:"decisions"`
	Index      []artifact       `json:"index"`
	Candidates []submission     `json:"candidates"`
	Handoffs   map[string]grant `json:"handoffs,omitempty"`
	Projection *grant           `json:"projection,omitempty"`
	Imported   string           `json:"import_digest,omitempty"`
}

func (w *workspace) bind(project, name string) error {
	if project == "" && name != "" || project != "" && strings.TrimSpace(project) == "" {
		return errors.New("invalid project")
	}
	if w.Project != project || w.Name != name {
		w.binding = binding{project, name, w.Revision + 1}
		w.Projection = nil
	}
	return nil
}

func (w *workspace) find(id string) *decision {
	for i := range w.Decisions {
		if w.Decisions[i].ID == id {
			return &w.Decisions[i]
		}
	}
	return nil
}

// record changes a proposal's status only when its contents match. A replacement
// retires its predecessor atomically when the replacement is confirmed.
func (w *workspace) record(d decision) error {
	if !validID.MatchString(d.ID) || strings.TrimSpace(d.Text) == "" || strings.TrimSpace(d.Reason) == "" ||
		(d.Status != "confirmed" && d.Status != "proposed" && d.Status != "withdrawn") {
		return errors.New("invalid decision")
	}
	old := w.find(d.ID)
	if old != nil {
		expected := d
		expected.Status = "proposed"
		if *old != expected || d.Status == "proposed" {
			return errors.New("cannot overwrite decision")
		}
	} else if d.Status == "withdrawn" {
		return errors.New("only a proposal can be withdrawn")
	}
	if d.Supersedes != "" && d.Status != "withdrawn" {
		prior := w.find(d.Supersedes)
		if prior == nil || prior.Status != "confirmed" {
			return errors.New("replacement requires an active decision")
		}
		if d.Status == "confirmed" {
			prior.Status = "superseded"
		}
	}
	if old != nil {
		*old = d
	} else {
		w.Decisions = append(w.Decisions, d)
	}
	return nil
}

func (w *workspace) add(a artifact) error {
	if !validID.MatchString(a.ID) || strings.TrimSpace(a.Summary) == "" || strings.TrimSpace(a.Source) == "" || strings.TrimSpace(a.Status) == "" {
		return errors.New("invalid artifact")
	}
	if _, err := time.Parse(time.DateOnly, a.Date); err != nil {
		return errors.New("use YYYY-MM-DD for the artifact date")
	}
	for _, item := range w.Index {
		if item.ID == a.ID {
			return errors.New("duplicate artifact")
		}
	}
	w.Index = append(w.Index, a)
	return nil
}

func digest(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

type access struct {
	Workspace string `json:"workspace_id"`
	Scope     string `json:"scope,omitempty"`
	Project   string `json:"project_id,omitempty"`
	Revision  int    `json:"binding_revision,omitempty"`
	Code      string `json:"grant"`
}

func (w *workspace) authorize(scope string, s selection) (access, error) {
	project := scope == ""
	if project && w.Project == "" || !project && !validID.MatchString(scope) || strings.TrimSpace(s.Brief) == "" {
		return access{}, errors.New("a brief and a bound project or worker scope are required")
	}
	for _, id := range s.Decisions {
		if d := w.find(id); d == nil || d.Status != "confirmed" {
			return access{}, errors.New("select only confirmed decisions")
		}
	}
	for _, id := range s.Artifacts {
		if !slices.ContainsFunc(w.Index, func(a artifact) bool { return a.ID == id && (!project || a.Public) }) {
			return access{}, errors.New("artifact unavailable for this audience")
		}
	}
	key := access{Workspace: w.ID, Scope: scope, Code: rand.Text()}
	g := grant{selection: s, Digest: digest(key.Code)}
	if project {
		key.Project, key.Revision = w.Project, w.Revision
		w.Projection = &g
	} else {
		if w.Handoffs == nil {
			w.Handoffs = map[string]grant{}
		}
		w.Handoffs[scope] = g
	}
	return key, nil
}

func digestMatches(code, want string) bool {
	if code == "" || want == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(digest(code)), []byte(want)) == 1
}

func (w *workspace) allowed(k access, project bool) (selection, error) {
	if k.Workspace != w.ID || k.Code == "" {
		return selection{}, denied
	}
	if project {
		if k.Scope != "" || w.Projection == nil || k.Project == "" || k.Project != w.Project || k.Revision != w.Revision || !digestMatches(k.Code, w.Projection.Digest) {
			return selection{}, denied
		}
		return w.Projection.selection, nil
	}
	g, ok := w.Handoffs[k.Scope]
	if !ok || k.Project != "" || k.Revision != 0 || !digestMatches(k.Code, g.Digest) {
		return selection{}, denied
	}
	return g.selection, nil
}

// brief is an allowlist. Local paths, original files and the working draft
// never cross this boundary, even if a new field is added to workspace.
type brief struct {
	Workspace string     `json:"workspace_id"`
	Scope     string     `json:"scope,omitempty"`
	Project   string     `json:"project_id,omitempty"`
	Revision  int        `json:"binding_revision,omitempty"`
	Brief     string     `json:"brief"`
	Decisions []decision `json:"decisions"`
	Artifacts []string   `json:"artifacts"`
}

func (w *workspace) read(k access, project bool) (brief, error) {
	s, err := w.allowed(k, project)
	if err != nil {
		return brief{}, err
	}
	return w.selectedBrief(k, s, project), nil
}

func (w *workspace) selectedBrief(k access, s selection, project bool) brief {
	out := brief{w.ID, k.Scope, k.Project, k.Revision, s.Brief, []decision{}, []string{}}
	for _, d := range w.Decisions {
		if d.Status == "confirmed" && slices.Contains(s.Decisions, d.ID) {
			out.Decisions = append(out.Decisions, d)
		}
	}
	for _, a := range w.Index {
		if (!project || a.Public) && slices.Contains(s.Artifacts, a.ID) {
			out.Artifacts = append(out.Artifacts, a.Summary)
		}
	}
	return out
}

func (w *workspace) submit(k access, c candidate) error {
	if _, err := w.allowed(k, false); err != nil {
		return err
	}
	if !validID.MatchString(c.ID) || strings.TrimSpace(c.Text) == "" {
		return errors.New("invalid candidate")
	}
	switch c.Kind {
	case "draft":
	case "decision":
		if strings.TrimSpace(c.Reason) == "" {
			return errors.New("decision needs a reason")
		}
	case "artifact":
		if _, err := time.Parse(time.DateOnly, c.Date); err != nil || strings.TrimSpace(c.Source) == "" {
			return errors.New("artifact needs a source and date")
		}
	default:
		return errors.New("invalid candidate kind")
	}
	for _, v := range w.Candidates {
		if v.ID == c.ID && v.Scope == k.Scope {
			return errors.New("duplicate candidate")
		}
	}
	w.Candidates = append(w.Candidates, submission{c, k.Scope})
	return nil
}

func (w *workspace) review(scope, id string, approve bool) error {
	for i, c := range w.Candidates {
		if c.Scope != scope || c.ID != id {
			continue
		}
		if approve {
			switch c.Kind {
			case "draft":
				w.Current = c.Text
			case "decision":
				if err := w.record(decision{ID: id, Text: c.Text, Reason: c.Reason, Status: "confirmed"}); err != nil {
					return err
				}
			case "artifact":
				if err := w.add(artifact{ID: id, Summary: c.Text, Source: c.Source, Date: c.Date, Status: "accepted"}); err != nil {
					return err
				}
			default:
				return errors.New("unknown candidate kind")
			}
		}
		w.Candidates = slices.Delete(w.Candidates, i, i+1)
		return nil
	}
	return errors.New("candidate not found")
}
