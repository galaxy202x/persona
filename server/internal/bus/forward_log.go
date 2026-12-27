package bus

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/rpc"
)

// LogForwardResult records transport evidence only. Even an HTTP response
// from the manager cannot establish whether a downstream write succeeded.
func LogForwardResult(ctx context.Context, logf func(string, ...any), started time.Time, status int, err, dropped, offline error) {
	stage, code, sent, delivered := "forward", "transport", "possible", "unknown"
	switch {
	case err == nil:
		stage, sent = "http_reply", "yes"
		switch {
		case status == http.StatusBadGateway:
			code = "bad_gateway"
		case status != 0 && (status < 200 || status > 599):
			code = "invalid_status"
		case status >= 500:
			code = "server_error"
		default:
			return
		}
	// A dropped call wraps offline. Always check the stronger evidence first.
	case errors.Is(err, dropped), errors.Is(err, rpc.ErrDropped):
		code = "disconnected"
	case errors.Is(err, offline), errors.Is(err, ErrHandoverHoldOverflow), errors.Is(err, ErrHandoverHoldTimeout), errors.Is(err, ErrHandoverAborted):
		code, sent, delivered = "offline", "no", "none"
	case errors.Is(err, rpc.ErrNotWritten), errors.Is(err, rpc.ErrNotSent):
		code, sent, delivered = "not_sent", "no", "none"
	case errors.Is(err, context.DeadlineExceeded):
		code = "timeout"
	case errors.Is(err, context.Canceled):
		code = "canceled"
	}
	logf("http_forward_failure trace_id=%s stage=%s code=%s sent=%s delivered=%s elapsed_ms=%d",
		causaltrace.TraceIDOf(ctx), stage, code, sent, delivered, time.Since(started).Milliseconds())
}

func LogInvalidReply(ctx context.Context, logf func(string, ...any), started time.Time) {
	logf("http_forward_failure trace_id=%s stage=http_reply code=invalid_reply sent=yes delivered=unknown elapsed_ms=%d",
		causaltrace.TraceIDOf(ctx), time.Since(started).Milliseconds())
}
