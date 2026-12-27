package schedule

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The rules around the late state write (#42882), each driven through the real watcher: who is still refused, what
// happens to state staged before the watch ended, how the run settles afterwards, and that no draft stays behind.

// timeOut lets the run's watch end at its first deadline with the run still working.
func (r *lateRun) timeOut() {
	r.t.Helper()
	r.start()
	r.host.setItems(r.prompt, proto.Item{ID: "tool", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, Text: "Bash"})
	advance(RunWatchTimeout + time.Minute)
	r.watchEnded(RunFailed)
}

func (r *lateRun) setFrom(machine, session, text string) (string, error) {
	return r.c.ToolScheduleStateSet(context.Background(), machine, session, stateSetArgs(r.key, text))
}

// ownerEdit saves text as the task's state the way an edit in the app does: the next revision, by someone else.
func (r *lateRun) ownerEdit(text string) {
	r.t.Helper()
	r.editTask(func(task *Task) { task.StateNote = NextTaskState(task.StateNote, text, time.Now()) })
}

// editTask saves a change to the task the way an edit in the app does.
func (r *lateRun) editTask(change func(*Task)) {
	r.t.Helper()
	sc, err := r.c.LockedSchedule(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	tasks := slices.Clone(sc.Tasks)
	change(&tasks[0])
	err = r.c.SaveLocked(sc, tasks)
	sc.Mu.Unlock()
	if err != nil {
		r.t.Fatal(err)
	}
}

func TestLateStateStillRefused(t *testing.T) {
	const closed = "no longer accepting state, so the state was not saved"
	for name, tc := range map[string]struct {
		arrange          func(r *lateRun)
		machine, session string
		want             string // in the refusal
		stored           string // the state the store must still hold, at revision
		rev              uint64
	}{
		"a newer run of the task was sent, its prompt still queued": {
			arrange: func(r *lateRun) {
				now := time.Now().UTC()
				r.c.RecordRun(ScheduleRun{ID: "run_newer", Kind: r.task.Kind(), RefID: r.task.ID, Title: r.task.Title, Due: now,
					At: now, Of: now, Status: RunOK, Phase: assistantwire.ScheduleAccepted, MachineID: "mac", SessionID: lateChat})
			},
			want: closed, stored: "cursor-0", rev: 1,
		},
		"a newer scheduled prompt is in the conversation": {
			arrange: func(r *lateRun) {
				newer := r.task
				newer.promptRunID = "run_newer"
				prompt := settlementPrompt(newer, strings.Repeat("b", 32), time.Now().UTC())
				prompt.ID, prompt.Seq = "u-newer", 5
				r.host.setItems(r.prompt, proto.Item{ID: "a", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Still working."}, prompt)
			},
			want: "must come from the current scheduled turn", stored: "cursor-0", rev: 1,
		},
		"the hub confirmed the run succeeded": {
			arrange: func(r *lateRun) {
				rec := r.record()
				rec.Phase = assistantwire.ScheduleSucceeded
				r.c.UpdateRun(rec, RunOK, "", true)
			},
			want: closed, stored: "cursor-0", rev: 1,
		},
		"the hub confirmed the run failed": {
			arrange: func(r *lateRun) {
				rec := r.record()
				rec.Phase = assistantwire.ScheduleFailed
				r.c.UpdateRun(rec, RunFailed, "the model service refused the request", true)
			},
			want: closed, stored: "cursor-0", rev: 1,
		},
		"the owner changed the state after the run started": {
			arrange: func(r *lateRun) { r.ownerEdit("owner's cursor") },
			want:    "saved state changed after the run started, so the state was not saved", stored: "owner's cursor", rev: 2,
		},
		"another conversation holds the key":     {session: "chat-other", want: closed, stored: "cursor-0", rev: 1},
		"another computer holds the key":         {machine: "other-mac", want: closed, stored: "cursor-0", rev: 1},
		"more than a day after the run was sent": {arrange: func(*lateRun) { advance(24 * time.Hour) }, want: closed, stored: "cursor-0", rev: 1},
		"the task no longer runs in the run's conversation": {
			arrange: func(r *lateRun) { r.editTask(func(task *Task) { task.LastSessionID = "chat-next" }) },
			want:    closed, stored: "cursor-0", rev: 1,
		},
		"the task was made one-off": {
			arrange: func(r *lateRun) { r.editTask(func(task *Task) { task.Repeat = RepeatOnce }) },
			want:    closed, stored: "cursor-0", rev: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			lateBubble(t, func(t *testing.T, ctx context.Context) {
				r := newLateRun(t, ctx, time.Now().UTC())
				r.timeOut()
				if tc.arrange != nil {
					tc.arrange(r)
				}
				machine, session := "mac", lateChat
				if tc.machine != "" {
					machine = tc.machine
				}
				if tc.session != "" {
					session = tc.session
				}
				result, err := r.setFrom(machine, session, "cursor-refused")
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("the write was not refused as %q: %q, %v", tc.want, result, err)
				}
				if note := r.stored(); note.Text != tc.stored || note.Revision != tc.rev {
					t.Fatalf("a refused write changed the stored state: %+v, want %q at revision %d", note, tc.stored, tc.rev)
				}
			})
		})
	}
}

// A skipped occurrence sends no prompt, so it does not take the run's place: a daily task whose run is still going
// records one of these every time it comes due.
func TestLateStateSurvivesSkippedOccurrence(t *testing.T) {
	lateBubble(t, func(t *testing.T, ctx context.Context) {
		r := newLateRun(t, ctx, time.Now().UTC())
		r.timeOut()
		now := time.Now().UTC()
		r.c.RecordRun(ScheduleRun{ID: "run_skipped", Kind: r.task.Kind(), RefID: r.task.ID, Title: r.task.Title, Due: now,
			At: now, Of: now, Status: RunSkipped, BusySkipped: true, Error: "the last run is still going"})
		r.mustSaveLate("cursor-after-skip")
	})
}

// The same run may replace the state it saved itself, and the hub then settles the run from its turn end: the state
// is saved, so the run can be recorded as succeeded.
func TestLateStateSettlesRunAtTurnEnd(t *testing.T) {
	lateBubble(t, func(t *testing.T, ctx context.Context) {
		r := newLateRun(t, ctx, time.Now().UTC())
		r.start()
		advance(time.Minute)
		ask := proto.Item{ID: "ask", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Which of the two releases should I check?"}
		r.host.setItems(r.prompt, ask)
		r.setSession(func(s *proto.Session) {
			s.Status, s.State, s.AwaitsReply, s.Rev = proto.StatusBlocked, proto.StateNeedsYou, true, s.Rev+1
		})
		advance(5 * time.Minute)
		r.watchEnded(RunOK)
		r.setSession(func(s *proto.Session) {
			s.Status, s.State, s.AwaitsReply, s.Rev = proto.StatusWorking, proto.StateWorking, false, s.Rev+1
		})
		r.mustSaveLate("cursor-first")
		if result, err := r.set(lateChat, "cursor-final"); err != nil || result != "State saved." {
			t.Fatalf("the run could not replace the state it saved itself: %q, %v", result, err)
		}
		if note := r.stored(); note.Text != "cursor-final" || note.Revision != 3 {
			t.Fatalf("stored state after the run's second write = %+v, want cursor-final at revision 3", note)
		}

		r.host.setItems(r.prompt, ask,
			proto.Item{ID: "answer", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "Both releases are healthy."},
			proto.Item{ID: "end", Seq: 4, Kind: TurnDurationKind, TS: time.Now()})
		r.setSession(func(s *proto.Session) { s.Status, s.State, s.Rev = proto.StatusDone, proto.StateIdle, s.Rev+1 })
		r.c.ReconcileRun(ctx, "mac", lateChat)
		if got := r.record(); got.Phase != assistantwire.ScheduleSucceeded || got.Status != RunOK {
			t.Fatalf("the run after its turn ended = phase %q status %q, want succeeded: its state is saved", got.Phase, got.Status)
		}
		if _, err := r.set(lateChat, "cursor-too-late"); err == nil || !strings.Contains(err.Error(), "not saved") {
			t.Fatalf("a confirmed run still wrote state: %v", err)
		}
		if note := r.stored(); note.Text != "cursor-final" || note.Revision != 3 {
			t.Fatalf("stored state after the run was confirmed = %+v, want cursor-final at revision 3", note)
		}
	})
}

// State the run staged while it was watched: a watch that ends without a verdict saves it, since the tool already
// answered that it was staged and nothing later is certain to save it. A run the hub saw fail or stop keeps to the
// old rule and saves nothing.
func TestStagedStateWhenTheWatchEnds(t *testing.T) {
	stage := func(r *lateRun) {
		r.t.Helper()
		result, err := r.set(lateChat, "cursor-staged")
		if err != nil || !strings.Contains(result, "not yet saved") {
			r.t.Fatalf("a watched run did not stage its state: %q, %v", result, err)
		}
		if note := r.stored(); note.Text != "cursor-0" || note.Revision != 1 {
			r.t.Fatalf("staging wrote the state before the run was confirmed: %+v", note)
		}
	}
	t.Run("watch timeout saves it", func(t *testing.T) {
		lateBubble(t, func(t *testing.T, ctx context.Context) {
			r := newLateRun(t, ctx, time.Now().UTC())
			r.start()
			r.host.setItems(r.prompt, proto.Item{ID: "tool", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, Text: "Bash"})
			advance(10 * time.Minute)
			stage(r)
			advance(RunWatchTimeout)
			if got := r.record(); got.Phase != assistantwire.ScheduleUnconfirmed || r.drafts() != 0 {
				t.Fatalf("the watch did not end unconfirmed without drafts: phase %q, %d drafts", got.Phase, r.drafts())
			}
			if note := r.stored(); note.Text != "cursor-staged" || note.Revision != 2 {
				t.Fatalf("stored state after the watch timed out = %+v, want the staged cursor at revision 2", note)
			}
		})
	})
	t.Run("a wait for the owner saves it", func(t *testing.T) {
		lateBubble(t, func(t *testing.T, ctx context.Context) {
			r := newLateRun(t, ctx, time.Now().UTC())
			r.start()
			advance(time.Minute)
			stage(r)
			r.host.setItems(r.prompt, proto.Item{ID: "ask", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Should I also open an issue?"})
			r.setSession(func(s *proto.Session) {
				s.Status, s.State, s.AwaitsReply, s.Rev = proto.StatusBlocked, proto.StateNeedsYou, true, s.Rev+1
			})
			advance(5 * time.Minute)
			if got := r.record(); got.Phase != assistantwire.ScheduleUnconfirmed || r.drafts() != 0 {
				t.Fatalf("the watch did not end unconfirmed without drafts: phase %q, %d drafts", got.Phase, r.drafts())
			}
			if note := r.stored(); note.Text != "cursor-staged" || note.Revision != 2 {
				t.Fatalf("stored state after the run waited for the owner = %+v, want the staged cursor at revision 2", note)
			}
		})
	})
	t.Run("a failed turn drops it", func(t *testing.T) {
		lateBubble(t, func(t *testing.T, ctx context.Context) {
			r := newLateRun(t, ctx, time.Now().UTC())
			r.run.Retried = true // no second attempt: this test is about the first one's draft
			r.start()
			advance(time.Minute)
			stage(r)
			r.setSession(func(s *proto.Session) {
				s.Status, s.State, s.TurnError, s.Rev = proto.StatusDone, proto.StateIdle, "the selected model does not exist", s.Rev+1
			})
			advance(5 * time.Minute)
			if got := r.record(); got.Phase != assistantwire.ScheduleFailed || r.drafts() != 0 {
				t.Fatalf("the failed turn did not end the run failed without drafts: phase %q, %d drafts", got.Phase, r.drafts())
			}
			if note := r.stored(); note.Text != "cursor-0" || note.Revision != 1 {
				t.Fatalf("a failed run saved its staged state: %+v", note)
			}
			if _, err := r.set(lateChat, "cursor-after-failure"); err == nil || !strings.Contains(err.Error(), "not saved") {
				t.Fatalf("a run the hub confirmed failed still wrote state: %v", err)
			}
		})
	})
	t.Run("an interrupted turn drops it, and the resumed run may write again", func(t *testing.T) {
		lateBubble(t, func(t *testing.T, ctx context.Context) {
			r := newLateRun(t, ctx, time.Now().UTC())
			r.start()
			advance(time.Minute)
			stage(r)
			r.setSession(func(s *proto.Session) { s.Status, s.State, s.Rev = proto.StatusInterrupted, proto.StateIdle, s.Rev+1 })
			advance(5 * time.Minute)
			if got := r.record(); got.Phase != assistantwire.ScheduleUnconfirmed || r.drafts() != 0 {
				t.Fatalf("the interrupted run did not end unconfirmed without drafts: phase %q, %d drafts", got.Phase, r.drafts())
			}
			if note := r.stored(); note.Text != "cursor-0" || note.Revision != 1 {
				t.Fatalf("an interrupted run saved its staged state: %+v", note)
			}
			r.setSession(func(s *proto.Session) { s.Status, s.State, s.Rev = proto.StatusWorking, proto.StateWorking, s.Rev+1 })
			r.mustSaveLate("cursor-resumed")
		})
	})
}

// A run that was in flight when the hub was upgraded has a record written before the claim existed. Recovery takes
// the claim from the stored dispatch record, so the run is still recognized.
func TestLateStateSavedAfterRestartWithRecordFromOlderHub(t *testing.T) {
	lateBubble(t, func(t *testing.T, ctx context.Context) {
		first, stop := context.WithCancel(ctx)
		r := newLateRun(t, first, time.Now().UTC())
		r.start()
		r.host.setItems(r.prompt, proto.Item{ID: "tool", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, Text: "Bash"})
		watch := NewScheduledDispatchWait(r.task, r.run.At, r.run.At, r.run.At)
		watch.Claim = "interrupted"
		watch.Dispatch.SetWatching(r.record(), r.machine.Name, r.run.ID, false, r.key, r.task.StateNote.Rev())
		if err := r.c.PersistScheduledDispatches(ctx, []DelayedWait{watch}); err != nil {
			t.Fatal(err)
		}
		advance(time.Minute)
		stop()
		synctest.Wait()
		var runs []ScheduleRun
		if ok, err := r.host.Store().Setting(ctx, RunsKey, &runs); err != nil || !ok || len(runs) != 1 || !runs[0].StateClaim.Bound {
			t.Fatalf("stored runs before the upgrade = %+v (found=%t, err=%v), want the run with its claim", runs, ok, err)
		}
		runs[0].StateClaim = runStateClaim{} // as the older hub wrote it
		if err := r.host.Store().PutSetting(ctx, RunsKey, runs); err != nil {
			t.Fatal(err)
		}

		advance(runWatchCap + 10*time.Minute)
		r.host.runCtxMu.Lock()
		r.host.runCtx = ctx
		r.host.runCtxMu.Unlock()
		r.c = NewWithFeatures(r.host, nil, nil, r.host.PushRoutine)
		if !r.c.RestoreDelayedWaits(ctx) {
			t.Fatal("the restarted hub did not recover the stored watch")
		}
		synctest.Wait()
		r.watchEnded(RunFailed)
		r.mustSaveLate("cursor-upgraded")
	})
}

// A write that races the watcher's commit is never lost. Before the commit closes the draft the write is staged and
// the commit saves it; after it, the write finds no draft and saves itself as the run's own next revision.
func TestLateStateWriteRacingTheCommit(t *testing.T) {
	at := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	type raced struct {
		c    *Component
		host *transientTestHost
		task Task
		run  ScheduleRun
		key  string
	}
	arrange := func(t *testing.T) raced {
		t.Helper()
		c, host, _ := newTransientHarness(t, "patrol", context.Background())
		task := Task{ID: "patrol", Title: "Patrol", Prompt: "Report only new issues.", Repeat: RepeatInterval, EveryMinutes: 60,
			Enabled: true, MachineID: "mac", SessionID: lateChat, LastSessionID: lateChat}
		c.sched.Tasks = []Task{task}
		run := ScheduleRun{ID: "run_race", Kind: task.Kind(), RefID: task.ID, Title: task.Title, Due: at, At: at, Of: at,
			Status: RunOK, Phase: assistantwire.ScheduleAccepted, MachineID: "mac", SessionID: lateChat,
			StateClaim: runStateClaim{Bound: true}}
		c.sched.now = func() time.Time { return at.Add(time.Minute) }
		c.RecordRun(run)
		task.promptRunID = run.ID
		task.StateRunKey = c.OpenTaskStateDraftFor(task.ID, run.ID)
		host.setItems(settlementPrompt(task, task.StateRunKey, at))
		if result, err := c.ToolScheduleStateSet(context.Background(), "mac", lateChat, stateSetArgs(task.StateRunKey, "first")); err != nil || !strings.Contains(result, "not yet saved") {
			t.Fatalf("the watched run did not stage its first state: %q, %v", result, err)
		}
		return raced{c: c, host: host, task: task, run: run, key: task.StateRunKey}
	}
	write := func(r raced) (string, error) {
		return r.c.ToolScheduleStateSet(context.Background(), "mac", lateChat, stateSetArgs(r.key, "second"))
	}
	settled := func(t *testing.T, r raced, answer string, toolErr, commitErr error, wantRev uint64) {
		t.Helper()
		if commitErr != nil || toolErr != nil {
			t.Fatalf("commit error %v, tool error %v (answer %q): neither may fail", commitErr, toolErr, answer)
		}
		var tasks []Task
		if ok, err := r.host.Store().Setting(context.Background(), TasksKey, &tasks); err != nil || !ok || len(tasks) != 1 || tasks[0].StateNote == nil {
			t.Fatalf("stored tasks = %+v (found=%t, err=%v)", tasks, ok, err)
		}
		note := tasks[0].StateNote
		if note.Text != "second" || (wantRev != 0 && note.Revision != wantRev) || note.Revision < 1 || note.Revision > 2 {
			t.Fatalf("the tool answered %q but the store holds %+v, want the second write", answer, note)
		}
		if staged := strings.Contains(answer, "not yet saved"); staged != (note.Revision == 1) {
			t.Fatalf("the tool answered %q for a write stored at revision %d", answer, note.Revision)
		}
		r.c.sched.Mu.Lock()
		drafts := len(r.c.sched.StateDrafts)
		r.c.sched.Mu.Unlock()
		if drafts != 0 {
			t.Fatalf("%d drafts stayed open after the commit", drafts)
		}
	}
	t.Run("the write comes first", func(t *testing.T) {
		r := arrange(t)
		answer, toolErr := write(r)
		settled(t, r, answer, toolErr, r.c.FinishTaskState(context.Background(), r.task, r.run), 1)
	})
	t.Run("the commit comes first", func(t *testing.T) {
		r := arrange(t)
		commitErr := r.c.FinishTaskState(context.Background(), r.task, r.run)
		answer, toolErr := write(r)
		settled(t, r, answer, toolErr, commitErr, 2)
	})
	t.Run("both at once", func(t *testing.T) {
		for range 200 {
			r := arrange(t)
			var (
				wg                sync.WaitGroup
				answer            string
				toolErr, commitEr error
			)
			start := make(chan struct{})
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				commitEr = r.c.FinishTaskState(context.Background(), r.task, r.run)
			}()
			go func() {
				defer wg.Done()
				<-start
				answer, toolErr = write(r)
			}()
			close(start)
			wg.Wait()
			settled(t, r, answer, toolErr, commitEr, 0)
		}
	})
}

// Drafts are bounded by the runs under watch: a draft's bound follows its watch, and one a watcher never closed is
// dropped when the next run opens its own.
func TestTaskStateDraftBounds(t *testing.T) {
	c, _, _ := newTransientHarness(t, "patrol", context.Background())
	now := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	c.sched.now = func() time.Time { return now }
	bound := func(key string) (time.Time, bool) {
		c.sched.Mu.Lock()
		defer c.sched.Mu.Unlock()
		draft, ok := c.sched.StateDrafts[key]
		return draft.deadline, ok
	}
	lost := c.OpenTaskStateDraftFor("patrol", "run_lost")
	if deadline, _ := bound(lost); !deadline.Equal(now.Add(runWatchCap)) {
		t.Fatalf("a new draft's bound = %v, want the watch cap from now", deadline)
	}
	now = now.Add(10 * time.Minute) // the run starts ten minutes after its draft was opened
	capAt := c.runWatchCapAt(now, now)
	c.holdTaskStateDraft(lost, capAt)
	if deadline, _ := bound(lost); !deadline.Equal(capAt) {
		t.Fatalf("the draft's bound under its watch = %v, want the watch's cap %v", deadline, capAt)
	}
	c.holdTaskStateDraft(lost, capAt.Add(-time.Hour))
	if deadline, _ := bound(lost); !deadline.Equal(capAt) {
		t.Fatalf("an earlier cap shortened the draft's bound to %v", deadline)
	}

	now = capAt.Add(taskStateDraftLeak - time.Second)
	second := c.OpenTaskStateDraftFor("patrol", "run_second")
	if _, ok := bound(lost); !ok {
		t.Fatal("a draft was dropped while its watcher may still be closing it")
	}
	now = now.Add(time.Second)
	third := c.OpenTaskStateDraftFor("patrol", "run_third")
	if _, ok := bound(lost); ok {
		t.Fatal("a draft no watcher closed stayed open past its bound")
	}
	for _, key := range []string{second, third} {
		if _, ok := bound(key); !ok {
			t.Fatal("opening a draft dropped one that is still within its bound")
		}
	}
}
