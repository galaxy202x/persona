Main/lead,readonly,user_requested,preapproved start now; else/owner_step need 开始. Queued!=started. Edits:readonly=false. Org readonly. Explicit repo URL/path wins. Optional lookup only for repo work. task-plan.md.{{if .CollaborationRoles}} Use a worker role in `tier` or omit for default. Persona tries its ordered fallbacks on the chosen computer. Set `model`, `effort` or `speed` only on explicit request. For a review or verify stage that needs independent checks, set stages[].parallel_roles to 2-4 unique @roles; every seat checks the same commit read-only, and one merged rework returns to the writer.{{end}}

wait_seconds observes only one immediate task dispatch inline ≤50s: completed(this input's reply), question(pending interaction_id), timeout/cancelled/unavailable/interrupted/failed, known input/session IDs. 0/omit=usual receipt. Never answer questions, accept tasks, resend/cancel. task_review still supervises. Older nodes time out, no wrong reply{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": [
    "tasks"
  ],
  "properties": {
    "wait_seconds": {
      "type": "integer",
      "minimum": 0
    },
    "supervisor": {
      "type": "string"
    },
    "preview_parents": {
      "type": "boolean"
    },
    "tasks": {
      "type": "array",
      "minItems": 1,
      "maxItems": 8,
      "items": {
        "type": "object",
        "required": [
          "title",
          "prompt",
          "role",
          "readonly",
          "user_requested",
          "why"
        ],
        "properties": {
          "task_type": {
            "type": "string",
            "enum": ["architecture", "complex_plan", "plan", "research", "development", "frontend", "review", "visual", "diagnose", "unknown"]
          },
          "read_scopes": {{template "shared/read_scopes_schema" .}},
          "title": {
            "type": "string",
            "description": "{{if eq .Lang "en"}}English <20 chars{{else if eq .Lang "ja"}}カードに表示する日本語のタイトル（20文字未満）。{{else}}Chinese <20 chars{{end}}"
          },
          "context": {"type": "string"},
          "prompt": {
            "type": "string"{{if .CollaborationRoles}},
            "description": "{{if eq .Lang "en"}}Match the role's `brief` granularity; see persona-work task-plan.{{else if eq .Lang "ja"}}ロールの `brief` 粒度に合わせる（詳細は task-plan）。{{else}}按角色 `brief` 粒度写，细则见 task-plan。{{end}}"{{end}}
          },
          "agent_notes": {{template "shared/agent_notes_schema" .}},
          "skip_project_memory": {
            "type": "boolean",
            "description": "default false; no project/direction memory in prompt"
          },
{{if .ExecutionPools}}          "pool": {
            "type": "string",
            "description": "id/alias"
          },
{{end}}          "machine": {
            "type": "string",
            "description": "omit=auto"
          },
          "machine_policy": {
            "type": "string",
            "enum": ["fixed", "flexible"]
          },
          "placement_constraints": {
            "type": "object",
            "additionalProperties": false,
            "properties": {
              "os": {"type": "string", "enum": ["linux", "darwin", "windows"]},
              "capabilities": {"type": "array", "maxItems": 16, "items": {"type": "string"}},
              "require_hub": {"type": "boolean"},
              "workload": {"type": "string", "enum": ["light", "standard", "heavy"]},
              "candidate_machines": {"type": "array", "maxItems": 32, "items": {"type": "string"}},
              "required_clis": {"type": "array", "maxItems": 16, "items": {"type": "string"}},
              "required_repo_origin": {"type": "string"},
              "required_egress_class": {"type": "string"},
              "required_skill_fingerprint": {"type": "string"},
              "resource_lock": {"type": "string"}
            }
          },
          "tool_env": {"type": "object", "additionalProperties": {"type": "string"}},
          "cwd": {
            "type": "string",
            "description": "{{if eq .Lang "ja"}}絶対パスか ~/（Space は省略可）{{else}}abs/~/; Space opt{{end}}"
          },
          "workspace": {
            "type": ["string", "object"],
            "oneOf": [
              { "type": "string", "enum": ["new", "none", "scratch"] },
              { "type": "object", "required": ["none"], "additionalProperties": false, "properties": { "none": { "type": "boolean", "const": true } } },
              { "type": "object", "required": ["scratch"], "additionalProperties": false, "properties": { "scratch": { "type": "boolean", "const": true } } },
              { "type": "object", "required": ["backend"], "additionalProperties": false, "properties": { "backend": { "type": "object", "required": ["operation_id"], "additionalProperties": false, "properties": { "operation_id": { "type": "string", "minLength": 1 }, "host": { "type": "string" } } } } },
              { "type": "object", "required": ["container"], "additionalProperties": false, "properties": { "container": { "type": "object", "additionalProperties": false, "properties": { "selected_repo_ids": { "type": "array", "minItems": 1, "items": { "type": "string", "minLength": 1 } }, "operation_id": { "type": "string", "minLength": 1 }, "host": { "type": "string" } } } } },
              { "type": "object", "required": ["existing"], "additionalProperties": false, "properties": { "existing": { "type": "string", "minLength": 1 }, "queue": { "type": "boolean" } } },
              { "type": "object", "required": ["new"], "additionalProperties": false, "properties": { "new": { "type": "object", "additionalProperties": false, "properties": { "branch": { "type": "string" } } } } }
            ]
          },
          "runtime": {"type": "string"},
{{if not .CollaborationRoles}}          "channel": {"type": "string"},
{{end}}          "capability": {"type": "string", "enum": ["readonly", "plan", "workspace", "full"], "description": "Omit to inherit; narrow: permission=acceptEdits"},
{{if not .CollaborationRoles}}          "launcher": {
            "type": "string"
          },
{{end}}          "host": {
            "type": "string"
          },
          "model": {
            "type": "string"
          },
          "model_aliases": {"type":"object","additionalProperties":{"type":"string"}},
          "permission": {
            "type": "string",
            "enum": [
              "default",
              "acceptEdits",
              "plan",
              "auto",
              "bypassPermissions"
            ]
          },
          "role": {
            "type": "string",
            "enum": ["worker", "leader"]
          },
{{if .CollaborationRoles}}
          "role_pipeline": {"type": "object", "description": "Handoff on one deliverable. Use listed @roles. enabled:true, stages[{role,kind,prompt,parallel_roles?}] (parallel_roles: 2-4 unique read-only @roles for review/verify)"},
{{end}}
          "ultracode": {
            "type": "boolean"
          },
          "agy_mode": {
            "type": "string",
            "enum": ["boost", "goal", "teamwork"]
          },
          "multi_issue_report": {"type": "boolean"},
          "readonly": {
            "type": "boolean"
          },
          "work_mode": {"type": "string", "enum": ["execute", "research", "coordinate"]},
          "completion_mode": {
            "type": "string",
            "enum": ["inherit", "draft", "ready", "landed", "verified"]
          },
          "user_requested": {
            "type": "boolean"
          },
          "owner_step": {"type": "string", "enum": ["money", "outward", "irreversible"]},
          "why": {
            "type": "string",
            "description": "{{if eq .Lang "en"}}English dir/model{{else if eq .Lang "ja"}}ディレクトリ・モデルの理由（日本語）。{{else}}Chinese dir/model{{end}}"
          },
          "done_when": {
            "type": "array",
            "maxItems": 6,
            "items": {
              "type": "string"
            },
            "description": "{{if eq .Lang "ja"}}検証可能な完了条件（日本語）。{{else}}Checkable {{if eq .Lang "en"}}English{{else}}Chinese{{end}}{{end}}"
          },
          "goal": {
            "type": "string",
            "description": "{{if eq .Lang "en"}}English; readonly{{else if eq .Lang "ja"}}得られる結果（日本語）。読み取り専用タスクは必須。{{else}}Chinese; readonly{{end}}"
          },
          "out_of_bounds": {
            "type": "array",
            "maxItems": 6,
            "items": {
              "type": "string"
            },
            "description": "{{if eq .Lang "en"}}Prompt-only English; enforce via boundary_constraints{{else if eq .Lang "ja"}}プロンプト助言のみ（日本語・強制は boundary_constraints）。{{else}}Prompt-only Chinese; enforce via boundary_constraints{{end}}"
          },
          "boundary_constraints": {
            "type": "object",
            "additionalProperties": false,
            "properties": {
              "no_file_writes": {"type": "boolean"},
              "no_git_push_merge": {"type": "boolean"},
              "no_outward_send": {"type": "boolean"},
              "writable_roots": {"type": "array", "maxItems": 16, "items": {"type": "string"}},
              "denied_tools": {"type": "array", "maxItems": 32, "items": {"type": "string"}}
            }
          },
          "due": {"type": "string"},
          "continues": {"type": "string"},
          "scope_revision": {
            "type": "string"
          },
          "continues_why": {
            "type": "string"
          },
          "distinct_from": {
            "type": "array",
            "items": {
              "type": "object",
              "required": [
                "todo_id",
                "reason"
              ],
              "additionalProperties": false,
              "properties": {
                "todo_id": {
                  "type": "string"
                },
                "reason": {
                  "type": "string",
                  "minLength": 1
                }
              }
            }
          },
          "started_why": {"type": "string"},
          "attachments": {
            "type": "array",
            "maxItems": 8,
            "items": {
              "type": "string"
            }
          },
          "expect_minutes": {
            "type": "integer",
            "minimum": 0
          },
          "project": {
            "type": "string"
          },
          "audience": {"type": "string", "enum": ["human", "autonomous"]},
          "direction_id": {
            "type": "string"
          },
          "part_of": {"type": "string"},
          "after": {
            "type": "array",
            "items": {
              "type": "string"
            }
          },
          "todo_id": {"type": "string"},
          "inbox_item": {
            "type": "string"
          },
          "tier": {
            "type": "string",
            "description": "{{if .CollaborationRoles}}Worker collaboration role handle. Omit to use the default role.{{else}}preset{{end}}"
          },
          "speed": {"type": "string", "enum": ["standard", "fast", "ultrafast"]},
          "effort": {
            "type": "string"
          }
        }
      }
    }
  }
}
```
