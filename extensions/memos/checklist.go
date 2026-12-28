package main

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	taskast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

const (
	maxTaskNoteBytes  = 64 << 10
	maxTaskLines      = 2048
	maxChecklistTasks = 500
	maxChecklistDepth = 24
	taskExcerptLimit  = 160
)

var (
	errChecklistInput   = errors.New("Choose a personal memo or a checklist view with valid page options.")
	errChecklistData    = errors.New("Memos returned an incomplete checklist or an unexpected owner.")
	errChecklistLimit   = errors.New("Choose a smaller note or narrower search for this checklist review.")
	errChecklistChanged = errors.New("The notes, account or checklist settings changed. Request a fresh review.")
)

type taskLine struct {
	MemoID       string `json:"memo_id"`
	Line         int    `json:"line"`
	Parent       int    `json:"parent_line,omitempty"`
	Depth        int    `json:"depth"`
	Checked      bool   `json:"checked"`
	CheckedAbove bool   `json:"checked_ancestor"`
	Descendants  int    `json:"subtasks"`
	OpenBelow    int    `json:"open_subtasks"`
	Kind         string `json:"kind"`
	Excerpt      string `json:"excerpt,omitempty"`
	Clipped      bool   `json:"clipped,omitempty"`
}

type checklistCounts struct {
	Total            int `json:"tasks"`
	Open             int `json:"open"`
	Done             int `json:"checked"`
	Ready            int `json:"open_leaves"`
	Waiting          int `json:"waiting_on_children"`
	ChildrenDone     int `json:"open_with_children_done"`
	CheckedWithOpen  int `json:"checked_with_open_children"`
	OpenUnderChecked int `json:"open_below_checked"`
}

func (c *checklistCounts) count(row taskLine) {
	c.Total++
	if row.Checked {
		c.Done++
	} else {
		c.Open++
		if row.CheckedAbove {
			c.OpenUnderChecked++
		}
	}
	switch row.Kind {
	case "waiting":
		c.Waiting++
	case "children_done":
		c.ChildrenDone++
	case "checked_with_open":
		c.CheckedWithOpen++
	case "open_leaf":
		c.Ready++
	}
}

func (r taskLine) kind() string {
	switch {
	case r.Checked && r.OpenBelow > 0:
		return "checked_with_open"
	case r.Checked:
		return "checked"
	case r.OpenBelow > 0:
		return "waiting"
	case r.Descendants > 0:
		return "children_done"
	default:
		return "open_leaf"
	}
}

// Use the first paragraph of this item only. Inline links contribute
// their visible label, never a separate destination. Skip images,
// autolinks and raw HTML. A child list is outside this paragraph.
func checklistExcerpt(paragraph ast.Node, source []byte) (string, bool) {
	var b strings.Builder
	_ = ast.Walk(paragraph, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := n.(type) {
		case *ast.Image, *ast.RawHTML, *ast.AutoLink:
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			b.Write(node.Segment.Value(source))
			if node.SoftLineBreak() || node.HardLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.String:
			b.Write(node.Value)
		}
		return ast.WalkContinue, nil
	})
	excerpt := strings.Join(strings.Fields(sanitizeSingleLine(b.String())), " ")
	clipped := utf8.RuneCountInString(excerpt) > taskExcerptLimit
	return clipText(excerpt, taskExcerptLimit), clipped
}

func checklistMarkdown(ctx context.Context, content string, show bool) ([]taskLine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(content) > maxTaskNoteBytes {
		return nil, errChecklistLimit
	}
	if !utf8.ValidString(content) || strings.ContainsAny(content, "\x00\uFFFD") {
		return nil, errChecklistData
	}
	normalized := strings.ReplaceAll(strings.ReplaceAll(content, "\r\n", "\n"), "\r", "\n")
	source := []byte(normalized)
	if bytes.Count(source, []byte{'\n'}) >= maxTaskLines {
		return nil, errChecklistLimit
	}
	var breaks []int
	for i, b := range source {
		if b == '\n' {
			breaks = append(breaks, i)
		}
	}
	parser := goldmark.New(goldmark.WithExtensions(extension.TaskList)).Parser()
	root := parser.Parse(text.NewReader(source))
	var tasks []taskLine
	var parents []int
	positions := map[ast.Node]int{}
	err := ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if ctx.Err() != nil {
			return ast.WalkStop, ctx.Err()
		}
		switch node := n.(type) {
		case *ast.Blockquote, *ast.CodeBlock, *ast.FencedCodeBlock, *ast.HTMLBlock:
			return ast.WalkSkipChildren, nil
		case *taskast.TaskCheckBox:
			pos := node.Pos()
			if pos < 0 || pos+3 > len(source) || source[pos] != '[' || source[pos+2] != ']' {
				return ast.WalkStop, errChecklistData
			}
			// The parser also accepts [x]word. A checklist marker
			// needs separation from the first word of the task.
			if pos+3 < len(source) && !strings.ContainsRune(" \t\n", rune(source[pos+3])) {
				return ast.WalkContinue, nil
			}
			paragraph := node.Parent()
			item := paragraph.Parent()
			if _, ok := item.(*ast.ListItem); !ok || item.FirstChild() != paragraph {
				return ast.WalkStop, errChecklistData
			}
			if len(tasks) >= maxChecklistTasks {
				return ast.WalkStop, errChecklistLimit
			}
			first, _ := slices.BinarySearch(breaks, pos)
			row := taskLine{Line: first + 1, Checked: node.IsChecked}
			parent := -1
			for up := item.Parent(); up != nil; up = up.Parent() {
				if i, ok := positions[up]; ok {
					parent = i
					prev := tasks[i]
					row.Parent, row.Depth, row.CheckedAbove = prev.Line, prev.Depth+1, prev.Checked || prev.CheckedAbove
					break
				}
			}
			if row.Depth > maxChecklistDepth {
				return ast.WalkStop, errChecklistLimit
			}
			if show {
				row.Excerpt, row.Clipped = checklistExcerpt(paragraph, source)
			}
			positions[item] = len(tasks)
			parents = append(parents, parent)
			tasks = append(tasks, row)
		}
		return ast.WalkContinue, nil
	})
	if err != nil {
		return nil, err
	}
	// Each parent sees the full subtree, including work below
	// completed children. Count each checkbox exactly once.
	for i := len(tasks) - 1; i >= 0; i-- {
		row := &tasks[i]
		row.Kind = row.kind()
		if parent := parents[i]; parent >= 0 {
			tasks[parent].Descendants += 1 + row.Descendants
			tasks[parent].OpenBelow += row.OpenBelow
			if !row.Checked {
				tasks[parent].OpenBelow++
			}
		}
	}
	return tasks, ctx.Err()
}
