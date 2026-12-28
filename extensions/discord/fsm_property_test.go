package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestPropertyConnAuthLifecycleFSM exercises the connector's init / startup / loginStep / logout /
// 401-revocation / proxy-error concurrent state machine under bounded deterministic seeds and
// verifies state invariants plus anti-vacuity coverage gates.
func TestPropertyConnAuthLifecycleFSM(t *testing.T) {
	seeds := []uint64{101, 202, 303, 404}

	var (
		totalInvariants         int
		loginOKCount            int
		logoutCount             int
		canceledLogoutPreserved int
		nilHubLogoutNoOp        int
		concurrentBurstCount    int
		revoke401Count          int
		staleClearBlocked       int
		badProxyCount           int
		clearProxyCount         int
		staleStartDropped       int
	)

	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))

		const tokA = "token-alpha-1111"
		const tokB = "token-beta-2222"

		var srvMu sync.Mutex
		validTokens := map[string]string{
			tokA: "Alpha Bot",
			tokB: "Beta Bot",
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isNodePortProbe(r) {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bot ")
			srvMu.Lock()
			botName, ok := validTokens[auth]
			srvMu.Unlock()
			if !ok {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"message": "401: Unauthorized", "code": 0})
				return
			}
			switch strings.TrimPrefix(r.URL.Path, "/api/v10") {
			case "/applications/@me":
				id := "1000001"
				if auth == tokB {
					id = "2000002"
				}
				writeJSON(w, http.StatusOK, map[string]any{
					"id":    id,
					"name":  botName,
					"flags": flagMessageContentLimited,
					"bot":   map[string]any{"id": id, "username": botName, "bot": true},
				})
			case "/users/@me/guilds":
				writeJSON(w, http.StatusOK, []map[string]any{{"id": "9001", "name": "Guild"}})
			default:
				writeJSON(w, http.StatusNotFound, map[string]any{"message": "not found"})
			}
		}))
		t.Cleanup(srv.Close)

		c := newConn(endpoints{API: srv.URL + "/api/v10", Web: "https://discord.example"}, func(string, ...any) {})
		c.healthEvery = time.Hour
		c.healthRetry = time.Hour
		c.loadRetry = time.Hour

		var secretMu sync.Mutex
		var storedSecret []byte

		h := exttest.Start(t, manifest, exttest.Serve(t, c.program(version)))
		<-c.ready
		c.mu.Lock()
		hub := c.hub
		c.mu.Unlock()
		h.Answer(ext.ConnectorNamespace+".secrets.save", func(raw json.RawMessage) (any, error) {
			var p wire.ConnectorSecretSaveParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			data, err := base64.StdEncoding.DecodeString(p.Data)
			if err != nil {
				return nil, err
			}
			secretMu.Lock()
			storedSecret = data
			secretMu.Unlock()
			return wire.Empty{}, nil
		})
		h.Answer(ext.ConnectorNamespace+".secrets.delete", func(json.RawMessage) (any, error) {
			secretMu.Lock()
			storedSecret = nil
			secretMu.Unlock()
			return wire.Empty{}, nil
		})
		h.Answer(ext.ConnectorNamespace+".secrets.load", func(json.RawMessage) (any, error) {
			secretMu.Lock()
			cp := append([]byte(nil), storedSecret...)
			secretMu.Unlock()
			if len(cp) == 0 {
				return wire.ConnectorSecret{}, nil
			}
			return wire.ConnectorSecret{Data: base64.StdEncoding.EncodeToString(cp)}, nil
		})

		lastGen := 0
		checkInvariants := func(step int, quiescent bool) {
			totalInvariants++
			c.mu.Lock()
			gen := c.gen
			proxyErr := c.proxyErr
			sess := c.sess
			tr := c.trouble
			c.mu.Unlock()

			if gen < lastGen {
				t.Fatalf("seed=%d step=%d gen regressed %d -> %d", seed, step, lastGen, gen)
			}
			lastGen = gen

			st, err := c.status(context.Background(), wire.ConnectorParams{})
			if err != nil {
				t.Fatalf("seed=%d step=%d status err: %v", seed, step, err)
			}
			activeSess := c.session()
			if proxyErr != "" {
				if activeSess != nil {
					t.Fatalf("seed=%d step=%d proxyErr set but session() != nil", seed, step)
				}
				if st.State != wire.ConnectorStateError {
					t.Fatalf("seed=%d step=%d proxyErr set but status=%+v", seed, step, st)
				}
			}
			if tr != nil && tr.state == wire.ConnectorStateNotSignedIn {
				if activeSess != nil {
					t.Fatalf("seed=%d step=%d revoked session still returned by session()", seed, step)
				}
				if proxyErr == "" && st.State != wire.ConnectorStateNotSignedIn {
					t.Fatalf("seed=%d step=%d revoked session status=%+v, want not_signed_in", seed, step, st)
				}
			}
			if quiescent && proxyErr == "" {
				secretMu.Lock()
				raw := append([]byte(nil), storedSecret...)
				secretMu.Unlock()
				var kept signIn
				hasSecret := len(raw) > 0 && json.Unmarshal(raw, &kept) == nil && kept.Token != ""
				if hasSecret && sess != nil && kept.Token != sess.in.Token {
					t.Fatalf("seed=%d step=%d split-brain token: hub=%q mem=%q", seed, step, kept.Token, sess.in.Token)
				}
				if !hasSecret && sess != nil {
					t.Fatalf("seed=%d step=%d split-brain: hub secret empty but mem session %q active", seed, step, sess.in.BotName)
				}
				if hasSecret && sess == nil {
					t.Fatalf("seed=%d step=%d split-brain: hub secret %q present but mem session nil", seed, step, kept.BotName)
				}
			}
		}

		// Ensure initial startup has settled before driving transitions.
		if _, err := c.logout(context.Background(), wire.ConnectorParams{}); err != nil {
			t.Fatalf("seed=%d initial logout: %v", seed, err)
		}
		checkInvariants(0, true)

		initCtx, initCancel := context.WithCancel(context.Background())
		t.Cleanup(initCancel)

		for step := 1; step <= 32; step++ {
			switch rng.IntN(9) {
			case 0: // login with tokA or tokB
				tok := tokA
				if rng.IntN(2) == 1 {
					tok = tokB
				}
				pr, err := c.loginStep(context.Background(), wire.ConnectorLoginParams{
					Step:   "token",
					Values: map[string]string{"token": tok},
				})
				if err != nil {
					t.Fatalf("seed=%d step=%d loginStep: %v", seed, step, err)
				}
				c.mu.Lock()
				hasBadProxy := c.proxyErr != ""
				c.mu.Unlock()
				if hasBadProxy {
					if pr.Done {
						t.Fatalf("seed=%d step=%d login succeeded under bad proxy", seed, step)
					}
				} else {
					if !pr.Done {
						t.Fatalf("seed=%d step=%d login not done: %+v", seed, step, pr)
					}
					loginOKCount++
				}
				checkInvariants(step, true)

			case 1: // logout
				if _, err := c.logout(context.Background(), wire.ConnectorParams{}); err != nil {
					t.Fatalf("seed=%d step=%d logout: %v", seed, step, err)
				}
				logoutCount++
				checkInvariants(step, true)

			case 2: // concurrent burst of loginA, loginB, logout
				c.mu.Lock()
				hasBadProxy := c.proxyErr != ""
				c.mu.Unlock()
				if hasBadProxy {
					// Clear proxy first so concurrent auth mutations actually execute.
					if _, err := c.init(initCtx, &ext.Init{
						InitializeParams: wire.InitializeParams{Secrets: map[string]string{"proxy": ""}},
					}, hub); err != nil {
						t.Fatalf("seed=%d step=%d clear proxy: %v", seed, step, err)
					}
					clearProxyCount++
				}
				var wg sync.WaitGroup
				wg.Add(3)
				go func() {
					defer wg.Done()
					_, _ = c.loginStep(context.Background(), wire.ConnectorLoginParams{
						Step:   "token",
						Values: map[string]string{"token": tokA},
					})
				}()
				go func() {
					defer wg.Done()
					_, _ = c.loginStep(context.Background(), wire.ConnectorLoginParams{
						Step:   "token",
						Values: map[string]string{"token": tokB},
					})
				}()
				go func() {
					defer wg.Done()
					_, _ = c.logout(context.Background(), wire.ConnectorParams{})
				}()
				wg.Wait()
				concurrentBurstCount++
				checkInvariants(step, true)

			case 3: // 401 revocation sticky invariant
				s := c.session()
				if s != nil {
					c.refused(s, &apiError{Status: http.StatusUnauthorized, Message: "revoked"})
					revoke401Count++
					// A racing health check clearing trouble must NOT clear 401 revocation.
					c.setTrouble(s, nil)
					if c.session() != nil {
						t.Fatalf("seed=%d step=%d setTrouble(s, nil) cleared 401 revocation", seed, step)
					}
					staleClearBlocked++
				}
				checkInvariants(step, true)

			case 4: // bad proxy re-init blocks session and stops old session
				if _, err := c.init(initCtx, &ext.Init{
					InitializeParams: wire.InitializeParams{Secrets: map[string]string{"proxy": "ftp://bad:21"}},
				}, hub); err != nil {
					t.Fatalf("seed=%d step=%d bad proxy init: %v", seed, step, err)
				}
				badProxyCount++
				checkInvariants(step, false)

			case 5: // clear proxy re-init and ensure stale startup loader drops cleanly
				// Set a gate so the newly spawned start goroutine pauses, then supersede it with logout
				// before opening the gate; the superseded start must never resurrect any stored secret.
				gate := make(chan struct{})
				c.mu.Lock()
				c.startGate = gate
				c.mu.Unlock()
				if _, err := c.init(initCtx, &ext.Init{
					InitializeParams: wire.InitializeParams{Secrets: map[string]string{"proxy": ""}},
				}, hub); err != nil {
					t.Fatalf("seed=%d step=%d clear proxy init: %v", seed, step, err)
				}
				c.mu.Lock()
				c.startGate = nil
				c.mu.Unlock()
				clearProxyCount++
				if _, err := c.logout(context.Background(), wire.ConnectorParams{}); err != nil {
					t.Fatalf("seed=%d step=%d supersede logout: %v", seed, step, err)
				}
				close(gate)
				staleStartDropped++
				checkInvariants(step, true)

			case 6: // read-only status/session probe
				checkInvariants(step, false)

			case 7: // pre-canceled logout preserves existing session, gen, and stored secret
				c.mu.Lock()
				beforeGen := c.gen
				beforeSess := c.sess
				c.mu.Unlock()
				cctx, cancel := context.WithCancel(context.Background())
				cancel()
				if _, err := c.logout(cctx, wire.ConnectorParams{}); !errors.Is(err, context.Canceled) {
					t.Fatalf("seed=%d step=%d canceled logout err = %v, want context.Canceled", seed, step, err)
				}
				c.mu.Lock()
				afterGen := c.gen
				afterSess := c.sess
				c.mu.Unlock()
				if afterGen != beforeGen || afterSess != beforeSess {
					t.Fatalf("seed=%d step=%d canceled logout mutated state: gen %d->%d sess %p->%p", seed, step, beforeGen, afterGen, beforeSess, afterSess)
				}
				canceledLogoutPreserved++
				checkInvariants(step, true)

			case 8: // uninitialized (nil hub) logout fails closed without mutating loaded/gen
				uninit := newConn(endpoints{API: srv.URL + "/api/v10", Web: "https://discord.example"}, func(string, ...any) {})
				if _, err := uninit.logout(context.Background(), wire.ConnectorParams{}); err == nil {
					t.Fatalf("seed=%d step=%d uninitialized logout succeeded", seed, step)
				}
				uninit.mu.Lock()
				uLoaded, uGen := uninit.loaded, uninit.gen
				uninit.mu.Unlock()
				if uLoaded || uGen != 0 {
					t.Fatalf("seed=%d step=%d uninitialized logout mutated state: loaded=%v gen=%d", seed, step, uLoaded, uGen)
				}
				nilHubLogoutNoOp++
				checkInvariants(step, false)
			}
		}
	}

	// Anti-vacuity assertions: every state-machine branch must have been genuinely exercised.
	if totalInvariants < 80 {
		t.Fatalf("anti-vacuity: only %d invariant checks ran, want >= 80", totalInvariants)
	}
	if loginOKCount == 0 || logoutCount == 0 || concurrentBurstCount == 0 {
		t.Fatalf("anti-vacuity: logins=%d logouts=%d bursts=%d (all must be > 0)", loginOKCount, logoutCount, concurrentBurstCount)
	}
	if canceledLogoutPreserved == 0 || nilHubLogoutNoOp == 0 {
		t.Fatalf("anti-vacuity: canceledLogoutPreserved=%d nilHubLogoutNoOp=%d (all must be > 0)", canceledLogoutPreserved, nilHubLogoutNoOp)
	}
	if revoke401Count == 0 || staleClearBlocked == 0 {
		t.Fatalf("anti-vacuity: revoke401=%d staleClearBlocked=%d (all must be > 0)", revoke401Count, staleClearBlocked)
	}
	if badProxyCount == 0 || clearProxyCount == 0 || staleStartDropped == 0 {
		t.Fatalf("anti-vacuity: badProxy=%d clearProxy=%d staleStartDropped=%d (all must be > 0)", badProxyCount, clearProxyCount, staleStartDropped)
	}
}

// TestPropertyRateLimitHoldAndRoleBoundsFSM verifies monotonic deadline preservation, strict
// memory caps, and refusal-eviction priority across api.until, session.held, and roleCache.
func TestPropertyRateLimitHoldAndRoleBoundsFSM(t *testing.T) {
	seeds := []uint64{17, 42, 99}
	var (
		untilEvictions    int
		monotonicClamps   int
		globalPrecedences int
		holdEvictions     int
		roleEvictions     int
		roleCancelSkips   int
	)

	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0x517cc1b727220a95))
		a := newAPI("https://discord.example", "tok", version, &http.Client{})
		now := time.Now()

		// Drive route rate-limit state transitions past maxUntilEntries with both fresh routes
		// (triggering bounded eviction) and repeated routes (triggering monotonic clamping).
		for step := range maxUntilEntries + 500 {
			var route string
			if step < maxUntilEntries+200 {
				route = fmt.Sprintf("/channels/%d/messages", step)
			} else {
				route = fmt.Sprintf("/channels/%d/messages", rng.IntN(maxUntilEntries+200))
			}
			secs := float64(10 + rng.IntN(300))
			if rng.IntN(10) == 0 {
				secs = 1e9 // extreme value must clamp to rateLimitMost
			}
			wait, ok := boundDelay(secs)
			if !ok || wait > rateLimitMost {
				t.Fatalf("seed=%d step=%d invalid boundDelay(%v) = %v, %v", seed, step, secs, wait, ok)
			}
			target := now.Add(wait)
			a.mu.Lock()
			prev, existed := a.until[route]
			preLen := len(a.until)
			a.setRouteUntilLocked(route, target, now)
			after := a.until[route]
			postLen := len(a.until)
			a.mu.Unlock()

			if postLen > maxUntilEntries {
				t.Fatalf("seed=%d step=%d a.until exceeded bound: %d > %d", seed, step, postLen, maxUntilEntries)
			}
			if existed && after.Before(prev) {
				t.Fatalf("seed=%d step=%d non-monotonic route deadline: %v -> %v", seed, step, prev, after)
			}
			if existed && target.Before(prev) && after.Equal(prev) {
				monotonicClamps++
			}
			if !existed && preLen >= maxUntilEntries {
				untilEvictions++
			}
		}

		// Global limit strictly dominates shorter per-route limits in a.wait.
		a.mu.Lock()
		a.global = time.Now().Add(5 * time.Minute)
		a.until["/short"] = time.Now().Add(10 * time.Second)
		a.mu.Unlock()
		if w, isGlobal := a.wait("/short"); !isGlobal || w < 4*time.Minute {
			t.Fatalf("seed=%d global limit did not dominate route wait: w=%v global=%v", seed, w, isGlobal)
		}
		globalPrecedences++

		// Drive session.hold past maxHeldEntries and check refused priority + bound.
		s := &session{held: map[snowflake]hold{}}
		for i := range maxHeldEntries + 150 {
			id := snowflake(i + 1)
			refused := i < 20
			s.hmu.Lock()
			preLen := len(s.held)
			s.hmu.Unlock()
			s.hold(view{channel: channel{ID: id, LastMessageID: 1}}, time.Duration(60+rng.IntN(600))*time.Second, refused)
			s.hmu.Lock()
			postLen := len(s.held)
			s.hmu.Unlock()
			if postLen > maxHeldEntries {
				t.Fatalf("seed=%d s.held exceeded bound: %d > %d", seed, postLen, maxHeldEntries)
			}
			if preLen >= maxHeldEntries {
				holdEvictions++
			}
		}
		s.hmu.Lock()
		for id := snowflake(1); id <= 20; id++ {
			if h, ok := s.held[id]; !ok || !h.refused {
				t.Fatalf("seed=%d refused hold %d evicted while non-refused entries existed", seed, id)
			}
		}
		s.hmu.Unlock()

		// Drive roleName past maxRoleCacheEntries with mixed successes and canceled requests.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, []map[string]any{{"id": "1", "name": "Role"}})
		}))
		t.Cleanup(srv.Close)
		rs := &session{api: newAPI(srv.URL, "tok", version, srv.Client()), roleCache: map[snowflake]roleNames{}}
		for i := range maxRoleCacheEntries + 40 {
			gid := snowflake(i + 1)
			if i%25 == 0 {
				cctx, cancel := context.WithCancel(context.Background())
				cancel()
				if name, err := rs.roleName(cctx, gid, 1); err == nil || name != "" {
					t.Fatalf("seed=%d canceled roleName returned (%q, %v)", seed, name, err)
				}
				rs.rmu.Lock()
				_, poisoned := rs.roleCache[gid]
				rs.rmu.Unlock()
				if poisoned {
					t.Fatalf("seed=%d canceled roleName poisoned cache for guild %d", seed, gid)
				}
				roleCancelSkips++
				continue
			}
			rs.rmu.Lock()
			preLen := len(rs.roleCache)
			rs.rmu.Unlock()
			name, err := rs.roleName(context.Background(), gid, 1)
			if err != nil || name != "Role" {
				t.Fatalf("seed=%d roleName(%d) = (%q, %v), want Role", seed, gid, name, err)
			}
			rs.rmu.Lock()
			postLen := len(rs.roleCache)
			rs.rmu.Unlock()
			if postLen > maxRoleCacheEntries {
				t.Fatalf("seed=%d roleCache exceeded bound: %d > %d", seed, postLen, maxRoleCacheEntries)
			}
			if preLen >= maxRoleCacheEntries {
				roleEvictions++
			}
		}
	}

	// Anti-vacuity assertions.
	if untilEvictions == 0 || monotonicClamps == 0 || globalPrecedences == 0 {
		t.Fatalf("anti-vacuity: untilEvictions=%d monotonicClamps=%d globalPrecedences=%d", untilEvictions, monotonicClamps, globalPrecedences)
	}
	if holdEvictions == 0 || roleEvictions == 0 || roleCancelSkips == 0 {
		t.Fatalf("anti-vacuity: holdEvictions=%d roleEvictions=%d roleCancelSkips=%d", holdEvictions, roleEvictions, roleCancelSkips)
	}
}

// TestPropertyArchivedListingPaginationFSM exercises the archived-thread pagination cursor state
// machine under seeded adversarial and normal page schedules, asserting termination, non-negative
// Upto, strict backward progress, and anti-vacuity coverage across all transition kinds.
func TestPropertyArchivedListingPaginationFSM(t *testing.T) {
	seeds := []uint64{7, 13, 29, 53}
	var (
		decreasingSteps  int
		sameMSTieSteps   int
		nilMetaStops     int
		regressingStops  int
		sinceCutoffStops int
		cleanEndStops    int
	)

	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0xa5a5a5a5a5a5a5a5))
		for trial := range 24 {
			mode := trial % 6
			baseNow := time.Now().UTC().Truncate(time.Millisecond)
			since := baseNow.Add(-24 * time.Hour)

			var (
				pageIdx atomic.Int32
				thSeq   atomic.Int64
			)
			forumID := snowflake(1000)
			guildID := snowflake(2000)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := strings.TrimPrefix(r.URL.Path, "/api/v10")
				switch {
				case path == "/applications/@me":
					writeJSON(w, 200, map[string]any{
						"id": "1", "name": "Bot", "flags": flagMessageContentLimited,
						"bot": map[string]any{"id": "1", "username": "Bot", "bot": true},
					})
				case path == "/users/@me/guilds":
					writeJSON(w, 200, []map[string]any{{"id": guildID.String(), "name": "G"}})
				case path == "/guilds/"+guildID.String()+"/channels":
					writeJSON(w, 200, []map[string]any{
						{"id": forumID.String(), "type": chForum, "guild_id": guildID.String(), "name": "forum"},
					})
				case path == "/guilds/"+guildID.String()+"/threads/active":
					writeJSON(w, 200, map[string]any{"threads": []any{}})
				case path == "/channels/"+forumID.String()+"/threads/archived/public":
					step := int(pageIdx.Add(1))
					tid := snowflake(3000 + thSeq.Add(1))
					beforeRaw := r.URL.Query().Get("before")
					var before time.Time
					if beforeRaw != "" {
						before, _ = time.Parse(time.RFC3339Nano, beforeRaw)
					}
					mkThread := func(ts *time.Time) map[string]any {
						m := map[string]any{
							"id":              tid.String(),
							"type":            chPublicThread,
							"guild_id":        guildID.String(),
							"parent_id":       forumID.String(),
							"name":            fmt.Sprintf("t-%d", tid),
							"last_message_id": nil,
						}
						if ts != nil {
							m["thread_metadata"] = map[string]any{
								"archived":          true,
								"archive_timestamp": ts.UTC().Format(time.RFC3339Nano),
							}
						}
						return m
					}
					switch mode {
					case 0: // decreasing timestamps ending cleanly
						ts := baseNow.Add(-time.Duration(step*(10+rng.IntN(30))) * time.Minute)
						writeJSON(w, 200, map[string]any{"threads": []any{mkThread(&ts)}, "has_more": step < 3})
					case 1: // same-ms tie on page 2, then strictly older on page 3
						if step <= 2 {
							ts := baseNow.Add(-time.Hour)
							writeJSON(w, 200, map[string]any{"threads": []any{mkThread(&ts)}, "has_more": true})
						} else {
							ts := baseNow.Add(-2 * time.Hour)
							writeJSON(w, 200, map[string]any{"threads": []any{mkThread(&ts)}, "has_more": false})
						}
					case 2: // all-nil metadata with has_more=true
						writeJSON(w, 200, map[string]any{"threads": []any{mkThread(nil)}, "has_more": true})
					case 3: // server ignores before and returns newer timestamp
						ts := baseNow.Add(-30 * time.Minute)
						if !before.IsZero() {
							ts = before.Add(5 * time.Minute)
						}
						writeJSON(w, 200, map[string]any{"threads": []any{mkThread(&ts)}, "has_more": true})
					case 4: // reaches before cutoff (since)
						ts := since.Add(-time.Hour)
						if step == 1 {
							ts = baseNow.Add(-time.Hour)
						}
						writeJSON(w, 200, map[string]any{"threads": []any{mkThread(&ts)}, "has_more": true})
					case 5: // empty page with has_more=false
						writeJSON(w, 200, map[string]any{"threads": []any{}, "has_more": false})
					}
				default:
					writeJSON(w, 200, []any{})
				}
			}))
			t.Cleanup(srv.Close)

			c := newConn(endpoints{API: srv.URL + "/api/v10", Web: "https://discord.example"}, func(string, ...any) {})
			c.healthEvery = time.Hour
			c.cfg = config{HistoryDays: 1}
			c.mu.Lock()
			c.ctx = context.Background()
			c.startLocked(signIn{V: 1, Token: fakeToken, AppID: "1", BotID: "1", BotName: "Bot"})
			c.mu.Unlock()
			t.Cleanup(func() {
				c.mu.Lock()
				c.stopLocked()
				c.mu.Unlock()
			})

			curStr := ""
			prevUpto := int64(0)
			terminated := false
			for step := range 8 {
				res, err := c.changes(context.Background(), wire.ConnectorChangesParams{Cursor: curStr, Limit: 20})
				if err != nil {
					t.Fatalf("seed=%d trial=%d mode=%d step=%d changes: %v", seed, trial, mode, step, err)
				}
				cur, ok := readCursor(res.Next)
				if !ok {
					t.Fatalf("seed=%d trial=%d bad cursor %q", seed, trial, res.Next)
				}
				if lp, active := cur.List[forumID.String()]; active {
					if lp.Upto < 0 {
						t.Fatalf("seed=%d trial=%d mode=%d negative Upto %d", seed, trial, mode, lp.Upto)
					}
					if prevUpto > 0 && lp.Upto >= prevUpto {
						t.Fatalf("seed=%d trial=%d mode=%d Upto failed to decrease: %d -> %d", seed, trial, mode, prevUpto, lp.Upto)
					}
					if prevUpto > 0 && lp.Upto == prevUpto-1 {
						sameMSTieSteps++
					} else if prevUpto > 0 && lp.Upto < prevUpto {
						decreasingSteps++
					}
					prevUpto = lp.Upto
				} else {
					if cur.Seen[forumID.String()] == 0 {
						t.Fatalf("seed=%d trial=%d mode=%d listing cleared without setting Seen", seed, trial, mode)
					}
					switch mode {
					case 0, 5:
						cleanEndStops++
					case 1:
						cleanEndStops++
					case 2:
						nilMetaStops++
					case 3:
						regressingStops++
					case 4:
						sinceCutoffStops++
					}
					terminated = true
					break
				}
				curStr = res.Next
				if !res.More {
					t.Fatalf("seed=%d trial=%d mode=%d active List without More=true", seed, trial, mode)
				}
			}
			if !terminated {
				t.Fatalf("seed=%d trial=%d mode=%d did not terminate within 8 steps", seed, trial, mode)
			}
		}
	}

	// Anti-vacuity assertions.
	if decreasingSteps == 0 || sameMSTieSteps == 0 || nilMetaStops == 0 || regressingStops == 0 || sinceCutoffStops == 0 || cleanEndStops == 0 {
		t.Fatalf("anti-vacuity: decreasing=%d sameMS=%d nilMeta=%d regressing=%d since=%d clean=%d (all must be > 0)",
			decreasingSteps, sameMSTieSteps, nilMetaStops, regressingStops, sinceCutoffStops, cleanEndStops)
	}
}
