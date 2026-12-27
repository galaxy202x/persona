package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// queuedLines: a turn whose reply is followed by a reminder queued during it (a /rename's, a meta user line), with
// the turn's bookkeeping chained after that reminder, then a second turn. The first turn's prompt has meta context of
// its own before the reply.
const queuedLines = `{"type":"user","uuid":"u1","sessionId":"S","message":{"role":"user","content":"remember APPLE"}}
{"type":"user","uuid":"m0","parentUuid":"u1","isMeta":true,"sessionId":"S","message":{"role":"user","content":"<system-reminder>context for the prompt</system-reminder>"}}
{"type":"assistant","uuid":"a1","parentUuid":"m0","sessionId":"S","message":{"role":"assistant","content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn"}}
{"type":"system","subtype":"stop_hook_summary","uuid":"s1","parentUuid":"a1","sessionId":"S"}
{"type":"user","uuid":"q1","parentUuid":"s1","isMeta":true,"sessionId":"S","message":{"role":"user","content":"<system-reminder>The user named this session \"x\".</system-reminder>"}}
{"type":"system","subtype":"turn_duration","uuid":"t1","parentUuid":"q1","sessionId":"S"}
{"type":"user","uuid":"u2","parentUuid":"t1","sessionId":"S","message":{"role":"user","content":"remember BANANA"}}
{"type":"assistant","uuid":"a2","parentUuid":"u2","sessionId":"S","message":{"role":"assistant","content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn"}}
`

// A branch's copy ends on the reply, not on input queued after it (#23005): ending on a user line, the branch made
// Claude Code write a reply of its own ("No response requested.") when it was resumed, shown before the first message
// sent there. Meta context before the reply stays, and queued input that a later turn answered stays in a copy that
// goes on past it.
func TestForkLeavesInputQueuedAfterTheReplyOut(t *testing.T) {
	n, dir, id := forkFixture(t)
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(strings.ReplaceAll(queuedLines, `"S"`, `"`+id+`"`)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ at, want string }{
		{"a1#0", "u1,m0,a1,s1,custom-title"},
		{"a2#0", "u1,m0,a1,s1,q1,t1,u2,a2,custom-title"},
		{"", "u1,m0,a1,s1,q1,t1,u2,a2,custom-title"},
	} {
		newID, err := n.fork(context.Background(), id, c.at)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(readUUIDs(t, filepath.Join(dir, newID+".jsonl"), newID), ","); got != c.want {
			t.Errorf("at %q copied %s, want %s", c.at, got, c.want)
		}
	}
}
