package apitest

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// The card half of the fake: creating an interactive card in someone's chat with the robot, updating it and pressing
// its buttons. It refuses what DingTalk's documentation does not allow (a value over 1 KB, no word on forwarding).

const (
	cardTemplate = "382e4302-551d-4880-bf29-a30acfab2e71.schema"
	maxCardValue = 1024
)

// CardAnswer is how the fake answers one card request instead of taking it.
type CardAnswer struct {
	Status int    // an HTTP status (0: 200)
	Code   string // DingTalk's error code with it
	Lose   bool   // take the request, then drop the connection
	Not    bool   // HTTP 200 whose body says that it was not done
	Vague  bool   // HTTP 200 whose body says nothing
}

// Card is a card in someone's chat as they see it.
type Card struct {
	StaffID string
	Forward bool
	Params  map[string]string
	Draws   int // how many updates it took
}

// CardButton is a button of a card.
type CardButton struct {
	Text    string `json:"text"`
	Color   string `json:"color"`
	ID      string `json:"id"`
	Request bool   `json:"request"`
}

// Text and Title are the card's; Buttons are those it shows. A card that was never finished shows none of them.
func (c Card) Text() string  { return c.Params["staticMsgContent"] }
func (c Card) Title() string { return c.Params["msgTitle"] }
func (c Card) Buttons() []CardButton {
	var full struct {
		Order      []string     `json:"order"`
		MsgButtons []CardButton `json:"msgButtons"`
	}
	if json.Unmarshal([]byte(c.Params["sys_full_json_obj"]), &full) != nil || !slices.Contains(full.Order, "msgButtons") {
		return nil
	}
	return full.MsgButtons
}

type cards struct {
	byID            map[string]*Card
	order           []string
	creates, draws  []CardAnswer
	createN, drawsN int
}

// AnswerCreates and AnswerDraws set how the next requests to create and to update a card are answered, in order.
func (f *Fake) AnswerCreates(a ...CardAnswer) { f.mu.Lock(); f.cards.creates = a; f.mu.Unlock() }
func (f *Fake) AnswerDraws(a ...CardAnswer)   { f.mu.Lock(); f.cards.draws = a; f.mu.Unlock() }

// CardRequests is how often a card was asked to be created and to be updated, whatever the answer.
func (f *Fake) CardRequests() (creates, draws int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cards.createN, f.cards.drawsN
}

// Cards are the ids of the cards delivered, in order; Card is one of them now.
func (f *Fake) Cards() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.cards.order)
}

func (f *Fake) Card(id string) Card {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.cards.byID[id]
	if c == nil {
		return Card{}
	}
	out := *c
	out.Params = maps.Clone(c.Params)
	return out
}

// Topics are what the latest Stream connection subscribed to.
func (f *Fake) Topics() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.topics)
}

func next(from *[]CardAnswer) (a CardAnswer) {
	if len(*from) > 0 {
		a, *from = (*from)[0], (*from)[1:]
	}
	return a
}

// answerCard answers a card request as a says; take is the request's effect and ok what its answer says. f.mu is held.
func answerCard(w http.ResponseWriter, a CardAnswer, take func(), ok any) {
	switch {
	case a.Status != 0:
		writeJSON(w, a.Status, map[string]string{"code": a.Code})
	case a.Lose:
		take()
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
	case a.Vague:
		take()
		writeJSON(w, http.StatusOK, map[string]any{})
	default:
		take()
		writeJSON(w, http.StatusOK, ok)
	}
}

func badCard(w http.ResponseWriter, why string) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"code": "param.error", "message": why})
}

func fits(params map[string]string) bool {
	for _, v := range params {
		if len(v) > maxCardValue {
			return false
		}
	}
	return true
}

func (f *Fake) createCard(w http.ResponseWriter, r *http.Request) {
	var in struct {
		CardTemplateID string `json:"cardTemplateId"`
		OutTrackID     string `json:"outTrackId"`
		CallbackType   string `json:"callbackType"`
		OpenSpaceID    string `json:"openSpaceId"`
		CardData       struct {
			CardParamMap map[string]string `json:"cardParamMap"`
		} `json:"cardData"`
		Space *struct {
			SupportForward *bool `json:"supportForward"`
		} `json:"imRobotOpenSpaceModel"`
		Deliver *struct {
			SpaceType string `json:"spaceType"`
		} `json:"imRobotOpenDeliverModel"`
	}
	if !f.authorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "InvalidAuthentication"})
		return
	}
	if !readJSON(r, &in) {
		badCard(w, "the body does not read")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cards.createN++
	staff, robot := strings.CutPrefix(in.OpenSpaceID, "dtv1.card//IM_ROBOT.")
	switch {
	case in.CardTemplateID != cardTemplate || in.CallbackType != "STREAM" || in.OutTrackID == "" || !robot || staff == "":
		badCard(w, "not a card for a chat with the robot")
		return
	case in.Space == nil || in.Space.SupportForward == nil || in.Deliver == nil || in.Deliver.SpaceType != "IM_ROBOT":
		badCard(w, "param.openDeliverModelError")
		return
	case f.cards.byID[in.OutTrackID] != nil || !fits(in.CardData.CardParamMap):
		badCard(w, "a used id, or a value over 1 KB")
		return
	}
	a := next(&f.cards.creates)
	take := func() {
		if a.Not {
			return
		}
		if f.cards.byID == nil {
			f.cards.byID = map[string]*Card{}
		}
		f.cards.byID[in.OutTrackID] = &Card{StaffID: staff, Forward: *in.Space.SupportForward, Params: in.CardData.CardParamMap}
		f.cards.order = append(f.cards.order, in.OutTrackID)
	}
	answerCard(w, a, take, map[string]any{"success": true, "result": map[string]any{"outTrackId": in.OutTrackID,
		"deliverResults": []map[string]any{{"spaceType": "IM_ROBOT", "spaceId": staff, "success": !a.Not, "errorMsg": "synthetic"}}}})
}

func (f *Fake) drawCard(w http.ResponseWriter, r *http.Request) {
	var in struct {
		OutTrackID string `json:"outTrackId"`
		CardData   struct {
			CardParamMap map[string]string `json:"cardParamMap"`
		} `json:"cardData"`
		Options struct {
			ByKey bool `json:"updateCardDataByKey"`
		} `json:"cardUpdateOptions"`
	}
	if !f.authorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "InvalidAuthentication"})
		return
	}
	if !readJSON(r, &in) {
		badCard(w, "the body does not read")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cards.drawsN++
	c := f.cards.byID[in.OutTrackID]
	if c == nil || !fits(in.CardData.CardParamMap) {
		badCard(w, "no such card, or a value over 1 KB")
		return
	}
	a := next(&f.cards.draws)
	take := func() {
		if a.Not {
			return
		}
		c.Draws++
		if !in.Options.ByKey {
			c.Params = map[string]string{}
		}
		maps.Copy(c.Params, in.CardData.CardParamMap)
	}
	answerCard(w, a, take, map[string]any{"success": !a.Not, "result": !a.Not})
}

// PressCard has staffID press the button buttonID of card id, in the callback frame messageID.
func (f *Fake) PressCard(t testing.TB, messageID, id, staffID, buttonID string) {
	t.Helper()
	content, _ := json.Marshal(map[string]any{"cardPrivateData": map[string]any{"actionIds": []string{buttonID}, "params": map[string]any{}}})
	f.PushCard(t, messageID, map[string]any{"type": "actionCallback", "outTrackId": id, "corpId": "ding-synthetic-corp", "userId": staffID, "userIdType": 1,
		"content": string(content)})
}

// PushCard sends a card callback with data as it is.
func (f *Fake) PushCard(t testing.TB, messageID string, data map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(data)
	f.Push(t, map[string]any{"specVersion": "1.0", "type": "CALLBACK", "time": time.Now().UnixMilli(),
		"headers": map[string]string{"topic": "/v1.0/card/instances/callback", "messageId": messageID, "contentType": "application/json"},
		"data":    string(raw)})
}
