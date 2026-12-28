package feishu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMeetingActivityDecodeAcceptsNullArrayFields(t *testing.T) {
	t.Run("push payload with null transcript and chat arrays", func(t *testing.T) {
		raw := []byte(`{
			"meeting_id": "mt_null_1",
			"activity_event_type": "transcript_received",
			"transcript_received_items": null,
			"chat_received_items": null,
			"mentions": null
		}`)
		if _, err := ParseMeetingActivityEvents("ev_null_1", raw); err != nil {
			t.Fatalf("ParseMeetingActivityEvents rejected null array fields: %v", err)
		}
	})

	t.Run("push payload with chat item and null mentions", func(t *testing.T) {
		raw := []byte(`{
			"meeting_id": "mt_null_2",
			"activity_event_type": "chat_received",
			"mentions": null,
			"chat_received_items": [
				{"text": "hello", "msg_id": "om_null_1", "mentions": null}
			]
		}`)
		events, err := ParseMeetingActivityEvents("ev_null_2", raw)
		if err != nil {
			t.Fatalf("ParseMeetingActivityEvents rejected null mentions: %v", err)
		}
		if len(events) != 1 || events[0].Text != "hello" {
			t.Fatalf("unexpected events: %+v", events)
		}
	})

	t.Run("poll payload with null arrays", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_null", "expire": 7200})
			case "/open-apis/vc/v1/bots/events":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"meeting": map[string]any{"status": "ongoing"},
						"events": []any{
							map[string]any{
								"event_id": "ev_poll_null_1",
								"payload": map[string]any{
									"activity_event_type":       "chat_received",
									"transcript_received_items": nil,
									"chat_received_items": []any{
										map[string]any{"text": "polled", "msg_id": "om_null_2", "mentions": nil},
									},
									"mentions": nil,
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

		client := NewClient("cli_null", "sec_null", "feishu").WithBaseURL(srv.URL)
		events, _, ended, err := client.PollMeetingActivities(context.Background(), "mt_null_3", "")
		if err != nil {
			t.Fatalf("PollMeetingActivities rejected null array fields: %v", err)
		}
		if ended || len(events) != 1 || events[0].Text != "polled" {
			t.Fatalf("unexpected polled events: ended=%v events=%+v", ended, events)
		}
	})

	t.Run("poll payload with null events and null item arrays", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_null2", "expire": 7200})
			case "/open-apis/vc/v1/bots/events":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"meeting": map[string]any{"status": "ongoing"},
						"events":  nil,
						"items": []any{
							map[string]any{
								"event_id": "ev_poll_null_2",
								"payload": map[string]any{
									"activity_event_type":       "transcript_received",
									"transcript_received_items": nil,
									"chat_received_items":       nil,
									"mentions":                  nil,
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

		client := NewClient("cli_null2", "sec_null2", "feishu").WithBaseURL(srv.URL)
		if _, _, _, err := client.PollMeetingActivities(context.Background(), "mt_null_4", ""); err != nil {
			t.Fatalf("PollMeetingActivities rejected null events/item arrays: %v", err)
		}
	})
}
