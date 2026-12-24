package db

// The store side of the project-todo admin commands: scope and credential issue, freeze, adopt checks, enable
// verification rounds, enable, open delivery, stop, the finalization chain and its fence, catch-up approvals and their
// validity, release ownership, the catch-up lock window, release and its verification, integrity items and decisions,
// and the management export. Host-side facts (the ledger, ledger.lock, outbox.lock, catchup.jsonl, release intents)
// never reach this package; commands that depend on them take their digests as arguments and the caller attests them.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func adminErr(status int, code string) *ProjectTodoError {
	return &ProjectTodoError{Status: status, Code: code, Layer: "admin"}
}

// --- scope and credentials ---

// CreateProjectTodoScope makes a pending scope with a fresh binding.
func (d *DB) CreateProjectTodoScope(ctx context.Context, project, namespace, manager, actor string) (*ProjectTodoScope, error) {
	id, binding := "pts_"+randomHex(16), "ptb_"+randomHex(16)
	digest := ScopeDigest(project, namespace, binding, manager)
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO project_todo_scopes (scope_id, project, namespace, active_binding_id, manager_id, scope_digest)
			VALUES ($1, $2, $3, $4, $5, $6)`, id, project, namespace, binding, manager, digest); err != nil {
			return err
		}
		if err := appendCutover(ctx, tx, id, "pending", 1, actor, digest); err != nil {
			return err
		}
		return auditTx(ctx, tx, id, "scope_created", actor, map[string]any{"binding_id": binding, "scope_digest": digest})
	})
	if err != nil {
		return nil, err
	}
	return d.ProjectTodoScopeByID(ctx, id)
}

// ProjectTodoScopeByID reads one scope without locks.
func (d *DB) ProjectTodoScopeByID(ctx context.Context, id string) (*ProjectTodoScope, error) {
	return scanScope(d.pool.QueryRow(ctx, `SELECT `+scopeCols+` FROM project_todo_scopes WHERE scope_id = $1`, id))
}

// IssueProjectTodoCredential makes a ptc_ credential of role for the scope's active binding and returns the token once.
func (d *DB) IssueProjectTodoCredential(ctx context.Context, scopeID, role, actor string) (credentialID, token string, err error) {
	if role != ProjectTodoWriter && role != ProjectTodoReader {
		return "", "", adminErr(400, "invalid_role")
	}
	token, hash := NewProjectTodoToken()
	credentialID = "ptk_" + randomHex(16)
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		s, err := lockScope(ctx, tx, scopeID, true)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO project_todo_credentials (credential_id, scope_id, binding_id, role, token_hash)
			VALUES ($1, $2, $3, $4, $5)`, credentialID, s.ID, s.ActiveBinding, role, hash); err != nil {
			return err
		}
		return auditTx(ctx, tx, s.ID, "credential_issued", actor, map[string]any{"credential_id": credentialID, "role": role})
	})
	return credentialID, token, err
}

// RevokeProjectTodoCredential revokes a credential; in-flight writes holding its row FOR SHARE finish first.
func (d *DB) RevokeProjectTodoCredential(ctx context.Context, credentialID, actor string) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		var scope string
		err := tx.QueryRow(ctx, `UPDATE project_todo_credentials SET revoked_at = coalesce(revoked_at, clock_timestamp())
			WHERE credential_id = $1 RETURNING scope_id`, credentialID).Scan(&scope)
		if errors.Is(err, pgx.ErrNoRows) {
			return adminErr(404, "credential_unknown")
		}
		if err != nil {
			return err
		}
		return auditTx(ctx, tx, scope, "credential_revoked", actor, map[string]any{"credential_id": credentialID})
	})
}

func appendCutover(ctx context.Context, tx pgx.Tx, scope, phase string, generation int64, actor, evidence string) error {
	_, err := tx.Exec(ctx, `INSERT INTO project_todo_cutover (scope_id, seq, phase, generation, by_actor, evidence_sha256)
		VALUES ($1, coalesce((SELECT max(seq) FROM project_todo_cutover WHERE scope_id = $1), 0) + 1, $2, $3, $4, $5)`,
		scope, phase, generation, actor, evidence)
	return err
}

// advancePhase moves the scope (locked FOR UPDATE) to phase with generation+1 and the status and gate given, and logs it.
func advancePhase(ctx context.Context, tx pgx.Tx, s *ProjectTodoScope, phase, status, gate, actor, evidence string) error {
	if _, err := tx.Exec(ctx, `UPDATE project_todo_scopes SET phase = $2, status = $3, delivery_gate = $4, generation = generation + 1
		WHERE scope_id = $1`, s.ID, phase, status, gate); err != nil {
		return err
	}
	if err := appendCutover(ctx, tx, s.ID, phase, s.Generation+1, actor, evidence); err != nil {
		return err
	}
	s.Phase, s.Status, s.Gate, s.Generation = phase, status, gate, s.Generation+1
	return auditTx(ctx, tx, s.ID, "phase", actor, map[string]any{"phase": phase, "generation": s.Generation, "evidence_sha256": evidence})
}

// --- freeze ---

// FreezeEntry is one frozen ledger entry.
type FreezeEntry struct {
	Sha   string `json:"sha"`
	State string `json:"state"` // open, resolved, other, unknown
}

// FreezeRecord is the frozen ledger's evidence and the owner's scope split S.
type FreezeRecord struct {
	FSha    string                 `json:"f_sha"`
	Entries map[string]FreezeEntry `json:"entries"` // by decimal n
	A       []int                  `json:"A"`
	X       []int                  `json:"X"`
	O       []int                  `json:"O"`
}

// ScopeSplitDigest is S_sha: the canonical {A, X, O}, each sorted ascending.
func ScopeSplitDigest(a, x, o []int) string {
	sorted := func(v []int) []int { c := append([]int{}, v...); sort.Ints(c); return c }
	return DigestOf(map[string]any{"A": sorted(a), "X": sorted(x), "O": sorted(o)})
}

// FreezeProjectTodoScope moves pending -> frozen with the frozen ledger's evidence; S must split F exactly (A ∪ X ∪ O =
// F, pairwise disjoint, other/unknown only in X, A only open entries).
func (d *DB) FreezeProjectTodoScope(ctx context.Context, scopeID string, f FreezeRecord, sSha, actor string) (*ProjectTodoScope, error) {
	if !ValidHex64(f.FSha) || !ValidHex64(sSha) {
		return nil, adminErr(400, "invalid_digest")
	}
	if ScopeSplitDigest(f.A, f.X, f.O) != sSha {
		return nil, adminErr(409, "s_sha_mismatch")
	}
	seen := map[int]string{}
	for set, ns := range map[string][]int{"A": f.A, "X": f.X, "O": f.O} {
		for _, n := range ns {
			if prev, dup := seen[n]; dup {
				return nil, adminErr(409, "split_overlap:"+prev+"/"+set)
			}
			seen[n] = set
			e, ok := f.Entries[strconv.Itoa(n)]
			if !ok {
				return nil, adminErr(409, "split_not_in_f")
			}
			if (e.State == "other" || e.State == "unknown") && set != "X" {
				return nil, adminErr(409, "split_other_not_excluded")
			}
			if set == "A" && e.State != "open" {
				return nil, adminErr(409, "split_adopt_not_open")
			}
		}
	}
	for k, e := range f.Entries {
		n, err := strconv.Atoi(k)
		if err != nil || n < 1 || n > 999999999 || strconv.Itoa(n) != k || !ValidHex64(e.Sha) {
			return nil, adminErr(400, "invalid_entry")
		}
		if _, ok := seen[n]; !ok {
			return nil, adminErr(409, "split_misses_f")
		}
	}
	items := CanonicalJSON(f)
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		s, err := lockScope(ctx, tx, scopeID, true)
		if err != nil {
			return err
		}
		if s.Phase != "pending" {
			if s.Phase == "frozen" && s.FreezeFSha == f.FSha && s.FreezeSSha == sSha {
				return nil // idempotent re-run
			}
			return adminErr(409, "phase_not_pending")
		}
		if _, err := tx.Exec(ctx, `UPDATE project_todo_scopes SET freeze_f_sha = $2, freeze_s_sha = $3, freeze_items = $4 WHERE scope_id = $1`,
			s.ID, f.FSha, sSha, items); err != nil {
			return err
		}
		return advancePhase(ctx, tx, s, "frozen", ProjectTodoPending, "closed", actor, Sha256Hex(items))
	})
	if err != nil {
		return nil, err
	}
	return d.ProjectTodoScopeByID(ctx, scopeID)
}

func freezeOf(s *ProjectTodoScope) (FreezeRecord, error) {
	var f FreezeRecord
	if len(s.FreezeItems) == 0 {
		return f, adminErr(409, "not_frozen")
	}
	err := json.Unmarshal(s.FreezeItems, &f)
	return f, err
}

func checkAdoptFreeze(s *ProjectTodoScope, a *ProjectTodoAdopt, key string) error {
	if a.FSha != s.FreezeFSha || a.SSha != s.FreezeSSha {
		return adminErr(409, "freeze_mismatch")
	}
	f, err := freezeOf(s)
	if err != nil {
		return err
	}
	n, _ := strconv.Atoi(strings.TrimPrefix(key, "ledger-issue:"))
	inA := false
	for _, v := range f.A {
		inA = inA || v == n
	}
	if !inA {
		return adminErr(409, "not_in_adopt_set")
	}
	if e := f.Entries[strconv.Itoa(n)]; e.State != "open" {
		return adminErr(409, "entry_not_open")
	}
	return nil
}

func adoptEntrySha(s *ProjectTodoScope, n int) string {
	f, err := freezeOf(s)
	if err != nil {
		return ""
	}
	return f.Entries[strconv.Itoa(n)].Sha
}

// AdoptEvidence is one adopt evidence row.
type AdoptEvidence struct {
	ID, ScopeID, SourceKey, OriginRef, TodoID, InstanceID, FSha, SSha, EntrySha string
	N                                                                           int
	Revision                                                                    int64
}

func readAdoptEvidence(ctx context.Context, tx pgx.Tx, scope, key string) (*AdoptEvidence, error) {
	var e AdoptEvidence
	err := tx.QueryRow(ctx, `SELECT evidence_id, scope_id, source_key, origin_ref, todo_id, instance_id, f_sha, s_sha, entry_sha, n, revision
		FROM project_todo_adopt_evidence WHERE scope_id = $1 AND source_key = $2`, scope, key).
		Scan(&e.ID, &e.ScopeID, &e.SourceKey, &e.OriginRef, &e.TodoID, &e.InstanceID, &e.FSha, &e.SSha, &e.EntrySha, &e.N, &e.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &e, err
}

// ListAdoptEvidence is the admin export of adopt evidence (the plugin's record-adopt reads only this).
func (d *DB) ListAdoptEvidence(ctx context.Context, scope string) ([]AdoptEvidence, error) {
	rows, err := d.pool.Query(ctx, `SELECT evidence_id, scope_id, source_key, origin_ref, todo_id, instance_id, f_sha, s_sha, entry_sha, n, revision
		FROM project_todo_adopt_evidence WHERE scope_id = $1 ORDER BY n`, scope)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (AdoptEvidence, error) {
		var e AdoptEvidence
		err := r.Scan(&e.ID, &e.ScopeID, &e.SourceKey, &e.OriginRef, &e.TodoID, &e.InstanceID, &e.FSha, &e.SSha, &e.EntrySha, &e.N, &e.Revision)
		return e, err
	})
}

// EvidenceListDigest is the digest the plugin's seal binds: the canonical sorted list of adopt evidence ids.
func EvidenceListDigest(ids []string) string {
	c := append([]string{}, ids...)
	sort.Strings(c)
	return DigestOf(map[string]any{"evidence": c})
}

// --- verification rounds and enable ---

// LedgerEntryFacts is what the admin read of the frozen ledger says of entry n (title and status only: the ledger has
// no notes, decision 1).
type LedgerEntryFacts struct {
	EntrySha string `json:"ledger_entry_sha256"`
	Title    string `json:"title"`
	Status   string `json:"status"`
}

// VRow is one row of a verification round.
type VRow struct {
	N           int    `json:"n"`
	TodoID      string `json:"todo_id"`
	InstanceID  string `json:"instance_id"`
	Revision    int64  `json:"revision"`
	FieldDigest string `json:"field_digest"`
	LedgerSha   string `json:"ledger_entry_sha256"`
	Match       bool   `json:"match"`
}

// SetProjectTodoNotesKey sets the notes HMAC key: the manager loads it from its own 0600 key file
// (assistant/todo/projecttodo/noteskey.go); isolated tests inject a fictitious one. An empty key clears it.
func (d *DB) SetProjectTodoNotesKey(key []byte) {
	if len(key) == 0 {
		d.projectTodoNotesKey.Store(nil)
		return
	}
	k := append([]byte{}, key...)
	d.projectTodoNotesKey.Store(&k)
}

// NotesHMAC is hex(HMAC-SHA256(key, scope_digest 0x1f notes)). There is no keyless form.
func NotesHMAC(key []byte, scopeDigest, notes string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(scopeDigest + "\x1f" + notes))
	return hex.EncodeToString(m.Sum(nil))
}

// ProjectTodoNotesKeyLoaded tells whether a notes HMAC key is set.
func (d *DB) ProjectTodoNotesKeyLoaded() bool { return d.projectTodoNotesKey.Load() != nil }

// notesKey is the configured key, or notes_hmac_key_missing.
func (d *DB) notesKey() ([]byte, error) {
	k := d.projectTodoNotesKey.Load()
	if k == nil {
		return nil, &ProjectTodoError{Status: 503, Code: "notes_hmac_key_missing", Layer: "admin"}
	}
	return *k, nil
}

// SealRecord is the plugin's seal of its two adopt tables: their chain tails, the adopt evidence list it binds and the
// numbering watermark. The server checks what it can see (the evidence list, floor = max of F) and binds the whole
// record: enable needs the same seal the approved verification saw.
type SealRecord struct {
	IdentityTail    string `json:"identity_tail"`
	LocatorTail     string `json:"locator_tail"`
	EvidenceListSha string `json:"evidence_list_sha"`
	Floor           int    `json:"floor"`
}

// vRowsTx verifies the adopted entries (A) from the locked rows, bound to the memory snapshots vis (by to-do id) taken
// holding the writer: each adopted to-do must be live, in the scope's project, the snapshot's row and shown. It also
// returns the preview members of A in source_key order (what the preview route shows).
func vRowsTx(ctx context.Context, tx pgx.Tx, key []byte, s *ProjectTodoScope, f FreezeRecord, ledger map[string]LedgerEntryFacts, vis map[string]ProjectTodoSnap) ([]VRow, []PreviewMember, error) {
	a := append([]int{}, f.A...)
	sort.Ints(a)
	rows := make([]VRow, 0, len(a))
	preview := make([]PreviewMember, 0, len(a))
	for _, n := range a {
		sk := "ledger-issue:" + strconv.Itoa(n)
		m, err := readMapping(ctx, tx, s.ID, sk, true)
		if err != nil {
			return nil, nil, err
		}
		if m == nil {
			return nil, nil, adminErr(409, "adopt_missing:"+sk)
		}
		r, err := lockTodoShare(ctx, tx, m.TodoID)
		if err != nil {
			return nil, nil, err
		}
		if r == nil || m.Closed {
			return nil, nil, adminErr(409, "adopted_gone:"+sk)
		}
		if r.Project != s.Project {
			return nil, nil, adminErr(409, "adopted_moved:"+sk)
		}
		snap := vis[m.TodoID]
		if !snap.Present || snap.Fields != rowSnapDigest(r) {
			return nil, nil, &ProjectTodoError{Status: 503, Code: "snapshot_moved", Layer: "admin", Retryable: true}
		}
		if !snap.Shown {
			return nil, nil, adminErr(409, "adopted_hidden:"+sk)
		}
		l, ok := ledger[strconv.Itoa(n)]
		if !ok || l.EntrySha != f.Entries[strconv.Itoa(n)].Sha {
			return nil, nil, adminErr(409, "ledger_entry_mismatch:"+sk)
		}
		status := ProjectTodoStatus(r)
		rows = append(rows, VRow{N: n, TodoID: m.TodoID, InstanceID: m.InstanceID, Revision: m.Revision,
			FieldDigest: DigestOf(map[string]any{"title": r.Title, "status": status, "notes_hmac": NotesHMAC(key, s.Digest, r.Notes)}),
			LedgerSha:   l.EntrySha,
			Match:       r.Title == l.Title && status == l.Status && status != "failed"})
		preview = append(preview, previewMember(sk, m.TodoID, m.InstanceID, m.Revision, r))
	}
	sort.Slice(preview, func(i, j int) bool { return preview[i].SourceKey < preview[j].SourceKey })
	return rows, preview, nil
}

// lockScopeTodosTx takes the locks that come before a scope FOR UPDATE: the scope's to-do rows FOR SHARE in id order
// and their instances' sync, then its mappings FOR SHARE.
func lockScopeTodosTx(ctx context.Context, tx pgx.Tx, scopeID string) error {
	ids, err := scopeTodoIDs(ctx, tx, scopeID)
	if err != nil {
		return err
	}
	if err := lockTodosTx(ctx, tx, ids); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `SELECT 1 FROM project_todo_mappings WHERE scope_id = $1 ORDER BY todo_id FOR SHARE`, scopeID)
	return err
}

// VerifyResult is one verification round.
type VerifyResult struct {
	Seq           int64  `json:"seq"`
	VDigest       string `json:"v_digest"`
	PreviewDigest string `json:"preview_digest"`
	SealSha       string `json:"seal_sha"`
	Rows          []VRow `json:"rows"`
}

// VerifyProjectTodoScope makes the next verification round over all of A (phase frozen or previewed), bound to the
// memory snapshots vis, the seal record and the preview shown. The first round also moves frozen -> previewed.
func (d *DB) VerifyProjectTodoScope(ctx context.Context, scopeID string, ledger map[string]LedgerEntryFacts, seal SealRecord, vis map[string]ProjectTodoSnap, actor string) (VerifyResult, error) {
	var out VerifyResult
	key, err := d.notesKey()
	if err != nil {
		return out, err
	}
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		out = VerifyResult{}
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		if err := lockScopeTodosTx(ctx, tx, scopeID); err != nil {
			return err
		}
		s, err := lockScope(ctx, tx, scopeID, true)
		if err != nil {
			return err
		}
		if s.Phase != "frozen" && s.Phase != "previewed" {
			return adminErr(409, "phase_not_frozen_or_previewed")
		}
		f, err := freezeOf(s)
		if err != nil {
			return err
		}
		if err := checkSealEvidence(ctx, tx, s, f, seal); err != nil {
			return err
		}
		rows, preview, err := vRowsTx(ctx, tx, key, s, f, ledger, vis)
		if err != nil {
			return err
		}
		out.Rows, out.VDigest, out.PreviewDigest, out.SealSha = rows, DigestOf(rows), PreviewDigest(preview), DigestOf(seal)
		all := true
		for _, r := range rows {
			all = all && r.Match
		}
		if err := tx.QueryRow(ctx, `INSERT INTO project_todo_verifications (scope_id, seq, v_digest, all_match, rows, seal_sha, preview_digest)
			VALUES ($1, coalesce((SELECT max(seq) FROM project_todo_verifications WHERE scope_id = $1), 0) + 1, $2, $3, $4, $5, $6) RETURNING seq`,
			s.ID, out.VDigest, all, CanonicalJSON(rows), out.SealSha, out.PreviewDigest).Scan(&out.Seq); err != nil {
			return err
		}
		if err := auditTx(ctx, tx, s.ID, "verification", actor, map[string]any{"seq": out.Seq, "v_digest": out.VDigest, "all_match": all,
			"seal_sha": out.SealSha, "preview_digest": out.PreviewDigest}); err != nil {
			return err
		}
		if s.Phase == "frozen" {
			return advancePhase(ctx, tx, s, "previewed", ProjectTodoPending, "closed", actor, out.VDigest)
		}
		return nil
	})
	return out, err
}

// checkSealEvidence: every key of A has adopt evidence and none other, the mapping set is A, the seal binds exactly
// that evidence list, its floor is the frozen ledger's highest number and its tails are digests.
func checkSealEvidence(ctx context.Context, tx pgx.Tx, s *ProjectTodoScope, f FreezeRecord, seal SealRecord) error {
	rows, err := tx.Query(ctx, `SELECT evidence_id, n FROM project_todo_adopt_evidence WHERE scope_id = $1`, s.ID)
	if err != nil {
		return err
	}
	type ev struct {
		id string
		n  int
	}
	evs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ev, error) {
		var e ev
		err := r.Scan(&e.id, &e.n)
		return e, err
	})
	if err != nil {
		return err
	}
	want := map[int]bool{}
	for _, n := range f.A {
		want[n] = true
	}
	ids := make([]string, 0, len(evs))
	for _, e := range evs {
		if !want[e.n] {
			return adminErr(409, "mapping_not_in_a")
		}
		delete(want, e.n)
		ids = append(ids, e.id)
	}
	if len(want) > 0 {
		return adminErr(409, "adopt_incomplete")
	}
	var mapped int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM project_todo_mappings WHERE scope_id = $1`, s.ID).Scan(&mapped); err != nil {
		return err
	}
	if mapped != len(f.A) {
		return adminErr(409, "mapping_set_not_a")
	}
	if EvidenceListDigest(ids) != seal.EvidenceListSha {
		return adminErr(409, "seal_evidence_mismatch")
	}
	floor := 0
	for k := range f.Entries {
		if n, _ := strconv.Atoi(k); n > floor {
			floor = n
		}
	}
	if seal.Floor != floor {
		return adminErr(409, "seal_floor_mismatch")
	}
	if !ValidHex64(seal.IdentityTail) || !ValidHex64(seal.LocatorTail) {
		return adminErr(400, "invalid_seal")
	}
	return nil
}

// ApproveProjectTodoVerification records the owner's approval of a verification round; only the newest may be approved.
func (d *DB) ApproveProjectTodoVerification(ctx context.Context, scopeID string, seq int64, reportSha, actor string) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		s, err := lockScope(ctx, tx, scopeID, true)
		if err != nil {
			return err
		}
		var latest int64
		var all bool
		if err := tx.QueryRow(ctx, `SELECT seq, all_match FROM project_todo_verifications WHERE scope_id = $1 ORDER BY seq DESC LIMIT 1`,
			s.ID).Scan(&latest, &all); err != nil {
			return adminErr(409, "no_verification")
		}
		if seq != latest {
			return adminErr(409, "verification_superseded")
		}
		if !all {
			return adminErr(409, "verification_mismatch")
		}
		if _, err := tx.Exec(ctx, `UPDATE project_todo_verifications SET approved_by = $3, approved_at = clock_timestamp(), report_sha = $4
			WHERE scope_id = $1 AND seq = $2`, s.ID, seq, actor, reportSha); err != nil {
			return err
		}
		return auditTx(ctx, tx, s.ID, "verification_approved", actor, map[string]any{"seq": seq, "report_sha": reportSha})
	})
}

// EnableProjectTodoScope is the enable transaction: A's to-do rows FOR SHARE (id order) → mappings FOR SHARE → scope
// FOR UPDATE; then, recomputed from the locked rows and the memory snapshots vis: the mapping set is A, the seal is the
// one the approved verification bound, the rows equal the newest approved round's, the preview digest is the one shown
// then, F is unchanged and no projection is pending → enabled, gate closed, enabled_once.
func (d *DB) EnableProjectTodoScope(ctx context.Context, scopeID string, ledger map[string]LedgerEntryFacts, fSha string, seal SealRecord, vis map[string]ProjectTodoSnap, actor string) error {
	key, err := d.notesKey()
	if err != nil {
		return err
	}
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		if err := lockScopeTodosTx(ctx, tx, scopeID); err != nil {
			return err
		}
		s, err := lockScope(ctx, tx, scopeID, true)
		if err != nil {
			return err
		}
		if s.EnabledOnce {
			return adminErr(409, "first_release_no_resume")
		}
		if s.Phase != "previewed" {
			return adminErr(409, "phase_not_previewed")
		}
		if fSha != s.FreezeFSha {
			return adminErr(409, "freeze_changed")
		}
		f, err := freezeOf(s)
		if err != nil {
			return err
		}
		if err := checkSealEvidence(ctx, tx, s, f, seal); err != nil {
			return err
		}
		var vDigest, sealSha, previewDigest string
		var approved bool
		if err := tx.QueryRow(ctx, `SELECT v_digest, approved_at IS NOT NULL, seal_sha, preview_digest FROM project_todo_verifications
			WHERE scope_id = $1 ORDER BY seq DESC LIMIT 1`, s.ID).Scan(&vDigest, &approved, &sealSha, &previewDigest); err != nil {
			return adminErr(409, "no_verification")
		}
		if !approved {
			return adminErr(409, "verification_not_approved")
		}
		if DigestOf(seal) != sealSha {
			return adminErr(409, "seal_changed")
		}
		rows, preview, err := vRowsTx(ctx, tx, key, s, f, ledger, vis)
		if err != nil {
			return err
		}
		if DigestOf(rows) != vDigest {
			return adminErr(409, "verification_stale")
		}
		if PreviewDigest(preview) != previewDigest {
			return adminErr(409, "preview_changed")
		}
		var pending int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM project_todo_projections WHERE scope_id = $1 AND state <> 'refresh_scheduled'`,
			s.ID).Scan(&pending); err != nil {
			return err
		}
		if pending > 0 {
			return adminErr(409, "projection_pending")
		}
		if _, err := tx.Exec(ctx, `UPDATE project_todo_scopes SET enabled_once = true WHERE scope_id = $1`, s.ID); err != nil {
			return err
		}
		return advancePhase(ctx, tx, s, "enabled", ProjectTodoEnabled, "closed", actor, vDigest)
	})
}

func scopeTodoIDs(ctx context.Context, tx pgx.Tx, scope string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT todo_id FROM project_todo_mappings WHERE scope_id = $1 ORDER BY todo_id`, scope)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// OpenProjectTodoDelivery: enabled -> delivering with the gate open, after the entry evidence is registered.
func (d *DB) OpenProjectTodoDelivery(ctx context.Context, scopeID, entryEvidenceSha, actor string) error {
	if !ValidHex64(entryEvidenceSha) {
		return adminErr(400, "invalid_digest")
	}
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		s, err := lockScope(ctx, tx, scopeID, true)
		if err != nil {
			return err
		}
		if s.Phase != "enabled" {
			return adminErr(409, "phase_not_enabled")
		}
		if _, err := tx.Exec(ctx, `UPDATE project_todo_scopes SET entry_evidence_sha = $2 WHERE scope_id = $1`, s.ID, entryEvidenceSha); err != nil {
			return err
		}
		return advancePhase(ctx, tx, s, "delivering", ProjectTodoEnabled, "open", actor, entryEvidenceSha)
	})
}

// --- stop ---

// StopProjectTodoScope is the idempotent stop: scope FOR UPDATE (waits for every in-flight write holding FOR SHARE)
// → stopped, generation+1, phase stopping, release owner row at epoch 0 with no holder.
func (d *DB) StopProjectTodoScope(ctx context.Context, scopeID, actor, evidence string) (*ProjectTodoScope, error) {
	if evidence == "" {
		evidence = Sha256Hex([]byte("stop:" + scopeID))
	}
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		s, err := lockScope(ctx, tx, scopeID, true)
		if err != nil {
			return err
		}
		switch s.Phase {
		case "stopping", "stopped", "ledger_released":
			return nil // already stopped
		case "enabled", "delivering":
		default:
			return adminErr(409, "phase_not_running")
		}
		if _, err := tx.Exec(ctx, `INSERT INTO project_todo_release_owner (scope_id) VALUES ($1) ON CONFLICT DO NOTHING`, s.ID); err != nil {
			return err
		}
		return advancePhase(ctx, tx, s, "stopping", ProjectTodoStopped, "closed", actor, evidence)
	})
	if err != nil {
		return nil, err
	}
	return d.ProjectTodoScopeByID(ctx, scopeID)
}

// IntegrityClean says whether the first handover export may be taken: no projection pending/projected/blocked, no
// follow-up pending, every manual follow-up decided.
func integrityCleanTx(ctx context.Context, tx pgx.Tx, scope string) (bool, error) {
	var bad bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM project_todo_projections WHERE scope_id = $1 AND state IN ('pending', 'projected', 'blocked'))
		OR EXISTS (SELECT 1 FROM project_todo_followups WHERE scope_id = $1 AND state = 'pending')
		OR EXISTS (SELECT 1 FROM project_todo_followups f WHERE f.scope_id = $1 AND f.state = 'manual' AND NOT EXISTS
			(SELECT 1 FROM project_todo_integrity_decisions d WHERE d.scope_id = $1 AND d.item = 'followup:' || f.op_key || '#' || f.kind))`,
		scope).Scan(&bad)
	return !bad, err
}

// MarkProjectTodoStopped: stopping -> stopped, once round 1 is registered, integrity is clean and the first export and
// old-entry evidence digest is given.
func (d *DB) MarkProjectTodoStopped(ctx context.Context, scopeID, handoverEvidenceSha, actor string) error {
	if !ValidHex64(handoverEvidenceSha) {
		return adminErr(400, "invalid_digest")
	}
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		s, err := lockScope(ctx, tx, scopeID, true)
		if err != nil {
			return err
		}
		if s.Phase == "stopped" {
			return nil
		}
		if s.Phase != "stopping" {
			return adminErr(409, "phase_not_stopping")
		}
		var rounds int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM project_todo_finalizations WHERE scope_id = $1`, s.ID).Scan(&rounds); err != nil {
			return err
		}
		if rounds == 0 {
			return adminErr(409, "not_finalized")
		}
		clean, err := integrityCleanTx(ctx, tx, s.ID)
		if err != nil {
			return err
		}
		if !clean {
			return adminErr(409, "integrity_open")
		}
		return advancePhase(ctx, tx, s, "stopped", ProjectTodoStopped, "closed", actor, handoverEvidenceSha)
	})
}

// --- finalization chain ---

// Finalization is one registration attempt as the plugin made it.
type Finalization struct {
	Round, Attempt  int64
	AttemptID       string
	Digest, PrevSha string
}

// FinalizationResult is a registration or check outcome.
type FinalizationResult struct {
	Outcome string // registered | rejected | same | conflict | absent_fenced
	Code    string
	Fence   int64
}

func initFence(ctx context.Context, tx pgx.Tx, scope string, round int64) (int64, error) {
	if _, err := tx.Exec(ctx, `INSERT INTO project_todo_finalize_fence (scope_id, round, max_closed_attempt) VALUES ($1, $2, 0)
		ON CONFLICT DO NOTHING`, scope, round); err != nil {
		return 0, err
	}
	var m int64
	err := tx.QueryRow(ctx, `SELECT max_closed_attempt FROM project_todo_finalize_fence WHERE scope_id = $1 AND round = $2 FOR UPDATE`,
		scope, round).Scan(&m)
	return m, err
}

func readFinalization(ctx context.Context, tx pgx.Tx, scope string, round int64) (*Finalization, error) {
	var f Finalization
	err := tx.QueryRow(ctx, `SELECT round, attempt, attempt_id, digest, prev_sha256 FROM project_todo_finalizations WHERE scope_id = $1 AND round = $2`,
		scope, round).Scan(&f.Round, &f.Attempt, &f.AttemptID, &f.Digest, &f.PrevSha)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &f, err
}

// checkPrev: r=1 needs prev = GENESIS and no row at all; r>1 needs row r-1 with digest = prev.
func checkPrev(ctx context.Context, tx pgx.Tx, s *ProjectTodoScope, f Finalization) (string, error) {
	if f.Round == 1 {
		var any bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM project_todo_finalizations WHERE scope_id = $1 AND round <> 1)`, s.ID).Scan(&any); err != nil {
			return "", err
		}
		if f.PrevSha != FinalizeGenesis(s.Digest) || any {
			return "prev_not_genesis", nil
		}
		return "", nil
	}
	prev, err := readFinalization(ctx, tx, s.ID, f.Round-1)
	if err != nil {
		return "", err
	}
	if prev == nil {
		return "prev_missing", nil
	}
	if prev.Digest != f.PrevSha {
		return "prev_mismatch", nil
	}
	return "", nil
}

// RegisterFinalization is one transaction: scope FOR UPDATE → fence (init 0, then read) → ① no row for (scope, r) ②
// prev ③ a > m ④ phase not ledger_released → write row r. Any failure refuses and audits.
func (d *DB) RegisterFinalization(ctx context.Context, scopeID string, f Finalization, actor string) (FinalizationResult, error) {
	var out FinalizationResult
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		s, err := lockScope(ctx, tx, scopeID, true)
		if err != nil {
			return err
		}
		refuse := func(code string) error {
			out = FinalizationResult{Outcome: "rejected", Code: code, Fence: out.Fence}
			return auditTx(ctx, tx, s.ID, "finalize_refused", actor, map[string]any{"round": f.Round, "attempt": f.Attempt, "code": code})
		}
		if c, err := heldClaimTx(ctx, tx, s.ID); err != nil {
			return err
		} else if c != nil { // a held catch-up claim keeps the approved round current
			return refuse("catchup_in_progress")
		}
		if f.Round < 1 || f.Attempt < 1 || !ValidHex64(f.Digest) || !ValidHex64(f.PrevSha) || f.AttemptID != AttemptID(s.Digest, f.Round, f.Attempt, f.Digest) {
			return refuse("invalid_attempt")
		}
		if s.Phase != "stopping" && s.Phase != "stopped" {
			if s.Phase == "ledger_released" {
				return refuse("ledger_released")
			}
			return refuse("not_stopped")
		}
		m, err := initFence(ctx, tx, s.ID, f.Round)
		if err != nil {
			return err
		}
		out.Fence = m
		if row, err := readFinalization(ctx, tx, s.ID, f.Round); err != nil {
			return err
		} else if row != nil {
			return refuse("round_exists")
		}
		if code, err := checkPrev(ctx, tx, s, f); err != nil {
			return err
		} else if code != "" {
			return refuse(code)
		}
		if f.Attempt <= m {
			return refuse("attempt_fenced")
		}
		if _, err := tx.Exec(ctx, `INSERT INTO project_todo_finalizations (scope_id, round, attempt, attempt_id, digest, prev_sha256)
			VALUES ($1, $2, $3, $4, $5, $6)`, s.ID, f.Round, f.Attempt, f.AttemptID, f.Digest, f.PrevSha); err != nil {
			return err
		}
		out = FinalizationResult{Outcome: "registered", Fence: m}
		return auditTx(ctx, tx, s.ID, "finalized", actor, map[string]any{"round": f.Round, "attempt": f.Attempt, "digest": f.Digest})
	})
	return out, err
}

// CheckFinalization is the registration check (control write: fence and audit only): scope FOR UPDATE → fence init or
// read → row (scope, r) and prev → max_closed_attempt = max(m, a) → audit. same / conflict / absent_fenced.
func (d *DB) CheckFinalization(ctx context.Context, scopeID string, f Finalization, actor string) (FinalizationResult, error) {
	var out FinalizationResult
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		s, err := lockScope(ctx, tx, scopeID, true)
		if err != nil {
			return err
		}
		if f.Round < 1 || f.Attempt < 1 {
			return adminErr(400, "invalid_attempt")
		}
		m, err := initFence(ctx, tx, s.ID, f.Round)
		if err != nil {
			return err
		}
		row, err := readFinalization(ctx, tx, s.ID, f.Round)
		if err != nil {
			return err
		}
		prevCode, err := checkPrev(ctx, tx, s, f)
		if err != nil {
			return err
		}
		next := max(m, f.Attempt)
		if _, err := tx.Exec(ctx, `UPDATE project_todo_finalize_fence SET max_closed_attempt = $3 WHERE scope_id = $1 AND round = $2`,
			s.ID, f.Round, next); err != nil {
			return err
		}
		switch {
		case row != nil && row.Attempt == f.Attempt && row.AttemptID == f.AttemptID && row.Digest == f.Digest && row.PrevSha == f.PrevSha:
			out = FinalizationResult{Outcome: "same", Fence: next}
		case row != nil || (prevCode != "" && f.Round > 1):
			out = FinalizationResult{Outcome: "conflict", Code: prevCode, Fence: next}
		default:
			out = FinalizationResult{Outcome: "absent_fenced", Fence: next}
		}
		return auditTx(ctx, tx, s.ID, "finalize_checked", actor, map[string]any{"round": f.Round, "attempt": f.Attempt,
			"outcome": out.Outcome, "fence": next})
	})
	return out, err
}

func latestFinalization(ctx context.Context, tx pgx.Tx, scope string) (*Finalization, error) {
	var f Finalization
	err := tx.QueryRow(ctx, `SELECT round, attempt, attempt_id, digest, prev_sha256 FROM project_todo_finalizations
		WHERE scope_id = $1 ORDER BY round DESC LIMIT 1`, scope).Scan(&f.Round, &f.Attempt, &f.AttemptID, &f.Digest, &f.PrevSha)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &f, err
}

// --- catch-up approvals: number k, for finalization round r ---

// Approval is one registered approval: K counts across rounds, R is the finalization round it was made for.
type Approval struct {
	K, R                                                            int64
	FinalizeDigest, E2Digest, FactsDigest, PrevApproval, PlanDigest string
	Digest                                                          string
}

// factsDigestTx is the digest of the Persona facts a final export rests on: every instance of the scope with its
// revision, closed bit and last event id, in todo id order.
func factsDigestTx(ctx context.Context, tx pgx.Tx, scope string) (string, error) {
	rows, err := tx.Query(ctx, `SELECT i.todo_id, i.instance_id, i.revision, i.closed,
		coalesce((SELECT max(id) FROM todo_instance_events e WHERE e.instance_id = i.instance_id), 0)
		FROM project_todo_instances i WHERE i.scope_id = $1 ORDER BY i.todo_id`, scope)
	if err != nil {
		return "", err
	}
	type fact struct {
		TodoID     string `json:"todo_id"`
		InstanceID string `json:"instance_id"`
		Revision   int64  `json:"revision"`
		Closed     bool   `json:"closed"`
		LastEvent  int64  `json:"last_event"`
	}
	facts, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (fact, error) {
		var f fact
		err := r.Scan(&f.TodoID, &f.InstanceID, &f.Revision, &f.Closed, &f.LastEvent)
		return f, err
	})
	if err != nil {
		return "", err
	}
	return DigestOf(map[string]any{"facts": facts}), nil
}

func approvalDigestOf(scopeDigest string, a Approval) string {
	return DigestOf(map[string]any{"scope_digest": scopeDigest, "k": a.K, "r": a.R, "finalize_digest": a.FinalizeDigest,
		"e2_digest": a.E2Digest, "facts_digest": a.FactsDigest, "prev_approval_digest": a.PrevApproval, "plan_digest": a.PlanDigest, "v": 1})
}

func latestApproval(ctx context.Context, tx pgx.Tx, scope string) (*Approval, error) {
	var a Approval
	err := tx.QueryRow(ctx, `SELECT k, r, finalize_digest, e2_digest, facts_digest, prev_approval_digest, plan_digest, approval_digest
		FROM project_todo_approvals WHERE scope_id = $1 ORDER BY k DESC LIMIT 1`, scope).
		Scan(&a.K, &a.R, &a.FinalizeDigest, &a.E2Digest, &a.FactsDigest, &a.PrevApproval, &a.PlanDigest, &a.Digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &a, err
}

func approvalByDigest(ctx context.Context, tx pgx.Tx, scope, digest string) (*Approval, error) {
	var a Approval
	err := tx.QueryRow(ctx, `SELECT k, r, finalize_digest, e2_digest, facts_digest, prev_approval_digest, plan_digest, approval_digest
		FROM project_todo_approvals WHERE scope_id = $1 AND approval_digest = $2`, scope, digest).
		Scan(&a.K, &a.R, &a.FinalizeDigest, &a.E2Digest, &a.FactsDigest, &a.PrevApproval, &a.PlanDigest, &a.Digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &a, err
}

// RegisterApproval registers one approval (control write): the scope's to-do rows and their sync → scope FOR UPDATE → r
// = latest finalization round with the same digest, k = last k + 1, prev = last approval digest (GENESIS for k = 1),
// facts digest = the current facts and = what the final export recorded → insert. Registration and finalization both
// take scope FOR UPDATE, so they serialize; the later one is judged against the server's newest state and a stale
// request is refused.
func (d *DB) RegisterApproval(ctx context.Context, scopeID string, a Approval, approver string) (Approval, error) {
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		if err := lockScopeTodosTx(ctx, tx, scopeID); err != nil { // the facts below are the rows' until the commit
			return err
		}
		s, err := lockScope(ctx, tx, scopeID, true)
		if err != nil {
			return err
		}
		if s.Phase != "stopped" {
			return adminErr(409, "phase_not_stopped")
		}
		if err := requireNoClaimTx(ctx, tx, s.ID); err != nil {
			return err
		}
		fin, err := latestFinalization(ctx, tx, s.ID)
		if err != nil {
			return err
		}
		if fin == nil || fin.Round != a.R || fin.Digest != a.FinalizeDigest {
			return adminErr(409, "approval_round_stale")
		}
		last, err := latestApproval(ctx, tx, s.ID)
		if err != nil {
			return err
		}
		wantK, wantPrev := int64(1), ApprovalGenesis(s.Digest)
		if last != nil {
			wantK, wantPrev = last.K+1, last.Digest
		}
		if a.K != wantK || a.PrevApproval != wantPrev {
			return adminErr(409, "approval_sequence_stale")
		}
		// The final export must be one this server recorded, and its facts are the ones taken in that export's own
		// snapshot (a facts digest read separately, after an edit, never pairs with an older export).
		var e2Facts string
		err = tx.QueryRow(ctx, `SELECT facts_digest FROM project_todo_handover_exports WHERE scope_id = $1 AND kind = 'E2'
			AND export_digest = $2`, s.ID, a.E2Digest).Scan(&e2Facts)
		if errors.Is(err, pgx.ErrNoRows) {
			return adminErr(409, "e2_unknown")
		}
		if err != nil {
			return err
		}
		if a.FactsDigest != e2Facts {
			return adminErr(409, "approval_facts_not_e2")
		}
		// The final export must have been taken at this approval's finalize round, and with the integrity decisions
		// still current (a late round from plugin evidence alone moves no to-do facts, but still needs a new export).
		var e2Round int64
		var e2Fin, e2Dec string
		if err := tx.QueryRow(ctx, `SELECT finalize_round, finalize_digest, decisions_digest FROM project_todo_handover_exports
			WHERE scope_id = $1 AND kind = 'E2' AND export_digest = $2`, s.ID, a.E2Digest).Scan(&e2Round, &e2Fin, &e2Dec); err != nil {
			return err
		}
		if e2Round != a.R || e2Fin != a.FinalizeDigest {
			return adminErr(409, "e2_round_stale")
		}
		if dec, err := decisionsDigestTx(ctx, tx, s.ID); err != nil {
			return err
		} else if dec != e2Dec {
			return adminErr(409, "e2_decisions_stale")
		}
		facts, err := factsDigestTx(ctx, tx, s.ID)
		if err != nil {
			return err
		}
		if a.FactsDigest != facts {
			return adminErr(409, "approval_facts_changed")
		}
		if !ValidHex64(a.E2Digest) || !ValidHex64(a.PlanDigest) {
			return adminErr(400, "invalid_digest")
		}
		a.Digest = approvalDigestOf(s.Digest, a)
		if _, err := tx.Exec(ctx, `INSERT INTO project_todo_approvals (scope_id, k, r, finalize_digest, e2_digest, facts_digest,
			prev_approval_digest, plan_digest, approval_digest, approved_by) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
			s.ID, a.K, a.R, a.FinalizeDigest, a.E2Digest, a.FactsDigest, a.PrevApproval, a.PlanDigest, a.Digest, approver); err != nil {
			return err
		}
		return auditTx(ctx, tx, s.ID, "approval", approver, map[string]any{"k": a.K, "r": a.R, "approval_digest": a.Digest})
	})
	return a, err
}

// approvalValidTx is an approval's validity inside the caller's locks: ① r = newest finalization round and same digest
// ② k = newest k ③ the facts the final export rested on are current. "" when valid, else the reason.
func approvalValidTx(ctx context.Context, tx pgx.Tx, scope, digest string) (string, *Approval, error) {
	a, err := approvalByDigest(ctx, tx, scope, digest)
	if err != nil || a == nil {
		return "approval_unknown", nil, err
	}
	fin, err := latestFinalization(ctx, tx, scope)
	if err != nil {
		return "", nil, err
	}
	if fin == nil || fin.Round != a.R || fin.Digest != a.FinalizeDigest {
		return "approval_round_stale", a, nil
	}
	last, err := latestApproval(ctx, tx, scope)
	if err != nil {
		return "", nil, err
	}
	if last.K != a.K {
		return "approval_superseded", a, nil
	}
	facts, err := factsDigestTx(ctx, tx, scope)
	if err != nil {
		return "", nil, err
	}
	if facts != a.FactsDigest {
		return "approval_facts_changed", a, nil
	}
	return "", a, nil
}

// ApprovalStatus is approvalValidTx in one read snapshot: advisory only (every write and release rechecks in its locks).
func (d *DB) ApprovalStatus(ctx context.Context, scope, digest string) (string, error) {
	var reason string
	if err := d.syncProjectTodoScope(ctx, scope); err != nil {
		return "", err
	}
	err := ReadSnapshot(ctx, d, func(tx pgx.Tx) error {
		var err error
		reason, _, err = approvalValidTx(ctx, tx, scope, digest)
		return err
	})
	return reason, err
}

// --- release ownership ---

// AcquireReleaseOwnership: scope FOR SHARE (FOR UPDATE for a release verifier) → owner row FOR UPDATE (waits for any
// in-flight release or catch-up transaction) → epoch+1, holder = owner → audit.
func (d *DB) AcquireReleaseOwnership(ctx context.Context, scopeID, owner string) (int64, error) {
	var epoch int64
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		s, err := lockScope(ctx, tx, scopeID, false)
		if err != nil {
			return err
		}
		if s.Phase != "stopped" {
			if s.Phase == "ledger_released" {
				return adminErr(409, "ledger_released")
			}
			return adminErr(409, "phase_not_stopped")
		}
		if err := tx.QueryRow(ctx, `UPDATE project_todo_release_owner SET owner_epoch = owner_epoch + 1, owner_id = $2
			WHERE scope_id = $1 RETURNING owner_epoch`, s.ID, owner).Scan(&epoch); err != nil {
			return err
		}
		return auditTx(ctx, tx, s.ID, "owner_epoch", owner, map[string]any{"epoch": epoch})
	})
	return epoch, err
}

// --- the catch-up lock window ---

// CatchupWindow is one open window: a zero-write locking transaction held from the in-lock checks until Close, so a
// new finalization, an in-flight registration, an approval and ordinary edits all wait behind it.
type CatchupWindow struct {
	tx       pgx.Tx
	Approval *Approval
	Epoch    int64
}

// The catch-up window's modes.
const (
	CatchupWrite   = "write"   // a catch-up item under a currently valid approval
	CatchupClosure = "closure" // closing an old item under an approval that is no longer valid
)

// OpenCatchupWindow opens the window: one transaction held open across checkCatchupTx until Close (the store-only
// window; the durable claim is OpenCatchupClaim, project_todo_catchup.go).
func (d *DB) OpenCatchupWindow(ctx context.Context, scopeID, owner string, epoch int64, mode string, approvalDigest, planDigest string) (*CatchupWindow, error) {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if lease := d.WriterLease(); lease != nil {
		tx = &writerTx{Tx: tx, db: d, lease: lease}
	}
	if err := projectTodoFence(ctx, tx); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, err
	}
	_, a, err := checkCatchupTx(ctx, tx, scopeID, owner, epoch, mode, approvalDigest, planDigest)
	if err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, err
	}
	return &CatchupWindow{tx: tx, Approval: a, Epoch: epoch}, nil
}

// checkCatchupTx is the catch-up window's lock and check, in the caller's transaction: the scope's to-do rows FOR SHARE
// (id order) → scope FOR SHARE → owner row FOR SHARE; then ① phase stopped (ledger_released refuses) ② the owner
// epoch and holder are the caller's ③ write: the approval is valid (round → sequence → facts); closure: the approval
// exists and is no longer valid ④ the plan digest is the approval's.
func checkCatchupTx(ctx context.Context, tx pgx.Tx, scopeID, owner string, epoch int64, mode, approvalDigest, planDigest string) (*ProjectTodoScope, *Approval, error) {
	ids, err := scopeTodoIDs(ctx, tx, scopeID)
	if err != nil {
		return nil, nil, err
	}
	if err := lockTodosTx(ctx, tx, ids); err != nil {
		return nil, nil, err
	}
	s, err := lockScope(ctx, tx, scopeID, false)
	if err != nil {
		return nil, nil, err
	}
	var holder string
	var have int64
	if err := tx.QueryRow(ctx, `SELECT owner_id, owner_epoch FROM project_todo_release_owner WHERE scope_id = $1 FOR SHARE`, s.ID).Scan(&holder, &have); err != nil {
		return nil, nil, adminErr(409, "no_owner_row")
	}
	switch {
	case s.Phase == "ledger_released":
		return nil, nil, adminErr(409, "ledger_released")
	case s.Phase != "stopped":
		return nil, nil, adminErr(409, "phase_not_stopped")
	case have != epoch || holder != owner:
		return nil, nil, adminErr(409, "owner_epoch_stale")
	}
	reason, a, err := approvalValidTx(ctx, tx, s.ID, approvalDigest)
	if err != nil {
		return nil, nil, err
	}
	switch mode {
	case CatchupWrite:
		if reason != "" {
			return nil, nil, adminErr(409, reason)
		}
	case CatchupClosure:
		if a == nil {
			return nil, nil, adminErr(409, "approval_unknown")
		}
		if reason == "" {
			return nil, nil, adminErr(409, "approval_still_valid")
		}
	default:
		return nil, nil, adminErr(400, "invalid_mode")
	}
	if a.PlanDigest != planDigest {
		return nil, nil, adminErr(409, "plan_digest_mismatch")
	}
	return s, a, nil
}

// Close ends the window (the transaction wrote nothing; it is rolled back to release its locks).
func (w *CatchupWindow) Close(ctx context.Context) error { return w.tx.Rollback(ctx) }

// --- release and its verification ---

// ReleaseRequest is what the release transaction checks. HostChecksSha attests the host-side items (ledger text =
// plan's last post_full, every item done, catchup three-step check, evidence prefix, pending-classify credentials,
// entry and old-page evidence, durable ledger freeze) the server cannot see.
type ReleaseRequest struct {
	Owner          string
	Epoch          int64
	IntentSha      string
	ApprovalDigest string
	Round          int64
	FinalizeDigest string
	HostChecksSha  string
}

// ReleaseProjectTodoScope is the release transaction: the scope's to-do rows FOR SHARE (no ordinary edit after the
// check) → mappings FOR SHARE → scope FOR UPDATE → owner row FOR UPDATE (epoch) → the server-side items (approval
// valid, newest round = local, obligations decided) → ledger_released with release_intent_sha in the audit.
func (d *DB) ReleaseProjectTodoScope(ctx context.Context, scopeID string, r ReleaseRequest) error {
	if !ValidHex64(r.IntentSha) || !ValidHex64(r.HostChecksSha) {
		return adminErr(400, "invalid_digest")
	}
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		if err := lockScopeTodosTx(ctx, tx, scopeID); err != nil {
			return err
		}
		s, err := lockScope(ctx, tx, scopeID, true)
		if err != nil {
			return err
		}
		var holder string
		var epoch int64
		if err := tx.QueryRow(ctx, `SELECT owner_id, owner_epoch FROM project_todo_release_owner WHERE scope_id = $1 FOR UPDATE`, s.ID).Scan(&holder, &epoch); err != nil {
			return adminErr(409, "no_owner_row")
		}
		if s.Phase != "stopped" {
			return adminErr(409, "phase_not_stopped")
		}
		if err := requireNoClaimTx(ctx, tx, s.ID); err != nil { // no release while an item is being written back
			return err
		}
		if epoch != r.Epoch || holder != r.Owner {
			return adminErr(409, "owner_epoch_stale")
		}
		reason, a, err := approvalValidTx(ctx, tx, s.ID, r.ApprovalDigest)
		if err != nil {
			return err
		} else if reason != "" {
			return adminErr(409, reason)
		}
		// The integrity decisions are still the ones the approved final export recorded. Decisions take the scope FOR
		// SHARE, so none lands between this check and the commit.
		var e2Dec string
		if err := tx.QueryRow(ctx, `SELECT decisions_digest FROM project_todo_handover_exports WHERE scope_id = $1 AND kind = 'E2'
			AND export_digest = $2`, s.ID, a.E2Digest).Scan(&e2Dec); err != nil {
			return adminErr(409, "e2_unknown")
		}
		if dec, err := decisionsDigestTx(ctx, tx, s.ID); err != nil {
			return err
		} else if dec != e2Dec {
			return adminErr(409, "e2_decisions_stale")
		}
		fin, err := latestFinalization(ctx, tx, s.ID)
		if err != nil {
			return err
		}
		if fin == nil || fin.Round != r.Round || fin.Digest != r.FinalizeDigest {
			return adminErr(409, "finalization_mismatch")
		}
		if clean, err := integrityCleanTx(ctx, tx, s.ID); err != nil {
			return err
		} else if !clean {
			return adminErr(409, "integrity_open")
		}
		if _, err := tx.Exec(ctx, `UPDATE project_todo_scopes SET phase = 'ledger_released', generation = generation + 1 WHERE scope_id = $1`, s.ID); err != nil {
			return err
		}
		if err := appendCutover(ctx, tx, s.ID, "ledger_released", s.Generation+1, r.Owner, r.IntentSha); err != nil {
			return err
		}
		return auditTx(ctx, tx, s.ID, "release", r.Owner, map[string]any{"release_intent_sha": r.IntentSha, "epoch": r.Epoch,
			"approval_digest": r.ApprovalDigest, "round": r.Round, "host_checks_sha": r.HostChecksSha})
	})
}

// ReleaseVerification is a release check's verdict on intent n.
type ReleaseVerification struct {
	Outcome  string // released | not_released | integrity
	Epoch    int64
	AuditRef int64
}

// VerifyReleaseIntent: scope FOR UPDATE → owner row FOR UPDATE (waits for an in-flight release) → epoch+1, holder =
// verifier → audit → commit; then the authoritative phase and the release audit decide: ledger_released with this
// intent -> released; stopped -> not_released; ledger_released with another intent -> integrity. Allowed in any phase.
func (d *DB) VerifyReleaseIntent(ctx context.Context, scopeID string, n int64, intentSha, verifier string) (ReleaseVerification, error) {
	var out ReleaseVerification
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		s, err := lockScope(ctx, tx, scopeID, true)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `UPDATE project_todo_release_owner SET owner_epoch = owner_epoch + 1, owner_id = $2
			WHERE scope_id = $1 RETURNING owner_epoch`, s.ID, verifier).Scan(&out.Epoch); err != nil {
			return adminErr(409, "no_owner_row")
		}
		if err := tx.QueryRow(ctx, `INSERT INTO project_todo_audit (scope_id, kind, actor, detail) VALUES ($1, 'release_verify', $2, $3) RETURNING id`,
			s.ID, verifier, CanonicalJSON(map[string]any{"n": n, "release_intent_sha": intentSha, "epoch": out.Epoch})).Scan(&out.AuditRef); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	s, err := d.ProjectTodoScopeByID(ctx, scopeID)
	if err != nil {
		return out, err
	}
	switch s.Phase {
	case "ledger_released":
		var sha string
		err := d.pool.QueryRow(ctx, `SELECT detail->>'release_intent_sha' FROM project_todo_audit WHERE scope_id = $1 AND kind = 'release'
			ORDER BY id DESC LIMIT 1`, scopeID).Scan(&sha)
		if err != nil {
			return out, err
		}
		if sha == intentSha {
			out.Outcome = "released"
		} else {
			out.Outcome = "integrity"
		}
	case "stopped":
		out.Outcome = "not_released"
	default:
		return out, adminErr(409, "phase_"+s.Phase)
	}
	return out, nil
}

// --- integrity ---

// IntegrityItem is one open item: a projection not refresh_scheduled or a follow-up pending or manual.
type IntegrityItem struct {
	Item     string `json:"item"`
	OpKey    string `json:"op_key"`
	TodoID   string `json:"todo_id"`
	Kind     string `json:"kind"`
	State    string `json:"state"`
	Decided  string `json:"decided,omitempty"`
	AuditRef int64  `json:"audit_ref,omitempty"`
}

// ProjectTodoIntegrity lists open items (read only, any phase).
func (d *DB) ProjectTodoIntegrity(ctx context.Context, scopeID string) ([]IntegrityItem, error) {
	var out []IntegrityItem
	err := ReadSnapshot(ctx, d, func(tx pgx.Tx) error {
		var err error
		out, err = integrityTx(ctx, tx, scopeID)
		return err
	})
	return out, err
}

func integrityTx(ctx context.Context, tx pgx.Tx, scopeID string) ([]IntegrityItem, error) {
	rows, err := tx.Query(ctx, `SELECT 'projection:' || op_key, op_key, todo_id, 'projection', state, '' FROM project_todo_projections
		WHERE scope_id = $1 AND state IN ('pending', 'projected', 'blocked')
		UNION ALL
		SELECT 'followup:' || f.op_key || '#' || f.kind, f.op_key, f.todo_id, f.kind, f.state,
			coalesce((SELECT decision FROM project_todo_integrity_decisions d WHERE d.scope_id = $1
				AND d.item = 'followup:' || f.op_key || '#' || f.kind ORDER BY id DESC LIMIT 1), '')
		FROM project_todo_followups f WHERE f.scope_id = $1 AND f.state IN ('pending', 'manual')
		ORDER BY 1`, scopeID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (IntegrityItem, error) {
		var i IntegrityItem
		err := r.Scan(&i.Item, &i.OpKey, &i.TodoID, &i.Kind, &i.State, &i.Decided)
		return i, err
	})
}

// DecideProjectTodoIntegrity appends the owner's decision on one item.
func (d *DB) DecideProjectTodoIntegrity(ctx context.Context, scopeID, item, decision, note, actor string) error {
	switch decision {
	case "done_by_hand", "no_action", "other":
	default:
		return adminErr(400, "invalid_decision")
	}
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		if _, err := lockScope(ctx, tx, scopeID, false); err != nil { // serialized with release and approval (scope FOR UPDATE)
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO project_todo_integrity_decisions (scope_id, item, decision, note, actor) VALUES ($1,$2,$3,$4,$5)`,
			scopeID, item, decision, note, actor); err != nil {
			return err
		}
		return auditTx(ctx, tx, scopeID, "integrity_decided", actor, map[string]any{"item": item, "decision": decision})
	})
}

// --- management export ---

// ProjectTodoExport is one REPEATABLE READ snapshot of a scope's integration state.
type ProjectTodoExport struct {
	Scope         map[string]any   `json:"scope"`
	Cutover       []map[string]any `json:"cutover"`
	Credentials   []map[string]any `json:"credentials"`
	Ops           []map[string]any `json:"ops"`
	Members       []map[string]any `json:"members"`
	Events        []map[string]any `json:"events"`
	Integrity     []IntegrityItem  `json:"integrity"`
	Finalizations []map[string]any `json:"finalizations"`
	Approvals     []map[string]any `json:"approvals"`
	AsOf          time.Time        `json:"as_of"`
}

// ExportProjectTodoScope records what changed in the scope's to-dos, then reads everything in one REPEATABLE READ
// read-only snapshot (the one management read that takes no row locks).
func (d *DB) ExportProjectTodoScope(ctx context.Context, scopeID string) (*ProjectTodoExport, error) {
	var out ProjectTodoExport
	if err := d.syncProjectTodoScope(ctx, scopeID); err != nil {
		return nil, err
	}
	q := func(tx pgx.Tx, sql string, args ...any) ([]map[string]any, error) {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToMap)
	}
	err := ReadSnapshot(ctx, d, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&out.AsOf); err != nil {
			return err
		}
		scope, err := q(tx, `SELECT scope_id, project, namespace, status, delivery_gate, phase, generation, active_binding_id, manager_id,
			scope_digest, enabled_once FROM project_todo_scopes WHERE scope_id = $1`, scopeID)
		if err != nil {
			return err
		}
		if len(scope) != 1 {
			return adminErr(404, "scope_unknown")
		}
		out.Scope = scope[0]
		for _, part := range []struct {
			dst *[]map[string]any
			sql string
		}{
			{&out.Cutover, `SELECT seq, phase, generation, by_actor, evidence_sha256, at FROM project_todo_cutover WHERE scope_id = $1 ORDER BY seq`},
			{&out.Credentials, `SELECT credential_id, binding_id, role, generation, revoked_at IS NOT NULL AS revoked FROM project_todo_credentials WHERE scope_id = $1 ORDER BY credential_id`},
			{&out.Ops, `SELECT binding_id, op_id, op_identity, op_type, source_key, outcome, result FROM project_todo_ops WHERE scope_id = $1 ORDER BY created_at, op_id`},
			// Stop proof only: identities and revisions, never current content, projects or close states; the handover
			// content is HandoverExport's (four classes, restricted disclosure).
			{&out.Members, `SELECT m.source_key, m.todo_id, m.instance_id, m.origin_ref, m.via, i.revision, i.closed
				FROM project_todo_mappings m JOIN project_todo_instances i ON i.instance_id = m.instance_id
				WHERE m.scope_id = $1 ORDER BY m.source_key`},
			{&out.Events, `SELECT id, instance_id, todo_id, kind, revision FROM todo_instance_events WHERE scope_id = $1 ORDER BY id`},
			{&out.Finalizations, `SELECT round, attempt, attempt_id, digest, prev_sha256 FROM project_todo_finalizations WHERE scope_id = $1 ORDER BY round`},
			{&out.Approvals, `SELECT k, r, finalize_digest, e2_digest, facts_digest, prev_approval_digest, plan_digest, approval_digest FROM project_todo_approvals WHERE scope_id = $1 ORDER BY k`},
		} {
			rows, err := q(tx, part.sql, scopeID)
			if err != nil {
				return fmt.Errorf("export: %w", err)
			}
			*part.dst = rows
		}
		items, err := integrityTx(ctx, tx, scopeID)
		out.Integrity = items
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// --- handover export: kind E1, the first (while stopping or stopped), and E2, the final one (only once stopped) ---

// HandoverEntry is one key of a handover export, in exactly one class.
type HandoverEntry struct {
	Class       string           `json:"class"` // active | moved_or_hidden | retired | missing_evidence
	Key         string           `json:"key"`
	OriginRef   string           `json:"origin_ref"`
	TodoID      string           `json:"todo_id,omitempty"`
	InstanceID  string           `json:"instance_id"`
	Revision    int64            `json:"revision,omitempty"`
	Title       *string          `json:"title,omitempty"`
	Status      string           `json:"status,omitempty"`
	NotesFull   *string          `json:"notes_full,omitempty"`
	Events      []map[string]any `json:"events,omitempty"`
	Flag        string           `json:"flag,omitempty"`
	LastInScope *HandoverLast    `json:"last_in_scope,omitempty"`
}

// HandoverLast is a key's content from an earlier recorded export where it was active.
type HandoverLast struct {
	ExportID string  `json:"export_id"`
	Revision int64   `json:"revision"`
	Title    string  `json:"title"`
	Status   string  `json:"status"`
	Notes    *string `json:"notes_full,omitempty"`
	// NotesUnrecoverable marks a retired entry's history: its notes are never disclosed after deletion.
	NotesUnrecoverable bool `json:"notes_unrecoverable,omitempty"`
}

// HandoverExport is one recorded handover export: the four classes, the obligations and their decisions, and the
// Persona facts digest, all from one snapshot.
type HandoverExport struct {
	ExportID    string           `json:"export_id"`
	Kind        string           `json:"kind"`
	ScopeDigest string           `json:"scope_digest"`
	Phase       string           `json:"phase"`
	Generation  int64            `json:"generation"`
	Entries     []HandoverEntry  `json:"entries"`
	Integrity   []IntegrityItem  `json:"integrity"`
	Decisions   []map[string]any `json:"decisions"`
	FactsDigest string           `json:"facts_digest"`
	// The finalize round and digest, and the integrity decisions digest, the export was taken at.
	FinalizeRound   int64     `json:"finalize_round"`
	FinalizeDigest  string    `json:"finalize_digest"`
	DecisionsDigest string    `json:"decisions_digest"`
	AsOf            time.Time `json:"as_of"`
	ExportDigest    string    `json:"export_digest"`
}

// ExportHandover takes and records one handover export, the first or the final one, bound to the memory snapshots vis
// the caller took holding the writer. One REPEATABLE READ transaction reads every class, the obligations, their
// decisions and the facts digest from the same snapshot, then records the export (a control write):
//   - active: live, in the scope's project, the snapshot's row and shown → current content;
//   - moved_or_hidden: live but in another project or not shown → identity and last_in_scope only;
//   - retired: instance closed by a delete this program made → identity, flag retired_restricted and last_in_scope only
//     (a delete snapshot is never disclosed: the instance may have been hidden before it was deleted);
//   - missing_evidence: the row was found gone, with no evidence of the delete → identity and last_in_scope only.
//
// last_in_scope comes only from an earlier recorded export where the same instance was active. A live row whose
// snapshot does not match it fails the export with snapshot_moved (no mixed export).
func (d *DB) ExportHandover(ctx context.Context, scopeID, kind string, vis map[string]ProjectTodoSnap, actor string) (*HandoverExport, error) {
	if kind != "E1" && kind != "E2" {
		return nil, adminErr(400, "invalid_kind")
	}
	out := &HandoverExport{Kind: kind}
	err := d.pool.txFunc(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockScopeTodosTx(ctx, tx, scopeID); err != nil {
			return err
		}
		s, err := scanScope(tx.QueryRow(ctx, `SELECT `+scopeCols+` FROM project_todo_scopes WHERE scope_id = $1`, scopeID))
		if err != nil {
			return err
		}
		// The first export needs the round registered and integrity settled; the final one needs the scope stopped.
		if s.Phase != "stopped" && (kind == "E2" || s.Phase != "stopping") {
			return adminErr(409, "phase_not_stopped")
		}
		fin, err := latestFinalization(ctx, tx, s.ID)
		if err != nil {
			return err
		}
		if fin == nil {
			return adminErr(409, "not_finalized")
		}
		if clean, err := integrityCleanTx(ctx, tx, s.ID); err != nil {
			return err
		} else if !clean {
			return adminErr(409, "integrity_open")
		}
		out.FinalizeRound, out.FinalizeDigest = fin.Round, fin.Digest
		out.ScopeDigest, out.Phase, out.Generation = s.Digest, s.Phase, s.Generation
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&out.AsOf); err != nil {
			return err
		}
		last, err := lastInScopeTx(ctx, tx, s.ID)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT m.source_key, m.origin_ref, m.todo_id, m.instance_id, i.revision,
			i.closed AND EXISTS (SELECT 1 FROM todo_instance_events e WHERE e.instance_id = i.instance_id AND e.kind = 'closed'
				AND e.title_snapshot IS NOT NULL), i.closed
			FROM project_todo_mappings m JOIN project_todo_instances i ON i.instance_id = m.instance_id
			WHERE m.scope_id = $1 ORDER BY m.source_key`, s.ID)
		if err != nil {
			return err
		}
		members, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (HandoverEntry, error) {
			var e HandoverEntry
			var evidence, closed bool
			err := r.Scan(&e.Key, &e.OriginRef, &e.TodoID, &e.InstanceID, &e.Revision, &evidence, &closed)
			switch {
			case evidence:
				e.Class = "retired"
			case closed:
				e.Class = "missing_evidence"
			}
			return e, err
		})
		if err != nil {
			return err
		}
		for _, e := range members {
			l := last[e.InstanceID]
			restricted := HandoverEntry{Key: e.Key, OriginRef: e.OriginRef, InstanceID: e.InstanceID, LastInScope: l}
			if e.Class == "retired" {
				restricted.Class, restricted.Flag = "retired", "retired_restricted"
				if l != nil { // a retired entry's notes are never disclosed, not even from an earlier export
					restricted.LastInScope = &HandoverLast{ExportID: l.ExportID, Revision: l.Revision, Title: l.Title, Status: l.Status, NotesUnrecoverable: true}
				}
				out.Entries = append(out.Entries, restricted)
				continue
			}
			restricted.TodoID = e.TodoID
			if e.Class == "missing_evidence" {
				restricted.Class, restricted.Flag = "missing_evidence", "missing_evidence"
				out.Entries = append(out.Entries, restricted)
				continue
			}
			row, err := getTodo(ctx, tx, e.TodoID, false) // live: the sync above holds the row
			if err != nil {
				return err
			}
			snap := vis[e.TodoID]
			if row.Project == s.Project && (!snap.Present || snap.Fields != rowSnapDigest(row)) {
				return &ProjectTodoError{Status: 503, Code: "snapshot_moved", Layer: "admin", Retryable: true}
			}
			if row.Project != s.Project || !snap.Shown {
				restricted.Class, restricted.Flag = "moved_or_hidden", "moved_or_hidden"
				out.Entries = append(out.Entries, restricted)
				continue
			}
			title, notes := row.Title, row.Notes
			e.Class, e.Title, e.Status, e.NotesFull = "active", &title, ProjectTodoStatus(row), &notes
			evs, err := tx.Query(ctx, `SELECT id, kind, revision, at FROM todo_instance_events WHERE instance_id = $1 ORDER BY id`, e.InstanceID)
			if err != nil {
				return err
			}
			if e.Events, err = pgx.CollectRows(evs, pgx.RowToMap); err != nil {
				return err
			}
			out.Entries = append(out.Entries, e)
		}
		if out.Entries == nil {
			out.Entries = []HandoverEntry{}
		}
		if out.Integrity, err = integrityTx(ctx, tx, s.ID); err != nil {
			return err
		}
		dec, err := tx.Query(ctx, `SELECT id, item, decision, actor, at FROM project_todo_integrity_decisions WHERE scope_id = $1 ORDER BY id`, s.ID)
		if err != nil {
			return err
		}
		if out.Decisions, err = pgx.CollectRows(dec, pgx.RowToMap); err != nil {
			return err
		}
		if out.DecisionsDigest, err = decisionsDigestTx(ctx, tx, s.ID); err != nil {
			return err
		}
		if out.Integrity == nil {
			out.Integrity = []IntegrityItem{}
		}
		if out.FactsDigest, err = factsDigestTx(ctx, tx, s.ID); err != nil {
			return err
		}
		out.ExportID = "pte_" + randomHex(16)
		body := normalizeJSON(out)
		out.ExportDigest = DigestOf(body)
		if lease := d.WriterLease(); lease != nil {
			if err := checkFencedWriterTx(ctx, &writerTx{Tx: tx, db: d, lease: lease}, "project_todo_scopes"); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO project_todo_handover_exports (scope_id, export_id, kind, export_digest, facts_digest, body,
			finalize_round, finalize_digest, decisions_digest) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, s.ID, out.ExportID, kind,
			out.ExportDigest, out.FactsDigest, CanonicalJSON(body), out.FinalizeRound, out.FinalizeDigest, out.DecisionsDigest); err != nil {
			return err
		}
		return auditTx(ctx, tx, s.ID, "handover_export", actor, map[string]any{"export_id": out.ExportID, "kind": kind,
			"export_digest": out.ExportDigest, "facts_digest": out.FactsDigest})
	})
	if snapshotRaced(err) { // a row changed between the snapshot and its lock
		return nil, &ProjectTodoError{Status: 503, Code: "snapshot_moved", Layer: "admin", Retryable: true}
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// lastInScopeTx is, by instance, its content in the newest earlier recorded export where it was active.
func lastInScopeTx(ctx context.Context, tx pgx.Tx, scopeID string) (map[string]*HandoverLast, error) {
	rows, err := tx.Query(ctx, `SELECT export_id, body FROM project_todo_handover_exports WHERE scope_id = $1 ORDER BY at, export_id`, scopeID)
	if err != nil {
		return nil, err
	}
	type rec struct {
		id   string
		body []byte
	}
	recs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (rec, error) {
		var x rec
		err := r.Scan(&x.id, &x.body)
		return x, err
	})
	if err != nil {
		return nil, err
	}
	out := map[string]*HandoverLast{}
	for _, x := range recs {
		var b struct {
			Entries []HandoverEntry `json:"entries"`
		}
		if err := json.Unmarshal(x.body, &b); err != nil {
			return nil, err
		}
		for _, e := range b.Entries {
			if e.Class == "active" && e.Title != nil {
				out[e.InstanceID] = &HandoverLast{ExportID: x.id, Revision: e.Revision, Title: *e.Title, Status: e.Status, Notes: e.NotesFull}
			}
		}
	}
	return out, nil
}

// decisionsDigestTx is the digest of the scope's integrity decisions (the adjudication evidence an export rests on).
func decisionsDigestTx(ctx context.Context, tx pgx.Tx, scope string) (string, error) {
	rows, err := tx.Query(ctx, `SELECT id, item, decision, note, actor FROM project_todo_integrity_decisions WHERE scope_id = $1 ORDER BY id`, scope)
	if err != nil {
		return "", err
	}
	dec, err := pgx.CollectRows(rows, pgx.RowToMap)
	if err != nil {
		return "", err
	}
	if dec == nil {
		dec = []map[string]any{}
	}
	return DigestOf(map[string]any{"decisions": dec}), nil
}
