package botcard

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestCardMarkdownCommonMarkEdgeCases(t *testing.T) {
	t.Run("four-backtick fence preserves inner triple-backtick code without escaping angle brackets", func(t *testing.T) {
		in := strings.Join([]string{
			"````markdown",
			"```html",
			`<div class="alert">hello</div>`,
			"```",
			"````",
			"outside <tag>",
		}, "\n")
		want := strings.Join([]string{
			"````markdown",
			"```html",
			`<div class="alert">hello</div>`,
			"```",
			"````",
			"outside &#60;tag>",
		}, "\n")
		if got := CardMarkdown(in); got != want {
			t.Fatalf("CardMarkdown 4-backtick fence:\n got %q\nwant %q", got, want)
		}
	})

	t.Run("multi-backtick inline code with inner backticks preserves angle brackets and autolinks", func(t *testing.T) {
		cases := []struct {
			name string
			in   string
			want string
		}{
			{
				name: "double backtick wrapping backtick and tag",
				in:   "Use `` `<div>` `` and <raw>",
				want: "Use `` `<div>` `` and &#60;raw>",
			},
			{
				name: "double backtick with lone inner backtick before tag",
				in:   "Code ``a ` <tag>`` outside <raw>",
				want: "Code ``a ` <tag>`` outside &#60;raw>",
			},
			{
				name: "triple backtick inline code span",
				in:   "Inline ```<https://example.com/a_b>``` and <raw>",
				want: "Inline ```<https://example.com/a_b>``` and &#60;raw>",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := CardMarkdown(tc.in); got != tc.want {
					t.Fatalf("CardMarkdown(%q)\n got %q\nwant %q", tc.in, got, tc.want)
				}
			})
		}
	})

	t.Run("spaced angle-bracket link destination does not double-wrap or break on parens", func(t *testing.T) {
		cases := []struct {
			name string
			in   string
			want string
		}{
			{
				name: "spaced angle destination in CardMarkdown",
				in:   `See [doc]( <https://example.com/a_(b)> ) now`,
				want: `See [doc]( https://example.com/a_%28b%29 ) now`,
			},
			{
				name: "spaced angle destination with unbalanced paren inside angle brackets",
				in:   `See [doc]( <https://example.com/a)b_c> ) now`,
				want: `See [doc]( https://example.com/a%29b_c ) now`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := CardMarkdown(tc.in); got != tc.want {
					t.Fatalf("CardMarkdown(%q)\n got %q\nwant %q", tc.in, got, tc.want)
				}
			})
		}
	})

	t.Run("italicized and bold-italicized bare URLs trim closing emphasis stars", func(t *testing.T) {
		cases := []struct {
			name string
			in   string
			want string
		}{
			{
				name: "italic phrase ending with bare url",
				in:   "*see https://example.com/my_doc*",
				want: "*see [example.com/my&#95;doc](https://example.com/my_doc)*",
			},
			{
				name: "bold-italic phrase ending with bare url",
				in:   "***see https://example.com/my_doc***",
				want: "***see [example.com/my&#95;doc](https://example.com/my_doc)***",
			},
			{
				name: "bold then italic phrase ending with bare url",
				in:   "**note** *see https://example.com/my_doc*",
				want: "**note** *see [example.com/my&#95;doc](https://example.com/my_doc)*",
			},
			{
				name: "closed italic earlier does not trim literal star in url",
				in:   "*note* see https://example.com/my_doc*",
				want: "*note* see [example.com/my&#95;doc&#42;](https://example.com/my_doc*)",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := protectMarkdownURLs(tc.in)
				if got != tc.want {
					t.Fatalf("protectMarkdownURLs(%q)\n got %q\nwant %q", tc.in, got, tc.want)
				}
				if again := protectMarkdownURLs(got); again != got {
					t.Fatalf("protectMarkdownURLs not idempotent:\nfirst  %q\nsecond %q", got, again)
				}
			})
		}
	})
	t.Run("indented code blocks and list-nested fenced code blocks stay verbatim", func(t *testing.T) {
		cases := []struct {
			name string
			in   string
			want string
		}{
			{
				name: "four-space indented code block preserves angle brackets",
				in:   "    <div>literal</div>\n\noutside <tag>",
				want: "    <div>literal</div>\n\noutside &#60;tag>",
			},
			{
				name: "tab-indented code block preserves angle brackets",
				in:   "\t<div>literal</div>\n\noutside <tag>",
				want: "\t<div>literal</div>\n\noutside &#60;tag>",
			},
			{
				name: "standalone four-space indented fence preserves angle brackets",
				in: strings.Join([]string{
					"    ```html",
					"    <div>literal</div>",
					"    ```",
					"outside <tag>",
				}, "\n"),
				want: strings.Join([]string{
					"    ```html",
					"    <div>literal</div>",
					"    ```",
					"outside &#60;tag>",
				}, "\n"),
			},
			{
				name: "list-nested four-space fenced code block preserves tags, urls, and strong text",
				in: strings.Join([]string{
					"- item",
					"    ```html",
					"    <div>literal</div>",
					"    https://example.com/a_b",
					"    **label:**text",
					"    ```",
					"    continuation <tag>",
				}, "\n"),
				want: strings.Join([]string{
					"- item",
					"    ```html",
					"    <div>literal</div>",
					"    https://example.com/a_b",
					"    **label:**text",
					"    ```",
					"    continuation &#60;tag>",
				}, "\n"),
			},
			{
				name: "deeply nested list fenced code block preserves body and escapes sibling",
				in: strings.Join([]string{
					"- outer",
					"  - inner",
					"        ```html",
					"        <div>nested</div>",
					"        ```",
					"  - sibling <tag>",
				}, "\n"),
				want: strings.Join([]string{
					"- outer",
					"    - inner",
					"        ```html",
					"        <div>nested</div>",
					"        ```",
					"    - sibling &#60;tag>",
				}, "\n"),
			},
			{
				name: "deeper inner fence inside list-nested fence does not prematurely close it",
				in: strings.Join([]string{
					"- item",
					"    ```markdown",
					"        ```",
					"    <div>still code</div>",
					"    ```",
					"- after <tag>",
				}, "\n"),
				want: strings.Join([]string{
					"- item",
					"    ```markdown",
					"        ```",
					"    <div>still code</div>",
					"    ```",
					"- after &#60;tag>",
				}, "\n"),
			},
			{
				name: "indented code showing unclosed fence ends at unindented prose",
				in: strings.Join([]string{
					"    ```md",
					"    unclosed example",
					"outside <tag>",
				}, "\n"),
				want: strings.Join([]string{
					"    ```md",
					"    unclosed example",
					"outside &#60;tag>",
				}, "\n"),
			},
			{
				name: "unclosed list-nested fence ends at unindented prose, alert, url, and strong text",
				in: strings.Join([]string{
					"- item",
					"    ```html",
					"    <div>inside</div>",
					"    https://example.com/in_code",
					"    **label:**in_code",
					"outside <tag>",
					"https://example.com/out_url",
					"**label:**outside",
					"> [!NOTE] outside alert",
				}, "\n"),
				want: strings.Join([]string{
					"- item",
					"    ```html",
					"    <div>inside</div>",
					"    https://example.com/in_code",
					"    **label:**in_code",
					"outside &#60;tag>",
					"[example.com/out&#95;url](https://example.com/out_url)",
					"**label**:outside",
					"> **Note:** outside alert",
				}, "\n"),
			},
			{
				name: "unclosed list-nested fence ends at sibling list item and preserves subsequent list nesting",
				in: strings.Join([]string{
					"- first",
					"    ```html",
					"    <div>inside</div>",
					"- second <tag>",
					"  - child <tag>",
				}, "\n"),
				want: strings.Join([]string{
					"- first",
					"    ```html",
					"    <div>inside</div>",
					"- second &#60;tag>",
					"    - child &#60;tag>",
				}, "\n"),
			},
			{
				name: "unclosed nested list fence ends at inner sibling list item",
				in: strings.Join([]string{
					"- outer",
					"  - inner",
					"    ```html",
					"    <div>inside</div>",
					"  - sibling <tag>",
				}, "\n"),
				want: strings.Join([]string{
					"- outer",
					"    - inner",
					"    ```html",
					"    <div>inside</div>",
					"    - sibling &#60;tag>",
				}, "\n"),
			},
			{
				name: "blank line inside list-nested fence does not close it early",
				in: strings.Join([]string{
					"- item",
					"  ```html",
					"  <div>first</div>",
					"",
					"  <div>second</div>",
					"  ```",
					"outside <tag>",
				}, "\n"),
				want: strings.Join([]string{
					"- item",
					"  ```html",
					"  <div>first</div>",
					"",
					"  <div>second</div>",
					"  ```",
					"outside &#60;tag>",
				}, "\n"),
			},
			{
				name: "unindented closing fence closes list-nested fence without opening new fence",
				in: strings.Join([]string{
					"- item",
					"  ```html",
					"  <div>inside</div>",
					"```",
					"outside <tag>",
				}, "\n"),
				want: strings.Join([]string{
					"- item",
					"  ```html",
					"  <div>inside</div>",
					"```",
					"outside &#60;tag>",
				}, "\n"),
			},
			{
				name: "indented code showing unclosed fence does not suppress subsequent alert or list nesting",
				in: strings.Join([]string{
					"    ```md",
					"    example",
					"",
					"> [!WARNING] real alert",
					"- top",
					"  - child",
				}, "\n"),
				want: strings.Join([]string{
					"    ```md",
					"    example",
					"",
					"> **Warning:** real alert",
					"- top",
					"    - child",
				}, "\n"),
			},
			{
				name: "spaced thematic break is not treated as a list item before indented code",
				in: strings.Join([]string{
					"- - -",
					"",
					"    <div>indented code</div>",
					"outside <tag>",
				}, "\n"),
				want: strings.Join([]string{
					"- - -",
					"",
					"    <div>indented code</div>",
					"outside &#60;tag>",
				}, "\n"),
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := CardMarkdown(tc.in); got != tc.want {
					t.Fatalf("CardMarkdown(%q)\n got %q\nwant %q", tc.in, got, tc.want)
				}
			})
		}
	})
}

func TestCardMarkdownUnclosedListFenceBoundaryRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		fenceLen := rapid.IntRange(3, 5).Draw(t, "fenceLen")
		fenceCh := rapid.SampledFrom([]string{"`", "~"}).Draw(t, "fenceCh")
		opener := strings.Repeat(fenceCh, fenceLen) + rapid.SampledFrom([]string{"", "html", "go"}).Draw(t, "info")
		nested := rapid.Bool().Draw(t, "nested")
		hasBlank := rapid.Bool().Draw(t, "hasBlank")
		innerCode := rapid.SampledFrom([]string{"<div>code</div>", "<span>x</span>", "<at id=1>"}).Draw(t, "innerCode")

		var b strings.Builder
		var codeIndent, outLine, wantOut string
		if nested {
			b.WriteString("- outer\n  - inner\n")
			codeIndent = "    "
			outLine = "  - sibling <raw>"
			wantOut = "    - sibling &#60;raw>"
		} else {
			b.WriteString("- item\n")
			codeIndent = "  "
			outLine = rapid.SampledFrom([]string{
				"outside <raw>",
				"- next <raw>",
				"> [!NOTE] <raw>",
			}).Draw(t, "outLine")
			switch outLine {
			case "outside <raw>":
				wantOut = "outside &#60;raw>"
			case "- next <raw>":
				wantOut = "- next &#60;raw>"
			default:
				wantOut = "> **Note:** &#60;raw>"
			}
		}
		b.WriteString(codeIndent + opener + "\n")
		b.WriteString(codeIndent + innerCode + "\n")
		if hasBlank {
			b.WriteString("\n" + codeIndent + innerCode + "\n")
		}
		b.WriteString(outLine)

		got := CardMarkdown(b.String())
		lines := strings.Split(got, "\n")
		if lines[len(lines)-1] != wantOut {
			t.Fatalf("unclosed list fence leaked across container boundary:\ninput:\n%s\ngot:\n%s\nlast line got %q, want %q",
				b.String(), got, lines[len(lines)-1], wantOut)
		}
		if !strings.Contains(got, codeIndent+innerCode) {
			t.Fatalf("code line inside list fence was modified:\ninput:\n%s\ngot:\n%s", b.String(), got)
		}
	})
}

func TestCardMarkdownCommonMarkRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		fenceLen := rapid.IntRange(3, 6).Draw(t, "fenceLen")
		fenceCh := rapid.SampledFrom([]string{"`", "~"}).Draw(t, "fenceCh")
		outerFence := strings.Repeat(fenceCh, fenceLen)
		innerTag := rapid.SampledFrom([]string{"<div>", "<https://example.com/a_b>", "<at id=1>"}).Draw(t, "innerTag")
		innerFence := ""
		if fenceLen > 3 {
			innerFence = strings.Repeat(fenceCh, fenceLen-1)
		}
		listIndented := rapid.Bool().Draw(t, "listIndented")
		indent := ""
		prefix := ""
		if listIndented {
			indent = strings.Repeat("    ", rapid.IntRange(1, 2).Draw(t, "indentLevels"))
			prefix = "- item\n"
		}

		// A fenced block (top-level or list-nested) containing shorter inner fences and raw angle brackets must pass through verbatim.
		var fenced strings.Builder
		fenced.WriteString(indent + outerFence + "txt\n")
		if innerFence != "" {
			fenced.WriteString(indent + innerFence + "\n")
		}
		fenced.WriteString(indent + innerTag + "\n")
		if innerFence != "" {
			fenced.WriteString(indent + innerFence + "\n")
		}
		fenced.WriteString(indent + outerFence)

		inlineTicks := strings.Repeat("`", rapid.IntRange(2, 4).Draw(t, "inlineTicks"))
		innerTick := strings.Repeat("`", len(inlineTicks)-1)
		inlineSpan := inlineTicks + " " + innerTick + " " + innerTag + " " + inlineTicks

		emphasis := rapid.SampledFrom([]string{"*", "**", "***", "~~"}).Draw(t, "emphasis")
		urlWord := rapid.SampledFrom([]string{"my_doc", "a_(1)", "v_2"}).Draw(t, "urlWord")
		emphLine := emphasis + "see https://example.com/" + urlWord + emphasis

		doc := prefix + fenced.String() + "\n" + inlineSpan + "\n" + emphLine
		got := CardMarkdown(doc)

		if !strings.Contains(got, fenced.String()) {
			t.Fatalf("fenced code block corrupted:\nwant substring %q\nin %q", fenced.String(), got)
		}
		if !strings.Contains(got, inlineSpan) {
			t.Fatalf("inline code span corrupted:\nwant substring %q\nin %q", inlineSpan, got)
		}
		if !strings.HasSuffix(got, emphasis) {
			t.Fatalf("trailing emphasis %q lost from bare URL line: %q", emphasis, got)
		}
		// protectMarkdownURLs must remain strictly idempotent on the line.
		once := protectMarkdownURLs(emphLine)
		if twice := protectMarkdownURLs(once); twice != once {
			t.Fatalf("protectMarkdownURLs not idempotent on %q: %q -> %q", emphLine, once, twice)
		}
	})
}
