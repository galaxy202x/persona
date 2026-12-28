// Command direction-workspace runs the extension or a local management operation.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed persona-extension.json
var authorManifest []byte
var manifest = pluginkit.PackagedManifest(authorManifest)

func main() {
	if len(os.Args) == 1 {
		ext.Main(program())
		return
	}
	s := store(ext.Env().Data)
	out, err := s.run(os.Args[1:], os.Stdin)
	if err == nil {
		err = json.NewEncoder(os.Stdout).Encode(out)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func program() ext.Program {
	var spec struct{ ID, Version string }
	if err := json.Unmarshal(manifest, &spec); err != nil {
		panic(err)
	}
	a := &app{}
	return ext.Program{
		ID: spec.ID, Version: spec.Version, Manifest: manifest,
		Init: func(_ context.Context, i *ext.Init, _ *ext.Hub) (map[string]any, error) {
			if i == nil {
				return nil, &ext.Error{Code: "invalid", Message: "init parameters required"}
			}
			a.mu.Lock()
			a.store = store(i.Info().DataDir)
			a.locale = i.Hub.Locale
			a.mu.Unlock()
			return nil, nil
		},
		UI: map[string]ext.Page{"workspace": {Render: a.render}},
		Namespaces: map[string]ext.Handler{
			ext.MCPToolsNamespace: ext.Methods{
				"call": a.call, "describe": a.describe, "do": a.do,
				"experimental_project_context": a.projectContext,
			}.For(),
		},
	}
}

type proposal struct {
	access
	candidate
}

func decode(r io.Reader, v any) error {
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("expected one JSON object")
	}
	return nil
}

func (s store) run(args []string, in io.Reader) (any, error) {
	if len(args) == 1 && args[0] == "submit" {
		var p proposal
		if err := decode(in, &p); err != nil {
			return nil, err
		}
		return "submitted", s.update(p.Workspace, false, func(w *workspace) error { return w.submit(p.access, p.candidate) })
	}
	if len(args) == 2 && args[0] == "import" {
		return s.importPilot(args[1])
	}
	if len(args) != 2 {
		return nil, errors.New("use import DIR, submit, or OPERATION WORKSPACE_ID with JSON on stdin")
	}
	op, id := args[0], args[1]
	if op == "show" {
		return s.load(id)
	}
	var result any = "saved"
	err := s.update(id, op == "create", func(w *workspace) error {
		switch op {
		case "create":
			if w.Title != "" {
				return errors.New("workspace exists")
			}
			var r struct {
				Title string `json:"title"`
			}
			if err := decode(in, &r); err != nil {
				return err
			}
			if strings.TrimSpace(r.Title) == "" {
				return errors.New("title required")
			}
			w.Title = r.Title
		case "bind":
			var r struct {
				Project *string `json:"project_id"`
				Name    string  `json:"project_name"`
			}
			if err := decode(in, &r); err != nil {
				return err
			}
			if r.Project == nil {
				return errors.New("project_id required")
			}
			return w.bind(*r.Project, r.Name)
		case "current":
			var r struct {
				Text string `json:"text"`
			}
			if err := decode(in, &r); err != nil {
				return err
			}
			if strings.TrimSpace(r.Text) == "" {
				return errors.New("brief required")
			}
			w.Current = r.Text
		case "decision":
			var d decision
			if err := decode(in, &d); err != nil {
				return err
			}
			return w.record(d)
		case "artifact":
			var a artifact
			if err := decode(in, &a); err != nil {
				return err
			}
			return w.add(a)
		case "approve", "reject":
			var r struct{ Scope, ID string }
			if err := decode(in, &r); err != nil {
				return err
			}
			return w.review(r.Scope, r.ID, op == "approve")
		case "handoff", "publish":
			var r struct {
				selection
				Scope       string `json:"scope"`
				Project     string `json:"project_id"`
				Revision    int    `json:"binding_revision"`
				ShareWithKB bool   `json:"share_with_kb,omitempty"`
			}
			if err := decode(in, &r); err != nil {
				return err
			}
			if op == "handoff" && (r.ShareWithKB || r.Scope == "" || r.Project != "" || r.Revision != 0) ||
				op == "publish" && (r.Scope != "" || r.Project != w.Project || r.Revision != w.Revision) {
				return denied
			}
			var err error
			result, err = w.authorize(r.Scope, r.selection)
			if err == nil && r.ShareWithKB {
				b := w.publicationBinding()
				w.Projection.KB = &b
			}
			return err
		case "revoke":
			var r struct {
				Scope string `json:"scope"`
			}
			if err := decode(in, &r); err != nil {
				return err
			}
			if r.Scope == "" {
				return errors.New("scope required")
			}
			delete(w.Handoffs, r.Scope)
		case "unpublish":
			w.Projection = nil
		default:
			return errors.New("unknown operation")
		}
		return nil
	})
	return result, err
}
