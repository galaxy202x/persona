package cardpolicy

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRoutedWakeAt(t *testing.T) {
	routedAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	held := routedAt.Add(time.Minute)
	if got := RoutedWakeAt(false, routedAt, held); !got.Equal(routedAt) {
		t.Fatalf("ordinary wake binds routedAt, got %v", got)
	}
	if got := RoutedWakeAt(true, routedAt, held); !got.Equal(held) {
		t.Fatalf("routed wake binds held, got %v", got)
	}
}

func TestRoutedWakeRetiresOnlyExactOccurrence(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	want := at
	cases := []struct {
		name             string
		done, owner      bool
		wakeTo, wakeCard string
		wakeAt           time.Time
		to, card         string
		wantAt           time.Time
		want             bool
	}{
		{"match", false, false, "conv1", "ix1", at, "conv1", "ix1", want, true},
		{"already done", true, false, "conv1", "ix1", at, "conv1", "ix1", want, false},
		{"owner answer", false, true, "conv1", "ix1", at, "conv1", "ix1", want, false},
		{"other chat", false, false, "other", "ix1", at, "conv1", "ix1", want, false},
		{"other card", false, false, "conv1", "ix2", at, "conv1", "ix1", want, false},
		{"other occurrence time", false, false, "conv1", "ix1", at.Add(time.Second), "conv1", "ix1", want, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RoutedWakeRetires(tc.done, tc.owner, tc.wakeTo, tc.wakeCard, tc.wakeAt, tc.to, tc.card, tc.wantAt); got != tc.want {
				t.Fatalf("RoutedWakeRetires = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWakeRecoverableWindow(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	fresh := now.Add(-time.Hour)
	old := now.Add(-CardWakeKeep - time.Minute)
	if !WakeRecoverable(false, "to", "to", fresh, now) {
		t.Fatal("a fresh undone wake is recoverable")
	}
	if WakeRecoverable(true, "to", "to", fresh, now) {
		t.Fatal("a done wake is not recoverable")
	}
	if WakeRecoverable(false, "other", "to", fresh, now) {
		t.Fatal("a wake for another chat is not recoverable")
	}
	if WakeRecoverable(false, "to", "to", old, now) {
		t.Fatal("a wake past the keep window is not recoverable")
	}
}

func TestCardWakeLatestInput(t *testing.T) {
	relay := proto.Item{Role: "user", Kind: proto.KindText, Text: prompts.RelayMessageText("review", nil, "relay-card")}
	output := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "reviewing"}
	for _, tc := range []struct {
		name string
		next proto.Item
		want string
	}{
		{"response", output, "relay-card"},
		{"tool result", proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "tool"}, "relay-card"},
		{"new wake", proto.Item{Wake: true}, ""},
		{"owner paste", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "owner", Text: relay.Text}, ""},
		{"queued", proto.Item{Role: "user", Kind: proto.KindText, Queued: true, Text: relay.Text}, ""},
		{"new relay without output", proto.Item{Role: "user", Kind: proto.KindText, Text: prompts.RelayMessageText("review", nil, "relay-next")}, "relay-next"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turns, latest := CardWakeTurns([]proto.Item{relay, output, tc.next})
			if latest != tc.want || len(turns["relay-card"]) == 0 {
				t.Fatalf("latest = %q, want %q with original turn preserved", latest, tc.want)
			}
		})
	}
}
