Update one or more of a direction tenure's four independent controls. ui_visible, target_accepted, collection_authorized and alerts_subscribed never imply one another. Omit fields that must stay unchanged. Supplying expected_revision enables optimistic concurrency checking. unmute=true is not a fifth control; it is an explicit user-requested recovery from durable guidance mute.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id"],
  "properties": {
    "direction_id": {"type": "string"},
    "tenure_id": {"type": "string"},
    "expected_revision": {"type": "integer", "minimum": 0},
    "ui_visible": {"type": "boolean"},
    "target_accepted": {"type": "boolean"},
    "collection_authorized": {"type": "boolean"},
    "alerts_subscribed": {"type": "boolean"},
    "unmute": {"type": "boolean"}
  }
}
```
