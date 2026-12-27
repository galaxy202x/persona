Transition a cycle after its achievement review using archive_and_start_next, archive_only or keep_observing. archive_and_start_next commits archival of the old cycle, the active-pointer switch and the new cycle together; if the next cycle cannot be prepared, the old cycle remains unchanged. expected_revision is the old cycle's current revision.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id", "cycle_id", "expected_revision", "action"],
  "properties": {
    "direction_id": {"type": "string"},
    "tenure_id": {"type": "string"},
    "cycle_id": {"type": "string"},
    "expected_revision": {"type": "integer", "minimum": 1},
    "action": {"type": "string", "enum": ["archive_and_start_next", "archive_only", "keep_observing"]},
    "review_confirmed": {"type": "boolean"},
    "idempotency_key": {"type": "string"},
    "next_cycle": {"type": "object"},
    "next": {"type": "object"},
    "cycle": {"type": "object"},
    "metrics": {"type": "array", "items": {"type": "object"}},
    "series": {"type": "array", "items": {"type": "object"}},
    "measurement": {"type": "object"}
  }
}
```
