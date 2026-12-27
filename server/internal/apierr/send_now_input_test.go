package apierr

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The queued-input refusal must reach the reader as a localized sentence, not
// the node's English diagnostic, and must not name the raw input type/content.
func TestSendNowInputUnsupportedLocalized(t *testing.T) {
	err := &rpc.Error{Code: "send_now_input_unsupported", Message: "raw diagnostic: audio /synthetic/voice.wav"}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		body := LocalizedBody(http.StatusConflict, err.Code, err, lang)
		msg, _ := body["error"].(string)
		if msg == "" {
			t.Fatalf("%s: empty localized error", lang)
		}
		if strings.Contains(msg, "audio") || strings.Contains(msg, "voice.wav") || strings.Contains(msg, "/synthetic") {
			t.Fatalf("%s: localized error leaks raw input detail: %q", lang, msg)
		}
	}
}
