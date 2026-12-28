SELECT n.machine_id, origin.id, n.started_at,
       COALESCE(model.started_at_unknown = 'true', false)
FROM candidates n
LEFT JOIN (
    SELECT key, value->>'started_at_unknown' AS started_at_unknown,
           value->>'launch_transcript' AS launch_transcript,
           value->>'external_resume' AS external_resume
    FROM settings
    WHERE starts_with(key, 'node_model.')
    OFFSET 0 -- Keep the JSON projection below the join.
) model ON model.key = 'node_model.' || n.machine_id || '.' || n.session_id
CROSS JOIN LATERAL (VALUES (n.session_id), (model.launch_transcript)) origin(id)
WHERE model.external_resume IS DISTINCT FROM 'true'
  AND (n.launcher <> '' OR n.cwd <> '' OR model.started_at_unknown IS DISTINCT FROM 'true')
  AND origin.id <> ''
