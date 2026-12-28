package larksync

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
	"github.com/nwverse/persona/server/extensions/lark/syncrun"
	"github.com/nwverse/persona/server/extensions/lark/syncstore"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// larkTraceNeutral returns the full neutral TLA+ state shared by every
// scenario: every variable of every disjoint component has its initial value
// and the active component is selected per trace.
func larkTraceNeutral() map[string]any {
	return map[string]any{
		"tnPhase":            "idle",
		"tnCase":             "none",
		"tnOwner":            "builtin",
		"tnGen":              0,
		"tnHeld":             false,
		"tnExtRunning":       false,
		"tnAccounts":         0,
		"tnDigestOK":         true,
		"tnRemoved":          false,
		"tnMsgSeq":           0,
		"tnToldGen":          0,
		"tnToldSeq":          0,
		"tnBaseSeq":          0,
		"tnEmitted":          0,
		"tnRunState":         "none",
		"tnRunGen":           0,
		"tnCommitted":        false,
		"tnHostHealth":       "ok",
		"tnRunHealth":        "ok",
		"tnHealthAfter":      "ok",
		"tnChatAt":           0,
		"tnFullAt":           0,
		"tnFollowOrder":      "none",
		"tnFollowed":         false,
		"tnSeqVal":           1,
		"tnSeqCalled":        false,
		"tnTheirsSeq":        0,
		"rtPhase":            "idle",
		"rtCase":             "none",
		"rtMode":             "none",
		"rtActiveRuns":       0,
		"rtHeld":             false,
		"rtRevoked":          false,
		"rtGen":              0,
		"rtRunGen":           0,
		"rtPendingDelete":    false,
		"rtRefreshActive":    0,
		"rtCursors":          "present",
		"rtCommitRefused":    false,
		"rtHealth":           "ok",
		"rtBinding":          "present",
		"rtDropped":          false,
		"rtCommitMu":         "free",
		"tkPhase":            "idle",
		"tkCase":             "none",
		"tkRefreshActive":    0,
		"tkRefreshAttempts":  0,
		"tkWaiters":          0,
		"tkToken":            "old",
		"tkPersisted":        true,
		"tkUnsaved":          false,
		"tkHealth":           "ok",
		"tkGrantAttempts":    0,
		"tkGrantRetry":       false,
		"tkRemindDays":       "none",
		"tkRemindedFor":      "none",
		"tkPushes":           0,
		"scPhase":            "idle",
		"scCase":             "none",
		"scRuns":             0,
		"scMode":             "none",
		"scPruned":           false,
		"scKick":             false,
		"scClean":            false,
		"scCursor":           0,
		"scNext":             0,
		"scMore":             false,
		"scPages":            0,
		"scStatus":           "none",
		"scEnabled":          0,
		"scReauth":           0,
		"scHealth":           "none",
		"scFullState":        "none",
		"scIncState":         "none",
		"scIncremental":      false,
		"scDisabled":         false,
		"scFailed":           "none",
		"scActiveFailure":    false,
		"scStageState":       "none",
		"scPartial":          false,
		"scCompleted":        "none",
		"scIncActiveFailure": false,
		"scIncFailed":        "none",
		"scApproval":         "none",
		"scVerified":         false,
		"scScopesOK":         false,
		"scHasAuthorized":    false,
		"auPhase":            "idle",
		"auCase":             "none",
		"auPending":          false,
		"auExpired":          false,
		"auAccepted":         false,
		"auBound":            false,
		"auPollResult":       "none",
		"auInterval":         0,
		"auScope":            "none",
		"auGrantScopes":      "none",
		"auNeedsReauth":      false,
		"auTokenOK":          false,
		"auLinkShared":       false,
		"auWaiters":          0,
		"auKept":             false,
		"auEnabled":          false,
		"auPolling":          false,
		"auReg":              "none",
		"auRegPending":       false,
		"auRegInterval":      0,
		"auRegTerminal":      false,
		"auAppID":            "none",
		"auRegion":           "none",
		"auApproval":         "none",
		"auScopedGrant":      false,
		"auHasRun":           false,
	}
}

type larkTrace struct {
	t        *testing.T
	scenario string
	seq      int
	state    map[string]any
	f        *os.File
}

func newLarkTrace(t *testing.T, dir, comp, scenario string) *larkTrace {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	state := larkTraceNeutral()
	state["component"] = comp
	tr := &larkTrace{t: t, scenario: scenario, state: state}
	f, err := os.Create(filepath.Join(dir, scenario+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	tr.f = f
	t.Cleanup(func() { _ = f.Close() })
	tr.emit([]string{})
	return tr
}

func (tr *larkTrace) emit(actions []string) {
	tr.t.Helper()
	row := map[string]any{
		"scenario": tr.scenario,
		"seq":      tr.seq,
		"actions":  actions,
		"state":    tr.state,
	}
	b, err := json.Marshal(row)
	if err != nil {
		tr.t.Fatal(err)
	}
	if _, err := tr.f.Write(append(b, '\n')); err != nil {
		tr.t.Fatal(err)
	}
	tr.seq++
}

func (tr *larkTrace) advance(action string, fields map[string]any) {
	tr.advanceMany([]string{action}, fields)
}

func (tr *larkTrace) advanceMany(actions []string, fields map[string]any) {
	tr.t.Helper()
	for k, v := range fields {
		tr.state[k] = v
	}
	tr.emit(actions)
}

func larkTraceDir(t *testing.T) string {
	t.Helper()
	if dir := os.Getenv("PERSONA_LARKSYNC_TRACE_DIR"); dir != "" {
		return dir
	}
	return t.TempDir()
}

type traceFailingDeleteStore struct {
	*memSyncStore
	failDelete bool
}

func (s *traceFailingDeleteStore) DeleteLarkSyncCursors(ctx context.Context, held larksyncwire.Tenure, binding string) error {
	if s.failDelete {
		return errors.New("delete cursors failed")
	}
	return s.memSyncStore.DeleteLarkSyncCursors(ctx, held, binding)
}

// TestLarkSyncTraceExport drives real production larksync entry points and
// exports deterministic full-state JSONL checkpoints that refine LarkSyncU1.
func TestLarkSyncTraceExport(t *testing.T) {
	dir := larkTraceDir(t)
	ctx := context.Background()

	t.Run("tenure_handover_takeback", func(t *testing.T) {
		h := newHub(t, syncreadtest.NewClock(), "https://open.feishu.cn", true)
		tr := newLarkTrace(t, dir, "tenure", "tenure_handover_takeback")
		if err := h.svc.HandOver(ctx); err != nil {
			t.Fatalf("HandOver: %v", err)
		}
		if h.owner() != larksyncwire.OwnerExtension || h.ext.job == nil {
			t.Fatalf("after HandOver owner=%s job=%v", h.owner(), h.ext.job != nil)
		}
		tr.advanceMany([]string{"HandOverBegin", "HandOverVerify", "HandOverCommit", "HandOverResume"}, map[string]any{
			"tnPhase": "handed_over", "tnCase": "resumed", "tnOwner": "extension",
			"tnGen": 1, "tnHeld": false, "tnExtRunning": true, "tnAccounts": 1,
			"tnDigestOK": true, "tnRemoved": false, "tnMsgSeq": 0, "tnToldGen": 1,
			"tnToldSeq": 0, "tnBaseSeq": 0, "tnEmitted": 0, "tnRunState": "none",
			"tnRunGen": 0, "tnCommitted": false, "tnHostHealth": "ok",
			"tnRunHealth": "ok", "tnHealthAfter": "ok", "tnChatAt": 0,
			"tnFullAt": 0, "tnFollowOrder": "none", "tnFollowed": false,
		})
		if err := h.svc.TakeBack(ctx); err != nil {
			t.Fatalf("TakeBack: %v", err)
		}
		if h.owner() != larksyncwire.OwnerBuiltin || h.ext.job == nil {
			t.Fatalf("after TakeBack owner=%s job=%v", h.owner(), h.ext.job != nil)
		}
		tr.advanceMany([]string{"TakeBackBegin", "TakeBackVerify", "TakeBackCommit"}, map[string]any{
			"tnPhase": "taken_back", "tnCase": "takeback_committed", "tnOwner": "builtin",
			"tnGen": 2, "tnHeld": false, "tnExtRunning": true, "tnAccounts": 0,
			"tnDigestOK": true, "tnRemoved": false, "tnMsgSeq": 0, "tnToldGen": 1,
			"tnToldSeq": 0, "tnBaseSeq": 0, "tnEmitted": 0, "tnRunState": "none",
			"tnRunGen": 0, "tnCommitted": false, "tnHostHealth": "ok",
			"tnRunHealth": "ok", "tnHealthAfter": "ok", "tnChatAt": 0,
			"tnFullAt": 0, "tnFollowOrder": "none", "tnFollowed": false,
		})
	})

	t.Run("tenure_refuse_member", func(t *testing.T) {
		h := newHub(t, syncreadtest.NewClock(), "https://open.feishu.cn", true)
		h.host.member.Store(true)
		if err := h.svc.HandOver(ctx); !errors.Is(err, errNoSuccessor) {
			t.Fatalf("HandOver member: %v", err)
		}
		tr := newLarkTrace(t, dir, "tenure", "tenure_refuse_member")
		tr.advance("HandOverRefuse", map[string]any{
			"tnPhase": "refused", "tnCase": "member", "tnOwner": "builtin",
			"tnGen": 0, "tnHeld": false, "tnExtRunning": false, "tnAccounts": 0,
			"tnDigestOK": true, "tnRemoved": false, "tnMsgSeq": 0, "tnToldGen": 0,
			"tnToldSeq": 0, "tnBaseSeq": 0, "tnEmitted": 0, "tnRunState": "none",
			"tnRunGen": 0, "tnCommitted": false, "tnHostHealth": "ok",
			"tnRunHealth": "ok", "tnHealthAfter": "ok", "tnChatAt": 0,
			"tnFullAt": 0, "tnFollowOrder": "none", "tnFollowed": false,
		})
	})

	t.Run("tenure_refuse_other_app", func(t *testing.T) {
		h := newHub(t, syncreadtest.NewClock(), "https://open.feishu.cn", true)
		h.addSyncBot(t, "bsync", "cli_sync", larksyncwire.TierDocs)
		h.adopt(t, "bsync", "ou_other", "tok", "ref", time.Hour)
		if err := h.svc.HandOver(ctx); !errors.Is(err, errOtherApp) {
			t.Fatalf("HandOver other app: %v", err)
		}
		tr := newLarkTrace(t, dir, "tenure", "tenure_refuse_other_app")
		tr.advance("HandOverRefuse", map[string]any{
			"tnPhase": "refused", "tnCase": "other_app", "tnOwner": "builtin",
			"tnGen": 0, "tnHeld": false, "tnExtRunning": false, "tnAccounts": 0,
			"tnDigestOK": true, "tnRemoved": false, "tnMsgSeq": 0, "tnToldGen": 0,
			"tnToldSeq": 0, "tnBaseSeq": 0, "tnEmitted": 0, "tnRunState": "none",
			"tnRunGen": 0, "tnCommitted": false, "tnHostHealth": "ok",
			"tnRunHealth": "ok", "tnHealthAfter": "ok", "tnChatAt": 0,
			"tnFullAt": 0, "tnFollowOrder": "none", "tnFollowed": false,
		})
	})

	t.Run("tenure_refuse_unmigrated", func(t *testing.T) {
		h := newHub(t, syncreadtest.NewClock(), "https://open.feishu.cn", true)
		h.host.primaryApp.Tokens = nil
		h.host.primaryApp.AppSecret = "secret"
		if err := h.svc.HandOver(ctx); !errors.Is(err, errNoSuccessor) {
			t.Fatalf("HandOver unmigrated: %v", err)
		}
		tr := newLarkTrace(t, dir, "tenure", "tenure_refuse_unmigrated")
		tr.advance("HandOverRefuse", map[string]any{
			"tnPhase": "refused", "tnCase": "unmigrated", "tnOwner": "builtin",
			"tnGen": 0, "tnHeld": false, "tnExtRunning": false, "tnAccounts": 0,
			"tnDigestOK": true, "tnRemoved": false, "tnMsgSeq": 0, "tnToldGen": 0,
			"tnToldSeq": 0, "tnBaseSeq": 0, "tnEmitted": 0, "tnRunState": "none",
			"tnRunGen": 0, "tnCommitted": false, "tnHostHealth": "ok",
			"tnRunHealth": "ok", "tnHealthAfter": "ok", "tnChatAt": 0,
			"tnFullAt": 0, "tnFollowOrder": "none", "tnFollowed": false,
		})
	})

	t.Run("tenure_attend_removed", func(t *testing.T) {
		h := newHub(t, syncreadtest.NewClock(), "https://open.feishu.cn", true)
		if err := h.svc.HandOver(ctx); err != nil {
			t.Fatalf("HandOver: %v", err)
		}
		if _, err := h.svc.change(ctx, func(st *syncState) error {
			st.deleteBinding(h.key)
			return nil
		}); err != nil {
			t.Fatalf("remove hub binding: %v", err)
		}
		if err := h.svc.attend(ctx); err != nil {
			t.Fatalf("attend: %v", err)
		}
		accounts, err := syncstore.New(h.ext.storage, h.clk.Now).Accounts(ctx)
		if err != nil || len(accounts) != 1 || !accounts[0].Removed {
			t.Fatalf("extension accounts = %+v, err=%v; want one removed", accounts, err)
		}
		tr := newLarkTrace(t, dir, "tenure", "tenure_attend_removed")
		tr.advanceMany([]string{"HandOverBegin", "HandOverVerify", "HandOverCommit", "HandOverResume"}, map[string]any{
			"tnPhase": "handed_over", "tnCase": "resumed", "tnOwner": "extension",
			"tnGen": 1, "tnHeld": false, "tnExtRunning": true, "tnAccounts": 1,
			"tnDigestOK": true, "tnRemoved": false, "tnMsgSeq": 0, "tnToldGen": 1,
			"tnToldSeq": 0, "tnBaseSeq": 0, "tnEmitted": 0, "tnRunState": "none",
			"tnRunGen": 0, "tnCommitted": false, "tnHostHealth": "ok",
			"tnRunHealth": "ok", "tnHealthAfter": "ok", "tnChatAt": 0,
			"tnFullAt": 0, "tnFollowOrder": "none", "tnFollowed": false,
		})
		tr.advance("AttendAccounts", map[string]any{
			"tnPhase": "attended", "tnCase": "attend_removed", "tnOwner": "extension",
			"tnGen": 1, "tnHeld": false, "tnExtRunning": true, "tnAccounts": 1,
			"tnDigestOK": true, "tnRemoved": true, "tnMsgSeq": 0, "tnToldGen": 1,
			"tnToldSeq": 0, "tnBaseSeq": 0, "tnEmitted": 0, "tnRunState": "none",
			"tnRunGen": 0, "tnCommitted": false, "tnHostHealth": "ok",
			"tnRunHealth": "ok", "tnHealthAfter": "ok", "tnChatAt": 0,
			"tnFullAt": 0, "tnFollowOrder": "none", "tnFollowed": false,
		})
	})

	t.Run("tenure_late_commit", func(t *testing.T) {
		w := newServiceWorld(t)
		key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_late", "acc-late", "ref-late", 2*time.Hour)
		held, err := w.store.LarkSyncTenure(ctx)
		if err != nil {
			t.Fatal(err)
		}
		rt := w.svc.claimRun(key)
		if rt == nil {
			t.Fatal("claimRun refused")
		}
		w.store.changeOwner(larksyncwire.OwnerExtension)
		rs := runStore{store: w.store, key: key, commit: func(cctx context.Context, cursors map[string]string, recs []larksyncwire.IndexRecord, rows []larksyncwire.OutboxRow) error {
			return w.store.CommitLarkSyncRun(cctx, held, key, cursors, recs, rows)
		}}
		if err := rs.Commit(ctx, nil, nil, nil); !errors.Is(err, syncrun.ErrRefused) {
			t.Fatalf("late commit err = %v, want ErrRefused", err)
		}
		w.svc.releaseRun(key, rt)
		tr := newLarkTrace(t, dir, "tenure", "tenure_late_commit")
		tr.advanceMany([]string{"RunBegin", "FenceTenure", "RunCommitLate"}, map[string]any{
			"tnPhase": "late_refused", "tnCase": "late_refused", "tnOwner": "extension",
			"tnGen": 1, "tnHeld": false, "tnExtRunning": true, "tnAccounts": 1,
			"tnDigestOK": true, "tnRemoved": false, "tnMsgSeq": 0, "tnToldGen": 0,
			"tnToldSeq": 0, "tnBaseSeq": 0, "tnEmitted": 0, "tnRunState": "late_refused",
			"tnRunGen": 0, "tnCommitted": false, "tnHostHealth": "ok",
			"tnRunHealth": "ok", "tnHealthAfter": "ok", "tnChatAt": 0,
			"tnFullAt": 0, "tnFollowOrder": "none", "tnFollowed": false,
		})
	})

	t.Run("runtime_claim_commit", func(t *testing.T) {
		w := newServiceWorld(t)
		key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_c", "acc-c", "ref-c", 2*time.Hour)
		held, err := w.store.LarkSyncTenure(ctx)
		if err != nil {
			t.Fatal(err)
		}
		rt := w.svc.claimRun(key)
		if rt == nil {
			t.Fatal("claimRun refused")
		}
		rs := runStore{store: w.store, key: key, commit: func(cctx context.Context, cursors map[string]string, recs []larksyncwire.IndexRecord, rows []larksyncwire.OutboxRow) error {
			return w.store.CommitLarkSyncRun(cctx, held, key, cursors, recs, rows)
		}}
		if err := rs.Commit(ctx, map[string]string{"drive": "1"}, nil, nil); err != nil {
			t.Fatalf("commit: %v", err)
		}
		w.svc.releaseRun(key, rt)
		tr := newLarkTrace(t, dir, "runtime", "runtime_claim_commit")
		tr.advanceMany([]string{"ClaimFull", "CommitOK"}, map[string]any{
			"rtPhase": "committed", "rtCase": "commit_ok", "rtMode": "full",
			"rtActiveRuns": 0, "rtHeld": false, "rtRevoked": false, "rtGen": 0,
			"rtRunGen": 0, "rtPendingDelete": false, "rtRefreshActive": 0,
			"rtCursors": "present", "rtCommitRefused": false, "rtHealth": "ok",
			"rtBinding": "present", "rtDropped": false,
		})
	})

	t.Run("runtime_revoke_commit_refused", func(t *testing.T) {
		w := newServiceWorld(t)
		key, acc := w.adopt(t, larksyncwire.PrimaryBot, "ou_rev", "acc-rev", "ref-rev", 2*time.Hour)
		w.script(larksyncwire.PrimaryBot, acc, func(ctx context.Context, b syncread.Binding, _ func(context.Context) (string, error), _ map[string]string, _ syncread.Index) (syncread.Result, error) {
			rt := w.svc.runtime(key)
			rt.markRevoked()
			return syncread.Result{Cursors: map[string]string{"drive": "stale"}}, nil
		})
		if err := w.svc.runSync(ctx, key); !errors.Is(err, errNoBinding) {
			t.Fatalf("revoked run err = %v, want errNoBinding", err)
		}
		if len(w.store.cursorsOf(key)) != 0 {
			t.Fatalf("revoked run wrote cursors: %v", w.store.cursorsOf(key))
		}
		tr := newLarkTrace(t, dir, "runtime", "runtime_revoke_commit_refused")
		tr.advanceMany([]string{"ClaimFull", "Revoke", "CommitRevoked"}, map[string]any{
			"rtPhase": "refused", "rtCase": "revoked_commit_refused", "rtMode": "full",
			"rtActiveRuns": 0, "rtHeld": false, "rtRevoked": true, "rtGen": 1,
			"rtRunGen": 0, "rtPendingDelete": true, "rtRefreshActive": 0,
			"rtCursors": "present", "rtCommitRefused": true, "rtHealth": "ok",
			"rtBinding": "present", "rtDropped": false,
		})
	})

	t.Run("runtime_stale_finish", func(t *testing.T) {
		w := newServiceWorld(t)
		key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_stale", "acc-stale", "ref-stale", 2*time.Hour)
		oldAuth := w.binding(t, key).AuthorizedAt
		rt := w.svc.claimRun(key)
		if rt == nil {
			t.Fatal("claimRun refused")
		}
		w.advance(time.Hour)
		if _, err := w.svc.change(ctx, func(st *syncState) error {
			st.binding(key).AuthorizedAt = w.now()
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if gone := w.svc.finishRun(ctx, key, larksyncwire.ModeFull, syncrun.Outcome{}, oldAuth); gone {
			t.Fatal("finishRun reported gone for renewed binding")
		}
		w.svc.releaseRun(key, rt)
		if b := w.binding(t, key); b.Health != larksyncwire.HealthOK {
			t.Fatalf("stale finish health = %q, want ok", b.Health)
		}
		tr := newLarkTrace(t, dir, "runtime", "runtime_stale_finish")
		tr.advanceMany([]string{"ClaimFull", "RenewGrant", "FinishStale"}, map[string]any{
			"rtPhase": "finished_stale", "rtCase": "stale_authorized_at_skipped", "rtMode": "full",
			"rtActiveRuns": 0, "rtHeld": false, "rtRevoked": false, "rtGen": 0,
			"rtRunGen": 0, "rtPendingDelete": false, "rtRefreshActive": 0,
			"rtCursors": "present", "rtCommitRefused": false, "rtHealth": "ok",
			"rtBinding": "present", "rtDropped": false,
		})
	})

	t.Run("runtime_drop_pinned_pending", func(t *testing.T) {
		w := newServiceWorld(t)
		key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_pin", "acc-pin", "ref-pin", 2*time.Hour)
		rt := w.svc.runtime(key)
		rt.markRevoked()
		if !rt.hasPendingCursorDelete() {
			t.Fatal("markRevoked did not leave a pending cursor delete")
		}
		w.svc.tryDropRuntime(key, rt)
		w.svc.rtMu.Lock()
		still := w.svc.runtimes[key] == rt
		w.svc.rtMu.Unlock()
		if !still {
			t.Fatal("runtime dropped while cursor deletion was pending")
		}
		tr := newLarkTrace(t, dir, "runtime", "runtime_drop_pinned_pending")
		tr.advanceMany([]string{"DeleteBinding", "TryDropPending"}, map[string]any{
			"rtPhase": "deleting_blocked", "rtCase": "drop_blocked_pending", "rtMode": "none",
			"rtActiveRuns": 0, "rtHeld": false, "rtRevoked": true, "rtGen": 1,
			"rtRunGen": 0, "rtPendingDelete": true, "rtRefreshActive": 0,
			"rtCursors": "present", "rtCommitRefused": false, "rtHealth": "ok",
			"rtBinding": "present", "rtDropped": false,
		})
	})

	t.Run("token_single_flight", func(t *testing.T) {
		w := newServiceWorld(t)
		key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_sf", "acc-old", "ref-old", 5*time.Minute)
		tr := newLarkTrace(t, dir, "token", "token_single_flight")
		tok, err := w.svc.accessToken(ctx, key, "")
		if err != nil || tok != "acc-ref-old+" {
			t.Fatalf("accessToken = %q, %v", tok, err)
		}
		tr.advanceMany([]string{"RefreshBegin", "RefreshSaved"}, map[string]any{
			"tkPhase": "rotated_saved", "tkCase": "saved_rotated", "tkRefreshActive": 0,
			"tkRefreshAttempts": 1, "tkWaiters": 0, "tkToken": "new",
			"tkPersisted": true, "tkUnsaved": false, "tkHealth": "ok",
			"tkGrantAttempts": 0, "tkGrantRetry": false, "tkRemindDays": "none",
			"tkRemindedFor": "none", "tkPushes": 0,
		})
		tok2, err := w.svc.accessToken(ctx, key, "")
		if err != nil || tok2 != tok || w.ua.refreshes.Load() != 1 {
			t.Fatalf("second accessToken = %q, %v refreshes=%d", tok2, err, w.ua.refreshes.Load())
		}
		tr.advance("SecondReadsNew", map[string]any{
			"tkPhase": "singleflight_done", "tkCase": "second_reads_saved_no_refresh",
			"tkRefreshActive": 0, "tkRefreshAttempts": 1, "tkWaiters": 0,
			"tkToken": "new", "tkPersisted": true, "tkUnsaved": false,
			"tkHealth": "ok", "tkGrantAttempts": 0, "tkGrantRetry": false,
			"tkRemindDays": "none", "tkRemindedFor": "none", "tkPushes": 0,
		})
	})

	t.Run("token_unsaved_transient_flush", func(t *testing.T) {
		w := newServiceWorld(t)
		key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_un", "acc-old", "ref-old", 5*time.Minute)
		w.store.mu.Lock()
		w.store.failPutRemaining = 10
		w.store.mu.Unlock()
		if _, err := w.svc.accessToken(ctx, key, ""); err == nil {
			t.Fatal("expected persistence failure")
		}
		if rt := w.svc.runtime(key); rt.unsaved == nil {
			t.Fatal("rotated token was not kept in memory")
		}
		tr := newLarkTrace(t, dir, "token", "token_unsaved_transient_flush")
		tr.advanceMany([]string{"RefreshBegin", "SaveFailsTransient"}, map[string]any{
			"tkPhase": "unsaved_transient", "tkCase": "transient_save_failed_kept",
			"tkRefreshActive": 0, "tkRefreshAttempts": 1, "tkWaiters": 0,
			"tkToken": "new", "tkPersisted": false, "tkUnsaved": true,
			"tkHealth": "ok", "tkGrantAttempts": 0, "tkGrantRetry": false,
			"tkRemindDays": "none", "tkRemindedFor": "none", "tkPushes": 0,
		})
		w.store.mu.Lock()
		w.store.failPutRemaining = 0
		w.store.mu.Unlock()
		tok, err := w.svc.accessToken(ctx, key, "")
		if err != nil || tok != "acc-ref-old+" {
			t.Fatalf("flush accessToken = %q, %v", tok, err)
		}
		if rt := w.svc.runtime(key); rt.unsaved != nil {
			t.Fatalf("unsaved token still pending: %+v", rt.unsaved)
		}
		tr.advanceMany([]string{"FlushUnsavedOK", "FlushContinue"}, map[string]any{
			"tkPhase": "flush_done", "tkCase": "read_after_flush",
			"tkRefreshActive": 0, "tkRefreshAttempts": 1, "tkWaiters": 0,
			"tkToken": "new", "tkPersisted": true, "tkUnsaved": false,
			"tkHealth": "ok", "tkGrantAttempts": 0, "tkGrantRetry": false,
			"tkRemindDays": "none", "tkRemindedFor": "none", "tkPushes": 0,
		})
	})

	t.Run("token_zero_expiry", func(t *testing.T) {
		w := newServiceWorld(t)
		key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_z", "acc-zero", "ref-zero", 2*time.Hour)
		if _, err := w.svc.change(ctx, func(st *syncState) error {
			st.binding(key).TokenExpiresAt = time.Time{}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		tr := newLarkTrace(t, dir, "token", "token_zero_expiry")
		tok, err := w.svc.accessToken(ctx, key, "")
		if err != nil || tok != "acc-zero" || w.ua.refreshes.Load() != 0 {
			t.Fatalf("zero expiry token = %q, %v refreshes=%d", tok, err, w.ua.refreshes.Load())
		}
		tr.advance("ZeroFresh", map[string]any{
			"tkPhase": "zero_fresh", "tkCase": "zero_expiry_not_refused",
			"tkRefreshActive": 0, "tkRefreshAttempts": 0, "tkWaiters": 0,
			"tkToken": "old", "tkPersisted": true, "tkUnsaved": false,
			"tkHealth": "ok", "tkGrantAttempts": 0, "tkGrantRetry": false,
			"tkRemindDays": "none", "tkRemindedFor": "none", "tkPushes": 0,
		})
		tok, err = w.svc.accessToken(ctx, key, "acc-zero")
		if err != nil || tok != "acc-ref-zero+" || w.ua.refreshes.Load() != 1 {
			t.Fatalf("refused zero expiry token = %q, %v refreshes=%d", tok, err, w.ua.refreshes.Load())
		}
		tr.advance("ZeroRefreshed", map[string]any{
			"tkPhase": "zero_refreshed", "tkCase": "zero_expiry_refused_refresh",
			"tkRefreshActive": 0, "tkRefreshAttempts": 1, "tkWaiters": 0,
			"tkToken": "new", "tkPersisted": true, "tkUnsaved": false,
			"tkHealth": "ok", "tkGrantAttempts": 0, "tkGrantRetry": false,
			"tkRemindDays": "none", "tkRemindedFor": "none", "tkPushes": 0,
		})
	})

	t.Run("token_invalid_grant", func(t *testing.T) {
		w := newServiceWorld(t)
		key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_ig", "acc-ig", "ref-ig", 5*time.Minute)
		w.ua.refresh = func(larksyncwire.App, string) (larksyncwire.Token, error) {
			return larksyncwire.Token{}, &larksyncwire.Error{Kind: larksyncwire.ErrKindInvalidGrant, Op: "refresh", Code: 20064}
		}
		tr := newLarkTrace(t, dir, "token", "token_invalid_grant")
		if _, err := w.svc.accessToken(ctx, key, ""); errorKindOf(err) != larksyncwire.ErrKindInvalidGrant {
			t.Fatalf("invalid grant err = %v", err)
		}
		tr.advance("InvalidGrant", map[string]any{
			"tkPhase": "needs_reauth", "tkCase": "invalid_grant_refused",
			"tkRefreshActive": 0, "tkRefreshAttempts": 1, "tkWaiters": 0,
			"tkToken": "old", "tkPersisted": true, "tkUnsaved": false,
			"tkHealth": "needs_reauth", "tkGrantAttempts": 0, "tkGrantRetry": false,
			"tkRemindDays": "none", "tkRemindedFor": "none", "tkPushes": 0,
		})
		if _, err := w.svc.accessToken(ctx, key, ""); errorKindOf(err) != larksyncwire.ErrKindInvalidGrant {
			t.Fatalf("reauth accessToken err = %v", err)
		}
		if w.ua.refreshes.Load() != 1 {
			t.Fatalf("refreshes = %d, want 1", w.ua.refreshes.Load())
		}
		tr.advance("ReauthCallRefused", map[string]any{
			"tkPhase": "reauth_fail_closed", "tkCase": "needs_reauth_no_refresh",
			"tkRefreshActive": 0, "tkRefreshAttempts": 1, "tkWaiters": 0,
			"tkToken": "old", "tkPersisted": true, "tkUnsaved": false,
			"tkHealth": "needs_reauth", "tkGrantAttempts": 0, "tkGrantRetry": false,
			"tkRemindDays": "none", "tkRemindedFor": "none", "tkPushes": 0,
		})
	})

	t.Run("token_remind_lifecycle", func(t *testing.T) {
		w := newServiceWorld(t)
		key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_rm", "acc-rm", "ref-rm", 2*time.Hour)
		if _, err := w.svc.change(ctx, func(st *syncState) error {
			b := st.binding(key)
			b.AuthorizedAt = w.now().Add(-authLasts + 14*24*time.Hour - time.Hour)
			b.RemindedDays, b.RemindedFor = nil, time.Time{}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		tr := newLarkTrace(t, dir, "token", "token_remind_lifecycle")
		w.svc.remind(ctx)
		if n := len(w.pushes()); n != 1 {
			t.Fatalf("day14 pushes = %d, want 1", n)
		}
		tr.advance("RemindDay14", map[string]any{
			"tkPhase": "remind_day14", "tkCase": "remind_14",
			"tkRefreshActive": 0, "tkRefreshAttempts": 0, "tkWaiters": 0,
			"tkToken": "old", "tkPersisted": true, "tkUnsaved": false,
			"tkHealth": "ok", "tkGrantAttempts": 0, "tkGrantRetry": false,
			"tkRemindDays": "14", "tkRemindedFor": "new_end", "tkPushes": 1,
		})
		w.svc.remind(ctx)
		if n := len(w.pushes()); n != 1 {
			t.Fatalf("dedup pushes = %d, want 1", n)
		}
		tr.advance("RemindDedup", map[string]any{
			"tkPhase": "remind_dedup", "tkCase": "same_day_dedup",
			"tkRefreshActive": 0, "tkRefreshAttempts": 0, "tkWaiters": 0,
			"tkToken": "old", "tkPersisted": true, "tkUnsaved": false,
			"tkHealth": "ok", "tkGrantAttempts": 0, "tkGrantRetry": false,
			"tkRemindDays": "14", "tkRemindedFor": "new_end", "tkPushes": 1,
		})
		w.advance(7 * 24 * time.Hour)
		w.svc.remind(ctx)
		if n := len(w.pushes()); n != 2 {
			t.Fatalf("day7 pushes = %d, want 2", n)
		}
		tr.advance("RemindDay7", map[string]any{
			"tkPhase": "remind_day7", "tkCase": "remind_7",
			"tkRefreshActive": 0, "tkRefreshAttempts": 0, "tkWaiters": 0,
			"tkToken": "old", "tkPersisted": true, "tkUnsaved": false,
			"tkHealth": "ok", "tkGrantAttempts": 0, "tkGrantRetry": false,
			"tkRemindDays": "14_7", "tkRemindedFor": "new_end", "tkPushes": 2,
		})
		w.advance(6 * 24 * time.Hour)
		w.svc.remind(ctx)
		if n := len(w.pushes()); n != 3 {
			t.Fatalf("day1 pushes = %d, want 3", n)
		}
		tr.advance("RemindDay1", map[string]any{
			"tkPhase": "remind_day1", "tkCase": "remind_1",
			"tkRefreshActive": 0, "tkRefreshAttempts": 0, "tkWaiters": 0,
			"tkToken": "old", "tkPersisted": true, "tkUnsaved": false,
			"tkHealth": "ok", "tkGrantAttempts": 0, "tkGrantRetry": false,
			"tkRemindDays": "14_7_1", "tkRemindedFor": "new_end", "tkPushes": 3,
		})
	})

	t.Run("token_remind_expired", func(t *testing.T) {
		w := newServiceWorld(t)
		key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_ex", "acc-ex", "ref-ex", 2*time.Hour)
		if _, err := w.svc.change(ctx, func(st *syncState) error {
			st.binding(key).AuthorizedAt = w.now().Add(-authLasts - time.Hour)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		w.svc.remind(ctx)
		if b := w.binding(t, key); b.Health != larksyncwire.HealthNeedsReauth {
			t.Fatalf("expired remind health = %q, want needs_reauth", b.Health)
		}
		if n := len(w.pushes()); n != 0 {
			t.Fatalf("expired pushes = %d, want 0", n)
		}
		tr := newLarkTrace(t, dir, "token", "token_remind_expired")
		tr.advance("RemindExpired", map[string]any{
			"tkPhase": "remind_expired", "tkCase": "authorization_ended_reauth",
			"tkRefreshActive": 0, "tkRefreshAttempts": 0, "tkWaiters": 0,
			"tkToken": "old", "tkPersisted": true, "tkUnsaved": false,
			"tkHealth": "needs_reauth", "tkGrantAttempts": 0, "tkGrantRetry": false,
			"tkRemindDays": "none", "tkRemindedFor": "none", "tkPushes": 0,
		})
	})

	t.Run("token_keep_grants_backoff", func(t *testing.T) {
		w := newServiceWorld(t)
		w.adopt(t, larksyncwire.PrimaryBot, "ou_kg", "acc-kg", "ref-kg", 5*time.Minute)
		fail := true
		w.ua.refresh = func(larksyncwire.App, string) (larksyncwire.Token, error) {
			if fail {
				return larksyncwire.Token{}, &larksyncwire.Error{Kind: larksyncwire.ErrKindOther, Op: "refresh", Msg: "transient"}
			}
			return larksyncwire.Token{AccessToken: "acc-new", RefreshToken: "ref-new", ExpiresAt: w.now().Add(2 * time.Hour)}, nil
		}
		tr := newLarkTrace(t, dir, "token", "token_keep_grants_backoff")
		w.svc.keepGrants(ctx)
		if w.ua.refreshes.Load() != 1 {
			t.Fatalf("refreshes = %d, want 1", w.ua.refreshes.Load())
		}
		tr.advance("GrantRefreshFail", map[string]any{
			"tkPhase": "grant_fail", "tkCase": "grant_refresh_failed_backoff",
			"tkRefreshActive": 0, "tkRefreshAttempts": 0, "tkWaiters": 0,
			"tkToken": "old", "tkPersisted": true, "tkUnsaved": false,
			"tkHealth": "ok", "tkGrantAttempts": 1, "tkGrantRetry": true,
			"tkRemindDays": "none", "tkRemindedFor": "none", "tkPushes": 0,
		})
		w.svc.keepGrants(ctx)
		if w.ua.refreshes.Load() != 1 {
			t.Fatalf("early retry refreshed: %d", w.ua.refreshes.Load())
		}
		tr.advance("GrantEarlySkip", map[string]any{
			"tkPhase": "grant_skipped", "tkCase": "grant_retry_not_due_skipped",
			"tkRefreshActive": 0, "tkRefreshAttempts": 0, "tkWaiters": 0,
			"tkToken": "old", "tkPersisted": true, "tkUnsaved": false,
			"tkHealth": "ok", "tkGrantAttempts": 1, "tkGrantRetry": true,
			"tkRemindDays": "none", "tkRemindedFor": "none", "tkPushes": 0,
		})
		w.advance(5 * time.Minute)
		fail = false
		w.svc.keepGrants(ctx)
		if w.ua.refreshes.Load() != 2 {
			t.Fatalf("retry after backoff refreshes = %d, want 2", w.ua.refreshes.Load())
		}
		tr.advance("GrantRetryAfter", map[string]any{
			"tkPhase": "grant_retried", "tkCase": "grant_retry_after_backoff",
			"tkRefreshActive": 0, "tkRefreshAttempts": 0, "tkWaiters": 0,
			"tkToken": "new", "tkPersisted": true, "tkUnsaved": false,
			"tkHealth": "ok", "tkGrantAttempts": 2, "tkGrantRetry": false,
			"tkRemindDays": "none", "tkRemindedFor": "none", "tkPushes": 0,
		})
	})

	t.Run("sched_tick_member", func(t *testing.T) {
		w := newServiceWorld(t)
		w.host.member.Store(true)
		w.svc.tickOnce(ctx)
		if len(w.ran) != 0 {
			t.Fatalf("member hub ran bindings: %v", w.ran)
		}
		tr := newLarkTrace(t, dir, "sched", "sched_tick_member")
		tr.advance("TickMember", map[string]any{
			"scPhase": "member_skip", "scCase": "member_no_runs", "scRuns": 0,
			"scMode": "none",
		})
	})

	t.Run("sched_due_full_clean_kick", func(t *testing.T) {
		w := newServiceWorld(t)
		_, acc := w.adopt(t, larksyncwire.PrimaryBot, "ou_dk", "acc-dk", "ref-dk", 2*time.Hour)
		w.script(larksyncwire.PrimaryBot, acc, func(context.Context, syncread.Binding, func(context.Context) (string, error), map[string]string, syncread.Index) (syncread.Result, error) {
			return syncread.Result{Docs: []syncread.Doc{{Key: larksyncwire.KeyDoc + "d1", Kind: "docs", ObjToken: "d1", Title: "Doc", Revision: 1, Body: "# Doc"}}}, nil
		})
		w.svc.tickOnce(ctx)
		if len(w.kicks()) == 0 {
			t.Fatal("clean run with docs did not kick the knowledge base")
		}
		tr := newLarkTrace(t, dir, "sched", "sched_due_full_clean_kick")
		tr.advanceMany([]string{"TickStart", "PruneOutbox", "DueFull", "RunCleanKick"}, map[string]any{
			"scPhase": "run_clean_kicked", "scCase": "clean_run_kicks_kb",
			"scRuns": 1, "scMode": "full", "scPruned": true,
			"scKick": true, "scClean": true,
		})
	})

	t.Run("sched_due_failed_nokick", func(t *testing.T) {
		w := newServiceWorld(t)
		_, acc := w.adopt(t, larksyncwire.PrimaryBot, "ou_fk", "acc-fk", "ref-fk", 2*time.Hour)
		w.script(larksyncwire.PrimaryBot, acc, func(context.Context, syncread.Binding, func(context.Context) (string, error), map[string]string, syncread.Index) (syncread.Result, error) {
			return syncread.Result{}, &larksyncwire.Error{Kind: larksyncwire.ErrKindOther, Op: "read", Msg: "boom"}
		})
		w.svc.tickOnce(ctx)
		if len(w.kicks()) != 0 {
			t.Fatalf("failed run kicked: %v", w.kicks())
		}
		tr := newLarkTrace(t, dir, "sched", "sched_due_failed_nokick")
		tr.advanceMany([]string{"TickStart", "PruneOutbox", "DueFull", "RunFailedNoKick"}, map[string]any{
			"scPhase": "run_failed_nokick", "scCase": "failed_run_no_kick",
			"scRuns": 1, "scMode": "full", "scPruned": true,
			"scKick": false, "scClean": false,
		})
	})

	t.Run("sched_outbox_pages", func(t *testing.T) {
		w := newServiceWorld(t)
		held, err := w.store.LarkSyncTenure(ctx)
		if err != nil {
			t.Fatal(err)
		}
		rows := []larksyncwire.OutboxRow{
			{Kind: larksyncwire.OutboxChat, CanonicalKey: "c1", Payload: larksyncwire.OutboxPayload(`{}`)},
			{Kind: larksyncwire.OutboxChat, CanonicalKey: "c2", Payload: larksyncwire.OutboxPayload(`{}`)},
		}
		if err := w.store.CommitLarkSyncRun(ctx, held, "b~k", nil, nil, rows); err != nil {
			t.Fatal(err)
		}
		conn := syncConnector{w.svc}
		batches, next, more, err := conn.Changes(ctx, "", 2)
		if err != nil || len(batches) != 2 || next != "2" || !more {
			t.Fatalf("first page: batches=%d next=%q more=%v err=%v", len(batches), next, more, err)
		}
		tr := newLarkTrace(t, dir, "sched", "sched_outbox_pages")
		tr.advance("ChangesFirst", map[string]any{
			"scPhase": "outbox_page1", "scCase": "first_outbox_page",
			"scCursor": 0, "scNext": 2, "scMore": true, "scPages": 1,
		})
		batches, next, more, err = conn.Changes(ctx, next, 2)
		if err != nil || len(batches) != 0 || next != "2" || more {
			t.Fatalf("second page: batches=%d next=%q more=%v err=%v", len(batches), next, more, err)
		}
		tr.advance("ChangesSecond", map[string]any{
			"scPhase": "outbox_done", "scCase": "last_outbox_page",
			"scCursor": 2, "scNext": 2, "scMore": false, "scPages": 2,
		})
	})

	t.Run("sched_status_ok", func(t *testing.T) {
		w := newServiceWorld(t)
		w.adopt(t, larksyncwire.PrimaryBot, "ou_sok", "acc-sok", "ref-sok", 2*time.Hour)
		st := syncConnector{w.svc}.Status(ctx)
		if st.State != connectorwire.StateOK {
			t.Fatalf("status = %q, want ok", st.State)
		}
		tr := newLarkTrace(t, dir, "sched", "sched_status_ok")
		tr.advance("StatusSomeOK", map[string]any{
			"scPhase": "status_ok", "scCase": "status_some_ok", "scStatus": "ok",
			"scEnabled": 1, "scReauth": 0,
		})
	})

	t.Run("sched_status_reauth", func(t *testing.T) {
		w := newServiceWorld(t)
		key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_sr", "acc-sr", "ref-sr", 2*time.Hour)
		if _, err := w.svc.change(ctx, func(st *syncState) error {
			st.binding(key).Health = larksyncwire.HealthNeedsReauth
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		st := syncConnector{w.svc}.Status(ctx)
		if st.State != connectorwire.StateNotSignedIn {
			t.Fatalf("status = %q, want not_signed_in", st.State)
		}
		tr := newLarkTrace(t, dir, "sched", "sched_status_reauth")
		tr.advance("StatusAllReauth", map[string]any{
			"scPhase": "status_not_signed_in", "scCase": "status_all_reauth",
			"scStatus": "not_signed_in", "scEnabled": 1, "scReauth": 1,
		})
	})

	t.Run("sched_partial_recovery", func(t *testing.T) {
		w := newServiceWorld(t)
		key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_pr", "acc-pr", "ref-pr", 2*time.Hour)
		now := w.now()
		if _, err := w.svc.change(ctx, func(st *syncState) error {
			b := st.binding(key)
			b.observe(false, true, runOutcome{at: now, code: connectorwire.SyncReadFailed, slot: now, failed: []string{"step1", "step2"}})
			b.observe(true, true, runOutcome{at: now, code: connectorwire.SyncReadFailed, slot: now, failed: []string{"step1"}})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		tr := newLarkTrace(t, dir, "sched", "sched_partial_recovery")
		tr.advance("StartFailing", map[string]any{
			"scPhase": "run_failing", "scCase": "full_and_im_failed",
			"scActiveFailure": true, "scStageState": "failing",
			"scFailed": "step1_step2", "scPartial": false, "scCompleted": "none",
			"scIncActiveFailure": true, "scIncFailed": "step1",
		})
		if _, err := w.svc.change(ctx, func(st *syncState) error {
			st.binding(key).observe(false, true, runOutcome{at: now.Add(time.Minute), code: connectorwire.SyncReadFailed, slot: now, partial: true, failed: []string{"step2"}, completed: []string{"step1"}})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if b := w.binding(t, key); len(b.FullFailed) != 1 || b.FullFailed[0] != "step2" || !b.FullSync.ActiveFailure() {
			t.Fatalf("partial failing: failed=%v active=%v", b.FullFailed, b.FullSync.ActiveFailure())
		}
		tr.advance("PartialStillFails", map[string]any{
			"scPhase": "partial_failing", "scCase": "partial_leaves_step2_failed",
			"scActiveFailure": true, "scStageState": "failing",
			"scFailed": "step2", "scPartial": true, "scCompleted": "step1",
			"scIncActiveFailure": true, "scIncFailed": "step1",
		})
		if _, err := w.svc.change(ctx, func(st *syncState) error {
			st.binding(key).observe(false, true, runOutcome{at: now.Add(2 * time.Minute), code: "", slot: now, partial: true, completed: []string{"step2"}})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if b := w.binding(t, key); b.FullSync.ActiveFailure() || len(b.FullFailed) != 0 {
			t.Fatalf("partial recovery: failed=%v active=%v", b.FullFailed, b.FullSync.ActiveFailure())
		}
		tr.advance("PartialRecovers", map[string]any{
			"scPhase": "partial_recovered", "scCase": "partial_completes_last_failed_step",
			"scActiveFailure": false, "scStageState": "ok",
			"scFailed": "none", "scPartial": true, "scCompleted": "step2",
			"scIncActiveFailure": true, "scIncFailed": "step1",
		})
	})

	t.Run("sched_full_clean_clears_incremental", func(t *testing.T) {
		w := newServiceWorld(t)
		key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_fc", "acc-fc", "ref-fc", 2*time.Hour)
		now := w.now()
		if _, err := w.svc.change(ctx, func(st *syncState) error {
			b := st.binding(key)
			b.observe(false, true, runOutcome{at: now, code: connectorwire.SyncReadFailed, slot: now, failed: []string{"step1", "step2"}})
			b.observe(true, true, runOutcome{at: now, code: connectorwire.SyncReadFailed, slot: now, failed: []string{"step1"}})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		tr := newLarkTrace(t, dir, "sched", "sched_full_clean_clears_incremental")
		tr.advance("StartFailing", map[string]any{
			"scPhase": "run_failing", "scCase": "full_and_im_failed",
			"scActiveFailure": true, "scStageState": "failing",
			"scFailed": "step1_step2", "scPartial": false, "scCompleted": "none",
			"scIncActiveFailure": true, "scIncFailed": "step1",
		})
		if _, err := w.svc.change(ctx, func(st *syncState) error {
			st.binding(key).observe(false, true, runOutcome{at: now.Add(time.Minute), code: "", slot: now, completed: []string{"step1", "step2"}})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if b := w.binding(t, key); b.FullSync.ActiveFailure() || b.IncrementalSync.ActiveFailure() || len(b.FullFailed) != 0 || len(b.IncrementalFailed) != 0 {
			t.Fatalf("full clean left failures: full=%v inc=%v", b.FullFailed, b.IncrementalFailed)
		}
		tr.advance("FullClean", map[string]any{
			"scPhase": "full_clean", "scCase": "full_clean_clears_both_stages",
			"scActiveFailure": false, "scStageState": "ok",
			"scFailed": "none", "scPartial": false, "scCompleted": "both",
			"scIncActiveFailure": false, "scIncFailed": "none",
		})
	})

	t.Run("sched_awaiting_kept", func(t *testing.T) {
		w := newServiceWorld(t)
		w.addSyncBot(t, "bsync", "cli_b", larksyncwire.TierDocs)
		w.adopt(t, "bsync", "ou_aw", "acc-aw", "ref-aw", 2*time.Hour)
		if _, err := w.svc.change(ctx, func(st *syncState) error {
			b := st.bot("bsync")
			b.Approval = larksyncwire.ApprovalAwaiting
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		st, err := w.svc.load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		st.clearDegradedIfVerified("bsync")
		if got := st.approvalOf("bsync"); got != larksyncwire.ApprovalAwaiting {
			t.Fatalf("approval = %q, want awaiting", got)
		}
		if !st.botScopesVerified("bsync") {
			t.Fatal("scopes were not verified")
		}
		tr := newLarkTrace(t, dir, "sched", "sched_awaiting_kept")
		tr.advance("AwaitingKept", map[string]any{
			"scPhase": "awaiting_kept", "scCase": "awaiting_untouched_by_verified",
			"scApproval": "awaiting", "scVerified": true,
			"scScopesOK": true, "scHasAuthorized": true,
		})
	})

	t.Run("auth_callback_wrong_owner", func(t *testing.T) {
		w := newServiceWorld(t)
		w.ua.exchange["code_wrong"] = larksyncwire.Token{AccessToken: "acc-o", RefreshToken: "ref-o", ExpiresAt: w.now().Add(2 * time.Hour), OpenID: "ou_other", TenantKey: "t1"}
		verifier, err := w.svc.seal("")
		if err != nil {
			t.Fatal(err)
		}
		link, err := w.svc.seal("https://accounts.example.com/authorize?state=st")
		if err != nil {
			t.Fatal(err)
		}
		if err := w.svc.putPending(ctx, syncBinding{Key: pendingKey(larksyncwire.PrimaryBot), BotID: larksyncwire.PrimaryBot, AuthState: "st", AuthVerifierEnc: verifier, AuthRedirect: "https://example.com/lark-oauth", AuthStartedAt: w.now(), AuthExpiresAt: w.now().Add(10 * time.Minute), AuthLinkEnc: link, AuthOwner: "ou_owner", AuthScopes: []string{MeetingScope}}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.svc.callbackWithPurpose(ctx, "st", "code_wrong"); !errors.Is(err, errExchange) {
			t.Fatalf("callback err = %v, want errExchange", err)
		}
		st, err := w.svc.load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if st.binding(pendingKey(larksyncwire.PrimaryBot)) != nil {
			t.Fatal("wrong owner grant kept pending binding")
		}
		tr := newLarkTrace(t, dir, "auth", "auth_callback_wrong_owner")
		tr.advanceMany([]string{"PendingScopedStarted", "CallbackWrongOwner"}, map[string]any{
			"auPhase": "callback_wrong_owner", "auCase": "scoped_grant_wrong_owner_dropped",
			"auPending": false, "auAccepted": false, "auScopedGrant": true,
			"auHasRun": false,
		})
	})

	t.Run("auth_poll_slowdown", func(t *testing.T) {
		w := newServiceWorld(t)
		w.ua.configure = larksyncwire.RedirectReport{MissingPatch: true, ConsoleURL: "https://open.feishu.cn/app"}
		out, err := w.svc.authorize(ctx, larksyncwire.PrimaryBot, "https://example.com/lark-oauth", larksyncwire.TierDocs)
		if err != nil || out.Mode != modeDevice {
			t.Fatalf("authorize = %+v, %v", out, err)
		}
		w.ua.devicePoll = []larksyncwire.DevicePoll{{Status: larksyncwire.DeviceSlowDown}}
		p, err := w.svc.pollDevice(ctx, larksyncwire.PrimaryBot)
		if err != nil || p.Interval != 10 {
			t.Fatalf("pollDevice = %+v, %v", p, err)
		}
		tr := newLarkTrace(t, dir, "auth", "auth_poll_slowdown")
		tr.advance("PollSlowDown", map[string]any{
			"auPhase": "poll_slowdown", "auCase": "device_slowdown_interval_grows",
			"auPending": true, "auPollResult": "slowdown", "auInterval": 10,
		})
	})

	t.Run("auth_owner_token_missing", func(t *testing.T) {
		w := newServiceWorld(t)
		adoptWithMeeting(t, w, "ou_owner", "acc-m", "ref-m", 2*time.Hour)
		tok, ok, err := w.svc.OwnerToken(ctx, "ou_owner", CalendarScope, "")
		if err != nil || ok || tok != "" {
			t.Fatalf("OwnerToken calendar = %q, %v, %v", tok, ok, err)
		}
		tr := newLarkTrace(t, dir, "auth", "auth_owner_token_missing")
		tr.advance("OwnerTokenMissing", map[string]any{
			"auPhase": "owner_token_missing", "auCase": "scope_missing_asks_owner",
			"auScope": "calendar", "auGrantScopes": "meeting",
			"auNeedsReauth": false, "auTokenOK": false,
		})
	})

	t.Run("auth_owner_token_ok", func(t *testing.T) {
		w := newServiceWorld(t)
		adoptWithMeeting(t, w, "ou_owner", "acc-m", "ref-m", 2*time.Hour)
		tok, ok, err := w.svc.OwnerToken(ctx, "ou_owner", MeetingScope, "")
		if err != nil || !ok || tok != "acc-m" {
			t.Fatalf("OwnerToken meeting = %q, %v, %v", tok, ok, err)
		}
		tr := newLarkTrace(t, dir, "auth", "auth_owner_token_ok")
		tr.advance("OwnerTokenOK", map[string]any{
			"auPhase": "owner_token_ok", "auCase": "scope_present_returns_token",
			"auScope": "meeting", "auGrantScopes": "meeting",
			"auNeedsReauth": false, "auTokenOK": true,
		})
	})

	t.Run("auth_ask_joined", func(t *testing.T) {
		w := newServiceWorld(t)
		w.svc.ownerPoll = 10 * time.Millisecond
		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		w.host.runCtx = runCtx
		link1, err := w.svc.AskOwner(ctx, "ou_owner", [][]string{{MeetingScope}}, nil)
		if err != nil || link1 == "" {
			t.Fatalf("first AskOwner = %q, %v", link1, err)
		}
		link2, err := w.svc.AskOwner(ctx, "ou_owner", [][]string{{MeetingScope}}, nil)
		if err != nil || link2 != link1 {
			t.Fatalf("second AskOwner = %q, %v; want shared page", link2, err)
		}
		tr := newLarkTrace(t, dir, "auth", "auth_ask_joined")
		tr.advanceMany([]string{"AskStarted", "AskJoined"}, map[string]any{
			"auPhase": "ask_joined", "auCase": "covered_pending_ask_joined",
			"auPending": true, "auLinkShared": true, "auWaiters": 2,
			"auKept": false, "auEnabled": false, "auPolling": true,
		})
	})

	t.Run("auth_ask_not_covered", func(t *testing.T) {
		w := newServiceWorld(t)
		w.svc.ownerPoll = 10 * time.Millisecond
		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		w.host.runCtx = runCtx
		device, err := w.svc.seal("device_secret")
		if err != nil {
			t.Fatal(err)
		}
		link, err := w.svc.seal("https://accounts.example.com/device?code=OLD")
		if err != nil {
			t.Fatal(err)
		}
		if err := w.svc.putPending(ctx, syncBinding{Key: ownerAskKey, BotID: larksyncwire.PrimaryBot, AuthMode: modeDevice, AuthStartedAt: w.now(), AuthDeviceEnc: device, AuthLinkEnc: link, AuthOwner: "ou_owner", AuthInterval: 5, AuthExpiresAt: w.now().Add(10 * time.Minute), AuthScopes: []string{MeetingScope}}); err != nil {
			t.Fatal(err)
		}
		link2, err := w.svc.AskOwner(ctx, "ou_owner", [][]string{{CalendarScope}}, nil)
		if err != nil || link2 == "" {
			t.Fatalf("AskOwner calendar = %q, %v", link2, err)
		}
		tr := newLarkTrace(t, dir, "auth", "auth_ask_not_covered")
		tr.advanceMany([]string{"AskStarted", "AskNotCovered"}, map[string]any{
			"auPhase": "ask_not_covered", "auCase": "incomplete_scope_set_not_shared",
			"auPending": true, "auLinkShared": false, "auWaiters": 1,
			"auKept": false, "auEnabled": false, "auPolling": true,
		})
	})

	t.Run("auth_ask_done", func(t *testing.T) {
		w := newServiceWorld(t)
		w.svc.ownerPoll = 10 * time.Millisecond
		w.ua.mu.Lock()
		w.ua.devicePoll = []larksyncwire.DevicePoll{
			{Status: larksyncwire.DevicePending},
			{Status: larksyncwire.DeviceDone, Token: larksyncwire.Token{AccessToken: "acc-meet", RefreshToken: "ref-meet",
				ExpiresAt: w.now().Add(2 * time.Hour), OpenID: "ou_owner", TenantKey: "t1", Name: "Owner",
				Scopes: []string{MeetingScope, scopeOffline}}},
		}
		w.ua.mu.Unlock()
		told := make(chan struct{}, 1)
		if _, err := w.svc.AskOwner(ctx, "ou_owner", [][]string{{MeetingScope}}, func() { told <- struct{}{} }); err != nil {
			t.Fatal(err)
		}
		select {
		case <-told:
		case <-time.After(5 * time.Second):
			t.Fatal("owner grant was not adopted")
		}
		st, err := w.svc.load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var found bool
		for _, b := range st.bindings {
			if b.BotID == larksyncwire.PrimaryBot && !b.pending() {
				found = true
				if b.Enabled {
					t.Fatalf("meeting grant enabled daily sync: %+v", b)
				}
			}
		}
		if !found {
			t.Fatal("meeting grant binding missing")
		}
		tr := newLarkTrace(t, dir, "auth", "auth_ask_done")
		tr.advanceMany([]string{"AskStarted", "AskDone"}, map[string]any{
			"auPhase": "ask_done", "auCase": "owner_authorized_not_daily_synced",
			"auPending": false, "auKept": true, "auWaiters": 0,
			"auEnabled": false, "auPolling": false,
		})
	})

	t.Run("auth_reg_done", func(t *testing.T) {
		w := newServiceWorld(t)
		w.addSyncBot(t, "bsync", "cli_old", larksyncwire.TierDocs)
		if _, err := w.svc.beginRegistration(ctx, "bsync", larksyncwire.TierDocs, "feishu", ""); err != nil {
			t.Fatal(err)
		}
		tr := newLarkTrace(t, dir, "auth", "auth_reg_done")
		tr.advance("RegBegin", map[string]any{
			"auPhase": "reg_begun", "auCase": "registration_begun",
			"auReg": "pending", "auRegPending": true, "auRegInterval": 5,
			"auRegTerminal": false, "auAppID": "none", "auRegion": "feishu",
		})
		w.reg.polls = []botcard.RegisterTicket{{Status: botcard.RegisterDone, AppID: "app1", AppSecret: "sec", Brand: "feishu"}}
		p, err := w.svc.pollRegistration(ctx, "bsync")
		if err != nil || !p.Done {
			t.Fatalf("pollRegistration done = %+v, %v", p, err)
		}
		tr.advance("RegDone", map[string]any{
			"auPhase": "reg_done", "auCase": "registration_done_app_ready",
			"auReg": "done", "auRegPending": false, "auRegInterval": 5,
			"auRegTerminal": false, "auAppID": "app1", "auRegion": "feishu",
			"auApproval": "ready",
		})
	})

	t.Run("auth_reg_failed_kept", func(t *testing.T) {
		w := newServiceWorld(t)
		w.addSyncBot(t, "bsync", "cli_old", larksyncwire.TierDocs)
		if _, err := w.svc.beginRegistration(ctx, "bsync", larksyncwire.TierDocs, "feishu", ""); err != nil {
			t.Fatal(err)
		}
		tr := newLarkTrace(t, dir, "auth", "auth_reg_failed_kept")
		tr.advance("RegBegin", map[string]any{
			"auPhase": "reg_begun", "auCase": "registration_begun",
			"auReg": "pending", "auRegPending": true, "auRegInterval": 5,
			"auRegTerminal": false, "auAppID": "none", "auRegion": "feishu",
		})
		w.reg.polls = []botcard.RegisterTicket{{Status: botcard.RegisterFailed, ErrorText: "denied"}}
		p, err := w.svc.pollRegistration(ctx, "bsync")
		if err != nil || p.Done || p.Error == "" {
			t.Fatalf("pollRegistration failed = %+v, %v", p, err)
		}
		tr.advance("RegFailed", map[string]any{
			"auPhase": "reg_failed", "auCase": "registration_failed_terminal_kept",
			"auReg": "failed", "auRegPending": true, "auRegInterval": 5,
			"auRegTerminal": true, "auAppID": "none", "auRegion": "feishu",
		})
		p, err = w.svc.pollRegistration(ctx, "bsync")
		if err != nil || p.Done || p.Error == "" {
			t.Fatalf("terminal kept poll = %+v, %v", p, err)
		}
		tr.advance("RegFailedKept", map[string]any{
			"auPhase": "reg_failed_kept", "auCase": "terminal_failure_kept_until_restart",
			"auReg": "failed", "auRegPending": true, "auRegInterval": 5,
			"auRegTerminal": true, "auAppID": "none", "auRegion": "feishu",
		})
	})

	t.Run("auth_pending_pruned", func(t *testing.T) {
		w := newServiceWorld(t)
		if err := w.svc.putPending(ctx, syncBinding{Key: pendingKey(larksyncwire.PrimaryBot), BotID: larksyncwire.PrimaryBot, AuthStartedAt: w.now().Add(-staleAuth - time.Minute)}); err != nil {
			t.Fatal(err)
		}
		w.svc.remind(ctx)
		st, err := w.svc.load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if st.binding(pendingKey(larksyncwire.PrimaryBot)) != nil {
			t.Fatal("expired pending binding was kept")
		}
		tr := newLarkTrace(t, dir, "auth", "auth_pending_pruned")
		tr.advance("PendingPrunedExpired", map[string]any{
			"auPhase": "pending_pruned", "auCase": "expired_pending_pruned",
			"auPending": false, "auExpired": true,
		})
	})

	t.Run("tenure_handover_lost_tenure", func(t *testing.T) {
		h := newHub(t, syncreadtest.NewClock(), "https://open.feishu.cn", true)
		h.ext.storage.Before = func(commit int) {
			if commit == 1 {
				h.store.changeOwner(larksyncwire.OwnerExtension)
			}
		}
		if err := h.svc.HandOver(ctx); !errors.Is(err, larksyncwire.ErrNotOwner) {
			t.Fatalf("concurrent HandOver = %v, want ErrNotOwner", err)
		}
		if h.owner() != larksyncwire.OwnerExtension || h.ext.job == nil {
			t.Fatalf("after lost tenure owner=%s job=%v", h.owner(), h.ext.job != nil)
		}
		tr := newLarkTrace(t, dir, "tenure", "tenure_handover_lost_tenure")
		tr.advanceMany([]string{"HandOverBegin", "HandOverLostTenure"}, map[string]any{
			"tnPhase": "refused", "tnCase": "not_owner", "tnOwner": "extension",
			"tnGen": 1, "tnHeld": false, "tnExtRunning": true, "tnAccounts": 0,
			"tnDigestOK": true, "tnRemoved": false, "tnMsgSeq": 0, "tnToldGen": 0,
			"tnToldSeq": 0, "tnBaseSeq": 0, "tnEmitted": 0, "tnRunState": "none",
			"tnRunGen": 0, "tnCommitted": false, "tnHostHealth": "ok",
			"tnRunHealth": "ok", "tnHealthAfter": "ok", "tnChatAt": 0,
			"tnFullAt": 0, "tnFollowOrder": "none", "tnFollowed": false,
			"tnSeqVal": 1, "tnSeqCalled": false, "tnTheirsSeq": 0,
		})
	})

	t.Run("tenure_takeback_seq_ours0_theirs1", func(t *testing.T) {
		h := newHub(t, syncreadtest.NewClock(), "https://open.feishu.cn", true)
		if err := h.svc.HandOver(ctx); err != nil {
			t.Fatalf("HandOver: %v", err)
		}
		if h.store.seq != 0 {
			t.Fatalf("initial hub seq = %d, want 0", h.store.seq)
		}
		tr := newLarkTrace(t, dir, "tenure", "tenure_takeback_seq_ours0_theirs1")
		tr.advanceMany([]string{"HandOverBegin", "HandOverVerify", "HandOverCommit", "HandOverResume"}, map[string]any{
			"tnPhase": "handed_over", "tnCase": "resumed", "tnOwner": "extension",
			"tnGen": 1, "tnHeld": false, "tnExtRunning": true, "tnAccounts": 1,
			"tnDigestOK": true, "tnRemoved": false, "tnMsgSeq": 0, "tnToldGen": 1,
			"tnToldSeq": 0, "tnBaseSeq": 0, "tnEmitted": 0, "tnRunState": "none",
			"tnRunGen": 0, "tnCommitted": false, "tnHostHealth": "ok",
			"tnRunHealth": "ok", "tnHealthAfter": "ok", "tnChatAt": 0,
			"tnFullAt": 0, "tnFollowOrder": "none", "tnFollowed": false,
			"tnSeqVal": 1, "tnSeqCalled": false, "tnTheirsSeq": 0,
		})
		theirs := syncstore.New(h.ext.storage, h.clk.Now)
		if err := theirs.For(h.key).Commit(ctx, nil, nil, []syncrun.Row{{Kind: syncrun.Chat, CanonicalKey: "c1", Payload: syncrun.RowPayload(`{}`)}}); err != nil {
			t.Fatalf("extension commit: %v", err)
		}
		tr.advance("ExtWriteSeq", map[string]any{"tnTheirsSeq": 1})
		if err := h.svc.TakeBack(ctx); err != nil {
			t.Fatalf("TakeBack: %v", err)
		}
		if h.store.seq != 1 {
			t.Fatalf("hub seq after takeback = %d, want 1", h.store.seq)
		}
		tr.advanceMany([]string{"TakeBackBegin", "TakeBackVerify", "TakeBackCommit"}, map[string]any{
			"tnPhase": "taken_back", "tnCase": "takeback_committed", "tnOwner": "builtin",
			"tnGen": 2, "tnHeld": false, "tnExtRunning": true, "tnAccounts": 0,
			"tnDigestOK": true, "tnRemoved": false, "tnMsgSeq": 0, "tnToldGen": 1,
			"tnToldSeq": 0, "tnBaseSeq": 0, "tnEmitted": 0, "tnRunState": "none",
			"tnRunGen": 0, "tnCommitted": false, "tnHostHealth": "ok",
			"tnRunHealth": "ok", "tnHealthAfter": "ok", "tnChatAt": 0,
			"tnFullAt": 0, "tnFollowOrder": "none", "tnFollowed": false,
			"tnSeqVal": 1, "tnSeqCalled": true, "tnTheirsSeq": 1,
		})
	})

	t.Run("runtime_delete_fail_drop_readopt", func(t *testing.T) {
		w := newServiceWorld(t)
		key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_df", "acc-df", "ref-df", 2*time.Hour)
		held, err := w.store.LarkSyncTenure(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.store.CommitLarkSyncRun(ctx, held, key, map[string]string{"drive": "1"}, nil, nil); err != nil {
			t.Fatal(err)
		}
		w.host.syncStore = &traceFailingDeleteStore{memSyncStore: w.store, failDelete: true}
		old := w.svc.runtime(key)
		old.markRevoked()
		w.svc.forget(ctx, key)
		if old.hasPendingCursorDelete() {
			t.Fatal("delete failure kept pending cursor flag")
		}
		if got := w.store.cursorsOf(key); got["drive"] != "1" {
			t.Fatalf("delete failure removed cursors: %v", got)
		}
		w.svc.rtMu.Lock()
		dropped := w.svc.runtimes[key] == nil
		w.svc.rtMu.Unlock()
		if !dropped {
			t.Fatal("runtime not dropped after failed cursor delete cleared flag")
		}
		w.host.syncStore = w.store
		w.adopt(t, larksyncwire.PrimaryBot, "ou_df", "acc-df2", "ref-df2", 2*time.Hour)
		fresh := w.svc.runtime(key)
		if fresh == old {
			t.Fatal("re-adopt reused dropped runtime")
		}
		tr := newLarkTrace(t, dir, "runtime", "runtime_delete_fail_drop_readopt")
		tr.advanceMany([]string{"DeleteBinding", "DeleteCursorsFail", "TryDropAllowed", "ReauthorizeDropped"}, map[string]any{
			"rtPhase": "idle", "rtCase": "reauthorized_after_drop", "rtMode": "none",
			"rtActiveRuns": 0, "rtHeld": false, "rtRevoked": false, "rtGen": 0,
			"rtRunGen": 0, "rtPendingDelete": false, "rtRefreshActive": 0,
			"rtCursors": "present", "rtCommitRefused": false, "rtHealth": "ok",
			"rtBinding": "present", "rtDropped": false, "rtCommitMu": "free",
		})
	})

	t.Run("runtime_delete_while_running", func(t *testing.T) {
		w := newServiceWorld(t)
		key, acc := w.adopt(t, larksyncwire.PrimaryBot, "ou_dr", "acc-dr", "ref-dr", 2*time.Hour)
		started := make(chan struct{})
		release := make(chan struct{})
		w.script(larksyncwire.PrimaryBot, acc, func(context.Context, syncread.Binding, func(context.Context) (string, error), map[string]string, syncread.Index) (syncread.Result, error) {
			close(started)
			<-release
			return syncread.Result{Cursors: map[string]string{"drive": "stale"}}, nil
		})
		errCh := make(chan error, 1)
		go func() { errCh <- w.svc.runSync(ctx, key) }()
		<-started
		if code, _ := w.do(t, "DELETE", "/api/v1/bots/feishu/sync/bindings/"+key, ""); code != 200 {
			t.Fatalf("delete while running = %d", code)
		}
		close(release)
		select {
		case err := <-errCh:
			if !errors.Is(err, errNoBinding) {
				t.Fatalf("revoked run = %v, want errNoBinding", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("revoked run did not finish")
		}
		if got := w.store.cursorsOf(key); len(got) != 0 {
			t.Fatalf("revoked run wrote cursors %v", got)
		}
		w.svc.rtMu.Lock()
		dropped := w.svc.runtimes[key] == nil
		w.svc.rtMu.Unlock()
		if !dropped {
			t.Fatal("runtime not dropped after revoked run released")
		}
		tr := newLarkTrace(t, dir, "runtime", "runtime_delete_while_running")
		tr.advanceMany([]string{"ClaimFull", "DeleteWhileRunning", "ForgetLocksMu", "ForgetDeletesWhileRunning", "RunCommitAfterForget", "TryDropAllowed"}, map[string]any{
			"rtPhase": "dropped", "rtCase": "runtime_dropped", "rtMode": "full",
			"rtActiveRuns": 0, "rtHeld": false, "rtRevoked": true, "rtGen": 1,
			"rtRunGen": 0, "rtPendingDelete": false, "rtRefreshActive": 0,
			"rtCursors": "deleted", "rtCommitRefused": true, "rtHealth": "ok",
			"rtBinding": "removed", "rtDropped": true, "rtCommitMu": "free",
		})
	})

	t.Run("sched_prune_not_due_due_both", func(t *testing.T) {
		w := newServiceWorld(t)
		key, acc := w.adopt(t, larksyncwire.PrimaryBot, "ou_pd", "acc-pd", "ref-pd", 2*time.Hour)
		if _, err := w.svc.change(ctx, func(st *syncState) error {
			b := st.binding(key)
			now := w.now()
			b.LastRunAt = now.Add(-time.Hour)
			b.NextRunAt = now.Add(-time.Hour)
			b.NextIMRunAt = now.Add(-time.Hour)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		w.svc.lastPrune = w.now()
		w.script(larksyncwire.PrimaryBot, acc, func(context.Context, syncread.Binding, func(context.Context) (string, error), map[string]string, syncread.Index) (syncread.Result, error) {
			return syncread.Result{Docs: []syncread.Doc{{Key: larksyncwire.KeyDoc + "d1", Kind: "docs", ObjToken: "d1", Title: "D", Revision: 1, Body: "# D"}}}, nil
		})
		w.svc.tickOnce(ctx)
		if len(w.kicks()) == 0 {
			t.Fatal("clean run after skipped prune did not kick")
		}
		tr := newLarkTrace(t, dir, "sched", "sched_prune_not_due_due_both")
		tr.advanceMany([]string{"TickStart", "PruneNotDue", "DueBoth", "RunCleanKick"}, map[string]any{
			"scPhase": "run_clean_kicked", "scCase": "clean_run_kicks_kb",
			"scRuns": 1, "scMode": "full", "scPruned": false,
			"scKick": true, "scClean": true,
		})
	})

	t.Run("auth_ask_replace_stop", func(t *testing.T) {
		w := newServiceWorld(t)
		w.svc.ownerPoll = 10 * time.Millisecond
		runCtx, cancelRun := context.WithCancel(ctx)
		defer cancelRun()
		w.host.runCtx = runCtx
		ctx1, cancel1 := context.WithCancel(ctx)
		defer cancel1()
		ctx2, cancel2 := context.WithCancel(ctx)
		defer cancel2()
		ctx3, cancel3 := context.WithCancel(ctx)
		defer cancel3()
		link1, err := w.svc.AskOwner(ctx1, "ou_owner", [][]string{{MeetingScope}}, nil)
		if err != nil || link1 == "" {
			t.Fatalf("first AskOwner = %q, %v", link1, err)
		}
		tr := newLarkTrace(t, dir, "auth", "auth_ask_replace_stop")
		tr.advance("AskStarted", map[string]any{
			"auPhase": "ask_started", "auCase": "owner_ask_started",
			"auPending": true, "auLinkShared": false, "auWaiters": 1,
			"auKept": false, "auEnabled": false, "auPolling": true,
		})
		link2, err := w.svc.AskOwner(ctx2, "ou_owner", [][]string{{MeetingScope}}, nil)
		if err != nil || link2 != link1 {
			t.Fatalf("second AskOwner = %q, %v", link2, err)
		}
		tr.advance("AskJoined", map[string]any{
			"auPhase": "ask_joined", "auCase": "covered_pending_ask_joined",
			"auPending": true, "auLinkShared": true, "auWaiters": 2,
			"auKept": false, "auEnabled": false, "auPolling": true,
		})
		w.advance(9 * time.Minute)
		link3, err := w.svc.AskOwner(ctx3, "ou_owner", [][]string{{MeetingScope}}, nil)
		if err != nil || link3 == "" {
			t.Fatalf("third AskOwner = %q, %v", link3, err)
		}
		tr.advance("AskReplaced", map[string]any{
			"auPhase": "ask_replaced", "auCase": "covering_ask_replaces_older_moves_waiters",
			"auPending": true, "auLinkShared": false, "auWaiters": 3,
			"auKept": false, "auEnabled": false, "auPolling": true,
		})
		cancel1()
		cancel2()
		cancel3()
		deadline := time.Now().Add(5 * time.Second)
		for {
			w.svc.ownerMu.Lock()
			gone := w.svc.ownerAsk == nil
			w.svc.ownerMu.Unlock()
			if gone {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("last waiter did not stop polling")
			}
			runtime.Gosched()
		}
		st, err := w.svc.load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if st.binding(ownerAskKey) == nil {
			t.Fatal("pending owner ask was not kept after polling stopped")
		}
		tr.advance("AskStopped", map[string]any{
			"auPhase": "ask_stopped", "auCase": "last_waiter_stops_polling_keeps_pending",
			"auPending": true, "auPolling": false, "auWaiters": 0,
			"auKept": false, "auEnabled": false, "auLinkShared": false,
		})
	})

	t.Run("auth_adopt_new_enabled", func(t *testing.T) {
		w := newServiceWorld(t)
		key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_an", "acc-an", "ref-an", 2*time.Hour)
		if b := w.binding(t, key); !b.Enabled {
			t.Fatalf("new adopt binding enabled=%v", b.Enabled)
		}
		tr := newLarkTrace(t, dir, "auth", "auth_adopt_new_enabled")
		tr.advance("AdoptNewEnabled", map[string]any{
			"auPhase": "adopt_new_enabled", "auCase": "adopted_new_enabled",
			"auPending": false, "auBound": true, "auEnabled": true,
		})
	})

	t.Run("auth_adopt_never_run_enabled", func(t *testing.T) {
		w := newServiceWorld(t)
		key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_nr", "acc-nr", "ref-nr", 2*time.Hour)
		if _, err := w.svc.change(ctx, func(st *syncState) error {
			st.binding(key).Enabled = false
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		w.adopt(t, larksyncwire.PrimaryBot, "ou_nr", "acc-nr2", "ref-nr2", 2*time.Hour)
		if b := w.binding(t, key); !b.Enabled {
			t.Fatalf("never-run binding stayed disabled=%v", b.Enabled)
		}
		tr := newLarkTrace(t, dir, "auth", "auth_adopt_never_run_enabled")
		tr.advance("AdoptNeverRunEnabled", map[string]any{
			"auPhase": "adopt_never_run_enabled", "auCase": "disabled_never_run_reenabled",
			"auPending": false, "auBound": true, "auEnabled": true,
		})
	})

	t.Run("auth_adopt_already_run_disabled", func(t *testing.T) {
		w := newServiceWorld(t)
		key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_ar", "acc-ar", "ref-ar", 2*time.Hour)
		if _, err := w.svc.change(ctx, func(st *syncState) error {
			b := st.binding(key)
			b.Enabled = false
			b.LastRunAt = w.now().Add(-time.Hour)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		w.adopt(t, larksyncwire.PrimaryBot, "ou_ar", "acc-ar2", "ref-ar2", 2*time.Hour)
		if b := w.binding(t, key); b.Enabled || b.LastRunAt.IsZero() {
			t.Fatalf("already-run binding enabled=%v lastRun=%v", b.Enabled, b.LastRunAt)
		}
		tr := newLarkTrace(t, dir, "auth", "auth_adopt_already_run_disabled")
		tr.advance("AdoptAlreadyRunDisabled", map[string]any{
			"auPhase": "adopt_already_run_disabled", "auCase": "disabled_already_run_not_reenabled",
			"auPending": false, "auBound": true, "auEnabled": false, "auHasRun": true,
		})
	})
}
