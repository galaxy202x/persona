-- Expand-only Manager tables for project-scoped integration to-dos (first release: one-way stop and hand back to the
-- previous ledger). Nothing here touches an existing table: a change of a mapped to-do is found by comparing its row with
-- the digest its instance keeps (project_todo_track.go). Older servers ignore every table here.

-- A scope is one (project, namespace) an integration writes into. Its status, delivery gate, generation and phase move
-- only forward under FOR UPDATE on this row; in-flight integration writes hold FOR SHARE until they commit.
CREATE TABLE IF NOT EXISTS project_todo_scopes (
    scope_id          text PRIMARY KEY CHECK (scope_id ~ '^pts_[0-9a-f]{16,64}$'),
    project           text NOT NULL CHECK (length(project) BETWEEN 1 AND 256),
    namespace         text NOT NULL CHECK (length(namespace) BETWEEN 1 AND 128),
    status            text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'enabled', 'stopped', 'disabled')),
    delivery_gate     text NOT NULL DEFAULT 'closed' CHECK (delivery_gate IN ('closed', 'open')),
    phase             text NOT NULL DEFAULT 'pending' CHECK (phase IN ('pending', 'frozen', 'previewed', 'enabled',
                          'delivering', 'stopping', 'stopped', 'ledger_released')),
    generation        bigint NOT NULL DEFAULT 1 CHECK (generation >= 1),
    active_binding_id text NOT NULL CHECK (active_binding_id ~ '^ptb_[0-9a-f]{16,64}$'),
    manager_id        text NOT NULL CHECK (length(manager_id) BETWEEN 1 AND 128),
    enabled_once      boolean NOT NULL DEFAULT false,
    scope_digest      text NOT NULL CHECK (scope_digest ~ '^[0-9a-f]{64}$'),
    freeze_f_sha      text CHECK (freeze_f_sha IS NULL OR freeze_f_sha ~ '^[0-9a-f]{64}$'),
    freeze_s_sha      text CHECK (freeze_s_sha IS NULL OR freeze_s_sha ~ '^[0-9a-f]{64}$'),
    -- opaque: the frozen ledger's per-entry digests and the owner's scope split {A, X, O}; written once at freeze.
    freeze_items      jsonb CHECK (freeze_items IS NULL OR jsonb_typeof(freeze_items) = 'object'),
    entry_evidence_sha text CHECK (entry_evidence_sha IS NULL OR entry_evidence_sha ~ '^[0-9a-f]{64}$'),
    created_at        timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (project, namespace)
);

-- The one-way phase log: append only (project_todo_append_only).
CREATE TABLE IF NOT EXISTS project_todo_cutover (
    scope_id        text NOT NULL REFERENCES project_todo_scopes (scope_id),
    seq             bigint NOT NULL CHECK (seq >= 1),
    phase           text NOT NULL CHECK (phase IN ('pending', 'frozen', 'previewed', 'enabled', 'delivering', 'stopping',
                        'stopped', 'ledger_released')),
    generation      bigint NOT NULL CHECK (generation >= 1),
    by_actor        text NOT NULL CHECK (length(by_actor) BETWEEN 1 AND 128),
    evidence_sha256 text NOT NULL CHECK (evidence_sha256 ~ '^[0-9a-f]{64}$'),
    at              timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (scope_id, seq)
);

-- ptc_ credentials: only the hash is stored. A credential belongs to one binding of one scope and has a role.
CREATE TABLE IF NOT EXISTS project_todo_credentials (
    credential_id text PRIMARY KEY CHECK (credential_id ~ '^ptk_[0-9a-f]{16,64}$'),
    scope_id      text NOT NULL REFERENCES project_todo_scopes (scope_id),
    binding_id    text NOT NULL CHECK (binding_id ~ '^ptb_[0-9a-f]{16,64}$'),
    role          text NOT NULL CHECK (role IN ('writer', 'reader')),
    token_hash    text NOT NULL UNIQUE CHECK (token_hash ~ '^[0-9a-f]{64}$'),
    generation    bigint NOT NULL DEFAULT 1 CHECK (generation >= 1),
    revoked_at    timestamptz,
    created_at    timestamptz NOT NULL DEFAULT clock_timestamp()
);

-- Key gates serialize writes per source key. Only the create paths (R2, its adjudication, adopt) insert them.
CREATE TABLE IF NOT EXISTS project_todo_key_gates (
    scope_id   text NOT NULL REFERENCES project_todo_scopes (scope_id),
    source_key text NOT NULL CHECK (source_key ~ '^ledger-issue:[1-9][0-9]{0,8}$'),
    PRIMARY KEY (scope_id, source_key)
);

-- Instances: one per integration-made to-do. tracked_digest is the digest of the to-do's tracked fields the revision
-- stands for: a reader that finds the row different moves the revision first. It covers the notes and never leaves this
-- table; a closed instance has none. closed when the to-do row is deleted (todo_created_at tells a row made again with
-- the id from the original), for good. instance_id is never reused.
CREATE TABLE IF NOT EXISTS project_todo_instances (
    todo_id     text PRIMARY KEY,
    instance_id text NOT NULL UNIQUE CHECK (instance_id ~ '^pti_[0-9a-f]{16,64}$'),
    scope_id    text NOT NULL REFERENCES project_todo_scopes (scope_id),
    revision    bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
    closed      boolean NOT NULL DEFAULT false,
    tracked_digest  text CHECK (tracked_digest IS NULL OR tracked_digest ~ '^[0-9a-f]{64}$'),
    tracked_project text NOT NULL,
    todo_created_at timestamptz NOT NULL,
    CHECK (closed OR tracked_digest IS NOT NULL)
);

-- source_key -> to-do, per scope. Rows are never deleted: a removed to-do keeps its key retired.
CREATE TABLE IF NOT EXISTS project_todo_mappings (
    scope_id     text NOT NULL REFERENCES project_todo_scopes (scope_id),
    source_key   text NOT NULL CHECK (source_key ~ '^ledger-issue:[1-9][0-9]{0,8}$'),
    todo_id      text NOT NULL UNIQUE,
    instance_id  text NOT NULL UNIQUE,
    origin_ref   text NOT NULL CHECK (origin_ref ~ '^[0-9a-f]{64}$'),
    body_digest  text NOT NULL CHECK (body_digest ~ '^[0-9a-f]{64}$'),
    via          text NOT NULL CHECK (via IN ('create', 'adopt')),
    created_at   timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (scope_id, source_key)
);

-- The business identity side table: (scope, origin_ref) is unique for ever.
CREATE TABLE IF NOT EXISTS project_todo_origin_refs (
    scope_id   text NOT NULL REFERENCES project_todo_scopes (scope_id),
    origin_ref text NOT NULL CHECK (origin_ref ~ '^[0-9a-f]{64}$'),
    source_key text NOT NULL CHECK (source_key ~ '^ledger-issue:[1-9][0-9]{0,8}$'),
    PRIMARY KEY (scope_id, origin_ref)
);

-- Operation terminals keyed by (binding_id, op_id). A terminal never changes (append only).
CREATE TABLE IF NOT EXISTS project_todo_ops (
    binding_id  text NOT NULL CHECK (binding_id ~ '^ptb_[0-9a-f]{16,64}$'),
    op_id       text NOT NULL CHECK (op_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
    scope_id    text NOT NULL REFERENCES project_todo_scopes (scope_id),
    op_identity text NOT NULL CHECK (op_identity ~ '^[0-9a-f]{64}$'),
    op_type     text NOT NULL CHECK (op_type IN ('create', 'update')),
    source_key  text NOT NULL CHECK (source_key ~ '^ledger-issue:[1-9][0-9]{0,8}$'),
    outcome     text NOT NULL CHECK (outcome IN ('created', 'replayed', 'updated', 'version_conflict', 'source_key_reused',
                    'source_key_retired', 'source_key_unavailable', 'origin_ref_reused', 'origin_ref_retired',
                    'reopen_unsupported', 'has_dependents', 'blocked_by_policy', 'policy_rejected', 'system_failed')),
    -- opaque: the terminal's result fields as the op contract returns them (todo_id, instance_ref, versions, code).
    result      jsonb NOT NULL CHECK (jsonb_typeof(result) = 'object'),
    created_at  timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (binding_id, op_id)
);

-- Append-only audit: route refusals, attempts, terminals, phase moves, admin commands. Never the request body.
CREATE TABLE IF NOT EXISTS project_todo_audit (
    id       bigserial PRIMARY KEY,
    scope_id text,
    kind     text NOT NULL CHECK (length(kind) BETWEEN 1 AND 64),
    actor    text NOT NULL DEFAULT '' CHECK (length(actor) <= 128),
    -- opaque: per-kind audit facts (codes, digests, ids); no request bodies or contents.
    detail   jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(detail) = 'object'),
    at       timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX IF NOT EXISTS idx_project_todo_audit_scope ON project_todo_audit (scope_id, id);

-- Projection and refresh registry, one row per successful business write.
CREATE TABLE IF NOT EXISTS project_todo_projections (
    op_key      text PRIMARY KEY CHECK (length(op_key) BETWEEN 1 AND 160),
    scope_id    text NOT NULL REFERENCES project_todo_scopes (scope_id),
    todo_id     text NOT NULL,
    instance_id text NOT NULL,
    revision    bigint NOT NULL CHECK (revision >= 1),
    state       text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'projected', 'refresh_scheduled',
                    'retired_before_publish', 'blocked')),
    updated_at  timestamptz NOT NULL DEFAULT clock_timestamp()
);

-- Completion follow-up obligations, written with a real completion.
CREATE TABLE IF NOT EXISTS project_todo_followups (
    op_key     text NOT NULL CHECK (length(op_key) BETWEEN 1 AND 160),
    kind       text NOT NULL CHECK (kind IN ('todo_row_set', 'category_refresh', 'task_outcome', 'push_over')),
    scope_id   text NOT NULL REFERENCES project_todo_scopes (scope_id),
    todo_id    text NOT NULL,
    redoable   boolean NOT NULL,
    state      text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'fulfilled', 'manual')),
    started_by text NOT NULL DEFAULT '' CHECK (length(started_by) <= 64),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (op_key, kind)
);

-- Owner decisions on integrity items (manual follow-ups, blocked projections). Append only.
CREATE TABLE IF NOT EXISTS project_todo_integrity_decisions (
    id       bigserial PRIMARY KEY,
    scope_id text NOT NULL REFERENCES project_todo_scopes (scope_id),
    item     text NOT NULL CHECK (length(item) BETWEEN 1 AND 200),
    decision text NOT NULL CHECK (decision IN ('done_by_hand', 'no_action', 'other')),
    note     text NOT NULL DEFAULT '' CHECK (length(note) <= 512),
    actor    text NOT NULL CHECK (length(actor) BETWEEN 1 AND 128),
    at       timestamptz NOT NULL DEFAULT clock_timestamp()
);

-- Adopt evidence: what one adopt made, against the frozen ledger. Append only.
CREATE TABLE IF NOT EXISTS project_todo_adopt_evidence (
    evidence_id text PRIMARY KEY CHECK (evidence_id ~ '^pta_[0-9a-f]{16,64}$'),
    scope_id    text NOT NULL REFERENCES project_todo_scopes (scope_id),
    n           integer NOT NULL CHECK (n BETWEEN 1 AND 999999999),
    source_key  text NOT NULL CHECK (source_key ~ '^ledger-issue:[1-9][0-9]{0,8}$'),
    origin_ref  text NOT NULL CHECK (origin_ref ~ '^[0-9a-f]{64}$'),
    todo_id     text NOT NULL,
    instance_id text NOT NULL,
    revision    bigint NOT NULL CHECK (revision >= 1),
    f_sha       text NOT NULL CHECK (f_sha ~ '^[0-9a-f]{64}$'),
    s_sha       text NOT NULL CHECK (s_sha ~ '^[0-9a-f]{64}$'),
    entry_sha   text NOT NULL CHECK (entry_sha ~ '^[0-9a-f]{64}$'),
    at          timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (scope_id, source_key)
);

-- Enable verification rounds V_seq and the owner's approval of one; only the newest seq's approval enables.
CREATE TABLE IF NOT EXISTS project_todo_verifications (
    scope_id      text NOT NULL REFERENCES project_todo_scopes (scope_id),
    seq           bigint NOT NULL CHECK (seq >= 1),
    v_digest      text NOT NULL CHECK (v_digest ~ '^[0-9a-f]{64}$'),
    all_match     boolean NOT NULL,
    -- opaque: V_seq rows {n, todo_id, instance_id, revision, field_digest, ledger_entry_sha256, match}.
    rows          jsonb NOT NULL CHECK (jsonb_typeof(rows) = 'array'),
    approved_by   text CHECK (approved_by IS NULL OR length(approved_by) BETWEEN 1 AND 128),
    approved_at   timestamptz,
    report_sha    text CHECK (report_sha IS NULL OR report_sha ~ '^[0-9a-f]{64}$'),
    entry_sha     text CHECK (entry_sha IS NULL OR entry_sha ~ '^[0-9a-f]{64}$'),
    seal_sha      text NOT NULL CHECK (seal_sha ~ '^[0-9a-f]{64}$'),
    preview_digest text NOT NULL CHECK (preview_digest ~ '^[0-9a-f]{64}$'),
    at            timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (scope_id, seq)
);

-- Handover exports (E1, E2): the four-class export and the Persona facts digest taken in the same snapshot. An
-- approval names an E2 export and is bound to its facts. Append only.
CREATE TABLE IF NOT EXISTS project_todo_handover_exports (
    scope_id      text NOT NULL REFERENCES project_todo_scopes (scope_id),
    export_id     text NOT NULL CHECK (export_id ~ '^pte_[0-9a-f]{16,64}$'),
    kind          text NOT NULL CHECK (kind IN ('E1', 'E2')),
    export_digest text NOT NULL CHECK (export_digest ~ '^[0-9a-f]{64}$'),
    facts_digest  text NOT NULL CHECK (facts_digest ~ '^[0-9a-f]{64}$'),
    -- opaque: the export body (four classes per key); later exports take last_in_scope only from active entries here.
    body          jsonb NOT NULL CHECK (jsonb_typeof(body) = 'object'),
    finalize_round  bigint NOT NULL CHECK (finalize_round >= 1),
    finalize_digest text NOT NULL CHECK (finalize_digest ~ '^[0-9a-f]{64}$'),
    decisions_digest text NOT NULL CHECK (decisions_digest ~ '^[0-9a-f]{64}$'),
    at            timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (scope_id, export_id),
    UNIQUE (scope_id, export_digest)
);

-- Finalization chain (one row per round) and its registration fence.
CREATE TABLE IF NOT EXISTS project_todo_finalizations (
    scope_id    text NOT NULL REFERENCES project_todo_scopes (scope_id),
    round       bigint NOT NULL CHECK (round >= 1),
    attempt     bigint NOT NULL CHECK (attempt >= 1),
    attempt_id  text NOT NULL CHECK (attempt_id ~ '^[0-9a-f]{64}$'),
    digest      text NOT NULL CHECK (digest ~ '^[0-9a-f]{64}$'),
    prev_sha256 text NOT NULL CHECK (prev_sha256 ~ '^[0-9a-f]{64}$'),
    at          timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (scope_id, round)
);

CREATE TABLE IF NOT EXISTS project_todo_finalize_fence (
    scope_id           text NOT NULL REFERENCES project_todo_scopes (scope_id),
    round              bigint NOT NULL CHECK (round >= 1),
    max_closed_attempt bigint NOT NULL DEFAULT 0 CHECK (max_closed_attempt >= 0),
    PRIMARY KEY (scope_id, round)
);

-- Catch-up approvals C_{r,k}: k counts across rounds; append only.
CREATE TABLE IF NOT EXISTS project_todo_approvals (
    scope_id             text NOT NULL REFERENCES project_todo_scopes (scope_id),
    k                    bigint NOT NULL CHECK (k >= 1),
    r                    bigint NOT NULL CHECK (r >= 1),
    finalize_digest      text NOT NULL CHECK (finalize_digest ~ '^[0-9a-f]{64}$'),
    e2_digest            text NOT NULL CHECK (e2_digest ~ '^[0-9a-f]{64}$'),
    facts_digest         text NOT NULL CHECK (facts_digest ~ '^[0-9a-f]{64}$'),
    prev_approval_digest text NOT NULL CHECK (prev_approval_digest ~ '^[0-9a-f]{64}$'),
    plan_digest          text NOT NULL CHECK (plan_digest ~ '^[0-9a-f]{64}$'),
    approval_digest      text NOT NULL UNIQUE CHECK (approval_digest ~ '^[0-9a-f]{64}$'),
    approved_by          text NOT NULL CHECK (length(approved_by) BETWEEN 1 AND 128),
    at                   timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (scope_id, k)
);

-- Catch-up/release ownership: created by the stop transaction with epoch 0 and no holder.
CREATE TABLE IF NOT EXISTS project_todo_release_owner (
    scope_id    text PRIMARY KEY REFERENCES project_todo_scopes (scope_id),
    owner_id    text NOT NULL DEFAULT '' CHECK (length(owner_id) <= 128),
    owner_epoch bigint NOT NULL DEFAULT 0 CHECK (owner_epoch >= 0)
);

-- Durable catch-up claims (block 5 design v3 §2): committed before the ledger is written, released only by an
-- explicit close. While one is held this program's own writes of the scope's mapped to-dos, finalize registration,
-- approval registration and release refuse. At most one held claim per scope.
CREATE TABLE IF NOT EXISTS project_todo_catchup_claims (
    claim_id        text PRIMARY KEY CHECK (claim_id ~ '^ptq_[0-9a-f]{16,64}$'),
    scope_id        text NOT NULL REFERENCES project_todo_scopes (scope_id),
    claim_seq       bigint NOT NULL CHECK (claim_seq >= 1),
    owner_id        text NOT NULL CHECK (length(owner_id) BETWEEN 1 AND 128),
    owner_epoch     bigint NOT NULL CHECK (owner_epoch >= 1),
    approval_digest text NOT NULL CHECK (approval_digest ~ '^[0-9a-f]{64}$'),
    plan_digest     text NOT NULL CHECK (plan_digest ~ '^[0-9a-f]{64}$'),
    item            bigint NOT NULL CHECK (item >= 0),
    state           text NOT NULL DEFAULT 'held' CHECK (state IN ('held', 'closed')),
    opened_at       timestamptz NOT NULL DEFAULT clock_timestamp(),
    closed_at       timestamptz,
    close_reason    text CHECK (close_reason IS NULL OR close_reason ~ '^[a-z][a-z_]{0,63}$'),
    UNIQUE (scope_id, claim_seq)
);
CREATE UNIQUE INDEX IF NOT EXISTS project_todo_catchup_claims_one_held ON project_todo_catchup_claims (scope_id) WHERE state = 'held';

-- Instance events: created, revised, moved, closed, each written when the change was found. closed keeps only the
-- approved minimum fields, and none of them when the row was found gone (title_snapshot is null).
CREATE TABLE IF NOT EXISTS todo_instance_events (
    id                  bigserial PRIMARY KEY,
    instance_id         text NOT NULL,
    todo_id             text NOT NULL,
    scope_id            text NOT NULL,
    kind                text NOT NULL CHECK (kind IN ('created', 'revised', 'moved', 'closed')),
    revision            bigint NOT NULL CHECK (revision >= 1),
    project             text NOT NULL DEFAULT '',
    last_revision       bigint,
    title_snapshot      text,
    status_at_close     text CHECK (status_at_close IS NULL OR status_at_close IN ('open', 'done', 'failed')),
    start_error_present boolean,
    done_at             timestamptz,
    deleted_at          timestamptz,
    deleted_via         text CHECK (deleted_via IS NULL OR length(deleted_via) <= 64),
    notes_hmac          text CHECK (notes_hmac IS NULL OR notes_hmac ~ '^[0-9a-f]{64}$'),
    at                  timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX IF NOT EXISTS idx_todo_instance_events_instance ON todo_instance_events (instance_id, id);
CREATE INDEX IF NOT EXISTS idx_todo_instance_events_scope ON todo_instance_events (scope_id, id);

-- Append-only guard for the logs above.
CREATE OR REPLACE FUNCTION project_todo_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'project_todo: % is append only', TG_TABLE_NAME USING ERRCODE = 'restrict_violation';
END;
$$;

DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['project_todo_cutover', 'project_todo_ops', 'project_todo_audit',
        'project_todo_integrity_decisions', 'project_todo_adopt_evidence', 'project_todo_finalizations',
        'project_todo_approvals', 'project_todo_handover_exports', 'todo_instance_events', 'project_todo_mappings', 'project_todo_origin_refs'] LOOP
        IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = t || '_append_only') THEN
            EXECUTE format('CREATE TRIGGER %I BEFORE UPDATE OR DELETE ON %I FOR EACH ROW EXECUTE FUNCTION project_todo_append_only()',
                t || '_append_only', t);
        END IF;
    END LOOP;
END;
$$;
