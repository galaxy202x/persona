Read a direction's current OKR cycle, the latest current value, baseline, trend and freshness for every metric, the four independent controls and recent measurement intervals. If tenure_id is omitted, the direction's authoritative scope is resolved automatically; pass an explicit historical tenure_id to read an earlier tenure. This is read-only: it never starts collection, proposals or notifications.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id"],
  "properties": {
    "direction_id": {"type": "string"},
    "tenure_id": {"type": "string"}
  }
}
```
