package startops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestStartFailureEvidence(t *testing.T) {
	hub, slot := causaltrace.BeginRequest(t.Context())
	manager, end := causaltrace.StartSpan(t.Context(), nil, causaltrace.ProcessManager, "", "bus", "http.request", causaltrace.TraceparentOf(hub), "")
	defer end(nil, "")
	for _, tc := range []struct {
		name     string
		dispatch bool
		err      error
		want     string
	}{
		{"offline", true, apierr.ErrOffline, "stage=dispatch code=offline delivered=none"},
		{"preparation", false, errors.New("private input"), "stage=prepare code=internal delivered=none"},
		{"lost after dispatch", true, fmt.Errorf("private details: %w", rpc.ErrDropped), "stage=dispatch code=disconnected delivered=unknown"},
		{"untrusted response", true, &rpc.Error{Code: "private code", Message: "private message", Data: json.RawMessage(`{"delivered":"private value"}`)}, "stage=dispatch code=internal delivered=unknown"},
		{"accepted", true, &rpc.Error{Code: "private code", Data: json.RawMessage(`{"delivered":"yes"}`)}, "stage=dispatch code=internal delivered=yes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, a := Track(manager, nil)
			err := tc.err
			if tc.dispatch {
				err = Dispatch(ctx, map[string]any{"prompt": "private prompt"}, false, func() error { return tc.err })
			}
			var got string
			a.LogFailure(ctx, func(f string, args ...any) { got += fmt.Sprintf(f, args...) }, time.Now(), err)
			want := "conversation_start_failure trace_id=" + slot.Snapshot().TraceID() + " " + tc.want + " elapsed_ms="
			if !strings.HasPrefix(got, want) || strings.Contains(got, "private") {
				t.Fatalf("unexpected diagnostic: %q", got)
			}
		})
	}
}

func TestDelayedHTTPReceiptDoesNotProveNonDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, slot := causaltrace.BeginRequest(t.Context())
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		var got string
		d := New(WithLogf(func(f string, args ...any) { got += fmt.Sprintf(f, args...) }))
		st := NewMemStore(nil, 8)
		r := startReq("00000000-0000-4000-8000-000000000001", "full", "", "private-device")
		release := make(chan struct{})
		defer close(release)
		w := httptest.NewRecorder()
		d.ServeStart(ctx, st, w, r, samplePayload("private input"), time.Minute, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
			<-release
			return Done(http.StatusOK, []byte(`{}`))
		})
		want := "conversation_start_failure trace_id=" + slot.Snapshot().TraceID() + " stage=http_receipt code=timeout delivered=unknown elapsed_ms=1000"
		var reply struct {
			Delivered string
			Retryable bool
		}
		if got != want || w.Code != http.StatusBadGateway || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Delivered != "unknown" || reply.Retryable {
			t.Fatalf("diagnostic=%q status=%d delivery=%+v", got, w.Code, reply)
		}
	})
}
