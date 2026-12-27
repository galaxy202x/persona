package closeout

import (
	"strings"

	"github.com/nwverse/persona/server/internal/textfmt"
)

// ExplicitlyNA distinguishes an explicit n/a merged/deployed pair from absent, repeated, or
// unrecognized delivery facts in a reply's own final Closeout record.
func ExplicitlyNA(block string) bool {
	if report, ok := textfmt.FinalWorkReport(block); ok {
		return report.Merged == "n/a" && report.Deployed == "n/a"
	}
	trimmed := strings.TrimSpace(block)
	const openTag = "<closeout"
	if !strings.HasPrefix(trimmed, openTag) || len(trimmed) <= len(openTag) || !isTagSpace(trimmed[len(openTag)]) {
		return false
	}
	end := strings.IndexByte(trimmed, '>')
	if end < 0 {
		return false
	}
	attrs := trimmed[len(openTag):end]
	if strings.IndexByte(attrs, '<') >= 0 {
		return false
	}
	if _, ok := parseCloseoutAttrs(attrs); !ok {
		return false
	}
	pos := 0
	mergedCount, deployedCount := 0, 0
	mergedNA, deployedNA := false, false
	for _, idx := range attrRe.FindAllStringSubmatchIndex(attrs, -1) {
		if strings.TrimSpace(attrs[pos:idx[0]]) != "" {
			return false
		}
		name := attrs[idx[2]:idx[3]]
		val := strings.TrimSpace(attrs[idx[4]:idx[5]])
		switch name {
		case "merged":
			mergedCount++
			mergedNA = strings.EqualFold(val, "n/a")
		case "deployed":
			deployedCount++
			deployedNA = strings.EqualFold(val, "n/a")
		}
		pos = idx[1]
	}
	if strings.TrimSpace(attrs[pos:]) != "" {
		return false
	}
	return mergedCount == 1 && deployedCount == 1 && mergedNA && deployedNA
}
