package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type app struct {
	mu     sync.RWMutex
	store  store
	locale string
}

func (a *app) snapshot() (store, string) {
	a.mu.RLock()
	s, loc := a.store, a.locale
	a.mu.RUnlock()
	return s, loc
}

func clipRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if runes := []rune(s); len(runes) > max {
		if max == 1 {
			return "…"
		}
		return string(runes[:max-1]) + "…"
	}
	return s
}

const (
	handoffTool    = "directionworkspace_handoff_brief"
	projectionTool = "directionworkspace_project_projection"
	candidateTool  = "directionworkspace_submit_candidate"
)

var refused = &ext.Error{Code: "invalid", Message: "Check the workspace grant, scope and input fields."}

func (a *app) call(_ context.Context, raw json.RawMessage) (any, error) {
	var p wire.MCPToolCallParams
	if json.Unmarshal(raw, &p) != nil {
		return nil, refused
	}
	if p.Contribution != handoffTool && p.Contribution != projectionTool {
		return nil, ext.NoContribution(string(p.Contribution))
	}
	var k access
	if decode(bytes.NewReader(p.Args), &k) != nil {
		return nil, refused
	}
	s, _ := a.snapshot()
	w, err := s.load(k.Workspace)
	if err != nil {
		return nil, refused
	}
	view, err := w.read(k, p.Contribution == projectionTool)
	if err != nil {
		return nil, refused
	}
	b, err := json.Marshal(view)
	if err != nil {
		return nil, refused
	}
	return wire.MCPToolCallResult{Text: string(b)}, nil
}

func parseCandidate(name wire.MCPToolName, raw wire.MCPToolArguments) (proposal, error) {
	var p proposal
	if name != candidateTool {
		return p, ext.NoContribution(string(name))
	}
	if decode(bytes.NewReader(raw), &p) != nil {
		return p, refused
	}
	return p, nil
}

func (a *app) describe(_ context.Context, raw json.RawMessage) (any, error) {
	var params wire.MCPToolCallParams
	if json.Unmarshal(raw, &params) != nil {
		return nil, refused
	}
	p, err := parseCandidate(params.Contribution, params.Args)
	if err != nil {
		return nil, err
	}
	// Validate on a detached copy. Only do can commit a candidate.
	s, loc := a.snapshot()
	w, err := s.load(p.Workspace)
	if err != nil || w.submit(p.access, p.candidate) != nil {
		return nil, refused
	}
	summary := fmt.Sprintf(wordsFor(loc).submit, w.Title, p.Scope, p.Text)
	if utf8.RuneCountInString(summary) > 2000 {
		return nil, refused
	}
	return wire.MCPToolDescribeResult{Summary: summary}, nil
}

func (a *app) do(_ context.Context, raw json.RawMessage) (any, error) {
	var params wire.MCPToolDoParams
	if json.Unmarshal(raw, &params) != nil || strings.TrimSpace(string(params.RequestID)) == "" {
		return nil, refused
	}
	p, err := parseCandidate(params.Contribution, params.Args)
	if err != nil {
		return nil, err
	}
	s, _ := a.snapshot()
	err = s.update(p.Workspace, false, func(w *workspace) error { return w.submit(p.access, p.candidate) })
	if err != nil {
		return nil, refused
	}
	return wire.MCPToolCallResult{Text: "Candidate submitted for review."}, nil
}

type words struct{ title, empty, current, decision, file, pending, submit, failed string }

func wordsFor(locale string) words {
	loc := strings.ToLower(strings.TrimSpace(locale))
	switch {
	case loc == "", strings.HasPrefix(loc, "zh"):
		return words{"方向工作台", "尚无方向。创建或导入方向后，可在这里查看进展。", "当前简报", "已确认", "最新产物", "待审建议 %d 条", "向「%s」提交建议（%s），供审阅。正式简报保持不变。\n%s", "无法读取工作台，请检查存储后重试。"}
	case strings.HasPrefix(loc, "ja"):
		return words{"方針ワークスペース", "方針を作成または読み込むと、ここで進捗を確認できます。", "現在の概要", "確定済み", "最新の成果物", "確認待ちの提案 %d 件", "「%s」に提案（%s）を提出します。正式な概要は変わりません。\n%s", "データを読み込めません。保存先を確認して再試行してください。"}
	default:
		return words{"Direction workspace", "Create or import a direction to see its progress here.", "Current brief", "Confirmed", "Latest artifact", "Pending suggestions · %d", "Submit a suggestion to %s (%s) for review. The current brief will stay unchanged.\n%s", "Cannot read the workspace. Check storage and try again."}
	}
}

func (a *app) render(_ context.Context, r *ext.UIRequest) (*wire.View, error) {
	s, defaultLocale := a.snapshot()
	locale := defaultLocale
	if r != nil && strings.TrimSpace(r.Locale) != "" {
		locale = r.Locale
	}
	l := wordsFor(locale)
	v := &wire.View{Title: l.title, NoCache: true}
	if s == "" {
		return nil, &ext.Error{Code: "unavailable", Message: l.failed}
	}
	entries, err := os.ReadDir(filepath.Join(string(s), "directions"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, &ext.Error{Code: "unavailable", Message: l.failed}
	}
	totalItems := 0
	for _, e := range entries {
		if !e.IsDir() || !validID.MatchString(e.Name()) {
			continue
		}
		w, err := s.load(e.Name())
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, &ext.Error{Code: "unavailable", Message: l.failed}
		}
		section := wire.Section{Title: clipRunes(w.Title, 200)}
		add := func(text string) {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipRunes(text, 600)})
		}
		if w.Current != "" {
			add(l.current + " · " + w.Current)
		}
		for i := len(w.Decisions) - 1; i >= 0; i-- {
			if d := w.Decisions[i]; d.Status == "confirmed" {
				add(l.decision + " · " + d.Text + " — " + d.Reason)
				break
			}
		}
		var latest artifact
		for _, item := range w.Index {
			if item.Date >= latest.Date {
				latest = item
			}
		}
		if latest.ID != "" {
			add(l.file + " · " + latest.Summary + " · " + latest.Date)
		}
		add(fmt.Sprintf(l.pending, len(w.Candidates)))
		if totalItems+len(section.Items) > wire.ItemsMost {
			break
		}
		totalItems += len(section.Items)
		v.Sections = append(v.Sections, section)
	}
	if len(v.Sections) == 0 {
		v.Sections = []wire.Section{{Items: []wire.Component{{Type: wire.ComponentText, Text: l.empty}}}}
	}
	return v, nil
}
