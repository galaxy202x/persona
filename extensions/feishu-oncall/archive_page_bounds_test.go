package main

import (
	"context"
	"testing"
)

func TestArchiveReaderReadsLargeLegitimatePage(t *testing.T) {
	dbPath := setupTempArchiveDB(t, `
WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n < 100)
INSERT INTO messages (id, msg_id, chat_id, content, content_data, create_time)
SELECT n, 'om_'||n, 'oc_big', printf('%.*c', 50000, 'a'), '', 1797820000 FROM seq;
`)
	reader := newSQLitePyReader()
	msgs, err := reader.FetchMessagesAfter(context.Background(), dbPath, 0, 100)
	if err != nil {
		t.Fatalf("FetchMessagesAfter: %v", err)
	}
	if len(msgs) != 100 || len(msgs[99].Content) != 50000 {
		t.Fatalf("expected 100 rows of 50000 chars, got %d rows", len(msgs))
	}
}
