package channelpace_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type endedHost struct {
	channelpace.HandlerHost
	lark, channel, away string
}

func (*endedHost) BackgroundLang() i18n.Lang { return i18n.En }
func (*endedHost) BoardChanged()             {}
func (*endedHost) ResolutionHow(_ i18n.Lang, ix proto.Interaction, _ proto.Resolution) string {
	return "how " + ix.ID + " ended"
}
func (h *endedHost) EndedLark(_ proto.Interaction, how string, _ bool)    { h.lark = how }
func (h *endedHost) EndedChannel(_ proto.Interaction, how string, _ bool) { h.channel = how }
func (h *endedHost) AwayChannel(ix proto.Interaction)                     { h.away = ix.ID }

// A plugin channel is told how a card ended in the words the Lark card gets; a card that may come back has not ended there.
func TestEndedChannelGetsTheResult(t *testing.T) {
	yes, ix := true, proto.Interaction{ID: "ix_1"}
	for name, c := range map[string]struct {
		r             *proto.Resolution
		channel, away string
	}{
		"answered":   {&proto.Resolution{Allow: &yes}, "how ix_1 ended", ""},
		"withdrawn":  {nil, channelpace.EndedHow(i18n.En, ix, nil, nil), ""},
		"unreadable": {&proto.Resolution{Dismiss: true, Reason: proto.DismissedUnreadable}, "", "ix_1"},
	} {
		h := &endedHost{}
		channelpace.EndedDispatch(h, ix, c.r)
		if h.channel != c.channel || h.away != c.away || c.away == "" && h.channel != h.lark || h.lark == "" {
			t.Errorf("%s: channel %q, away %q, Lark %q; want %q, %q", name, h.channel, h.away, h.lark, c.channel, c.away)
		}
	}
}
