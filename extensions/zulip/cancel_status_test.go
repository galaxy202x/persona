package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

type trackingBody struct {
	read   func([]byte) (int, error)
	closed atomic.Bool
}

func (b *trackingBody) Read(p []byte) (int, error) {
	if b.read != nil {
		return b.read(p)
	}
	return 0, io.EOF
}

func (b *trackingBody) Close() error {
	b.closed.Store(true)
	return nil
}

func TestZulipCanceledReadsPreserveContextCanceledAndKeepStatusHealthy(t *testing.T) {
	t.Run("pre_canceled_tool_and_page_reads", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"result":"success","subscriptions":[]}`))
		}))
		defer srv.Close()

		a := &app{client: newClient(srv.URL, testEmail, testToken)}
		if _, err := a.callTool(context.Background(), "zulip_streams", json.RawMessage(`{}`)); err != nil {
			t.Fatalf("seed ok: %v", err)
		}

		cctx, cancel := context.WithCancel(context.Background())
		cancel()

		if _, err := a.callTool(cctx, "zulip_streams", json.RawMessage(`{}`)); !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-canceled callTool err = %v, want context.Canceled", err)
		}
		if _, err := a.page(cctx, &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{}); !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-canceled page err = %v, want context.Canceled", err)
		}
		if got := hits.Load(); got != 1 {
			t.Fatalf("pre-canceled calls hit server: hits=%d, want 1", got)
		}
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("pre-canceled read poisoned status: %+v", st)
		}
	})

	t.Run("mid_roundtrip_cancel_preserves_context_canceled_and_status", func(t *testing.T) {
		c := newClient("https://example.com", testEmail, testToken)
		c.http = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, context.Canceled
		})}
		a := &app{client: c}

		_, err := a.callTool(context.Background(), "zulip_streams", json.RawMessage(`{}`))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("mid-roundtrip cancel err = %v, want context.Canceled", err)
		}
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("mid-roundtrip cancel poisoned status: %+v", st)
		}
	})

	t.Run("http_do_error_with_non_nil_body_closes_body", func(t *testing.T) {
		body := &trackingBody{}
		c := newClient("https://example.com", testEmail, testToken)
		c.http = &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("redirect refused")
			},
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": {"https://example.com/other"}},
					Body:       body,
				}, nil
			}),
		}
		if _, err := c.streams(context.Background()); err == nil {
			t.Fatal("expected redirect error")
		}
		if !body.closed.Load() {
			t.Fatal("non-nil response body was not closed when http.Do returned an error")
		}
	})

	t.Run("mid_body_cancel_preserves_context_canceled_and_status", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		body := &trackingBody{
			read: func([]byte) (int, error) {
				cancel()
				return 0, ctx.Err()
			},
		}
		c := newClient("https://example.com", testEmail, testToken)
		c.http = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
		})}
		a := &app{client: c}

		_, err := a.callTool(ctx, "zulip_streams", json.RawMessage(`{}`))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("mid-body cancel err = %v, want context.Canceled", err)
		}
		if !body.closed.Load() {
			t.Fatal("response body was not closed after mid-body cancel")
		}
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("mid-body cancel poisoned status: %+v", st)
		}
	})
}

func TestZulipNotFoundAndUnconfiguredClientSafety(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/users/me/subscriptions":
			_, _ = w.Write([]byte(`{"result":"success","subscriptions":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	a := &app{client: newClient(srv.URL, testEmail, testToken)}
	if _, err := a.callTool(context.Background(), "zulip_streams", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.callTool(context.Background(), "zulip_topics", json.RawMessage(`{"stream_id":999}`)); !errors.Is(err, errNotFound) {
		t.Fatalf("404 err = %v, want errNotFound", err)
	}
	if st := a.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("single 404 lookup poisoned connector status: %+v", st)
	}

	if st := (&app{}).status(); st["state"] != "not_configured" {
		t.Fatalf("nil-client status = %+v, want not_configured", st)
	}
	if st := (&app{client: newClient("", testEmail, testToken)}).status(); st["state"] != "not_configured" {
		t.Fatalf("empty-base client status = %+v, want not_configured", st)
	}
	if _, err := newClient("", testEmail, testToken).streams(context.Background()); err == nil {
		t.Fatal("empty-base client did not fail fast")
	}
}

func TestZulipStatusAndErrorClassificationProperty(t *testing.T) {
	const (
		stepOK = iota
		stepPreCancel
		stepMidRoundTripCancel
		stepMidBodyCancel
		stepDeadline
		stepNotFound
		stepUnauthorized
		stepRateLimited
		stepServer500
		stepReinit
	)

	rapid.Check(t, func(rt *rapid.T) {
		var mode atomic.Int32
		makeClient := func() *client {
			c := newClient("https://example.com", testEmail, testToken)
			c.http = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch mode.Load() {
				case stepOK:
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(errReader{data: []byte(`{"result":"success","subscriptions":[]}`)}),
					}, nil
				case stepMidRoundTripCancel:
					return nil, context.Canceled
				case stepMidBodyCancel:
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(errReader{err: context.Canceled}),
					}, nil
				case stepDeadline:
					return nil, context.DeadlineExceeded
				case stepNotFound:
					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(errReader{})}, nil
				case stepUnauthorized:
					return &http.Response{StatusCode: http.StatusUnauthorized, Body: io.NopCloser(errReader{})}, nil
				case stepRateLimited:
					return &http.Response{StatusCode: http.StatusTooManyRequests, Body: io.NopCloser(errReader{})}, nil
				default:
					return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(errReader{})}, nil
				}
			})}
			return c
		}

		a := &app{client: makeClient()}
		wantState := "ok"
		hasErr := false
		steps := rapid.IntRange(5, 25).Draw(rt, "steps")

		for s := range steps {
			op := rapid.IntRange(stepOK, stepReinit).Draw(rt, "op")
			mode.Store(int32(op))

			switch op {
			case stepReinit:
				a.replaceClient(makeClient())
				wantState = "ok"
				hasErr = false
			case stepPreCancel:
				cctx, cancel := context.WithCancel(context.Background())
				cancel()
				_, err := a.callTool(cctx, "zulip_streams", json.RawMessage(`{}`))
				if !errors.Is(err, context.Canceled) {
					rt.Fatalf("step %d preCancel err = %v, want context.Canceled", s, err)
				}
			case stepMidRoundTripCancel, stepMidBodyCancel:
				_, err := a.callTool(context.Background(), "zulip_streams", json.RawMessage(`{}`))
				if !errors.Is(err, context.Canceled) {
					rt.Fatalf("step %d cancel err = %v, want context.Canceled", s, err)
				}
			case stepDeadline:
				_, err := a.callTool(context.Background(), "zulip_streams", json.RawMessage(`{}`))
				if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, errUnavailable) {
					rt.Fatalf("step %d deadline err = %v, want wrapped DeadlineExceeded+errUnavailable", s, err)
				}
				wantState = "error"
				hasErr = true
			case stepNotFound:
				_, err := a.callTool(context.Background(), "zulip_topics", json.RawMessage(`{"stream_id":7}`))
				if !errors.Is(err, errNotFound) {
					rt.Fatalf("step %d 404 err = %v, want errNotFound", s, err)
				}
			case stepUnauthorized:
				_, err := a.callTool(context.Background(), "zulip_streams", json.RawMessage(`{}`))
				if !errors.Is(err, errToken) {
					rt.Fatalf("step %d 401 err = %v, want errToken", s, err)
				}
				wantState = "not_signed_in"
				hasErr = true
			case stepRateLimited:
				_, err := a.callTool(context.Background(), "zulip_streams", json.RawMessage(`{}`))
				if !errors.Is(err, errRateLimited) {
					rt.Fatalf("step %d 429 err = %v, want errRateLimited", s, err)
				}
				wantState = "rate_limited"
				hasErr = true
			case stepServer500:
				_, err := a.callTool(context.Background(), "zulip_streams", json.RawMessage(`{}`))
				if err == nil {
					rt.Fatalf("step %d 500 returned nil", s)
				}
				wantState = "error"
				hasErr = true
			case stepOK:
				if _, err := a.callTool(context.Background(), "zulip_streams", json.RawMessage(`{}`)); err != nil {
					rt.Fatalf("step %d ok err = %v", s, err)
				}
				wantState = "ok"
				hasErr = false
			}

			st := a.status()
			if st["state"] != wantState {
				rt.Fatalf("step %d op=%d status state = %v, want %s (status=%+v)", s, op, st["state"], wantState, st)
			}
			if (st["error"] != nil) != hasErr {
				rt.Fatalf("step %d op=%d status error presence = %v, want %v (status=%+v)", s, op, st["error"] != nil, hasErr, st)
			}
		}
	})
}

type errReader struct {
	data []byte
	off  int
	err  error
}

func (r errReader) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	if r.off >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.off:])
	return n, io.EOF
}
