package runtimeextras

import (
	"encoding/json"
	"testing"
)

func TestQueuedAfterReply(t *testing.T) {
	queued, replied := int64(-1), false
	steps := []struct {
		typ, meta, sidechain string
		at                   int64
		queued               int64
		replied              bool
	}{
		{`"user"`, "", "", 0, -1, false},          // a prompt
		{`"user"`, "true", "", 10, -1, false},     // its context: no reply yet
		{`"assistant"`, "", "", 20, -1, true},     // the reply
		{`"assistant"`, "", "true", 30, -1, true}, // a subagent's line changes nothing
		{`"system"`, "", "", 40, -1, true},        // bookkeeping
		{`"user"`, "true", "", 50, 50, true},      // queued after the reply
		{`"user"`, "true", "", 60, 50, true},      // more of it: still from the first
		{`"system"`, "", "", 70, 50, true},        // bookkeeping chained after it
		{`"user"`, "", "", 80, -1, false},         // the next prompt answers nothing yet
		{`"assistant"`, "", "", 90, -1, true},     // its reply
		{`"user"`, "", "", 100, -1, false},        // a tool's result
		{`"user"`, "true", "", 110, -1, false},    // meta after it: a reply would answer both
	}
	for i, s := range steps {
		e := map[string]json.RawMessage{"type": json.RawMessage(s.typ)}
		if s.meta != "" {
			e["isMeta"] = json.RawMessage(s.meta)
		}
		if s.sidechain != "" {
			e["isSidechain"] = json.RawMessage(s.sidechain)
		}
		queued, replied = QueuedAfterReply(e, s.at, queued, replied)
		if queued != s.queued || replied != s.replied {
			t.Fatalf("step %d: queued %d replied %v, want %d %v", i, queued, replied, s.queued, s.replied)
		}
	}
}
