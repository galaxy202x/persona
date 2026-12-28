package clientop

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// startWaitStore also implements the forget half of fencedStore.
type startWaitStore struct{ fenceConvergeStore }

func (*startWaitStore) ForgetClientOpFenced(context.Context, string, time.Time) (bool, error) {
	return false, db.ErrClientOpFenceMismatch
}

// One HTTP reply, one fenced receipt. A timeout must not freeze the receipt at
// unknown, nor may the late result be written on the original HTTP connection.
func TestStartWaitKeepsOriginalReceipt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		op := db.ClientOp{ID: "00000000-0000-4000-8000-000000045349", Kind: "assistant_start", State: "pending", UpdatedAt: start}
		store := &startWaitStore{fenceConvergeStore{op: op}}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/assistant/conversations", nil)
		r.Header.Set("X-Persona-Op-Id", op.ID)
		w := httptest.NewRecorder()
		const session = `{"session":{"machine_id":"first","session_id":"late-session"}}`
		release, finished := make(chan struct{}), make(chan struct{})
		ServeStart(w, r, i18n.En, http.HandlerFunc(func(reply http.ResponseWriter, owned *http.Request) {
			defer close(finished)
			<-release
			if !assistantwire.WaitsForStartReceipt(owned.Context()) || owned.Context().Err() != nil || owned.Header.Get("X-Persona-Op-Id") != op.ID {
				t.Error("lost original relay or its binding")
			}
			result, err := json.Marshal(map[string]any{"status": http.StatusOK, "body": []byte(session)})
			if err != nil {
				t.Error(err)
			}
			if err := Finish(owned.Context(), store, op.ID, "done", result, op.UpdatedAt); err != nil {
				t.Error(err)
			}
			reply.Header().Set("X-Late", "late")
			reply.WriteHeader(http.StatusOK)
			_, _ = reply.Write([]byte(session))
		}))
		if time.Since(start) != 110*time.Second || store.op.State != "pending" || store.fenceCalls != 0 {
			t.Fatalf("caller waited %v, receipt = %s", time.Since(start), store.op.State)
		}
		var body map[string]any
		if w.Code != http.StatusBadGateway || json.Unmarshal(w.Body.Bytes(), &body) != nil || body["code"] != assistantwire.CodeAssistantInDoubt || body["delivered"] != "unknown" || body["retryable"] != false {
			t.Fatalf("timeout = %d %s", w.Code, w.Body)
		}
		first := w.Body.String()
		cancel()
		r.Header.Del("X-Persona-Op-Id")
		<-time.After(38 * time.Second)
		close(release)
		<-finished
		var stored struct {
			Status int
			Body   []byte
		}
		if json.Unmarshal(store.op.Result, &stored) != nil || stored.Status != http.StatusOK || string(stored.Body) != session {
			t.Fatalf("stored session = %+v", stored)
		}
		if store.op.State != "done" || store.fenceCalls != 1 || store.finishCalls != 0 || w.Body.String() != first || w.Header().Get("X-Late") != "" {
			t.Fatalf("late answer changed HTTP or missed the original fence: %+v, %s", store, w.Body)
		}
	})
}

func TestStartWaitReturnsEarlyReplyUnchanged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations", nil)
		ServeStart(w, r, i18n.En, http.HandlerFunc(func(reply http.ResponseWriter, _ *http.Request) {
			reply.Header().Set("Retry-After", "2")
			reply.WriteHeader(http.StatusServiceUnavailable)
			_, _ = reply.Write([]byte(`{"delivered":"none"}`))
		}))
		if w.Code != http.StatusServiceUnavailable || w.Body.String() != `{"delivered":"none"}` || w.Header().Get("Retry-After") != "2" || time.Since(start) != 0 {
			t.Fatalf("early answer = %d %s at %v", w.Code, w.Body, time.Since(start))
		}
	})
}
