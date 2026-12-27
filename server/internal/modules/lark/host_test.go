package lark

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// codedErr is a hub refusal as the core's own error carries it.
type codedErr string

func (e codedErr) Error() string     { return string(e) }
func (e codedErr) RelayCode() string { return string(e) }

// helperHost is a core with a hello, a bot status and a charts setting of the test's.
type helperHost struct {
	Host
	hello   assistantwire.Hello
	status  string
	fail    error
	setting func(out *bool) (bool, error)
}

func (h helperHost) Hello(context.Context) assistantwire.Hello { return h.hello }
func (h helperHost) Call(_ context.Context, _ string, _, out any) error {
	out.(*FeishuStatus).PublicURL = h.status
	return h.fail
}
func (h helperHost) Setting(_ context.Context, _ string, out any) (bool, error) {
	return h.setting(out.(*bool))
}

// The helpers the module works out itself answer as the core's did: every want below is what the core's host answered
// to the same question before they moved.
func TestHostHelpersAnswerAsTheCoreDid(t *testing.T) {
	ctx := t.Context()
	offline := errors.New("offline")
	with := func(h helperHost) host { return host{h, Start{ErrOffline: offline}} }
	h := with(helperHost{Host: newTestService(t, newFakeHub())})
	check := func(what string, got, want any) {
		t.Helper()
		if got != want {
			t.Errorf("%s = %v, want %v", what, got, want)
		}
	}
	for locale, want := range map[string]string{"": "", "zh-Hans": "", "xx": "", "en": "English", "ja": "日本語"} {
		check("AnswerLanguage "+locale, h.AnswerLanguage(locale), want)
	}
	for locale, want := range map[string]i18n.Lang{"": i18n.Default, "en": "en", "ja": "ja", "xx": i18n.Default} {
		check("Lang "+locale, with(helperHost{hello: assistantwire.Hello{Locale: locale}}).Lang(ctx), want)
	}
	check("Lang of a request", with(helperHost{hello: assistantwire.Hello{Locale: "ja"}}).Lang(i18n.With(ctx, "en")), i18n.Lang("en"))
	check("TodoLink", h.TodoLink("https://hub.example", "a/b c"), "https://hub.example/todos/a%2Fb%20c")
	check("TodoLink without a web", h.TodoLink("", "t1"), "")
	check("SessionLink", h.SessionLink("https://hub.example", "m 1", "s/1", false), "https://hub.example/s/m%201/s%2F1")
	check("SessionLink to a conversation", h.SessionLink("https://hub.example", "m", "c1", true), "https://hub.example/persona/c1")
	check("SessionLink without a web", h.SessionLink("", "m", "c1", true), "")
	for _, web := range []string{"", " https://hub.example", "https://hub.example/a b", "https://hub.example/\n", "persona://todo", "https://", "https://%zz"} {
		check(fmt.Sprintf("OpenLinkButton %q is nil", web), h.OpenLinkButton(ctx, web) == nil, true)
	}
	for _, c := range []struct {
		hello, status string
		fail          error
		want          string
	}{{" https://own.example// ", "https://bot.example", nil, "https://own.example"}, {"", " https://bot.example/ ", nil, "https://bot.example"},
		{"", "https://bot.example", offline, ""}, {"https://own.example", "", offline, "https://own.example"}, {"", "", nil, ""}} {
		check("WebBase "+c.hello+c.status, with(helperHost{hello: assistantwire.Hello{PublicURL: c.hello}, status: c.status, fail: c.fail}).WebBase(ctx), c.want)
	}
	for _, c := range []struct {
		on, ok bool
		err    error
		want   bool
	}{{false, false, nil, true}, {true, true, nil, true}, {false, true, nil, false}, {false, true, offline, true}} {
		h := with(helperHost{setting: func(out *bool) (bool, error) { *out = c.on; return c.ok, c.err }})
		check(fmt.Sprintf("FeishuCardChartsEnabled %+v", c), h.FeishuCardChartsEnabled(ctx), c.want)
	}
	for _, c := range []struct {
		err                            error
		offline, unreachable, answered bool
	}{
		{nil, false, false, false}, {errors.New("x"), false, false, false}, {offline, true, true, false}, {rpc.ErrClosed, false, true, false},
		{context.DeadlineExceeded, false, true, false}, {context.Canceled, false, false, false},
		{&rpc.Error{Code: "denied"}, false, false, true}, {&rpc.Error{Code: "stale_connection"}, false, false, false},
		{&rpc.Error{Code: "store_unavailable"}, false, false, false}, {&rpc.Error{Code: CodeTryAgain}, false, false, false},
		{codedErr("denied"), false, false, true}, {codedErr("store_unavailable"), false, false, false}, {codedErr(CodeTryAgain), false, false, false},
	} {
		err := c.err
		if err != nil {
			err = fmt.Errorf("wrapped: %w", err)
		}
		check(fmt.Sprintf("%v offline, unreachable, answered", err), [3]bool{h.Offline(err), h.Unreachable(err), h.Answered(err)}, [3]bool{c.offline, c.unreachable, c.answered})
	}
}

// A question asked again under the same ID is waiting: the home card's button posts it again although an earlier
// asking of that ID ended. One that ended itself is not.
func TestWorkbenchBringCardGoesByThisAsking(t *testing.T) {
	for _, c := range []struct {
		name  string
		ended bool
		posts int
	}{{"asked again under the same ID", false, 1}, {"ended", true, 0}} {
		t.Run(c.name, func(t *testing.T) {
			f, posts := feishuHub("ou_a", time.Unix(100, 0))
			s := newTestService(t, f)
			ix := askQuestion("ix_again")
			ix.CreatedAt = time.Unix(900, 0)
			s.ch().pending = append(s.ch().pending, ix)
			s.ch().stateFor = func(asked proto.Interaction) (bool, bool) {
				return !asked.CreatedAt.Equal(ix.CreatedAt) || c.ended, true
			}
			s.chat().workbenchBringCard(t.Context(), ix.ID)
			if len(*posts) != c.posts {
				t.Fatalf("%d cards posted, want %d", len(*posts), c.posts)
			}
			s.chat().workbenchBringCard(t.Context(), "ix_unknown")
			if len(*posts) != c.posts {
				t.Fatal("a question that is not waiting was posted")
			}
		})
	}
}
