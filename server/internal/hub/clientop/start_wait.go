package clientop

import (
	"bytes"
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

type startTurnKey struct{}

type startTurn struct {
	release     func()
	transferred bool
}

// WithStartTurn releases a handover turn as soon as the RPC is dispatched.
// For a return before dispatch, the request owns cleanup until ServeStart
// transfers it to the worker. Only the request goroutine touches transferred.
func WithStartTurn(r *http.Request, release func()) (*http.Request, func()) {
	turn := &startTurn{release: sync.OnceFunc(release)}
	ctx := rpc.WithAfterDispatched(r.Context(), turn.release)
	return r.WithContext(context.WithValue(ctx, startTurnKey{}, turn)), func() {
		if !turn.transferred {
			turn.release()
		}
	}
}

// WriteSendInDoubt gives a lost relay and a caller timeout the same delivery
// contract. Neither is evidence that the input can be sent again.
func WriteSendInDoubt(w http.ResponseWriter, lang i18n.Lang) {
	body := apierr.LocalizedBody(http.StatusBadGateway, assistantwire.CodeAssistantInDoubt, i18n.Err("hub-bus_forward.send_in_doubt"), lang)
	body["delivered"], body["retryable"] = "unknown", false
	apierr.WriteBody(w, http.StatusBadGateway, body)
}

type startReply struct {
	header http.Header
	status int
	lang   i18n.Lang
	body   bytes.Buffer
}

func (s *startReply) Header() http.Header { return s.header }
func (s *startReply) Lang() i18n.Lang     { return s.lang }
func (s *startReply) WriteHeader(status int) {
	if s.status == 0 {
		s.status = status
	}
}
func (s *startReply) Write(p []byte) (int, error) {
	s.WriteHeader(http.StatusOK)
	return s.body.Write(p)
}

// ServeStart bounds the first caller's wait without closing the receipt. The
// hub has already claimed the operation and replaced the body with owned bytes.
// Only the request goroutine can write to w. Only the worker finishes the
// original fenced receipt, even if the caller already received an answer.
func ServeStart(w http.ResponseWriter, r *http.Request, lang i18n.Lang, worker http.Handler) {
	owned := r.Clone(assistantwire.WithStartReceiptWait(context.WithoutCancel(r.Context())))
	reply := &startReply{header: make(http.Header), lang: i18n.OfWriter(w)}
	done := make(chan struct{})
	turn, _ := owned.Context().Value(startTurnKey{}).(*startTurn)
	if turn != nil {
		turn.transferred = true
	}
	go func() {
		defer close(done)
		if turn != nil {
			defer turn.release()
		}
		worker.ServeHTTP(reply, owned)
	}()
	select {
	case <-done:
		for key, values := range reply.header {
			w.Header()[key] = values
		}
		reply.WriteHeader(http.StatusOK)
		w.WriteHeader(reply.status)
		_, _ = w.Write(reply.body.Bytes())
	case <-time.After(assistantwire.ConversationStartTimeout):
		WriteSendInDoubt(w, lang)
	}
}
