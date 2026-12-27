package echomatch

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidSplitSpansConstructedCoalescedLine builds a coalesced line from a
// known send partition: each send brings unique words and a random number of
// images, each expressed as the bridge's text marker, a native image item, or
// both. The matcher must recover every send's items in order; an image-count
// error or a boundary bug leaves a later send untagged.
func TestRapidSplitSpansConstructedCoalescedLine(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nSends := rapid.IntRange(2, 6).Draw(rt, "sends")
		var sends []Send
		var items []proto.Item
		want := make([][]string, nSends)
		itemNo := 0
		for k := 0; k < nSends; k++ {
			images := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("images-%d", k))
			wordCount := rapid.IntRange(1, 2).Draw(rt, fmt.Sprintf("words-%d", k))
			words := make([]string, wordCount)
			for w := range words {
				words[w] = fmt.Sprintf("s%d%dc", k, w) +
					rapid.StringMatching(`[a-z]{2,5}`).Draw(rt, fmt.Sprintf("word-%d-%d", k, w))
			}
			sendText := strings.Join(words, " ")
			sends = append(sends, NewSend(sendText, "", images))

			var textParts []string
			for img := 0; img < images; img++ {
				useMarker := rapid.Bool().Draw(rt, fmt.Sprintf("marker-%d-%d", k, img))
				if useMarker {
					textParts = append(textParts, fmt.Sprintf(
						"[Image attached: /tmp/persona-tui-rapid-%d/image-%d-%d.png]", k, img, itemNo))
				} else {
					id := fmt.Sprintf("i%d", itemNo)
					items = append(items, proto.Item{
						ID: id, Role: "user", Kind: proto.KindImage,
					})
					want[k] = append(want[k], id)
					itemNo++
				}
			}
			textParts = append(textParts, strings.Join(words, " "))
			id := fmt.Sprintf("i%d", itemNo)
			items = append(items, proto.Item{
				ID: id, Role: "user", Kind: proto.KindText,
				Text: strings.Join(textParts, "\n\n"),
			})
			want[k] = append(want[k], id)
			itemNo++
		}

		spans := SplitSpans(items, sends, nil)
		if len(spans) != nSends {
			rt.Fatalf("SplitSpans returned %d spans, want %d: %v", len(spans), nSends, spans)
		}
		for k, ids := range spans {
			if strings.Join(ids, ",") != strings.Join(want[k], ",") {
				rt.Fatalf("send %d span = %v, want %v (all items: %+v)", k, ids, want[k], items)
			}
		}
	})
}

func TestRapidDecoratedPlanAndClipNoteEchoConsistency(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nSends := rapid.IntRange(2, 4).Draw(rt, "nSends")
		var sends []Send
		var items []proto.Item
		want := make([][]string, nSends)
		for k := 0; k < nSends; k++ {
			w1 := fmt.Sprintf("alpha%d", k) + rapid.StringMatching(`[a-z]{4,7}`).Draw(rt, fmt.Sprintf("w1-%d", k))
			w2 := fmt.Sprintf("beta%d", k) + rapid.StringMatching(`[a-z]{4,7}`).Draw(rt, fmt.Sprintf("w2-%d", k))
			plain := w1 + " " + w2
			planMode := rapid.Bool().Draw(rt, fmt.Sprintf("plan-%d", k))
			withReminder := rapid.Bool().Draw(rt, fmt.Sprintf("rem-%d", k))
			clipPage := rapid.Bool().Draw(rt, fmt.Sprintf("clip-%d", k))

			sends = append(sends, NewSend(plain, "", 0))
			body := plain
			if clipPage && len(w1) >= Prefix {
				body = w1 + clipNoteStart + " 10 bytes）"
			}
			if planMode {
				body = "/plan " + body
			}
			if withReminder {
				body = "<system-reminder>ctx</system-reminder>\n" + body
			}
			id := fmt.Sprintf("p%d", k)
			it := proto.Item{ID: id, Role: "user", Kind: proto.KindText, Text: body}
			if !Fits(sends[k], []proto.Item{it}, nil) {
				rt.Fatalf("Fits failed for send %q against item %q", plain, body)
			}
			items = append(items, it)
			want[k] = []string{id}
		}

		spans := SplitSpans(items, sends, nil)
		if len(spans) != nSends {
			rt.Fatalf("SplitSpans returned %d spans, want %d (items=%+v)", len(spans), nSends, items)
		}
		for k, ids := range spans {
			if strings.Join(ids, ",") != strings.Join(want[k], ",") {
				rt.Fatalf("span[%d] = %v, want %v", k, ids, want[k])
			}
		}
	})
}
