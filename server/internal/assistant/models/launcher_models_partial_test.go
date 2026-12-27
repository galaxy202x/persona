package models

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// hangingHost has an extension that adds models to a gateway's launcher, and one with voices. While hangs is set neither
// says its models.
type hangingHost struct {
	*roleLaunchTestHost
	mu    sync.Mutex
	hangs bool
	fails string // the first one answers, and says why it does not know its models
	// unreachable: with hangs, nothing comes from the extensions at all, not even what they declare
	unreachable bool
	asked       map[string]int // method → how often
}

// DeviceList has no computers once the time of whoever asks has ended.
func (h *hangingHost) DeviceList(ctx context.Context) []assistantwire.Device {
	if ctx.Err() != nil {
		return nil
	}
	return h.roleLaunchTestHost.DeviceList(ctx)
}

func (h *hangingHost) count(method string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.asked[method]
}

func (h *hangingHost) ask(method string) (hangs bool, fails string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked[method]++
	return h.hangs, h.fails
}

func (h *hangingHost) answer() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.hangs, h.fails = false, ""
}

func (h *hangingHost) AppCall(ctx context.Context, _, method string, _, out any) error {
	hangs, fails := h.ask(method)
	if hangs {
		<-ctx.Done()
		fails = ctx.Err().Error()
	}
	if method != assistantwire.PluginsPresets {
		return nil
	}
	if h.unreachable && hangs {
		return ctx.Err()
	}
	pr := `{"id":"example/gateway","plugin":"example","kind":"launcher","base_url":"https://gateway.example","models":[{"id":"claude-added"}]}`
	if fails != "" {
		pr = `{"id":"example/gateway","plugin":"example","kind":"launcher","base_url":"https://gateway.example","models_error":"` + fails + `"}`
	}
	return json.Unmarshal([]byte(`{"presets":[`+pr+`]}`), out)
}

func newHangingHost(t *testing.T) (*Component, *hangingHost) {
	relay := proto.Launcher{Name: "relay", Source: "zshrc", BaseURL: "https://gateway.example"}
	here := []proto.Launcher{relay} // a computer with a launcher of its own does not name plain claude
	_, inner := newRoleLaunchComponent(t, relay)
	h := &hangingHost{roleLaunchTestHost: inner, asked: map[string]int{}}
	inner.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		h.ask(method)
		if method != assistantwire.DeviceLaunchersModels {
			return map[string]any{"launchers": here}, nil
		}
		return proto.LauncherModels{Models: []proto.AgentModel{{ID: "claude-listed", Default: true}}}, nil
	})
	c := New(h)
	c.discoveredAllowAll = true
	c.models.Zshrc = map[string][]proto.Launcher{"box": here}
	return c, h
}

// Only launchers can be backups. Which of them starts is not held up by the extensions that have voices.
func TestBackupsDoNotWaitForVoices(t *testing.T) {
	c, h := newHangingHost(t)
	if err := h.MemStore().PutSetting(t.Context(), LaunchersManagedKey, []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: "auto", Kind: proto.KindFallback,
		Fallbacks: []proto.FallbackTarget{{Provider: "launcher.relay"}, {Provider: "launcher.claude"}}}}}); err != nil {
		t.Fatal(err)
	}
	h.hangs = true
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		b, ok, err := c.resolveFallbackLauncherBinding(t.Context(), PurposeAgent, "", assistantwire.ModelBinding{Provider: "launcher.auto"})
		if took := time.Since(start); !ok || err != nil || b.Provider != "launcher.relay" || took > 0 {
			t.Errorf("%+v, %t, %v after %s; asked %v", b, ok, err, took, h.asked)
		}
	})
}

// A list that lacks what an extension adds counts, but not as complete: a model that is not in it is not refused, and it is
// asked for again soon, behind the readers. Only the first one waits for an extension that hangs.
func TestAListWithoutAnExtensionIsAskedForAgain(t *testing.T) {
	for name, unreachable := range map[string]bool{"it does not say its models": false, "nothing comes at all": true} {
		t.Run(name, func(t *testing.T) {
			c, h := newHangingHost(t)
			h.hangs, h.unreachable = true, unreachable
			c.CacheLauncherModelRows(t.Context(), "box", "relay", []proto.AgentModel{{ID: "claude-listed"}, {ID: "claude-added"}})
			synctest.Test(t, func(t *testing.T) {
				look := func(step string, asked int, wait time.Duration, complete bool) {
					t.Helper()
					start := time.Now()
					set := c.LauncherModelSet(t.Context(), "box", "relay")
					if took := time.Since(start); took != wait || !set["claude-listed"] || set["claude-added"] != complete {
						t.Errorf("%s: %v after %s, want %s", step, set, took, wait)
					}
					for _, model := range []string{"claude-other", "gemini"} { // a model and a family that nobody listed
						if _, ok := c.ResolveCandidateModel(t.Context(), "box", "relay", model); ok == complete {
							t.Errorf("%s: %s: %t", step, model, ok)
						}
					}
					if rows := c.cachedLauncherModelRows(t.Context(), "box", "relay"); len(rows) != 2 {
						t.Errorf("%s: the rows that lacked nothing: %+v", step, rows)
					}
					synctest.Wait()
					if got := h.count(assistantwire.DeviceLaunchersModels); got != asked {
						t.Errorf("%s: asked %d times, want %d", step, got, asked)
					}
				}
				look("the first", 1, 10*time.Second, false)
				<-time.After(14 * time.Second)
				look("soon after", 1, 0, false)
				<-time.After(time.Second)
				look("when it is asked again", 2, 0, false)
				<-time.After(24 * time.Second) // ten for the question that nobody waits for, and fourteen
				h.answer()
				<-time.After(time.Second)
				look("the first after it answers again", 3, 0, false)
				look("the next", 3, 0, true)
				<-time.After(4 * time.Minute)
				look("minutes later", 3, 0, true)
			})
		})
	}
}

// An extension that hangs says nothing about a launcher that is on no gateway: that list is complete.
func TestAnotherLaunchersListIsComplete(t *testing.T) {
	c, h := newHangingHost(t)
	h.hangs = true
	synctest.Test(t, func(t *testing.T) {
		if model, ok := c.ResolveLauncherModel(t.Context(), "box", "claude", "claude-other"); ok {
			t.Errorf("a model that it does not have: %q", model)
		}
		if set, partial := c.launcherModels(t.Context(), "box", "claude"); !set["claude-listed"] || partial {
			t.Errorf("%v, partial %t", set, partial)
		}
	})
}

// An extension that says why it does not know its models has answered: the list counts as it is.
func TestAnExtensionThatAnswersCompletesTheList(t *testing.T) {
	c, h := newHangingHost(t)
	h.fails = "no key"
	if set, partial := c.launcherModels(t.Context(), "box", "relay"); !set["claude-listed"] || partial {
		t.Errorf("%v, partial %t", set, partial)
	}
}

// What a reader got who left, or had less than ten seconds, is nothing for the others: the next one asks.
func TestAReaderWhoLeftKeepsNoList(t *testing.T) {
	c, h := newHangingHost(t)
	h.hangs = true
	synctest.Test(t, func(t *testing.T) {
		brief, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if set, partial := c.launcherModels(brief, "box", "relay"); !partial {
			t.Errorf("the one who left got %v as complete", set)
		}
		h.answer()
		if set := c.LauncherModelSet(t.Context(), "box", "relay"); !set["claude-added"] || !set["claude-listed"] {
			t.Errorf("the next one got %v", set)
		}
	})
}
