package ext

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestMethodWrapperAndNilGuard(t *testing.T) {
	type sampleParams struct {
		Contribution string `json:"contribution"`
		Limit        int    `json:"limit,omitempty"`
	}
	type sampleResult struct {
		OK    bool `json:"ok"`
		Limit int  `json:"limit"`
	}

	t.Run("decodes params and returns result", func(t *testing.T) {
		var got sampleParams
		fn := Method(func(_ context.Context, p sampleParams) (sampleResult, error) {
			got = p
			return sampleResult{OK: true, Limit: p.Limit}, nil
		})
		res, err := fn(context.Background(), json.RawMessage(`{"contribution":"mail","limit":25}`))
		if err != nil {
			t.Fatalf("Method returned unexpected error: %v", err)
		}
		if got != (sampleParams{Contribution: "mail", Limit: 25}) {
			t.Fatalf("params = %+v, want mail/25", got)
		}
		if res != (sampleResult{OK: true, Limit: 25}) {
			t.Fatalf("result = %#v, want OK/25", res)
		}
	})

	t.Run("empty raw params passes zero struct", func(t *testing.T) {
		called := false
		fn := Method(func(_ context.Context, p sampleParams) (sampleResult, error) {
			called = true
			if p != (sampleParams{}) {
				t.Errorf("expected zero params, got %+v", p)
			}
			return sampleResult{OK: true}, nil
		})
		if _, err := fn(context.Background(), nil); err != nil {
			t.Fatalf("empty raw params failed: %v", err)
		}
		if !called {
			t.Fatal("handler was not invoked")
		}
	})

	t.Run("invalid JSON params refused before handler", func(t *testing.T) {
		called := false
		fn := Method(func(_ context.Context, _ sampleParams) (sampleResult, error) {
			called = true
			return sampleResult{}, nil
		})
		_, err := fn(context.Background(), json.RawMessage(`{"limit":"bad"}`))
		var e *Error
		if !errors.As(err, &e) || !strings.HasPrefix(e.Message, "params: ") {
			t.Fatalf("got error %#v, want *Error with params prefix", err)
		}
		if called {
			t.Fatal("handler must not be invoked on malformed params")
		}
	})

	t.Run("handler error propagates unchanged", func(t *testing.T) {
		want := &Error{Code: "permission_denied", Message: "nope"}
		fn := Method(func(_ context.Context, _ sampleParams) (sampleResult, error) {
			return sampleResult{}, want
		})
		_, err := fn(context.Background(), json.RawMessage(`{}`))
		if !errors.Is(err, want) {
			t.Fatalf("err = %v, want %v", err, want)
		}
	})

	t.Run("nil handler returns unknown_method without panic", func(t *testing.T) {
		fn := Method[sampleParams, sampleResult](nil)
		_, err := fn(context.Background(), json.RawMessage(`{"contribution":"mail"}`))
		var e *Error
		if !errors.As(err, &e) || e.Code != wire.ErrorCodeUnknownMethod {
			t.Fatalf("nil Method error = %#v, want %s", err, wire.ErrorCodeUnknownMethod)
		}
	})
}

func TestMethodsForDispatchAndGuards(t *testing.T) {
	statusMethod := Method(func(_ context.Context, p wire.ConnectorParams) (wire.ConnectorStatus, error) {
		return wire.ConnectorStatus{State: wire.ConnectorStateOk, Account: p.Contribution}, nil
	})
	methods := Methods{
		"status": statusMethod,
		"nilfn":  nil,
	}

	t.Run("no contribution filter allows any contribution", func(t *testing.T) {
		h := methods.For()
		res, err := h(context.Background(), "status", json.RawMessage(`{"contribution":"any-id"}`))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		st, ok := res.(wire.ConnectorStatus)
		if !ok || st.State != wire.ConnectorStateOk || st.Account != "any-id" {
			t.Fatalf("result = %#v", res)
		}
	})

	t.Run("matching contribution dispatches", func(t *testing.T) {
		h := methods.For("alpha", "beta")
		res, err := h(context.Background(), "status", json.RawMessage(`{"contribution":"beta"}`))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if st := res.(wire.ConnectorStatus); st.Account != "beta" {
			t.Fatalf("status = %+v", st)
		}
	})

	t.Run("unlisted contribution rejected as no_contribution", func(t *testing.T) {
		h := methods.For("alpha")
		_, err := h(context.Background(), "status", json.RawMessage(`{"contribution":"gamma"}`))
		var e *Error
		if !errors.As(err, &e) || e.Code != wire.ErrorCodeNoContribution {
			t.Fatalf("err = %#v, want no_contribution", err)
		}
	})

	t.Run("missing contribution field skips contribution check", func(t *testing.T) {
		h := methods.For("alpha")
		res, err := h(context.Background(), "status", json.RawMessage(`{}`))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if st := res.(wire.ConnectorStatus); st.State != wire.ConnectorStateOk {
			t.Fatalf("status = %+v", st)
		}
	})

	t.Run("unknown method returns unknown_method", func(t *testing.T) {
		h := methods.For("alpha")
		_, err := h(context.Background(), "missing", json.RawMessage(`{"contribution":"alpha"}`))
		var e *Error
		if !errors.As(err, &e) || e.Code != wire.ErrorCodeUnknownMethod {
			t.Fatalf("err = %#v, want unknown_method", err)
		}
	})

	t.Run("nil entry in Methods map returns unknown_method without panic", func(t *testing.T) {
		h := methods.For("alpha")
		_, err := h(context.Background(), "nilfn", json.RawMessage(`{"contribution":"alpha"}`))
		var e *Error
		if !errors.As(err, &e) || e.Code != wire.ErrorCodeUnknownMethod {
			t.Fatalf("err = %#v, want unknown_method", err)
		}
	})

	t.Run("works end to end through Serve namespace dispatch", func(t *testing.T) {
		h, _ := startWithHub(t, Program{
			ID:      "example",
			Version: "1.0.0",
			Namespaces: map[string]Handler{
				ConnectorNamespace: methods.For("mail"),
			},
		})
		h.send(
			`{"id":"1","method":"connector.status","params":{"contribution":"mail"}}`,
			`{"id":"2","method":"connector.status","params":{"contribution":"other"}}`,
			`{"id":"3","method":"connector.nilfn","params":{"contribution":"mail"}}`,
		)
		ans := h.answers(3)
		if ans["1"].Error != nil || !strings.Contains(string(ans["1"].Result), `"account":"mail"`) {
			t.Fatalf("valid call = %+v", ans["1"])
		}
		if ans["2"].Error == nil || ans["2"].Error.Code != wire.ErrorCodeNoContribution {
			t.Fatalf("wrong contribution = %+v", ans["2"])
		}
		if ans["3"].Error == nil || ans["3"].Error.Code != wire.ErrorCodeUnknownMethod {
			t.Fatalf("nil method = %+v", ans["3"])
		}
	})
}

func TestCannotSendAndNamespaceConstants(t *testing.T) {
	err := CannotSend("no chat bound yet")
	var e *Error
	if !errors.As(err, &e) || e.Code != wire.ChannelErrorCodeCannotSend || e.Message != "no chat bound yet" {
		t.Fatalf("CannotSend = %#v", err)
	}

	gotNS := []string{
		ConnectorNamespace,
		RepositoryNamespace,
		DeployNamespace,
		OffloadNamespace,
		CloudNamespace,
		CodeIntelNamespace,
		SentNamespace,
		ChannelNamespace,
	}
	wantNS := []string{"connector", "repo", "deploy", "offload", "cloud", "code_intel", "sent", "channel"}
	if !reflect.DeepEqual(gotNS, wantNS) {
		t.Fatalf("namespaces = %v, want %v", gotNS, wantNS)
	}
}

func TestHubConnectorChangedAndSecrets(t *testing.T) {
	h, hub := startWithHub(t, Program{ID: "example", Version: "1.0.0"})

	// ConnectorChanged emits notification frame.
	if err := hub.ConnectorChanged("mail", "inbox"); err != nil {
		t.Fatalf("ConnectorChanged: %v", err)
	}
	ev := h.next()
	if ev.Event != "connector.changed" || ev.ID != "" || ev.Method != "" {
		t.Fatalf("event frame = %+v", ev)
	}
	assertJSONRawEqual(t, ev.Params, `{"contribution":"mail","scope":"inbox"}`)

	// SaveSecret base64-encodes arbitrary binary data.
	secret := []byte{0x00, 0x01, 0xfe, 0xff, 'o', 'k'}
	errs := make(chan error, 1)
	go func() { errs <- hub.SaveSecret(context.Background(), "mail", secret) }()
	req := h.next()
	if req.Method != "connector.secrets.save" {
		t.Fatalf("method = %q", req.Method)
	}
	wantSave := `{"contribution":"mail","data":"` + base64.StdEncoding.EncodeToString(secret) + `"}`
	assertJSONRawEqual(t, req.Params, wantSave)
	h.send(`{"id":"` + req.ID + `","result":{}}`)
	if err := <-errs; err != nil {
		t.Fatalf("SaveSecret: %v", err)
	}

	// LoadSecret decodes base64 bytes.
	type loadOut struct {
		b   []byte
		err error
	}
	loadCh := make(chan loadOut, 1)
	go func() {
		b, err := hub.LoadSecret(context.Background(), "mail")
		loadCh <- loadOut{b, err}
	}()
	req = h.next()
	if req.Method != "connector.secrets.load" {
		t.Fatalf("method = %q", req.Method)
	}
	assertJSONRawEqual(t, req.Params, `{"contribution":"mail"}`)
	h.send(`{"id":"` + req.ID + `","result":{"data":"` + base64.StdEncoding.EncodeToString(secret) + `"}}`)
	got := <-loadCh
	if got.err != nil || !bytes.Equal(got.b, secret) {
		t.Fatalf("LoadSecret = %x, %v; want %x", got.b, got.err, secret)
	}

	// LoadSecret with empty data returns (nil, nil).
	go func() {
		b, err := hub.LoadSecret(context.Background(), "mail")
		loadCh <- loadOut{b, err}
	}()
	req = h.next()
	h.send(`{"id":"` + req.ID + `","result":{}}`)
	got = <-loadCh
	if got.err != nil || got.b != nil {
		t.Fatalf("LoadSecret empty = %#v, %v; want nil, nil", got.b, got.err)
	}

	// LoadSecret with invalid base64 returns decode error.
	go func() {
		b, err := hub.LoadSecret(context.Background(), "mail")
		loadCh <- loadOut{b, err}
	}()
	req = h.next()
	h.send(`{"id":"` + req.ID + `","result":{"data":"!!!not-base64!!!"}}`)
	got = <-loadCh
	if got.err == nil {
		t.Fatalf("LoadSecret invalid base64 succeeded with %x", got.b)
	}

	// LoadSecret propagates RPC errors unchanged.
	go func() {
		b, err := hub.LoadSecret(context.Background(), "mail")
		loadCh <- loadOut{b, err}
	}()
	req = h.next()
	h.send(`{"id":"` + req.ID + `","error":{"code":"permission_denied","message":"denied"}}`)
	got = <-loadCh
	var rpcErr *Error
	if !errors.As(got.err, &rpcErr) || rpcErr.Code != "permission_denied" {
		t.Fatalf("LoadSecret rpc error = %#v", got.err)
	}

	// DeleteSecret sends exact method and params and propagates error.
	go func() { errs <- hub.DeleteSecret(context.Background(), "mail") }()
	req = h.next()
	if req.Method != "connector.secrets.delete" {
		t.Fatalf("method = %q", req.Method)
	}
	assertJSONRawEqual(t, req.Params, `{"contribution":"mail"}`)
	h.send(`{"id":"` + req.ID + `","result":{}}`)
	if err := <-errs; err != nil {
		t.Fatalf("DeleteSecret: %v", err)
	}
}

func TestHubTypedRPCCallsContract(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	boolTrue := true
	intFive := 5
	temp := 0.2
	pinned := "yes"

	type callCase struct {
		name       string
		wantMethod string
		wantParams string
		replyJSON  string
		invoke     func(ctx context.Context, hub *Hub) (any, error)
		verify     func(t *testing.T, got any)
	}

	cases := []callCase{
		{
			name:       "PutPosts",
			wantMethod: "connector.posts.put",
			wantParams: `{"contribution":"feed","posts":[]}`,
			replyJSON:  `{"statuses":["created"]}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.PutPosts(ctx, wire.ConnectorPostsPutParams{
					Contribution: "feed",
					Posts:        []wire.ConnectorPostPut{},
				})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.ConnectorPostsPut)
				if !reflect.DeepEqual(r.Statuses, []string{"created"}) {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "PutItems",
			wantMethod: "connector.items.put",
			wantParams: `{"contribution":"docs","items":[]}`,
			replyJSON:  `{"written":2,"updated":1,"skipped":3}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.PutItems(ctx, wire.ConnectorItemsPutParams{
					Contribution: "docs",
					Items:        []wire.ConnectorKBItem{},
				})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.ConnectorItemsPut)
				if r != (wire.ConnectorItemsPut{Written: 2, Updated: 1, Skipped: 3}) {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "PutComments",
			wantMethod: "connector.posts.comments",
			wantParams: `{"contribution":"feed","id":"item_one","comment_count":1,"comments":[{"text":"hi","at":"2026-12-26T10:00:00Z"}]}`,
			replyJSON:  `{}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return nil, hub.PutComments(ctx, wire.ConnectorPostsCommentsParams{
					Contribution: "feed",
					ID:           "item_one",
					CommentCount: 1,
					Comments:     []wire.ConnectorPostComment{{Text: "hi", At: now}},
				})
			},
		},
		{
			name:       "PendingPosts",
			wantMethod: "connector.posts.pending",
			wantParams: `{"contribution":"feed","limit":10}`,
			replyJSON:  `{"posts":[]}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.PendingPosts(ctx, wire.ConnectorPostsPendingParams{Contribution: "feed", Limit: 10})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.ConnectorPostsPending)
				if r.Posts == nil || len(r.Posts) != 0 {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "ArchivedChats",
			wantMethod: "connector.archive.chats",
			wantParams: `{"contribution":"chat","source":"im"}`,
			replyJSON:  `{"chats":[]}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.ArchivedChats(ctx, wire.ConnectorArchiveChatsParams{Contribution: "chat", Source: "im"})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.ConnectorArchivedChats)
				if r.Chats == nil || len(r.Chats) != 0 {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "RecordSent",
			wantMethod: "sent.record",
			wantParams: `{"contribution":"chat","target":{"room":"run_one"},"text":"sent it"}`,
			replyJSON:  `{}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return nil, hub.RecordSent(ctx, wire.ConnectorSentRecordParams{
					Contribution: "chat",
					Target:       map[string]json.RawMessage{"room": json.RawMessage(`"run_one"`)},
					Text:         "sent it",
				})
			},
		},
		{
			name:       "GhToken",
			wantMethod: "connector.credentials.gh_token",
			wantParams: `{"contribution":"git","machine":"host_example","host":"github.com"}`,
			replyJSON:  `{"token":"tok_123"}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.GhToken(ctx, wire.ConnectorGhTokenParams{
					Contribution: "git",
					Machine:      "host_example",
					Host:         "github.com",
				})
			},
			verify: func(t *testing.T, got any) {
				if got.(string) != "tok_123" {
					t.Fatalf("got %q", got)
				}
			},
		},
		{
			name:       "ChannelReceive",
			wantMethod: "channel.receive",
			wantParams: `{"contribution":"bridge","message":{"id":"message_one","text":"hello"}}`,
			replyJSON:  `{}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return nil, hub.ChannelReceive(ctx, "bridge", wire.ChannelMessage{ID: "message_one", Text: "hello"})
			},
		},
		{
			name:       "ChannelStatus",
			wantMethod: "channel.status",
			wantParams: `{"contribution":"bridge","state":"ok"}`,
			replyJSON:  `{}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return nil, hub.ChannelStatus(ctx, wire.ChannelStatusParams{Contribution: "bridge", State: "ok"})
			},
		},
		{
			name:       "KBList",
			wantMethod: "kb.list",
			wantParams: `{"kind":"chat","limit":20,"offset":5}`,
			replyJSON:  `{"items":[],"tags":["work"],"total":1}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.KBList(ctx, wire.KBListParams{Kind: "chat", Limit: 20, Offset: 5})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.KBListResult)
				if r.Total != 1 || !reflect.DeepEqual(r.Tags, []string{"work"}) {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "KBImportCheckpoint",
			wantMethod: "kb.import_checkpoint",
			wantParams: `{}`,
			replyJSON:  `{"state":"running","approval":"approval_one","read":10,"written":8}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.KBImportCheckpoint(ctx)
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.KBImportCheckpointResult)
				if r.State != wire.KBImportStateRunning || r.Approval != "approval_one" || r.Read != 10 || r.Written != 8 {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "KBSentMarkers",
			wantMethod: "kb.sent_markers",
			wantParams: `{"day":"2026-12-26","approval":"approval_one","after":2}`,
			replyJSON:  `{"markers":[],"next_after":3}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.KBSentMarkers(ctx, wire.KBSentMarkersParams{Day: "2026-12-26", Approval: "approval_one", After: 2})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.KBSentMarkersResult)
				if r.NextAfter != 3 {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "KBRecent",
			wantMethod: "kb.recent",
			wantParams: `{"since":"2026-12-25T00:00:00Z","limit":15}`,
			replyJSON:  `{"items":[],"total":4}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.KBRecent(ctx, wire.KBRecentParams{Since: "2026-12-25T00:00:00Z", Limit: 15})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.KBRecentResult)
				if r.Total != 4 {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "KBGet",
			wantMethod: "kb.get",
			wantParams: `{"kind":"doc","id":"document_one","include_body":true,"recent_chars":5}`,
			replyJSON:  `{"detail":{},"documents":[]}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.KBGet(ctx, wire.KBGetParams{Kind: "doc", ID: "document_one", IncludeBody: true, RecentChars: &intFive})
			},
		},
		{
			name:       "KBDay",
			wantMethod: "kb.day",
			wantParams: `{"id":"chat_one","day":"2026-12-26"}`,
			replyJSON:  `{"day":"2026-12-26","messages":[],"prev":"2026-12-25","next":"","sent_origin":"im"}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.KBDay(ctx, wire.KBDayParams{ID: "chat_one", Day: "2026-12-26"})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.KBDayResult)
				if r.Day != "2026-12-26" || r.Prev != "2026-12-25" || r.SentOrigin != "im" {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "KBSearch",
			wantMethod: "kb.search",
			wantParams: `{"query":"budget","messages":true,"limit":5}`,
			replyJSON:  `{"hits":[]}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.KBSearch(ctx, wire.KBSearchParams{Query: "budget", Messages: &boolTrue, Limit: 5})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.KBSearchResult)
				if r.Hits == nil {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "KBUpdate",
			wantMethod: "kb.update",
			wantParams: `{"kind":"person","id":"item_one","pinned":"yes","lock":true}`,
			replyJSON:  `{"id":"item_one"}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.KBUpdate(ctx, wire.KBUpdateParams{Kind: "person", ID: "item_one", Pinned: &pinned, Lock: &boolTrue})
			},
			verify: func(t *testing.T, got any) {
				if got.(wire.KBUpdateResult).ID != "item_one" {
					t.Fatalf("got %+v", got)
				}
			},
		},
		{
			name:       "KBPutRecording",
			wantMethod: "kb.put_recording",
			wantParams: `{"id":"recording_one","title":"Standup","started_at":"2026-12-26T10:00:00Z"}`,
			replyJSON:  `{"id":"recording_one","revision":2,"created":true}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.KBPutRecording(ctx, wire.KBPutRecordingParams{ID: "recording_one", Title: "Standup", StartedAt: now})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.KBPutRecordingResult)
				if r.ID != "recording_one" || r.Revision != 2 || !r.Created {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "KBPutDoc",
			wantMethod: "kb.put_doc",
			wantParams: `{"id":"document_one","title":"Notes","body":"hello"}`,
			replyJSON:  `{"id":"document_one","revision":4,"created":true}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.KBPutDoc(ctx, wire.KBPutDocParams{ID: "document_one", Title: "Notes", Body: "hello"})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.KBPutDocResult)
				if r.ID != "document_one" || r.Revision != 4 || !r.Created {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "KBPutSpeakerTurns",
			wantMethod: "kb.put_speaker_turns",
			wantParams: `{"id":"recording_one","run":"run_one","engine":"diarize","turns":[]}`,
			replyJSON:  `{"id":"recording_one","changed":true}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.KBPutSpeakerTurns(ctx, wire.KBPutSpeakerTurnsParams{
					ID: "recording_one", Run: "run_one", Engine: "diarize", Turns: []wire.KBRawSpeakerTurn{},
				})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.KBPutSpeakerTurnsResult)
				if r.ID != "recording_one" || !r.Changed {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "KBAckRecordingAudio",
			wantMethod: "kb.ack_recording_audio",
			wantParams: `{"id":"recording_one","held":[[0,10]]}`,
			replyJSON:  `{"id":"recording_one"}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.KBAckRecordingAudio(ctx, wire.KBAckRecordingAudioParams{ID: "recording_one", Held: [][]float64{{0, 10}}})
			},
			verify: func(t *testing.T, got any) {
				if got.(wire.KBAckRecordingAudioResult).ID != "recording_one" {
					t.Fatalf("got %+v", got)
				}
			},
		},
		{
			name:       "KBReadRecordingAudio",
			wantMethod: "kb.read_recording_audio",
			wantParams: `{"id":"recording_one","from_seconds":1.5,"max_bytes":1024}`,
			replyJSON:  `{"id":"recording_one","format":"pcm16","sample_rate":16000,"channels":1,"from_seconds":1.5,"data":"AAAA"}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.KBReadRecordingAudio(ctx, wire.KBReadRecordingAudioParams{ID: "recording_one", FromSeconds: 1.5, MaxBytes: 1024})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.KBReadRecordingAudioResult)
				if r.ID != "recording_one" || r.SampleRate != 16000 || r.Data != "AAAA" {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "KBRegenerateRecap",
			wantMethod: "kb.regenerate_recap",
			wantParams: `{"id":"recording_one","silent":true}`,
			replyJSON:  `{"id":"recording_one","state":"pending"}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.KBRegenerateRecap(ctx, wire.KBRegenerateRecapParams{ID: "recording_one", Silent: true})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.KBRegenerateRecapResult)
				if r.ID != "recording_one" || r.State != wire.KBMinutesStatePending {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "KBOwner",
			wantMethod: "kb.owner",
			wantParams: `{}`,
			replyJSON:  `{"name":"Alice","aliases":["A"],"handles":[]}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.KBOwner(ctx)
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.KBOwner)
				if r.Name != "Alice" || !reflect.DeepEqual(r.Aliases, []string{"A"}) {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "ModelComplete",
			wantMethod: "model.complete",
			wantParams: `{"cache_system":true,"system":"be brief","messages":[{"role":"user","content":"hi"}],"max_tokens":64,"temperature":0.2}`,
			replyJSON:  `{"text":"hello","model":"test-model","stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":2,"requests":1}}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.ModelComplete(ctx, wire.ModelCompleteParams{
					CacheSystem: true,
					System:      "be brief",
					Messages:    []wire.ModelMessage{{Role: "user", Content: "hi"}},
					MaxTokens:   64,
					Temperature: &temp,
				})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.ModelCompleteResult)
				if r.Text != "hello" || r.Model != "test-model" || r.Usage.InputTokens != 3 {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "ActivityRead",
			wantMethod: "activity.read",
			wantParams: `{"selector":"owner_activity","from":"2026-12-26T10:00:00Z","to":"2026-12-26T11:00:00Z"}`,
			replyJSON:  `{"selector":"owner_activity","truncated":true}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.ActivityRead(ctx, wire.ActivityReadParams{
					Selector: wire.ActivityReadParamsOwnerActivity,
					From:     now,
					To:       now.Add(time.Hour),
				})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.ActivityReadResult)
				if r.Selector != wire.ActivityReadResultOwnerActivity || !r.Truncated {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "AssistantConversations",
			wantMethod: "assistant.conversations",
			wantParams: `{"since":"2026-12-26T00:00:00Z","limit":10}`,
			replyJSON:  `{"items":[],"total":2}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.AssistantConversations(ctx, wire.AssistantConversationsParams{
					Since: "2026-12-26T00:00:00Z", Limit: 10,
				})
			},
			verify: func(t *testing.T, got any) {
				if got.(wire.AssistantConversationsResult).Total != 2 {
					t.Fatalf("got %+v", got)
				}
			},
		},
		{
			name:       "AssistantMessages",
			wantMethod: "assistant.messages",
			wantParams: `{"id":"conversation_one","after_seq":5,"limit":20}`,
			replyJSON:  `{"messages":[],"next_seq":6}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.AssistantMessages(ctx, wire.AssistantMessagesParams{ID: "conversation_one", AfterSeq: &intFive, Limit: 20})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.AssistantMessagesResult)
				if r.NextSeq == nil || *r.NextSeq != 6 {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "AssistantSessionPlaces",
			wantMethod: "assistant.session_places",
			wantParams: `{"ids":["session_one","session_two"]}`,
			replyJSON:  `{"items":[]}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.AssistantSessionPlaces(ctx, wire.AssistantSessionPlacesParams{Ids: []string{"session_one", "session_two"}})
			},
			verify: func(t *testing.T, got any) {
				if got.(wire.AssistantSessionPlacesResult).Items == nil {
					t.Fatalf("got %+v", got)
				}
			},
		},
		{
			name:       "AssistantMemory",
			wantMethod: "assistant.memory",
			wantParams: `{"include_content":true}`,
			replyJSON:  `{"entries":[]}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.AssistantMemory(ctx, wire.AssistantMemoryParams{IncludeContent: true})
			},
			verify: func(t *testing.T, got any) {
				if got.(wire.AssistantMemoryResult).Entries == nil {
					t.Fatalf("got %+v", got)
				}
			},
		},
		{
			name:       "AssistantDataStatus",
			wantMethod: "assistant.data_status",
			wantParams: `{}`,
			replyJSON:  `{"items":[]}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.AssistantDataStatus(ctx)
			},
			verify: func(t *testing.T, got any) {
				if got.(wire.AssistantDataStatusResult).Items == nil {
					t.Fatalf("got %+v", got)
				}
			},
		},
		{
			name:       "MachinesPairLink",
			wantMethod: "machines.pair_link",
			wantParams: `{"machine_id":"host_example","name":"workstation_example","os":"linux"}`,
			replyJSON:  `{"machine_id":"host_example","name":"workstation_example","link":"persona://link?t=1","expires_at":"2026-12-26T10:00:00Z","pending":true}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.MachinesPairLink(ctx, wire.MachinesPairLinkParams{MachineID: "host_example", Name: "workstation_example", OS: "linux"})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.MachinesPairLinkResult)
				if r.MachineID != "host_example" || r.Link != "persona://link?t=1" || !r.Pending {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "MachinesStatus",
			wantMethod: "machines.status",
			wantParams: `{"machine_id":"host_example"}`,
			replyJSON:  `{"machine_id":"host_example","exists":true,"online":true,"node_online":true,"pending":false}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.MachinesStatus(ctx, wire.MachinesStatusParams{MachineID: "host_example"})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.MachinesStatusResult)
				if !r.Exists || !r.Online || !r.NodeOnline {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "MachineUsageSnapshot",
			wantMethod: "machines.usage_snapshot",
			wantParams: `{"machine_id":"host_example"}`,
			replyJSON:  `{"as_of":"2026-12-26T10:00:00Z","entries":[],"truncated":false}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.MachineUsageSnapshot(ctx, wire.MachineUsageParams{MachineID: "host_example"})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.MachineUsageSnapshot)
				if !r.AsOf.Equal(now) || r.Truncated {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "RunReview",
			wantMethod: "review.run",
			wantParams: `{"ticket":"ticket_one","instructions":"check diff","max_output_tokens":200}`,
			replyJSON:  `{"snapshot":{},"text":"lgtm","truncated":false,"provider":"p","model":"m","used":12}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.RunReview(ctx, wire.ReviewRunParams{
					Ticket: "ticket_one", Instructions: "check diff", MaxOutputTokens: 200,
				})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.ReviewRunResult)
				if r.Text != "lgtm" || r.Provider != "p" || r.Used != 12 {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "MachinesExec",
			wantMethod: "machines.exec",
			wantParams: `{"machine_id":"host_example","argv":["echo","ok"],"timeout_ms":5000}`,
			replyJSON:  `{"machine_id":"host_example","exit_code":0,"output":"ok\n","truncated":false,"duration_ms":11}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.MachinesExec(ctx, wire.MachinesExecParams{
					MachineID: "host_example", Argv: []string{"echo", "ok"}, TimeoutMs: 5000,
				})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.MachinesExecResult)
				if r.ExitCode != 0 || r.Output != "ok\n" || r.DurationMs != 11 {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "BrowserMachines",
			wantMethod: "browser.machines",
			wantParams: `{"backend":"chrome"}`,
			replyJSON:  `{"machines":[]}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.BrowserMachines(ctx, wire.BrowserMachinesParams{Backend: "chrome"})
			},
			verify: func(t *testing.T, got any) {
				if got.(wire.BrowserMachinesResult).Machines == nil {
					t.Fatalf("got %+v", got)
				}
			},
		},
		{
			name:       "BrowserRun",
			wantMethod: "browser.run",
			wantParams: `{"machine_id":"host_example","slot":"default","script":"return 1"}`,
			replyJSON:  `{"backend":"chrome","output":"1"}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.BrowserRun(ctx, wire.BrowserRunParams{MachineID: "host_example", Slot: "default", Script: "return 1"})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.BrowserRunResult)
				if r.Backend != "chrome" || r.Output != "1" {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "AssistantEvent",
			wantMethod: "assistant.event",
			wantParams: `{"key":"alert-1","title":"Disk low","body":"95%"}`,
			replyJSON:  `{"delivery":"queued"}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.AssistantEvent(ctx, wire.AssistantEventParams{Key: "alert-1", Title: "Disk low", Body: "95%"})
			},
			verify: func(t *testing.T, got any) {
				if got.(wire.AssistantEventResult).Delivery != "queued" {
					t.Fatalf("got %+v", got)
				}
			},
		},
		{
			name:       "DeviceRelayDevices",
			wantMethod: "device.relay.devices",
			wantParams: `{"channel":"camera"}`,
			replyJSON:  `{"devices":[]}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.DeviceRelayDevices(ctx, wire.DeviceRelayDevicesParams{Channel: "camera"})
			},
			verify: func(t *testing.T, got any) {
				if got.(wire.DeviceRelayDevicesResult).Devices == nil {
					t.Fatalf("got %+v", got)
				}
			},
		},
		{
			name:       "DeviceRelayCall",
			wantMethod: "device.relay.call",
			wantParams: `{"device_id":"device_example","channel":"camera","call_id":"call_one","payload":{"cmd":"snap"}}`,
			replyJSON:  `{"call_id":"call_one","device_id":"device_example","channel":"camera","ok":true,"result":{"bytes":42}}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.DeviceRelayCall(ctx, wire.DeviceRelayCallParams{
					DeviceID: "device_example",
					Channel:  "camera",
					CallID:   "call_one",
					Payload:  wire.DeviceRelayPayload(`{"cmd":"snap"}`),
				})
			},
			verify: func(t *testing.T, got any) {
				r := got.(wire.DeviceRelayCallResult)
				if !r.Ok || r.CallID != "call_one" || string(r.Result) != `{"bytes":42}` {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name:       "DeviceRelayCancel",
			wantMethod: "device.relay.cancel",
			wantParams: `{"device_id":"device_example","channel":"camera","call_id":"call_one","reason":"timeout"}`,
			replyJSON:  `{"cancelled":true}`,
			invoke: func(ctx context.Context, hub *Hub) (any, error) {
				return hub.DeviceRelayCancel(ctx, wire.DeviceRelayCancelParams{
					DeviceID: "device_example", Channel: "camera", CallID: "call_one", Reason: "timeout",
				})
			},
			verify: func(t *testing.T, got any) {
				if !got.(wire.DeviceRelayCancelResult).Cancelled {
					t.Fatalf("got %+v", got)
				}
			},
		},
	}

	h, hub := startWithHub(t, Program{ID: "example", Version: "1.0.0"})

	for _, tc := range cases {
		t.Run(tc.name+"/success", func(t *testing.T) {
			type out struct {
				val any
				err error
			}
			ch := make(chan out, 1)
			go func() {
				v, err := tc.invoke(context.Background(), hub)
				ch <- out{v, err}
			}()
			f := h.next()
			if f.Method != tc.wantMethod {
				t.Fatalf("method = %q, want %q", f.Method, tc.wantMethod)
			}
			assertJSONRawEqual(t, f.Params, tc.wantParams)
			h.send(`{"id":"` + f.ID + `","result":` + tc.replyJSON + `}`)
			got := <-ch
			if got.err != nil {
				t.Fatalf("unexpected error: %v", got.err)
			}
			if tc.verify != nil {
				tc.verify(t, got.val)
			}
		})

		t.Run(tc.name+"/error_propagated", func(t *testing.T) {
			ch := make(chan error, 1)
			go func() {
				_, err := tc.invoke(context.Background(), hub)
				ch <- err
			}()
			f := h.next()
			if f.Method != tc.wantMethod {
				t.Fatalf("method = %q, want %q", f.Method, tc.wantMethod)
			}
			h.send(`{"id":"` + f.ID + `","error":{"code":"permission_denied","message":"missing grant","data":{"method":"` + tc.wantMethod + `"}}}`)
			err := <-ch
			var e *Error
			if !errors.As(err, &e) || e.Code != "permission_denied" || e.Message != "missing grant" {
				t.Fatalf("error = %#v, want permission_denied", err)
			}
			if !strings.Contains(string(e.Data), tc.wantMethod) {
				t.Fatalf("error data = %s", e.Data)
			}
		})
	}
}

func TestAPIBroadcastBoundaryCases(t *testing.T) {
	t.Run("nil hub or nil peer returns ErrClosed", func(t *testing.T) {
		var nilHub *Hub
		if err := nilHub.APIBroadcast(context.Background(), "ev", nil); !errors.Is(err, ErrClosed) {
			t.Fatalf("nil hub = %v, want ErrClosed", err)
		}
		if err := (&Hub{}).APIBroadcast(context.Background(), "ev", nil); !errors.Is(err, ErrClosed) {
			t.Fatalf("zero hub = %v, want ErrClosed", err)
		}
	})

	t.Run("typed nil map, null pointer, nil ctx, and non-marshalable payload", func(t *testing.T) {
		h, hub := startWithHub(t, Program{ID: "example", Version: "1.0.0"})

		var nilMap map[string]any
		// Passing nil ctx is explicitly supported by APIBroadcast.
		//nolint:staticcheck // testing nil context guard intentionally
		if err := hub.APIBroadcast(nil, "  ev.map  ", nilMap); err != nil {
			t.Fatalf("typed nil map: %v", err)
		}
		f := h.next()
		if f.Event != "api.broadcast" {
			t.Fatalf("event = %q", f.Event)
		}
		assertJSONRawEqual(t, f.Params, `{"type":"ev.map"}`)

		type box struct{ X int }
		var nilPtr *box
		if err := hub.APIBroadcast(context.Background(), "ev.null", nilPtr); err != nil {
			t.Fatalf("typed nil struct ptr: %v", err)
		}
		assertJSONRawEqual(t, h.next().Params, `{"type":"ev.null"}`)

		// Overwrites caller's "type" key without mutating the map.
		orig := map[string]any{"type": "spoofed", "n": 1}
		if err := hub.APIBroadcast(context.Background(), "ev.real", orig); err != nil {
			t.Fatalf("overwrite type: %v", err)
		}
		assertJSONRawEqual(t, h.next().Params, `{"type":"ev.real","n":1}`)
		if orig["type"] != "spoofed" {
			t.Fatalf("caller map mutated: %#v", orig)
		}

		// Struct that fails json.Marshal propagates marshal error.
		if err := hub.APIBroadcast(context.Background(), "ev.bad", make(chan int)); err == nil {
			t.Fatal("expected marshal error for chan payload")
		}

		// Scalar payload rejected as non-object.
		if err := hub.APIBroadcast(context.Background(), "ev.scalar", 42); err == nil {
			t.Fatal("expected error for scalar payload")
		}
	})
}

func TestHubCallsConcurrentSafety(t *testing.T) {
	h, hub := startWithHub(t, Program{ID: "example", Version: "1.0.0"})

	const workers = 16
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range workers {
			f := h.next()
			switch f.Method {
			case "kb.owner":
				h.send(`{"id":"` + f.ID + `","result":{"name":"Owner","aliases":[],"handles":[]}}`)
			case "machines.status":
				h.send(`{"id":"` + f.ID + `","result":{"machine_id":"host_example","exists":true,"online":true,"node_online":true,"pending":false}}`)
			default:
				h.send(`{"id":"` + f.ID + `","error":{"code":"unknown_method","message":"unexpected"}}`)
			}
		}
	}()

	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				owner, err := hub.KBOwner(context.Background())
				if err == nil && owner.Name != "Owner" {
					err = errors.New("unexpected owner name")
				}
				errs <- err
				return
			}
			st, err := hub.MachinesStatus(context.Background(), wire.MachinesStatusParams{MachineID: "host_example"})
			if err == nil && !st.Online {
				err = errors.New("expected online machine")
			}
			errs <- err
		}(i)
	}
	wg.Wait()
	<-done
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent RPC call failed: %v", err)
		}
	}
}

func assertJSONRawEqual(t *testing.T, got json.RawMessage, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("unmarshal got %s: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("unmarshal want %s: %v", want, err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Fatalf("json = %s, want %s", got, want)
	}
}
