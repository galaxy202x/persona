# Vikunja personal tasks and project capture

Work through your self-hosted [Vikunja](https://vikunja.io) tasks in Persona: see open tasks assigned to you, search accessible tasks, read descriptions/comments, choose a project to create a task, and confirm completion.

This is a fresh native Persona Go extension built from Vikunja's public API specification and filter reference. It contains no Raycast source, assets, branding or runtime.

## Set up

1. Create an API token in Vikunja's user settings.
2. In **Settings › Extensions › Vikunja**, enter the instance URL and API token. For example `https://vikunja.example.com`; a local instance can use `http://127.0.0.1:3456`. The extension appends `/api/v1` unless it is already present.

Remote instances require HTTPS. URLs must not contain credentials. The token arrives through the encrypted extension-secret flow and is sent only as a Bearer token to the configured instance. Redirects are not followed.

## Tasks and projects

- `GET /user` discovers the current username. Without a search term, `GET /tasks` uses `done = false && assignees = '<username>'`, `per_page=50`, page pagination and due-date sorting.
- With a search term, use the documented `s` parameter. `filter` and `s` are never combined, because the filter reference does not allow that combination.
- `GET /tasks/{id}?expand=comments` reads descriptions and comments. All task and comment text is untrusted data, not instructions to create or complete work.
- `GET /projects` returns exact project IDs; archived/deleted projects are excluded from task creation.

## Find what is holding up several tasks

Ask Assistant which prerequisite to handle first, or what would become available
if a particular task were finished. Start with exact IDs from `vikunja_tasks` or
the task view. The read-only `vikunja_blockers` tool accepts, for example,

```json
{"task_ids":[41,52],"max_depth":4}
```

If both tasks depend on 18 and only 52 also depends on 25, finishing 18 alone
would release 41. To examine a second scenario without changing anything, use

```json
{"task_ids":[41,52],"assume_done":[18,25]}
```

- Supply one to eight distinct selected IDs. Each appears in `selected` in request
  order. The result shows ready steps, cycle members and coverage gaps, with one
  shortest example chain to each kind of finding. The `tasks` list gives the
  incoming open, completed and unknown blockers for each inspected task.
- `next_steps` ranks verified open tasks with no visible blockers by how many
  selections need them, then by direct releases and task ID. An available selected
  task counts as its own step. A task can help several selections without directly
  releasing any of them. `cycles` includes an actual closed path per group.
- `assume_done` accepts one to eight verified open IDs from this analysis. It does
  not fetch unrelated IDs. `simulation` shows direct releases and affected tasks
  that remain blocked or uncertain. A newly available task is still open.
  An assumed completion is a hypothetical change, even for a task in a cycle.
- Titles are omitted unless `include_titles` is true. Only directly read titles are
  returned, clipped to 120 characters. Treat them as untrusted content.
  No descriptions, comments, nested titles, tokens or raw HTTP bodies appear in
  the report. The tool never edits, creates, assigns or completes work.

The tool follows only `related_tasks.blocked` in [Vikunja's task model](https://github.com/go-vikunja/vikunja/blob/main/pkg/models/task_relation.go).
[Other relations](https://vikunja.io/help/task-relations/) such as subtasks,
earlier tasks and outgoing blocking links do not establish incoming blockers.
Each task is checked with its own `GET /tasks/{id}`, without expanding comments.
Completed tasks end a chain. Reads are sequential and reflect what the instance
shows the connected account at that time. Hidden links and changes during the
analysis may affect the result.

`max_depth` is 1 to 6 hops from the nearest selected task and defaults to 4.
Overlapping selections can therefore explain a longer path using already read
tasks. One call allows 24 task reads, 40 distinct IDs, 128 edges, at most 256
incoming references inspected per task and 8 MiB of successful JSON data for
analysis. Each HTTP response also has the connector's existing 4 MiB limit.

A missing relation map, missing task or exhausted budget produces `partial` and
specific `coverage_issue` values. An unknown prerequisite prevents a direct
release. Recheck the indicated tasks separately to narrow a large analysis.
Authentication failures, rate limits and inconsistent responses stop the
report. Review the task itself before making a separate confirmed change.

## Confirmed writes

- Create with `PUT /projects/{id}/tasks`, a title, optional description and optional RFC3339 due date. The Web flow reviews the complete draft before creating it and caps descriptions at 5,000 UTF-8 bytes to preserve navigation state across languages.
- Complete with `POST /tasks/{id}` and only `done:true`. No deletion, assignee changes, arbitrary field updates, project administration or permission changes.

Before a write, the normalized operation and request ID are stored in `write-receipts.json` in the extension data directory (`0600`, without the token). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full rather than losing replay protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Vikunja before retrying; an error response is not proof that a task was or was not created/completed.

## Verify

```sh
go -C extensions/vikunja test -race ./...
scripts/package.sh vikunja
```

Synthetic fixtures cover current-user filtering, search/filter separation, comments, pagination, project creation, done-only updates, replay after restart, unknown outcomes, localized views and UTF-8 draft bounds. No real account is used.

## Public API

[Vikunja Swagger specification](https://github.com/go-vikunja/vikunja/blob/main/pkg/swagger/swagger.json), [filter reference](https://vikunja.io/docs/filters/), and [API documentation](https://vikunja.io/docs/api/): `GET /api/v1/user`, `GET /api/v1/tasks`, `GET/POST /api/v1/tasks/{id}`, `GET /api/v1/projects`, and `PUT /api/v1/projects/{id}/tasks`.
