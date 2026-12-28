package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

func sessionPackingItem(t *testing.T, s *session, id, title string, packed bool) string {
	t.Helper()
	data := s.done("entity_write", rawArgs(t, map[string]any{"type": "pack", "title": title, "values": map[string]any{
		"trip": id, "packed": packed, "note": "Private source note",
	}}))
	return asStr(t, get(t, data, "id"))
}

func TestPackingComparisonPagingAndOneApprovedSelectionAtTheStoreBoundary(t *testing.T) {
	dir := t.TempDir()
	left, trip := travelSession(t, dir)
	response := left.done("entity_write", `{"type":"trip","title":"Previous","values":{"summary":"private trip summary"}}`)
	ref := asStr(t, get(t, response, "id"))
	for i := range 13 {
		sessionPackingItem(t, left, ref, fmt.Sprintf("Kit %02d", i), i != 12)
	}
	toPack := sessionPackingItem(t, left, trip, "Gloves", false)
	toUnpack := sessionPackingItem(t, left, trip, "Hat", true)
	sessionPackingItem(t, left, trip, "Kit 12", false)
	right := start(t, store.Open(dir))
	t.Cleanup(right.finish)
	disk := func() []byte {
		content, err := os.ReadFile(filepath.Join(dir, "spaces.json"))
		if err != nil {
			t.Fatal(err)
		}
		return content
	}
	original := disk()
	query := map[string]any{"trip_id": trip, "source_ids": []string{ref}}
	summary := left.done("trip_packing", rawArgs(t, query))
	if get(t, summary, "missing_names") != 12.0 || get(t, summary, "present_names") != 1.0 ||
		get(t, summary, "current", "items") != 3.0 || get(t, summary, "reference_trips", 0, "packed") != 12.0 {
		t.Fatal(summary)
	}
	revision := asStr(t, get(t, summary, "revision"))
	query["section"] = "missing"
	first := right.done("trip_packing", rawArgs(t, query))
	if get(t, first, "matches") != 12.0 || get(t, first, "next_offset") != 8.0 || len(asList(t, get(t, first, "candidates"))) != 8 {
		t.Fatal(first)
	}
	id1 := asStr(t, get(t, first, "candidates", 0, "copy_id"))
	query["offset"] = get(t, first, "next_offset")
	left.failed("trip_packing", rawArgs(t, query))
	query["revision"] = revision
	second := left.done("trip_packing", rawArgs(t, query))
	if len(asList(t, get(t, second, "candidates"))) != 4 || get(t, second, "candidates", 0, "title") != "Kit 08" {
		t.Fatal(second)
	}
	id2 := asStr(t, get(t, second, "candidates", 0, "copy_id"))
	query["packed_only"] = true
	right.failed("trip_packing", rawArgs(t, query))
	delete(query, "packed_only")
	delete(query, "offset")
	delete(query, "section")
	selection := map[string]any{"copy_ids": []string{id1, id2}, "pack_ids": []string{toPack}, "unpack_ids": []string{toUnpack}}
	query["changes"] = selection
	approval := left.done("trip_packing", rawArgs(t, query))
	if get(t, approval, "before", "packed") != 1.0 || get(t, approval, "after", "packed") != 1.0 ||
		get(t, approval, "after", "items") != 5.0 || len(asList(t, get(t, approval, "changes"))) != 4 ||
		get(t, approval, "changes", 0, "packed_after") != false || get(t, approval, "changes", 3, "action") != "unpack" {
		t.Fatal(approval)
	}
	for _, obj := range []any{summary, first, second, approval} {
		data, _ := json.Marshal(obj)
		if strings.Contains(strings.ToLower(string(data)), "private") {
			t.Fatal("leaked travel note", string(data))
		}
	}
	if !bytes.Equal(original, disk()) {
		t.Fatal("comparison or proposal changed disk")
	}
	left.failed("trip_packing_apply", rawArgs(t, query))
	query["preview"] = get(t, approval, "preview")
	selection["copy_ids"] = []string{id1}
	right.failed("trip_packing_apply", rawArgs(t, query))
	selection["copy_ids"] = []string{id1, id2}
	if !bytes.Equal(original, disk()) {
		t.Fatal("invalid selection changed the trip")
	}
	receipt := right.done("trip_packing_apply", rawArgs(t, query))
	if get(t, receipt, "after", "unpacked") != 4.0 || get(t, receipt, "changes", 0, "new_item_id") == id1 {
		t.Fatal(receipt)
	}
	saved := disk()
	left.failed("trip_packing_apply", rawArgs(t, query))
	current := left.done("trip_packing", rawArgs(t, map[string]any{"trip_id": trip, "section": "unpacked"}))
	if get(t, current, "matches") != 4.0 || get(t, current, "revision") == revision || !bytes.Equal(saved, disk()) {
		t.Fatal(current)
	}
	previous := left.done("trip_packing", rawArgs(t, map[string]any{"trip_id": ref}))
	if get(t, previous, "current", "items") != 13.0 || get(t, previous, "current", "packed") != 12.0 {
		t.Fatal(previous)
	}
}

func TestPackingReaderRejectsMixedSelectionsAndInventedScope(t *testing.T) {
	s, id := travelSession(t, t.TempDir())
	item := sessionPackingItem(t, s, id, "Book", false)
	before := s.done("trip_packing", fmt.Sprintf(`{"trip_id":%q}`, id))
	rev := asStr(t, get(t, before, "revision"))
	for _, extra := range []string{
		`"source_ids":[]`, `"source_ids":[null]`, `"source_ids":["other","other"]`, `"source_ids":"wrong"`,
		`"section":"unavailable"`, `"section":null`, `"Section":"all"`, `"offset":-1`, `"offset":1`, `"offset":8`,
		`"min_trips":0`, `"min_trips":1.5`, `"min_trips":7`, `"packed_only":true`, `"packed_only":"yes"`,
		`"changes":{}`, `"changes":{"pack_ids":[]}`, `"changes":{"copy_ids":["x"],"include_notes":true}`,
		`"revision":"stale"`, `"preview":"forged"`, `"trip_id":"other"`,
	} {
		s.failed("trip_packing", fmt.Sprintf(`{"trip_id":%q,%s}`, id, extra))
	}
	for _, extra := range []string{`"section":"summary"`, `"offset":0`, `"changes":{}`, `"extra":true`} {
		body := fmt.Sprintf(`{"trip_id":%q,"revision":%q,"changes":{"pack_ids":[%q]},%s}`, id, rev, item, extra)
		s.failed("trip_packing", body)
	}
	for _, section := range []string{"duplicates", "variants", "present", "all", "current", "unpacked"} {
		r := s.done("trip_packing", fmt.Sprintf(`{"trip_id":%q,"section":%q,"revision":%q}`, id, section, rev))
		want := 0.0
		if section == "current" || section == "unpacked" {
			want = 1
		}
		if get(t, r, "matches") != want {
			t.Fatal(section, r)
		}
	}
}
