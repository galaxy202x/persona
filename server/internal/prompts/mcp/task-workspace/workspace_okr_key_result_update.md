Update one key result of an existing direction OKR cycle by its stable `id`. The judgment (`status`, `reason`, `gap`, `next`, acceptance and evidence) is written by the live direction lead only; the server never infers it from metric numbers. Send `expected_revision` equal to the cycle's current revision. Every other field is optional: omitted fields keep their stored value, so this is a partial update. When `status` changes, the server records the old status, new status and reason as an evidence milestone in the same commit; changing other fields creates no milestone.

`status` is one of `met`, `partial`, `not_met`, `paused`. `evidence` is a list of at most 10 `{title, url}` links; URLs must be `http`/`https` or a site-local path beginning with one slash. `metric_ids` may only reference metrics already defined on the same cycle and are supporting numbers, not the judgment. `next` is plain text describing what is being done, what follows and what blocks it; do not put date fields in it. `verified_commit` and `verified_at` are the last verification commit and time; omit both when the result has not been verified.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id", "cycle_id", "key_result_id", "expected_revision"],
  "properties": {
    "direction_id": {"type": "string"},
    "tenure_id": {"type": "string"},
    "cycle_id": {"type": "string"},
    "key_result_id": {"type": "string"},
    "expected_revision": {"type": "integer", "minimum": 1},
    "title": {"type": "string", "maxLength": 200},
    "status": {"type": "string", "enum": ["met", "partial", "not_met", "paused"]},
    "acceptance": {"type": "string", "maxLength": 2000},
    "reason": {"type": "string", "maxLength": 2000},
    "gap": {"type": "string", "maxLength": 2000},
    "next": {"type": "string", "maxLength": 2000},
    "evidence": {
      "type": "array",
      "maxItems": 10,
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["title", "url"],
        "properties": {
          "title": {"type": "string", "maxLength": 200},
          "url": {"type": "string", "maxLength": 2048}
        }
      }
    },
    "verified_commit": {"type": "string", "maxLength": 128},
    "verified_at": {"type": "string", "format": "date-time"},
    "metric_ids": {
      "type": "array",
      "items": {"type": "string"},
      "uniqueItems": true
    }
  }
}
```
