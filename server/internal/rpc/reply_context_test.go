package rpc

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"
)

// A handler's context ends after its answer is written (context.AfterFunc users count on it), while its concurrency
// slot is free before the answer can be seen; with or without TrackReplies.
func TestRequestContextEndsAfterReplyWrite(t *testing.T) {
	for _, tc := range []struct {
		name          string
		track, hangUp bool
	}{{name: "untracked"}, {name: "tracked", track: true}, {name: "connection ends during the write", hangUp: true}} {
		t.Run(tc.name, func(t *testing.T) {
			writer := &heldReply{entered: make(chan struct{}), allow: make(chan struct{})}
			peer := New("n", writer)
			peer.TrackReplies = tc.track
			ended := make(chan struct{})
			peer.OnRequest = func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
				context.AfterFunc(ctx, func() { close(ended) })
				return true, nil
			}
			connection, hangUp := context.WithCancel(context.Background())
			defer hangUp()
			requireOK(t, peer.startRequest(connection, message{ID: "h1", Method: "read"}))
			receiveWithin(t, writer.entered, time.Second, "reply did not start")
			require(t, peer.Quiescent(), "the request still holds its slot while its reply is written")
			if tc.hangUp {
				hangUp()
				receiveWithin(t, ended, time.Second, "the connection's end did not end the request")
				close(writer.allow)
				return
			}
			select {
			case <-ended:
				t.Error("the request ended before its reply was written")
			case <-time.After(50 * time.Millisecond):
			}
			close(writer.allow)
			receiveWithin(t, ended, time.Second, "the written reply did not end the request")
		})
	}
}

func TestRequestContextEndsAfterFailedReplyWrite(t *testing.T) {
	peer := New("n", writeErrStub{err: io.ErrClosedPipe})
	ended := make(chan struct{})
	peer.OnRequest = func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
		context.AfterFunc(ctx, func() { close(ended) })
		return true, nil
	}
	requireOK(t, peer.startRequest(context.Background(), message{ID: "h1", Method: "read"}))
	receiveWithin(t, ended, time.Second, "a reply that could not be written left the request running")
}
