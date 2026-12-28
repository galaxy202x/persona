package testkit

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// ModelQueue connects one Claude terminal and its node. Typed includes raw keys
// as well as submitted text; a permission or model dialog must see neither.
type ModelQueue struct {
	SessionID         string
	ListPicker        string
	Screen            func(*testing.T, string) string
	SetScreens        func(string, string)
	SetStatus         func(string)
	Typed             func() []string
	OnPrompt          func(func(string))
	OnKeys            func(func([]string))
	Request           func(map[string]any) (map[string]any, error)
	Queue             func(model, effort string) map[string]any
	Pending           func(want string) ModelPick
	Queued            func() *ModelPick
	PickLauncher      func()
	LauncherPending   func() bool
	Recorded          func() bool
	ForgetProcess     func()
	TrackProcess      func(int)
	NoteModel         func(string)
	NoteModes         func(string, string)
	SetModes          func(string, string) error
	Tell              func(string) error
	Row               func() ClaudeModeRow
	Rest              func(string)
	DrainWrites       func()
	RetryDelay        func() time.Duration
	Apply             func() error
	PickedModel       func() string
	Permission        func() string
	ReadLive          func() // one look at a watched, working Agent's status line
	PermissionFailed  func() bool
	PendingPermission func() string
	RestartMode       func() string
	PendingEffort     func() string
	MakeReadonly      func()
	Code              func(error) string
	ModesTUIFailed    string
}

// ModelPick is the subset of a queued pick these scenarios inspect.
type ModelPick struct {
	Effort             string
	PID                int
	ConfirmationOffset *int64
}

// ClaudeModeRow captures applied and pending values from the same list read.
type ClaudeModeRow struct {
	Model, Effort, PermissionMode string
	PendingPermission             string
	PermissionFailed              bool
	PendingModel                  *ModelPick
	PendingEffort                 *string
}

type ModelQueueFixture func(t *testing.T, status string, record bool) ModelQueue

// ModelConfirmation renders a reply only after the terminal receives /model.
func ModelConfirmation(t *testing.T, screen func(*testing.T, string) string, setScreens func(string, string), output string) func(string) {
	t.Helper()
	empty := screen(t, "claude-2.1.312-empty-162.txt")
	ansi := screen(t, "claude-2.1.312-empty-162.ansi")
	return func(cmd string) {
		if strings.HasPrefix(cmd, "/model ") {
			setScreens(empty+"\n❯ "+cmd+"\n  ⎿  "+output+"\n", ansi)
		}
	}
}

func (d ModelQueue) confirmOpus(t *testing.T) func(string) {
	t.Helper()
	confirm := ModelConfirmation(t, d.Screen, d.SetScreens, "Set model to Opus")
	d.OnPrompt(confirm)
	return confirm
}

func CheckQueuedModelForUnrecordedSession(t *testing.T, fixture ModelQueueFixture) {
	d := fixture(t, "working", false)
	d.PickLauncher()
	d.Queue("opus", "")
	d.Pending("opus")
	if d.Recorded() || d.LauncherPending() {
		t.Fatal("queuing an outside start should only replace its in-memory pick")
	}
	d.PickLauncher()
	if d.Queued() != nil {
		t.Fatal("launcher pick did not clear the in-memory model")
	}
}

func CheckQueuedModelWithoutAProcessID(t *testing.T, fixture ModelQueueFixture) {
	d := fixture(t, "working", false)
	d.ForgetProcess()
	d.confirmOpus(t)
	if got := d.Queue("opus", ""); got["queued"] != true {
		t.Fatalf("queue reply = %v", got)
	}
	if q := d.Pending("opus"); q.PID != 0 {
		t.Fatalf("unexpected process ID %d", q.PID)
	}
	d.SetStatus("interrupted")
	d.Row()
	d.DrainWrites()
	if got := d.Typed(); !slices.Equal(got, []string{"/model opus"}) || d.Queued() != nil {
		t.Fatalf("prompts = %v, pending = %+v", got, d.Queued())
	}
}

func CheckQueuedModelAppliesEffortAfterModel(t *testing.T, fixture ModelQueueFixture) {
	d := fixture(t, "working", true)
	d.confirmOpus(t)
	empty := d.Screen(t, "claude-2.1.312-empty-162.txt")
	ansi := d.Screen(t, "claude-2.1.312-empty-162.ansi")
	d.OnKeys(func(keys []string) {
		switch {
		case slices.Equal(keys, []string{"enter"}):
			d.SetScreens(d.ListPicker, ansi)
		case slices.Equal(keys, []string{"s"}):
			d.SetScreens(empty+"\n  ⎿  Set effort level to high (this session only)\n", ansi)
		}
	})
	d.Queue("opus", "high")
	d.SetStatus("idle")
	d.Row()
	d.DrainWrites()
	row := d.Row()
	if row.PendingModel != nil || row.Model != "opus" || row.Effort != "high" {
		t.Fatalf("queued model = %+v, model = %q, effort = %q", row.PendingModel, row.Model, row.Effort)
	}
	if got := d.Typed(); len(got) < 2 || !slices.Equal(got[:2], []string{"/model opus", "/effort"}) {
		t.Fatalf("commands = %v", got)
	}
}

func CheckQueuedModelCancelWhileApplying(t *testing.T, fixture ModelQueueFixture) {
	d := fixture(t, "working", true)
	confirm := d.confirmOpus(t)
	entered, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	d.OnPrompt(func(text string) {
		confirm(text)
		if text == "/model opus" {
			close(entered)
			<-release
		}
	})
	d.Queue("opus", "")
	d.SetStatus("idle")
	d.Row()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("idle list did not start the model change")
	}
	if q := d.Queued(); q != nil {
		t.Fatalf("model was not claimed before typing: %+v", q)
	}
	type result struct {
		reply map[string]any
		err   error
	}
	cancelled := make(chan result, 1)
	go func() {
		reply, err := d.Request(map[string]any{"session_id": d.SessionID, "cancel_queued_model": true})
		cancelled <- result{reply, err}
	}()
	close(release)
	select {
	case got := <-cancelled:
		if got.err != nil || got.reply["applied"] != true {
			t.Fatalf("late cancel = %v, %v", got.reply, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not finish")
	}
	if got := d.Typed(); !reflect.DeepEqual(got, []string{"/model opus"}) {
		t.Fatalf("prompts = %v", got)
	}
}

func CheckQueuedModelBeforeTheFirstRestingMessage(t *testing.T, fixture ModelQueueFixture) {
	d := fixture(t, "working", true)
	d.confirmOpus(t)
	d.Queue("opus", "")
	if err := d.Tell("while working"); err != nil {
		t.Fatal(err)
	}
	d.Pending("opus")
	if got := d.Typed(); !reflect.DeepEqual(got, []string{"while working"}) {
		t.Fatalf("prompts while working = %v", got)
	}
	d.SetStatus("done")
	// No list refresh between the turn ending and the message arriving.
	if err := d.Tell("first resting message"); err != nil {
		t.Fatal(err)
	}
	want := []string{"while working", "/model opus", "first resting message"}
	if got := d.Typed(); !reflect.DeepEqual(got, want) || d.Queued() != nil {
		t.Fatalf("prompts = %v, want %v, pending = %+v", got, want, d.Queued())
	}
}

func CheckQueuedModelRetainsTransientFailures(t *testing.T, fixture ModelQueueFixture) {
	for _, reason := range []string{"draft", "dialog", "native queue", "working again"} {
		t.Run(reason, func(t *testing.T) {
			d := fixture(t, "working", true)
			d.Queue("opus", "")
			switch reason {
			case "draft", "dialog":
				name := "claude-2.1.312-typed-162"
				if reason == "dialog" {
					name = "claude-2.1.312-trust-162"
				}
				d.SetScreens(d.Screen(t, name+".txt"), d.Screen(t, name+".ansi"))
			case "native queue":
				d.SetScreens("  ⎿  Queued · ctrl+enter to send now\n",
					d.Screen(t, "claude-2.1.312-empty-162.ansi"))
			}
			if reason != "working again" {
				d.SetStatus("idle")
			}
			d.Rest("idle")
			d.DrainWrites()
			d.Pending("opus")
			if got := d.Typed(); len(got) != 0 {
				t.Fatalf("transient failure touched the terminal: %v", got)
			}
			if reason != "working again" {
				if d.RetryDelay() == 0 {
					t.Fatal("transient failure did not back off")
				}
			}
		})
	}
}

func CheckQueuedModelAppliesImmediatelyAtRest(t *testing.T, fixture ModelQueueFixture) {
	d := fixture(t, "idle", true)
	d.confirmOpus(t)
	if got := d.Queue("opus", ""); got["changed"] != true || got["queued"] != nil {
		t.Fatalf("idle reply = %v", got)
	}
	if got := d.Typed(); !reflect.DeepEqual(got, []string{"/model opus"}) || d.Queued() != nil {
		t.Fatalf("prompts = %v, pending = %+v", got, d.Queued())
	}
}
