package meeting

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

type joinGate struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func TestMeetingJoinStopGenerationFenceProperty(t *testing.T) {
	const (
		seedCount    = 16
		joinsPerSeed = 8
	)
	for seed := int64(0); seed < seedCount; seed++ {
		seed := seed
		t.Run(fmt.Sprintf("seed_%02d", seed), func(t *testing.T) {
			var (
				gatesMu     sync.Mutex
				gates       = map[string]*joinGate{}
				greetings   = map[string]int{}
				cancelled   int
				greetingsMu sync.Mutex
			)
			fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/open-apis/auth/v3/tenant_access_token/internal":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_prop", "expire": 7200})
				case "/open-apis/vc/v1/bots/join":
					var body struct {
						JoinIdentify struct {
							MeetingNo string `json:"meeting_no"`
						} `json:"join_identify"`
					}
					_ = json.NewDecoder(r.Body).Decode(&body)
					no := body.JoinIdentify.MeetingNo
					gatesMu.Lock()
					gate := gates[no]
					gatesMu.Unlock()
					if gate == nil {
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_mt_" + no}})
						return
					}
					gate.once.Do(func() { close(gate.entered) })
					select {
					case <-gate.release:
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_mt_" + no}})
					case <-r.Context().Done():
						gatesMu.Lock()
						cancelled++
						gatesMu.Unlock()
						return
					}
				case "/open-apis/vc/v1/bots/message":
					var body struct {
						MeetingID string `json:"meeting_id"`
					}
					_ = json.NewDecoder(r.Body).Decode(&body)
					greetingsMu.Lock()
					greetings[body.MeetingID]++
					greetingsMu.Unlock()
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
				case "/open-apis/vc/v1/bots/events":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"events": []any{}}})
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
				}
			}))
			defer fakeFeishu.Close()

			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			mgr := NewManager(st, nil, nil)
			mgr.pollInterval = time.Hour
			bot := store.BotConfig{
				ID:        "prop-bot",
				Name:      "Property Bot",
				Enabled:   true,
				AppID:     "cli_prop",
				AppSecret: "sec_prop",
				Meeting:   store.MeetingConfig{Greeting: "property greeting"},
			}
			client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
			rng := rand.New(rand.NewSource(seed*7919 + 17))

			var (
				fencedJoins      int
				publishedJoins   int
				stoppedPublished int
				greetingsSkipped int
			)
			for i := 0; i < joinsPerSeed; i++ {
				no := fmt.Sprintf("%09d", 700000000+i)
				meetingID := "vc_mt_" + no
				gate := &joinGate{entered: make(chan struct{}), release: make(chan struct{})}
				gatesMu.Lock()
				gates[no] = gate
				gatesMu.Unlock()

				type joinResult struct {
					rec store.MeetingRecord
					err error
				}
				done := make(chan joinResult, 1)
				go func() {
					rec, joinErr := mgr.JoinByNumber(context.Background(), bot, client, no, "", "Property Topic "+no)
					done <- joinResult{rec, joinErr}
				}()
				<-gate.entered

				stopWhileJoining := i == 0 || (i >= 2 && rng.Intn(2) == 0)
				if stopWhileJoining {
					mgr.StopBot(bot.ID)
					res := <-done
					close(gate.release)
					if res.err == nil {
						t.Fatalf("seed %d join %d: stopped in-flight join published %+v", seed, i, res.rec)
					}
					if hasActiveMeetingNo(mgr, bot.ID, no) {
						t.Fatalf("seed %d join %d: stopped in-flight join left an active session", seed, i)
					}
					for _, rec := range st.ListMeetings(bot.ID) {
						if rec.MeetingNo == no {
							t.Fatalf("seed %d join %d: stopped in-flight join persisted record %+v", seed, i, rec)
						}
					}
					greetingsMu.Lock()
					gotGreeting := greetings[meetingID]
					greetingsMu.Unlock()
					if gotGreeting != 0 {
						t.Fatalf("seed %d join %d: stopped in-flight join sent %d greetings", seed, i, gotGreeting)
					}
					fencedJoins++
					greetingsSkipped++
				} else {
					close(gate.release)
					res := <-done
					if res.err != nil {
						t.Fatalf("seed %d join %d: unstopped join failed: %v", seed, i, res.err)
					}
					if !hasActiveMeetingNo(mgr, bot.ID, no) {
						t.Fatalf("seed %d join %d: unstopped join did not publish active session", seed, i)
					}
					greetingsMu.Lock()
					gotGreeting := greetings[meetingID]
					greetingsMu.Unlock()
					if gotGreeting != 1 {
						t.Fatalf("seed %d join %d: unstopped join sent %d greetings", seed, i, gotGreeting)
					}
					publishedJoins++
					mgr.StopBot(bot.ID)
					waitMeetingSessionGone(t, mgr, meetingID)
					stoppedPublished++
				}

				mgr.mu.Lock()
				joining := len(mgr.joiningByBot[bot.ID])
				joiningMeeting := mgr.joiningByMeeting[no]
				joiningCancels := len(mgr.joiningCancels[bot.ID])
				mgr.mu.Unlock()
				if joining != 0 || joiningMeeting != "" || joiningCancels != 0 {
					t.Fatalf("seed %d join %d: leaked reservation joiningByBot=%d joiningByMeeting=%q cancels=%d",
						seed, i, joining, joiningMeeting, joiningCancels)
				}
			}
			if fencedJoins == 0 || publishedJoins == 0 || stoppedPublished == 0 || greetingsSkipped == 0 {
				t.Fatalf("seed %d: vacuous coverage fenced=%d published=%d stoppedPublished=%d greetingsSkipped=%d",
					seed, fencedJoins, publishedJoins, stoppedPublished, greetingsSkipped)
			}
			gatesMu.Lock()
			cancelledCount := cancelled
			gatesMu.Unlock()
			if cancelledCount == 0 {
				t.Fatalf("seed %d: StopBot never cancelled an in-flight join RPC", seed)
			}
			if active := mgr.ActiveMeetings(bot.ID); len(active) != 0 {
				t.Fatalf("seed %d: active sessions remained after StopBot: %+v", seed, active)
			}
		})
	}
}

func hasActiveMeetingNo(mgr *Manager, botID, meetingNo string) bool {
	for _, rec := range mgr.ActiveMeetings(botID) {
		if rec.MeetingNo == meetingNo {
			return true
		}
	}
	return false
}
