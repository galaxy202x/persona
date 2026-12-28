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
)

type fakeClient struct {
	appID         string
	domain        string
	mu            sync.Mutex
	messageCalls  []string
	messageBudget []time.Duration
	messageFn     func(ctx context.Context, messageID string) ([]botcard.Item, error)
	userNameCalls []string
	userNameFn    func(ctx context.Context, openID string) (string, error)
}

func (f *fakeClient) AppID() string {
	if f.appID != "" {
		return f.appID
	}
	return "cli_test"
}

func (f *fakeClient) Domain() string {
	if f.domain != "" {
		return f.domain
	}
	return "https://open.feishu.cn"
}

func (f *fakeClient) Message(ctx context.Context, messageID string) ([]botcard.Item, error) {
	f.mu.Lock()
	f.messageCalls = append(f.messageCalls, messageID)
	if deadline, ok := ctx.Deadline(); ok {
		f.messageBudget = append(f.messageBudget, time.Until(deadline))
	}
	fn := f.messageFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, messageID)
	}
	return nil, nil
}

func (f *fakeClient) UserName(ctx context.Context, openID string) (string, error) {
	f.mu.Lock()
	f.userNameCalls = append(f.userNameCalls, openID)
	fn := f.userNameFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, openID)
	}
	return "", nil
}

func (f *fakeClient) messageCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.messageCalls)
}

func (f *fakeClient) userNameCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.userNameCalls)
}

func makeEvent(msgID, createTime string) botcard.MessageEvent {
	var ev botcard.MessageEvent
	ev.Message.MessageID = msgID
	ev.Message.CreateTime = createTime
	return ev
}

func TestLateMessageRecalledDroppedWhenDeleted(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	t.Run("late deleted item returns true with bounded timeout", func(t *testing.T) {
		client := &fakeClient{
			messageFn: func(ctx context.Context, messageID string) ([]botcard.Item, error) {
				if _, ok := ctx.Deadline(); !ok {
					t.Error("expected deadline on late recall check context")
				}
				return []botcard.Item{{MessageID: messageID, Deleted: true}}, nil
			},
		}
		ev := makeEvent("om_late_deleted", strconv.FormatInt(now.Add(-61*time.Second).UnixMilli(), 10))
		if !LateMessageRecalled(context.Background(), client, ev, now, 0, nil) {
			t.Fatal("LateMessageRecalled = false, want true")
		}
		if got := client.messageCount(); got != 1 {
			t.Fatalf("api.Message calls = %d, want 1", got)
		}
		client.mu.Lock()
		budget := client.messageBudget[0]
		client.mu.Unlock()
		if budget <= 0 || budget > DefaultLateRecallTimeout {
			t.Fatalf("check budget = %v, want in (0, %v]", budget, DefaultLateRecallTimeout)
		}
	})

	t.Run("merge_forward parent is not dropped when only a child item is deleted", func(t *testing.T) {
		client := &fakeClient{
			messageFn: func(_ context.Context, messageID string) ([]botcard.Item, error) {
				return []botcard.Item{
					{MessageID: messageID, Deleted: false},
					{MessageID: "om_child_deleted", UpperMessageID: messageID, Deleted: true},
				}, nil
			},
		}
		ev := makeEvent("om_mf_parent", strconv.FormatInt(now.Add(-90*time.Second).UnixMilli(), 10))
		if LateMessageRecalled(context.Background(), client, ev, now, 0, nil) {
			t.Fatal("LateMessageRecalled = true for live merge_forward parent with deleted child")
		}
	})
}

func TestLateMessageRecalledDroppedWhenMessageGone(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	for _, code := range []int{230011, 230110} {
		t.Run(fmt.Sprintf("code_%d", code), func(t *testing.T) {
			client := &fakeClient{
				messageFn: func(_ context.Context, _ string) ([]botcard.Item, error) {
					return nil, &botcard.APIError{Op: "read message", Code: code, Msg: "gone"}
				},
			}
			ev := makeEvent(fmt.Sprintf("om_gone_%d", code), strconv.FormatInt(now.Add(-90*time.Second).UnixMilli(), 10))
			if !LateMessageRecalled(context.Background(), client, ev, now, 0, nil) {
				t.Fatalf("LateMessageRecalled(code=%d) = false, want true", code)
			}
			if got := client.messageCount(); got != 1 {
				t.Fatalf("api.Message calls = %d, want 1", got)
			}
		})
	}
}

func TestLateMessageRecalledFailsOpenOnErrors(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name string
		fn   func(ctx context.Context, messageID string) ([]botcard.Item, error)
	}{
		{
			name: "timeout",
			fn: func(ctx context.Context, _ string) ([]botcard.Item, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
		},
		{
			name: "http_500",
			fn: func(_ context.Context, _ string) ([]botcard.Item, error) {
				return nil, &botcard.APIError{Op: "read message", Code: 500, Msg: "internal server error"}
			},
		},
		{
			name: "http_403_no_permission",
			fn: func(_ context.Context, _ string) ([]botcard.Item, error) {
				return nil, errors.New("feishu read message: HTTP 403")
			},
		},
		{
			name: "scope_denied_99991672",
			fn: func(_ context.Context, _ string) ([]botcard.Item, error) {
				return nil, &botcard.APIError{Op: "read message", Code: 99991672, Msg: "Access denied"}
			},
		},
		{
			name: "empty_items",
			fn: func(_ context.Context, _ string) ([]botcard.Item, error) {
				return nil, nil
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := &fakeClient{messageFn: tc.fn}
			ev := makeEvent("om_failopen_"+tc.name, strconv.FormatInt(now.Add(-2*time.Minute).UnixMilli(), 10))
			if LateMessageRecalled(context.Background(), client, ev, now, 30*time.Millisecond, nil) {
				t.Fatalf("LateMessageRecalled(%s) = true, want false (fail-open)", tc.name)
			}
			if got := client.messageCount(); got != 1 {
				t.Fatalf("api.Message calls = %d, want 1", got)
			}
		})
	}
}

func TestLateMessageRecalledSkippedForRealtimeMessages(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name       string
		msgID      string
		createTime string
	}{
		{name: "fresh_1s", msgID: "om_fresh", createTime: strconv.FormatInt(now.Add(-1*time.Second).UnixMilli(), 10)},
		{name: "exact_60s_boundary", msgID: "om_60s", createTime: strconv.FormatInt(now.Add(-60*time.Second).UnixMilli(), 10)},
		{name: "missing_create_time", msgID: "om_zero_ts", createTime: ""},
		{name: "empty_message_id", msgID: "", createTime: strconv.FormatInt(now.Add(-5*time.Minute).UnixMilli(), 10)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := &fakeClient{
				messageFn: func(_ context.Context, messageID string) ([]botcard.Item, error) {
					t.Fatalf("unexpected api.Message(%s) call", messageID)
					return nil, nil
				},
			}
			ev := makeEvent(tc.msgID, tc.createTime)
			if LateMessageRecalled(context.Background(), client, ev, now, 0, nil) {
				t.Fatalf("LateMessageRecalled(%s) = true, want false", tc.name)
			}
			if got := client.messageCount(); got != 0 {
				t.Fatalf("api.Message calls = %d, want 0", got)
			}
		})
	}
}

func TestNameCacheTransientErrorsNotCachedAndRecover(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{name: "rate_limit_99991400", err: &botcard.APIError{Op: "user", Code: 99991400, Msg: "frequency limited"}},
		{name: "http_429", err: errors.New("feishu user: HTTP 429")},
		{name: "timeout", err: context.DeadlineExceeded},
		{name: "server_500", err: &botcard.APIError{Op: "user", Code: 500, Msg: "internal error"}},
		{name: "empty_name_without_error", err: nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
			failFirst := true
			client := &fakeClient{
				userNameFn: func(_ context.Context, _ string) (string, error) {
					if failFirst {
						failFirst = false
						return "", tc.err
					}
					return "Alice", nil
				},
			}
			var cache NameCache
			fallback := func() string { return i18n.T(i18n.En, "hub-bots_chat.meeting_someone") }

			if got := cache.Resolve(context.Background(), client, "ou_colleague", func() time.Time { return now }, fallback); got != "Someone" {
				t.Fatalf("first Resolve = %q, want %q", got, "Someone")
			}
			cache.mu.Lock()
			_, inPos := cache.names["ou_colleague"]
			_, inNeg := cache.misses["ou_colleague"]
			cache.mu.Unlock()
			if inPos || inNeg {
				t.Fatalf("transient failure poisoned cache: pos=%t neg=%t", inPos, inNeg)
			}

			if got := cache.Resolve(context.Background(), client, "ou_colleague", func() time.Time { return now }, fallback); got != "Alice" {
				t.Fatalf("second Resolve = %q, want %q", got, "Alice")
			}
			if got := cache.Resolve(context.Background(), client, "ou_colleague", func() time.Time { return now }, fallback); got != "Alice" {
				t.Fatalf("third Resolve = %q, want %q", got, "Alice")
			}
			if calls := client.userNameCount(); calls != 2 {
				t.Fatalf("api.UserName calls = %d, want 2", calls)
			}
		})
	}
}

func TestNameCacheDefinitiveErrorsShortTTLAndReprobe(t *testing.T) {
	for _, code := range []int{99992361, 41050, 41012, 40001} {
		t.Run(fmt.Sprintf("code_%d", code), func(t *testing.T) {
			now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
			allowSuccess := false
			client := &fakeClient{
				userNameFn: func(_ context.Context, _ string) (string, error) {
					if !allowSuccess {
						return "", &botcard.APIError{Op: "user", Code: code, Msg: "definitive contact error"}
					}
					return "Bob", nil
				},
			}
			var cache NameCache
			clock := func() time.Time { return now }
			fallback := func() string { return i18n.T(i18n.En, "hub-bots_chat.meeting_someone") }

			if got := cache.Resolve(context.Background(), client, "ou_restricted", clock, fallback); got != "Someone" {
				t.Fatalf("first Resolve = %q, want %q", got, "Someone")
			}
			if calls := client.userNameCount(); calls != 1 {
				t.Fatalf("api.UserName calls = %d, want 1", calls)
			}

			// Inside TTL: hits negative cache with zero extra API calls.
			now = now.Add(NameMissTTL - time.Second)
			if got := cache.Resolve(context.Background(), client, "ou_restricted", clock, fallback); got != "Someone" {
				t.Fatalf("negative-cached Resolve = %q, want %q", got, "Someone")
			}
			if calls := client.userNameCount(); calls != 1 {
				t.Fatalf("api.UserName calls inside TTL = %d, want 1", calls)
			}

			// Past TTL: re-probes and promotes recovered name into positive cache.
			allowSuccess = true
			now = now.Add(2 * time.Second)
			if got := cache.Resolve(context.Background(), client, "ou_restricted", clock, fallback); got != "Bob" {
				t.Fatalf("post-TTL Resolve = %q, want %q", got, "Bob")
			}
			if calls := client.userNameCount(); calls != 2 {
				t.Fatalf("api.UserName calls after TTL = %d, want 2", calls)
			}
			cache.mu.Lock()
			_, inNeg := cache.misses["ou_restricted"]
			cachedName := cache.names["ou_restricted"]
			cache.mu.Unlock()
			if inNeg || cachedName != "Bob" {
				t.Fatalf("post-recovery cache state: inNeg=%t cachedName=%q", inNeg, cachedName)
			}
		})
	}
}

func TestNameCacheBoundsAndLocalizedFallback(t *testing.T) {
	t.Run("positive cache evicts oldest past cap", func(t *testing.T) {
		now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		client := &fakeClient{
			userNameFn: func(_ context.Context, openID string) (string, error) {
				return "User " + openID, nil
			},
		}
		var cache NameCache
		clock := func() time.Time { return now }
		fallback := func() string { return "Someone" }

		total := NamesCap + 25
		for i := 0; i < total; i++ {
			id := fmt.Sprintf("ou_pos_%d", i)
			if got := cache.Resolve(context.Background(), client, id, clock, fallback); got != "User "+id {
				t.Fatalf("Resolve(%s) = %q", id, got)
			}
		}
		cache.mu.Lock()
		nMap, nOrder := len(cache.names), len(cache.order)
		_, hasOldest := cache.names["ou_pos_0"]
		_, hasNewest := cache.names[fmt.Sprintf("ou_pos_%d", total-1)]
		cache.mu.Unlock()
		if nMap != NamesCap || nOrder != NamesCap {
			t.Fatalf("positive cache size = (%d, %d), want (%d, %d)", nMap, nOrder, NamesCap, NamesCap)
		}
		if hasOldest {
			t.Fatal("oldest entry ou_pos_0 was not evicted past cap")
		}
		if !hasNewest {
			t.Fatal("newest entry was evicted unexpectedly")
		}

		beforeCalls := client.userNameCount()
		_ = cache.Resolve(context.Background(), client, fmt.Sprintf("ou_pos_%d", total-1), clock, fallback)
		if client.userNameCount() != beforeCalls {
			t.Fatal("newest cached entry triggered unexpected API call")
		}
		_ = cache.Resolve(context.Background(), client, "ou_pos_0", clock, fallback)
		if client.userNameCount() != beforeCalls+1 {
			t.Fatal("evicted entry did not re-query API")
		}
	})

	t.Run("negative cache stays bounded at cap", func(t *testing.T) {
		now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		client := &fakeClient{
			userNameFn: func(_ context.Context, _ string) (string, error) {
				return "", &botcard.APIError{Op: "user", Code: 41050, Msg: "not visible"}
			},
		}
		var cache NameCache
		clock := func() time.Time { return now }
		fallback := func() string { return "Someone" }

		total := NameMissesCap + 25
		for i := 0; i < total; i++ {
			now = now.Add(time.Millisecond)
			_ = cache.Resolve(context.Background(), client, fmt.Sprintf("ou_neg_%d", i), clock, fallback)
		}
		cache.mu.Lock()
		nNeg := len(cache.misses)
		_, hasOldest := cache.misses["ou_neg_0"]
		_, hasNewest := cache.misses[fmt.Sprintf("ou_neg_%d", total-1)]
		cache.mu.Unlock()
		if nNeg != NameMissesCap {
			t.Fatalf("negative cache size = %d, want %d", nNeg, NameMissesCap)
		}
		if hasOldest {
			t.Fatal("oldest negative entry ou_neg_0 was not evicted past cap")
		}
		if !hasNewest {
			t.Fatal("newest negative entry was evicted unexpectedly")
		}
	})

	t.Run("dynamic trilingual fallback never returns hardcoded Chinese", func(t *testing.T) {
		now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		client := &fakeClient{
			userNameFn: func(_ context.Context, _ string) (string, error) {
				return "", &botcard.APIError{Op: "user", Code: 99992361, Msg: "cross app"}
			},
		}
		var cache NameCache
		clock := func() time.Time { return now }

		for _, tc := range []struct {
			lang i18n.Lang
			want string
		}{
			{lang: i18n.En, want: i18n.T(i18n.En, "hub-bots_chat.meeting_someone")},
			{lang: i18n.Ja, want: i18n.T(i18n.Ja, "hub-bots_chat.meeting_someone")},
			{lang: i18n.ZhHans, want: i18n.T(i18n.ZhHans, "hub-bots_chat.meeting_someone")},
		} {
			got := cache.Resolve(context.Background(), client, "ou_stranger", clock, func() string {
				return i18n.T(tc.lang, "hub-bots_chat.meeting_someone")
			})
			if got != tc.want {
				t.Fatalf("lang=%s Resolve = %q, want %q", tc.lang, got, tc.want)
			}
			if strings.Contains(got, "\u67d0\u4eba") {
				t.Fatalf("lang=%s returned legacy hardcoded fallback %q", tc.lang, got)
			}
		}
		if calls := client.userNameCount(); calls != 1 {
			t.Fatalf("expected negative cache hit across language switches, got %d calls", calls)
		}
	})
}

func TestPostAwaitAllowedReconnectAndFailClosed(t *testing.T) {
	orig := &fakeClient{appID: "cli_app_a", domain: "https://open.feishu.cn"}
	sameAppReconnected := &fakeClient{appID: "cli_app_a", domain: "https://open.feishu.cn"}
	otherApp := &fakeClient{appID: "cli_app_b", domain: "https://open.feishu.cn"}
	otherDomain := &fakeClient{appID: "cli_app_a", domain: "https://open.larksuite.com"}
	queuedRef := NewMessageRef(orig, "ou_owner", "oc_topic", "om_1")

	cases := []struct {
		name           string
		hasQueued      bool
		queuedRecalled bool
		canceled       bool
		current        ClientIdentity
		owner          string
		chatID         string
		msgID          string
		want           bool
	}{
		{
			name:      "same_pointer_live",
			hasQueued: true, current: orig, owner: "ou_owner", chatID: "oc_topic", msgID: "om_1", want: true,
		},
		{
			name:      "same_app_reconnect_new_client_instance_live",
			hasQueued: true, current: sameAppReconnected, owner: "ou_owner", chatID: "oc_topic", msgID: "om_1", want: true,
		},
		{
			name:      "same_app_reconnect_untracked_pairing_or_guest",
			hasQueued: false, current: sameAppReconnected, owner: "", chatID: "oc_p2p", msgID: "om_pair", want: true,
		},
		{
			name:      "cross_app_switch_tracked_fail_closed",
			hasQueued: true, current: otherApp, owner: "ou_owner", chatID: "oc_topic", msgID: "om_1", want: false,
		},
		{
			name:      "cross_domain_switch_tracked_fail_closed",
			hasQueued: true, current: otherDomain, owner: "ou_owner", chatID: "oc_topic", msgID: "om_1", want: false,
		},
		{
			name:      "cross_app_switch_untracked_fail_closed",
			hasQueued: false, current: otherApp, owner: "ou_owner", chatID: "oc_topic", msgID: "om_1", want: false,
		},
		{
			name:      "bot_disabled_nil_client_tracked_fail_closed",
			hasQueued: true, current: nil, owner: "ou_owner", chatID: "oc_topic", msgID: "om_1", want: false,
		},
		{
			name:      "bot_disabled_nil_client_untracked_fail_closed",
			hasQueued: false, current: nil, owner: "ou_owner", chatID: "oc_topic", msgID: "om_1", want: false,
		},
		{
			name:      "owner_unpaired_tracked_fail_closed",
			hasQueued: true, current: sameAppReconnected, owner: "", chatID: "oc_topic", msgID: "om_1", want: false,
		},
		{
			name:      "owner_changed_tracked_fail_closed",
			hasQueued: true, current: sameAppReconnected, owner: "ou_other", chatID: "oc_topic", msgID: "om_1", want: false,
		},
		{
			name:      "recalled_during_await_blocked",
			hasQueued: true, queuedRecalled: true, current: sameAppReconnected, owner: "ou_owner", chatID: "oc_topic", msgID: "om_1", want: false,
		},
		{
			name:      "canceled_in_recent_blocked",
			hasQueued: true, canceled: true, current: sameAppReconnected, owner: "ou_owner", chatID: "oc_topic", msgID: "om_1", want: false,
		},
		{
			name:      "empty_message_id_fail_closed",
			hasQueued: true, current: sameAppReconnected, owner: "ou_owner", chatID: "oc_topic", msgID: "", want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := PostAwaitAllowed(tc.hasQueued, tc.queuedRecalled, tc.canceled, queuedRef, tc.current, orig, tc.owner, tc.chatID, tc.msgID)
			if got != tc.want {
				t.Fatalf("PostAwaitAllowed(%s) = %t, want %t", tc.name, got, tc.want)
			}
		})
	}
}

func TestShouldQueueOwnerMessageAndTopLevelTopicsCommands(t *testing.T) {
	makeGroupText := func(text string) botcard.MessageEvent {
		var ev botcard.MessageEvent
		ev.Sender.SenderType = "user"
		ev.Message.ChatType = "group"
		ev.Message.ChatID = "oc_topic"
		ev.Message.MessageID = "om_cmd"
		ev.Message.MessageType = "text"
		ev.Message.Content = botcard.TextContent(text)
		return ev
	}
	makeGroupPost := func(rawPost string) botcard.MessageEvent {
		ev := makeGroupText("")
		ev.Message.MessageType = "post"
		ev.Message.Content = rawPost
		return ev
	}

	positive := []struct {
		name      string
		ev        botcard.MessageEvent
		botOpenID string
	}{
		{name: "top_level_topics_bare", ev: makeGroupText("/topics"), botOpenID: "ou_bot"},
		{name: "top_level_topics_on", ev: makeGroupText("/topics on"), botOpenID: "ou_bot"},
		{name: "top_level_topics_off", ev: makeGroupText("/topics off"), botOpenID: "ou_bot"},
		{name: "top_level_topics_home", ev: makeGroupText("/topics home"), botOpenID: "ou_bot"},
		{name: "top_level_topics_space_bind", ev: makeGroupText("/topics space health"), botOpenID: "ou_bot"},
		{name: "top_level_topics_space_clear", ev: makeGroupText("/topics space off"), botOpenID: "ou_bot"},
		{name: "top_level_fullwidth_slash_off", ev: makeGroupText("／topics off"), botOpenID: "ou_bot"}, // i18n-ignore: command fixture
		{name: "top_level_zh_off", ev: makeGroupText("/话题群 关"), botOpenID: "ou_bot"},                   // i18n-ignore: command fixture
		{name: "top_level_zh_home", ev: makeGroupText("/话题群 主群"), botOpenID: "ou_bot"},                 // i18n-ignore: command fixture
		{name: "top_level_zh_space", ev: makeGroupText("/话题群 空间 demo"), botOpenID: "ou_bot"},           // i18n-ignore: command fixture
		{name: "top_level_post_topics_off", ev: makeGroupPost(`{"content":[[{"tag":"text","text":"/topics off"}]]}`), botOpenID: "ou_bot"},
		{name: "top_level_post_localized_topics_off", ev: makeGroupPost(`{"zh_cn":{"content":[[{"tag":"text","text":"/topics off"}]]}}`), botOpenID: "ou_bot"},
		{name: "top_level_topics_off_with_uncached_bot_id", ev: func() botcard.MessageEvent {
			ev := makeGroupText("@_user_1 /topics off")
			ev.Message.Mentions = []botcard.Mention{{Key: "@_user_1", Name: "Persona"}}
			return ev
		}(), botOpenID: ""},
		{name: "p2p_ordinary_text", ev: func() botcard.MessageEvent {
			ev := makeGroupText("hello")
			ev.Message.ChatType = "p2p"
			return ev
		}(), botOpenID: "ou_bot"},
		{name: "threaded_ordinary_text", ev: func() botcard.MessageEvent {
			ev := makeGroupText("hello in thread")
			ev.Message.ThreadID = "omt_1"
			return ev
		}(), botOpenID: "ou_bot"},
		{name: "top_level_mentioned_ordinary_text", ev: func() botcard.MessageEvent {
			ev := makeGroupText("@_user_1 hello")
			ev.Message.Mentions = []botcard.Mention{{Key: "@_user_1", Name: "Persona", ID: botcard.UserID{OpenID: "ou_bot"}}}
			return ev
		}(), botOpenID: "ou_bot"},
	}

	for _, tc := range positive {
		t.Run("queue_"+tc.name, func(t *testing.T) {
			if !ShouldQueueOwnerMessage(tc.ev, tc.botOpenID, true, false) {
				t.Fatalf("ShouldQueueOwnerMessage(%s) = false, want true", tc.name)
			}
		})
	}

	unlistedPositive := []struct {
		name      string
		ev        botcard.MessageEvent
		botOpenID string
	}{
		{name: "unlisted_topics_bare", ev: makeGroupText("/topics"), botOpenID: "ou_bot"},
		{name: "unlisted_topics_on", ev: makeGroupText("/topics on"), botOpenID: "ou_bot"},
		{name: "unlisted_topics_home", ev: makeGroupText("/topics home"), botOpenID: "ou_bot"},
		{name: "unlisted_topics_space_bind", ev: makeGroupText("/topics space health"), botOpenID: "ou_bot"},
		{name: "unlisted_topics_space_clear", ev: makeGroupText("/topics space off"), botOpenID: "ou_bot"},
		{name: "unlisted_topics_off", ev: makeGroupText("/topics off"), botOpenID: "ou_bot"},
		{name: "unlisted_fullwidth_slash_on", ev: makeGroupText("／topics on"), botOpenID: "ou_bot"}, // i18n-ignore: command fixture
		{name: "unlisted_zh_on", ev: makeGroupText("/话题群 开"), botOpenID: "ou_bot"},                  // i18n-ignore: command fixture
		{name: "unlisted_zh_home", ev: makeGroupText("/话题群 主群"), botOpenID: "ou_bot"},               // i18n-ignore: command fixture
		{name: "unlisted_zh_space", ev: makeGroupText("/话题群 空间 demo"), botOpenID: "ou_bot"},         // i18n-ignore: command fixture
		{name: "unlisted_post_topics_on", ev: makeGroupPost(`{"content":[[{"tag":"text","text":"/topics on"}]]}`), botOpenID: "ou_bot"},
		{name: "unlisted_post_localized_topics_home", ev: makeGroupPost(`{"zh_cn":{"content":[[{"tag":"text","text":"/topics home"}]]}}`), botOpenID: "ou_bot"},
		{name: "unlisted_topics_on_with_uncached_bot_id", ev: func() botcard.MessageEvent {
			ev := makeGroupText("@_user_1 /topics on")
			ev.Message.Mentions = []botcard.Mention{{Key: "@_user_1", Name: "Persona"}}
			return ev
		}(), botOpenID: ""},
	}

	for _, tc := range unlistedPositive {
		t.Run("queue_"+tc.name, func(t *testing.T) {
			if !ShouldQueueOwnerMessage(tc.ev, tc.botOpenID, false, false) {
				t.Fatalf("ShouldQueueOwnerMessage(%s, allowed=false, blocked=false) = false, want true", tc.name)
			}
		})
	}

	negative := []struct {
		name        string
		ev          botcard.MessageEvent
		chatAllowed bool
		chatBlocked bool
	}{
		{name: "ordinary_unmentioned_top_level_text", ev: makeGroupText("just chatting"), chatAllowed: true},
		{name: "unknown_topics_subcommand", ev: makeGroupText("/topics status"), chatAllowed: true},
		{name: "incomplete_topics_space", ev: makeGroupText("/topics space"), chatAllowed: true},
		{name: "too_many_topics_args", ev: makeGroupText("/topics space a b"), chatAllowed: true},
		{name: "blocked_unlisted_group_topics_on", ev: makeGroupText("/topics on"), chatAllowed: false, chatBlocked: true},
		{name: "blocked_unlisted_group_topics_home", ev: makeGroupText("/topics home"), chatAllowed: false, chatBlocked: true},
		{name: "blocked_unlisted_group_topics_space", ev: makeGroupText("/topics space health"), chatAllowed: false, chatBlocked: true},
		{name: "blocked_allowed_group_topics_off", ev: makeGroupText("/topics off"), chatAllowed: true, chatBlocked: true},
		{name: "blocked_allowed_group_threaded_text", ev: func() botcard.MessageEvent {
			ev := makeGroupText("hello in thread")
			ev.Message.ThreadID = "omt_1"
			return ev
		}(), chatAllowed: true, chatBlocked: true},
		{name: "unlisted_group_ordinary_text", ev: makeGroupText("just chatting"), chatAllowed: false},
		{name: "unlisted_group_threaded_ordinary_text", ev: func() botcard.MessageEvent {
			ev := makeGroupText("hello in thread")
			ev.Message.ThreadID = "omt_1"
			return ev
		}(), chatAllowed: false},
		{name: "unlisted_group_mentioned_ordinary_text", ev: func() botcard.MessageEvent {
			ev := makeGroupText("@_user_1 hello")
			ev.Message.Mentions = []botcard.Mention{{Key: "@_user_1", Name: "Persona", ID: botcard.UserID{OpenID: "ou_bot"}}}
			return ev
		}(), chatAllowed: false},
		{name: "unlisted_group_elsewhere_ai", ev: func() botcard.MessageEvent {
			ev := makeGroupText("@_user_1 /ai summarize")
			ev.Message.Mentions = []botcard.Mention{{Key: "@_user_1", Name: "Persona", ID: botcard.UserID{OpenID: "ou_bot"}}}
			return ev
		}(), chatAllowed: false},
		{name: "unlisted_group_unknown_topics_subcommand", ev: makeGroupText("/topics status"), chatAllowed: false},
		{name: "unlisted_group_empty_chat_id", ev: func() botcard.MessageEvent {
			ev := makeGroupText("/topics on")
			ev.Message.ChatID = ""
			return ev
		}(), chatAllowed: false},
		{name: "unlisted_p2p_topics_on", ev: func() botcard.MessageEvent {
			ev := makeGroupText("/topics on")
			ev.Message.ChatType = "p2p"
			return ev
		}(), chatAllowed: false},
		{name: "unlisted_non_user_sender_topics_on", ev: func() botcard.MessageEvent {
			ev := makeGroupText("/topics on")
			ev.Sender.SenderType = "app"
			return ev
		}(), chatAllowed: false},
		{name: "non_user_sender_topics_off", ev: func() botcard.MessageEvent {
			ev := makeGroupText("/topics off")
			ev.Sender.SenderType = "app"
			return ev
		}(), chatAllowed: true},
		{name: "image_message", ev: func() botcard.MessageEvent {
			ev := makeGroupText("/topics off")
			ev.Message.MessageType = "image"
			return ev
		}(), chatAllowed: true},
		{name: "unlisted_image_message", ev: func() botcard.MessageEvent {
			ev := makeGroupText("/topics on")
			ev.Message.MessageType = "image"
			return ev
		}(), chatAllowed: false},
		{name: "merge_forward_message", ev: func() botcard.MessageEvent {
			ev := makeGroupText("/topics off")
			ev.Message.MessageType = "merge_forward"
			return ev
		}(), chatAllowed: true},
		{name: "unlisted_merge_forward_message", ev: func() botcard.MessageEvent {
			ev := makeGroupText("/topics on")
			ev.Message.MessageType = "merge_forward"
			return ev
		}(), chatAllowed: false},
	}

	for _, tc := range negative {
		t.Run("skip_"+tc.name, func(t *testing.T) {
			if ShouldQueueOwnerMessage(tc.ev, "ou_bot", tc.chatAllowed, tc.chatBlocked) {
				t.Fatalf("ShouldQueueOwnerMessage(%s, allowed=%t, blocked=%t) = true, want false", tc.name, tc.chatAllowed, tc.chatBlocked)
			}
		})
	}
}

func TestVerifyInboundGateSameAppReconnectAndTopLevelTopicsOffRecall(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	t.Run("same_app_reconnect_preserves_live_message_and_refreshes_client", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		oldClient := &fakeClient{
			appID:  "cli_same",
			domain: "https://open.feishu.cn",
			messageFn: func(_ context.Context, messageID string) ([]botcard.Item, error) {
				close(entered)
				<-release
				return []botcard.Item{{MessageID: messageID, Deleted: false}}, nil
			},
		}
		newClient := &fakeClient{appID: "cli_same", domain: "https://open.feishu.cn"}

		var mu sync.Mutex
		currentClient := oldClient
		activeClient := oldClient
		queuedRef := NewMessageRef(oldClient, "ou_me", "oc_topic", "om_live_reconnect")

		done := make(chan struct{})
		go func() {
			defer close(done)
			<-entered
			mu.Lock()
			currentClient = newClient
			mu.Unlock()
			close(release)
		}()

		ev := makeEvent("om_live_reconnect", strconv.FormatInt(now.Add(-2*time.Minute).UnixMilli(), 10))
		ev.Message.ChatID = "oc_topic"
		proceed := VerifyInboundGate(context.Background(), activeClient, ev, now, time.Second, nil, func(apiRecalled bool) bool {
			mu.Lock()
			defer mu.Unlock()
			if apiRecalled {
				return false
			}
			if !PostAwaitAllowed(true, false, false, queuedRef, currentClient, activeClient, "ou_me", ev.Message.ChatID, ev.Message.MessageID) {
				return false
			}
			activeClient = currentClient
			return true
		})
		<-done

		if !proceed {
			t.Fatal("same-app reconnect dropped live message")
		}
		if activeClient != newClient {
			t.Fatal("active client was not refreshed to the reconnected same-app client")
		}
	})

	for _, msgType := range []string{"text", "post"} {
		t.Run("unmentioned_top_level_topics_off_recalled_during_await_"+msgType, func(t *testing.T) {
			var ev botcard.MessageEvent
			ev.Sender.SenderType = "user"
			ev.Sender.SenderID.OpenID = "ou_me"
			ev.Message.ChatType = "group"
			ev.Message.ChatID = "oc_topic"
			ev.Message.MessageID = "om_top_topics_off_" + msgType
			ev.Message.MessageType = msgType
			ev.Message.CreateTime = strconv.FormatInt(now.Add(-2*time.Minute).UnixMilli(), 10)
			if msgType == "text" {
				ev.Message.Content = botcard.TextContent("/topics off")
			} else {
				ev.Message.Content = `{"content":[[{"tag":"text","text":"/topics off"}]]}`
			}

			if !ShouldQueueOwnerMessage(ev, "ou_bot", true, false) {
				t.Fatalf("top-level unmentioned /topics off (%s) was not queued for recall tracking", msgType)
			}

			entered := make(chan struct{})
			release := make(chan struct{})
			oldClient := &fakeClient{
				appID:  "cli_same",
				domain: "https://open.feishu.cn",
				messageFn: func(_ context.Context, _ string) ([]botcard.Item, error) {
					close(entered)
					<-release
					return nil, &botcard.APIError{Op: "read message", Code: 500, Msg: "temporary outage"}
				},
			}
			newClient := &fakeClient{appID: "cli_same", domain: "https://open.feishu.cn"}

			var mu sync.Mutex
			currentClient := oldClient
			queuedRef := NewMessageRef(oldClient, "ou_me", ev.Message.ChatID, ev.Message.MessageID)
			queuedRecalled := false

			done := make(chan struct{})
			go func() {
				defer close(done)
				<-entered
				mu.Lock()
				// Even across a same-app reconnect during await, a recall on the new client matches queuedRef.
				currentClient = newClient
				if NewMessageRef(currentClient, "ou_me", ev.Message.ChatID, ev.Message.MessageID) == queuedRef {
					queuedRecalled = true
				}
				mu.Unlock()
				close(release)
			}()

			proceed := VerifyInboundGate(context.Background(), oldClient, ev, now, time.Second, nil, func(apiRecalled bool) bool {
				mu.Lock()
				defer mu.Unlock()
				if apiRecalled {
					queuedRecalled = true
					return false
				}
				return PostAwaitAllowed(true, queuedRecalled, false, queuedRef, currentClient, oldClient, "ou_me", ev.Message.ChatID, ev.Message.MessageID)
			})
			<-done

			if proceed {
				t.Fatalf("recalled top-level /topics off (%s) proceeded after fail-open API await", msgType)
			}
		})
	}
}

func TestMessageInOtherContext(t *testing.T) {
	cA := &fakeClient{appID: "cli_a", domain: "https://open.feishu.cn"}
	cB := &fakeClient{appID: "cli_b", domain: "https://open.feishu.cn"}
	ref1 := NewMessageRef(cA, "ou_me", "oc_topic", "om_1")
	refOtherChat := NewMessageRef(cA, "ou_me", "oc_p2p", "om_1")
	refOtherApp := NewMessageRef(cB, "ou_me", "oc_topic", "om_1")

	m := map[MessageRef]bool{ref1: true}
	if MessageInOtherContext(m, ref1) {
		t.Fatal("same ref reported as other context")
	}
	if !MessageInOtherContext(m, refOtherChat) {
		t.Fatal("same message id in another chat not detected as other context")
	}
	if !MessageInOtherContext(m, refOtherApp) {
		t.Fatal("same message id in another app not detected as other context")
	}
	if MessageInOtherContext(m, NewMessageRef(cA, "ou_me", "oc_p2p", "om_2")) {
		t.Fatal("different message id reported as other context")
	}
}

func TestShouldAcceptRecallAndUnlistedTopicsOptInRecall(t *testing.T) {
	t.Run("ShouldAcceptRecall_matrix", func(t *testing.T) {
		for _, tc := range []struct {
			chatAllowed bool
			hasQueued   bool
			want        bool
		}{
			{chatAllowed: false, hasQueued: false, want: false},
			{chatAllowed: false, hasQueued: true, want: true},
			{chatAllowed: true, hasQueued: false, want: true},
			{chatAllowed: true, hasQueued: true, want: true},
		} {
			if got := ShouldAcceptRecall(tc.chatAllowed, tc.hasQueued); got != tc.want {
				t.Fatalf("ShouldAcceptRecall(%t, %t) = %t, want %t", tc.chatAllowed, tc.hasQueued, got, tc.want)
			}
		}
	})

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	for _, cmd := range []struct {
		name    string
		msgType string
		content string
	}{
		{name: "topics_on_text", msgType: "text", content: botcard.TextContent("/topics on")},
		{name: "topics_home_text", msgType: "text", content: botcard.TextContent("/topics home")},
		{name: "topics_space_text", msgType: "text", content: botcard.TextContent("/topics space health")},
		{name: "topics_on_post", msgType: "post", content: `{"content":[[{"tag":"text","text":"/topics on"}]]}`},
	} {
		t.Run("unlisted_owner_"+cmd.name+"_recalled_across_same_app_reconnect", func(t *testing.T) {
			var ev botcard.MessageEvent
			ev.Sender.SenderType = "user"
			ev.Sender.SenderID.OpenID = "ou_owner"
			ev.Message.ChatType = "group"
			ev.Message.ChatID = "oc_unlisted"
			ev.Message.MessageID = "om_unlisted_" + cmd.name
			ev.Message.MessageType = cmd.msgType
			ev.Message.Content = cmd.content
			ev.Message.CreateTime = strconv.FormatInt(now.Add(-2*time.Minute).UnixMilli(), 10)

			if !ShouldQueueOwnerMessage(ev, "ou_bot", false, false) {
				t.Fatalf("unlisted non-blocked owner %s was not queued", cmd.name)
			}

			entered := make(chan struct{})
			release := make(chan struct{})
			oldClient := &fakeClient{
				appID:  "cli_same",
				domain: "https://open.feishu.cn",
				messageFn: func(_ context.Context, _ string) ([]botcard.Item, error) {
					close(entered)
					<-release
					return nil, &botcard.APIError{Op: "read message", Code: 500, Msg: "temporary outage"}
				},
			}
			newClient := &fakeClient{appID: "cli_same", domain: "https://open.feishu.cn"}

			var mu sync.Mutex
			currentClient := oldClient
			queuedRef := NewMessageRef(oldClient, "ou_owner", ev.Message.ChatID, ev.Message.MessageID)
			queuedRecalled := false
			assistantNotified := false

			done := make(chan struct{})
			go func() {
				defer close(done)
				<-entered
				mu.Lock()
				// Same-app reconnect swaps the client pointer while preserving MessageRef identity.
				currentClient = newClient
				recallRef := NewMessageRef(currentClient, "ou_owner", ev.Message.ChatID, ev.Message.MessageID)
				unhanded := recallRef == queuedRef
				if ShouldAcceptRecall(false, unhanded) {
					if unhanded {
						queuedRecalled = true
					} else {
						assistantNotified = true
					}
				}
				mu.Unlock()
				close(release)
			}()

			proceed := VerifyInboundGate(context.Background(), oldClient, ev, now, time.Second, nil, func(apiRecalled bool) bool {
				mu.Lock()
				defer mu.Unlock()
				if apiRecalled {
					queuedRecalled = true
					return false
				}
				return PostAwaitAllowed(true, queuedRecalled, false, queuedRef, currentClient, oldClient, "ou_owner", ev.Message.ChatID, ev.Message.MessageID)
			})
			<-done

			if proceed {
				t.Fatalf("recalled unlisted %s proceeded after fail-open API await", cmd.name)
			}
			if !queuedRecalled {
				t.Fatalf("recalled unlisted %s did not mark queuedRecalled=true", cmd.name)
			}
			if assistantNotified {
				t.Fatalf("recalled unlisted %s unexpectedly forwarded recall to assistant", cmd.name)
			}
		})
	}

	t.Run("unlisted_recall_without_matching_queued_ref_rejected", func(t *testing.T) {
		client := &fakeClient{appID: "cli_same", domain: "https://open.feishu.cn"}
		queuedRef := NewMessageRef(client, "ou_owner", "oc_unlisted", "om_queued")
		otherMsgRef := NewMessageRef(client, "ou_owner", "oc_unlisted", "om_other")
		if otherMsgRef == queuedRef {
			t.Fatal("distinct message IDs produced identical MessageRef")
		}
		if ShouldAcceptRecall(false, otherMsgRef == queuedRef) {
			t.Fatal("unlisted recall without matching queued ref was accepted")
		}
	})

	t.Run("non_owner_topics_on_in_unlisted_group_not_queued_and_recall_rejected", func(t *testing.T) {
		var ev botcard.MessageEvent
		ev.Sender.SenderType = "user"
		ev.Sender.SenderID.OpenID = "ou_guest"
		ev.Message.ChatType = "group"
		ev.Message.ChatID = "oc_unlisted"
		ev.Message.MessageID = "om_guest_topics"
		ev.Message.MessageType = "text"
		ev.Message.Content = botcard.TextContent("/topics on")

		ownerID := "ou_owner"
		queued := ev.Sender.SenderID.OpenID == ownerID && ShouldQueueOwnerMessage(ev, "ou_bot", false, false)
		if queued {
			t.Fatal("non-owner /topics on in unlisted group was queued")
		}
		if ShouldAcceptRecall(false, queued) {
			t.Fatal("unlisted recall for unqueued non-owner message was accepted")
		}
	})
}
