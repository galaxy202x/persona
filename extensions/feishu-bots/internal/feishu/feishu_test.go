package feishu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestFrameRoundTrip(t *testing.T) {
	orig := &Frame{
		SeqID:   42,
		LogID:   999,
		Service: 7,
		Method:  FrameData,
		Headers: []Header{
			{Key: "type", Value: "event"},
			{Key: "message_id", Value: "om_123"},
			{Key: "sum", Value: "2"},
			{Key: "seq", Value: "0"},
		},
		PayloadEncoding: "utf-8",
		PayloadType:     "application/json",
		Payload:         []byte(`{"hello":"world"}`),
		LogIDNew:        "log_abc",
	}
	raw := orig.Marshal()
	got, err := UnmarshalFrame(raw)
	if err != nil {
		t.Fatalf("UnmarshalFrame failed: %v", err)
	}
	if got.SeqID != orig.SeqID || got.LogID != orig.LogID || got.Service != orig.Service || got.Method != orig.Method {
		t.Fatalf("header mismatch: got %+v want %+v", got, orig)
	}
	if got.Header("type") != "event" || got.Header("message_id") != "om_123" {
		t.Fatalf("headers lost: %+v", got.Headers)
	}
	if sum, ok := got.HeaderInt("sum"); !ok || sum != 2 {
		t.Fatalf("HeaderInt(sum) = %d, %v", sum, ok)
	}
	if string(got.Payload) != string(orig.Payload) || got.LogIDNew != orig.LogIDNew {
		t.Fatalf("payload mismatch: got %q / %q", got.Payload, got.LogIDNew)
	}
}

func TestExtractMeetingNo(t *testing.T) {
	cases := map[string]string{
		"https://vc.feishu.cn/j/123456789": "123456789",
		"123-456-789":                      "123456789",
		"meeting 987654321":                "987654321",
		"too-short-123":                    "",
	}
	for in, want := range cases {
		if got := ExtractMeetingNo(in); got != want {
			t.Errorf("ExtractMeetingNo(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClientTokenAndMessages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_test", "expire": 7200})
		case "/open-apis/bot/v3/info":
			if r.Header.Get("Authorization") != "Bearer tok_test" {
				t.Errorf("bad auth header: %s", r.Header.Get("Authorization"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "bot": map[string]string{"open_id": "ou_bot", "app_name": "TestBot"}})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "mt_999"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient("cli_1", "sec_1", "feishu").WithBaseURL(srv.URL)
	info, err := c.BotInfo(context.Background())
	if err != nil || info.OpenID != "ou_bot" {
		t.Fatalf("BotInfo = %+v, %v", info, err)
	}
	mid, err := c.BotJoinMeeting(context.Background(), "", "123456789", "")
	if err != nil || mid != "mt_999" {
		t.Fatalf("BotJoinMeeting = %q, %v", mid, err)
	}
}

func TestParseMeetingActivityEvent(t *testing.T) {
	t.Run("flat caption payload", func(t *testing.T) {
		raw := []byte(`{
			"event_id": "ev_cap_1",
			"meeting_id": "mt_100",
			"activity_event_type": "caption",
			"speaker_name": "Alice",
			"speaker_open_id": "ou_alice",
			"text": "Hey helper, summarize the latency issue",
			"timestamp": 1730000000000
		}`)
		got, err := ParseMeetingActivityEvent("hdr_ev_fallback", raw)
		if err != nil {
			t.Fatalf("ParseMeetingActivityEvent failed: %v", err)
		}
		if got.EventID != "ev_cap_1" || got.MeetingID != "mt_100" || got.SpeakerName != "Alice" || got.SpeakerOpenID != "ou_alice" {
			t.Fatalf("unexpected parsed fields: %+v", got)
		}
		if got.IsChat || got.IsBot || got.IsEnded {
			t.Fatalf("expected human live caption, got %+v", got)
		}
		if got.Timestamp.Unix() != 1730000000 {
			t.Fatalf("unexpected timestamp: %v", got.Timestamp)
		}
	})

	t.Run("nested chat message with JSON text and mentions", func(t *testing.T) {
		raw := []byte(`{
			"meeting": {"id": "mt_200"},
			"payload": {
				"activity_event_type": "chat_message",
				"sender": {"name": "Bob", "id": {"open_id": "ou_bob"}, "sender_type": "user"},
				"message": {
					"message_id": "om_chat_1",
					"message_type": "text",
					"content": "{\"text\":\"@_user_1 what was decided?\"}",
					"mentions": [{"key": "@_user_1", "name": "OpsBot", "id": {"open_id": "ou_bot"}}]
				},
				"create_time": "1730000010"
			}
		}`)
		got, err := ParseMeetingActivityEvent("hdr_2", raw)
		if err != nil {
			t.Fatalf("ParseMeetingActivityEvent failed: %v", err)
		}
		if got.MeetingID != "mt_200" || got.EventID != "om_chat_1" || !got.IsChat || got.IsBot {
			t.Fatalf("unexpected chat activity: %+v", got)
		}
		if got.Text != "@_user_1 what was decided?" {
			t.Fatalf("unexpected unwrapped text: %q", got.Text)
		}
		if len(got.Mentions) != 1 || got.Mentions[0].OpenID != "ou_bot" {
			t.Fatalf("unexpected mentions: %+v", got.Mentions)
		}
	})

	t.Run("bot self message and meeting ended", func(t *testing.T) {
		botRaw := []byte(`{
			"meeting_id": "mt_300",
			"activity_event_type": "chat_message",
			"sender_type": "app",
			"text": "I joined the meeting."
		}`)
		got, err := ParseMeetingActivityEvent("hdr_bot", botRaw)
		if err != nil {
			t.Fatalf("ParseMeetingActivityEvent failed: %v", err)
		}
		if !got.IsBot || got.EventID != "hdr_bot" {
			t.Fatalf("expected bot event with header event_id fallback, got %+v", got)
		}

		endRaw := []byte(`{"meeting_id": "mt_300", "activity_event_type": "meeting_ended"}`)
		endEv, err := ParseMeetingActivityEvent("hdr_end", endRaw)
		if err != nil {
			t.Fatalf("ParseMeetingActivityEvent ended failed: %v", err)
		}
		if !endEv.IsEnded {
			t.Fatalf("expected IsEnded=true, got %+v", endEv)
		}

		// Non-meeting sub-feature ended events (e.g. recording_ended, breakout_ended) must NOT mark the meeting ended.
		for _, nonMeetingEnd := range []string{"recording_ended", "share_screen_ended", "breakout_room_ended", "extended"} {
			raw := []byte(`{"meeting_id": "mt_300", "activity_event_type": "` + nonMeetingEnd + `"}`)
			ev, err := ParseMeetingActivityEvent("hdr_sub", raw)
			if err != nil {
				t.Fatalf("ParseMeetingActivityEvent(%s) failed: %v", nonMeetingEnd, err)
			}
			if ev.IsEnded {
				t.Fatalf("expected %q not to classify as meeting ended, got %+v", nonMeetingEnd, ev)
			}
		}

		// Ambiguous substrings like "pending" or "overtime" must NOT classify as ended meeting status.
		for _, liveOrAmbig := range []string{"pending", "attending", "overtime", "ongoing", "2", ""} {
			if IsEndedMeetingStatus(liveOrAmbig) {
				t.Fatalf("expected IsEndedMeetingStatus(%q) == false", liveOrAmbig)
			}
		}
		for _, endedStatus := range []string{"3", "ended", "finished", "meeting_ended", "end", "over"} {
			if !IsEndedMeetingStatus(endedStatus) {
				t.Fatalf("expected IsEndedMeetingStatus(%q) == true", endedStatus)
			}
		}
	})

	t.Run("polled MeetingEvent normalization", func(t *testing.T) {
		var polled MeetingEvent
		polled.EventID = "ev_poll_1"
		polled.EventType = "vc.bot.meeting_activity_v1"
		polled.Timestamp = "1730000020"
		polled.Payload.ActivityEventType = "chat_message"
		polled.Payload.SenderName = "Carol"
		polled.Payload.SenderOpenID = "ou_carol"
		polled.Payload.Content = `{"text":"@OpsBot status?"}`

		act := MeetingEventToActivity("mt_400", polled)
		if act.Source != "poll" || !act.IsChat || act.SpeakerName != "Carol" || act.Text != "@OpsBot status?" {
			t.Fatalf("unexpected normalized poll event: %+v", act)
		}
	})
}

func TestParseMeetingInvitedAndEnded(t *testing.T) {
	inviteRaw := []byte(`{
		"call_id": "call_live_1",
		"meeting": {
			"id": "7000123",
			"meeting_no": "123456789",
			"topic": "Weekly Review"
		},
		"inviter": {
			"id": "ou_owner",
			"user_type": 1,
			"user_name": "Alice"
		}
	}`)
	inv, err := ParseMeetingInvitedEvent(inviteRaw)
	if err != nil {
		t.Fatalf("ParseMeetingInvitedEvent failed: %v", err)
	}
	if inv.CallID != "call_live_1" || inv.MeetingID != "7000123" || inv.MeetingNo != "123456789" || inv.Topic != "Weekly Review" || inv.Inviter.OpenID != "ou_owner" || inv.InviterName != "Alice" {
		t.Fatalf("unexpected invite: %+v", inv)
	}

	endedRaw := []byte(`{"meeting": {"id": "7000123", "meeting_no": "123456789"}}`)
	ended, err := ParseMeetingEndedEvent(endedRaw)
	if err != nil {
		t.Fatalf("ParseMeetingEndedEvent failed: %v", err)
	}
	if ended.MeetingID != "7000123" || ended.MeetingNo != "123456789" {
		t.Fatalf("unexpected ended: %+v", ended)
	}
}

func TestBotJoinMeetingSendsMeetingNoAndCallIDWithRetry(t *testing.T) {
	prevSleep := joinRetrySleep
	joinRetrySleep = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() { joinRetrySleep = prevSleep })

	attempts := 0
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_test", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			attempts++
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			if attempts == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 121005, "msg": "meeting not exist yet"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"id": "7000888"}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient("cli_1", "sec_1", "feishu").WithBaseURL(srv.URL)
	mid, err := c.BotJoinMeeting(context.Background(), "call_9", "123456789", "")
	if err != nil || mid != "7000888" {
		t.Fatalf("BotJoinMeeting = %q, %v", mid, err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
	if gotBody["call_id"] != "call_9" || gotBody["join_type"] != float64(1) {
		t.Fatalf("unexpected join body: %+v", gotBody)
	}
	ident, _ := gotBody["join_identify"].(map[string]any)
	if ident["meeting_no"] != "123456789" {
		t.Fatalf("missing join_identify.meeting_no in %+v", gotBody)
	}
}

func TestPollMeetingActivitiesFeishuEventsShape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_test", "expire": 7200})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"page_token": "tok_next",
					"events": []any{
						map[string]any{
							"event_id": "ev_1",
							"payload": map[string]any{
								"activity_event_type": "transcript_received",
								"transcript_received_items": []any{
									map[string]any{
										"speaker":       map[string]any{"id": map[string]any{"open_id": "ou_alice"}, "user_name": "Alice"},
										"text":          "We should ship Friday.",
										"sentence_id":   "sent_1",
										"start_time_ms": 1730000001000,
									},
								},
							},
						},
						map[string]any{
							"event_id": "ev_2",
							"payload": map[string]any{
								"activity_event_type": "chat_received",
								"chat_received_items": []any{
									map[string]any{
										"sender":       map[string]any{"id": map[string]any{"open_id": "ou_bob"}, "user_name": "Bob"},
										"text":         "persona what did Alice say?",
										"msg_id":       "msg_chat_1",
										"message_type": "text",
										"time_ms":      1730000005000,
									},
								},
							},
						},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient("cli_1", "sec_1", "feishu").WithBaseURL(srv.URL)
	acts, next, ended, err := c.PollMeetingActivities(context.Background(), "mt_777", "")
	if err != nil {
		t.Fatalf("PollMeetingActivities failed: %v", err)
	}
	if next != "tok_next" || ended || len(acts) != 2 {
		t.Fatalf("unexpected result: next=%q ended=%v acts=%+v", next, ended, acts)
	}
	if acts[0].IsChat || acts[0].EventID != "sent_1" || acts[0].SpeakerName != "Alice" || acts[0].Text != "We should ship Friday." {
		t.Fatalf("unexpected transcript act: %+v", acts[0])
	}
	if !acts[1].IsChat || acts[1].EventID != "msg_chat_1" || acts[1].SpeakerName != "Bob" || acts[1].Text != "persona what did Alice say?" {
		t.Fatalf("unexpected chat act: %+v", acts[1])
	}
}

func TestBotMeetingReaction(t *testing.T) {
	var got map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_test", "expire": 7200})
		case "/open-apis/vc/v1/bots/message":
			_ = json.NewDecoder(r.Body).Decode(&got)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient("cli_1", "sec_1", "feishu").WithBaseURL(srv.URL)
	if err := c.BotMeetingReaction(context.Background(), "7000111", "THUMBSUP", "ack-1"); err != nil {
		t.Fatalf("BotMeetingReaction failed: %v", err)
	}
	if got["meeting_id"] != "7000111" || got["msg_type"] != "reaction" || got["content"] != "THUMBSUP" || got["uuid"] != "ack-1" {
		t.Fatalf("unexpected reaction payload: %+v", got)
	}
	if err := c.BotMeetingReaction(context.Background(), "7000111", "", ""); err == nil {
		t.Fatal("expected error when emoji_key is empty")
	}
}
