package compaction

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

const maxSummaryLineBytes = 64 << 20

// Summary is the summary a transcript line carries: Claude Code's user line with isCompactSummary, or a
// Codex rollout's compacted line.
func Summary(line []byte) (string, bool) {
	var e struct {
		Type             string `json:"type"`
		IsCompactSummary bool   `json:"isCompactSummary"`
		Message          *struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Payload struct {
			Message string `json:"message"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &e) != nil {
		return "", false
	}
	switch {
	case e.Type == "user" && e.IsCompactSummary && e.Message != nil:
		var s string
		if json.Unmarshal(e.Message.Content, &s) == nil {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed, true
			}
			return "", false
		}
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(e.Message.Content, &blocks) != nil {
			return "", false
		}
		var b strings.Builder
		endsWithNL := false
		for _, bl := range blocks {
			if bl.Type != "text" || bl.Text == "" {
				continue
			}
			if b.Len() > 0 && !endsWithNL {
				b.WriteByte('\n')
			}
			b.WriteString(bl.Text)
			endsWithNL = strings.HasSuffix(bl.Text, "\n")
		}
		if trimmed := strings.TrimSpace(b.String()); trimmed != "" {
			return trimmed, true
		}
		return "", false
	case e.Type == "compacted" && strings.TrimSpace(e.Payload.Message) != "":
		return strings.TrimSpace(e.Payload.Message), true
	}
	return "", false
}

// LastSummary is the summary of a transcript's last compaction (Claude Code's JSONL or a Codex rollout) and
// its line (1-based; 0 when it was never compacted). Oversized lines are skipped so a large attachment earlier
// in the transcript does not hide later compaction summaries.
func LastSummary(r io.Reader) (summary string, at int) {
	return lastSummary(r, maxSummaryLineBytes)
}

func lastSummary(r io.Reader, maxLine int) (summary string, at int) {
	if r == nil || maxLine <= 0 {
		return "", 0
	}
	br := bufio.NewReaderSize(r, 64<<10)
	var line []byte
	skip := false
	seq := 0
	for {
		part, err := br.ReadSlice('\n')
		if len(line)+len(part) > maxLine {
			skip = true
		}
		if !skip {
			line = append(line, part...)
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil && err != io.EOF {
			return summary, at
		}
		if err == io.EOF && !skip && len(line) == 0 {
			return summary, at
		}
		seq++
		if !skip {
			if s, ok := Summary(bytes.TrimRight(line, "\r\n")); ok {
				summary, at = s, seq
			}
		}
		if err == io.EOF {
			return summary, at
		}
		line = line[:0]
		skip = false
	}
}
