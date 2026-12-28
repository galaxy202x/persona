package botcodec

import (
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strconv"

	"github.com/nwverse/persona/server/extensions/lark/botcodec/internal/wire"
)

// CardKit embeds Card JSON 2.0 as a string in both create and update.
func cardData(card string) map[string]string {
	return map[string]string{"type": "card_json", "data": card}
}

// CardCreate encodes a new card entity.
func CardCreate(card string) []byte {
	b, _ := json.Marshal(cardData(card))
	return b
}

type CardWrite = wire.CardWrite

// CardUpdate encodes a replacement for the entire card.
func CardUpdate(id, card string, seq int64) CardWrite {
	return cardWrite(id, "", seq, "card", cardData(card))
}

// CardStream encodes the full text of one streaming element.
func CardStream(id, element, text string, seq int64) CardWrite {
	suffix := "/elements/" + url.PathEscape(element) + "/content"
	return cardWrite(id, suffix, seq, "content", text)
}

// CardSettings encodes streaming mode as a nested JSON string.
func CardSettings(id string, streaming bool, seq int64) CardWrite {
	settings, _ := json.Marshal(map[string]map[string]bool{"config": {"streaming_mode": streaming}})
	return cardWrite(id, "/settings", seq, "settings", string(settings))
}

func cardWrite(id, suffix string, seq int64, field string, value any) CardWrite {
	uuid := "ck-" + id + "-" + strconv.FormatInt(seq, 10)
	b, _ := json.Marshal(map[string]any{field: value, "sequence": seq, "uuid": uuid})
	return CardWrite{Path: "/" + url.PathEscape(id) + suffix, Body: b}
}

// CardKitShouldDisableGlobally reports whether a CardKit creation failure proves the hub or app
// lacks CardKit capability permanently (missing scope or unsupported/not-found API), warranting a
// global cooldown. Transient rate limits, server errors, transport failures, and caller cancellations
// return false so a brief blip never disables CardKit globally.
func CardKitShouldDisableGlobally(errCode int, isNotFound bool) bool {
	if CardKitTransientCode(errCode) {
		return false
	}
	if isNotFound {
		return true
	}
	switch errCode {
	case http.StatusNotFound, 99991672, 99991679:
		return true
	}
	return false
}

// CardKitTransientCode reports whether code is a transient rate-limit, overload, or 5xx server error
// where backing off is appropriate instead of disabling CardKit.
func CardKitTransientCode(code int) bool {
	if code >= http.StatusInternalServerError && code < 600 {
		return true
	}
	switch code {
	case http.StatusTooManyRequests, CodeChatRateLimited, 230429, CodeRateLimited, 99991500:
		return true
	}
	return false
}

// CardKitSequenceCode reports whether code indicates a CardKit sequence conflict or out-of-order write
// (200810, 300317) that can be recovered by advancing the sequence and retrying once.
func CardKitSequenceCode(code int) bool {
	return code == 200810 || code == 300317
}

// CardUpdateUneditableCode reports whether code indicates a message card can no longer be edited
// (230031: past the edit window or otherwise uneditable).
func CardUpdateUneditableCode(code int) bool {
	return code == 230031
}

// NextCardKitSeq returns the next strictly increasing positive CardKit sequence from current and
// nowMS. It handles clock rollback, same-millisecond updates, and negative or zero inputs without
// signed integer overflow (saturating at math.MaxInt64).
func NextCardKitSeq(current, nowMS int64) int64 {
	if current == math.MaxInt64 {
		return math.MaxInt64
	}
	base := int64(1)
	if current >= base {
		base = current + 1
	}
	if nowMS > base {
		return nowMS
	}
	return base
}
