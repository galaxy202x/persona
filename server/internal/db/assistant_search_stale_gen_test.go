package db

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/nwverse/persona/server/internal/proto"
)

func searchQueryEnforcesStaleGenerationGuard(sql string) bool {
	lower := strings.ToLower(sql)
	return strings.Contains(lower, "not exists") &&
		strings.Contains(lower, "conversation_histories") &&
		strings.Contains(lower, "assistant_search_cursors") &&
		strings.Contains(lower, "logical_conversations") &&
		strings.Contains(lower, "coalesce(lc.history, ch.history) <> sc.history")
}

func openStaleGenSearchTestDB(t *testing.T, staleRow SearchHitRow) *DB {
	t.Helper()
	return openWriteTestDB(t, false, func(backend *pgproto3.Backend) {
		for {
			q := readWriteTestQuery(backend)
			if q == "" {
				return
			}
			withHits := strings.Contains(strings.ToLower(q), ", hits")
			fields := []pgproto3.FieldDescription{
				{Name: []byte("machine_id"), DataTypeOID: 25, DataTypeSize: -1},
				{Name: []byte("session_id"), DataTypeOID: 25, DataTypeSize: -1},
				{Name: []byte("seq"), DataTypeOID: 23, DataTypeSize: 4},
				{Name: []byte("item_id"), DataTypeOID: 25, DataTypeSize: -1},
				{Name: []byte("role"), DataTypeOID: 25, DataTypeSize: -1},
				{Name: []byte("ts"), DataTypeOID: 1184, DataTypeSize: 8},
				{Name: []byte("body"), DataTypeOID: 25, DataTypeSize: -1},
			}
			if withHits {
				fields = append(fields, pgproto3.FieldDescription{Name: []byte("hits"), DataTypeOID: 23, DataTypeSize: 4})
			}
			backend.Send(&pgproto3.RowDescription{Fields: fields})
			tag := "SELECT 0"
			if !searchQueryEnforcesStaleGenerationGuard(q) {
				vals := [][]byte{
					[]byte(staleRow.MachineID),
					[]byte(staleRow.SessionID),
					[]byte("1"),
					[]byte(staleRow.ItemID),
					[]byte(staleRow.Role),
					[]byte(staleRow.TS.UTC().Format("2006-01-02 15:04:05+00")),
					[]byte(staleRow.Body),
				}
				if withHits {
					vals = append(vals, []byte("1"))
				}
				backend.Send(&pgproto3.DataRow{Values: vals})
				tag = "SELECT 1"
			}
			backend.Send(&pgproto3.CommandComplete{CommandTag: []byte(tag)})
			backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
			if backend.Flush() != nil {
				return
			}
		}
	})
}

func TestSearchAssistantItemsAnyAndUserItemsBetweenExcludeStaleGeneration(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	stale := SearchHitRow{
		MachineID: "box",
		SessionID: "chat",
		Seq:       1,
		ItemID:    "old-1",
		Role:      "user",
		TS:        at,
		Body:      "retracted token",
		Hits:      1,
	}
	d := openStaleGenSearchTestDB(t, stale)

	if hits, err := d.SearchAssistantItems(ctx, []string{"box"}, []string{"chat"}, []string{"retracted"}, 5); err != nil || len(hits) != 0 {
		t.Fatalf("baseline SearchAssistantItems returned %+v, err=%v; want 0 hits", hits, err)
	}
	if hits, err := d.SearchAssistantItemsAny(ctx, []string{"box"}, []string{"chat"}, []string{"retracted", "token"}, 5); err != nil || len(hits) != 0 {
		t.Fatalf("SearchAssistantItemsAny leaked stale-generation row: hits=%+v err=%v", hits, err)
	}
	if hits, err := d.SearchUserItemsBetween(ctx, at.Add(-time.Minute), at.Add(time.Minute), 10); err != nil || len(hits) != 0 {
		t.Fatalf("SearchUserItemsBetween leaked stale-generation row: hits=%+v err=%v", hits, err)
	}
}

func TestSearchAssistantItemsAnyAndUserItemsBetweenStaleGenerationRealPostgres(t *testing.T) {
	d, _ := historyDB(t)
	ctx := context.Background()
	const m, s = "box", "chat"
	const word = "retractedgenalpha"
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	if err := d.PutConversationPage(ctx, ConversationPage{
		MachineID: m, SessionID: s, History: "h1",
		Revision: 100, FromSeq: 0, ThroughSeq: 1, Tail: true,
		Items: []proto.Item{historyItem("old-1", 1, word)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.PutSearchItems(ctx, m, s, "h1", 1, []SearchItemRow{{
		Seq: 1, ItemID: "old-1#0", Role: "user", TS: at, Body: word, Folded: word,
	}}, false); err != nil {
		t.Fatal(err)
	}
	// A legacy session without a conversation_histories row stays searchable.
	if err := d.PutSearchItems(ctx, m, "legacy", "", 1, []SearchItemRow{{
		Seq: 1, ItemID: "leg-1#0", Role: "user", TS: at.Add(time.Second), Body: "legacykeep", Folded: "legacykeep",
	}}, false); err != nil {
		t.Fatal(err)
	}

	// Precondition: both queries hit the live h1 message before generation switch.
	if hits, err := d.SearchAssistantItemsAny(ctx, []string{m}, []string{s}, []string{word, "other"}, 5); err != nil || len(hits) != 1 {
		t.Fatalf("precondition SearchAssistantItemsAny = %+v, %v; want 1 hit", hits, err)
	}
	if hits, err := d.SearchUserItemsBetween(ctx, at.Add(-time.Minute), at.Add(time.Minute), 10); err != nil || len(hits) != 2 {
		t.Fatalf("precondition SearchUserItemsBetween = %+v, %v; want 2 hits", hits, err)
	}

	// Switch durable history to h2 without running search reconciliation yet.
	if err := d.PutConversationPage(ctx, ConversationPage{
		MachineID: m, SessionID: s, History: "h2", ExpectedHistory: "h1",
		Revision: 101, FromSeq: 0, ThroughSeq: 0, Tail: false, Items: nil,
	}); err != nil {
		t.Fatal(err)
	}

	if hits, err := d.SearchAssistantItemsAny(ctx, []string{m}, []string{s}, []string{word, "other"}, 5); err != nil || len(hits) != 0 {
		t.Fatalf("SearchAssistantItemsAny leaked stale-generation hits: %+v, err=%v", hits, err)
	}
	hits, err := d.SearchUserItemsBetween(ctx, at.Add(-time.Minute), at.Add(time.Minute), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].SessionID != "legacy" {
		t.Fatalf("SearchUserItemsBetween after switch = %+v, want only legacy row", hits)
	}
}
