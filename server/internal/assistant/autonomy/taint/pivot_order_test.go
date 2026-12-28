package taint

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestCaseFoldedContentTaintParamsPreserved(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	hop1 := proto.NewContentTaint(proto.TaintSourceInbox, "inbox-1", "lin-1", 1, false, now)
	hop2 := proto.NewContentTaint(proto.TaintSourceWeb, "web-2", "lin-1", 2, true, now.Add(time.Second))

	// AttachOwnerClearParam must not clear taint or set clear_content_taint when a case-variant key holds active taint.
	p1 := map[string]any{"Content_Taint": hop1, "CLEAR_CONTENT_TAINT": true, "text": "owner reply"}
	AttachOwnerClearParam(p1, "owner reply")
	if _, hasClear := p1[proto.ParamClearContentTaint]; hasClear {
		t.Fatalf("AttachOwnerClearParam set clear_content_taint despite active case-variant Content_Taint: %+v", p1)
	}
	if _, hasUpperClear := p1["CLEAR_CONTENT_TAINT"]; hasUpperClear {
		t.Fatalf("AttachOwnerClearParam left case-variant CLEAR_CONTENT_TAINT: %+v", p1)
	}
	if got, _ := p1[proto.ParamContentTaint].(*proto.ContentTaint); !got.Active() || got.SourceClass != proto.TaintSourceInbox {
		t.Fatalf("AttachOwnerClearParam dropped case-variant Content_Taint: %+v", p1)
	}

	// PutContentTaint must merge an existing case-variant taint instead of discarding it.
	p2 := map[string]any{"CONTENT_TAINT": hop1}
	PutContentTaint(p2, hop2)
	merged, _ := p2[proto.ParamContentTaint].(*proto.ContentTaint)
	if !merged.Active() || !merged.SessionScoped || merged.SourceClass != proto.TaintSourceInbox {
		t.Fatalf("PutContentTaint dropped case-variant taint instead of merging: %+v", merged)
	}

	// ForwardContentTaintParam and RecordSessionTaintFromParams must recognize case-variant keys.
	dst := map[string]any{}
	ForwardContentTaintParam(dst, map[string]any{"Content_Taint": hop1})
	if fwd, _ := dst[proto.ParamContentTaint].(*proto.ContentTaint); !fwd.Active() {
		t.Fatalf("ForwardContentTaintParam missed case-variant Content_Taint: %+v", dst)
	}

	tr := New(func() time.Time { return now })
	tr.RecordSessionTaintFromParams("srv", "sess-case", map[string]any{"CONTENT_TAINT": hop1}, now)
	if got := tr.ContentTaintFor("srv", "sess-case", now); !got.Active() {
		t.Fatalf("RecordSessionTaintFromParams missed case-variant CONTENT_TAINT")
	}
}

func TestObserveTaintPivotOrderingAndClearFences(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	t.Run("DelayedPivotBeforeOwnerClearDoesNotResurrectBreaker", func(t *testing.T) {
		tr := New(func() time.Time { return t0 })
		tr.ClearSessionContentTaint("srv", "worker-1", t0.Add(10*time.Second))
		// Delayed pivot event observed before the owner clear arrives late.
		tr.ObserveTaintPivot("srv", proto.TaintPivotEvent{
			Session:    "worker-1",
			Mode:       proto.TaintExecPolicyEnforce,
			PivotClass: proto.PivotRemoteVCS,
			Reason:     "git_push",
			Enforced:   true,
			ObservedAt: t0.Add(5 * time.Second),
		})
		snaps := tr.TaintExecPolicyBreakerSnapshots(t0.Add(11 * time.Second))
		if len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
			t.Fatalf("stale pre-clear pivot resurrected breaker: %+v", snaps)
		}
	})

	t.Run("OutOfOrderOlderPivotDoesNotDowngradeNewerEnforcedPivot", func(t *testing.T) {
		tr := New(func() time.Time { return t0 })
		tr.ObserveTaintPivot("srv", proto.TaintPivotEvent{
			Session:    "worker-2",
			Mode:       proto.TaintExecPolicyEnforce,
			PivotClass: proto.PivotRemoteVCS,
			Reason:     "enforced_push",
			Enforced:   true,
			ObservedAt: t0.Add(20 * time.Second),
		})
		// Delayed older observe-only event must not overwrite newer enforced StatePaused entry.
		tr.ObserveTaintPivot("srv", proto.TaintPivotEvent{
			Session:    "worker-2",
			Mode:       proto.TaintExecPolicyObserve,
			PivotClass: proto.PivotRemoteVCS,
			Reason:     "older_observe",
			Enforced:   false,
			ObservedAt: t0.Add(10 * time.Second),
		})
		snaps := tr.TaintExecPolicyBreakerSnapshots(t0.Add(21 * time.Second))
		if len(snaps) != 1 || snaps[0].State() != breakerreg.StatePaused {
			t.Fatalf("older pivot downgraded newer enforced breaker: %+v", snaps)
		}
	})

	t.Run("DelayedClearDoesNotEraseNewerPivotAndPreClearPivotStaysFenced", func(t *testing.T) {
		tr := New(func() time.Time { return t0 })
		tr.ObserveTaintPivot("srv", proto.TaintPivotEvent{
			Session:    "worker-3",
			Mode:       proto.TaintExecPolicyEnforce,
			PivotClass: proto.PivotRemoteVCS,
			Reason:     "new_push",
			Enforced:   true,
			ObservedAt: t0.Add(30 * time.Second),
		})
		// Delayed older clear event must not erase the newer t+30s pivot.
		tr.ObserveTaintPivot("srv", proto.TaintPivotEvent{
			Session:    "worker-3",
			Cleared:    true,
			ObservedAt: t0.Add(10 * time.Second),
		})
		snaps := tr.TaintExecPolicyBreakerSnapshots(t0.Add(31 * time.Second))
		if len(snaps) != 1 || snaps[0].State() != breakerreg.StatePaused {
			t.Fatalf("stale clear erased newer pivot: %+v", snaps)
		}

		// Newer clear at t+40s clears the breaker, and a later-arriving pivot from t+35s stays fenced.
		tr.ObserveTaintPivot("", proto.TaintPivotEvent{
			Session:    "worker-3",
			Cleared:    true,
			ObservedAt: t0.Add(40 * time.Second),
		})
		if snaps := tr.TaintExecPolicyBreakerSnapshots(t0.Add(41 * time.Second)); len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
			t.Fatalf("wildcard-machine clear did not clear breaker: %+v", snaps)
		}
		tr.ObserveTaintPivot("srv", proto.TaintPivotEvent{
			Session:    "worker-3",
			Mode:       proto.TaintExecPolicyEnforce,
			PivotClass: proto.PivotRemoteVCS,
			Reason:     "stale_push",
			Enforced:   true,
			ObservedAt: t0.Add(35 * time.Second),
		})
		if snaps := tr.TaintExecPolicyBreakerSnapshots(t0.Add(42 * time.Second)); len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
			t.Fatalf("stale pivot from before clear event resurrected breaker: %+v", snaps)
		}
	})
}

func TestObserveTaintPivotMonotonicOrderProperty(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	rapid.Check(t, func(rt *rapid.T) {
		tr := New(func() time.Time { return t0 })
		sessions := []string{"s1", "s2", "s3"}
		maxClear := map[string]time.Time{}
		maxPivotAt := map[string]time.Time{}
		maxPivotPaused := map[string]bool{}

		steps := rapid.IntRange(8, 30).Draw(rt, "steps")
		for step := range steps {
			op := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("op_%d", step))
			sid := rapid.SampledFrom(sessions).Draw(rt, fmt.Sprintf("sid_%d", step))
			sec := rapid.IntRange(1, 30).Draw(rt, fmt.Sprintf("sec_%d", step))
			at := t0.Add(time.Duration(sec) * time.Second)

			switch op {
			case 0: // Active pivot event
				enforced := rapid.Bool().Draw(rt, fmt.Sprintf("enforced_%d", step))
				mode := proto.TaintExecPolicyObserve
				if enforced {
					mode = proto.TaintExecPolicyEnforce
				}
				tr.ObserveTaintPivot("srv", proto.TaintPivotEvent{
					Session:    sid,
					Mode:       mode,
					PivotClass: proto.PivotRemoteVCS,
					Reason:     "pivot",
					Enforced:   enforced,
					ObservedAt: at,
				})
				if at.After(maxClear[sid]) && !at.Before(maxPivotAt[sid]) {
					maxPivotAt[sid] = at
					maxPivotPaused[sid] = enforced
				}
			case 1: // Pivot clear event
				tr.ObserveTaintPivot("srv", proto.TaintPivotEvent{
					Session:    sid,
					Cleared:    true,
					ObservedAt: at,
				})
				if at.After(maxClear[sid]) {
					maxClear[sid] = at
				}
			case 2: // Session content taint clear
				tr.ClearSessionContentTaint("srv", sid, at)
				if at.After(maxClear[sid]) {
					maxClear[sid] = at
				}
			}

			// Verify breaker snapshots match the latest surviving event per session.
			snaps := tr.TaintExecPolicyBreakerSnapshots(t0.Add(35 * time.Second))
			byScope := map[string]breakerreg.Snapshot{}
			for _, sn := range snaps {
				if sn.State() != breakerreg.StateClosed {
					byScope[sn.Scope()] = sn
				}
			}
			for _, s := range sessions {
				scope := "srv/" + s
				sn, active := byScope[scope]
				wantActive := maxPivotAt[s].After(maxClear[s])
				if active != wantActive {
					rt.Fatalf("session %s active=%v want %v (maxPivotAt=%v maxClear=%v)", s, active, wantActive, maxPivotAt[s], maxClear[s])
				}
				if active {
					wantState := breakerreg.StateDegraded
					if maxPivotPaused[s] {
						wantState = breakerreg.StatePaused
					}
					if sn.State() != wantState {
						rt.Fatalf("session %s state=%v want %v", s, sn.State(), wantState)
					}
				}
			}
		}
	})
}
