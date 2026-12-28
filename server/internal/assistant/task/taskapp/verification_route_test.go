package taskapp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestVerificationFeedbackWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, slow := range []bool{false, true} {
			release := make(chan struct{})
			if !slow {
				close(release)
			}
			started := time.Now()
			req := httptest.NewRequest(http.MethodPost, "/route", strings.NewReader(`{"todo_id":"task","text":"Add sources","asked_at":"round","verification":true}`))
			req.SetPathValue("id", "chat")
			w := httptest.NewRecorder()
			var failure error
			RouteConversation(w, req, func(fn func()) { go fn() }, func(ctx context.Context, chat, id, asked, text string) (assistantwire.FeedItem, error) {
				if chat != "chat" || id != "task" || asked != "round" || text != "Add sources" {
					t.Error("feedback changed")
				}
				<-release // A node send has its own longer deadline.
				return assistantwire.FeedItem{ID: "sent"}, nil
			}, nil, nil, nil, func(err error, answer bool) {
				if !answer {
					t.Error("missing round")
				}
				failure = err
			})
			if slow {
				close(release)
				synctest.Wait()
				if failure != context.DeadlineExceeded || time.Since(started) != 15*time.Second || w.Body.Len() != 0 {
					t.Fatalf("slow send: %v after %v, body %s", failure, time.Since(started), w.Body)
				}
			} else if failure != nil || !strings.Contains(w.Body.String(), `"sent"`) {
				t.Fatalf("prompt send: %v, body %s", failure, w.Body)
			}
		}
	})
}
