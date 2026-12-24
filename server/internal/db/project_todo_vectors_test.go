package db

// Synthetic test vectors of the project-todo digests. A client that computes them must reproduce every value byte for
// byte. PROJECT_TODO_VECTORS_OUT=<file> writes them; the test always checks the golden.

import (
	"encoding/json"
	"os"
	"testing"
)

type ptVector struct {
	Name   string `json:"name"`
	Input  any    `json:"input"`
	Bytes  string `json:"canonical,omitempty"`
	Digest string `json:"sha256"`
}

func projectTodoVectors() []ptVector {
	const binding = "ptb_00000000000000000000000000000001"
	const manager = "mgr-synth"
	scope := ScopeDigest("proj-synth", "ns-synth", binding, manager)
	notes := "备注 <a&b> line\nnext"
	empty := ""
	title := "合成标题 synthetic"
	lineSep := "a\u2028b\u2029c"
	body := CreateBodyDigest(OriginRefOfLedgerIssue("ledger-issue:12"), title, &notes)
	upd := UpdateBodyDigest(ProjectTodoSet{Title: &title, NotesClear: true, Status: str("done")})
	fd := Sha256Hex([]byte("finalize-1-1 synthetic"))
	canon := map[string]any{"z": 1, "a": "<&>", "m": []any{"中", nil, true}, "n": map[string]any{"b": 2, "a": 1}}
	return []ptVector{
		{Name: "canonical_json", Input: canon, Bytes: string(CanonicalJSON(canon)), Digest: DigestOf(canon)},
		{Name: "scope_digest", Input: map[string]string{"project": "proj-synth", "namespace": "ns-synth", "active_binding_id": binding, "manager_id": manager,
			"rule": "sha256(project 0x1f namespace 0x1f binding 0x1f manager)"}, Digest: scope},
		{Name: "origin_ref_ledger_issue", Input: "ledger-issue:12", Digest: OriginRefOfLedgerIssue("ledger-issue:12")},
		{Name: "create_body_digest_notes", Input: map[string]any{"origin_ref": OriginRefOfLedgerIssue("ledger-issue:12"), "title": title, "notes": notes},
			Bytes: string(CanonicalJSON(map[string]any{"origin_ref": OriginRefOfLedgerIssue("ledger-issue:12"), "title": title, "notes": notes, "v": 1})), Digest: body},
		{Name: "create_body_digest_notes_absent", Input: map[string]any{"origin_ref": OriginRefOfLedgerIssue("ledger-issue:12"), "title": title},
			Bytes:  string(CanonicalJSON(map[string]any{"origin_ref": OriginRefOfLedgerIssue("ledger-issue:12"), "title": title, "notes": nil, "v": 1})),
			Digest: CreateBodyDigest(OriginRefOfLedgerIssue("ledger-issue:12"), title, nil)},
		{Name: "create_body_digest_notes_empty_equals_absent", Input: map[string]any{"origin_ref": OriginRefOfLedgerIssue("ledger-issue:12"), "title": title, "notes": ""},
			Bytes:  string(CanonicalJSON(map[string]any{"origin_ref": OriginRefOfLedgerIssue("ledger-issue:12"), "title": title, "notes": nil, "v": 1})),
			Digest: CreateBodyDigest(OriginRefOfLedgerIssue("ledger-issue:12"), title, &empty)},
		{Name: "canonical_json_u2028_u2029", Input: map[string]any{"title": lineSep},
			Bytes: string(CanonicalJSON(map[string]any{"title": lineSep})), Digest: DigestOf(map[string]any{"title": lineSep})},
		{Name: "create_body_digest_u2028_u2029", Input: map[string]any{"origin_ref": OriginRefOfLedgerIssue("ledger-issue:13"), "title": lineSep},
			Bytes:  string(CanonicalJSON(map[string]any{"origin_ref": OriginRefOfLedgerIssue("ledger-issue:13"), "title": lineSep, "notes": nil, "v": 1})),
			Digest: CreateBodyDigest(OriginRefOfLedgerIssue("ledger-issue:13"), lineSep, nil)},
		{Name: "notes_hmac_fictitious_key", Input: map[string]any{"key_utf8": "fictitious-isolated-test-key-not-a-secret", "scope_digest": scope,
			"notes": notes, "rule": "hex(HMAC-SHA256(key, scope_digest 0x1f notes))"},
			Digest: NotesHMAC([]byte("fictitious-isolated-test-key-not-a-secret"), scope, notes)},
		{Name: "update_body_digest", Input: map[string]any{"set": map[string]any{"title": title, "notes": nil, "status": "done"}},
			Bytes: string(CanonicalJSON(map[string]any{"set": map[string]any{"title": title, "notes": nil, "status": "done"}, "v": 1})), Digest: upd},
		{Name: "op_identity_create", Input: map[string]any{"binding_id": binding, "role": "writer", "op_type": "create", "scope_digest": scope,
			"source_key": "ledger-issue:12", "body_digest": body, "v": 1}, Digest: OpIdentity(binding, "writer", "create", scope, "ledger-issue:12", "", "", 0, body)},
		{Name: "op_identity_update", Input: map[string]any{"binding_id": binding, "role": "writer", "op_type": "update", "scope_digest": scope,
			"source_key": "ledger-issue:11", "todo_id": "todo-synth-11", "instance_id": "pti_00000000000000000000000000000011", "base_version": 3,
			"body_digest": upd, "v": 1}, Digest: OpIdentity(binding, "writer", "update", scope, "ledger-issue:11", "todo-synth-11", "pti_00000000000000000000000000000011", 3, upd)},
		{Name: "finalize_genesis", Input: map[string]string{"rule": "sha256(\"project-todo-finalize-genesis:v1\" || scope_digest)", "scope_digest": scope}, Digest: FinalizeGenesis(scope)},
		{Name: "approval_genesis", Input: map[string]string{"rule": "sha256(\"project-todo-approval-genesis:v1\" || scope_digest)", "scope_digest": scope}, Digest: ApprovalGenesis(scope)},
		{Name: "attempt_id", Input: map[string]any{"rule": "sha256(scope_digest 0x1f r 0x1f a 0x1f fd), r and a decimal", "scope_digest": scope, "r": 1, "a": 1, "fd": fd},
			Digest: AttemptID(scope, 1, 1, fd)},
		{Name: "evidence_list_digest", Input: []string{"pta_00000000000000000000000000000002", "pta_00000000000000000000000000000001"},
			Digest: EvidenceListDigest([]string{"pta_00000000000000000000000000000002", "pta_00000000000000000000000000000001"})},
		{Name: "scope_split_digest", Input: map[string]any{"A": []int{2, 1}, "X": []int{5, 4}, "O": []int{3}}, Digest: ScopeSplitDigest([]int{2, 1}, []int{5, 4}, []int{3})},
		{Name: "token_hash", Input: "ptc_" + "00000000000000000000000000000000000000000000000000000000000000aa",
			Digest: Sha256Hex([]byte("ptc_00000000000000000000000000000000000000000000000000000000000000aa"))},
	}
}

func TestProjectTodoVectorsGolden(t *testing.T) {
	got, err := json.MarshalIndent(projectTodoVectors(), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if out := os.Getenv("PROJECT_TODO_VECTORS_OUT"); out != "" {
		if err := os.WriteFile(out, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("testdata/project_todo_vectors.json")
	if err != nil {
		t.Skipf("golden not written yet: %v", err)
	}
	if string(want) != string(got) {
		t.Fatal("project-todo vectors changed: a contract change, re-issue the contract")
	}
}
