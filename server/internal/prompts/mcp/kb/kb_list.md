Local time. Topics by size or domain/root group. Recordings newest first. Retention recording_text_days/minutes_days (forever by default). RFC3339 [since,until), connector source, project status.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["kind"],
  "properties": {
    "kind": {
      "type": "string",
      "enum": ["projects", "chats", "people", "docs", "meetings", "events", "recordings", "topics"]
    },
    "tag": {
      "type": "string"
    },
    "include_provenance": {
      "type": "boolean",
      "default": false
    },
    "include_untitled": {
      "type": "boolean",
      "default": false
    },
    "group": {
      "type": "string",
      "enum": ["domain"]
    },
    "body_state": {
      "type": "array",
      "items": {
        "type": "string",
        "pattern": "^(complete|pending_sync|truncated|denied_permission|restricted_l4|unsupported_type|no_minutes|not_found|too_large)?$"
      }
    },
    "limit": {
      "type": "integer",
      "default": 30
    },
    "since": {
      "type": "string"
    },
    "until": {
      "type": "string"
    },
    "source": {
      "type": "string"
    },
    "status": {
      "type": "string",
      "pattern": "^(active|paused|done|ignored)?$"
    }
  }
}
```
