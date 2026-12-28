package node

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/testkit"
)

// effortSlider330 is Claude Code 2.1.330's /effort slider with `footer` as its key hints.
func effortSlider330(footer string) string {
	return "❯ /effort\n\n  Effort\n  ──────────▲\n  low     medium     high     xhigh      max     ultracode\n  " + modelpool.EffortPickerDefaultHint +
		"\n\n" + footer + "\n"
}

// fastEffortPicker shortens the picker's settle for a test.
func fastEffortPicker(t *testing.T) {
	t.Helper()
	settle, poll := effortPickerSettle, effortPickerPoll
	effortPickerSettle, effortPickerPoll = 100*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() {
		effortPickerSettle, effortPickerPoll = settle, poll
	})
}

func effortPickerSession(t *testing.T, grace time.Duration) testkit.EffortPicker {
	t.Helper()
	fastEffortPicker(t)
	n, hc := hcSession(t)
	n.claudeTiming.StaleSettle, n.claudeTiming.StalePoll = time.Second, 20*time.Millisecond
	if grace != 0 {
		n.claudeTiming.Grace = grace
	}
	return testkit.EffortPicker{
		SessionID:    sidA,
		Handle:       hc.handle,
		SetScreen:    hc.setScreen,
		TUISetEffort: n.tuiSetEffort, SetModes: n.setModes,
		Request: func(t *testing.T, method string, params map[string]any) (map[string]any, error) {
			return request(t, n, method, params)
		},
		Refusal: refusalOf,
		ListBlockedAgent: func() {
			hc.setTerminals(hcTerminal("t1", "claude-code", "blocked", 4242, "claude", hcCwd, "", "", ""))
			listSessions(t, n)
		},
		DialogText: func() string { return screenFixtureText("") },
		DismissNotice: func() string {
			return i18n.T(i18n.Default, "rpc-errors.dialog_open_agent_effort_picker", i18n.Args{"agent": sidA, "dialog": "Effort"})
		},
		Slider:     effortSlider330,
		PickerKeys: modelpool.EffortPickerKeys,
		NotOpen:    modelpool.ErrEffortPickerNotOpen,
		DialogOpen: screen.DialogOpen,
		Blocked:    hcFail{"blocked"},
	}
}

func TestEffortPickerShown(t *testing.T) {
	testkit.CheckEffortPickerShown(t, effortSlider330, func(text string) bool {
		return modelpool.EffortPickerShown(screen.Plain(text))
	})
}

func TestTuiSetEffortClosesAPickerThatComesUpLate(t *testing.T) {
	testkit.CheckTuiSetEffortClosesAPickerThatComesUpLate(t, effortPickerSession(t, 0))
}

func TestTuiSetEffortClosesAPickerLeftOpen(t *testing.T) {
	testkit.CheckTuiSetEffortClosesAPickerLeftOpen(t, effortPickerSession(t, 0))
}

func TestTuiSetEffortClosesThePickerWhenItFails(t *testing.T) {
	testkit.CheckTuiSetEffortClosesThePickerWhenItFails(t, effortPickerSession(t, 0))
}

func TestEffortChangeOnABlockedAgent(t *testing.T) {
	testkit.CheckEffortChangeOnABlockedAgent(t, effortPickerSession(t, 0), "正在工作")
}

func TestSendGoesInOnceTheHostStopsCallingItBlocked(t *testing.T) {
	testkit.CheckSendGoesInOnceTheHostStopsCallingItBlocked(t, effortPickerSession(t, 50*time.Millisecond))
}

func TestSendRefusedAsTheDialogTheHostIsBlockedOn(t *testing.T) {
	testkit.CheckSendRefusedAsTheDialogTheHostIsBlockedOn(t, effortPickerSession(t, 0))
}

func TestSendClosesAnEffortPickerWithDismissNotice(t *testing.T) {
	testkit.CheckSendClosesAnEffortPickerWithDismissNotice(t, effortPickerSession(t, 50*time.Millisecond))
}
