package wechat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/wechat/internal/wechat/ilink"
	"github.com/nwverse/persona/sdk/go/wire"
)

type propSendAttempt struct {
	clientID, context, text string
	itemType                int
}

type propDelivery struct {
	to, context, text, clientID string
	itemType                    int
}

// propILink is a deterministic in-memory iLink transport for the seeded state-machine property test.
type propILink struct {
	mu            sync.Mutex
	rejectContext string
	refusePicture bool
	tokenOwner    map[string]string
	requests      int
	uploads       int
	uploadSeq     int
	sendSeq       int
	attempts      []propSendAttempt
	deliveries    []propDelivery
	violations    []string
}

func (p *propILink) setReject(context string) {
	p.mu.Lock()
	p.rejectContext = context
	p.mu.Unlock()
}

func (p *propILink) setRefuse(on bool) {
	p.mu.Lock()
	p.refusePicture = on
	p.mu.Unlock()
}

func (p *propILink) requestCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.requests
}

func (p *propILink) uploadCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.uploads
}

func (p *propILink) deliverySnapshot() []propDelivery {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]propDelivery(nil), p.deliveries...)
}

func (p *propILink) attemptSnapshot() []propSendAttempt {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]propSendAttempt(nil), p.attempts...)
}

func (p *propILink) RoundTrip(req *http.Request) (*http.Response, error) {
	raw, _ := io.ReadAll(req.Body)
	if req.Body != nil {
		req.Body.Close()
	}
	reply := func(status int, header http.Header, body string) (*http.Response, error) {
		if header == nil {
			header = http.Header{"Content-Type": []string{"application/json"}}
		}
		return &http.Response{
			StatusCode: status,
			Header:     header,
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	}
	p.mu.Lock()
	p.requests++
	p.mu.Unlock()
	if req.URL.Path == "/c2c/upload" {
		key := req.URL.Query().Get("filekey")
		p.mu.Lock()
		p.uploads++
		p.mu.Unlock()
		return reply(http.StatusOK, http.Header{"X-Encrypted-Param": []string{"DL-" + key}}, "")
	}
	var body map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	switch req.URL.Path {
	case "/ilink/bot/getupdates":
		return reply(http.StatusOK, nil, `{"errcode":-14}`)
	case "/ilink/bot/getconfig":
		return reply(http.StatusOK, nil, `{"ret":0,"typing_ticket":"ticket-prop"}`)
	case "/ilink/bot/getuploadurl":
		p.mu.Lock()
		p.uploadSeq++
		param := fmt.Sprintf("UP-%d", p.uploadSeq)
		p.mu.Unlock()
		return reply(http.StatusOK, nil, fmt.Sprintf(`{"ret":0,"upload_param":%q}`, param))
	case "/ilink/bot/sendmessage":
		msg, _ := body["msg"].(map[string]any)
		to, _ := msg["to_user_id"].(string)
		ctxTok, _ := msg["context_token"].(string)
		clientID, _ := msg["client_id"].(string)
		itemType := 0
		text := ""
		if items, ok := msg["item_list"].([]any); ok && len(items) > 0 {
			if item, ok := items[0].(map[string]any); ok {
				if n, ok := item["type"].(float64); ok {
					itemType = int(n)
				}
				if ti, ok := item["text_item"].(map[string]any); ok {
					text, _ = ti["text"].(string)
				}
			}
		}
		auth := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
		p.mu.Lock()
		defer p.mu.Unlock()
		p.attempts = append(p.attempts, propSendAttempt{clientID: clientID, context: ctxTok, text: text, itemType: itemType})
		if owner := p.tokenOwner[auth]; owner != "" && owner != to {
			p.violations = append(p.violations, fmt.Sprintf("token %q owned by %s sent to %s", auth, owner, to))
		}
		if p.rejectContext != "" && ctxTok == p.rejectContext {
			return reply(http.StatusOK, nil, `{"ret":-2}`)
		}
		if p.refusePicture && itemType == 2 {
			return reply(http.StatusOK, nil, `{"ret":-1}`)
		}
		p.sendSeq++
		id := fmt.Sprintf("srv-%d", p.sendSeq)
		p.deliveries = append(p.deliveries, propDelivery{to: to, context: ctxTok, text: text, clientID: clientID, itemType: itemType})
		return reply(http.StatusOK, nil, fmt.Sprintf(`{"ret":0,"message_id":%q}`, id))
	default:
		return reply(http.StatusOK, nil, `{"ret":0}`)
	}
}

var propCredentials = []ilink.Credentials{
	{Token: "tok-a", BotID: "bot-a", UserID: "alpha@im.wechat", BaseURL: "https://ilinkai.weixin.qq.com/"},
	{Token: "tok-a", BotID: "bot-a", UserID: "alpha@im.wechat", BaseURL: "https://ilinkai.wechat.com/"},
	{Token: "tok-a2", BotID: "bot-a", UserID: "alpha@im.wechat", BaseURL: "https://ilinkai.weixin.qq.com/"},
	{Token: "tok-b", BotID: "bot-b", UserID: "beta@im.wechat", BaseURL: "https://ilinkai.wechat.com/"},
	{Token: "tok-b", BotID: "bot-b", UserID: "beta@im.wechat", BaseURL: "https://ilinkai.weixin.qq.com/"},
}

type propQuoteRecord struct {
	text, svr string
	gen       int
}

// TestWechatCredentialAndSendStateMachineBoundedSeededProperty drives bounded deterministic state transitions
// across credential rotation (same-token base changes, same-account token changes, cross-account rebinds), logout,
// owner messages, quote restoration and reset, context-rejected sends with fresh-context recovery, refused
// pictures, typing, stale serve attempts, and concurrent interleavings, checking invariants after every step and
// requiring every modeled transition to execute across the seeded runs.
func TestWechatCredentialAndSendStateMachineBoundedSeededProperty(t *testing.T) {
	type coverage struct {
		binds                  atomic.Int64
		baseRotations          atomic.Int64
		tokenRotations         atomic.Int64
		crossAccountRebinds    atomic.Int64
		logouts                atomic.Int64
		ownerHandles           atomic.Int64
		textSends              atomic.Int64
		imageSends             atomic.Int64
		sendsCannotSend        atomic.Int64
		sendsWithoutClient     atomic.Int64
		contextRejections      atomic.Int64
		contextResumes         atomic.Int64
		imageContextKept       atomic.Int64
		imageContextUploads    atomic.Int64
		pictureSkips           atomic.Int64
		typingOn               atomic.Int64
		typingOff              atomic.Int64
		staleServeFenced       atomic.Int64
		staleUnbindRejected    atomic.Int64
		quoteRestores          atomic.Int64
		crossAccountQuotesGone atomic.Int64
		clientsAttached        atomic.Int64
	}
	var cov coverage

	seeds := []uint64{1, 2, 3, 5, 7, 11, 13, 17, 19, 23, 29, 31, 37, 41, 43, 20261229}
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
			now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
			transport := &propILink{tokenOwner: map[string]string{
				"tok-a":  "alpha@im.wechat",
				"tok-a2": "alpha@im.wechat",
				"tok-b":  "beta@im.wechat",
			}}
			hub := &fakeHub{}
			sec := &memSecrets{}
			var clientMu sync.Mutex
			clientCreds := map[*ilink.Client]ilink.Credentials{}
			bot := New(Options{
				Hub:     hub,
				Lang:    langEn,
				DataDir: t.TempDir(),
				Now:     func() time.Time { return now },
				NewClient: func(base, token string) (*ilink.Client, error) {
					c, err := ilink.New(ilink.Options{BaseURL: base, Token: token, Agent: "Persona/test", HTTP: &http.Client{Transport: transport}})
					if err != nil {
						return nil, err
					}
					creds := ilink.Credentials{Token: token, BaseURL: base}
					for _, cand := range propCredentials {
						if cand.Token == token && cand.BaseURL == base {
							creds = cand
							break
						}
					}
					clientMu.Lock()
					clientCreds[c] = creds
					clientMu.Unlock()
					return c, nil
				},
			}, sec)
			bot.mu.Lock()
			bot.loaded = true
			bot.mu.Unlock()
			ctx := context.Background()

			getCreds := func() *ilink.Credentials {
				bot.mu.Lock()
				defer bot.mu.Unlock()
				if bot.st.Creds == nil {
					return nil
				}
				cp := *bot.st.Creds
				return &cp
			}
			installClient := func() bool {
				bot.mu.Lock()
				defer bot.mu.Unlock()
				if bot.st.Creds == nil || bot.client != nil {
					return false
				}
				c, err := bot.opt.NewClient(bot.st.Creds.BaseURL, bot.st.Creds.Token)
				if err != nil {
					return false
				}
				bot.client = c
				return true
			}
			checkInvariants := func(label string) {
				t.Helper()
				transport.mu.Lock()
				violations := append([]string(nil), transport.violations...)
				transport.mu.Unlock()
				if len(violations) != 0 {
					t.Fatalf("%s: cross-account send violation: %s", label, violations[0])
				}
				bot.mu.Lock()
				var creds *ilink.Credentials
				if bot.st.Creds != nil {
					cp := *bot.st.Creds
					creds = &cp
				}
				client, typing := bot.client, bot.typing
				ctxTok, cursor := bot.st.Context, bot.st.Cursor
				seenLen, progLen, roundLen := len(bot.st.Seen), len(bot.progress), len(bot.rounds)
				lastEvent := bot.status.LastEvent
				bot.mu.Unlock()
				if client != nil {
					clientMu.Lock()
					cc, ok := clientCreds[client]
					clientMu.Unlock()
					if !ok || creds == nil || cc != *creds {
						t.Fatalf("%s: installed client does not belong to the bound credentials", label)
					}
				}
				if typing != nil && client == nil {
					t.Fatalf("%s: typing ticket retained without a client", label)
				}
				if creds == nil && (client != nil || typing != nil || ctxTok != "" || cursor != "" || seenLen != 0 || progLen != 0 || roundLen != 0 || !lastEvent.IsZero()) {
					t.Fatalf("%s: unbound state retained residue: client=%v typing=%v ctx=%q cursor=%q seen=%d progress=%d rounds=%d lastEvent=%v",
						label, client != nil, typing != nil, ctxTok, cursor, seenLen, progLen, roundLen, lastEvent)
				}
				persisted := sec.state(t)
				if (persisted.Creds == nil) != (creds == nil) || (creds != nil && *persisted.Creds != *creds) {
					t.Fatalf("%s: persisted credentials disagree with memory: persisted=%+v memory=%+v", label, persisted.Creds, creds)
				}
				bot.quotes.mu.Lock()
				quoteIDs := make([]string, 0, len(bot.quotes.entries))
				for id := range bot.quotes.entries {
					quoteIDs = append(quoteIDs, id)
				}
				bot.quotes.mu.Unlock()
				if creds == nil {
					if len(quoteIDs) != 0 {
						t.Fatalf("%s: quote store kept %d entries while unbound", label, len(quoteIDs))
					}
				} else {
					prefix := strings.SplitN(quoteCacheID(creds.UserID, "probe"), "\x00", 2)[0]
					for _, id := range quoteIDs {
						if !strings.HasPrefix(id, prefix) {
							t.Fatalf("%s: quote entry from another account survived: %q", label, id)
						}
					}
				}
			}
			var msgSeq, svrSeq, quoteGen int
			lastQuote := map[string]propQuoteRecord{}
			recordOwnerMessage := func(creds ilink.Credentials, c *ilink.Client, text, svr, ctxTok string) {
				msgSeq++
				before := len(hub.got())
				bot.handle(ctx, c, creds, ilink.Message{
					ID:           fmt.Sprintf("message:%d", msgSeq),
					SvrID:        svr,
					From:         creds.UserID,
					ContextToken: ctxTok,
					Text:         text,
				})
				got := hub.got()
				if len(got) != before+1 || got[len(got)-1].Text != text {
					t.Fatalf("owner message %q was not handed to the hub", text)
				}
			}
			rememberQuote := func(creds ilink.Credentials, text, svr string) {
				lastQuote[creds.UserID] = propQuoteRecord{text: text, svr: svr, gen: quoteGen}
			}

			// Warm-up: bound account with an installed client and a fresh owner context.
			startCreds := propCredentials[int(seed)%len(propCredentials)]
			bot.bound(ctx, startCreds)
			installClient()
			bot.mu.Lock()
			startClient := bot.client
			bot.mu.Unlock()
			svrSeq++
			startSvr := fmt.Sprintf("svr-%d", svrSeq)
			startText := fmt.Sprintf("warmup-%d", seed)
			recordOwnerMessage(startCreds, startClient, startText, startSvr, fmt.Sprintf("ctx-warm-%d", seed))
			rememberQuote(startCreds, startText, startSvr)
			checkInvariants(fmt.Sprintf("seed=%d warmup", seed))

			for step := range 24 {
				label := fmt.Sprintf("seed=%d step=%d", seed, step)
				switch rng.IntN(12) {
				case 0: // credential bind/rebind, including same-token base rotation
					old := getCreds()
					oldGen := quoteGen
					next := propCredentials[rng.IntN(len(propCredentials))]
					bot.bound(ctx, next)
					cov.binds.Add(1)
					accountChanged := old == nil || old.UserID != next.UserID || old.BotID != next.BotID
					switch {
					case old == nil:
					case old.Token == next.Token && old.UserID == next.UserID && old.BotID == next.BotID && old.BaseURL != next.BaseURL:
						cov.baseRotations.Add(1)
					case old.Token != next.Token && old.UserID == next.UserID && old.BotID == next.BotID:
						cov.tokenRotations.Add(1)
					case accountChanged:
						cov.crossAccountRebinds.Add(1)
					}
					if accountChanged {
						quoteGen++
					}
					if old != nil && accountChanged {
						if rec, ok := lastQuote[old.UserID]; ok && rec.gen == oldGen {
							if got := bot.compose(ctx, nil, old.UserID, ilink.Message{ID: "reset-check", QuoteID: rec.svr, Text: "check"}); got.Quote != "" {
								t.Fatalf("%s: cross-account rebind kept quote %q", label, got.Quote)
							}
							cov.crossAccountQuotesGone.Add(1)
						}
					}
					if rng.IntN(2) == 0 && installClient() {
						cov.clientsAttached.Add(1)
					}
				case 1: // logout
					_ = bot.Logout(ctx)
					quoteGen++
					cov.logouts.Add(1)
				case 2: // owner message updates context and quote cache
					bot.mu.Lock()
					c, cr := bot.client, bot.st.Creds
					bot.mu.Unlock()
					if c != nil && cr != nil {
						svrSeq++
						svr := fmt.Sprintf("svr-%d", svrSeq)
						text := fmt.Sprintf("owner-%d-%d", seed, step)
						recordOwnerMessage(*cr, c, text, svr, fmt.Sprintf("ctx-%d-%d", seed, step))
						rememberQuote(*cr, text, svr)
						cov.ownerHandles.Add(1)
					}
				case 3: // text send
					params := wire.ChannelSendParams{Contribution: ID, Ref: fmt.Sprintf("prop-%d-%d", seed, step), Text: fmt.Sprintf("reply-%d", step), Kind: wire.ChannelSendKindAnswer}
					_, err := bot.Send(ctx, params)
					var sf sendFailed
					switch {
					case err == nil:
						cov.textSends.Add(1)
					case errors.Is(err, errCannotSend):
						cov.sendsCannotSend.Add(1)
					case errors.As(err, &sf):
						cov.sendsWithoutClient.Add(1)
					default:
						t.Fatalf("%s: text send: %v", label, err)
					}
				case 4: // picture send
					params := wire.ChannelSendParams{Contribution: ID, Ref: fmt.Sprintf("prop-img-%d-%d", seed, step), Kind: wire.ChannelSendKindAnswer,
						Images: []wire.ChannelBlob{testPicture(byte(step%200 + 1))}}
					_, err := bot.Send(ctx, params)
					var sf sendFailed
					switch {
					case err == nil:
						cov.imageSends.Add(1)
					case errors.Is(err, errCannotSend):
						cov.sendsCannotSend.Add(1)
					case errors.As(err, &sf):
						cov.sendsWithoutClient.Add(1)
					default:
						t.Fatalf("%s: picture send: %v", label, err)
					}
				case 5: // context-rejected send stops, then resumes after a fresh owner context
					bot.mu.Lock()
					c, cr, ctxTok := bot.client, bot.st.Creds, bot.st.Context
					bot.mu.Unlock()
					if c != nil && cr != nil && ctxTok != "" {
						withImage := rng.IntN(2) == 0
						ref := fmt.Sprintf("prop-ctx-%d-%d", seed, step)
						params := wire.ChannelSendParams{Contribution: ID, Ref: ref, Kind: wire.ChannelSendKindAnswer}
						if withImage {
							params.Images = []wire.ChannelBlob{testPicture(byte(step%200 + 1))}
						} else {
							params.Text = fmt.Sprintf("ctx-reply-%d", step)
						}
						transport.setReject(ctxTok)
						_, err := bot.Send(ctx, params)
						transport.setReject("")
						var sf sendFailed
						if !errors.As(err, &sf) || err.Error() != tr(langEn, "chat.send_context") {
							t.Fatalf("%s: context-rejected send returned %v, want %q", label, err, tr(langEn, "chat.send_context"))
						}
						cov.contextRejections.Add(1)
						bot.mu.Lock()
						pr, kept := bot.progress[ref]
						bot.mu.Unlock()
						if !kept || len(pr.done) != 0 || len(pr.skipped) != 0 {
							t.Fatalf("%s: progress after context rejection = %+v (kept=%v)", label, pr, kept)
						}
						if withImage {
							if pr.upload.Query == "" {
								t.Fatalf("%s: picture upload was not kept after context rejection", label)
							}
							cov.imageContextKept.Add(1)
						}
						svrSeq++
						svr := fmt.Sprintf("svr-%d", svrSeq)
						text := fmt.Sprintf("fresh-%d-%d", seed, step)
						recordOwnerMessage(*cr, c, text, svr, fmt.Sprintf("fresh-ctx-%d-%d", seed, step))
						rememberQuote(*cr, text, svr)
						uploadsBefore := transport.uploadCount()
						beforeDeliveries := len(transport.deliverySnapshot())
						if _, err := bot.Send(ctx, params); err != nil {
							t.Fatalf("%s: resume after fresh context: %v", label, err)
						}
						cov.contextResumes.Add(1)
						if withImage {
							if transport.uploadCount() != uploadsBefore {
								t.Fatalf("%s: resumed picture uploaded again", label)
							}
							cov.imageContextUploads.Add(1)
						}
						deliveries := transport.deliverySnapshot()[beforeDeliveries:]
						if len(deliveries) != 1 {
							t.Fatalf("%s: resumed send delivered %d items, want 1", label, len(deliveries))
						}
						wantType := 1
						if withImage {
							wantType = 2
						}
						if deliveries[0].itemType != wantType || deliveries[0].context != fmt.Sprintf("fresh-ctx-%d-%d", seed, step) {
							t.Fatalf("%s: resumed delivery = %+v, want type %d in the fresh context", label, deliveries[0], wantType)
						}
						attempts := transport.attemptSnapshot()
						if len(attempts) < 2 || attempts[len(attempts)-1].clientID != attempts[len(attempts)-2].clientID {
							t.Fatalf("%s: resumed send did not reuse the client_id: %+v", label, attempts)
						}
					}
				case 6: // picture refused in a way that does not pass is skipped and reported
					bot.mu.Lock()
					c, cr, ctxTok := bot.client, bot.st.Creds, bot.st.Context
					bot.mu.Unlock()
					if c != nil && cr != nil && ctxTok != "" {
						ref := fmt.Sprintf("prop-refuse-%d-%d", seed, step)
						params := wire.ChannelSendParams{Contribution: ID, Ref: ref, Kind: wire.ChannelSendKindAnswer,
							Images: []wire.ChannelBlob{testPicture(byte(step%200 + 1))}}
						transport.setRefuse(true)
						before := len(transport.deliverySnapshot())
						_, err := bot.Send(ctx, params)
						transport.setRefuse(false)
						if err != nil {
							t.Fatalf("%s: refused picture send: %v", label, err)
						}
						deliveries := transport.deliverySnapshot()[before:]
						if len(deliveries) != 1 || deliveries[0].itemType != 1 || deliveries[0].text != tr(langEn, "chat.images_not_sent", "count", "1") {
							t.Fatalf("%s: refused picture deliveries = %+v, want one skipped note", label, deliveries)
						}
						bot.mu.Lock()
						_, kept := bot.progress[ref]
						bot.mu.Unlock()
						if kept {
							t.Fatalf("%s: progress kept after skipped picture send went through", label)
						}
						cov.pictureSkips.Add(1)
					}
				case 7: // typing on/off, with the resulting ticket state checked when bound
					bot.mu.Lock()
					c, cr, ctxTok := bot.client, bot.st.Creds, bot.st.Context
					bot.mu.Unlock()
					if c != nil && cr != nil && ctxTok != "" {
						_ = bot.Typing(ctx, true)
						bot.mu.Lock()
						on := bot.typing
						bot.mu.Unlock()
						if on == nil {
							t.Fatalf("%s: typing on did not record a ticket", label)
						}
						cov.typingOn.Add(1)
						if rng.IntN(2) == 0 {
							_ = bot.Typing(ctx, false)
							bot.mu.Lock()
							off := bot.typing
							bot.mu.Unlock()
							if off != nil {
								t.Fatalf("%s: typing off did not clear the ticket", label)
							}
							cov.typingOff.Add(1)
						}
					}
				case 8: // stale serve for superseded credentials must not poll, change state, or unbind
					cur := getCreds()
					if cur != nil {
						stale := propCredentials[0]
						found := false
						for _, cand := range propCredentials {
							if cand.Token == cur.Token && cand.BaseURL != cur.BaseURL {
								stale, found = cand, true
								break
							}
						}
						if !found {
							for _, cand := range propCredentials {
								if cand != *cur {
									stale = cand
									break
								}
							}
						}
						beforeReq := transport.requestCount()
						beforeStatus := bot.Status(ctx)
						bot.serve(ctx, stale)
						if transport.requestCount() != beforeReq {
							t.Fatalf("%s: stale serve made %d requests after credentials changed", label, transport.requestCount()-beforeReq)
						}
						after := getCreds()
						if after == nil || *after != *cur {
							t.Fatalf("%s: stale serve changed binding from %+v to %+v", label, cur, after)
						}
						afterStatus := bot.Status(ctx)
						if afterStatus.State != beforeStatus.State || afterStatus.Error != beforeStatus.Error {
							t.Fatalf("%s: stale serve changed status from %+v to %+v", label, beforeStatus, afterStatus)
						}
						cov.staleServeFenced.Add(1)
					}
				case 9: // quote restoration for the current account or fresh quote after reset
					bot.mu.Lock()
					c, cr := bot.client, bot.st.Creds
					bot.mu.Unlock()
					if c != nil && cr != nil {
						if rec, ok := lastQuote[cr.UserID]; ok && rec.gen == quoteGen {
							before := len(hub.got())
							msgSeq++
							bot.handle(ctx, c, *cr, ilink.Message{
								ID:           fmt.Sprintf("message:%d", msgSeq),
								From:         cr.UserID,
								ContextToken: fmt.Sprintf("ctx-quote-%d-%d", seed, step),
								Text:         "quote reply",
								QuoteID:      rec.svr,
							})
							got := hub.got()
							if len(got) != before+1 || got[len(got)-1].Quote != rec.text {
								t.Fatalf("%s: quote restore = %q, want %q", label, got[len(got)-1].Quote, rec.text)
							}
							cov.quoteRestores.Add(1)
						} else {
							svrSeq++
							svr := fmt.Sprintf("svr-%d", svrSeq)
							text := fmt.Sprintf("owner-q-%d-%d", seed, step)
							recordOwnerMessage(*cr, c, text, svr, fmt.Sprintf("ctx-q-%d-%d", seed, step))
							rememberQuote(*cr, text, svr)
						}
					}
				case 10: // stale unbind by wrong token is ignored while bound
					if cur := getCreds(); cur != nil {
						if bot.unbindWithStatus(ctx, "wrong-token", wire.ConnectorStatus{State: wire.ConnectorStateNotSignedIn, Error: "revoked"}) {
							t.Fatalf("%s: wrong-token unbind succeeded", label)
						}
						cov.staleUnbindRejected.Add(1)
					}
				case 11: // reconnect installs a client for the bound credentials
					if installClient() {
						cov.clientsAttached.Add(1)
					}
				}
				checkInvariants(label)
			}

			// Concurrent interleaving burst under -race; invariants are checked after all goroutines join.
			var wg sync.WaitGroup
			for worker := range 3 {
				worker := worker
				wg.Add(1)
				go func() {
					defer wg.Done()
					wrng := rand.New(rand.NewPCG(seed+uint64(worker+1)*97, uint64(worker+1)*7919))
					for i := range 6 {
						switch wrng.IntN(5) {
						case 0:
							bot.bound(ctx, propCredentials[wrng.IntN(len(propCredentials))])
							installClient()
						case 1:
							_ = bot.Logout(ctx)
						case 2:
							bot.mu.Lock()
							c, cr := bot.client, bot.st.Creds
							bot.mu.Unlock()
							if c != nil && cr != nil {
								bot.handle(ctx, c, *cr, ilink.Message{
									ID:           fmt.Sprintf("conc-%d-%d-%d", seed, worker, i),
									SvrID:        fmt.Sprintf("conc-svr-%d-%d-%d", seed, worker, i),
									From:         cr.UserID,
									ContextToken: fmt.Sprintf("conc-ctx-%d-%d-%d", seed, worker, i),
									Text:         "concurrent",
								})
							}
						case 3:
							_ = bot.Typing(ctx, wrng.IntN(2) == 0)
						case 4:
							_, _ = bot.Send(ctx, wire.ChannelSendParams{
								Contribution: ID,
								Ref:          fmt.Sprintf("conc-ref-%d-%d-%d", seed, worker, i),
								Text:         fmt.Sprintf("concurrent-%d", i),
								Kind:         wire.ChannelSendKindAnswer,
							})
						}
					}
				}()
			}
			wg.Wait()
			checkInvariants(fmt.Sprintf("seed=%d concurrent-burst", seed))
		})
	}

	checks := []struct {
		name string
		got  int64
	}{
		{"binds", cov.binds.Load()},
		{"baseRotations", cov.baseRotations.Load()},
		{"tokenRotations", cov.tokenRotations.Load()},
		{"crossAccountRebinds", cov.crossAccountRebinds.Load()},
		{"logouts", cov.logouts.Load()},
		{"ownerHandles", cov.ownerHandles.Load()},
		{"textSends", cov.textSends.Load()},
		{"imageSends", cov.imageSends.Load()},
		{"sendsCannotSend", cov.sendsCannotSend.Load()},
		{"sendsWithoutClient", cov.sendsWithoutClient.Load()},
		{"contextRejections", cov.contextRejections.Load()},
		{"contextResumes", cov.contextResumes.Load()},
		{"imageContextKept", cov.imageContextKept.Load()},
		{"imageContextUploads", cov.imageContextUploads.Load()},
		{"pictureSkips", cov.pictureSkips.Load()},
		{"typingOn", cov.typingOn.Load()},
		{"typingOff", cov.typingOff.Load()},
		{"staleServeFenced", cov.staleServeFenced.Load()},
		{"staleUnbindRejected", cov.staleUnbindRejected.Load()},
		{"quoteRestores", cov.quoteRestores.Load()},
		{"crossAccountQuotesGone", cov.crossAccountQuotesGone.Load()},
		{"clientsAttached", cov.clientsAttached.Load()},
	}
	for _, c := range checks {
		if c.got == 0 {
			t.Errorf("anti-vacuity gate failed: transition %q executed 0 times", c.name)
		}
	}
}
