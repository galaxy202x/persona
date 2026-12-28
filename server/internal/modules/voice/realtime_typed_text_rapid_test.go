package voice

import (
	"fmt"
	"io"
	"log"
	"testing"
	"testing/synctest"

	"pgregory.net/rapid"
)

func TestRealtimeTypedTextProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// 0 = typed text, 1 = reply start, 2 = reply end.
		ops := rapid.SliceOfN(rapid.IntRange(0, 2), 1, 24).Draw(rt, "ops")

		synctest.Test(t, func(t *testing.T) {
			up := &recLink{left: -1}
			c := captionConversation(t)
			c.pl = &Plugin{logger: log.New(io.Discard, "", 0)}
			c.w = realtimeWire{}
			c.ready = true
			c.up = up

			frameCount := func(typ string) int {
				up.mu.Lock()
				defer up.mu.Unlock()
				n := 0
				for _, f := range up.frames {
					if f["type"] == typ {
						n++
					}
				}
				return n
			}

			replying := false
			deferred := false
			replySeq := 0
			activeReply := ""
			typedCount := 0
			wantCreates := 0

			for i, op := range ops {
				switch op {
				case 0:
					typedCount++
					if !c.sendUp(-1, typedFrames(c.w, fmt.Sprintf("msg-%d", typedCount))...) {
						t.Fatalf("step %d: sendUp failed", i)
					}
					if replying {
						deferred = true
					} else {
						wantCreates++
					}
				case 1:
					if !replying {
						replySeq++
						activeReply = fmt.Sprintf("resp_%d", replySeq)
						c.mu.Lock()
						c.handle(0, event{kind: evReply, id: activeReply})
						c.mu.Unlock()
						replying = true
					}
				case 2:
					if replying {
						c.mu.Lock()
						c.handle(0, event{kind: evTurnEnd, id: activeReply})
						c.mu.Unlock()
						synctest.Wait()
						replying = false
						if deferred {
							wantCreates++
							deferred = false
						}
					}
				}

				if got := frameCount("conversation.item.create"); got != typedCount {
					t.Fatalf("step %d: conversation.item.create count=%d, want %d", i, got, typedCount)
				}
				if got := frameCount("response.create"); got != wantCreates {
					t.Fatalf("step %d: response.create count=%d, want %d (replying=%v deferred=%v)", i, got, wantCreates, replying, deferred)
				}
			}

			// Other dialects must preserve their single-frame typed delivery without response.create.
			for _, w := range []wire{liveWire{}, codexWire{}, fakeWire{}, pipelineWire{}, &volcWire{}} {
				got := typedFrames(w, "hello")
				if len(got) != 1 {
					t.Fatalf("typedFrames(%T) len=%d, want 1", w, len(got))
				}
				if m, ok := got[0].(map[string]any); ok && m["type"] == "response.create" {
					t.Fatalf("typedFrames(%T) unexpectedly emitted response.create", w)
				}
			}
		})
	})
}
