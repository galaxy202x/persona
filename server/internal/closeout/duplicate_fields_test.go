package closeout

import (
	"strings"
	"testing"
)

func TestGapsKeepsEveryMissingAndWaitingLine(t *testing.T) {
	report := "Done.\n\n### Persona work report\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- Missing: First gap\n- Missing: Second gap\n- Waiting: Platform approval\n\n---"
	missing, waiting, ok := Gaps(report)
	if !ok || len(missing) != 2 || missing[0] != "First gap" || missing[1] != "Second gap" || len(waiting) != 1 || waiting[0] != "Platform approval" {
		t.Fatalf("Gaps = %q, %q, %v", missing, waiting, ok)
	}
	block := "<closeout status=\"blocked\" merged=\"no\" deployed=\"n/a\">\nmissing: First gap\nmissing: Second gap\nwaiting: Review click\n</closeout>"
	missing, waiting, ok = Gaps(block)
	if !ok || len(missing) != 2 || len(waiting) != 1 {
		t.Fatalf("block Gaps = %q, %q, %v", missing, waiting, ok)
	}
	if _, _, ok := Gaps("no closeout here"); ok {
		t.Fatal("text without a closeout must not report gaps")
	}
}

func TestGapsKeepsFullUntruncatedMatchingText(t *testing.T) {
	prefix := strings.Repeat("production validation pending release cluster ", 10)
	first, second := prefix+"alpha tail", prefix+"beta tail"
	report := "Done.\n\n### Persona work report\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- Missing: " + first + "\n- Missing: " + second + "\n- Waiting: " + first + "\n- Waiting: " + second + "\n\n---"
	missing, waiting, ok := Gaps(report)
	if !ok || len(missing) != 2 || len(waiting) != 2 {
		t.Fatalf("Gaps = %q, %q, %v", missing, waiting, ok)
	}
	if missing[0] != first || missing[1] != second || waiting[0] != first || waiting[1] != second {
		t.Fatalf("same-prefix gaps were clipped or collapsed: missing=%q waiting=%q", missing, waiting)
	}
	if missing[0] == missing[1] || waiting[0] == waiting[1] {
		t.Fatal("distinct long gaps with a shared prefix must remain distinct")
	}
}

func TestDeliveryBlockOwnFinalRecord(t *testing.T) {
	reply := "Draft.\n\n<closeout status=\"done\" merged=\"yes\" deployed=\"yes\">\ndid: Fixed the bug.\n</closeout>\n"
	if got := DeliveryBlock(reply); got == "" {
		t.Fatal("final closeout block was not returned")
	}
	if got := DeliveryBlock("Example only:\n\n```\n<closeout status=\"done\" merged=\"n/a\" deployed=\"n/a\">\ndid: x\n</closeout>\n```"); got != "" {
		t.Fatalf("quoted example returned %q", got)
	}
}

func TestDeliveryBlockCommonMarkFencesAndIndentedExamples(t *testing.T) {
	const realBlock = "<closeout status=\"done\" merged=\"yes\" deployed=\"yes\">\ndid: Fixed the bug.\n</closeout>"

	for _, tc := range []struct {
		name string
		text string
		want string
	}{
		{
			name: "inline triple-backtick code span before real closeout",
			text: "```go test ./...``` passed.\n\n" + realBlock,
			want: realBlock,
		},
		{
			name: "4-space indented fence opener before real closeout",
			text: "Indented code example:\n\n    ```xml\n    <example/>\n\n" + realBlock,
			want: realBlock,
		},
		{
			name: "tab-indented tilde line before real closeout",
			text: "Indented tilde:\n\n\t~~~txt\n\thello\n\n" + realBlock,
			want: realBlock,
		},
		{
			name: "4-space indented closing fence inside open fence does not leak example",
			text: "```markdown\nExample:\n    ```\n" + realBlock + "\n```",
			want: "",
		},
		{
			name: "tab-indented closing fence inside open fence does not leak example",
			text: "~~~\nExample:\n\t~~~\n" + realBlock + "\n~~~",
			want: "",
		},
		{
			name: "invalid prose closeout line does not leak trailing 4-space indented example",
			text: "<closeout foo=\"bar\"> is an example tag.\n\n    <closeout status=\"done\" merged=\"yes\" deployed=\"yes\">\n    did: indented example\n    </closeout>",
			want: "",
		},
		{
			name: "unclosed valid prose closeout tag does not leak trailing 4-space indented example",
			text: "<closeout status=\"done\" merged=\"yes\" deployed=\"yes\"> format note\n\n    <closeout status=\"done\" merged=\"yes\" deployed=\"yes\">\n    did: indented example\n    </closeout>",
			want: "",
		},
		{
			name: "indented body line inside real closeout is preserved",
			text: "Summary.\n\n<closeout status=\"done\" merged=\"yes\" deployed=\"yes\">\n    did: Fixed the bug.\n</closeout>",
			want: realBlock,
		},
		{
			name: "CRLF with inline backticks and citation footer",
			text: "```go test``` ok\r\n\r\n<closeout status=\"done\" merged=\"yes\" deployed=\"yes\">\r\ndid: Fixed the bug.\r\n</closeout>\r\n<oai-mem-citation>meta</oai-mem-citation>\r\n",
			want: realBlock,
		},
		{
			name: "mixed 1-space-then-tab indented unclosed fenced closeout example is ignored",
			text: "Example:\n\n \t```xml\n \t<closeout status=\"done\" merged=\"yes\" deployed=\"yes\">\n \tdid: example\n \t</closeout>",
			want: "",
		},
		{
			name: "mixed 1-space-then-tab indented fenced closeout example is ignored",
			text: "Example:\n\n \t```\n \t<closeout status=\"done\" merged=\"yes\" deployed=\"yes\">\n \tdid: example\n \t</closeout>\n \t```",
			want: "",
		},
		{
			name: "mixed 2-spaces-then-tab indented bare closeout example is ignored",
			text: "Example:\n\n  \t<closeout status=\"done\" merged=\"yes\" deployed=\"yes\">\n  \tdid: example\n  \t</closeout>",
			want: "",
		},
		{
			name: "mixed 3-spaces-then-tab indented bare example after real closeout preserves real closeout",
			text: realBlock + "\n\n   \t<closeout status=\"blocked\">\n   \twaiting: fake\n   \t</closeout>",
			want: realBlock,
		},
		{
			name: "mixed 3-spaces-then-tab indented fenced example before real closeout does not hide real block",
			text: "Example:\n\n   \t```xml\n   \t<closeout status=\"blocked\">\n   \twaiting: fake\n   \t</closeout>\n   \t```\n\n" + realBlock,
			want: realBlock,
		},
		{
			name: "mixed space-tab indented body line inside real closeout is preserved",
			text: "Summary.\n\n<closeout status=\"done\" merged=\"yes\" deployed=\"yes\">\n  \tdid: Fixed the bug.\n</closeout>",
			want: realBlock,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DeliveryBlock(tc.text); got != tc.want {
				t.Fatalf("DeliveryBlock = %q, want %q", got, tc.want)
			}
		})
	}
}
