# Direction workspace

For people resuming a direction and leads handing off part of a plan. Install and enable
the extension to open its page. Each direction shows its current brief, the last listed
active decision and its reason, the most recent indexed artifact by date, and the number
of pending suggestions. There is no default navigation change, project synchronization,
chat ingestion or automatic publication to knowledge. This is the standalone part of #42497.

## Local management

The same Go binary serves the host on standard input when started without arguments.
For local operations, set `PERSONA_EXTENSION_DATA` to the extension's data directory
and run the packaged executable (called `direction-workspace` below) as its owner.
Each operation takes one JSON object on standard input unless shown otherwise.

```sh
direction-workspace create walk <<'JSON'
{"title":"Weekend walk"}
JSON
direction-workspace current walk <<'JSON'
{"text":"Meet at the gate. Check the weather first."}
JSON
direction-workspace decision walk <<'JSON'
{"id":"route","text":"Take the river path","reason":"Less traffic","status":"confirmed"}
JSON
direction-workspace artifact walk <<'JSON'
{"id":"map","summary":"Trail map","source":"Visitor guide","status":"ready","date":"2026-01-02","public":true}
JSON
direction-workspace show walk
```

The workspace ID is stable. Use 1–96 ASCII letters, digits, underscores or hyphens,
starting with a letter or digit. The same rule applies to item IDs and worker scopes.
Each direction has a private `directions/<workspace-id>/workspace.json`. Writers lock
that directory and atomically replace its state. Back up the data directory with the
extension stopped. The index stores references and summaries only. Retain original
files separately. Source paths are never opened or sent to readers.

- `current` replaces the working brief. It never updates an existing handoff or publication.
- `decision` appends a proposal (`proposed`) or confirmation (`confirmed`).
  Resubmit an unchanged proposal with status `confirmed` or `withdrawn` to resolve it.
  To replace a confirmation, use a new ID and `supersedes_id` naming the old one.
  Only a confirmed replacement retires the old entry as `superseded`. Both reasons survive.
- `artifact` appends a dated entry. Only explicitly public entries can be selected for a project.
- `show` includes private data and pending suggestions. Keep its output with the lead.

## Grants and review

The extension protocol does not attest to a lead role or project membership. The owner
controls the data directory. Keep it inaccessible to workers. A worker with the owner's
filesystem permissions would also have local management access. The MCP surface has no
management operation or caller-supplied role. Grants are bearer capabilities. Share each
returned object privately with its intended recipient and keep it out of logs. Only
a digest of the random grant is persisted. Issuing another grant to the same scope
or publishing again replaces the previous one.

```sh
direction-workspace handoff walk <<'JSON'
{"scope":"weather","brief":"Check conditions for Saturday.","decision_ids":["route"],"artifact_ids":["map"]}
JSON
direction-workspace bind walk <<'JSON'
{"project_id":"outings","project_name":"Weekend outings"}
JSON
direction-workspace publish walk <<'JSON'
{"project_id":"outings","binding_revision":1,"brief":"Saturday walk","decision_ids":["route"],"artifact_ids":["map"]}
JSON
```

Pass the complete result of `handoff` to `directionworkspace_handoff_brief`.
Pass the result of `publish` to `directionworkspace_project_projection`.
Both read tools return the approved text, selected still-confirmed decisions **including
their reasons**, and selected artifact summaries. Review all selected text before sharing.
A replacement decision needs fresh selection. No draft, candidate, source field or other
direction is included. Only the handoff read is offered to coding Agents.

### Share a publication with the knowledge base

By default only holders of the returned grant can read a publication. To also let the
owner read it across personal conversations and in project detail, publish with the
exact project slug, current binding revision and explicit sharing enabled.

```sh
direction-workspace publish walk <<'JSON'
{"project_id":"outings","binding_revision":1,"share_with_kb":true,"brief":"Saturday walk","decision_ids":["route"],"artifact_ids":["map"]}
JSON
```

The experimental host read uses the enabled project projection contribution. It
sends no project or conversation data to the extension. Each read checks the live
binding against the publication stamp. The server returns `detail.workspace_context`
in workspace ID order with the approved brief, selected decisions still confirmed
(text only) and selected public artifact summaries. Older grants stay private.
Republishing without the flag, unpublishing or changing the binding ends KB sharing.

The first page of `kb_get(kind="projects")` reserves up to half its byte budget for
these directions. Byte offsets still address the historical body. Use
`section="summary"` for the historical summary alone. Without an eligible provider
or matching publication the field and the prefix are absent.

### Change or withdraw a grant

Use `bind` for every project change, including a rename. A changed ID or name increments
`binding_revision` and invalidates the project grant without moving any data. An empty
`project_id` without a name unbinds. `unpublish walk` takes no input and withdraws access.
Use `revoke walk` with `{"scope":"weather"}` to withdraw a worker grant.

Workers can return the handoff object plus `id`, `kind` and `text` to the lead.
Use `draft` for a brief, `decision` with `reason`, or `artifact` with `source` and `date`.
The lead relays this object to `direction-workspace submit` or the assistant's
`directionworkspace_submit_candidate`. The latter previews a suggestion and requires
the host's approved write call. Coding Agents cannot invoke MCP writes. Neither route
changes the formal records. After reviewing with `show`, use `approve walk` or `reject walk`
with `{"scope":"weather","id":"forecast"}`. Approval replaces the brief, confirms a new
decision or indexes a private artifact according to the suggestion's kind.

## Import a local pilot

Run `direction-workspace import <pilot-directory>` with the destination outside the source.
The importer discovers folders containing `direction.json` below the supplied directory,
including under `workspaces`. It reads the nearest ancestor `projects.json` within the root.
A minimal example uses `{"workspace_id":"walk","title":"Weekend walk"}` and a map
`{"directions":{"walk":{"project_id":"outings","project_name":"Outings"}}}`.
A direction can also specify its binding directly or have no binding. Conflicting
project IDs are rejected. Stable ID precedence is `stable_workspace_id`, `workspace_id`,
`direction_id`, `id`, then the folder name.

- `CURRENT.md` becomes the private brief verbatim.
- `DECISIONS.md` accepts pipe tables with columns `id`, `decision`, `status`, `reason` and
  `supersedes_id`. Free text and bullets become proposals.
- `INDEX.md` and `FILES.md` accept `id`, `summary`, `source`, `status` and `date` tables
  or Markdown links. Use leading pipes for tables and ISO dates. Missing dates remain
  empty. Imported entries start private. No links are followed.

Imports commit one direction at a time. Repeating an equivalent import leaves even
subsequent local edits intact. A changed import or an unrelated existing workspace
with the same ID is refused. Review differences manually. The importer never writes
to the pilot and never publishes a grant.
