package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Archive reads must work on the Python interpreters shipped by supported
// hosts, including versions before Python 3.11 where Connection.setlimit is
// unavailable.
func TestArchiveReaderReadsMessagesOnInstalledPython(t *testing.T) {
	dbPath := setupTempArchiveDB(t, `
INSERT INTO chats VALUES ('oc_demo_chat', 'Demo', 2);
INSERT INTO messages (id, msg_id, chat_id, chat_name, chat_type, sender_id, sender_name, msg_type, msg_type_name, content, content_data, create_time)
VALUES (7, 'om_demo_7', 'oc_demo_chat', 'Demo', 2, '1002', 'Li', 4, 'TEXT', 'hello', '{"_archive_mention_ids":["1001"]}', 1797820000);
`)
	reader := newSQLitePyReader()
	msgs, err := reader.FetchMessagesAfter(context.Background(), dbPath, 0, 10)
	if err != nil {
		t.Fatalf("FetchMessagesAfter: %v", err)
	}
	if len(msgs) != 1 || msgs[0].MsgID != "om_demo_7" || msgs[0].Content != "hello" {
		t.Fatalf("unexpected archive messages: %+v", msgs)
	}
	maxID, err := reader.MaxRowID(context.Background(), dbPath)
	if err != nil || maxID != 7 {
		t.Fatalf("MaxRowID=%d err=%v", maxID, err)
	}
}

func TestArchiveReaderReadsWithoutConnectionSetlimit(t *testing.T) {
	dbPath := setupTempArchiveDB(t, `
INSERT INTO messages (id, msg_id, chat_id, content, content_data)
VALUES (3, 'om_no_limit', 'oc_demo_chat', 'hello', '{"_archive_mention_ids":["1001"]}');
`)
	wrapper := filepath.Join(t.TempDir(), "python-no-setlimit")
	script := `#!/usr/bin/env python3
import sqlite3, sys
if len(sys.argv) < 5 or sys.argv[1] != "-I" or sys.argv[2] != "-c":
    sys.exit(2)
script = sys.argv[3]
sys.argv = [script] + sys.argv[4:]
_connect = sqlite3.connect
class _NoLimit:
    def __init__(self, conn):
        self._conn = conn
    def __getattr__(self, name):
        if name == "setlimit":
            raise AttributeError(name)
        return getattr(self._conn, name)
sqlite3.connect = lambda *a, **k: _NoLimit(_connect(*a, **k))
exec(compile(script, "<archive>", "exec"), {"__name__": "__main__"})
`
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	reader := newSQLitePyReader()
	reader.pythonBin = wrapper
	msgs, err := reader.FetchMessagesAfter(context.Background(), dbPath, 0, 10)
	if err != nil {
		t.Fatalf("FetchMessagesAfter without setlimit: %v", err)
	}
	if len(msgs) != 1 || msgs[0].MsgID != "om_no_limit" {
		t.Fatalf("unexpected archive messages: %+v", msgs)
	}
	maxID, err := reader.MaxRowID(context.Background(), dbPath)
	if err != nil || maxID != 3 {
		t.Fatalf("MaxRowID=%d err=%v", maxID, err)
	}
}
