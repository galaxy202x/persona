package channelpace

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A choice of sender is numbered in full in the text, in the order of its buttons, so that two whose names start alike
// can be told apart. Where the full names cannot tell them apart either, no button sends: the app has the card.
func TestSendersAreToldApart(t *testing.T) {
	long := strings.Repeat("Customer support ", 3)
	for name, c := range map[string]struct {
		senders []proto.SenderOption
		list    string // "": the app
		titles  string
	}{
		"short":             {[]proto.SenderOption{{Key: "a", Label: "Bot"}, {Key: "b", Label: "Me"}}, "1. Bot\n2. Me", "1. Bot|2. Me"},
		"one":               {[]proto.SenderOption{{Key: "a", Label: "Bot"}}, "1. Bot", "1. Bot"},
		"long, same start":  {[]proto.SenderOption{{Key: "a", Label: long + "Berlin"}, {Key: "b", Label: long + "Tokyo"}}, "1. " + long + "Berlin\n2. " + long + "Tokyo", "1. Customer support…|2. Customer support…"},
		"same name, detail": {[]proto.SenderOption{{Key: "a", Label: "Bot", Detail: "Team A"}, {Key: "b", Label: "Bot", Detail: "Team B"}}, "1. Bot — Team A\n2. Bot — Team B", "1. Bot|2. Bot"},
		"one unusable":      {[]proto.SenderOption{{Key: "off", Label: "Off", Disabled: true}, {Key: "a", Label: "Bot"}, {Key: "b", Label: "Me"}}, "1. Bot\n2. Me", "1. Bot|2. Me"},
		"same name":         {[]proto.SenderOption{{Key: "a", Label: "Bot"}, {Key: "b", Label: "Bot"}}, "", ""},
		"same but for case": {[]proto.SenderOption{{Key: "a", Label: "Bot", Detail: "Team"}, {Key: "b", Label: " bot ", Detail: "team"}}, "", ""},
		"like an unusable":  {[]proto.SenderOption{{Key: "a", Label: "Bot"}, {Key: "b", Label: "Bot", Disabled: true}}, "", ""},
		"no name":           {[]proto.SenderOption{{Key: "a", Label: "Bot"}, {Key: "b", Label: " "}}, "", ""},
		"more than fit":     {[]proto.SenderOption{{Key: "a", Label: "A"}, {Key: "b", Label: "B"}, {Key: "c", Label: "C"}, {Key: "d", Label: "D"}, {Key: "e", Label: "E"}, {Key: "f", Label: "F"}}, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			ix := buttonCard(proto.IxPermission, func(ix *proto.Interaction) { ix.SenderOptions, ix.DefaultSender = c.senders, "a" })
			a := channel.NewAsk("examplechat", ix, buttonsAt)
			text, waits, got := ButtonAsk(i18n.En, ix, a, false, uiTool)
			token := channel.AskToken("examplechat", ix.ID, ix.CreatedAt)
			if c.list == "" {
				if !waits || got != nil || !strings.Contains(text, "needs the app") {
					t.Fatalf("waits %v, buttons %q, text %q", waits, ids(got), text)
				}
				if r, done, _ := channel.ReadAnswer(i18n.En, a, "allow"); done {
					t.Fatalf("a typed yes sent it: %+v", r)
				}
				for i := range c.senders {
					if r, _, ok := ButtonPress(i18n.En, "examplechat", ix, 0, false, uiTool, token, "s"+string(rune('0'+i)), true); ok {
						t.Fatalf("a press sent it: %+v", r)
					}
				}
				return
			}
			if !strings.HasSuffix(text, "\n\nSend as:\n"+c.list) {
				t.Fatalf("text %q, want the list %q at its end", text, c.list)
			}
			var titles []string
			for _, x := range got.Actions[:len(got.Actions)-1] {
				if utf8.RuneCountInString(x.Title) > maxActionTitle {
					t.Errorf("title %q is too long", x.Title)
				}
				titles = append(titles, x.Title)
				r, _, ok := ButtonPress(i18n.En, "examplechat", ix, 0, false, uiTool, token, x.ID, false)
				if want := c.senders[x.ID[1]-'0'].Key; !ok || r.SelectedSender != want {
					t.Errorf("%s sends as %q, want %q", x.Title, r.SelectedSender, want)
				}
			}
			if strings.Join(titles, "|") != c.titles {
				t.Errorf("titles %q, want %q", titles, c.titles)
			}
		})
	}
}
