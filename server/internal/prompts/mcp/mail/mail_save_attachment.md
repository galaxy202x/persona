Save a mail_read attachment locally under attachments/mail (25 MB max). Returns a unique path. Leaves read status unchanged.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "account_id": {
      "type": "string"
    },
    "uid": {
      "type": "integer"
    },
    "mailbox": {
      "type": "string",
      "description": "Default INBOX"
    },
    "attachment_id": {
      "type": "string"
    },
    "dir": {
      "type": "string",
      "description": "Relative subfolder without .. or hidden folders"
    }
  },
  "required": [
    "account_id",
    "uid",
    "attachment_id"
  ],
  "additionalProperties": false
}
```
