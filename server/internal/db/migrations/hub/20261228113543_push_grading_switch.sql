-- Serialize with pushGradingWrite, including a first toggle with no row to lock.
SELECT pg_advisory_xact_lock(hashtextextended('push_grading:hub_settings', 0));

-- Only fill an unset choice. A version-only base keeps the default implicit
-- and lets v0.10.1 and v0.27.0 update it on a first toggle after rollback.
INSERT INTO hub_settings AS base (key, value)
SELECT 'hub.push_grading', jsonb_strip_nulls(jsonb_build_object('version', 1, 'enabled',
    (SELECT value FROM hub_settings WHERE key = 'hub.ln_mode' AND jsonb_typeof(value) = 'boolean')))
ON CONFLICT (key) DO UPDATE
SET value = jsonb_set(base.value, '{enabled}', EXCLUDED.value->'enabled'), updated_at = now()
WHERE base.value->'version' = '1'::jsonb AND base.value->>'enabled' IS NULL AND EXCLUDED.value ? 'enabled';

-- Older switch readers need the same value even if the mirror was missing or stale.
INSERT INTO hub_settings AS mirror (key, value)
SELECT 'hub.ln_mode', value->'enabled' FROM hub_settings
WHERE key = 'hub.push_grading' AND value->'version' = '1'::jsonb AND jsonb_typeof(value->'enabled') = 'boolean'
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()
WHERE mirror.value IS DISTINCT FROM EXCLUDED.value;
