Send email after phone approval with a clear subject and body. For replies, set in_reply_to to the original Message-ID and append it to the original References chain. {{template "shared/visible_write_entities" .}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "account_id": {
      "type": "string"
    },
    "to": {
      "type": "array",
      "items": {
        "$ref": "#/$defs/address"
      }
    },
    "cc": {
      "type": "array",
      "items": {
        "$ref": "#/$defs/address"
      }
    },
    "bcc": {
      "type": "array",
      "items": {
        "$ref": "#/$defs/address"
      }
    },
    "attachments": {
      "type": "array",
      "description": "Files from mail_read on the sending account. Confirm the files and recipients separately. Never retry an uncertain send.",
      "items": {
        "type": "object",
        "properties": {
          "account_id": {"type": "string"},
          "mailbox": {"type": "string"},
          "uid": {"type": "integer", "minimum": 1},
          "attachment_id": {"type": "string"},
          "filename": {"type": "string"}
        },
        "required": ["account_id", "mailbox", "uid", "attachment_id", "filename"],
        "additionalProperties": false
      }
    },
    "subject": {
      "type": "string"
    },
    "text": {
      "type": "string",
      "description": "Plain-text body"
    },
    "html": {
      "type": "string",
      "description": "Optional HTML body"
    },
    "in_reply_to": {
      "type": "string",
      "description": "Message-ID being replied to"
    },
    "references": {
      "type": "string",
      "description": "Space-separated Message-IDs from the original thread"
    }
  },
  "required": ["account_id", "to", "subject", "text"],
  "$defs": {
    "address": {
      "type": "object",
      "properties": {
        "name": {
          "type": "string"
        },
        "email": {
          "type": "string"
        }
      },
      "required": ["email"]
    }
  },
  "additionalProperties": false
}
```
