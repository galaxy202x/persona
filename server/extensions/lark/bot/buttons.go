package bot

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

const cardActionTrigger = "card.action.trigger"

// cardActionEvent is the subset of the Feishu card callback envelope the bot needs.
type cardActionEvent struct {
	Header struct {
		EventType string `json:"event_type"`
		AppID     string `json:"app_id"`
	} `json:"header"`
	Event struct {
		Operator struct {
			OpenID string `json:"open_id"`
		} `json:"operator"`
		Action struct {
			Tag   string         `json:"tag"`
			Value map[string]any `json:"value"`
		} `json:"action"`
		Context struct {
			OpenMessageID string `json:"open_message_id"`
			OpenChatID    string `json:"open_chat_id"`
		} `json:"context"`
	} `json:"event"`
}

// renderCard builds Card JSON 2.0 with the host's actions in the same order. The card only carries the
// token and action id; the plugin decides nothing about the approval.
func renderCard(text string, ask *wire.ChannelAsk) (string, error) {
	elements := []any{
		map[string]any{"tag": "markdown", "content": text},
	}
	if ask != nil && len(ask.Actions) > 0 {
		columns := make([]any, 0, len(ask.Actions))
		for i, a := range ask.Actions {
			style := "default"
			if a.Destructive {
				style = "danger"
			} else if i == 0 {
				style = "primary"
			}
			button := map[string]any{
				"tag":  "button",
				"text": map[string]any{"tag": "plain_text", "content": a.Title},
				"type": style,
				"behaviors": []any{map[string]any{
					"type": "callback",
					"value": map[string]any{
						"token":  ask.Token,
						"action": a.ID,
					},
				}},
			}
			columns = append(columns, map[string]any{
				"tag": "column", "width": "weighted", "weight": 1, "elements": []any{button},
			})
		}
		elements = append(elements, map[string]any{
			"tag": "column_set", "flex_mode": "none", "horizontal_spacing": "8px", "columns": columns,
		})
	}
	card := map[string]any{
		"schema": "2.0",
		"config": map[string]any{"update_multi": true},
		"body":   map[string]any{"elements": elements},
	}
	raw, err := json.Marshal(card)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func (s *Service) handleCardAction(ctx context.Context, payload []byte) ([]byte, error) {
	var ev cardActionEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		return toast("error", s.message("invalid_callback")), nil
	}
	if ev.Header.AppID != s.cfg.appID {
		return nil, nil
	}
	operator := ev.Event.Operator.OpenID
	ownerID := s.cfg.identity.OwnerOpenID()
	if operator == "" || ownerID == "" || operator != ownerID {
		// The clicker is not the paired owner: do not report a press at all.
		return toast("warning", s.message("owner_only")), nil
	}

	token := stringValue(ev.Event.Action.Value["token"])
	action := stringValue(ev.Event.Action.Value["action"])
	messageID := ev.Event.Context.OpenMessageID
	if token == "" || action == "" || messageID == "" {
		// Forged or malformed callback: nothing to match against the host's question.
		return toast("error", s.message("invalid_callback")), nil
	}

	key := messageID + "\x00" + token + "\x00" + action
	confirmed := s.confirmArmed(key)

	res, err := s.press(ctx, wire.ChannelPressParams{
		Contribution: s.cfg.contribution,
		MessageID:    wire.ChannelMessageID(messageID),
		Token:        token,
		Action:       action,
		Owner:        true,
		Confirmed:    confirmed,
	})
	if err != nil {
		// The call failed: answering 500 lets the platform redeliver; the host's one-time action keeps it safe.
		return nil, err
	}

	text := strings.TrimSpace(res.Text)
	if text == "" {
		text = s.message("press_failed")
	}
	switch res.Status {
	case wire.ChannelPressStatusConfirm:
		s.armConfirm(key)
		return toast("info", text), nil
	case wire.ChannelPressStatusAnswered, wire.ChannelPressStatusProcessing:
		s.clearConfirm(key)
		return toast("success", text), nil
	case wire.ChannelPressStatusOver:
		s.clearConfirm(key)
		return toast("info", text), nil
	case wire.ChannelPressStatusRefused:
		// Keep the armed confirmation and the buttons; the host says this press did not count.
		return toast("warning", text), nil
	default:
		return toast("info", text), nil
	}
}

// press bounds the host call like receive, so a stuck host cannot hold the event loop or block later messages.
func (s *Service) press(ctx context.Context, p wire.ChannelPressParams) (wire.ChannelPressResult, error) {
	withTimeout, cancel := context.WithTimeout(ctx, s.cfg.pressTimeout)
	defer cancel()
	done := make(chan wire.ChannelPressResult, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := s.cfg.host.ChannelPress(withTimeout, p)
		if err != nil {
			errCh <- err
			return
		}
		done <- res
	}()
	select {
	case res := <-done:
		return res, nil
	case err := <-errCh:
		return wire.ChannelPressResult{}, err
	case <-withTimeout.Done():
		return wire.ChannelPressResult{}, withTimeout.Err()
	}
}

func (s *Service) armConfirm(key string) {
	s.confirmMu.Lock()
	defer s.confirmMu.Unlock()
	s.confirm[key] = struct{}{}
}

func (s *Service) confirmArmed(key string) bool {
	s.confirmMu.Lock()
	defer s.confirmMu.Unlock()
	_, ok := s.confirm[key]
	return ok
}

func (s *Service) clearConfirm(key string) {
	s.confirmMu.Lock()
	defer s.confirmMu.Unlock()
	delete(s.confirm, key)
}

func stringValue(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	default:
		return ""
	}
}

func toast(kind, content string) []byte {
	raw, _ := json.Marshal(map[string]any{
		"toast": map[string]string{"type": kind, "content": content},
	})
	return raw
}
