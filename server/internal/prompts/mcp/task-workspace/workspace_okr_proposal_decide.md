Record the user's explicit decision on a proposal: accept, adjust, snooze (14 days by default) or mute. Use unmute only for a manual user recovery, never because of a read or automatic check. expected_version must equal the proposal's current revision. Retrying the same confirmation is idempotent; a different decision or a stale version is rejected.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id", "decision"],
  "properties": {
    "direction_id": {"type": "string"},
    "tenure_id": {"type": "string"},
    "proposal_id": {"type": "string"},
    "expected_version": {"type": "integer", "minimum": 1},
    "expected_revision": {"type": "integer", "minimum": 1},
    "decision": {"type": "string", "enum": ["accept", "adjust", "snooze", "mute", "unmute"]},
    "action": {"type": "string", "enum": ["accept", "adjust", "snooze", "mute", "unmute"]},
    "feedback": {"type": "string"},
    "snooze_days": {"type": "integer", "minimum": 0},
    "snooze_until": {"type": "string", "format": "date-time"},
    "idempotency_key": {"type": "string"},
    "unmute": {"type": "boolean"}
  }
}
```
