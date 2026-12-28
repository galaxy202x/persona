package modelpool

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

func loadScreenFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "screen", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func httpStatusForRPC(err error) (int, string) {
	rec := httptest.NewRecorder()
	apierr.Call(rec, err)
	var body struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec.Code, body.Code
}

type fakePaneDriver struct {
	screens   []string
	idx       int
	readErr   error
	paneGone  bool
	box       Box
	canType   bool
	texts     []string
	keys      [][]string
	onSendKey func(keys []string)
}

func (f *fakePaneDriver) AwaitingInput(string) bool { return false }

func (f *fakePaneDriver) ReadPane(context.Context, string) (string, error) {
	if f.readErr != nil {
		return "", f.readErr
	}
	if len(f.screens) == 0 {
		return "", nil
	}
	i := min(f.idx, len(f.screens)-1)
	return f.screens[i], nil
}

func (f *fakePaneDriver) SendKeys(_ context.Context, _ string, keys ...string) error {
	f.keys = append(f.keys, slices.Clone(keys))
	if f.onSendKey != nil {
		f.onSendKey(keys)
		return nil
	}
	if f.idx+1 < len(f.screens) {
		f.idx++
	}
	return nil
}

func (f *fakePaneDriver) SendText(_ context.Context, _, text string) error {
	f.texts = append(f.texts, text)
	return nil
}

func (f *fakePaneDriver) HostPrompt(context.Context, string, string) error { return nil }
func (f *fakePaneDriver) CanTypeText(string) bool                          { return f.canType }
func (f *fakePaneDriver) StrayPicker(context.Context, string) (bool, error) {
	return false, nil
}
func (f *fakePaneDriver) ClosePicker(context.Context, string) error { return nil }
func (f *fakePaneDriver) ReadBox(context.Context, string) (Box, error) {
	return f.box, nil
}
func (f *fakePaneDriver) DraftRefusal(Box) error      { return errors.New("draft") }
func (f *fakePaneDriver) Wait(time.Duration)          {}
func (f *fakePaneDriver) PaneGone(error) bool         { return f.paneGone }
func (f *fakePaneDriver) DeliveryRefusal(error) error { return nil }
func (f *fakePaneDriver) NoPaneForModes(string) error {
	return &rpc.Error{Code: proto.CodeModesNotRunning, Message: "not running"}
}
func (f *fakePaneDriver) Refuse(code, message string, data json.RawMessage) error {
	return &rpc.Error{Code: code, Message: message, Data: data}
}
func (f *fakePaneDriver) Logf(string, ...any) {}

func TestMergeModesPrefersNewer(t *testing.T) {
	old := time.Now().Add(-time.Minute)
	now := time.Now()
	if mode, effort := MergeModes(NewModeMerge(
		"default", "high", "", old, old, false,
		"", "", false, false,
		"", "", time.Time{}, time.Time{},
		"", time.Time{}, false,
	)); mode != "default" || effort != "high" {
		t.Fatalf("transcript only: %s %s", mode, effort)
	}
	if mode, effort := MergeModes(NewModeMerge(
		"default", "high", "", old, old, false,
		"", "", false, false,
		"plan", "", now, time.Time{},
		"", time.Time{}, false,
	)); mode != "plan" || effort != "high" {
		t.Fatalf("app wins: %s %s", mode, effort)
	}
	if mode, _ := MergeModes(NewModeMerge(
		"auto", "high", "", now.Add(time.Second), old, false,
		"", "", false, false,
		"plan", "", now, time.Time{},
		"", time.Time{}, false,
	)); mode != "auto" {
		t.Fatalf("newer transcript wins: %s", mode)
	}
}

func TestDriveEffortConfirmsForThisSession(t *testing.T) {
	empty := loadScreenFixture(t, "claude-2.1.312-empty-162.ansi")
	done := "❯ /effort\n  ⎿  Set effort level to medium (this session only)\n\n❯ \n"
	for name, c := range map[string]struct{ footer, confirm string }{
		"2.1.330 with s": {"  ←/→ to adjust · s to use this session only · Enter to save · Esc to cancel", "s"},
		"2.1.330 Enter":  {"  ←/→ to adjust · Enter to use this session only · Esc to cancel", "enter"},
		"2.1.2xx":        {"  ←/→ to adjust · Enter to confirm · Esc to cancel", "enter"},
	} {
		picker := effortSlider330Migrated(c.footer)
		d := &fakePaneDriver{
			screens: []string{empty, picker, picker, done},
			canType: true,
		}
		if err := DriveEffort(context.Background(), d, "w1:p1", "medium"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !slices.Equal(d.texts, []string{"/effort"}) {
			t.Fatalf("%s: texts %v, want [/effort]", name, d.texts)
		}
		if len(d.keys) != 3 || !slices.Equal(d.keys[0], []string{"enter"}) || !slices.Equal(d.keys[1], EffortPickerKeys("medium")) ||
			!slices.Equal(d.keys[2], []string{c.confirm}) {
			t.Fatalf("%s: keys %v, want the confirm %q", name, d.keys, c.confirm)
		}
	}
}

func TestPickDefaultEffort(t *testing.T) {
	picker := func(marker int) string {
		hint := "~1.5x the estimated cost of medium (the default)"
		if marker == 1 {
			hint = EffortPickerDefaultHint
		}
		return "  Effort\n  " + strings.Repeat("─", marker*10) + "▲\n  low     medium     high     xhigh      max\n  " + hint +
			"\n  ←/→ to adjust · Enter to confirm · s for this session only · Esc to cancel"
	}
	// Opened on xhigh; lefts land on low, one right reaches medium, the model's default.
	d := &fakePaneDriver{screens: []string{picker(3), picker(0), picker(1), picker(2)}}
	if err := pickDefaultEffort(context.Background(), d, "w1:p1"); err != nil {
		t.Fatal(err)
	}
	if len(d.keys) != 2 || len(d.keys[0]) != 6 || d.keys[0][0] != "left" || !slices.Equal(d.keys[1], []string{"right"}) {
		t.Fatalf("keys %v", d.keys)
	}
	// No slot marked as the default (an organization's setting): give up instead of guessing.
	d = &fakePaneDriver{screens: []string{picker(0), picker(0), picker(2), picker(2), picker(2), picker(2)}}
	if err := pickDefaultEffort(context.Background(), d, "w1:p1"); err == nil {
		t.Fatal("no default found but no error")
	}
}

func TestDriveTuiModeRefusalsAreCodedNot502(t *testing.T) {
	t.Run("dialog open", func(t *testing.T) {
		d := &fakePaneDriver{screens: []string{loadScreenFixture(t, "claude-2.1.312-trust-162.txt")}}
		_, _, err := DriveTuiMode(context.Background(), d, "sid-a", "w1:p1", "plan")
		status, code := httpStatusForRPC(err)
		if status != http.StatusConflict || code != screen.DialogOpen {
			t.Fatalf("status=%d code=%q err=%v, want 409 %s", status, code, err, screen.DialogOpen)
		}
	})

	t.Run("missing composer", func(t *testing.T) {
		d := &fakePaneDriver{screens: []string{"user@host:~/repo$ \n"}}
		_, _, err := DriveTuiMode(context.Background(), d, "sid-a", "w1:p1", "plan")
		status, code := httpStatusForRPC(err)
		if status != http.StatusConflict || code != proto.CodeModesNoComposer {
			t.Fatalf("status=%d code=%q err=%v, want 409 %s", status, code, err, proto.CodeModesNoComposer)
		}
	})

	t.Run("pane gone during read", func(t *testing.T) {
		d := &fakePaneDriver{readErr: errors.New("pane_not_found"), paneGone: true}
		_, _, err := DriveTuiMode(context.Background(), d, "sid-a", "w1:p1", "plan")
		status, code := httpStatusForRPC(err)
		if status != http.StatusConflict || code != proto.CodeModesNotRunning {
			t.Fatalf("status=%d code=%q err=%v, want 409 %s", status, code, err, proto.CodeModesNotRunning)
		}
	})

	t.Run("bypass cycle exhausted", func(t *testing.T) {
		cycle := []string{
			"────────────\n❯ \n────────────\n? for shortcuts\n",
			"────────────\n❯ \n────────────\n⏵⏵ accept edits on (shift+tab to cycle)\n",
			"────────────\n❯ \n────────────\n⏸ plan mode on (shift+tab to cycle)\n",
			"────────────\n❯ \n────────────\n⏵⏵ auto mode on (shift+tab to cycle)\n",
		}
		step := 0
		d := &fakePaneDriver{screens: []string{cycle[0]}}
		d.onSendKey = func(keys []string) {
			if slices.Equal(keys, []string{"shift+tab"}) {
				step = (step + 1) % len(cycle)
				d.screens = []string{cycle[step]}
			}
		}
		_, _, err := DriveTuiMode(context.Background(), d, "sid-a", "w1:p1", proto.ModeBypass)
		status, code := httpStatusForRPC(err)
		if status != http.StatusConflict || code != proto.CodeModesBypassUnavailable {
			t.Fatalf("status=%d code=%q err=%v, want 409 %s", status, code, err, proto.CodeModesBypassUnavailable)
		}
	})

	t.Run("non-bypass cycle exhausted", func(t *testing.T) {
		d := &fakePaneDriver{screens: []string{"────────────\n❯ \n────────────\n? for shortcuts\n"}}
		_, _, err := DriveTuiMode(context.Background(), d, "sid-a", "w1:p1", "plan")
		status, code := httpStatusForRPC(err)
		if status != http.StatusConflict || code != proto.CodeModesTUIFailed {
			t.Fatalf("status=%d code=%q err=%v, want 409 %s", status, code, err, proto.CodeModesTUIFailed)
		}
	})
}

func TestModesProcessUnknownCopyNeverTellsUserToWait(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, key := range []string{"rpc-errors.modes_process_unknown", "apierr-apierr.modes_process_unknown_machine"} {
			msg := i18n.T(lang, key, i18n.Args{"machine": "dev-box"})
			for _, forbidden := range []string{"Wait for the", "等 Agent 回复", "応答を待"} {
				if strings.Contains(msg, forbidden) {
					t.Errorf("%s %s still contains %q: %q", lang, key, forbidden, msg)
				}
			}
		}
	}
}

func TestProcessCanBypass(t *testing.T) {
	argv := map[int][]string{
		10: {"claude", "--dangerously-skip-permissions"},
		11: {"claude", "--allow-dangerously-skip-permissions"},
		12: {"claude", "--permission-mode", proto.ModeBypass},
		13: {"claude", "--", "--dangerously-skip-permissions"},
		14: {"claude", "--resume", "s"},
	}
	read := func(pid int) ([]string, error) {
		if a, ok := argv[pid]; ok {
			return a, nil
		}
		return nil, errors.New("no such process")
	}
	for pid, want := range map[int]bool{0: false, -1: false, 10: true, 11: true, 12: true, 13: false, 14: false, 99: false} {
		if got := ProcessCanBypass(pid, read); got != want {
			t.Errorf("ProcessCanBypass(%d) = %v, want %v", pid, got, want)
		}
	}
	if ProcessCanBypass(10, nil) {
		t.Error("ProcessCanBypass with nil reader returned true")
	}
}

func TestEffortPickerShown(t *testing.T) {
	active := effortSlider330Migrated("  ←/→ to adjust · s to use this session only · Enter to save · Esc to cancel")
	for name, tc := range map[string]struct {
		screen string
		want   bool
	}{
		"active 2.1.330 slider":     {active, true},
		"active with trailing rule": {active + "────────────────────────\n", true},
		"scrollback under new box":  {active + "\n❯ \n", false},
		"missing Effort heading":    {"  Volume\n  ←/→ to adjust · Esc to cancel\n", false},
		"missing cancel hint":       {"  Effort\n  ←/→ to adjust · Enter to confirm\n", false},
		"plain idle prompt":         {"────────────\n❯ \n────────────\n? for shortcuts\n", false},
	} {
		if got := EffortPickerShown(tc.screen); got != tc.want {
			t.Errorf("%s: EffortPickerShown = %v, want %v", name, got, tc.want)
		}
	}
}

type fakeStoppedPort struct {
	validID         bool
	assistant       bool
	runtimeAssist   bool
	guest           bool
	outsideClaude   bool
	externalCodex   bool
	hasCodexPath    bool
	hasTraexPath    bool
	runtimeKnown    bool
	switchErr       error
	stateAvail      bool
	hasState        bool
	state           StoppedState
	launcherOK      bool
	transcriptPath  string
	transcriptCwd   string
	sessionCwd      string
	resolveModel    func(launcher, model string) (string, error)
	prevMode        string
	prevEffort      string
	pickedModel     string
	nowNano         int64
	updatedPatch    *StoppedSettingsPatch
	createdExternal bool
	createdCwd      string
	clearedModel    bool
	notedModel      string
	followedMode    string
	notified        int
}

func (f *fakeStoppedPort) ValidID(string) bool                    { return f.validID }
func (f *fakeStoppedPort) IsAssistantSession(string) bool         { return f.assistant }
func (f *fakeStoppedPort) IsRuntimeAssistant(string) bool         { return f.runtimeAssist }
func (f *fakeStoppedPort) IsGuest(string) bool                    { return f.guest }
func (f *fakeStoppedPort) OutsideClaude(string) bool              { return f.outsideClaude }
func (f *fakeStoppedPort) ExternalCodex(string) bool              { return f.externalCodex }
func (f *fakeStoppedPort) HasCodexPath(string) bool               { return f.hasCodexPath }
func (f *fakeStoppedPort) HasTraexPath(string) bool               { return f.hasTraexPath }
func (f *fakeStoppedPort) RuntimeBelongsOrKnown(string) bool      { return f.runtimeKnown }
func (f *fakeStoppedPort) SwitchingRefusal(string) error          { return f.switchErr }
func (f *fakeStoppedPort) StateAvailable() bool                   { return f.stateAvail }
func (f *fakeStoppedPort) AwaitStateLoaded(context.Context) error { return nil }
func (f *fakeStoppedPort) StateGet(string) (StoppedState, bool)   { return f.state, f.hasState }
func (f *fakeStoppedPort) StoppedLauncherOK(string) bool          { return f.launcherOK }
func (f *fakeStoppedPort) TranscriptPath(string) string           { return f.transcriptPath }
func (f *fakeStoppedPort) TranscriptCwd(string) string            { return f.transcriptCwd }
func (f *fakeStoppedPort) SessionCwd(string) string               { return f.sessionCwd }
func (f *fakeStoppedPort) ValidateModes(mode, effort string) error {
	return ValidateModeEffort(mode, effort)
}
func (f *fakeStoppedPort) ModelCommand(string) error        { return nil }
func (f *fakeStoppedPort) IsDefaultAlias(model string) bool { return model == "default" }
func (f *fakeStoppedPort) ResolveModel(_ context.Context, launcher, model string) (string, error) {
	if f.resolveModel != nil {
		return f.resolveModel(launcher, model)
	}
	return model, nil
}
func (f *fakeStoppedPort) ModesOf(string) (string, string) { return f.prevMode, f.prevEffort }
func (f *fakeStoppedPort) PickedModel(string) string       { return f.pickedModel }
func (f *fakeStoppedPort) NowNano() int64                  { return f.nowNano }
func (f *fakeStoppedPort) UpdateExisting(_ string, patch StoppedSettingsPatch) bool {
	p := patch
	f.updatedPatch = &p
	return true
}
func (f *fakeStoppedPort) CreateExternal(_ string, cwd string, patch StoppedSettingsPatch) {
	p := patch
	f.createdExternal = true
	f.createdCwd = cwd
	f.updatedPatch = &p
}
func (f *fakeStoppedPort) SetRestartCleared(string)         {}
func (f *fakeStoppedPort) NoteModes(string, string, string) {}
func (f *fakeStoppedPort) ClearMemoryModel(string)          { f.clearedModel = true }
func (f *fakeStoppedPort) NoteModel(_ string, m string)     { f.notedModel = m }
func (f *fakeStoppedPort) FollowResumeMode(_ string, m string) {
	f.followedMode = m
}
func (f *fakeStoppedPort) ForgetOfflineScan()  {}
func (f *fakeStoppedPort) NotifySessions()     { f.notified++ }
func (f *fakeStoppedPort) Logf(string, ...any) {}

func TestIsClaudeResumeRecordAndSaveStoppedSettings(t *testing.T) {
	if !IsClaudeResumeRecord(true, "w1:p1", "claude", "claude", false) {
		t.Fatal("explicit pane+claude launcher should be a resume record")
	}
	if !IsClaudeResumeRecord(true, "", "", "", true) {
		t.Fatal("explicit external resume with empty launcher should be a resume record")
	}
	if IsClaudeResumeRecord(false, "w1:p1", "claude", "claude", false) {
		t.Fatal("non-explicit record must not count as resume record")
	}
	if IsClaudeResumeRecord(true, "w1:p1", "codex", "codex", false) {
		t.Fatal("codex launcher must not count as claude resume record")
	}

	t.Run("updates existing stopped session and resolves default alias to empty model", func(t *testing.T) {
		p := &fakeStoppedPort{
			validID:    true,
			stateAvail: true,
			hasState:   true,
			state:      NewStoppedState("claude", "claude-opus-4-6"),
			launcherOK: true,
			prevMode:   "default",
			nowNano:    42,
		}
		saved, changed, err := SaveStoppedSettings(context.Background(), p, "sid-a", "default", proto.ModeBypass, "high")
		if err != nil || !saved || !changed {
			t.Fatalf("SaveStoppedSettings = (%v, %v, %v), want (true, true, nil)", saved, changed, err)
		}
		if p.updatedPatch == nil || p.updatedPatch.Mode() != proto.ModeBypass || p.updatedPatch.Effort() != "high" || p.updatedPatch.Model() != "" || !p.clearedModel {
			t.Fatalf("unexpected patch=%+v clearedModel=%v", p.updatedPatch, p.clearedModel)
		}
		if p.followedMode != proto.ModeBypass || p.notified != 1 {
			t.Fatalf("followedMode=%q notified=%d", p.followedMode, p.notified)
		}
	})

	t.Run("unresolved managed model returns error without mutating state", func(t *testing.T) {
		p := &fakeStoppedPort{
			validID:    true,
			stateAvail: true,
			hasState:   true,
			state:      NewStoppedState("gw", "route/prev"),
			launcherOK: true,
			resolveModel: func(string, string) (string, error) {
				return "", &rpc.Error{Code: "assistant_model_unresolved", Message: "unmapped"}
			},
		}
		saved, changed, err := SaveStoppedSettings(context.Background(), p, "sid-a", "opus", "", "")
		if err == nil || saved || changed || p.updatedPatch != nil {
			t.Fatalf("expected unresolved refusal without update, got saved=%v changed=%v err=%v patch=%+v", saved, changed, err, p.updatedPatch)
		}
	})

	t.Run("creates external record from transcript when no persisted state exists", func(t *testing.T) {
		p := &fakeStoppedPort{
			validID:        true,
			stateAvail:     true,
			transcriptPath: "/tmp/t.jsonl",
			transcriptCwd:  "/work/ext",
			nowNano:        99,
		}
		saved, changed, err := SaveStoppedSettings(context.Background(), p, "sid-a", "", proto.ModeBypass, "high")
		if err != nil || !saved || !changed || !p.createdExternal || p.createdCwd != "/work/ext" {
			t.Fatalf("external save = (%v, %v, %v) created=%v cwd=%q", saved, changed, err, p.createdExternal, p.createdCwd)
		}
	})

	t.Run("rejects unknown session without state or transcript", func(t *testing.T) {
		p := &fakeStoppedPort{validID: true, stateAvail: true}
		saved, changed, err := SaveStoppedSettings(context.Background(), p, "sid-b", "", proto.ModeBypass, "")
		if err != nil || saved || changed {
			t.Fatalf("unknown session = (%v, %v, %v), want (false, false, nil)", saved, changed, err)
		}
	})
}

type bypassUpdateFake struct {
	liveModeUpdateFake
	canBypass      bool
	procKnown      bool
	restartErr     error
	queueErr       error
	paneStopped    bool
	saveStoppedOK  bool
	saveStoppedChg bool
	tuiCalls       int
}

func (f *bypassUpdateFake) CanBypassKnown(context.Context, string) (bool, bool) {
	return f.canBypass, f.procKnown
}
func (f *bypassUpdateFake) Restartable(context.Context, string) error { return f.restartErr }
func (f *bypassUpdateFake) QueueModeRestart(context.Context, string, string) error {
	return f.queueErr
}
func (f *bypassUpdateFake) IsRestartProcessUnknown(err error) bool {
	return err != nil && err == f.queueErr
}
func (f *bypassUpdateFake) PaneProcessStopped(context.Context, string, string) bool {
	return f.paneStopped
}
func (f *bypassUpdateFake) SaveStopped(context.Context, string, string, string, string) (bool, bool, error) {
	return f.saveStoppedOK, f.saveStoppedChg, nil
}
func (f *bypassUpdateFake) Refuse(code, message string, data json.RawMessage) error {
	return &rpc.Error{Code: code, Message: message, Data: data}
}
func (f *bypassUpdateFake) TuiSetMode(context.Context, string, string, string) (bool, error) {
	f.tuiCalls++
	return true, nil
}

func TestUpdateModesBypassNonRestartableAndStoppedFallback(t *testing.T) {
	t.Run("known non-restartable process returns 409 modes_bypass_unavailable without shift+tab", func(t *testing.T) {
		f := &bypassUpdateFake{
			canBypass:  false,
			procKnown:  true,
			restartErr: errors.New("unknown launcher"),
		}
		err := UpdateModes(context.Background(), "sid-a", proto.ModeBypass, "", nil, nil, nil, nil, f)
		status, code := httpStatusForRPC(err)
		if status != http.StatusConflict || code != proto.CodeModesBypassUnavailable {
			t.Fatalf("status=%d code=%q err=%v, want 409 %s", status, code, err, proto.CodeModesBypassUnavailable)
		}
		if f.tuiCalls != 0 {
			t.Fatalf("expected 0 TuiSetMode calls, got %d", f.tuiCalls)
		}
	})

	t.Run("unknown restart process on stopped pane falls back to SaveStopped resume", func(t *testing.T) {
		f := &bypassUpdateFake{
			canBypass:      false,
			procKnown:      false,
			queueErr:       errors.New("process unknown"),
			paneStopped:    true,
			saveStoppedOK:  true,
			saveStoppedChg: true,
		}
		var changed bool
		var applied string
		err := UpdateModes(context.Background(), "sid-a", proto.ModeBypass, "high", nil, &changed, &applied, nil, f)
		if err != nil {
			t.Fatalf("UpdateModes fallback error: %v", err)
		}
		if applied != "resume" || !changed {
			t.Fatalf("applied=%q changed=%v, want resume/true", applied, changed)
		}
	})
}
