package recordingext

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
)

// modelHost is a host whose assigned-model route answers with answer.
func modelHost(t *testing.T, limit time.Duration, answer http.HandlerFunc) *hostModel {
	t.Helper()
	ln, err := net.Listen("unix", filepath.Join(t.TempDir(), "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: answer}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	c, err := sessionport.NewClient(ln.Addr().String(), "grant", sessionport.WithCallTimeout(limit))
	if err != nil {
		t.Fatal(err)
	}
	return &hostModel{sessions: c}
}

// slowHost is a host that answers each request long after an ordinary one was cut off, and keeps what was asked.
func slowHost(t *testing.T) (*sessionport.Client, func(path string) map[string]any) {
	t.Helper()
	const ordinary = 50 * time.Millisecond
	var mu sync.Mutex
	asked := map[string]map[string]any{}
	m := modelHost(t, ordinary, func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		asked[r.URL.Path] = req
		mu.Unlock()
		select {
		case <-r.Context().Done():
			return
		case <-time.After(6 * ordinary):
		}
		switch r.URL.Path {
		case "/session/bound/send":
			_, _ = w.Write([]byte(`{"state":"sent"}`))
		case "/session/bound/start":
			_, _ = w.Write([]byte(`{"machine_id":"m1","session_id":"main"}`))
		default:
			_, _ = w.Write([]byte(`{"text":"{\"question\":\"\",\"answer\":\"Kept.\",\"items\":[]}","model":"m","stop_reason":"end_turn","usage":{}}`))
		}
	})
	return m.sessions, func(path string) map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return asked[path]
	}
}

// askedSeconds is the limit a model call told the host.
func askedSeconds(req map[string]any) float64 {
	input, _ := req["input"].(map[string]any)
	seconds, _ := input["timeout_seconds"].(float64)
	return seconds
}

// Each model call brings its own limit: none is cut off by the one of an ordinary request to the host.
func TestEachModelCallHasItsOwnLimit(t *testing.T) {
	running := func() *fakeStateDocs {
		return &fakeStateDocs{attendanceRole: "participant", meta: &docwriter.Meta{
			ID: docwriter.RecordID(httpContractID), Kind: "meeting", StartedAt: time.Now().Add(-time.Minute), Updated: time.Now(),
		}, live: docwriter.Live{Segments: []docwriter.LiveSegment{{Start: 1, End: 2, Text: strings.Repeat("the error budget ", 20)}}}}
	}
	for name, tc := range map[string]struct {
		seconds float64
		call    func(t *testing.T, c *sessionport.Client) error
	}{
		"minutes": {600, func(t *testing.T, c *sessionport.Client) error {
			_, err := (&hostModel{sessions: c}).CompleteJSON(t.Context(), purposeMeetingMinutes, "s", "u", 10)
			return err
		}},
		"recap": {600, func(t *testing.T, c *sessionport.Client) error {
			_, err := (&hostModel{sessions: c}).CompleteJSON(t.Context(), purposeKBCompress, "s", "u", 10)
			return err
		}},
		"title": {60, func(t *testing.T, c *sessionport.Client) error {
			_, err := (&hostModel{sessions: c}).CompleteJSON(t.Context(), purposeMeetingTitle, "s", "u", 10)
			return err
		}},
		"question in a meeting": {180, func(t *testing.T, c *sessionport.Client) error {
			docs := running()
			api := &recordingAPI{app: &runtimeApp{docs: docs, sessions: c, zone: time.UTC}}
			state, _ := docs.ReadRecordingState(t.Context(), httpContractID)
			if out := api.answerOneAsk(t.Context(), httpContractID, docwriter.LiveAsk{ID: "a", Question: "Why?"}, state); out.State != "answered" {
				return fmt.Errorf("%s: %s", out.State, out.Error)
			}
			return nil
		}},
		"private question": {60, func(t *testing.T, c *sessionport.Client) error {
			docs := running()
			api := &recordingAPI{app: &runtimeApp{docs: docs, sessions: c, zone: time.UTC}}
			state, _ := docs.ReadRecordingState(t.Context(), httpContractID)
			out := api.runDirectPrivateAskModel(t.Context(), httpContractID, docwriter.PrivateAsk{ID: "p", Question: "Why?"}, nil, state,
				sessionport.PolicySnapshot{}, "")
			if out.State != "answered" {
				return fmt.Errorf("%s: %s", out.State, out.Error)
			}
			return nil
		}},
		"live explainer": {45, func(t *testing.T, c *sessionport.Client) error {
			docs := &companionFakeDocs{fakeStateDocs: *running()} //nolint:govet // a fresh fake, its lock never taken
			app := &runtimeApp{docs: docs, sessions: c, zone: time.UTC, policySnapshot: func(context.Context, string) (sessionport.PolicySnapshot, error) {
				return sessionport.PolicySnapshot{LiveExplainerSupported: true, LiveExplainerEnabled: true}, nil
			}}
			app.runOneExplainerPass(httpContractID)
			if docs.live.ExplanationsCursor == 0 { // it moves only once the model answered
				return errors.New("no answer")
			}
			return nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, asked := slowHost(t)
			if err := tc.call(t, c); err != nil {
				t.Errorf("cut off: %v", err)
			}
			if got := askedSeconds(asked("/session/assigned-model")); got != tc.seconds {
				t.Errorf("the host was given %v seconds, want %v", got, tc.seconds)
			}
		})
	}
}

// A hand-off and a question to the meeting's room wait for a conversation that has to be resumed first.
func TestBoundSendsWaitForTheirOwnLimit(t *testing.T) {
	ended := time.Now().Add(-time.Hour)
	docs := &followupFakeDocs{fakeStateDocs: fakeStateDocs{
		meta: &docwriter.Meta{ID: docwriter.RecordID(httpContractID), Kind: "meeting", StartedAt: ended.Add(-time.Hour), EndedAt: ended,
			Complete: true, Updated: ended, Chars: 5},
		recordSegs: []docwriter.Segment{{End: 1, Text: "hello"}},
	}}
	c, _ := slowHost(t)
	req := httptest.NewRequest(http.MethodPost, recordingAPIPrefix+"/"+httpContractID+"/handoff",
		strings.NewReader(`{"machine_id":"m1","session_id":"s1","text":"Take this","transcript":true}`))
	rec := httptest.NewRecorder()
	newRecordingAPI(&runtimeApp{docs: docs, sessions: c, zone: time.UTC}).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"sent"`) {
		t.Errorf("hand-off: %d %s", rec.Code, rec.Body)
	}
	if handoffSendWait != 90*time.Second || roomSendWait != 2*time.Minute {
		t.Errorf("limits %v and %v, want the previous writer's 90s and 2m", handoffSendWait, roomSendWait)
	}

	c, _ = slowHost(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if res, err := c.SendBound(ctx, sessionport.SendBoundRequest{Mode: sessionport.BoundModeRoom}); err != nil || res.State != sessionport.BoundDeliverySent {
		t.Errorf("a room's question: %+v, %v", res, err)
	}
	if ref, err := c.StartBound(ctx, sessionport.StartBoundRequest{Mode: sessionport.BoundModeMain}); err != nil || ref.SessionID != "main" {
		t.Errorf("a question to the main chat: %+v, %v", ref, err)
	}
	c, _ = slowHost(t)
	if _, err := c.SendBound(context.Background(), sessionport.SendBoundRequest{Mode: sessionport.BoundModeRoom}); err == nil {
		t.Error("a send without a limit of its own keeps the ordinary one")
	}
}

// An answer the host reports as cut off at its length limit is no answer: what it holds would be saved as the whole.
func TestACutOffAnswerIsNotTakenForAWholeOne(t *testing.T) {
	for _, purpose := range []string{purposeMeetingMinutes, purposeKBCompress} {
		m := modelHost(t, time.Second, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"text":"{\"title\":\"Half\"}","model":"m","stop_reason":"max_tokens","usage":{}}`))
		})
		if raw, err := m.CompleteJSON(t.Context(), purpose, "s", "u", 10); !errors.Is(err, summarywriter.ErrModelTruncated) {
			t.Errorf("%s: %q, %v; want %v", purpose, raw, err, summarywriter.ErrModelTruncated)
		}
	}
}
