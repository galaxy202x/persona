package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/household/internal/imports"
	"github.com/nwverse/persona-extensions/extensions/household/internal/safefile"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestReceiptTrimmingKeepsPendingReservations(t *testing.T) {
	pending := toolReceipt{RequestID: "pending", Contribution: "household_save", ArgsHash: "h", Pending: true}
	committed := func(id string) toolReceipt {
		return toolReceipt{RequestID: id, Contribution: "household_save", ArgsHash: "h", ResultText: id}
	}
	got, err := trimReceipts([]toolReceipt{committed("c1"), pending, committed("c2"), committed("c3")}, 2, 0, "c3")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].RequestID != "pending" || got[1].RequestID != "c3" {
		t.Fatalf("trimmed = %+v, want pending and newest committed", got)
	}
	onlyPending := []toolReceipt{pending}
	raw, err := encodeReceipts(onlyPending)
	if err != nil {
		t.Fatal(err)
	}
	pendingLimit := int64(len(raw))
	keptRaw, err := encodeReceipts([]toolReceipt{pending, committed("c2")})
	if err != nil {
		t.Fatal(err)
	}
	keptLimit := int64(len(keptRaw))
	got, err = trimReceipts([]toolReceipt{committed("c1"), pending, committed("c2")}, 0, keptLimit, "c2")
	if err != nil || len(got) != 2 || got[0].RequestID != "pending" || got[1].RequestID != "c2" {
		t.Fatalf("byte trim = %+v, %v; want pending and kept entry", got, err)
	}
	if _, err := trimReceipts(onlyPending, 0, pendingLimit-1, ""); !errors.Is(err, safefile.ErrTooLarge) {
		t.Fatalf("over-limit pending trim = %v, want ErrTooLarge", err)
	}
	onlyRaw, err := encodeReceipts([]toolReceipt{committed("only")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := trimReceipts([]toolReceipt{committed("only")}, 0, int64(len(onlyRaw))-1, "only"); !errors.Is(err, safefile.ErrTooLarge) {
		t.Fatalf("over-limit kept entry trim = %v, want ErrTooLarge", err)
	}
	twoPending := []toolReceipt{pending, {RequestID: "pending2", Contribution: "household_save", ArgsHash: "h", Pending: true}}
	twoRaw, err := encodeReceipts(twoPending)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := trimReceipts(twoPending, 1, int64(len(twoRaw))-1, ""); !errors.Is(err, safefile.ErrTooLarge) {
		t.Fatalf("all-pending over count and bytes trim = %v, want ErrTooLarge", err)
	}
}

func TestReceiptBeginTrimsCommittedEntriesForRoom(t *testing.T) {
	dir := t.TempDir()
	rs := openReceiptStore(dir)
	rs.maxBytes = 1024
	record := func(id, text string) {
		t.Helper()
		if err := rs.record(toolReceipt{RequestID: id, Contribution: "household_save", ArgsHash: "h", ResultText: text}); err != nil {
			t.Fatal(err)
		}
	}
	record("c1", strings.Repeat("a", 380))
	record("c2", strings.Repeat("b", 380))
	if err := rs.begin(toolReceipt{RequestID: "p1", Contribution: "household_save", ArgsHash: "h"}); err != nil {
		t.Fatalf("begin near limit: %v", err)
	}
	if rec, found, err := rs.lookup("p1"); err != nil || !found || !rec.Pending {
		t.Fatalf("pending reservation = %+v found=%v err=%v", rec, found, err)
	}
	if _, found, err := rs.lookup("c1"); err != nil || found {
		t.Fatalf("oldest committed was not trimmed for room: found=%v err=%v", found, err)
	}
	if _, found, err := rs.lookup("c2"); err != nil || !found {
		t.Fatalf("newer committed was lost: found=%v err=%v", found, err)
	}
	if err := rs.record(toolReceipt{RequestID: "c3", Contribution: "household_save", ArgsHash: "h", ResultText: strings.Repeat("c", 380)}); err != nil {
		t.Fatalf("record while pending: %v", err)
	}
	if rec, found, err := rs.lookup("p1"); err != nil || !found || !rec.Pending {
		t.Fatalf("pending reservation was evicted by commit: %+v found=%v err=%v", rec, found, err)
	}
	reloaded := openReceiptStore(dir)
	if _, found, err := reloaded.lookup("p1"); err != nil || !found {
		t.Fatalf("reloaded pending reservation = found=%v err=%v", found, err)
	}
	if _, found, err := reloaded.lookup("c3"); err != nil || !found {
		t.Fatalf("reloaded newest receipt = found=%v err=%v", found, err)
	}
}

func legacyArgsDigest(t *testing.T, raw string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	canonical, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

func TestReceiptReplaysLegacyFloatHashAndVersionsNewHashes(t *testing.T) {
	dir := t.TempDir()
	args := `{"id":"item-1","amount":1.0}`
	legacy := receiptFile{Version: receiptFileVersion, Entries: []toolReceipt{{
		RequestID:    "legacy-1",
		Contribution: "household_use",
		ArgsHash:     legacyArgsDigest(t, args),
		ResultText:   `{"legacy":true}`,
		At:           time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	}}}
	raw, err := json.MarshalIndent(legacy, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, receiptFileName), append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	var changes int
	h := NewExtHandler(dir, store.Open(dir), imports.Open(dir), shanghai, func() { changes++ })
	out, err := callExt(t, h, "do", wire.MCPToolDoParams{
		Contribution: "household_use",
		Args:         wire.MCPToolArguments(json.RawMessage(args)),
		RequestID:    "legacy-1",
	})
	if err != nil || out.(wire.MCPToolCallResult).Text != `{"legacy":true}` || changes != 0 {
		t.Fatalf("legacy replay = %+v, err=%v, changes=%d", out, err, changes)
	}

	newArgs := `{"type":"item","title":"牛奶","values":{"qty":1.0}}`
	if _, err := callExt(t, h, "do", wire.MCPToolDoParams{
		Contribution: "household_save",
		Args:         wire.MCPToolArguments(json.RawMessage(newArgs)),
		RequestID:    "new-1",
	}); err != nil {
		t.Fatal(err)
	}
	rec, found, err := h.receipts.lookup("new-1")
	if err != nil || !found || rec.HashVersion != 0 {
		t.Fatalf("new receipt = %+v found=%v err=%v", rec, found, err)
	}
	if rec.ArgsHash != legacyArgsDigest(t, newArgs) || rec.ArgsHashV2 != exactArgsDigest(t, newArgs) || rec.ArgsHash == rec.ArgsHashV2 {
		t.Fatalf("persisted hashes = %+v, want legacy args_hash and exact args_hash_v2", rec)
	}
	if rawFile, err := os.ReadFile(filepath.Join(dir, receiptFileName)); err != nil || strings.Contains(string(rawFile), `"hash_version"`) {
		t.Fatalf("new receipts must omit hash_version: err=%v", err)
	}
	if _, err := callExt(t, h, "do", wire.MCPToolDoParams{
		Contribution: "household_save",
		Args:         wire.MCPToolArguments(json.RawMessage(`{"type":"item","title":"牛奶","values":{"qty":1}}`)),
		RequestID:    "new-1",
	}); extCode(err) != "conflict" {
		t.Fatalf("changed number spelling code = %q (%v), want conflict", extCode(err), err)
	}
}

func exactArgsDigest(t *testing.T, raw string) string {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err)
	}
	canonical, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

type legacyBinaryReceipt struct {
	RequestID    string    `json:"request_id"`
	Contribution string    `json:"contribution"`
	ArgsHash     string    `json:"args_hash"`
	ResultText   string    `json:"result_text"`
	At           time.Time `json:"at"`
	Pending      bool      `json:"pending,omitempty"`
}

// v47103Receipt is the immediately previous binary's receipt shape: it knows
// hash_version but ignores args_hash_v2.
type v47103Receipt struct {
	RequestID    string    `json:"request_id"`
	Contribution string    `json:"contribution"`
	ArgsHash     string    `json:"args_hash"`
	HashVersion  int       `json:"hash_version,omitempty"`
	ResultText   string    `json:"result_text"`
	At           time.Time `json:"at"`
	Pending      bool      `json:"pending,omitempty"`
}

func v47103ArgsMatch(rec v47103Receipt, raw json.RawMessage, currentV2 string) bool {
	if rec.ArgsHash == currentV2 {
		return true
	}
	if rec.HashVersion >= receiptHashVersion {
		return false
	}
	legacy, err := canonicalArgsHashLegacy(raw)
	return err == nil && rec.ArgsHash == legacy
}

func TestReceiptRollbackToImmediatePreviousBinaryReplays(t *testing.T) {
	cases := []struct {
		name string
		args string
		alt  string
	}{
		{"decimal one", `{"type":"item","title":"回滚一","values":{"qty":1.0}}`, `{"type":"item","title":"回滚一","values":{"qty":1}}`},
		{"decimal two", `{"type":"item","title":"回滚二","values":{"qty":2.50}}`, `{"type":"item","title":"回滚二","values":{"qty":2.5}}`},
		{"large integer", `{"type":"item","title":"大数","values":{"qty":9007199254740992}}`, `{"type":"item","title":"大数","values":{"qty":9007199254740993}}`},
		{"large integer rounded", `{"type":"item","title":"大数二","values":{"qty":9007199254740993}}`, `{"type":"item","title":"大数二","values":{"qty":9007199254740992}}`},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			h := NewExtHandler(dir, store.Open(dir), imports.Open(dir), shanghai, nil)
			reqID := wire.MCPToolRequestID(fmt.Sprintf("rb-%d", i))
			out, err := callExt(t, h, "do", wire.MCPToolDoParams{
				Contribution: "household_save",
				Args:         wire.MCPToolArguments(json.RawMessage(tc.args)),
				RequestID:    reqID,
			})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(dir, receiptFileName))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), `"hash_version"`) {
				t.Fatalf("new receipt wrote hash_version: %s", raw)
			}
			var file receiptFile
			if err := json.Unmarshal(raw, &file); err != nil || len(file.Entries) != 1 {
				t.Fatalf("file = %+v err=%v", file, err)
			}
			entry := file.Entries[0]
			legacy, exact := legacyArgsDigest(t, tc.args), exactArgsDigest(t, tc.args)
			if entry.HashVersion != 0 || entry.ArgsHash != legacy || entry.ArgsHashV2 != exact {
				t.Fatalf("entry = %+v, want HashVersion 0 and both hashes", entry)
			}
			var previous v47103Receipt
			if err := json.Unmarshal(mustJSON(t, entry), &previous); err != nil {
				t.Fatal(err)
			}
			if previous.HashVersion != 0 {
				t.Fatalf("previous binary sees hash_version=%d", previous.HashVersion)
			}
			if !v47103ArgsMatch(previous, json.RawMessage(tc.args), exact) {
				t.Fatal("rollback to the immediately previous binary rejected a valid replay")
			}
			var older legacyBinaryReceipt
			if err := json.Unmarshal(mustJSON(t, entry), &older); err != nil {
				t.Fatal(err)
			}
			if older.ArgsHash != legacy {
				t.Fatalf("older binary args_hash = %q, want %q", older.ArgsHash, legacy)
			}
			// The new binary replays the same args and still rejects a collision or changed spelling.
			replay, err := callExt(t, h, "do", wire.MCPToolDoParams{
				Contribution: "household_save",
				Args:         wire.MCPToolArguments(json.RawMessage(tc.args)),
				RequestID:    reqID,
			})
			if err != nil || replay.(wire.MCPToolCallResult).Text != out.(wire.MCPToolCallResult).Text {
				t.Fatalf("new replay = %v, err=%v", replay, err)
			}
			if _, err := callExt(t, h, "do", wire.MCPToolDoParams{
				Contribution: "household_save",
				Args:         wire.MCPToolArguments(json.RawMessage(tc.alt)),
				RequestID:    reqID,
			}); extCode(err) != "conflict" {
				t.Fatalf("changed args code = %q (%v), want conflict", extCode(err), err)
			}
		})
	}
}

func TestReceiptManualRollbackAcceptsLegacyArgsHash(t *testing.T) {
	dir := t.TempDir()
	args := `{"type":"item","title":"回滚","values":{"qty":1.0}}`
	h := NewExtHandler(dir, store.Open(dir), imports.Open(dir), shanghai, nil)
	if _, err := callExt(t, h, "do", wire.MCPToolDoParams{
		Contribution: "household_save",
		Args:         wire.MCPToolArguments(json.RawMessage(args)),
		RequestID:    "rollback-1",
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, receiptFileName))
	if err != nil {
		t.Fatal(err)
	}
	var file receiptFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Entries) != 1 {
		t.Fatalf("entries = %+v", file.Entries)
	}
	entry := file.Entries[0]
	if entry.ArgsHash != legacyArgsDigest(t, args) || entry.ArgsHashV2 != exactArgsDigest(t, args) {
		t.Fatalf("entry hashes = %+v", entry)
	}
	// An older binary ignores args_hash_v2 and hash_version and recomputes the float64 hash from args_hash.
	var old legacyBinaryReceipt
	if err := json.Unmarshal(mustJSON(t, entry), &old); err != nil {
		t.Fatal(err)
	}
	if old.ArgsHash != legacyArgsDigest(t, args) || old.ArgsHash != entry.ArgsHash {
		t.Fatalf("old binary args_hash = %q, want %q", old.ArgsHash, legacyArgsDigest(t, args))
	}
	if old.ArgsHash == exactArgsDigest(t, args) {
		t.Fatal("test fixture needs a number spelling whose legacy and exact hashes differ")
	}
	// The new binary still replays the same request after the receipt was written.
	if _, err := callExt(t, h, "do", wire.MCPToolDoParams{
		Contribution: "household_save",
		Args:         wire.MCPToolArguments(json.RawMessage(args)),
		RequestID:    "rollback-1",
	}); err != nil {
		t.Fatalf("new replay: %v", err)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestReceiptTransitionalV2RecordsRemainStrict(t *testing.T) {
	args := `{"amount":1.0}`
	exact := exactArgsDigest(t, args)
	legacy := legacyArgsDigest(t, args)
	transitional := toolReceipt{RequestID: "t", Contribution: "household_restock", ArgsHash: exact, HashVersion: receiptHashVersion}
	if !receiptArgsMatch(transitional, json.RawMessage(args), exact) {
		t.Fatal("transitional v2 record rejected its own exact hash")
	}
	otherExact := exactArgsDigest(t, `{"amount":1}`)
	if receiptArgsMatch(transitional, json.RawMessage(`{"amount":1}`), otherExact) {
		t.Fatal("transitional v2 record matched a different spelling")
	}
	old := toolReceipt{RequestID: "old", Contribution: "household_restock", ArgsHash: legacy}
	if !receiptArgsMatch(old, json.RawMessage(args), exact) {
		t.Fatal("legacy record rejected its float64 hash")
	}
	if receiptArgsMatch(old, json.RawMessage(`{"amount":2}`), exactArgsDigest(t, `{"amount":2}`)) {
		t.Fatal("legacy record matched different arguments")
	}
	oldExact := toolReceipt{RequestID: "old-exact", Contribution: "household_restock", ArgsHash: exact}
	if !receiptArgsMatch(oldExact, json.RawMessage(args), exact) {
		t.Fatal("old record with exact hash did not match current exact hash")
	}
}

func TestReceiptLargeIntegersNeverCollide(t *testing.T) {
	first := `{"amount":9007199254740992}`
	second := `{"amount":9007199254740993}`
	if legacyArgsDigest(t, first) != legacyArgsDigest(t, second) {
		t.Fatal("fixture must share a legacy float64 hash")
	}
	if exactArgsDigest(t, first) == exactArgsDigest(t, second) {
		t.Fatal("exact hashes collided for distinct large integers")
	}
	dir := t.TempDir()
	h := NewExtHandler(dir, store.Open(dir), imports.Open(dir), shanghai, nil)
	args := wire.MCPToolArguments(json.RawMessage(`{"type":"item","title":"大数","values":{"qty":` + `9007199254740992}}`))
	out, err := callExt(t, h, "do", wire.MCPToolDoParams{Contribution: "household_save", Args: args, RequestID: "big-1"})
	if err != nil {
		t.Fatal(err)
	}
	replay, err := callExt(t, h, "do", wire.MCPToolDoParams{Contribution: "household_save", Args: args, RequestID: "big-1"})
	if err != nil || replay.(wire.MCPToolCallResult).Text != out.(wire.MCPToolCallResult).Text {
		t.Fatalf("same large integer replay = %v, err=%v", replay, err)
	}
	colliding := wire.MCPToolArguments(json.RawMessage(`{"type":"item","title":"大数","values":{"qty":` + `9007199254740993}}`))
	if _, err := callExt(t, h, "do", wire.MCPToolDoParams{Contribution: "household_save", Args: colliding, RequestID: "big-1"}); extCode(err) != "conflict" {
		t.Fatalf("colliding large integer code = %q (%v), want conflict", extCode(err), err)
	}
}
