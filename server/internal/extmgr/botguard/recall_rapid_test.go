package botguard

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"pgregory.net/rapid"
)

// TestVerifyInboundGateInterleavingsRapid checks all state-machine invariants of
// ShouldQueueOwnerMessage, VerifyInboundGate, and PostAwaitAllowed across generated interleavings
// of message age, message shapes (DM, topic thread, top-level @mention, unmentioned top-level
// /topics off text & post, and unmentioned ordinary group chatter), API outcomes (deleted,
// 230011/230110, fail-open errors, child-only delete, live), concurrent live recall arrival
// (before/during/after the API await), and client/owner identity transitions (same-app reconnect,
// cross-app switch, cross-domain switch, bot disable, owner unpair/change).
func TestVerifyInboundGateInterleavingsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

		ageKind := rapid.SampledFrom([]string{"fresh_1s", "boundary_60s", "late_61s", "late_5m", "zero_ts"}).Draw(rt, "age_kind")
		msgKind := rapid.SampledFrom([]string{
			"dm", "topic_thread", "group_mention",
			"top_level_topics_off_text", "top_level_topics_off_post", "top_level_topics_home",
			"top_level_ordinary",
		}).Draw(rt, "msg_kind")
		apiOutcome := rapid.SampledFrom([]string{
			"live", "deleted", "child_only_deleted", "gone_230011", "gone_230110",
			"timeout", "http_500", "http_403", "scope_99991672", "empty",
		}).Draw(rt, "api_outcome")
		recallTiming := rapid.SampledFrom([]string{"none", "before_gate", "during_await", "after_gate_before_handoff", "after_handoff"}).Draw(rt, "recall_timing")
		identityShift := rapid.SampledFrom([]string{
			"none", "same_app_reconnect", "cross_app_switch", "cross_domain_switch",
			"bot_disabled", "owner_unpaired", "owner_changed",
		}).Draw(rt, "identity_shift")

		var createTime string
		isLate := false
		switch ageKind {
		case "fresh_1s":
			createTime = strconv.FormatInt(now.Add(-1*time.Second).UnixMilli(), 10)
		case "boundary_60s":
			createTime = strconv.FormatInt(now.Add(-LateRecallThreshold).UnixMilli(), 10)
		case "late_61s":
			createTime = strconv.FormatInt(now.Add(-LateRecallThreshold-time.Second).UnixMilli(), 10)
			isLate = true
		case "late_5m":
			createTime = strconv.FormatInt(now.Add(-5*time.Minute).UnixMilli(), 10)
			isLate = true
		case "zero_ts":
			createTime = ""
		}

		ev := makeEvent("om_rapid_gate", createTime)
		ev.Sender.SenderType = "user"
		ev.Sender.SenderID.OpenID = "ou_owner"
		ev.Message.MessageType = "text"
		ev.Message.ChatType = "group"
		ev.Message.ChatID = "oc_topic"
		isSlashCmd := false
		switch msgKind {
		case "dm":
			ev.Message.ChatType = "p2p"
			ev.Message.ChatID = "oc_p2p"
			ev.Message.Content = botcard.TextContent("hello")
		case "topic_thread":
			ev.Message.ThreadID = "omt_1"
			ev.Message.Content = botcard.TextContent("topic message")
		case "group_mention":
			ev.Message.Mentions = []botcard.Mention{{Key: "@_user_1", Name: "Persona", ID: botcard.UserID{OpenID: "ou_bot"}}}
			ev.Message.Content = botcard.TextContent("@_user_1 hello")
		case "top_level_topics_off_text":
			ev.Message.Content = botcard.TextContent("/topics off")
			isSlashCmd = true
		case "top_level_topics_off_post":
			ev.Message.MessageType = "post"
			ev.Message.Content = `{"content":[[{"tag":"text","text":"/topics off"}]]}`
			isSlashCmd = true
		case "top_level_topics_home":
			ev.Message.Content = botcard.TextContent("/topics home")
			isSlashCmd = true
		case "top_level_ordinary":
			ev.Message.Content = botcard.TextContent("ordinary chatter")
		}

		shouldQueue := ShouldQueueOwnerMessage(ev, "ou_bot", true, false)
		wantQueue := msgKind != "top_level_ordinary"
		if shouldQueue != wantQueue {
			rt.Fatalf("ShouldQueueOwnerMessage(%s) = %t, want %t", msgKind, shouldQueue, wantQueue)
		}

		// Model the extmgr pending/recent recall state machine protected by mu.
		var mu sync.Mutex
		enteredAwait := make(chan struct{})
		releaseAwait := make(chan struct{})
		origClient := &fakeClient{
			appID:  "cli_primary",
			domain: "https://open.feishu.cn",
			messageFn: func(ctx context.Context, messageID string) ([]botcard.Item, error) {
				close(enteredAwait)
				<-releaseAwait
				switch apiOutcome {
				case "live":
					return []botcard.Item{{MessageID: messageID, Deleted: false}}, nil
				case "deleted":
					return []botcard.Item{{MessageID: messageID, Deleted: true}}, nil
				case "child_only_deleted":
					return []botcard.Item{
						{MessageID: messageID, Deleted: false},
						{MessageID: "om_child", UpperMessageID: messageID, Deleted: true},
					}, nil
				case "gone_230011":
					return nil, &botcard.APIError{Op: "read message", Code: 230011, Msg: "withdrawn"}
				case "gone_230110":
					return nil, &botcard.APIError{Op: "read message", Code: 230110, Msg: "deleted"}
				case "timeout":
					<-ctx.Done()
					return nil, ctx.Err()
				case "http_500":
					return nil, &botcard.APIError{Op: "read message", Code: 500, Msg: "server error"}
				case "http_403":
					return nil, errors.New("feishu read message: HTTP 403")
				case "scope_99991672":
					return nil, &botcard.APIError{Op: "read message", Code: 99991672, Msg: "access denied"}
				default:
					return nil, nil
				}
			},
		}
		reconnectedClient := &fakeClient{appID: "cli_primary", domain: "https://open.feishu.cn"}
		otherAppClient := &fakeClient{appID: "cli_replacement", domain: "https://open.feishu.cn"}
		otherDomainClient := &fakeClient{appID: "cli_primary", domain: "https://open.larksuite.com"}

		var currentClient ClientIdentity = origClient
		currentOwner := "ou_owner"
		var queuedRef MessageRef
		hasQueued := shouldQueue
		if hasQueued {
			queuedRef = NewMessageRef(origClient, currentOwner, ev.Message.ChatID, ev.Message.MessageID)
		}
		queuedRecalled := false
		queuedHanded := false
		recentState := "none" // "none" | "canceled" | "handed"
		assistantNotifiedRecall := false
		commandMutated := false
		handedToAssistant := false
		var deliveredClient ClientIdentity

		deliverLiveRecall := func() {
			mu.Lock()
			defer mu.Unlock()
			if currentClient == nil || currentOwner == "" {
				return
			}
			ref := NewMessageRef(currentClient, currentOwner, ev.Message.ChatID, ev.Message.MessageID)
			if hasQueued && ref == queuedRef {
				if !queuedHanded && recentState != "handed" {
					queuedRecalled = true
					return
				}
				queuedRecalled = true
				assistantNotifiedRecall = true
				return
			}
			if ev.Message.ChatType == "p2p" && recentState == "handed" && ref == queuedRef {
				assistantNotifiedRecall = true
			}
		}

		applyIdentityShift := func() {
			mu.Lock()
			defer mu.Unlock()
			switch identityShift {
			case "same_app_reconnect":
				currentClient = reconnectedClient
			case "cross_app_switch":
				currentClient = otherAppClient
			case "cross_domain_switch":
				currentClient = otherDomainClient
			case "bot_disabled":
				currentClient = nil
			case "owner_unpaired":
				currentOwner = ""
			case "owner_changed":
				currentOwner = "ou_other_owner"
			}
		}

		if recallTiming == "before_gate" {
			deliverLiveRecall()
		}

		var concurrentDone sync.WaitGroup
		if isLate {
			concurrentDone.Add(1)
			go func() {
				defer concurrentDone.Done()
				<-enteredAwait
				// Apply identity transition before recall so recalls during await also test arrival on the new client.
				applyIdentityShift()
				if recallTiming == "during_await" {
					deliverLiveRecall()
				}
				close(releaseAwait)
			}()
		} else {
			close(releaseAwait)
			applyIdentityShift()
			if recallTiming == "during_await" {
				deliverLiveRecall()
			}
		}

		var activeClient ClientIdentity = origClient
		proceed := VerifyInboundGate(context.Background(), origClient, ev, now, 15*time.Millisecond, nil, func(apiRecalled bool) bool {
			mu.Lock()
			defer mu.Unlock()
			if apiRecalled {
				if hasQueued {
					queuedRecalled = true
				}
				return false
			}
			if !PostAwaitAllowed(hasQueued, queuedRecalled, recentState == "canceled", queuedRef, currentClient, activeClient, currentOwner, ev.Message.ChatID, ev.Message.MessageID) {
				return false
			}
			activeClient = currentClient
			return true
		})
		concurrentDone.Wait()

		if proceed {
			if recallTiming == "after_gate_before_handoff" {
				deliverLiveRecall()
			}
			if isSlashCmd {
				commandMutated = true
				deliveredClient = activeClient
			} else if msgKind != "top_level_ordinary" {
				// Assistant handoff re-checks queuedRecalled and stable MessageRef under lock (beginBotHandoff).
				mu.Lock()
				ref := NewMessageRef(activeClient, ev.Sender.SenderID.OpenID, ev.Message.ChatID, ev.Message.MessageID)
				if currentClient != nil && currentOwner != "" &&
					ref == NewMessageRef(currentClient, currentOwner, ev.Message.ChatID, ev.Message.MessageID) &&
					recentState != "canceled" && !queuedRecalled {
					queuedHanded = true
					recentState = "handed"
					handedToAssistant = true
					deliveredClient = activeClient
				}
				mu.Unlock()
			}
			if recallTiming == "after_handoff" {
				deliverLiveRecall()
			}
		}

		// Defer cleanup mirrors botMessage's queued cleanup.
		mu.Lock()
		if hasQueued && queuedRecalled && !queuedHanded && recentState != "handed" {
			recentState = "canceled"
		}
		finalRecalled := queuedRecalled
		finalState := recentState
		finalNotified := assistantNotifiedRecall
		mu.Unlock()

		// Invariant 1: real-time / zero-timestamp messages cost zero API calls; late messages call once.
		wantCalls := 0
		if isLate {
			wantCalls = 1
		}
		if got := origClient.messageCount(); got != wantCalls {
			rt.Fatalf("api.Message calls = %d, want %d (age=%s)", got, wantCalls, ageKind)
		}

		// Invariant 2: expected gate decision.
		apiSaysGone := isLate && (apiOutcome == "deleted" || apiOutcome == "gone_230011" || apiOutcome == "gone_230110")
		recalledBeforeOrDuring := hasQueued && (recallTiming == "before_gate" || recallTiming == "during_await")
		clientIdentityValid := identityShift != "cross_app_switch" && identityShift != "cross_domain_switch" && identityShift != "bot_disabled"
		ownerIdentityValid := identityShift != "owner_unpaired" && identityShift != "owner_changed"
		identityValid := clientIdentityValid && (!hasQueued || ownerIdentityValid)
		// Recall during await only lands when identity is still valid (before_gate runs before shift).
		recallMatched := hasQueued && (recallTiming == "before_gate" || (recallTiming == "during_await" && identityValid))
		wantProceed := !apiSaysGone && !recallMatched && identityValid

		if proceed != wantProceed {
			rt.Fatalf("proceed=%t, want %t (msg=%s age=%s api=%s recall=%s id=%s)",
				proceed, wantProceed, msgKind, ageKind, apiOutcome, recallTiming, identityShift)
		}

		// Invariant 3: same-app reconnect MUST preserve live messages and refresh activeClient to the new client.
		if wantProceed && identityShift == "same_app_reconnect" && activeClient != reconnectedClient {
			rt.Fatalf("same-app reconnect did not refresh active client (msg=%s)", msgKind)
		}
		if wantProceed && (isSlashCmd || msgKind != "top_level_ordinary") && recallTiming != "after_gate_before_handoff" {
			wantClient := ClientIdentity(origClient)
			if identityShift == "same_app_reconnect" {
				wantClient = reconnectedClient
			}
			if deliveredClient != wantClient {
				rt.Fatalf("deliveredClient mismatch on live delivery (msg=%s id=%s)", msgKind, identityShift)
			}
		}

		// Invariant 4: a recalled or identity-invalidated message NEVER runs a slash command or handoff.
		if !wantProceed && (commandMutated || handedToAssistant) {
			rt.Fatalf("blocked message executed side effect: cmd=%t handed=%t (msg=%s)", commandMutated, handedToAssistant, msgKind)
		}
		if isSlashCmd && recalledBeforeOrDuring && commandMutated {
			rt.Fatalf("recalled top-level /topics command mutated opt-in (msg=%s recall=%s id=%s)", msgKind, recallTiming, identityShift)
		}

		// Invariant 5: API-confirmed gone or matched pre-gate/during-await recall transitions queued messages to canceled without notifying assistant.
		if hasQueued && (apiSaysGone || recallMatched) && (!finalRecalled || finalState != "canceled" || finalNotified) {
			rt.Fatalf("canceled invariant broken: recalled=%t state=%s notified=%t (msg=%s)", finalRecalled, finalState, finalNotified, msgKind)
		}

		// Invariant 6: post-handoff recall notifies assistant and never downgrades handed to canceled.
		if wantProceed && !isSlashCmd && msgKind != "top_level_ordinary" && recallTiming == "after_handoff" && (!finalNotified || finalState != "handed") {
			rt.Fatalf("post-handoff recall invariant broken: notified=%t state=%s (msg=%s)", finalNotified, finalState, msgKind)
		}
	})
}

// TestVerifyInboundGateRecallDuringFailOpenAwaitBlocksSlashCommand retains the concrete failing
// interleaving from review (late /topics off + live recall during blocked API await + fail-open 500).
func TestVerifyInboundGateRecallDuringFailOpenAwaitBlocksSlashCommand(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	queuedRecalled := false

	entered := make(chan struct{})
	release := make(chan struct{})
	client := &fakeClient{
		messageFn: func(_ context.Context, _ string) ([]botcard.Item, error) {
			close(entered)
			<-release
			return nil, &botcard.APIError{Op: "read message", Code: 500, Msg: "temporary outage"}
		},
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		<-entered
		mu.Lock()
		queuedRecalled = true
		mu.Unlock()
		close(release)
	}()

	ev := makeEvent("om_topics_off_recalled", strconv.FormatInt(now.Add(-2*time.Minute).UnixMilli(), 10))
	proceed := VerifyInboundGate(context.Background(), client, ev, now, time.Second, nil, func(apiRecalled bool) bool {
		mu.Lock()
		defer mu.Unlock()
		if apiRecalled {
			queuedRecalled = true
			return false
		}
		return !queuedRecalled
	})
	<-done
	if proceed {
		t.Fatal("recalled slash command proceeded after fail-open API await")
	}
}

// TestNameCacheInvariantsRapid verifies positive/negative cache bounds, transient non-poisoning,
// definitive negative-cache TTL suppression/expiry, and localized fallback across random operations.
func TestNameCacheInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var cache NameCache
		now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		clock := func() time.Time { return now }

		steps := rapid.IntRange(1, 80).Draw(rt, "steps")
		userPool := rapid.IntRange(2, 16).Draw(rt, "user_pool")
		langs := []i18n.Lang{i18n.En, i18n.Ja, i18n.ZhHans}

		for i := 0; i < steps; i++ {
			advanceSec := rapid.IntRange(0, 400).Draw(rt, fmt.Sprintf("adv_%d", i))
			now = now.Add(time.Duration(advanceSec) * time.Second)
			uid := fmt.Sprintf("ou_%d", rapid.IntRange(0, userPool-1).Draw(rt, fmt.Sprintf("uid_%d", i)))
			lang := langs[rapid.IntRange(0, len(langs)-1).Draw(rt, fmt.Sprintf("lang_%d", i))]
			outcome := rapid.SampledFrom([]string{
				"ok", "empty", "transient_429", "transient_500", "transient_timeout",
				"def_99992361", "def_41050", "def_41012", "def_40001",
			}).Draw(rt, fmt.Sprintf("outcome_%d", i))

			cache.mu.Lock()
			_, wasPos := cache.names[uid]
			prevExp, hadNeg := cache.misses[uid]
			negActive := hadNeg && now.Before(prevExp)
			cache.mu.Unlock()

			called := false
			client := &fakeClient{
				userNameFn: func(_ context.Context, openID string) (string, error) {
					called = true
					switch outcome {
					case "ok":
						return "Name-" + openID, nil
					case "empty":
						return "", nil
					case "transient_429":
						return "", &botcard.APIError{Op: "user", Code: 99991400, Msg: "rate limited"}
					case "transient_500":
						return "", &botcard.APIError{Op: "user", Code: 500, Msg: "server error"}
					case "transient_timeout":
						return "", context.DeadlineExceeded
					case "def_99992361":
						return "", &botcard.APIError{Op: "user", Code: 99992361, Msg: "cross app"}
					case "def_41050":
						return "", &botcard.APIError{Op: "user", Code: 41050, Msg: "not visible"}
					case "def_41012":
						return "", &botcard.APIError{Op: "user", Code: 41012, Msg: "no such user"}
					default:
						return "", &botcard.APIError{Op: "user", Code: 40001, Msg: "invalid param"}
					}
				},
			}

			wantFallback := i18n.T(lang, "hub-bots_chat.meeting_someone")
			got := cache.Resolve(context.Background(), client, uid, clock, func() string { return wantFallback })

			if strings.Contains(got, "\u67d0\u4eba") {
				rt.Fatalf("step %d returned legacy hardcoded fallback %q", i, got)
			}
			if wasPos && called {
				rt.Fatalf("step %d called API for positively cached user %s", i, uid)
			}
			if !wasPos && negActive && (called || got != wantFallback) {
				rt.Fatalf("step %d active negative cache violated: called=%t got=%q want=%q", i, called, got, wantFallback)
			}
			if !wasPos && !negActive {
				if !called {
					rt.Fatalf("step %d missed API probe for uncached/expired user %s", i, uid)
				}
				cache.mu.Lock()
				_, nowPos := cache.names[uid]
				_, nowNeg := cache.misses[uid]
				cache.mu.Unlock()
				switch outcome {
				case "ok":
					if got != "Name-"+uid || !nowPos || nowNeg {
						rt.Fatalf("step %d ok outcome broke cache: got=%q pos=%t neg=%t", i, got, nowPos, nowNeg)
					}
				case "empty", "transient_429", "transient_500", "transient_timeout":
					if got != wantFallback || nowPos || nowNeg {
						rt.Fatalf("step %d transient outcome poisoned cache: got=%q pos=%t neg=%t", i, got, nowPos, nowNeg)
					}
				default:
					if got != wantFallback || nowPos || !nowNeg {
						rt.Fatalf("step %d definitive outcome missed negative cache: got=%q pos=%t neg=%t", i, got, nowPos, nowNeg)
					}
				}
			}

			cache.mu.Lock()
			if len(cache.names) > NamesCap || len(cache.order) != len(cache.names) || len(cache.misses) > NameMissesCap {
				rt.Fatalf("step %d cache bounds violated: names=%d order=%d misses=%d", i, len(cache.names), len(cache.order), len(cache.misses))
			}
			cache.mu.Unlock()
		}
	})
}

// TestUnlistedTopicsRecallStateMachineRapid verifies queuing, local recall cancellation,
// assistant-notification isolation, and same-app reconnect invariants across randomized
// combinations of chatAllowed, chatBlocked, senderRole, /topics variants vs ordinary text,
// queue/recall timing, handoff state, and client/owner identity transitions.
func TestUnlistedTopicsRecallStateMachineRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

		chatAllowed := rapid.Bool().Draw(rt, "chat_allowed")
		chatBlocked := rapid.Bool().Draw(rt, "chat_blocked")
		senderRole := rapid.SampledFrom([]string{"owner", "guest", "app"}).Draw(rt, "sender_role")
		msgKind := rapid.SampledFrom([]string{
			"dm", "topic_thread", "group_mention",
			"topics_bare", "topics_on", "topics_home", "topics_space",
			"topics_space_clear", "topics_off", "topics_post_on", "topics_zh_home",
			"topics_invalid", "ordinary_text", "elsewhere_ai", "merge_forward",
		}).Draw(rt, "msg_kind")
		ageKind := rapid.SampledFrom([]string{"fresh_1s", "late_2m"}).Draw(rt, "age_kind")
		apiOutcome := rapid.SampledFrom([]string{"live", "deleted", "gone_230011", "http_500"}).Draw(rt, "api_outcome")
		recallTiming := rapid.SampledFrom([]string{
			"none", "before_gate", "during_await", "after_gate_before_handoff", "after_handoff", "unmatched_msg_id",
		}).Draw(rt, "recall_timing")
		identityShift := rapid.SampledFrom([]string{
			"none", "same_app_reconnect", "cross_app_switch", "cross_domain_switch",
			"bot_disabled", "owner_unpaired", "owner_changed",
		}).Draw(rt, "identity_shift")

		createTime := strconv.FormatInt(now.Add(-1*time.Second).UnixMilli(), 10)
		isLate := ageKind == "late_2m"
		if isLate {
			createTime = strconv.FormatInt(now.Add(-2*time.Minute).UnixMilli(), 10)
		}

		ev := makeEvent("om_rapid_unlisted", createTime)
		switch senderRole {
		case "owner":
			ev.Sender.SenderType = "user"
			ev.Sender.SenderID.OpenID = "ou_owner"
		case "guest":
			ev.Sender.SenderType = "user"
			ev.Sender.SenderID.OpenID = "ou_guest"
		case "app":
			ev.Sender.SenderType = "app"
			ev.Sender.SenderID.OpenID = "ou_owner"
		}

		ev.Message.MessageType = "text"
		ev.Message.ChatType = "group"
		ev.Message.ChatID = "oc_group"
		isTopicsCmd := false
		switch msgKind {
		case "dm":
			ev.Message.ChatType = "p2p"
			ev.Message.ChatID = "oc_p2p"
			ev.Message.Content = botcard.TextContent("hello dm")
		case "topic_thread":
			ev.Message.ThreadID = "omt_1"
			ev.Message.Content = botcard.TextContent("topic reply")
		case "group_mention":
			ev.Message.Mentions = []botcard.Mention{{Key: "@_user_1", Name: "Persona", ID: botcard.UserID{OpenID: "ou_bot"}}}
			ev.Message.Content = botcard.TextContent("@_user_1 hello")
		case "topics_bare":
			ev.Message.Content = botcard.TextContent("/topics")
			isTopicsCmd = true
		case "topics_on":
			ev.Message.Content = botcard.TextContent("/topics on")
			isTopicsCmd = true
		case "topics_home":
			ev.Message.Content = botcard.TextContent("/topics home")
			isTopicsCmd = true
		case "topics_space":
			ev.Message.Content = botcard.TextContent("/topics space health")
			isTopicsCmd = true
		case "topics_space_clear":
			ev.Message.Content = botcard.TextContent("/topics space off")
			isTopicsCmd = true
		case "topics_off":
			ev.Message.Content = botcard.TextContent("/topics off")
			isTopicsCmd = true
		case "topics_post_on":
			ev.Message.MessageType = "post"
			ev.Message.Content = `{"content":[[{"tag":"text","text":"/topics on"}]]}`
			isTopicsCmd = true
		case "topics_zh_home":
			ev.Message.Content = botcard.TextContent("/话题群 主群") // i18n-ignore: command fixture
			isTopicsCmd = true
		case "topics_invalid":
			ev.Message.Content = botcard.TextContent("/topics status")
		case "ordinary_text":
			ev.Message.Content = botcard.TextContent("ordinary chatter")
		case "elsewhere_ai":
			ev.Message.Mentions = []botcard.Mention{{Key: "@_user_1", Name: "Persona", ID: botcard.UserID{OpenID: "ou_bot"}}}
			ev.Message.Content = botcard.TextContent("@_user_1 /ai summarize")
		case "merge_forward":
			ev.Message.MessageType = "merge_forward"
			ev.Message.Content = botcard.TextContent("/topics on")
		}

		// Mirror queueMessageLocked: owner open_id check precedes ShouldQueueOwnerMessage;
		// groupChatBlocked applies only to non-p2p chats.
		effectiveBlocked := ev.Message.ChatType != "p2p" && chatBlocked
		shouldQueue := ev.Sender.SenderID.OpenID == "ou_owner" &&
			ShouldQueueOwnerMessage(ev, "ou_bot", chatAllowed, effectiveBlocked)

		wantQueue := false
		if senderRole == "owner" && !effectiveBlocked {
			if chatAllowed {
				wantQueue = msgKind == "dm" || msgKind == "topic_thread" || msgKind == "group_mention" || msgKind == "elsewhere_ai" || isTopicsCmd
			} else {
				wantQueue = ev.Message.ChatType != "p2p" && isTopicsCmd
			}
		}
		if shouldQueue != wantQueue {
			rt.Fatalf("shouldQueue=%t, want %t (allowed=%t blocked=%t role=%s kind=%s)",
				shouldQueue, wantQueue, chatAllowed, chatBlocked, senderRole, msgKind)
		}

		// Model the extmgr pending/recent/recall state machine.
		var mu sync.Mutex
		enteredAwait := make(chan struct{})
		releaseAwait := make(chan struct{})
		origClient := &fakeClient{
			appID:  "cli_primary",
			domain: "https://open.feishu.cn",
			messageFn: func(_ context.Context, messageID string) ([]botcard.Item, error) {
				close(enteredAwait)
				<-releaseAwait
				switch apiOutcome {
				case "live":
					return []botcard.Item{{MessageID: messageID, Deleted: false}}, nil
				case "deleted":
					return []botcard.Item{{MessageID: messageID, Deleted: true}}, nil
				case "gone_230011":
					return nil, &botcard.APIError{Op: "read message", Code: 230011, Msg: "withdrawn"}
				default:
					return nil, &botcard.APIError{Op: "read message", Code: 500, Msg: "server error"}
				}
			},
		}
		reconnectedClient := &fakeClient{appID: "cli_primary", domain: "https://open.feishu.cn"}
		otherAppClient := &fakeClient{appID: "cli_other", domain: "https://open.feishu.cn"}
		otherDomainClient := &fakeClient{appID: "cli_primary", domain: "https://open.larksuite.com"}

		var currentClient ClientIdentity = origClient
		currentOwner := "ou_owner"
		hasQueued := shouldQueue
		var queuedRef MessageRef
		if hasQueued {
			queuedRef = NewMessageRef(origClient, currentOwner, ev.Message.ChatID, ev.Message.MessageID)
		}
		queuedRecalled := false
		queuedHanded := false
		recentState := "none" // "none" | "canceled" | "handed_dm" | "handed_group"
		recallAccepted := false
		assistantNotifiedRecall := false
		commandMutated := false

		deliverRecall := func(recalledMsgID string) {
			mu.Lock()
			defer mu.Unlock()
			if currentClient == nil || currentOwner == "" {
				return
			}
			ref := NewMessageRef(currentClient, currentOwner, ev.Message.ChatID, recalledMsgID)
			matchedQueued := hasQueued && ref == queuedRef
			unhanded := matchedQueued && !queuedHanded && recentState != "handed_dm" && recentState != "handed_group"
			if !ShouldAcceptRecall(chatAllowed, unhanded) {
				return
			}
			recallAccepted = true
			if unhanded || recentState == "canceled" {
				if unhanded {
					queuedRecalled = true
				}
				return
			}
			isOwnerDM := ev.Message.ChatType == "p2p" && chatAllowed
			if isOwnerDM || (matchedQueued && recentState == "handed_group") || (!matchedQueued && recentState == "handed_group" && ref == queuedRef) {
				if matchedQueued {
					queuedRecalled = true
				}
				assistantNotifiedRecall = true
			}
		}

		applyIdentityShift := func() {
			mu.Lock()
			defer mu.Unlock()
			switch identityShift {
			case "same_app_reconnect":
				currentClient = reconnectedClient
			case "cross_app_switch":
				currentClient = otherAppClient
			case "cross_domain_switch":
				currentClient = otherDomainClient
			case "bot_disabled":
				currentClient = nil
			case "owner_unpaired":
				currentOwner = ""
			case "owner_changed":
				currentOwner = "ou_other_owner"
			}
		}

		if recallTiming == "before_gate" {
			deliverRecall(ev.Message.MessageID)
		} else if recallTiming == "unmatched_msg_id" {
			deliverRecall("om_unmatched_other")
		}

		// Mirror botMessage: gate runs only for p2p or non-blocked owner/allowed-guest group messages.
		runsGate := ev.Sender.SenderType == "user" && (ev.Message.ChatType == "p2p" || !effectiveBlocked && senderRole == "owner")
		var concurrentDone sync.WaitGroup
		if runsGate && isLate {
			concurrentDone.Add(1)
			go func() {
				defer concurrentDone.Done()
				<-enteredAwait
				applyIdentityShift()
				if recallTiming == "during_await" {
					deliverRecall(ev.Message.MessageID)
				}
				close(releaseAwait)
			}()
		} else {
			close(releaseAwait)
			applyIdentityShift()
			if recallTiming == "during_await" {
				deliverRecall(ev.Message.MessageID)
			}
		}

		proceed := false
		var activeClient ClientIdentity = origClient
		if runsGate {
			proceed = VerifyInboundGate(context.Background(), origClient, ev, now, 15*time.Millisecond, nil, func(apiRecalled bool) bool {
				mu.Lock()
				defer mu.Unlock()
				if apiRecalled {
					if hasQueued {
						queuedRecalled = true
					}
					return false
				}
				if !PostAwaitAllowed(hasQueued, queuedRecalled, recentState == "canceled", queuedRef, currentClient, activeClient, currentOwner, ev.Message.ChatID, ev.Message.MessageID) {
					return false
				}
				activeClient = currentClient
				return true
			})
		}
		concurrentDone.Wait()

		if proceed && senderRole == "owner" && !effectiveBlocked {
			if recallTiming == "after_gate_before_handoff" {
				deliverRecall(ev.Message.MessageID)
			}
			if isTopicsCmd && ev.Message.ChatType != "p2p" {
				commandMutated = true
			} else if chatAllowed && (msgKind == "dm" || msgKind == "topic_thread" || msgKind == "group_mention" || msgKind == "elsewhere_ai") {
				mu.Lock()
				ref := NewMessageRef(activeClient, ev.Sender.SenderID.OpenID, ev.Message.ChatID, ev.Message.MessageID)
				if currentClient != nil && currentOwner != "" &&
					ref == NewMessageRef(currentClient, currentOwner, ev.Message.ChatID, ev.Message.MessageID) &&
					recentState != "canceled" && !queuedRecalled {
					queuedHanded = true
					if ev.Message.ChatType == "p2p" {
						recentState = "handed_dm"
					} else {
						recentState = "handed_group"
					}
				}
				mu.Unlock()
			}
			if recallTiming == "after_handoff" {
				deliverRecall(ev.Message.MessageID)
			}
		}

		mu.Lock()
		if hasQueued && queuedRecalled && !queuedHanded && recentState != "handed_dm" && recentState != "handed_group" {
			recentState = "canceled"
		}
		finalRecalled := queuedRecalled
		finalState := recentState
		finalAccepted := recallAccepted
		finalNotified := assistantNotifiedRecall
		mu.Unlock()

		// Invariant A: unlisted chat recalls NEVER forward to the assistant.
		if !chatAllowed && finalNotified {
			rt.Fatalf("unlisted chat recall forwarded to assistant (kind=%s recall=%s id=%s)", msgKind, recallTiming, identityShift)
		}

		// Invariant B: unlisted chat recall without a matching queued ref is NEVER accepted.
		if !chatAllowed && (!hasQueued || recallTiming == "unmatched_msg_id") && finalAccepted {
			rt.Fatalf("unlisted chat recall accepted without matching queued ref (hasQueued=%t recall=%s)", hasQueued, recallTiming)
		}

		// Invariant C: owner unlisted non-blocked /topics command recalled before/during await (with valid identity)
		// or confirmed gone by API NEVER executes and settles as canceled locally.
		if !chatAllowed && !effectiveBlocked && senderRole == "owner" && isTopicsCmd && ev.Message.ChatType != "p2p" {
			apiSaysGone := isLate && (apiOutcome == "deleted" || apiOutcome == "gone_230011")
			idValid := identityShift == "none" || identityShift == "same_app_reconnect"
			recalledBeforeOrDuring := recallTiming == "before_gate" || (recallTiming == "during_await" && idValid)
			if (apiSaysGone || recalledBeforeOrDuring) && (commandMutated || !finalRecalled || finalState != "canceled" || finalNotified) {
				rt.Fatalf("unlisted /topics recall invariant violated: mutated=%t recalled=%t state=%s notified=%t (kind=%s api=%s recall=%s id=%s)",
					commandMutated, finalRecalled, finalState, finalNotified, msgKind, apiOutcome, recallTiming, identityShift)
			}
			if !apiSaysGone && !recalledBeforeOrDuring && idValid && !commandMutated {
				rt.Fatalf("live unlisted /topics command blocked unexpectedly (kind=%s api=%s recall=%s id=%s)",
					msgKind, apiOutcome, recallTiming, identityShift)
			}
			if !idValid && commandMutated {
				rt.Fatalf("identity-invalidated unlisted /topics command executed (kind=%s id=%s)", msgKind, identityShift)
			}
		}
	})
}
