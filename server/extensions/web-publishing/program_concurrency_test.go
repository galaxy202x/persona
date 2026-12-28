package webpublishing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestConcurrentCallPrepareAndRender(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	shareRes := reviewsListResult{Reviews: []reviewShareSummary{
		{ID: "rev_1", Title: "One", Status: "active", CreatedAt: now, UpdatedAt: now},
		{ID: "rev_2", Title: "Two", Status: "active", CreatedAt: now, UpdatedAt: now},
	}}
	shareBody, err := json.Marshal(shareRes)
	if err != nil {
		t.Fatal(err)
	}
	getRes := reviewsGetResult{
		Review: reviewShareSummary{ID: "rev_1", Title: "One", Status: "active", CreatedAt: now, UpdatedAt: now},
		Comments: []reviewShareComment{{
			ID: "cmt_1", SectionKey: "sec-1", AuthorName: "Alice", Body: "hi", CreatedAt: now,
		}},
	}
	getBody, err := json.Marshal(getRes)
	if err != nil {
		t.Fatal(err)
	}

	callCases := []struct {
		contribution wire.MCPToolName
		args         string
		want         string
		wantErr      bool
	}{
		{publish, `{"action":"list"}`, `{"action":"list"}`, false},
		{publish, `{"action":"guest_append","enabled":true}`, `{"action":"guest_append","guest_append":"on"}`, false},
		{publish, `{"html":"<p>x</p>"}`, `{"action":"publish"}`, false},
		{publish, `{"action":"state_set","scope":"mine","key":"k","value":{"a":1}}`, `{"action":"state_set"}`, false},
		{publish, `{"action":"drop"}`, "", true},
		{shares, `{"source_machine":" mac-1 ","include_revoked":true}`, `{"source_machine":"mac-1","source_session":"","include_revoked":true}`, false},
		{shares, `{}`, `{"source_machine":"","source_session":"","include_revoked":false}`, false},
		{comments, `{"id":" rev_1 "}`, `{"id":"rev_1","section_key":"","include_comments":true}`, false},
		{comments, `{"id":"rev_1","include_comments":false}`, `{"id":"rev_1","section_key":"","include_comments":false}`, false},
		{comments, `{}`, "", true},
	}
	renderCases := []struct {
		path string
		body string
		want string
	}{
		{"/shares", string(shareBody), formatReviewSharesList(shareRes)},
		{"/comments", string(getBody), formatReviewCommentsGet(getRes, true)},
		{"/summary", string(getBody), formatReviewCommentsGet(getRes, false)},
		{"/shares", `{"reviews":[]}`, "count: 0\n"},
	}

	const (
		goroutines = 16
		iterations = 32
	)
	var (
		wg             sync.WaitGroup
		start          = make(chan struct{})
		errCh          = make(chan error, goroutines*iterations*3)
		callsObserved  atomic.Int64
		renderObserved atomic.Int64
		errorsObserved atomic.Int64
	)
	for g := range goroutines {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			<-start
			program := Program()
			handler := program.Namespaces[ext.MCPToolsNamespace]
			for i := range iterations {
				cc := callCases[(g+i)%len(callCases)]
				res, err := call(context.Background(), wire.MCPToolCallParams{
					Contribution: cc.contribution,
					Args:         wire.MCPToolArguments(cc.args),
				})
				callsObserved.Add(1)
				if cc.wantErr {
					errorsObserved.Add(1)
					var extErr *ext.Error
					if err == nil || !errors.As(err, &extErr) || extErr.Code != "invalid_params" {
						errCh <- fmt.Errorf("goroutine %d iter %d: %s %s: err = %#v, want invalid_params", g, i, cc.contribution, cc.args, err)
					}
				} else if err != nil || res.Text != cc.want {
					errCh <- fmt.Errorf("goroutine %d iter %d: %s %s: result = %q, %v; want %q", g, i, cc.contribution, cc.args, res.Text, err, cc.want)
				}

				if i%2 == 0 {
					params, err := json.Marshal(map[string]any{
						"contribution": string(cc.contribution),
						"args":         json.RawMessage(cc.args),
					})
					if err != nil {
						errCh <- err
						continue
					}
					got, err := handler(context.Background(), "call", params)
					if cc.wantErr {
						if err == nil {
							errCh <- fmt.Errorf("goroutine %d iter %d: handler accepted %s %s", g, i, cc.contribution, cc.args)
						}
					} else if err != nil {
						errCh <- fmt.Errorf("goroutine %d iter %d: handler error: %v", g, i, err)
					} else if raw, marshalErr := json.Marshal(got); marshalErr != nil {
						errCh <- marshalErr
					} else {
						var decoded wire.MCPToolCallResult
						if unmarshalErr := json.Unmarshal(raw, &decoded); unmarshalErr != nil || decoded.Text != cc.want {
							errCh <- fmt.Errorf("goroutine %d iter %d: handler result = %s, %v; want %q", g, i, raw, unmarshalErr, cc.want)
						}
					}
				}

				rc := renderCases[(g*3+i)%len(renderCases)]
				req := httptest.NewRequest(http.MethodPost, rc.path, strings.NewReader(rc.body))
				rec := httptest.NewRecorder()
				render(rec, req)
				renderObserved.Add(1)
				if rec.Code != http.StatusOK {
					errCh <- fmt.Errorf("goroutine %d iter %d: render %s status = %d", g, i, rc.path, rec.Code)
					continue
				}
				var text string
				if err := json.Unmarshal(rec.Body.Bytes(), &text); err != nil {
					errCh <- fmt.Errorf("goroutine %d iter %d: render %s body %q: %v", g, i, rc.path, rec.Body.String(), err)
				} else if text != rc.want {
					errCh <- fmt.Errorf("goroutine %d iter %d: render %s = %q, want %q", g, i, rc.path, text, rc.want)
				}
			}
		}(g)
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
	if got, want := callsObserved.Load(), int64(goroutines*iterations); got != want {
		t.Fatalf("calls observed = %d, want %d", got, want)
	}
	if got, want := renderObserved.Load(), int64(goroutines*iterations); got != want {
		t.Fatalf("renders observed = %d, want %d", got, want)
	}
	if errorsObserved.Load() == 0 {
		t.Fatal("anti-vacuity failure: no rejected call was observed")
	}
}

func TestCoordinateRunPreservesConcurrentRPCError(t *testing.T) {
	runCtx, rawCancel := context.WithCancel(t.Context())
	var cancelCalls atomic.Int32
	cancel := func() {
		cancelCalls.Add(1)
		rawCancel()
	}
	errHTTP := errors.New("http failed")
	errRPC := errors.New("rpc failed")
	rpcReturned := make(chan struct{})
	serveHTTP := func() error { return errHTTP }
	serveRPC := func(ctx context.Context) error {
		<-ctx.Done()
		close(rpcReturned)
		return errRPC
	}
	err := coordinateRun(runCtx, cancel, serveHTTP, serveRPC)
	if !errors.Is(err, errHTTP) || !errors.Is(err, errRPC) {
		t.Fatalf("coordinateRun = %v, want both %v and %v", err, errHTTP, errRPC)
	}
	<-rpcReturned
	if cancelCalls.Load() == 0 {
		t.Fatal("cancel was never invoked")
	}
}

func TestCoordinateRunPreCanceledContext(t *testing.T) {
	parent, parentCancel := context.WithCancel(t.Context())
	parentCancel()
	runCtx, rawCancel := context.WithCancel(parent)
	var cancelCalls atomic.Int32
	cancel := func() {
		cancelCalls.Add(1)
		rawCancel()
	}
	var httpDrained atomic.Bool
	rpcStarted := make(chan struct{})
	serveHTTP := func() error {
		<-runCtx.Done()
		httpDrained.Store(true)
		return nil
	}
	serveRPC := func(ctx context.Context) error {
		close(rpcStarted)
		<-ctx.Done()
		return io.EOF
	}
	if err := coordinateRun(runCtx, cancel, serveHTTP, serveRPC); err != nil {
		t.Fatalf("coordinateRun = %v, want nil", err)
	}
	<-rpcStarted
	if cancelCalls.Load() == 0 {
		t.Fatal("cancel was never invoked")
	}
	if !httpDrained.Load() {
		t.Fatal("returned before HTTP drained")
	}
}
