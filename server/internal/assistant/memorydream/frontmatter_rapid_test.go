package memorydream

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// TestRapidDreamFrontmatterLiteralDelimiterSurvivesPasses drives repeated dreaming passes over generated note raw
// bytes and model bodies. A leading delimiter block is an echoed header only when it repeats the note's own
// frontmatter; any other leading block is literal content and must survive every pass unchanged.
func TestRapidDreamFrontmatterLiteralDelimiterSurvivesPasses(t *testing.T) {
	var strippedEcho, keptLiteral int
	rapid.Check(t, func(rt *rapid.T) {
		litLine := "rule " + rapid.StringMatching(`[a-z]{1,12}`).Draw(rt, "literal line")
		litRest := "note " + rapid.StringMatching(`[a-z]{1,12}`).Draw(rt, "literal rest")
		literal := "---\n" + litLine + "\n---\n" + litRest
		headerLine := "key: " + rapid.StringMatching(`[a-z]{1,12}`).Draw(rt, "header line")
		header := "---\n" + headerLine + "\n---\n"
		plainBody := "- " + litRest + "\n"

		noteKind := rapid.IntRange(0, 3).Draw(rt, "note kind")
		var noteRaw *string
		switch noteKind {
		case 1:
			noteRaw = &plainBody
		case 2:
			raw := header + "\n" + plainBody
			noteRaw = &raw
		case 3:
			raw := "---\n---\n" + plainBody
			noteRaw = &raw
		}
		crlf := rapid.Bool().Draw(rt, "crlf")
		if crlf && noteRaw != nil {
			raw := strings.ReplaceAll(*noteRaw, "\n", "\r\n")
			noteRaw = &raw
		}
		echoHeader := rapid.Bool().Draw(rt, "echo header")

		for pass := range 3 {
			generated := literal
			echoed := ""
			if echoHeader && noteRaw != nil {
				if open, hdr, closeDelim, _ := splitDreamFrontmatter(*noteRaw); open != "" {
					echoed = open + hdr + closeDelim
					generated = echoed + literal
				}
			}
			body := strings.TrimSpace(generated)
			if noteRaw != nil {
				body = stripDreamFrontmatter(body, *noteRaw)
			}
			if body != literal {
				note := "<nil>"
				if noteRaw != nil {
					note = *noteRaw
				}
				rt.Fatalf("pass %d: body = %q, want literal delimiter block kept (kind %d, crlf=%v, echo=%v, note=%q, generated=%q)",
					pass, body, noteKind, crlf, echoHeader, note, generated)
			}
			if echoed != "" {
				strippedEcho++
			} else {
				keptLiteral++
			}
			next := renderDreamNoteContent(noteRaw, body)
			wantLiteral := literal
			if strings.Contains(next, "\r\n") {
				wantLiteral = strings.ReplaceAll(literal, "\n", "\r\n")
			}
			if !strings.Contains(next, wantLiteral) {
				rt.Fatalf("pass %d: rendered note %q lost literal block %q", pass, next, wantLiteral)
			}
			noteRaw = &next
		}
	})
	if strippedEcho == 0 || keptLiteral == 0 {
		t.Fatalf("coverage missing: strippedEcho=%d keptLiteral=%d", strippedEcho, keptLiteral)
	}
}
