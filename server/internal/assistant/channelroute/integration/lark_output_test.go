//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/proto"
)

const outputWeb = "https://hub.example"

// outputHub is a hub whose owner speaks locale and whose web address comes from its hello, or from the bot's status
// alone as with an older hub.
type outputHub struct {
	*channelHub
	locale, web string
}

func (h outputHub) Hello(ctx context.Context) (assistant.Hello, error) {
	hello, err := h.channelHub.Hello(ctx)
	hello.Locale, hello.PublicURL = h.locale, h.web
	return hello, err
}

// DeviceCall answers with one computer that has the main conversation, another one and an agent.
func (outputHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	at := time.Now() // "just now" on the cards
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{"devices": []assistantwire.Device{{ID: "server", Name: "Server", Online: true, Home: "/home/u"}}})
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": []proto.Session{
			{MachineID: "server", SessionID: "m1", Assistant: true, Title: "Main", UpdatedAt: at},
			{MachineID: "server", SessionID: "c2", Assistant: true, Title: "Trip / plan", UpdatedAt: at.Add(-time.Second)},
			{MachineID: "server", SessionID: "a 1", Title: "Fix the login", Cwd: "/code", UpdatedAt: at}}})
	}
	return json.RawMessage(`{}`), nil
}

var clockTime = regexp.MustCompile(`\b\d\d:\d\d\b`)

// The bot sends the same bytes whichever side of larkhost.Host works out a card's links, language and
// fallback. testdata/lark_output.txt was recorded before the module took those over; only the time of day is masked.
// LARK_OUTPUT_UPDATE=1 records it again.
func TestLarkOutputIsUnchanged(t *testing.T) {
	needsLarkLayer(t)
	var got strings.Builder
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, own := range []bool{true, false} { // the web address is from the hub's hello, or from the bot's status
			hub := outputHub{channelHub: &channelHub{}, locale: locale}
			if own {
				hub.web = outputWeb + "/"
			}
			sent := make(chan string, 64)
			hub.onApp = func(call assistant.AppCall) (json.RawMessage, bool, error) {
				if call.AppID != assistantwire.AppFeishu {
					return nil, false, nil
				}
				if call.Method == assistantwire.FeishuStatusGet {
					raw, err := json.Marshal(assistantwire.FeishuStatus{Ready: true, Enabled: true, Owner: "ou_owner", PairedAt: time.Unix(100, 0), PublicURL: outputWeb,
						Features: assistantwire.FeishuFeatures{Main: true, Agents: true, Cards: true, Board: true, Workbench: true}})
					return raw, true, err
				}
				sent <- fmt.Sprintf("%s %s", call.Method, call.Params)
				return json.RawMessage(`{"message_id":"om_sent"}`), true, nil
			}
			store := &platformtest.MemStore{}
			store.SetRaw("assistant", []byte(`{"machine_id":"server","main":"m1","timezone":"Asia/Shanghai"}`))
			s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
			t.Cleanup(s.Close)
			for i, c := range []struct {
				text  string
				sends int
			}{{"/help", 1}, {"/list", 1}, {"/agents", 1}, {"/start", 1}, {"/status", 1}, {"/home", 2}, {"/inbox", 1}, {"/decisions", 1}, {"/new", 1}, {"/stpo", 1}} {
				var ev botcard.MessageEvent
				ev.Message.MessageID, ev.Message.ChatType, ev.Message.MessageType = fmt.Sprintf("om_%d", i), "p2p", "text"
				content, _ := json.Marshal(map[string]string{"text": c.text})
				ev.Message.Content, ev.Sender.SenderType = string(content), "user"
				raw, _ := json.Marshal(ev)
				if err := s.FeishuMessage(t.Context(), assistantwire.FeishuMessage{Event: raw}); err != nil {
					t.Fatal(err)
				}
				for range c.sends {
					select {
					case line := <-sent:
						fmt.Fprintf(&got, "%s own=%v %s %s\n", locale, own, c.text, clockTime.ReplaceAllString(line, "HH:MM"))
					case <-time.After(20 * time.Second):
						t.Fatalf("%s own=%v %s: nothing more was sent", locale, own, c.text)
					}
				}
			}
			select {
			case line := <-sent:
				t.Fatalf("%s own=%v: sent besides the record: %s", locale, own, line)
			default:
			}
		}
	}
	const file = "testdata/lark_output.txt"
	if os.Getenv("LARK_OUTPUT_UPDATE") != "" {
		if err := os.WriteFile(file, []byte(got.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	record, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	lines, want := strings.Split(got.String(), "\n"), strings.Split(string(record), "\n")
	if len(lines) != len(want) {
		t.Fatalf("%d sends, want %d", len(lines)-1, len(want)-1)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Errorf("send %d differs:\n got %s\nwant %s", i+1, lines[i], want[i])
		}
	}
}
