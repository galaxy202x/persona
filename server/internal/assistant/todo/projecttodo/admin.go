package projecttodo

// Admin commands of project-scoped integration to-dos: routes the owner's full device credential reaches, one store
// transaction each. A ptc_ principal never reaches them. Host-side facts (the ledger, ledger.lock, outbox.lock,
// catchup.jsonl, release intents) stay on the host: these commands take only their digests. The catch-up lock window
// has no route here (it stays a store-only function).

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// AdminRoutes registers the admin commands through handle.
func AdminRoutes(h Host, handle func(pattern string, fn http.HandlerFunc)) {
	c := &server{h: h}
	for pattern, fn := range c.adminTable() {
		handle(pattern, c.admin(fn))
	}
}

// adminFn is one command: the request (store, decoded by the command itself) and the reply.
type adminFn func(ctx context.Context, d *db.DB, r *http.Request, actor string) (any, error)

// admin is the shared entry: full device only (never a ptc_ principal, never an extension), the store, then fn.
func (c *server) admin(fn adminFn) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		role := r.Header.Get(assistantwire.RoleHeader)
		if role != "full" || r.Header.Get(assistantwire.ExtensionHeader) != "" {
			writePTError(w, ptErr(http.StatusForbidden, "owner_only", "route", false))
			return
		}
		d, ok := c.store()
		if !ok {
			writePTError(w, ptErr(http.StatusServiceUnavailable, "store_unavailable", "route", true))
			return
		}
		ensureNotesKey(d, c.h.ManagerID()) // the 0600 key file may have been created since the start (noteskey.go)
		actor := r.Header.Get(assistantwire.DeviceNameHeader)
		if actor == "" {
			actor = "owner-device"
		}
		if len(actor) > 128 {
			actor = actor[:128]
		}
		out, err := fn(r.Context(), d, r, actor)
		if err != nil {
			if pe, ok := db.AsProjectTodoError(err); ok {
				writePTError(w, pe)
				return
			}
			if _, bad := err.(*json.SyntaxError); bad || err == errBadBody {
				writePTError(w, ptErr(http.StatusBadRequest, "invalid_body", "admin", false))
				return
			}
			c.h.Logf("project todo admin %s: %v", r.URL.Path, err)
			writePTError(w, ptErr(http.StatusServiceUnavailable, "store_error", "admin", true))
			return
		}
		writeJSONStatus(w, http.StatusOK, out)
	}
}

var errBadBody = &json.UnmarshalTypeError{Value: "body"}

func body[T any](w http.ResponseWriter, r *http.Request) (T, error) {
	var v T
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return v, errBadBody
	}
	return v, nil
}

// The admin route prefix and patterns (assistantwire.ProjectTodoAdminRoutes lists the same).
const adminBase = "/api/v1/project-todos-admin/scopes"

func (c *server) adminTable() map[string]adminFn {
	scope := func(r *http.Request) string { return r.PathValue("scope") }
	var w http.ResponseWriter // body() only uses w for MaxBytesReader; nil is accepted there
	return map[string]adminFn{
		"POST " + adminBase: func(ctx context.Context, d *db.DB, r *http.Request, actor string) (any, error) {
			in, err := body[struct{ Project, Namespace string }](w, r)
			if err != nil || in.Project == "" || in.Namespace == "" {
				return nil, errBadBody
			}
			return scopeOut(d.CreateProjectTodoScope(ctx, in.Project, in.Namespace, c.h.ManagerID(), actor))
		},
		"GET " + adminBase + "/{scope}": func(ctx context.Context, d *db.DB, r *http.Request, _ string) (any, error) {
			return scopeOut(d.ProjectTodoScopeByID(ctx, scope(r)))
		},
		"POST " + adminBase + "/{scope}/credentials": func(ctx context.Context, d *db.DB, r *http.Request, actor string) (any, error) {
			in, err := body[struct{ Role string }](w, r)
			if err != nil {
				return nil, err
			}
			id, token, err := d.IssueProjectTodoCredential(ctx, scope(r), in.Role, actor)
			return map[string]any{"credential_id": id, "token": token, "shown_once": true}, err
		},
		"POST " + adminBase + "/{scope}/credentials/{credential}/revoke": func(ctx context.Context, d *db.DB, r *http.Request, actor string) (any, error) {
			return map[string]any{"revoked": true}, d.RevokeProjectTodoCredential(ctx, r.PathValue("credential"), actor)
		},
		"POST " + adminBase + "/{scope}/freeze": func(ctx context.Context, d *db.DB, r *http.Request, actor string) (any, error) {
			in, err := body[struct {
				Freeze db.FreezeRecord `json:"freeze"`
				SSha   string          `json:"s_sha"`
			}](w, r)
			if err != nil {
				return nil, err
			}
			return scopeOut(d.FreezeProjectTodoScope(ctx, scope(r), in.Freeze, in.SSha, actor))
		},
		"POST " + adminBase + "/{scope}/adopt": func(ctx context.Context, d *db.DB, r *http.Request, actor string) (any, error) {
			in, err := body[struct {
				Key   string `json:"key"`
				Title string `json:"title"` // the frozen entry's title, as the admin read it; verification then checks it
				FSha  string `json:"f_sha"`
				SSha  string `json:"s_sha"`
			}](w, r)
			if err != nil || in.Title == "" {
				return nil, errBadBody
			}
			return c.adopt(ctx, d, scope(r), in.Key, in.Title, in.FSha, in.SSha, actor)
		},
		"GET " + adminBase + "/{scope}/adopt-evidence": func(ctx context.Context, d *db.DB, r *http.Request, _ string) (any, error) {
			ev, err := d.ListAdoptEvidence(ctx, scope(r))
			out := make([]map[string]any, 0, len(ev))
			for _, e := range ev {
				out = append(out, map[string]any{"evidence_id": e.ID, "n": e.N, "source_key": e.SourceKey, "origin_ref": e.OriginRef,
					"todo_id": e.TodoID, "instance_id": e.InstanceID, "revision": e.Revision, "f_sha": e.FSha, "s_sha": e.SSha, "entry_sha": e.EntrySha})
			}
			return map[string]any{"evidence": out}, err
		},
		"POST " + adminBase + "/{scope}/verify": func(ctx context.Context, d *db.DB, r *http.Request, actor string) (any, error) {
			in, err := body[struct {
				Ledger map[string]db.LedgerEntryFacts `json:"ledger"`
				Seal   db.SealRecord                  `json:"seal"`
			}](w, r)
			if err != nil {
				return nil, err
			}
			var out db.VerifyResult
			err = c.boundToMemory(ctx, d, scope(r), func(vis map[string]db.ProjectTodoSnap) error {
				out, err = d.VerifyProjectTodoScope(ctx, scope(r), in.Ledger, in.Seal, vis, actor)
				return err
			})
			return out, err
		},
		"POST " + adminBase + "/{scope}/verify/{seq}/approve": func(ctx context.Context, d *db.DB, r *http.Request, actor string) (any, error) {
			seq, err := strconv.ParseInt(r.PathValue("seq"), 10, 64)
			if err != nil {
				return nil, errBadBody
			}
			in, err := body[struct {
				ReportSha string `json:"report_sha"`
			}](w, r)
			if err != nil {
				return nil, err
			}
			return map[string]any{"approved": seq}, d.ApproveProjectTodoVerification(ctx, scope(r), seq, in.ReportSha, actor)
		},
		"POST " + adminBase + "/{scope}/enable": func(ctx context.Context, d *db.DB, r *http.Request, actor string) (any, error) {
			in, err := body[struct {
				Ledger map[string]db.LedgerEntryFacts `json:"ledger"`
				FSha   string                         `json:"f_sha"`
				Seal   db.SealRecord                  `json:"seal"`
			}](w, r)
			if err != nil {
				return nil, err
			}
			if err := c.boundToMemory(ctx, d, scope(r), func(vis map[string]db.ProjectTodoSnap) error {
				return d.EnableProjectTodoScope(ctx, scope(r), in.Ledger, in.FSha, in.Seal, vis, actor)
			}); err != nil {
				return nil, err
			}
			return scopeOut(d.ProjectTodoScopeByID(ctx, scope(r)))
		},
		"POST " + adminBase + "/{scope}/open-delivery": func(ctx context.Context, d *db.DB, r *http.Request, actor string) (any, error) {
			in, err := body[struct {
				EntryEvidenceSha string `json:"entry_evidence_sha"`
			}](w, r)
			if err != nil {
				return nil, err
			}
			if err := d.OpenProjectTodoDelivery(ctx, scope(r), in.EntryEvidenceSha, actor); err != nil {
				return nil, err
			}
			return scopeOut(d.ProjectTodoScopeByID(ctx, scope(r)))
		},
		"POST " + adminBase + "/{scope}/stop": func(ctx context.Context, d *db.DB, r *http.Request, actor string) (any, error) {
			in, err := body[struct {
				EvidenceSha string `json:"evidence_sha"`
			}](w, r)
			if err != nil {
				return nil, err
			}
			return scopeOut(d.StopProjectTodoScope(ctx, scope(r), actor, in.EvidenceSha))
		},
		"POST " + adminBase + "/{scope}/mark-stopped": func(ctx context.Context, d *db.DB, r *http.Request, actor string) (any, error) {
			in, err := body[struct {
				HandoverEvidenceSha string `json:"handover_evidence_sha"`
			}](w, r)
			if err != nil {
				return nil, err
			}
			if err := d.MarkProjectTodoStopped(ctx, scope(r), in.HandoverEvidenceSha, actor); err != nil {
				return nil, err
			}
			return scopeOut(d.ProjectTodoScopeByID(ctx, scope(r)))
		},
		"POST " + adminBase + "/{scope}/finalizations": func(ctx context.Context, d *db.DB, r *http.Request, actor string) (any, error) {
			f, err := finalizationOf(w, r)
			if err != nil {
				return nil, err
			}
			res, err := d.RegisterFinalization(ctx, scope(r), f, actor)
			return map[string]any{"outcome": res.Outcome, "code": res.Code, "fence": res.Fence}, err
		},
		"POST " + adminBase + "/{scope}/finalizations/check": func(ctx context.Context, d *db.DB, r *http.Request, actor string) (any, error) {
			f, err := finalizationOf(w, r)
			if err != nil {
				return nil, err
			}
			res, err := d.CheckFinalization(ctx, scope(r), f, actor)
			return map[string]any{"outcome": res.Outcome, "code": res.Code, "fence": res.Fence}, err
		},
		"POST " + adminBase + "/{scope}/handover-export": func(ctx context.Context, d *db.DB, r *http.Request, actor string) (any, error) {
			in, err := body[struct {
				Kind string `json:"kind"`
			}](w, r)
			if err != nil {
				return nil, err
			}
			var out *db.HandoverExport
			err = c.boundToMemory(ctx, d, scope(r), func(vis map[string]db.ProjectTodoSnap) error {
				out, err = d.ExportHandover(ctx, scope(r), in.Kind, vis, actor)
				return err
			})
			return out, err
		},
		"POST " + adminBase + "/{scope}/approvals": func(ctx context.Context, d *db.DB, r *http.Request, actor string) (any, error) {
			in, err := body[struct {
				K              int64  `json:"k"`
				R              int64  `json:"r"`
				FinalizeDigest string `json:"finalize_digest"`
				E2Digest       string `json:"e2_digest"`
				FactsDigest    string `json:"facts_digest"`
				PrevApproval   string `json:"prev_approval_digest"`
				PlanDigest     string `json:"plan_digest"`
			}](w, r)
			if err != nil {
				return nil, err
			}
			a, err := d.RegisterApproval(ctx, scope(r), db.Approval{K: in.K, R: in.R, FinalizeDigest: in.FinalizeDigest, E2Digest: in.E2Digest,
				FactsDigest: in.FactsDigest, PrevApproval: in.PrevApproval, PlanDigest: in.PlanDigest}, actor)
			return map[string]any{"k": a.K, "r": a.R, "approval_digest": a.Digest}, err
		},
		"GET " + adminBase + "/{scope}/approvals/{digest}": func(ctx context.Context, d *db.DB, r *http.Request, _ string) (any, error) {
			reason, err := d.ApprovalStatus(ctx, scope(r), r.PathValue("digest"))
			return map[string]any{"valid": reason == "", "reason": reason, "advisory": "only the in-lock check of a write or release decides"}, err
		},
		"POST " + adminBase + "/{scope}/owner": func(ctx context.Context, d *db.DB, r *http.Request, _ string) (any, error) {
			in, err := body[struct {
				OwnerID string `json:"owner_id"`
			}](w, r)
			if err != nil || in.OwnerID == "" || len(in.OwnerID) > 128 {
				return nil, errBadBody
			}
			epoch, err := d.AcquireReleaseOwnership(ctx, scope(r), in.OwnerID)
			return map[string]any{"owner_id": in.OwnerID, "owner_epoch": epoch}, err
		},
		"POST " + adminBase + "/{scope}/release": func(ctx context.Context, d *db.DB, r *http.Request, _ string) (any, error) {
			in, err := body[struct {
				OwnerID        string `json:"owner_id"`
				Epoch          int64  `json:"owner_epoch"`
				IntentSha      string `json:"release_intent_sha"`
				ApprovalDigest string `json:"approval_digest"`
				Round          int64  `json:"round"`
				FinalizeDigest string `json:"finalize_digest"`
				HostChecksSha  string `json:"host_checks_sha"`
			}](w, r)
			if err != nil {
				return nil, err
			}
			err = d.ReleaseProjectTodoScope(ctx, scope(r), db.ReleaseRequest{Owner: in.OwnerID, Epoch: in.Epoch, IntentSha: in.IntentSha,
				ApprovalDigest: in.ApprovalDigest, Round: in.Round, FinalizeDigest: in.FinalizeDigest, HostChecksSha: in.HostChecksSha})
			return map[string]any{"phase": "ledger_released", "release_intent_sha": in.IntentSha}, err
		},
		"POST " + adminBase + "/{scope}/release-verify": func(ctx context.Context, d *db.DB, r *http.Request, _ string) (any, error) {
			in, err := body[struct {
				N         int64  `json:"n"`
				IntentSha string `json:"release_intent_sha"`
				Verifier  string `json:"verifier"`
			}](w, r)
			if err != nil || in.Verifier == "" {
				return nil, errBadBody
			}
			v, err := d.VerifyReleaseIntent(ctx, scope(r), in.N, in.IntentSha, in.Verifier)
			return map[string]any{"n": in.N, "outcome": v.Outcome, "owner_epoch": v.Epoch, "verify_audit_ref": v.AuditRef}, err
		},
		"GET " + adminBase + "/{scope}/integrity": func(ctx context.Context, d *db.DB, r *http.Request, _ string) (any, error) {
			items, err := d.ProjectTodoIntegrity(ctx, scope(r))
			return map[string]any{"items": items}, err
		},
		"POST " + adminBase + "/{scope}/integrity/decide": func(ctx context.Context, d *db.DB, r *http.Request, actor string) (any, error) {
			in, err := body[struct {
				Item     string `json:"item"`
				Decision string `json:"decision"`
				Note     string `json:"note"`
			}](w, r)
			if err != nil {
				return nil, err
			}
			return map[string]any{"decided": in.Item}, d.DecideProjectTodoIntegrity(ctx, scope(r), in.Item, in.Decision, in.Note, actor)
		},
		"POST " + adminBase + "/{scope}/catchup-window/open": func(ctx context.Context, d *db.DB, r *http.Request, _ string) (any, error) {
			in, err := body[db.ClaimOpen](w, r)
			if err != nil {
				return nil, err
			}
			c, err := d.OpenCatchupClaim(ctx, scope(r), in)
			if err == nil && c == nil { // closure mode: validated, nothing held
				return map[string]any{"mode": db.CatchupClosure, "validated": true, "claim": nil}, nil
			}
			return map[string]any{"claim": c}, err
		},
		"POST " + adminBase + "/{scope}/catchup-window/resume": func(ctx context.Context, d *db.DB, r *http.Request, _ string) (any, error) {
			in, err := body[claimCall](w, r)
			if err != nil {
				return nil, err
			}
			c, err := d.ResumeCatchupClaim(ctx, scope(r), in.ClaimID, in.OwnerID, in.Epoch)
			return map[string]any{"claim": c}, err
		},
		"POST " + adminBase + "/{scope}/catchup-window/close": func(ctx context.Context, d *db.DB, r *http.Request, _ string) (any, error) {
			in, err := body[claimCall](w, r)
			if err != nil {
				return nil, err
			}
			c, err := d.CloseCatchupClaim(ctx, scope(r), in.ClaimID, in.OwnerID, in.Epoch, in.CloseReason)
			return map[string]any{"claim": c}, err
		},
		"GET " + adminBase + "/{scope}/catchup-window": func(ctx context.Context, d *db.DB, r *http.Request, _ string) (any, error) {
			c, err := d.CatchupClaimStatus(ctx, scope(r), "")
			return map[string]any{"claim": c}, err
		},
		"GET " + adminBase + "/{scope}/catchup-window/{claim}": func(ctx context.Context, d *db.DB, r *http.Request, _ string) (any, error) {
			c, err := d.CatchupClaimStatus(ctx, scope(r), r.PathValue("claim"))
			return map[string]any{"claim": c}, err
		},
		"GET " + adminBase + "/{scope}/export": func(ctx context.Context, d *db.DB, r *http.Request, _ string) (any, error) {
			return d.ExportProjectTodoScope(ctx, scope(r))
		},
	}
}

// boundToMemory runs fn holding the to-do writer with the memory snapshots of the scope's to-dos: fn's transaction
// binds each row to its snapshot; a snapshot_moved is retried once, a verdict that cannot be told refused.
func (c *server) boundToMemory(ctx context.Context, d *db.DB, scopeID string, fn func(map[string]db.ProjectTodoSnap) error) error {
	c.h.Writer().Lock()
	defer c.h.Writer().Unlock()
	for try := 0; ; try++ {
		ids, err := d.ProjectTodoIDsOfScope(ctx, scopeID)
		if err != nil {
			return err
		}
		vis, untold, err := c.snaps(ctx, ids)
		if err != nil {
			return err
		}
		if untold {
			return ptErr(http.StatusServiceUnavailable, "visibility_unknown", "admin", true)
		}
		err = fn(vis)
		if pe, ok := db.AsProjectTodoError(err); !ok || pe.Code != "snapshot_moved" || try == 1 {
			return err
		}
	}
}

// claimCall is a catchup-window resume or close.
type claimCall struct {
	ClaimID     string `json:"claim_id"`
	OwnerID     string `json:"owner_id"`
	Epoch       int64  `json:"owner_epoch"`
	CloseReason string `json:"close_reason"`
}

func finalizationOf(w http.ResponseWriter, r *http.Request) (db.Finalization, error) {
	in, err := body[struct {
		Round     int64  `json:"round"`
		Attempt   int64  `json:"attempt"`
		AttemptID string `json:"attempt_id"`
		Digest    string `json:"digest"`
		PrevSha   string `json:"prev_sha256"`
	}](w, r)
	return db.Finalization{Round: in.Round, Attempt: in.Attempt, AttemptID: in.AttemptID, Digest: in.Digest, PrevSha: in.PrevSha}, err
}

func scopeOut(s *db.ProjectTodoScope, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return map[string]any{"scope_id": s.ID, "project": s.Project, "namespace": s.Namespace, "status": s.Status, "phase": s.Phase,
		"delivery_gate": s.Gate, "generation": s.Generation, "binding_id": s.ActiveBinding, "manager_id": s.ManagerID,
		"scope_digest": s.Digest, "enabled_once": s.EnabledOnce}, nil
}

// adopt is the owner's adopt of one frozen entry: the to-do writer → the store's single adopt transaction → memory →
// projection → refresh.
func (c *server) adopt(ctx context.Context, d *db.DB, scopeID, key, title, fSha, sSha, actor string) (any, error) {
	c.h.Writer().Lock()
	now := time.Now().UTC()
	res, err := d.CreateProjectTodo(ctx, db.ProjectTodoCreate{SourceKey: key, Title: title, Row: db.TodoRow{ID: "todo_" + randomHex(8),
		CreatedAt: now, UpdatedAt: now}, Adopt: &db.ProjectTodoAdopt{ScopeID: scopeID, FSha: fSha, SSha: sSha, Actor: actor}})
	if err != nil {
		c.h.Writer().Unlock()
		return nil, err
	}
	opKey := ""
	if res.Created != nil {
		if err := settle(ctx, func(ctx context.Context) error {
			sc, err := d.ProjectTodoScopeByID(ctx, scopeID)
			if err == nil {
				opKey = db.OpKey(sc.ActiveBinding, "adopt:"+key)
			}
			return err
		}); err != nil {
			c.h.Logf("project todo: projection adopt:%s: %v", key, err)
		}
		c.h.AddRow(context.WithoutCancel(ctx), *res.Created)
		if opKey != "" {
			c.register(ctx, d, opKey, "projected")
		}
	}
	c.h.Writer().Unlock()
	if opKey != "" {
		c.ptScheduleRefresh(ctx, d, opKey)
	}
	return map[string]any{"evidence_id": res.EvidenceID, "outcome": res.Op.Outcome, "result": res.Op.Result}, nil
}
