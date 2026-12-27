{{if .Sota}}Call a folded tool by exact name with arguments per its schema from `persona_tools_search` ({} allowed). Normal checks, file/clipboard rewrites, visibility and op IDs apply. Approvals and usage retain the original name.{{else}}Call a Persona tool outside the advertised core set by its exact original name with the arguments object its schema (from `persona_tools_search`) describes. The call is unpacked in the Persona MCP server and runs the same parameter checks, file/clipboard rewrites, approval cards, visibility rules, op ids and usage recording as the direct call; approvals and statistics use the original name.{{end}} Call advertised core tools by their own names instead. Never invoke `persona_tools_search`, `persona_tool_call`, `work_tools_search` or `persona_call` through this tool.{{if not .Sota}}{{template "shared/mcp_language" .}}{{end}}

```json
{
  "type": "object",
  "required": [
    "name"
  ],
  "properties": {
    "name": {
      "type": "string"{{if not .Sota}},
      "description": "Exact original name of a folded tool from persona_tools_search."{{end}}
    },
    "arguments": {
      "type": "object"{{if not .Sota}},
      "description": "The original tool's arguments; an empty object is allowed."{{end}}
    }
  },
  "additionalProperties": false
}
```
