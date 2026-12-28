-- kb_event_checkpoints.retain_progress holds the manager's versioned kbwire.RetainProgress staging
-- snapshot for the next event after the acknowledged position (event_id, next_ref, optional pending
-- delivery metadata, attempts and retry_at). Every write is validated by db.SaveKBRetainProgress
-- before JSON marshaling, and adding a DDL CHECK on this already-shipped table would violate N-1
-- expand-only rolling-upgrade rules.
COMMENT ON COLUMN kb_event_checkpoints.retain_progress IS
    'opaque: versioned kbwire.RetainProgress staging snapshot validated in Go by db.SaveKBRetainProgress before every write; kept without a DDL CHECK on this existing table for N-1 expand-only compatibility';
