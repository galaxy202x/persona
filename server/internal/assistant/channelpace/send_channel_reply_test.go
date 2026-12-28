package channelpace_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
)

func TestSendChannelReplyMachinePrivacyBoundary(t *testing.T) {
	privateAnchor := assistantwire.ChannelAnchor{
		Contribution: "examplechat",
		ReplyTo:      "dm-msg",
		ChatID:       "dm-1",
		Private:      true,
		Sequence:     1,
	}
	groupAnchor := assistantwire.ChannelAnchor{
		Contribution: "examplechat",
		ReplyTo:      "group-msg",
		ChatID:       "group-1",
		Private:      false,
		Sequence:     2,
	}

	t.Run("private anchor passes canonical machine", func(t *testing.T) {
		anchors := channelroute.Anchors(nil).With("server", "m1", privateAnchor)
		var gotMachine string
		var noted [2]string
		_, err := channelpace.SendChannelReply(anchors, "server", "m1", false, json.RawMessage(`{"text":"hello"}`),
			func(m, sid, id string, orig assistantwire.ChannelAnchor) bool { return orig == privateAnchor },
			func(c string, reply channel.SendParams, machine string, cur func() bool) error {
				if !cur() {
					t.Fatal("expected anchor to remain current")
				}
				gotMachine = machine
				return nil
			},
			func(c, replyTo string) { noted = [2]string{c, replyTo} },
		)
		if err != nil {
			t.Fatal(err)
		}
		if gotMachine != "server" {
			t.Fatalf("machine = %q, want %q", gotMachine, "server")
		}
		if noted != [2]string{"examplechat", "dm-msg"} {
			t.Fatalf("noted = %v", noted)
		}
	})

	t.Run("non-private anchor passes empty machine", func(t *testing.T) {
		anchors := channelroute.Anchors(nil).With("server", "m1", groupAnchor)
		gotMachine := "unset"
		_, err := channelpace.SendChannelReply(anchors, "server", "m1", false, json.RawMessage(`{"text":"hello"}`),
			func(m, sid, id string, orig assistantwire.ChannelAnchor) bool { return orig == groupAnchor },
			func(c string, reply channel.SendParams, machine string, cur func() bool) error {
				gotMachine = machine
				return nil
			},
			func(string, string) {},
		)
		if err != nil {
			t.Fatal(err)
		}
		if gotMachine != "" {
			t.Fatalf("machine = %q, want empty for non-private anchor", gotMachine)
		}
	})

	t.Run("legacy persisted anchor without private flag passes empty machine", func(t *testing.T) {
		var anchors channelroute.Anchors
		if err := json.Unmarshal([]byte(`{"server/m1":{"contribution":"examplechat","reply_to":"legacy-msg","sequence":1}}`), &anchors); err != nil {
			t.Fatal(err)
		}
		gotMachine := "unset"
		_, err := channelpace.SendChannelReply(anchors, "server", "m1", false, json.RawMessage(`{"text":"hello"}`),
			func(m, sid, id string, orig assistantwire.ChannelAnchor) bool { return !orig.Private },
			func(c string, reply channel.SendParams, machine string, cur func() bool) error {
				gotMachine = machine
				return nil
			},
			func(string, string) {},
		)
		if err != nil {
			t.Fatal(err)
		}
		if gotMachine != "" {
			t.Fatalf("machine = %q, want empty for legacy anchor", gotMachine)
		}
	})

	t.Run("shared conversation isolates private and group anchors by anchor id", func(t *testing.T) {
		anchors := channelroute.Anchors(nil).With("server", "m1", privateAnchor).With("server", "m1", groupAnchor)
		for _, tc := range []struct {
			name        string
			anchor      assistantwire.ChannelAnchor
			wantMachine string
		}{
			{"private target", privateAnchor, "server"},
			{"group target", groupAnchor, ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				id := channelroute.AnchorID(tc.anchor.Contribution, tc.anchor.ReplyTo)
				args := fmt.Appendf(nil, `{"text":"hello","anchor":%q}`, id)
				gotMachine := "unset"
				_, err := channelpace.SendChannelReply(anchors, "server", "m1", false, args,
					func(m, sid, resolvedID string, orig assistantwire.ChannelAnchor) bool {
						return resolvedID == id && orig == tc.anchor
					},
					func(c string, reply channel.SendParams, machine string, cur func() bool) error {
						gotMachine = machine
						return nil
					},
					func(string, string) {},
				)
				if err != nil {
					t.Fatal(err)
				}
				if gotMachine != tc.wantMachine {
					t.Fatalf("machine = %q, want %q", gotMachine, tc.wantMachine)
				}
			})
		}
	})
}
