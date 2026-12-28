package store

import (
	"encoding/json"
	"time"
)

// KBSync stores only explicitly written-back fields and Hub receipts, without mirroring native projects.
type KBSync struct {
	ID, Target            string
	At                    time.Time
	Fields, Held, Ignored []string
	Before, After         map[string]json.RawMessage
	Undone                bool
	UndoMode              string
	UndoneAt              time.Time
}
