package mcpserver

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// syntheticLayoutJSON mirrors the appearance.ui_placements Get envelope: surfaces
// keyed by region with recommended/effective entry rows.
func syntheticLayoutJSON(t *testing.T, regions, rowsPerRegion int) string {
	t.Helper()
	var surfaces strings.Builder
	for region := 0; region < regions; region++ {
		if region > 0 {
			surfaces.WriteByte(',')
		}
		fmt.Fprintf(&surfaces,
			`"region_%02d":{"locations":[{"scope":"main:%02d","region_id":"r%02d"}],"recommended":[`, region, region, region)
		for i := 0; i < rowsPerRegion; i++ {
			if i > 0 {
				surfaces.WriteByte(',')
			}
			fmt.Fprintf(&surfaces, `["entry_%03d_%s","visible","slot_%d"]`, i, strings.Repeat("z", 48)+"色", i%7)
		}
		surfaces.WriteString(`],"effective":[]}`)
	}
	raw := `{"format":"Entries in display order","surfaces":{` + surfaces.String() + `},"entry_choices":["visible","hidden"]}`
	if !json.Valid([]byte(raw)) {
		t.Fatal("synthetic layout is not valid JSON")
	}
	return raw
}

func largeLayoutJSON(t *testing.T) string {
	raw := syntheticLayoutJSON(t, 12, 140)
	if len(raw) <= 70*1024 {
		t.Fatalf("large fixture must exceed 70 KiB, got %d bytes", len(raw))
	}
	return raw
}

type settingsBytePage struct {
	Format     string `json:"format"`
	Tool       string `json:"tool"`
	Key        string `json:"key"`
	Offset     int    `json:"offset"`
	NextOffset int    `json:"next_offset"`
	TotalBytes int    `json:"total_bytes"`
	Complete   bool   `json:"complete"`
	Data       string `json:"data"`
}

// guardPages runs the guard at cap and follows next_offset. baseArgs (when non-nil)
// supplies the action/key/max_bytes kept on every continuation call.
func guardPages(t *testing.T, full string, cap int, baseArgs map[string]any) (string, []settingsBytePage) {
	t.Helper()
	var joined strings.Builder
	var pages []settingsBytePage
	offset := 0
	for page := 0; ; page++ {
		args := map[string]any{"action": "get", "key": "appearance.ui_placements"}
		for k, v := range baseArgs {
			args[k] = v
		}
		if page > 0 {
			args["offset"] = offset
		}
		rawArgs, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		res := proto.TextResult(full, false)
		guardToolResultWithLimit("persona_settings", &res, cap, json.RawMessage(rawArgs))
		got := res.Content[0].Text
		if len(got) > cap {
			t.Fatalf("page %d is %d bytes, over cap %d", page, len(got), cap)
		}
		var envelope settingsBytePage
		if err := json.Unmarshal([]byte(got), &envelope); err != nil {
			t.Fatalf("page %d is not valid JSON (isError=false): %v\n%.400s", page, err, got)
		}
		if envelope.Format != "json_byte_page" || envelope.TotalBytes != len(full) {
			t.Fatalf("page %d has unexpected envelope: %+v", page, envelope)
		}
		if envelope.Offset != offset {
			t.Fatalf("page %d offset = %d, want %d", page, envelope.Offset, offset)
		}
		pages = append(pages, envelope)
		joined.WriteString(envelope.Data)
		if envelope.Complete {
			if envelope.NextOffset != len(full) {
				t.Fatalf("final next_offset %d != total %d", envelope.NextOffset, len(full))
			}
			return joined.String(), pages
		}
		if envelope.NextOffset <= offset {
			t.Fatalf("no forward progress at offset %d", offset)
		}
		offset = envelope.NextOffset
		if page > 100000 {
			t.Fatal("too many pages")
		}
	}
}

func TestGuardPersonaSettingsJSONPagesAreValidAndLossless(t *testing.T) {
	full := largeLayoutJSON(t)

	// First call without args (as the fold/meta path or a direct guard test sees it).
	res := proto.TextResult(full, false)
	guardToolResultWithLimit("persona_settings", &res, defaultMCPMaxResultBytes)
	var first settingsBytePage
	if err := json.Unmarshal([]byte(res.Content[0].Text), &first); err != nil {
		t.Fatal(err)
	}
	if first.Format != "json_byte_page" || first.Offset != 0 || first.Complete {
		t.Fatalf("unexpected first page: %+v", first)
	}

	reconstructed, pages := guardPages(t, full, defaultMCPMaxResultBytes, nil)
	if reconstructed != full {
		t.Fatalf("reconstruction differs: %d vs %d bytes", len(reconstructed), len(full))
	}
	if !json.Valid([]byte(reconstructed)) {
		t.Fatal("reconstructed layout is not valid JSON")
	}
	if len(pages) < 2 {
		t.Fatalf("expected multiple pages for %d bytes, got %d", len(full), len(pages))
	}
}

func TestGuardPersonaSettingsRequestedMaxBytesPaginatesWhenGlobalFits(t *testing.T) {
	// Smaller than the 48 KiB global cap, so the old guard skipped it entirely.
	full := syntheticLayoutJSON(t, 2, 60)
	if len(full) >= defaultMCPMaxResultBytes {
		t.Fatalf("fixture %d bytes should fit the global cap", len(full))
	}
	const requested = 8192
	reconstructed, pages := guardPages(t, full, defaultMCPMaxResultBytes,
		map[string]any{"max_bytes": requested})
	if len(pages) < 2 {
		t.Fatalf("requested %d-byte pages: got %d pages for %d bytes", requested, len(pages), len(full))
	}
	for i, p := range pages[:len(pages)-1] {
		// The envelope overhead may leave a little less than requested.
		if len(p.Data) > requested {
			t.Fatalf("page %d data %d exceeds requested %d", i, len(p.Data), requested)
		}
	}
	if reconstructed != full {
		t.Fatalf("reconstruction differs: %d vs %d bytes", len(reconstructed), len(full))
	}
}

func TestGuardPersonaSettingsContinuationWithoutMaxBytes(t *testing.T) {
	// Value is between the requested page size and the global cap.
	full := syntheticLayoutJSON(t, 2, 60)
	if len(full) >= defaultMCPMaxResultBytes {
		t.Fatalf("fixture %d bytes should fit the global cap", len(full))
	}
	const requested = 8192

	var joined strings.Builder
	offset := 0
	for page := 0; ; page++ {
		args := map[string]any{"action": "get", "key": "appearance.ui_placements"}
		if page == 0 {
			args["max_bytes"] = requested
		} else {
			// Continuation deliberately omits max_bytes, as the documented
			// offset=next_offset repeat allows.
			args["offset"] = offset
		}
		rawArgs, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		res := proto.TextResult(full, false)
		guardToolResultWithLimit("persona_settings", &res, defaultMCPMaxResultBytes, json.RawMessage(rawArgs))
		got := res.Content[0].Text
		if page > 0 && got == full {
			t.Fatalf("continuation at offset %d returned the raw value instead of a page", offset)
		}
		var envelope settingsBytePage
		if err := json.Unmarshal([]byte(got), &envelope); err != nil {
			t.Fatalf("page %d invalid JSON: %v\n%.400s", page, err, got)
		}
		if envelope.Offset != offset {
			t.Fatalf("page %d offset = %d, want %d", page, envelope.Offset, offset)
		}
		joined.WriteString(envelope.Data)
		if envelope.Complete {
			if joined.String() != full {
				t.Fatalf("reconstruction differs: %d vs %d", joined.Len(), len(full))
			}
			return
		}
		if envelope.NextOffset <= offset {
			t.Fatalf("no forward progress at %d", offset)
		}
		offset = envelope.NextOffset
		if page > 100 {
			t.Fatal("too many pages")
		}
	}
}

func TestGuardPersonaSettingsSmallJSONUnchanged(t *testing.T) {
	small := `{"surfaces":{"main":{"rows":[["a","visible"]]}}}`
	res := proto.TextResult(small, false)
	guardToolResultWithLimit("persona_settings", &res, defaultMCPMaxResultBytes,
		json.RawMessage(`{"action":"get","key":"appearance.ui_placements"}`))
	if res.Content[0].Text != small {
		t.Fatalf("small response changed:\nwant %s\ngot  %s", small, res.Content[0].Text)
	}
}

func TestGuardPersonaSettings512ByteCapKeepsMeaningfulPages(t *testing.T) {
	full := largeLayoutJSON(t)
	reconstructed, pages := guardPages(t, full, minMCPMaxResultBytes, nil)
	if reconstructed != full {
		t.Fatalf("reconstruction differs: %d vs %d bytes", len(reconstructed), len(full))
	}
	// The short envelope must leave a real payload; one-rune pages would take
	// tens of thousands of calls.
	if len(pages) > 500 {
		t.Fatalf("got %d pages for %d bytes at 512-byte cap", len(pages), len(full))
	}
	for i, p := range pages[:len(pages)-1] {
		if len(p.Data) < 100 {
			t.Fatalf("page %d carries only %d data bytes", i, len(p.Data))
		}
	}
}

func TestGuardPersonaSettingsLongKeyAndTinyMaxBytesStayValidJSON(t *testing.T) {
	full := largeLayoutJSON(t)

	// A very long key cannot fit the envelope metadata: it is omitted, not clipped
	// into invalid JSON.
	reconstructed, pages := guardPages(t, full, minMCPMaxResultBytes,
		map[string]any{"key": strings.Repeat("k", 2000)})
	if reconstructed != full {
		t.Fatalf("long-key reconstruction differs: %d vs %d", len(reconstructed), len(full))
	}
	for i, p := range pages {
		if p.Key != "" {
			t.Fatalf("page %d kept oversized key (%d bytes)", i, len(p.Key))
		}
	}

	// A caller asking for an unusably small page size is clamped to the envelope
	// floor; every response remains valid JSON within the hard cap.
	res := proto.TextResult(full, false)
	guardToolResultWithLimit("persona_settings", &res, defaultMCPMaxResultBytes,
		json.RawMessage(`{"action":"get","key":"appearance.ui_placements","max_bytes":10}`))
	if len(res.Content[0].Text) > defaultMCPMaxResultBytes {
		t.Fatalf("page over global cap: %d", len(res.Content[0].Text))
	}
	var page settingsBytePage
	if err := json.Unmarshal([]byte(res.Content[0].Text), &page); err != nil {
		t.Fatalf("tiny max_bytes produced invalid JSON: %v\n%s", err, res.Content[0].Text)
	}
	if page.Complete || page.NextOffset <= 0 {
		t.Fatalf("expected a non-empty first page, got %+v", page)
	}
}

func TestGuardPersonaSettingsWriteAndTestKeepHeadTail(t *testing.T) {
	full := largeLayoutJSON(t)
	for _, action := range []string{"set", "add", "remove", "reset", "batch", "test"} {
		res := proto.TextResult(full, false)
		guardToolResultWithLimit("persona_settings", &res, defaultMCPMaxResultBytes,
			json.RawMessage(fmt.Sprintf(`{"action":%q,"key":"appearance.ui_placements","value":{}}`, action)))
		got := res.Content[0].Text
		if strings.Contains(got, `"format":"json_byte_page"`) {
			t.Fatalf("action %q must not get a continuation page", action)
		}
		if !strings.Contains(got, "persona_settings truncated: kept head+tail") {
			t.Fatalf("action %q lost the head+tail marker:\n%.400s", action, got)
		}
	}
}

func TestGuardPersonaSettingsErrorKeepsHeadTail(t *testing.T) {
	full := largeLayoutJSON(t)
	res := proto.ErrorResult("upstream failed", full, 0)
	guardToolResultWithLimit("persona_settings", &res, defaultMCPMaxResultBytes,
		json.RawMessage(`{"action":"get","key":"appearance.ui_placements"}`))
	if strings.Contains(res.Content[0].Text, `"format":"json_byte_page"`) {
		t.Fatal("error results must not be paged as success envelopes")
	}
	if !strings.Contains(res.Content[0].Text, "truncated: kept head+tail") {
		t.Fatalf("error result lost the head+tail marker:\n%.400s", res.Content[0].Text)
	}
}

func TestFoldedPersonaSettingsJSONPageThroughPersonaToolCall(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	t.Setenv("PERSONA_MCP_MAX_RESULT_BYTES", "")
	full := largeLayoutJSON(t)

	tools := append(foldMainLikeTools(), foldNodeTool{
		Name:         "persona_settings",
		Description:  "Read or change Persona settings.",
		InputSchema:  json.RawMessage(`{"type":"object","properties":{"action":{"type":"string"},"key":{"type":"string"},"offset":{"type":"integer"},"max_bytes":{"type":"integer"}}}`),
		DeferLoading: true,
	})
	listBody := foldReplyBody(t, "rev-44083", true, tools)
	callBody, err := json.Marshal(proto.TextResult(full, false))
	if err != nil {
		t.Fatal(err)
	}
	rec := installFoldRecorder(t, listBody, callBody)

	var joined strings.Builder
	offset := 0
	for pages := 0; ; pages++ {
		inner := map[string]any{"action": "get", "key": "appearance.ui_placements"}
		if pages > 0 {
			inner["offset"] = offset
		}
		res, rerr := handle(t.Context(), "test", foldCallRequest(t, foldCallTool,
			map[string]any{"name": "persona_settings", "arguments": inner}))
		if rerr != nil {
			t.Fatalf("fold call: %+v", rerr)
		}
		text, isError := foldResultText(t, res)
		if isError {
			t.Fatalf("folded call returned isError: %s", text)
		}
		var page settingsBytePage
		if err := json.Unmarshal([]byte(text), &page); err != nil {
			t.Fatalf("folded page %d invalid JSON: %v\n%.400s", pages, err, text)
		}
		if len(text) > defaultMCPMaxResultBytes {
			t.Fatalf("folded page %d over cap: %d", pages, len(text))
		}
		joined.WriteString(page.Data)
		if page.Complete {
			if joined.String() != full {
				t.Fatalf("folded reconstruction differs: %d vs %d", joined.Len(), len(full))
			}
			break
		}
		if page.NextOffset <= offset {
			t.Fatalf("no forward progress at %d", offset)
		}
		offset = page.NextOffset
		if pages > 1000 {
			t.Fatal("too many pages")
		}
	}

	// The guard must see the unpacked inner arguments (offset) on every page.
	calls := rec.callRequests()
	if len(calls) < 2 {
		t.Fatalf("want multiple mcp.call requests, got %d", len(calls))
	}
	lastCall := calls[len(calls)-1]
	var lastArgs struct {
		Offset int `json:"offset"`
	}
	argsRaw, err := json.Marshal(lastCall["args"])
	if err != nil {
		t.Fatalf("marshal last args: %v", err)
	}
	if err := json.Unmarshal(argsRaw, &lastArgs); err != nil {
		t.Fatalf("last args %s: %v", argsRaw, err)
	}
	if lastArgs.Offset != offset {
		t.Fatalf("last outgoing offset = %d, want %d", lastArgs.Offset, offset)
	}
}
