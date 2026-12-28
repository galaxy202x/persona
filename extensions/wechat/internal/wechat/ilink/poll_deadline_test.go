package ilink

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"
)

type pollRoundTripFunc func(*http.Request) (*http.Response, error)

func (f pollRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLongPollPropagatesCallerDeadline(t *testing.T) {
	t.Run("GetUpdates returns CodeTimeout when caller deadline expires", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c, err := New(Options{
				BaseURL: AuthOrigin,
				Token:   "BT",
				HTTP: &http.Client{Transport: pollRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					<-r.Context().Done()
					return nil, r.Context().Err()
				})},
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			_, err = c.GetUpdates(ctx, "C-keep")
			if CodeOf(err) != CodeTimeout || ErrorType(err) != string(CodeTimeout) {
				t.Fatalf("GetUpdates caller deadline: code=%q err=%v, want CodeTimeout", CodeOf(err), err)
			}
		})
	})

	t.Run("PollQR returns CodeTimeout when caller deadline expires before wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c, err := New(Options{
				BaseURL: AuthOrigin,
				HTTP: &http.Client{Transport: pollRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					<-r.Context().Done()
					return nil, r.Context().Err()
				})},
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			_, err = c.PollQR(ctx, "QC", "", AuthOrigin, 8*time.Second)
			if CodeOf(err) != CodeTimeout || ErrorType(err) != string(CodeTimeout) {
				t.Fatalf("PollQR caller deadline: code=%q err=%v, want CodeTimeout", CodeOf(err), err)
			}
		})
	})

	t.Run("PollQR still treats internal wait expiry with live caller as QRWaiting", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c, err := New(Options{
				BaseURL: AuthOrigin,
				HTTP: &http.Client{Transport: pollRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					<-r.Context().Done()
					return nil, r.Context().Err()
				})},
			})
			if err != nil {
				t.Fatal(err)
			}
			st, err := c.PollQR(t.Context(), "QC", "", AuthOrigin, 8*time.Second)
			if err != nil || st.State != QRWaiting {
				t.Fatalf("PollQR internal wait timeout: st=%+v err=%v, want QRWaiting, nil", st, err)
			}
		})
	})

	t.Run("GetUpdates still treats internal longPollTimeout with live caller as empty poll", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c, err := New(Options{
				BaseURL: AuthOrigin,
				Token:   "BT",
				HTTP: &http.Client{Transport: pollRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					<-r.Context().Done()
					return nil, r.Context().Err()
				})},
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := c.GetUpdates(t.Context(), "C-keep")
			if err != nil || p.Cursor != "C-keep" || len(p.Messages) != 0 {
				t.Fatalf("GetUpdates internal timeout: poll=%+v err=%v, want empty poll with C-keep", p, err)
			}
		})
	})
}

func TestLongPollTimeoutBoundaryProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		useQR := rapid.Bool().Draw(rt, "useQR")
		callerExpired := rapid.Bool().Draw(rt, "callerExpired")
		callerCanceled := !callerExpired && rapid.Bool().Draw(rt, "callerCanceled")
		status := rapid.SampledFrom([]int{edgePollTimeoutStatus, http.StatusBadGateway, 0}).Draw(rt, "status")
		elapsedSec := rapid.IntRange(0, 30).Draw(rt, "elapsedSec")
		minWaitSec := rapid.IntRange(5, 15).Draw(rt, "minWaitSec")

		baseTime := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		var failMsg string
		synctest.Test(t, func(st *testing.T) {
			step := 0
			c, err := New(Options{
				BaseURL: "https://ilinkai.wechat.com/",
				Token:   "BT",
				HTTP: &http.Client{Transport: pollRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					if status == 0 {
						<-r.Context().Done()
						return nil, r.Context().Err()
					}
					if r.Context().Err() != nil {
						return nil, r.Context().Err()
					}
					return &http.Response{
						StatusCode: status,
						Body:       io.NopCloser(strings.NewReader("")),
						Request:    r,
					}, nil
				})},
			})
			if err != nil {
				failMsg = err.Error()
				return
			}
			c.minEdgePollWait = time.Duration(minWaitSec) * time.Second
			c.now = func() time.Time {
				step++
				if step == 1 {
					return baseTime
				}
				return baseTime.Add(time.Duration(elapsedSec) * time.Second)
			}

			ctx := st.Context()
			var cancel context.CancelFunc
			switch {
			case callerExpired:
				ctx, cancel = context.WithTimeout(ctx, 1*time.Second)
				defer cancel()
				if status != 0 {
					// Expire before HTTP 524/502 call completes so caller deadline is already elapsed.
					time.Sleep(2 * time.Second)
				}
			case callerCanceled:
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}

			var pollErr error
			if useQR {
				var qr QRStatus
				qr, pollErr = c.PollQR(ctx, "QC", "", "https://ilinkai.wechat.com/", 8*time.Second)
				if pollErr == nil && qr.State != QRWaiting {
					failMsg = "unexpected QR state without error: " + string(qr.State)
					return
				}
			} else {
				var p Poll
				p, pollErr = c.GetUpdates(ctx, "C-keep")
				if pollErr == nil && p.Cursor != "C-keep" {
					failMsg = "cursor changed on empty poll: " + p.Cursor
					return
				}
			}

			wantEmptyPoll := !callerExpired && !callerCanceled &&
				(status == 0 || (status == edgePollTimeoutStatus && elapsedSec >= minWaitSec))
			if wantEmptyPoll {
				if pollErr != nil {
					failMsg = "expected empty/waiting poll, got err: " + pollErr.Error()
				}
			} else {
				if pollErr == nil {
					failMsg = "expected error to propagate, got nil"
				} else if callerExpired && CodeOf(pollErr) != CodeTimeout {
					failMsg = "caller deadline returned wrong code: " + string(CodeOf(pollErr))
				} else if callerCanceled && CodeOf(pollErr) != CodeAborted {
					failMsg = "caller cancel returned wrong code: " + string(CodeOf(pollErr))
				}
			}
		})
		if failMsg != "" {
			rt.Fatal(failMsg)
		}
	})
}
