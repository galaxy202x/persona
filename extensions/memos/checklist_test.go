package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestTaskStructureKeepsCheckedAncestorsAndSkipsExamples(t *testing.T) {
	source := strings.Join([]string{
		"# A private heading",
		"",
		"- [x] Prepare **materials**",
		"  - [ ] Print [tickets](https://example.com/private-link)",
		"  - [x] Check times",
		"    - [ ] Confirm meeting point",
		"- [ ] Send notes",
		"  - [X] Write notes",
		"  - [x] Check spelling",
		"",
		"> - [ ] Quoted example",
		"",
		"~~~markdown",
		"- [ ] Code example",
		"~~~",
		"",
		"1. [ ] Buy paper",
		"2. [x] Close the list",
		"",
		"    A description with [ ] brackets.",
		"",
		"- [ ]no separating space",
		"- ordinary text [x] sample",
	}, "\r\n")
	list, err := checklistMarkdown(t.Context(), source, true)
	if err != nil || len(list) != 9 {
		t.Fatal(list, err)
	}
	var lines []int
	var summary checklistCounts
	for _, item := range list {
		lines = append(lines, item.Line)
		summary.count(item)
		for _, secret := range []string{"private", "https:", "example", "[ ]", "Check spelling\n"} {
			if strings.Contains(item.Excerpt, secret) {
				t.Errorf("unexpected text %s", item.Excerpt)
			}
		}
	}
	if !slices.Equal(lines, []int{3, 4, 5, 6, 7, 8, 9, 17, 18}) ||
		list[0].OpenBelow != 2 || list[0].Descendants != 3 || list[0].Kind != "checked_with_open" ||
		list[1].Kind != "open_leaf" || list[1].Parent != 3 || !list[1].CheckedAbove || list[1].Excerpt != "Print tickets" ||
		list[2].Parent != 3 || list[2].Kind != "checked_with_open" || list[3].Parent != 5 || list[3].Depth != 2 ||
		list[4].Kind != "children_done" || list[4].OpenBelow != 0 || list[4].Descendants != 2 || list[7].Parent != 0 {
		t.Fatal(lines, list)
	}
	if summary.Total != 9 || summary.Open != 4 || summary.Done != 5 || summary.Ready != 3 || summary.ChildrenDone != 1 ||
		summary.CheckedWithOpen != 2 || summary.OpenUnderChecked != 2 || summary.Waiting != 0 {
		t.Fatal(summary)
	}
	hidden, err := checklistMarkdown(t.Context(), strings.ReplaceAll(source, "\r\n", "\n"), false)
	if err != nil {
		t.Fatal(err)
	}
	for i := range list {
		list[i].Excerpt = ""
		list[i].Clipped = false
	}
	if !reflect.DeepEqual(list, hidden) {
		t.Fatal("visibility changed the checklist structure", list, hidden)
	}
}

func TestNearestTaskParentSurvivesMixedListsAndLooseParagraphs(t *testing.T) {
	data := "- [ ] Start\n  - intermediate bullet\n    - [ ] Child with `inline code`\n\n      A second paragraph.\n\n      - [x] Done\n\n- [ ] Next\n"
	list, err := checklistMarkdown(t.Context(), data, true)
	if err != nil || len(list) != 4 {
		t.Fatal(list, err)
	}
	if list[0].Kind != "waiting" || list[0].OpenBelow != 1 || list[0].Descendants != 2 ||
		list[1].Parent != 1 || list[1].Kind != "children_done" || list[1].Depth != 1 || !strings.Contains(list[1].Excerpt, "inline code") ||
		strings.Contains(list[1].Excerpt, "second paragraph") || list[2].Parent != 3 || list[3].Parent != 0 {
		t.Fatal(list)
	}
}

func TestChecklistTextAndWorkBounds(t *testing.T) {
	raw := "- [ ] " + strings.Repeat("読", 240) + "\u202e\n"
	list, err := checklistMarkdown(t.Context(), raw, true)
	if err != nil || len(list) != 1 || !list[0].Clipped || len([]rune(list[0].Excerpt)) > taskExcerptLimit || strings.Contains(list[0].Excerpt, "\u202e") {
		t.Fatal(list, err)
	}
	for _, bad := range []string{
		strings.Repeat("n", maxTaskNoteBytes+1),
		strings.Repeat("- [ ] work\n", maxChecklistTasks+1),
		"- [ ] one\x00two",
		strings.Repeat("x\n", maxTaskLines+1),
		string([]byte{0xff, 0xfe}),
	} {
		if got, err := checklistMarkdown(t.Context(), bad, false); err == nil || len(got) != 0 {
			t.Error(len(bad), err, len(got))
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := checklistMarkdown(ctx, raw, true); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for i := 1; i < 12; i++ {
		var buf strings.Builder
		for j := range i {
			fmt.Fprintf(&buf, "%s- [ ] Task %d\n", strings.Repeat("  ", j), j)
		}
		got, err := checklistMarkdown(t.Context(), buf.String(), false)
		if err != nil || len(got) != i {
			t.Fatal(i, got, err)
		}
		for j, item := range got {
			if item.Depth != j || item.Parent != j || item.Descendants != i-j-1 || item.OpenBelow != item.Descendants {
				t.Fatal(i, item)
			}
		}
	}
}
