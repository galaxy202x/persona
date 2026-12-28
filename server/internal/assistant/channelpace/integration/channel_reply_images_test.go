//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func pngBytes() []byte {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewGray(image.Rect(0, 0, 4, 3)))
	return b.Bytes()
}

func jpegBytes() []byte {
	var b bytes.Buffer
	_ = jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 4, 3)), nil)
	return b.Bytes()
}

func sentImages(t *testing.T, send map[string]any) []channel.Blob {
	t.Helper()
	raw, _ := json.Marshal(send["images"])
	var out []channel.Blob
	if send["images"] != nil {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

type replyImagesHub struct {
	mu          sync.Mutex
	machineKind string
	home        string
	dir         string
	channelKind channel.Kind
	sends       []map[string]any
	deviceCalls []assistant.DeviceCall
	nextSession int
	sessions    []proto.Session
}

func newReplyImagesHub(machineKind, home, dir string, channelKind channel.Kind) *replyImagesHub {
	return &replyImagesHub{
		machineKind: machineKind,
		home:        home,
		dir:         dir,
		channelKind: channelKind,
		sessions: []proto.Session{{
			SessionID: "m1",
			MachineID: machine,
			Cwd:       filepath.Join(home, ".persona", dir),
			Assistant: true,
		}},
	}
}

func (h *replyImagesHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Owner:     "owner",
		Locale:    "en",
		Assistant: assistant.Placement{MachineID: machine},
	}, nil
}

func (h *replyImagesHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.deviceCalls = append(h.deviceCalls, call)
	switch call.Method {
	case assistantwire.DeviceDevicesList:
		return json.Marshal(map[string]any{
			"devices": []assistant.Device{{
				ID:        machine,
				Name:      machine,
				Kind:      h.machineKind,
				Home:      h.home,
				Online:    true,
				Reachable: true,
			}},
		})
	case assistantwire.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": slices.Clone(h.sessions)})
	case assistantwire.DeviceSessionGet:
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &p)
		for _, sess := range h.sessions {
			if sess.SessionID == p.SessionID {
				return json.Marshal(map[string]any{"ok": true, "session": sess})
			}
		}
		return json.Marshal(map[string]any{"ok": false})
	case assistantwire.DeviceSessionItems:
		return json.Marshal(map[string]any{"items": []proto.Item{}, "to_seq": 0})
	case assistantwire.DeviceChannelStart:
		var req assistantwire.ChannelStartRequest
		_ = json.Unmarshal(call.Params, &req)
		if req.ID == "" {
			return json.Marshal(assistantwire.ChannelStartResult{Epoch: "epoch-1"})
		}
		h.nextSession++
		sid := fmt.Sprintf("s%d", h.nextSession)
		sess := proto.Session{
			SessionID: sid,
			MachineID: machine,
			Cwd:       filepath.Join(h.home, ".persona", h.dir),
			Assistant: true,
		}
		h.sessions = append(h.sessions, sess)
		return json.Marshal(map[string]any{"ok": true, "session_id": sid, "session": sess})
	case assistantwire.DeviceAssistantSend:
		h.nextSession++
		sid := fmt.Sprintf("s%d", h.nextSession)
		sess := proto.Session{
			SessionID: sid,
			MachineID: machine,
			Cwd:       filepath.Join(h.home, ".persona", h.dir),
			Assistant: true,
		}
		h.sessions = append(h.sessions, sess)
		return json.Marshal(map[string]any{"ok": true, "session_id": sid, "session": sess})
	case assistantwire.DeviceSessionSendOnce:
		return json.Marshal(map[string]any{"ok": true})
	}
	return json.RawMessage(`{}`), nil
}

func (h *replyImagesHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsList:
		return json.Marshal(map[string]any{
			"channels": []channel.View{{
				ID:        "examplechat",
				Name:      "Example Chat",
				Kind:      h.channelKind,
				Source:    channel.SourcePlugin,
				Installed: true,
				State:     channel.StateConnected,
				Capabilities: channel.Capabilities{
					Format:    channel.FormatPlain,
					MaxText:   3500,
					Asks:      channel.AsksNone,
					Push:      true,
					ImagesOut: true,
				},
			}},
		})
	case call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsSend:
		var m map[string]any
		_ = json.Unmarshal(call.Params, &m)
		h.sends = append(h.sends, m)
		return json.RawMessage(`{}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func (*replyImagesHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*replyImagesHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*replyImagesHub) Broadcast(context.Context, assistant.Broadcast)           {}
func (*replyImagesHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*replyImagesHub) Tell(string, any) error                                   { return nil }
func (*replyImagesHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

func (h *replyImagesHub) snapshotSends() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.sends)
}

func (h *replyImagesHub) assertNoFileCalls(t *testing.T) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if i := slices.IndexFunc(h.deviceCalls, func(dc assistant.DeviceCall) bool {
		return strings.HasPrefix(dc.Method, "file.")
	}); i >= 0 {
		t.Errorf("asked %s of %s", h.deviceCalls[i].Method, h.deviceCalls[i].Device)
	}
}

func seedSettings(t *testing.T, store *platformtest.ChannelStore) {
	t.Helper()
	if err := store.PutSetting(t.Context(), "assistant", assistant.Settings{
		MachineID: machine,
		Main:      "m1",
	}); err != nil {
		t.Fatal(err)
	}
}

// Asynchronous channel_reply enforces the same local-picture privacy boundary as
// synchronous answers (#14462, #25063): only anchors verified as private replies
// on a local computer may attach PNG/JPEG files inside this manager's assistant
// directory. Group, topic, mention, unknown-kind named chats, remote machines,
// out-of-root/traversal paths, and legacy anchors without a private marker fail
// closed and fall back to text links.
func TestChannelReplySendsPicturesFromThisComputer(t *testing.T) {
	for _, c := range []struct {
		name, id, machine string
		chat              channel.Kind
		chatID            string
		topicID           string
		kind              channel.ChatKind
		dir               string
		fileName          string
		jpeg              bool
		outside           bool
		traversal         bool
		legacyJSON        bool
		forcePrivate      bool
		sent              bool
		wantMIME          string
	}{
		{name: "private channel with empty chat kind (PNG)", id: "assistant", machine: "local", chat: channel.KindIM, dir: "assistant", fileName: "chart.png", sent: true, wantMIME: "image/png"},
		{name: "private channel with empty chat kind (JPEG)", id: "assistant", machine: "local", chat: channel.KindIM, dir: "assistant", fileName: "photo.jpg", jpeg: true, sent: true, wantMIME: "image/jpeg"},
		{name: "direct chat with chat_id (PNG)", id: "assistant", machine: "local", chat: channel.KindIM, chatID: "dm-1", kind: channel.ChatKindDirect, dir: "assistant", fileName: "chart.png", sent: true, wantMIME: "image/png"},
		{name: "another manager reads its own directory", id: "m-0c1fd5", machine: "local", chat: channel.KindIM, dir: "assistant-m-0c1fd5", fileName: "chart.png", sent: true, wantMIME: "image/png"},
		{name: "another manager cannot read built-in directory", id: "m-0c1fd5", machine: "local", chat: channel.KindIM, dir: "assistant", fileName: "chart.png", sent: false},
		{name: "remote link machine refuses local read", id: "assistant", machine: "link", chat: channel.KindIM, dir: "assistant", fileName: "chart.png", sent: false},
		{name: "group chat refuses local read", id: "assistant", machine: "local", chat: channel.KindIM, chatID: "group-1", kind: channel.ChatKindGroup, dir: "assistant", fileName: "chart.png", sent: false},
		{name: "topic chat refuses local read", id: "assistant", machine: "local", chat: channel.KindIM, chatID: "group-1", topicID: "topic-1", kind: channel.ChatKindTopic, dir: "assistant", fileName: "chart.png", sent: false},
		{name: "mention channel refuses local read", id: "assistant", machine: "local", chat: channel.KindMention, dir: "assistant", fileName: "chart.png", sent: false},
		{name: "mention channel refuses even if anchor private bit were forced", id: "assistant", machine: "local", chat: channel.KindMention, dir: "assistant", fileName: "chart.png", forcePrivate: true, sent: false},
		{name: "unknown-kind named chat refuses local read", id: "assistant", machine: "local", chat: channel.KindIM, chatID: "named-chat", dir: "assistant", fileName: "chart.png", sent: false},
		{name: "path outside assistant directory refuses local read", id: "assistant", machine: "local", chat: channel.KindIM, dir: "assistant", fileName: "outside.png", outside: true, sent: false},
		{name: "parent traversal path refuses local read", id: "assistant", machine: "local", chat: channel.KindIM, dir: "assistant", fileName: "chart.png", traversal: true, sent: false},
		{name: "legacy persisted anchor without private marker fails closed", id: "assistant", machine: "local", chat: channel.KindIM, dir: "assistant", fileName: "chart.png", legacyJSON: true, sent: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			data := pngBytes()
			if c.jpeg {
				data = jpegBytes()
			}
			filePath := filepath.Join(home, ".persona", c.dir, "tmp-img", c.fileName)
			if c.outside {
				filePath = filepath.Join(home, c.fileName)
			}
			if err := errors.Join(
				os.MkdirAll(filepath.Dir(filePath), 0o700),
				os.MkdirAll(filepath.Join(home, ".persona", "assistant-m-0c1fd5"), 0o700),
				os.WriteFile(filePath, data, 0o600),
			); err != nil {
				t.Fatal(err)
			}
			refPath := filePath
			if c.traversal {
				refPath = filepath.Join(home, ".persona", c.dir, "tmp-img") + "/../tmp-img/" + c.fileName
			}

			var anchors channelroute.Anchors
			if c.legacyJSON {
				if err := json.Unmarshal([]byte(`{"server/m1":{"contribution":"examplechat","reply_to":"msg-1","sequence":1}}`), &anchors); err != nil {
					t.Fatal(err)
				}
			} else {
				ext := channel.Message{ID: "msg-1", ChatID: c.chatID, TopicID: c.topicID, ChatKind: c.kind}.PluginRunExt(channel.View{Kind: c.chat})
				private := channel.PrivateReply(ext)
				if c.forcePrivate {
					private = true
				}
				anchors = channelroute.Anchors(nil).With(machine, "m1", assistantwire.ChannelAnchor{
					Contribution: "examplechat",
					ReplyTo:      "msg-1",
					ChatID:       assistantwire.ChannelChatID(c.chatID),
					TopicID:      assistantwire.ChannelTopicID(c.topicID),
					Private:      private,
					Sequence:     1,
				})
			}

			store := &platformtest.ChannelStore{}
			seedSettings(t, store)
			raw, err := json.Marshal(map[string]any{"channel_anchor": anchors})
			if err != nil {
				t.Fatal(err)
			}
			store.SetRaw("channels.state", raw)

			hub := newReplyImagesHub(c.machine, home, c.dir, c.chat)
			s := assistant.New(assistant.Options{
				Hub:   hub,
				Store: func() assistant.Store { return store },
				Logf:  func(string, ...any) {},
				ID:    c.id,
			})
			t.Cleanup(s.Close)

			body := fmt.Sprintf("Here is the image.\n\n![chart](%s)", refPath)
			args, err := json.Marshal(map[string]string{"text": body})
			if err != nil {
				t.Fatal(err)
			}
			res := s.Tool(t.Context(), assistant.ToolCall{
				Name:      channelroute.ReplyTool,
				Arguments: args,
				MachineID: machine,
				SessionID: "m1",
			})
			if res.IsError {
				t.Fatalf("channel_reply error: %+v", res)
			}

			got := hub.snapshotSends()
			if len(got) != 1 {
				t.Fatalf("sent %d messages, want 1: %v", len(got), got)
			}
			pics, text := sentImages(t, got[0]), got[0]["text"]
			link := i18n.T("en", "assistant-channels_plugin.image_link", i18n.Args{"alt": i18n.Verbatim("chart"), "url": i18n.Verbatim(refPath)})
			wantText := map[bool]string{true: "Here is the image.", false: "Here is the image.\n\n" + link}[c.sent]
			if text != wantText {
				t.Fatalf("text = %q, want %q", text, wantText)
			}
			if c.sent {
				if len(pics) != 1 || pics[0].MIME != c.wantMIME {
					t.Fatalf("images = %+v, want 1 %s", pics, c.wantMIME)
				}
			} else if pics != nil {
				t.Fatalf("unexpected images attached: %d", len(pics))
			}
			hub.assertNoFileCalls(t)
		})
	}
}

// End-to-end delivery through channels_delivery.go persists ChannelAnchor.Private
// from channel.PrivateReply(turn.Run.Ext), and a subsequent asynchronous
// channel_reply attaches local assistant-directory images only when Private is true.
func TestChannelDeliveryPersistsAnchorPrivacyAndGuidesChannelReply(t *testing.T) {
	for _, tc := range []struct {
		name        string
		channelKind channel.Kind
		msg         channel.Message
		wantSession string
		wantPrivate bool
	}{
		{
			name:        "private channel with empty chat kind",
			channelKind: channel.KindIM,
			msg:         channel.Message{ID: "m-private", Text: "hello"},
			wantSession: "m1",
			wantPrivate: true,
		},
		{
			name:        "direct chat with chat_id",
			channelKind: channel.KindIM,
			msg:         channel.Message{ID: "m-direct", ChatID: "dm-1", ChatKind: channel.ChatKindDirect, Text: "hello"},
			wantSession: "m1",
			wantPrivate: true,
		},
		{
			name:        "group chat",
			channelKind: channel.KindIM,
			msg:         channel.Message{ID: "m-group", ChatID: "group-1", ChatKind: channel.ChatKindGroup, Text: "hello"},
			wantSession: "m1",
			wantPrivate: false,
		},
		{
			name:        "topic chat",
			channelKind: channel.KindIM,
			msg:         channel.Message{ID: "m-topic", ChatID: "group-1", TopicID: "topic-1", ChatKind: channel.ChatKindTopic, Text: "hello"},
			wantSession: "m1",
			wantPrivate: false,
		},
		{
			name:        "mention channel",
			channelKind: channel.KindMention,
			msg:         channel.Message{ID: "m-mention", Owner: new(true), Text: "hello"},
			wantSession: "s1",
			wantPrivate: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			imgPath := filepath.Join(home, ".persona", "assistant", "tmp-img", "chart.png")
			if err := errors.Join(
				os.MkdirAll(filepath.Dir(imgPath), 0o700),
				os.WriteFile(imgPath, pngBytes(), 0o600),
			); err != nil {
				t.Fatal(err)
			}

			store := &platformtest.ChannelStore{}
			seedSettings(t, store)
			hub := newReplyImagesHub("local", home, "assistant", tc.channelKind)
			s := assistant.New(assistant.Options{
				Hub:   hub,
				Store: func() assistant.Store { return store },
				Logf:  t.Logf,
				ID:    "assistant",
			})
			t.Cleanup(s.Close)

			rawMsg, err := json.Marshal(tc.msg)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.ChannelReceive(t.Context(), assistant.ChannelReceive{
				Channel: "examplechat",
				Message: rawMsg,
				Action:  "original-owner-action",
			}); err != nil {
				t.Fatalf("ChannelReceive: %v", err)
			}

			var saved struct {
				ChannelAnchor channelroute.Anchors `json:"channel_anchor"`
			}
			deadline := time.Now().Add(10 * time.Second)
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			var anchor assistantwire.ChannelAnchor
			var found bool
			for time.Now().Before(deadline) {
				if _, err := store.Setting(t.Context(), "channels.state", &saved); err == nil {
					anchor, found = saved.ChannelAnchor.Lookup(machine, tc.wantSession)
					if found {
						break
					}
				}
				select {
				case <-t.Context().Done():
					t.Fatal(t.Context().Err())
				case <-ticker.C:
				}
			}
			if !found {
				t.Fatalf("timed out waiting for anchor on %s/%s: %+v", machine, tc.wantSession, saved.ChannelAnchor)
			}
			if anchor.Private != tc.wantPrivate {
				t.Fatalf("anchor.Private = %v, want %v (anchor=%+v)", anchor.Private, tc.wantPrivate, anchor)
			}

			body := fmt.Sprintf("Follow-up result.\n\n![chart](%s)", imgPath)
			args, err := json.Marshal(map[string]string{"text": body})
			if err != nil {
				t.Fatal(err)
			}
			res := s.Tool(t.Context(), assistant.ToolCall{
				Name:      channelroute.ReplyTool,
				Arguments: args,
				MachineID: machine,
				SessionID: tc.wantSession,
			})
			if res.IsError {
				t.Fatalf("channel_reply error: %+v", res)
			}

			got := hub.snapshotSends()
			if len(got) != 1 {
				t.Fatalf("sent %d messages, want 1: %v", len(got), got)
			}
			pics := sentImages(t, got[0])
			if tc.wantPrivate {
				if len(pics) != 1 || pics[0].MIME != "image/png" {
					t.Fatalf("expected 1 PNG image, got %+v", pics)
				}
			} else if pics != nil {
				t.Fatalf("expected no local images for non-private anchor, got %d", len(pics))
			}
			hub.assertNoFileCalls(t)
		})
	}
}
