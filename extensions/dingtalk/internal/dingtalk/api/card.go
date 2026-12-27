package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"
)

// Interactive cards: one is created in the owner's chat with the robot, then drawn, as the official Python SDK does with
// the same template. Its buttons come back on CardTopic. Both calls need the app's permission to write card instances
// ("互动卡片实例写权限"). // i18n-ignore: the permission's name in DingTalk's console

// CardTopic is the topic of presses on the buttons of cards.
const CardTopic = "/v1.0/card/instances/callback"

// cardTemplate is DingTalk's own Markdown card with buttons. It is named only in the official SDK
// (dingtalk-stream-sdk-python, card_instance.py), not in the documentation.
const cardTemplate = "382e4302-551d-4880-bf29-a30acfab2e71.schema"

// MaxCardValue is how many bytes one value of a card may have: 1 KB in the documentation.
const MaxCardValue = 1000

// The template's flowStatus values (AICardStatus in the SDK).
const (
	cardProcessing = "1"
	cardFinished   = "3"
	cardFailed     = "5"
)

// ErrCardRefused: DingTalk answered that it did not deliver or change the card.
var ErrCardRefused = errors.New("DingTalk did not take the card")

// errCardUnclear: DingTalk's answer does not say whether the card was delivered.
var errCardUnclear = errors.New("DingTalk did not say whether the card was delivered")

// CardButton is a button of a card: ID comes back when it is pressed.
type CardButton struct{ ID, Text string }

// Card is what a card shows: a line of status over Markdown text, and buttons.
type Card struct {
	Title   string
	Text    string
	Buttons []CardButton
}

// Fits says whether DingTalk's limit lets the card be drawn whole.
func (c Card) Fits() bool {
	return len(c.Text) <= MaxCardValue && len(c.Title) <= MaxCardValue && len(layout(c.Buttons)) <= MaxCardValue
}

// layout is the template's description of what the card shows and of its buttons.
func layout(buttons []CardButton) string {
	type button struct {
		Text    string `json:"text"`
		Color   string `json:"color"`
		ID      string `json:"id"`
		Request bool   `json:"request"`
	}
	full := struct {
		Order   []string `json:"order"`
		Buttons []button `json:"msgButtons,omitempty"`
	}{Order: []string{"msgTitle", "staticMsgContent"}}
	if len(buttons) > 0 {
		full.Order = append(full.Order, "msgButtons")
	}
	for _, b := range buttons {
		full.Buttons = append(full.Buttons, button{Text: b.Text, Color: "blue", ID: b.ID, Request: true})
	}
	raw, _ := json.Marshal(full)
	return string(raw)
}

// CreateCard puts a new, still empty card in staffID's chat with the robot, which cannot be forwarded; summary is what the
// chat list shows of it. id names the card from then on and must be new: DingTalk ignores what a used one comes with.
func (c *Client) CreateCard(ctx context.Context, id, staffID, summary string) error {
	var out struct {
		Success *bool `json:"success"`
		Result  struct {
			DeliverResults []struct {
				Success  *bool  `json:"success"`
				ErrorMsg string `json:"errorMsg"`
			} `json:"deliverResults"`
		} `json:"result"`
	}
	if err := c.call(ctx, "/v1.0/card/instances/createAndDeliver", true, map[string]any{
		"cardTemplateId": cardTemplate,
		"outTrackId":     id,
		"callbackType":   "STREAM",
		"cardData":       map[string]any{"cardParamMap": map[string]string{"flowStatus": cardProcessing}},
		"openSpaceId":    "dtv1.card//IM_ROBOT." + staffID,
		"imRobotOpenSpaceModel": map[string]any{"supportForward": false,
			"lastMessageI18n": map[string]string{"ZH_CN": summary, "EN_US": summary, "JA_JP": summary}},
		"imRobotOpenDeliverModel": map[string]string{"spaceType": "IM_ROBOT", "robotCode": c.RobotCode()},
	}, &out); err != nil {
		return err
	}
	if out.Success != nil && !*out.Success {
		return ErrCardRefused
	}
	if len(out.Result.DeliverResults) == 0 {
		return errCardUnclear
	}
	for _, d := range out.Result.DeliverResults {
		switch {
		case d.Success == nil:
			return errCardUnclear
		case !*d.Success:
			return fmt.Errorf("%w: %s", ErrCardRefused, clip(d.ErrorMsg, 200))
		}
	}
	return nil
}

// DrawCard makes card id show card and nothing else. Doing it again changes nothing.
func (c *Client) DrawCard(ctx context.Context, id string, card Card) error {
	params := map[string]string{"flowStatus": cardFinished, "staticMsgContent": card.Text, "sys_full_json_obj": layout(card.Buttons)}
	if card.Title != "" {
		params["msgTitle"] = card.Title
	}
	return c.updateCard(ctx, id, params, false)
}

// FailCard ends a card that could not be drawn.
func (c *Client) FailCard(ctx context.Context, id string) error {
	return c.updateCard(ctx, id, map[string]string{"flowStatus": cardFailed}, false)
}

// SetCardTitle changes the title of card id and leaves the rest; SetCardButtons changes its title and its buttons.
func (c *Client) SetCardTitle(ctx context.Context, id, title string) error {
	return c.updateCard(ctx, id, map[string]string{"msgTitle": title}, true)
}

func (c *Client) SetCardButtons(ctx context.Context, id, title string, buttons []CardButton) error {
	return c.updateCard(ctx, id, map[string]string{"msgTitle": title, "sys_full_json_obj": layout(buttons)}, true)
}

func (c *Client) updateCard(ctx context.Context, id string, params map[string]string, byKey bool) error {
	var out struct{ Success, Result *bool }
	if err := c.request(ctx, http.MethodPut, "/v1.0/card/instances", true, map[string]any{
		"outTrackId":        id,
		"cardData":          map[string]any{"cardParamMap": params},
		"cardUpdateOptions": map[string]bool{"updateCardDataByKey": byKey},
	}, &out); err != nil {
		return err
	}
	if out.Success != nil && !*out.Success || out.Result != nil && !*out.Result {
		return ErrCardRefused
	}
	return nil
}

// ClipCard cuts s to what one value of a card holds, between characters.
func ClipCard(s string) string {
	if len(s) <= MaxCardValue {
		return s
	}
	end := MaxCardValue - len("…")
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + "…"
}

// CardPress is a press of a card's button: the card's id, who pressed (their staff id) and the button's ID.
type CardPress struct{ Card, User, Button string }

// ReadCardPress reads a CardTopic frame's data. Anything but one button of one card pressed by someone named is an error,
// which says what is wrong and nothing of what came.
//
// That a button's id is what actionIds brings is an inference from DingTalk's documentation and SDKs, which show both but
// not together for this template.
func ReadCardPress(data string) (CardPress, error) {
	var in struct {
		Type       string `json:"type"`
		OutTrackID string `json:"outTrackId"`
		UserID     string `json:"userId"`
		Content    string `json:"content"`
	}
	if json.Unmarshal([]byte(data), &in) != nil {
		return CardPress{}, errors.New("the callback does not read")
	}
	var content struct {
		CardPrivateData struct {
			ActionIDs []string `json:"actionIds"`
		} `json:"cardPrivateData"`
	}
	switch {
	case in.Type != "actionCallback":
		return CardPress{}, errors.New("the callback is of another type")
	case in.OutTrackID == "":
		return CardPress{}, errors.New("the callback names no card")
	case strings.TrimSpace(in.UserID) == "":
		return CardPress{}, errors.New("the callback names nobody")
	case json.Unmarshal([]byte(in.Content), &content) != nil:
		return CardPress{}, errors.New("the callback's content does not read")
	case len(content.CardPrivateData.ActionIDs) != 1 || content.CardPrivateData.ActionIDs[0] == "":
		return CardPress{}, fmt.Errorf("the callback names %d buttons", len(content.CardPrivateData.ActionIDs))
	}
	return CardPress{Card: in.OutTrackID, User: in.UserID, Button: content.CardPrivateData.ActionIDs[0]}, nil
}
