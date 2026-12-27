package transcript

import (
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func vizMarker(raw string) string {
	return string(vizStart) + vizTag + string(vizSep) + raw + string(vizEnd)
}

func TestSplitVisualizations(t *testing.T) {
	t.Run("no marker passes through", func(t *testing.T) {
		in := "just prose, no markers"
		clean, refs := SplitVisualizations(in)
		if clean != in || refs != nil {
			t.Fatalf("got %q %v", clean, refs)
		}
	})

	t.Run("single wide marker with title", func(t *testing.T) {
		marker := vizMarker(`{"path":"/home/u/.codex/visualizations/2026/10/28/sess/a.html","mode":"wide","title":"Chart"}`)
		in := "Before prose.\n\n" + marker + "\n\nAfter prose."
		clean, refs := SplitVisualizations(in)
		if clean != "Before prose.\n\nAfter prose." {
			t.Fatalf("clean = %q", clean)
		}
		if len(refs) != 1 {
			t.Fatalf("refs = %v", refs)
		}
		r := refs[0]
		want := VisualizationRef{
			Path:  "/home/u/.codex/visualizations/2026/10/28/sess/a.html",
			Mode:  VisualizationModeWide,
			Title: "Chart",
		}
		if r != want {
			t.Fatalf("ref = %+v, want %+v", r, want)
		}
	})

	t.Run("default mode is empty", func(t *testing.T) {
		marker := vizMarker(`{"path":"/tmp/a.html"}`)
		clean, refs := SplitVisualizations(marker)
		if clean != "" || len(refs) != 1 || refs[0].Mode != "" || refs[0].Path != "/tmp/a.html" {
			t.Fatalf("got %q %+v", clean, refs)
		}
	})

	t.Run("multiple markers stay in order", func(t *testing.T) {
		m1 := vizMarker(`{"path":"/tmp/a.html"}`)
		m2 := vizMarker(`{"path":"/tmp/b.html"}`)
		in := m1 + "\ntext between\n" + m2
		clean, refs := SplitVisualizations(in)
		if clean != "text between" {
			t.Fatalf("clean = %q", clean)
		}
		if len(refs) != 2 || refs[0].Path != "/tmp/a.html" || refs[1].Path != "/tmp/b.html" {
			t.Fatalf("refs = %+v", refs)
		}
	})

	t.Run("marker only message yields no prose", func(t *testing.T) {
		in := vizMarker(`{"path":"/tmp/a.html"}`)
		clean, refs := SplitVisualizations(in)
		if clean != "" || len(refs) != 1 {
			t.Fatalf("got %q %v", clean, refs)
		}
	})

	t.Run("windows drive and UNC paths are accepted cross-platform", func(t *testing.T) {
		for _, wantPath := range []string{
			`C:\Users\alice\.codex\visualizations\2026\11\01\sess\chart.html`,
			`D:/codex/visualizations/2026/11/01/sess/chart.html`,
			`\\fileserver\share\codex\visualizations\2026\11\01\sess\chart.html`,
		} {
			escaped := strings.ReplaceAll(wantPath, `\`, `\\`)
			in := vizMarker(`{"path":"` + escaped + `","mode":"wide"}`)
			clean, refs := SplitVisualizations(in)
			if clean != "" || len(refs) != 1 || refs[0].Path != wantPath || refs[0].Mode != VisualizationModeWide {
				t.Fatalf("path %q: got clean=%q refs=%+v", wantPath, clean, refs)
			}
		}
	})
}

func TestSplitVisualizationsMalformedKeptVerbatim(t *testing.T) {
	cases := map[string]string{
		"bad json":            vizMarker(`{not json}`),
		"relative path":       vizMarker(`{"path":"relative/a.html"}`),
		"drive-relative path": vizMarker(`{"path":"C:relative\\a.html"}`),
		"backslash-relative":  vizMarker(`{"path":"\\only\\rooted.html"}`),
		"incomplete UNC":      vizMarker(`{"path":"\\\\server"}`),
		"unknown mode":        vizMarker(`{"path":"/tmp/a.html","mode":"narrow"}`),
		"oversize title":      vizMarker(`{"path":"/tmp/a.html","title":"` + strings.Repeat("x", 257) + `"}`),
		"unclosed":            string(vizStart) + vizTag + string(vizSep) + `{"path":"/tmp/a.html"}`,
		"stray rune":          string(vizStart) + "something else",
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			clean, refs := SplitVisualizations("prose\n" + in)
			if refs != nil {
				t.Fatalf("refs = %v", refs)
			}
			if want := "prose\n" + in; clean != want {
				t.Fatalf("clean = %q, want %q", clean, want)
			}
		})
	}
}

func TestSplitPersonaVisualDirectives(t *testing.T) {
	in := strings.Join([]string{
		"Here is the chart:",
		"",
		`::persona-visual{file="/tmp/sess/visualizations/perf.html" title="Latency \"p95\"" mode="wide"}`,
		"",
		"```markdown",
		`::persona-visual{file="/tmp/sess/visualizations/in-code-fence.html" title="Example"}`,
		"```",
		"",
		`::persona-visual{file="/tmp/sess/visualizations/graph.svg"}`,
		"",
		"Done.",
	}, "\n")

	clean, refs := SplitVisualizations(in)
	if len(refs) != 2 {
		t.Fatalf("len(refs) = %d, want 2: %+v", len(refs), refs)
	}
	if refs[0] != (VisualizationRef{Path: "/tmp/sess/visualizations/perf.html", Title: `Latency "p95"`, Mode: VisualizationModeWide}) {
		t.Fatalf("refs[0] = %+v", refs[0])
	}
	if refs[1] != (VisualizationRef{Path: "/tmp/sess/visualizations/graph.svg"}) {
		t.Fatalf("refs[1] = %+v", refs[1])
	}
	if !strings.Contains(clean, "in-code-fence.html") {
		t.Fatalf("directive inside Markdown code fence was stripped:\n%s", clean)
	}
	if strings.Contains(clean, "perf.html") || strings.Contains(clean, "graph.svg") {
		t.Fatalf("extracted directives remained in prose:\n%s", clean)
	}

	malformed := []string{
		`::persona-visual{file="relative/a.html"}`,
		`::persona-visual{file="/tmp/a.txt"}`,
		`::persona-visual{file="/tmp/a.html" mode="narrow"}`,
		`::persona-visual{file="/tmp/a.html" unknown="1"}`,
		`::persona-visual{file="/tmp/a.html" file="/tmp/b.html"}`,
		`::persona-visual{file="/tmp/a.html" title="` + strings.Repeat("a", 257) + `"}`,
		`inline ::persona-visual{file="/tmp/a.html"}`,
	}
	for _, line := range malformed {
		gotClean, gotRefs := SplitVisualizations(line)
		if gotRefs != nil || gotClean != line {
			t.Errorf("malformed %q -> clean=%q refs=%+v", line, gotClean, gotRefs)
		}
	}
}

func TestSplitVisualizationsUnclosedPrefixPreservesFollowingMarker(t *testing.T) {
	unclosed := string(vizStart) + vizTag + string(vizSep) + `{"path":"/tmp/broken`
	valid := vizMarker(`{"path":"/tmp/valid.html","title":"Real","mode":"wide"}`)

	in := "Intro\n" + unclosed + "\n\n" + valid + "\n\nOutro"
	clean, refs := SplitVisualizations(in)
	if len(refs) != 1 || refs[0] != (VisualizationRef{Path: "/tmp/valid.html", Title: "Real", Mode: VisualizationModeWide}) {
		t.Fatalf("refs = %+v, want valid marker preserved", refs)
	}
	if !strings.Contains(clean, unclosed) {
		t.Fatalf("unclosed prefix lost from prose: %q", clean)
	}
	if strings.Contains(clean, "/tmp/valid.html") {
		t.Fatalf("valid marker remained in prose: %q", clean)
	}

	// Many unclosed prefixes with or without a trailing valid marker must stay linear.
	repeated := strings.Repeat(string(vizStart)+vizTag+string(vizSep)+"x", 5000)
	cleanNoEnd, refsNoEnd := SplitVisualizations(repeated)
	if refsNoEnd != nil || cleanNoEnd != repeated {
		t.Fatalf("unclosed burst without vizEnd altered input: refs=%d", len(refsNoEnd))
	}
	cleanWithValid, refsWithValid := SplitVisualizations(repeated + valid)
	if len(refsWithValid) != 1 || refsWithValid[0].Path != "/tmp/valid.html" {
		t.Fatalf("unclosed burst + valid marker: refs=%+v", refsWithValid)
	}
	if cleanWithValid != repeated {
		t.Fatalf("unclosed burst prose changed: len=%d want=%d", len(cleanWithValid), len(repeated))
	}
}

func TestSplitPersonaVisualIndentedCodeBlocksPreserved(t *testing.T) {
	indented4 := `    ::persona-visual{file="/tmp/in-indented-code.html" title="Example"}`
	indentedTab := "\t" + `::persona-visual{file="/tmp/in-tab-code.html" title="Example"}`
	for _, sample := range []string{indented4, indentedTab} {
		clean, refs := SplitVisualizations(sample)
		if refs != nil || clean != sample {
			t.Fatalf("indented code block %q -> clean=%q refs=%+v", sample, clean, refs)
		}
	}

	// 0..3 leading spaces remain valid standalone directives.
	for spaces := 0; spaces <= 3; spaces++ {
		line := strings.Repeat(" ", spaces) + `::persona-visual{file="/tmp/ok.html"}`
		clean, refs := SplitVisualizations(line)
		if clean != "" || len(refs) != 1 || refs[0].Path != "/tmp/ok.html" {
			t.Fatalf("%d leading spaces -> clean=%q refs=%+v", spaces, clean, refs)
		}
	}

	// A Codex marker later in the reply must not trim leading indentation off line 1
	// and turn a leading indented code block into a column-0 directive.
	in := indented4 + "\n\n" + vizMarker(`{"path":"/tmp/real.html"}`)
	clean, refs := SplitVisualizations(in)
	if len(refs) != 1 || refs[0].Path != "/tmp/real.html" {
		t.Fatalf("refs = %+v, want only /tmp/real.html", refs)
	}
	if clean != indented4 {
		t.Fatalf("clean = %q, want leading 4-space indent preserved %q", clean, indented4)
	}
}

func TestSplitVisualizationsMixedOrder(t *testing.T) {
	in := strings.Join([]string{
		"First:",
		"",
		`::persona-visual{file="/tmp/first.html" title="First"}`,
		"",
		vizMarker(`{"path":"/tmp/second.html","title":"Second"}`),
		"",
		`::persona-visual{file="/tmp/third.svg" title="Third"}`,
		"",
		vizMarker(`{"path":"/tmp/fourth.html","title":"Fourth","mode":"wide"}`),
		"",
		"End.",
	}, "\n")
	clean, refs := SplitVisualizations(in)
	wantPaths := []string{"/tmp/first.html", "/tmp/second.html", "/tmp/third.svg", "/tmp/fourth.html"}
	if len(refs) != len(wantPaths) {
		t.Fatalf("len(refs) = %d, want %d: %+v", len(refs), len(wantPaths), refs)
	}
	for i, want := range wantPaths {
		if refs[i].Path != want {
			t.Fatalf("refs[%d].Path = %q, want %q (all=%+v)", i, refs[i].Path, want, refs)
		}
	}
	if clean != "First:\n\nEnd." {
		t.Fatalf("clean = %q, want %q", clean, "First:\n\nEnd.")
	}

	// Mixed Orca directive before Codex marker preserves document order too.
	orcaIn := "::orca-visual{file=\"first.html\" title=\"One\"}\n\n" + vizMarker(`{"path":"/tmp/second.html","title":"Two"}`)
	orcaClean, orcaRefs := splitVisualizations(orcaIn, true)
	if orcaClean != "" {
		t.Fatalf("orcaClean = %q, want empty", orcaClean)
	}
	if len(orcaRefs) != 2 || orcaRefs[0].Path != "first.html" || orcaRefs[1].Path != "/tmp/second.html" {
		t.Fatalf("orcaRefs = %+v, want [first.html, /tmp/second.html]", orcaRefs)
	}
}

func TestSplitVisualizationsMixedOrderAndIdempotenceRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 10).Draw(t, "blocks")
		var lines []string
		var want []VisualizationRef
		var mustKeep []string

		for i := range n {
			kind := rapid.IntRange(0, 5).Draw(t, fmt.Sprintf("kind_%d", i))
			path := fmt.Sprintf("/tmp/vis_%d.html", i)
			switch kind {
			case 0: // valid ::persona-visual with 0..3 leading spaces
				indent := strings.Repeat(" ", rapid.IntRange(0, 3).Draw(t, fmt.Sprintf("indent_%d", i)))
				lines = append(lines, fmt.Sprintf(`%s::persona-visual{file="%s" title="T%d"}`, indent, path, i))
				want = append(want, VisualizationRef{Path: path, Title: fmt.Sprintf("T%d", i)})
			case 1: // valid Codex marker
				lines = append(lines, vizMarker(fmt.Sprintf(`{"path":"%s","title":"C%d"}`, path, i)))
				want = append(want, VisualizationRef{Path: path, Title: fmt.Sprintf("C%d", i)})
			case 2: // 4+ space or tab indented code block example
				prefix := rapid.SampledFrom([]string{"    ", "     ", "\t"}).Draw(t, fmt.Sprintf("code_indent_%d", i))
				line := fmt.Sprintf(`%s::persona-visual{file="%s"}`, prefix, path)
				lines = append(lines, line)
				mustKeep = append(mustKeep, line)
			case 3: // unclosed Codex marker prefix
				line := string(vizStart) + vizTag + string(vizSep) + fmt.Sprintf(`{"path":"%s"`, path)
				lines = append(lines, line)
				mustKeep = append(mustKeep, line)
			case 4: // fenced code block containing directive
				example := fmt.Sprintf(`::persona-visual{file="%s"}`, path)
				lines = append(lines, "```markdown", example, "```")
				mustKeep = append(mustKeep, example)
			case 5: // plain prose
				lines = append(lines, fmt.Sprintf("prose line %d", i))
			}
		}

		in := strings.Join(lines, "\n\n")
		clean, refs := SplitVisualizations(in)
		if len(refs) != len(want) {
			t.Fatalf("len(refs)=%d want=%d\nin=%q\nrefs=%+v\nwant=%+v", len(refs), len(want), in, refs, want)
		}
		for i := range want {
			if refs[i] != want[i] {
				t.Fatalf("refs[%d]=%+v want=%+v\nrefs=%+v\nwant=%+v", i, refs[i], want[i], refs, want)
			}
		}
		for _, kept := range mustKeep {
			if !strings.Contains(clean, kept) {
				t.Fatalf("expected %q to stay in clean prose %q", kept, clean)
			}
		}
		again, more := SplitVisualizations(clean)
		if more != nil || again != clean {
			t.Fatalf("SplitVisualizations not idempotent: again=%q more=%+v (clean=%q)", again, more, clean)
		}
	})
}
