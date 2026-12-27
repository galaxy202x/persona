package textfmt

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// jsonBytePage is the valid JSON envelope that carries one exact byte range of
// an oversized JSON result. It is unexported: the app-exported-record ratchet
// counts exported names carrying exported fields.
type jsonBytePage struct {
	Format     string `json:"format"`
	Tool       string `json:"tool,omitempty"`
	Key        string `json:"key,omitempty"`
	Offset     int    `json:"offset"`
	NextOffset int    `json:"next_offset"`
	TotalBytes int    `json:"total_bytes"`
	Complete   bool   `json:"complete"`
	Data       string `json:"data"`
	Notice     string `json:"notice,omitempty"`
}

const (
	jsonBytePageFormat = "json_byte_page"
	// jsonBytePageMinPayload keeps the guidance and metadata from consuming the
	// whole page on small caps, which would leave only one rune per call.
	jsonBytePageMinPayload = 256
	jsonBytePageNotice     = "Oversized JSON result split into bounded byte pages to keep the output cap. " +
		"data is the exact bytes [offset, next_offset) of the original value. Repeat the same read with " +
		"offset=next_offset until complete=true, concatenate the decoded data strings in order, and parse " +
		"the result as JSON. Narrow the request with a filter or scope when the setting supports one."
)

type jsonBytePageMeta struct {
	notice bool
	tool   string
	key    string
}

// marshalJSONBytePage encodes one page for the given metadata choice.
func marshalJSONBytePage(text string, offset, end int, total int, meta jsonBytePageMeta) string {
	page := jsonBytePage{
		Format:     jsonBytePageFormat,
		Tool:       meta.tool,
		Key:        meta.key,
		Offset:     offset,
		NextOffset: end,
		TotalBytes: total,
		Complete:   end >= total,
		Data:       text[offset:end],
	}
	if meta.notice {
		page.Notice = jsonBytePageNotice
	}
	raw, err := json.Marshal(page)
	if err != nil {
		return ""
	}
	return string(raw)
}

// JSONBytePage renders a bounded, valid-JSON page of text. The returned page's
// Data is the exact UTF-8-safe byte slice [offset, nextOffset) of text, so pages
// concatenate back to the original bytes. It is intended for oversized JSON tool
// results at the stdio result guard, where a head/tail marker inside JSON would
// make JSON.parse fail. Optional guidance and metadata are dropped before the
// data payload when the cap is small; the result is never a clipped invalid JSON
// string. When maxBytes cannot hold even the fixed envelope, a minimal valid JSON
// value is returned.
func JSONBytePage(text string, offset, maxBytes int, label, key string) string {
	text = strings.ToValidUTF8(text, "")
	total := len(text)
	if maxBytes <= 0 || total == 0 {
		return text
	}
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	// A first page of a small response is returned unchanged; a continuation
	// offset must still produce a page even when the whole value fits the cap.
	if offset == 0 && len(text) <= maxBytes {
		return text
	}
	// A caller may pass an offset that lands inside a rune; start at the next
	// rune boundary so data itself is valid UTF-8 and offsets stay exact.
	for offset < total && !utf8.RuneStart(text[offset]) {
		offset++
	}

	// Richest metadata first; drop guidance, then the long setting key, then
	// the tool name when the cap cannot carry it.
	candidates := []jsonBytePageMeta{
		{notice: true, tool: label, key: key},
		{notice: false, tool: label, key: key},
		{notice: false, tool: label, key: ""},
		{notice: false, tool: "", key: ""},
	}

	for _, meta := range candidates {
		if len(marshalJSONBytePage(text, offset, offset, total, meta)) > maxBytes {
			continue
		}
		// Binary search the largest end whose escaped JSON envelope fits. Marshaled
		// size is non-decreasing as data grows; rune alignment only shortens it.
		lo, hi, best := offset, total, offset
		for lo <= hi {
			mid := lo + (hi-lo)/2
			end := mid
			for end > offset && end < total && !utf8.RuneStart(text[end]) {
				end--
			}
			if end < offset {
				end = offset
			}
			if len(marshalJSONBytePage(text, offset, end, total, meta)) <= maxBytes {
				best = end
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}
		// Keep the guidance only when a useful chunk still fits; otherwise the
		// next candidate (shorter envelope) carries more payload.
		if best-offset >= jsonBytePageMinPayload || meta == candidates[len(candidates)-1] {
			return marshalJSONBytePage(text, offset, best, total, meta)
		}
	}

	// Below the smallest envelope skeleton there is no room for a payload; return
	// a valid JSON value rather than clipped, unparseable JSON. The guard's
	// configured minimum cap (512 bytes) never reaches this branch.
	return "{}"
}
