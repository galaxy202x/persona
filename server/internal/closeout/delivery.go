package closeout

import (
	"strings"

	"github.com/nwverse/persona/server/internal/textfmt"
)

// DeliveryBlock accepts the reply's own final record, not a quoted example or an earlier reference.
// The general closeout parser intentionally also serves transcripts and does not impose these ownership rules.
func DeliveryBlock(text string) string {
	if report, ok := textfmt.FinalWorkReport(text); ok {
		return text[report.Start:report.End]
	}
	if !strings.Contains(text, "<closeout") {
		return ""
	}
	text = strings.TrimRight(text, " \t\r\n") // keep first-line indentation: an indented example is not the reply
	if footer := strings.LastIndex(text, "\n<oai-mem-citation>"); footer >= 0 && strings.HasSuffix(text, "</oai-mem-citation>") {
		text = strings.TrimRight(text[:footer], " \t\r\n") // runtime citation metadata may follow the agent's final record
	}
	var lines []string
	var fenceChar byte
	var fenceLen int
	inCloseout := false
	for _, line := range strings.Split(text, "\n") {
		rawLine := strings.TrimSuffix(line, "\r")
		trimmed := strings.TrimSpace(rawLine)
		if fenceChar != 0 {
			if isClosingFence(rawLine, fenceChar, fenceLen) {
				fenceChar, fenceLen = 0, 0
			}
			continue
		}
		if ch, n := openingFence(rawLine); ch != 0 {
			fenceChar, fenceLen = ch, n
			continue
		}
		indented := isIndentedCodeLine(rawLine)
		if strings.HasPrefix(trimmed, ">") || indented && (!inCloseout || strings.HasPrefix(trimmed, "<closeout")) {
			if indented && strings.HasPrefix(trimmed, "<closeout") {
				inCloseout = false
			}
			continue
		}
		if startsCloseoutOpen(trimmed) {
			inCloseout = true
		}
		lines = append(lines, trimmed)
		if strings.HasSuffix(trimmed, "</closeout>") {
			inCloseout = false
		}
	}
	reply := strings.TrimSpace(strings.Join(lines, "\n"))
	start := strings.LastIndex(reply, "\n<closeout")
	if start >= 0 {
		start++
	} else if strings.HasPrefix(reply, "<closeout") {
		start = 0
	}
	if start < 0 || !strings.HasSuffix(reply, "</closeout>") {
		return ""
	}
	block := reply[start:]
	if _, _, ok := Parse(block); !ok {
		return ""
	}
	return block
}

func startsCloseoutOpen(trimmed string) bool {
	const openTag = "<closeout"
	if !strings.HasPrefix(trimmed, openTag) {
		return false
	}
	rest := trimmed[len(openTag):]
	if rest == "" {
		return true
	}
	if !isTagSpace(rest[0]) {
		return false
	}
	gt := strings.IndexByte(rest, '>')
	if gt < 0 {
		return strings.IndexByte(rest, '<') < 0
	}
	attrs := rest[:gt]
	if strings.IndexByte(attrs, '<') >= 0 {
		return false
	}
	_, ok := parseCloseoutAttrs(attrs)
	return ok
}

// isIndentedCodeLine reports whether rawLine has at least 4 columns of leading
// indentation under CommonMark's 4-column tab stops (e.g. "    ", "\t", " \t", "  \t", "   \t").
func isIndentedCodeLine(rawLine string) bool {
	col := 0
	for i := 0; i < len(rawLine); i++ {
		switch rawLine[i] {
		case ' ':
			col++
		case '\t':
			col += 4 - col%4
		default:
			return false
		}
		if col >= 4 {
			return true
		}
	}
	return false
}
