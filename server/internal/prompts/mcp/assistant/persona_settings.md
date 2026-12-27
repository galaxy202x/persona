{{if eq .Lang "ja"}}Persona の設定を読み取り・変更します。`list`（`category`/`query`）→`get`。変更は所有者確認後（`autonomous` はカードなし監査）、秘密情報は電話入力。端末は `scope: "device"` と `target`、`unconfirmed` は先に再読み直し。詳細は `persona-settings` スキル。大きな JSON の `get` は `offset`/`next_offset` でページ化し `data` を連結します。{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}Persona 设置，`list` 后 `get`，分页拼接 `data`。只改用户要求项，须本人确认（`autonomous` 免卡审计）。密钥在手机填。设备用 `device` 和 `target`。`unconfirmed` 先读再重试。详见 `persona-settings`。{{else}}Read or change Persona settings: `list`, then `get`; oversized JSON pages via `offset`/`next_offset`, concatenate `data`. Change only requested items; owner approval required (cardless audited under `autonomous`); secrets entered on the phone. Devices use `device` and `target`; re-read on `unconfirmed`. See the `persona-settings` skill.{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "action": {
      "type": "string",
      "enum": ["list", "get", "set", "test", "add", "remove", "batch", "reset"],
      "description": "default list"
    },
    "key": {
      "type": "string",
      "description": "key from list"
    },
    "grant_scope": {
      "type": "boolean",
      "description": "{{if eq .Lang "ja"}}ガイド専用：初回の段階的拡張切替時、本会話で同設定の再切替を24h以内に最大8回許可{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}仅引导：首次分阶段切扩展时，允许本对话 24h 内同键再切≤8 次{{else}}Guided mode only: on first staged extension switch, allow up to 8 more switches of this key within 24h in this conversation{{end}}"
    },
    "scope": {
      "type": "string",
      "enum": ["device"],
      "description": "{{if eq .Lang "ja"}}ブラウザー/デスクトップの端末設定{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}浏览器/桌面本地设置{{else}}Browser/desktop local preferences{{end}}"
    },
    "target": {
      "type": "string",
      "description": "{{if eq .Lang "ja"}}端末一覧の対象 ID{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}设备列表目标 ID{{else}}Target ID from device list{{end}}"
    },
    "category": {
      "type": "string",
      "description": "{{if eq .Lang "ja"}}list 用カテゴリ名（省略で全検索）{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}list 分类名，省略查全类{{else}}list only: category name (omit for all){{end}}"
    },
    "query": {
      "type": "string",
      "description": "{{if eq .Lang "ja"}}list 用検索語（キー/名前/説明）{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}list 按键/名/说明搜索{{else}}list only: search key, title, or description{{end}}"
    },
    "value": {
      "type": ["string", "number", "integer", "boolean", "object", "array", "null"],
      "description": "value, provider ID, or item"
    },
    "id": {
      "type": "string",
      "description": "remove item ID"
    },
    "changes": {
      "type": "array",
      "minItems": 1,
      "items": {
        "type": "object",
        "required": ["action", "key"],
        "properties": {
          "action": {"type": "string", "enum": ["set", "add", "remove"]},
          "key": {"type": "string"},
          "value": {"type": ["string", "number", "integer", "boolean", "object", "array", "null"]},
          "id": {"type": "string"}
        },
        "additionalProperties": false
      },
      "description": "atomic batch (one card)"
    },
    "offset": {
      "type": "integer",
      "minimum": 0,
      "description": "{{if eq .Lang "ja"}}get のバイトオフセット（0、次は next_offset）{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}get 字节偏移；从 0 开始，续读 next_offset{{else}}get byte offset; start 0, continue next_offset{{end}}"
    },
    "max_bytes": {
      "type": "integer",
      "minimum": 512,
      "description": "{{if eq .Lang "ja"}}get のページサイズ上限{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}get 分页大小上限{{else}}get page size cap{{end}}"
    },
    "reason": {
      "type": "string"
    },
    "user_quote": {
      "type": "string",
      "description": "exact owner words; never invent"
    }
  },
  "additionalProperties": false
}
```
