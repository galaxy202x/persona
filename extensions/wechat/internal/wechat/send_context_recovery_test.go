package wechat

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/wechat/internal/wechat/ilink"
	"github.com/nwverse/persona/sdk/go/wire"
)

// newSendRecoveryBot is a bound bot with an installed iLink client, no polling goroutine, and a fresh quote store.
func newSendRecoveryBot(t *testing.T, f *fakeILink, hub *fakeHub, sec *memSecrets) (*Bot, ilink.Credentials, *ilink.Client) {
	t.Helper()
	bot := New(Options{
		Hub:     hub,
		Lang:    langEn,
		DataDir: t.TempDir(),
		NewClient: func(base, token string) (*ilink.Client, error) {
			return ilink.New(ilink.Options{BaseURL: base, Token: token, Agent: "Persona/test", HTTP: &http.Client{Transport: f}})
		},
	}, sec)
	creds := ilink.Credentials{Token: "BT", BotID: "bot@im.bot", UserID: owner, BaseURL: ilink.AuthOrigin}
	c, err := bot.opt.NewClient(creds.BaseURL, creds.Token)
	if err != nil {
		t.Fatal(err)
	}
	bot.mu.Lock()
	bot.loaded = true
	bot.client = c
	bot.st.Creds = &creds
	bot.st.Context = "old-context"
	bot.mu.Unlock()
	return bot, creds, c
}

func currentTally(f *fakeILink) tally {
	sends, urls, _ := f.calls()
	return tally{sends: sends, uploadURLs: urls, cdn: len(f.cdnUploads())}
}

// A picture send refused because the conversation context may be stale must stop the send as an actionable
// failure, keep its uploaded picture, and resume after the owner writes again instead of marking the picture
// permanently skipped.
func TestImageContextRejectionStopsSendAndResumesAfterFreshOwnerContext(t *testing.T) {
	for _, reason := range []string{"", "prepare failed", "unknown error"} {
		name := reason
		if name == "" {
			name = "bare rejection"
		}
		t.Run(name, func(t *testing.T) {
			f := newFakeILink(t)
			hub := &fakeHub{}
			bot, creds, c := newSendRecoveryBot(t, f, hub, &memSecrets{})
			body := map[string]any{"ret": -2}
			if reason != "" {
				body["errmsg"] = reason
			}
			f.answer("/ilink/bot/sendmessage", fakeAnswer{body: body})
			p := wire.ChannelSendParams{Contribution: ID, Ref: "answer:image-context", ReplyTo: "message:1",
				Kind: wire.ChannelSendKindAnswer, Images: []wire.ChannelBlob{testPicture(1)}}
			ctx := context.Background()

			_, err := bot.Send(ctx, p)
			var sf sendFailed
			if !errors.As(err, &sf) || err.Error() != tr(langEn, "chat.send_context") {
				t.Fatalf("image context rejection returned %v, want %q", err, tr(langEn, "chat.send_context"))
			}
			if texts := f.texts(); len(texts) != 0 {
				t.Fatalf("a context-rejected picture was skipped and reported: %+v", texts)
			}
			bot.mu.Lock()
			pr, kept := bot.progress[p.Ref]
			bot.mu.Unlock()
			if !kept || pr.upload.Query == "" || len(pr.done) != 0 || len(pr.skipped) != 0 {
				t.Fatalf("progress after context rejection = %+v (kept=%v), want the kept upload and no skipped picture", pr, kept)
			}
			first := currentTally(f)

			// The owner writes again, giving the send a fresh conversation context.
			bot.handle(ctx, c, creds, ilink.Message{ID: "message:2", SvrID: "2", From: owner, ContextToken: "fresh-context", Text: "fresh"})
			if got := hub.got(); len(got) != 1 || got[0].Text != "fresh" {
				t.Fatalf("fresh owner message = %+v", got)
			}

			if _, err := bot.Send(ctx, p); err != nil {
				t.Fatalf("resumed send after fresh owner context: %v", err)
			}
			if got := currentTally(f).minus(first); got != (tally{sends: 1}) {
				t.Fatalf("resumed send calls %+v, want only the picture send with the kept upload", got)
			}
			pics, plain := f.sentPictures(t)
			if len(pics) != 1 || pics[0].To != owner || pics[0].Context != "fresh-context" || !samePicture(plain[0], testPicture(1)) {
				t.Fatalf("sent pictures %+v, want the picture delivered in the fresh context", pics)
			}
			if texts := f.texts(); len(texts) != 0 {
				t.Fatalf("resumed send sent unexpected text: %+v", texts)
			}
			f.mu.Lock()
			ids := slices.Clone(f.clientIDs)
			f.mu.Unlock()
			if len(ids) != 2 || ids[0] != ids[1] || !strings.HasPrefix(ids[0], "persona-") {
				t.Fatalf("client_ids %v, want the same id for both attempts", ids)
			}
			bot.mu.Lock()
			_, stillKept := bot.progress[p.Ref]
			bot.mu.Unlock()
			if stillKept {
				t.Fatal("progress was kept after the resumed send went through")
			}
		})
	}
}

// A same-account credential rotation stops an in-flight multi-part send as a retryable failure instead of sending
// the remaining parts with the superseded client, keeps the confirmed progress, and resumes on the new client.
func TestSendStopsOnSameAccountCredentialRotationAndResumesWithNewClient(t *testing.T) {
	f := newFakeILink(t)
	hub := &fakeHub{}
	sec := &memSecrets{}
	bot, credsA, _ := newSendRecoveryBot(t, f, hub, sec)
	secondEntered := make(chan struct{}, 1)
	releaseSecond := make(chan struct{})
	f.answer("/ilink/bot/sendmessage",
		fakeAnswer{},
		fakeAnswer{status: http.StatusInternalServerError, before: func(context.Context, map[string]any) {
			select {
			case secondEntered <- struct{}{}:
			default:
			}
			<-releaseSecond
		}})
	countWaits(t)
	twoParts := strings.Repeat("answer-body-", 300) // splits into two WeChat pieces
	p := wire.ChannelSendParams{Contribution: ID, Ref: "answer:rotation", Kind: wire.ChannelSendKindAnswer, Text: twoParts}
	ctx := context.Background()
	sendDone := make(chan error, 1)
	go func() {
		_, err := bot.Send(ctx, p)
		sendDone <- err
	}()
	waitCh(t, secondEntered, "the second text piece send")

	credsB := ilink.Credentials{Token: "BT2", BotID: credsA.BotID, UserID: credsA.UserID, BaseURL: credsA.BaseURL}
	bot.bound(ctx, credsB)
	clientB, err := bot.opt.NewClient(credsB.BaseURL, credsB.Token)
	if err != nil {
		t.Fatal(err)
	}
	bot.mu.Lock()
	bot.client = clientB
	bot.mu.Unlock()
	close(releaseSecond)
	err = waitErrCh(t, sendDone, "the rotated send")
	var sf sendFailed
	if !errors.As(err, &sf) || errors.Is(err, errRebound) {
		t.Fatalf("send across same-account rotation returned %v, want a retryable sendFailed", err)
	}
	bot.mu.Lock()
	pr, kept := bot.progress[p.Ref]
	bot.mu.Unlock()
	parts := splitText(p.Text)
	ids := sendIDsOf(p.Ref, credsA.UserID, 1, messageSum(parts, nil), len(parts), 0)
	if !kept || len(pr.done) != 1 || !pr.done[ids.parts[0]] || pr.done[ids.parts[1]] {
		t.Fatalf("progress across same-account rotation = %+v (kept=%v), want only the first piece confirmed", pr, kept)
	}
	f.mu.Lock()
	requestsBeforeRetry := append([]fakeRequest(nil), f.requests...)
	f.mu.Unlock()
	for _, req := range requestsBeforeRetry {
		if req.Path == "/ilink/bot/sendmessage" && req.Auth == "Bearer BT2" {
			t.Fatal("the superseded send used the new token before the hub retried")
		}
	}

	before := currentTally(f)
	if _, err := bot.Send(ctx, p); err != nil {
		t.Fatalf("resumed send on the new client: %v", err)
	}
	if got := currentTally(f).minus(before); got != (tally{sends: 1}) {
		t.Fatalf("resumed send calls %+v, want only the second piece", got)
	}
	f.mu.Lock()
	requestsAfter := append([]fakeRequest(nil), f.requests...)
	f.mu.Unlock()
	lastSend := fakeRequest{}
	for _, req := range requestsAfter {
		if req.Path == "/ilink/bot/sendmessage" {
			lastSend = req
		}
	}
	if lastSend.Auth != "Bearer BT2" {
		t.Fatalf("resumed piece used Authorization %q, want the new token", lastSend.Auth)
	}
	if texts := f.texts(); len(texts) != 2 || texts[0].Text != parts[0] || texts[1].Text != parts[1] {
		t.Fatalf("delivered texts %+v, want both pieces once", texts)
	}
}
