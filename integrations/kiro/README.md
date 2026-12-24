# Kiro CLI runtime

The Kiro companion connects [Kiro CLI](https://kiro.dev/docs/cli/) to the local Persona node using Persona's
Runtime SDK and the `kiro-cli acp` stdio protocol. Once it is connected, select **Kiro CLI** as the launcher when
creating an Agent session in a workspace.

## Run it

Use Node.js 22+ and Kiro CLI 3.8.1 or newer. Sign in with `kiro-cli login` and configure a model.

### Started by the node (default)

When the node finds `kiro-cli` (`PERSONA_KIRO_BIN`, `KIRO_BIN`, `PATH`, `~/.local/bin`, or the standard install
directories) and no other Kiro companion is connected, it writes out its embedded `persona-kiro-runtime` package to
`~/.persona/runtime-packages/persona-kiro-runtime/<sha256>/` and runs `kiro/companion.mjs` itself
(`server/internal/node/kirobridge.go`). The node passes its runtime endpoint (the named pipe on Windows), the
`kiro-cli` path and the companion's instance, so nothing has to be configured by hand on any platform.

- When the companion exits, the node starts it again after a wait that starts at 1 second and doubles, at most a
  minute for a companion that connected. One that exits before it ever connects is logged with its exit status, and
  its wait keeps doubling up to an hour.
- When you start a companion yourself, the node's companion finishes its calls (up to 5 seconds) and stops; it comes
  back after yours disconnects. While yours is connected the node starts none.
- Set `PERSONA_BUILTIN_KIRO=0` on a computer to keep the node from starting the companion there. Like the
  opencode and Antigravity companions, it runs only where the node supervises built-in companions (the resident
  node service and a standalone node).

### Run it yourself

```sh
node integrations/kiro/companion.mjs [--kiro-bin <path>] [--socket <path>]
```

Pass `--kiro-bin <path>` (or set `KIRO_BIN`) if the executable is outside the service's PATH. Pass
`--socket <path>` for a node with a nondefault runtime socket. Stop the companion to remove its launcher.
Kiro stores one writer per session; keep one companion per Kiro installation.

## Session behavior

- **Assistant conversations ask Persona before every write and command.** Kiro's v2 engine runs a command that
  matches an agent's `toolsSettings.shell.allowedCommands`, a tool in `allowedTools` or a path in `allowedPaths`
  without asking, so Persona's gates, read-only checks and phone confirmations would never see it. An assistant
  conversation therefore runs on `~/.kiro/agents/persona-assistant.json` (or its supervision policy agent), a copy
  of `chat.defaultAgent` without those auto-approvals (`lib/agentcopy.js`). v2 has no "ask" rule: an
  `allowedCommands` list with `denyByDefault: true` whose patterns share one literal prefix (such as a guard
  wrapper `D:\Tools\guard\run.ps1 …`) becomes a `deniedCommands` pattern refusing every command that does not start
  with that prefix, and the ones that do are asked about. A list that cannot be reduced that way leaves the shell
  refused (logged once), never more open. The user's deny rules stay. The copy has no `subagent` tool: a sub-agent
  runs in a session of its own, whose requests never reach the conversation, on an agent the model names, and on
  one with an allow list its commands run without asking. `*` and `@builtin` are therefore spelled out as Kiro's
  built-in tools without it (v2 ignores `excludedTools`), with each MCP server of the agent and its `mcp.json` kept
  as `@<name>`; should Kiro still ask to spawn one, the request is refused in every mode. Ordinary Agents keep
  their own agent. A conversation saved on another agent is
  moved with `session/set_mode`, and the start or prompt is refused (`unsupported`) when Kiro does not run it on
  that agent. The user's agent files are never changed.
- **Assistant environment (`caps.assistant_environment`).** The `env` the node sends on `session.start`,
  `session.send` and `session.modes` (an object of names to strings, checked before use) is set on that
  conversation's dedicated `kiro-cli` worker when it starts, replacing a variable of the same name in any case;
  a running worker keeps its environment, and the newest snapshot goes to the next one. Ordinary Agent sessions
  and the companion's own processes never get it, and its values are never logged. When the node offers
  `assistant_command_gate`, an assistant shell request is never approved locally: its card goes to the node's
  command gate in every mode. A local shell wrapper that starts commands in a fresh environment has to pass these
  variables on itself.
- **"Always allow" is remembered by the hub (`caps.keep_always`).** The companion never grants Kiro's own
  **Allow always**, so Kiro stores no rule and a revoked hub rule applies at once. Kiro names a written file
  `path`; a card for a write to exactly one absolute file also carries it as `file_path`, the field the node
  scopes a file rule by (`tool:Edit(//dir/**)`). A relative path, a patch, or a second path field leaves the
  card without one. The node computes those scoped keys for assistant conversations, since Kiro declares
  `caps.assistant_environment`.
- **Read-only starts (`caps.readonly`).** A `session.start` of an Agent with `permission_mode: "plan"` (a read-only
  task, or a plan start) runs on its own agent `~/.kiro/agents/persona-ro-<Persona session id>.json` from the first
  worker on. That agent offers only `read`, `grep`, `glob`, `web_fetch`, `web_search`, `introspect` and `thinking`,
  sets `includeMcpJson: false` with no MCP servers, and copies nothing from the user's agents, so no local
  auto-approval rule (`allowedCommands`, `allowedTools`) applies. The start is refused with `readonly_unsupported`
  unless `session/new` reports that agent as `currentModeId`. Kiro saves the agent with the session, so later loads
  restore it; the companion rewrites a missing file before every worker and also recognizes the session from
  Kiro's saved agent name when its identity record is gone. Should Kiro still ask to run anything but a read, the
  companion answers Reject once without a card; an MCP call (no tool kind) counts as a write. The session stays in
  plan mode: `session.modes` to another mode is refused. An assistant conversation keeps its switchable plan mode
  (permission checks only). Unused read-only agents are removed after 30 days.
- **Assistant supervision (`caps.supervision_policy`).** Kiro's ACP has no system-prompt field, but it reads
  agent configs (its ACP modes) once when a process starts. A conversation that receives nonempty
  `supervision_instructions` gets its own agent `~/.kiro/agents/persona-sup-<native session id>.json`: a full copy
  of Kiro's `chat.defaultAgent` (looked up in the worker's `.kiro/agents` first, then globally; Kiro's built-in
  default when none is set), with `name` changed and the policy appended to `prompt` after
  `# Persona supervision policy`. Like the assistant agent, the copy keeps the user's restrictions but none of its
  auto-approvals (see above); a file written by an older companion is rewritten before its next worker. A
  configured default agent that cannot be read, or one written in Markdown, fails the conversation closed rather
  than running it with fewer restrictions. The file is written atomically beside a `persona-sup-<id>.meta` digest
  record. The conversation's dedicated worker starts with `--agent persona-sup-<id>` (next to `--effort`); a new
  supervised conversation is created on the default agent first, because the native ID exists only after
  `session/new`, and is then loaded on its policy agent. Kiro restores a session's saved agent on `session/load`
  whatever `--agent` says, so a conversation that already ran on another agent is moved with `session/set_mode`
  (the policy agent is among the worker's modes because its file existed when the process started; Kiro
  remembers the move). A prompt runs only once `currentModeId` is the policy agent or `set_mode` to it succeeded.
  A different policy on an idle conversation rewrites the file, stops the worker and
  loads the session in a new one (history stays); while a turn runs it is refused with `busy`; `""` deletes the
  file and moves the conversation back to `persona-assistant` (Kiro would otherwise fall back to its built-in
  default). A session whose saved agent (`session_state.agent_name` in Kiro's session file) is a
  `persona-sup-` agent that no longer exists, after an interrupted clear, the expiry sweep or a manual delete, is
  moved back the same way on its next load. A policy that cannot be applied or removed answers
  `assistant_supervision_runtime`, and a conversation that cannot be moved to `persona-assistant` is refused with
  `unsupported`, both without sending the message. The policy is never put into a message or into `~/.persona/assistant`. Kiro has no session close, so
  policy agents no live conversation uses are removed after 7 days without use (checked at start and hourly).
  Verified with `kiro-cli` 3.14.0: a 48 KB policy applies in full and is still followed after `/compact`.
- Start and send text in an existing workspace, follow streamed output and inspect tool calls and results.
- Reopen saved conversations. Kiro has no ACP session listing, so the companion discovers history with
  `kiro-cli chat --list-sessions --all-cwds --format json` and loads a transcript through `session/load`.
  Empty sessions are live only until their first persisted turn. A small mapping in the state directory
  (`~/.persona/kiro-runtime/identities`, or `KIRO_PERSONA_STATE`) keeps Persona's session ID stable across
  restarts.
- Retry a send with the same client message ID across a node reconnect. The running companion deduplicates
  sends. On a companion restart, Kiro restores transcript content; client message IDs and pending turn state
  are local to the previous companion process. If a worker disconnects during a prompt, the running companion
  keeps the locally dispatched input and failure notice when reloading the session. Kiro owns durable history.
- Answer Kiro tool permission requests in Persona. Approval maps to **Allow once** and denial maps to
  **Reject once** (or **Reject always** when that is the only rejection option); the companion never grants
  **Allow always**. Dismissal or loss of the card cancels the request. Switch the session between
  **Launcher default** and **Allow all** in the chat (or when creating the Agent). Allow all answers each
  request with **Allow once** without a card and still never grants **Allow always**.
- Switch the model in the chat, or choose one when creating the Agent; the companion only offers models
  Kiro reports for the session and leaves the session on its current model when Kiro does not offer the
  requested one. The selected model is reapplied after an idle conversation is loaded again.
- Interrupt an active turn. Persona waits for the ACP prompt to settle before confirming. Each working
  conversation has its own ACP process. An idle saved conversation releases its process and can be loaded
  again.
- Reading a conversation that has no worker (its history, after a companion restart every conversation) starts
  one to replay it. At most three such reading workers run at once: another read retires the longest-idle one
  (its content is kept) or waits for a load to finish. A reading worker retires after the ordinary 60 seconds,
  an assistant's too, until it runs a turn. A send, start, policy or model change on a session whose read is
  waiting goes ahead of the cap, and keeps the worker that load starts. A session whose reading worker was just
  retired waits for that process to exit before it is loaded again or a new title is written, since Kiro refuses
  a session another process holds.
- Rename a conversation (`caps.rename`). The title is listed at once and written to the `title` at the top of
  Kiro's session file, which `--list-sessions` and Kiro's own lists show. A process holding the session writes its
  own copy back with each save (kiro-cli 3.14.0), so an idle worker is stopped first, and during a turn the title
  is written once that worker has exited. Only the title string in the file is replaced.
- Close a conversation (`caps.close`): a running turn is ended (not refused), the worker stops, the supervision
  policy is cleared as for `""`, and a read-only session's agent file is removed. The row stays and the next
  message continues the conversation; a read-only session's agent is written again before its next worker. The
  close is not declared reversible (`caps.reversible_close`): it does not hide the row, and idle workers already
  exit on their own.
- `runtime.check_idle` also waits for starts in flight (they are not listed yet) and for policy and model changes.
- Each completed turn ends with Kiro's own credit line (turn and session credits). Reopening a conversation
  restores those lines from Kiro's session file, and the companion reports Kiro's subscription usage windows
  to the node while a worker is live. Reading usage never starts a worker.
- Each completed turn reports Kiro's context usage (`context_tokens` and `context_window`, from
  `contextUsagePercentage` and the producing model's `context_window_tokens`) on the session row; switching
  models keeps the last turn's usage until a new turn reports its own, and reopening a saved conversation
  restores the last saved value from Kiro's session file with the model saved beside it when present.

## Persona assistant

The companion can also back Persona's own assistant conversations (the main chat, Lark `/agent` and scheduled
tasks). It declares `caps.assistant`; the node then offers its launcher and starts assistant chats with
`assistant: true` and the assistant directory (`~/.persona/assistant`) as the working directory. A session
started with `assistant: true`, or whose directory is an assistant or health directory, is remembered in the
identity file, so a companion restart still treats it as an assistant conversation.

- **Persona tools.** Assistant sessions get `personad mcp` attached as the `persona` MCP server on both
  `session/new` and every `session/load`, with `PERSONA_SESSION_ID` (the Persona session ID, which is
  pre-generated for a new assistant chat) and `PERSONA_ASSISTANT=1` (plus their legacy names). The server is
  started by Kiro in the worker's process tree. A missing `personad` fails the assistant conversation with
  `unsupported` instead of running it without tools.
- **Context.** When a send carries `context` (`<persona-context>…</persona-context>`), the prompt is one context
  text block, then the user's text, then images, so the model reads the context first. The context is not added
  to the chat; on replay the prompt is stripped of plain `<persona-context>` and `<persona-view-errors>` blocks
  (the shared runtime-sdk rule: a context quoted from the phone carries attributes and stays visible), and a turn
  left empty is dropped. The user text keeps its client message ID across a reload.
- **Permission modes.** Assistant sessions accept Persona's `default`, `acceptEdits`, `auto`, `plan` and
  `bypassPermissions` from `session.send.mode` or `session.modes`. Ordinary Agent sessions keep Kiro's
  **Launcher default** and **Allow all** only. Tool kinds map as follows:

  | Kind | Plan | `acceptEdits` | `auto` / `bypassPermissions` | `default` |
  | --- | --- | --- | --- | --- |
  | `read`, `search`, `web_extract`, `fetch`, `think` | allow | ask | allow | ask |
  | `edit`, `write`, `patch` | deny | allow | allow unless gated | ask |
  | `execute`, `terminal` | deny | ask | allow unless gated | ask |
  | anything else | deny | ask | allow unless gated | ask |

  Writes whose paths resolve inside the send's `memory_dir` are allowed without asking outside plan mode; the
  check normalizes the path and refuses `..` and symlink escapes. A write that also carries a patch, a diff or a
  path list (`patch`, `patchText`, `patch_text`, `diff`, `files`, `paths`, `locations`, `edits`) can name other
  files and is not a memory write. Plan mode refuses writes, shell calls and every other non-read-only tool with
  `reject_once`.
- **Command gates.** Before the mode rules, the companion caches the tools `mcp.tools {assistant: true}` declares
  with a `shell` list and refuses a matching command in every mode, including `bypassPermissions`. Any tool input
  with `command` or `cmd` is checked, whatever the tool kind, so a request whose kind Kiro did not report is
  covered too. The denial names the Persona tool to use. The cache is refreshed after a hub reconnect, after a
  failed fetch, and on the next request that needs it. A command that cannot be checked (the gates could not be
  loaded, or `command` and `cmd` disagree) is never auto-approved; it goes to the phone.
- **Worker PID.** Each assistant conversation runs in its own ACP process, reported through
  `rt.assistantPid` while it is alive and cleared when it exits or is retired. An idle assistant worker that ran
  a turn stays warm for five minutes; an active turn or an unanswered permission keeps it alive.

## Limits

- Supports text and image input. Pages and pushes carry image placeholders; clients fetch the original
  bytes with `session.image` when they need them.
- A Kiro session has one writer at a time. If another `kiro-cli` process still holds the session (for example a
  chat left open in a terminal), Kiro refuses `session/load`; close that terminal session and then reopen the
  conversation in Persona.
- The model can be chosen when creating an Agent or switched in the chat: the launcher lists the models Kiro
  reports and the companion asks Kiro to switch only when the session offers that model. If Kiro cannot
  switch, the session stays on its current model. Reasoning effort can be chosen when creating an Agent for
  the models that accept it: Claude Opus 5.5, Opus 5, Opus 4.8, Opus 4.7, Sonnet 5.5 and Sonnet 5 offer `low`,
  `medium`, `high`, `xhigh` and `max`; Claude Opus 4.6 and Sonnet 4.6 offer `low`, `medium`, `high` and `max`;
  GPT-5.6 Terra, Sol and Luna offer `low`, `medium`, `high`, `xhigh` and `max`. Kiro's model list does not say
  which levels a model takes, so the companion uses its own table. The chosen level is passed as
  `--effort <level>` to the session's worker when its model accepts it, including when an idle conversation is
  loaded again; a model not in the table, a level it does not accept, or a missing level is ignored and Kiro
  uses its default. The session row reports the level in effect, cleared when the model no longer accepts it,
  and a request to change it in a running chat is refused (`unsupported`) because it can only be chosen when
  starting a session.
- The permission mode of each session is saved in the companion's state (`modes.json`), so after a companion
  restart a session stays on the mode it last had, including for a send that carries no mode (a forwarded or
  scheduled turn); a read-only session stays on `plan`. Kiro does not remember the selected model across processes, so the
  companion reapplies the chat's choice when it loads a conversation again; after a companion restart the
  session returns to Kiro's default model.
- Only `v2` transcripts are discovered, because ACP `session/load` replay is verified only for that format.
- No message queue (`caps.queue_edit`, `caps.queue_send_now`): a send during a turn is refused with
  `turn_running`. No fork or rewind (`caps.fork`, `caps.rewind`): Kiro's ACP has neither, and copying or cutting
  its session files is not implemented.
- Interrupting a turn keeps the partial reply on screen, but Kiro itself saves that turn as
  "Response was interrupted by the user" without the partial text, so the model can't see it on the next turn and a
  reloaded transcript shows only that notice. This is Kiro CLI's own persistence; the companion does not add it back.
- Workers run `kiro-cli acp --agent-engine v2`, plus `--effort <level>` when the session's model and recorded
  effort call for it. Kiro CLI 3.8.1's default v3 engine answers `session/set_model`
  with an internal error ("no persistence classification"), and its sessions would not be rediscovered as `v2`.
- Session discovery runs the Kiro CLI with the same environment as workers, minus Kiro's own session
  variables (`KIRO_SESSION_ID`, `KIRO_CLI_*`, `KIRO_FEED_FILE`, `KIRO_TURN_MARKER_DIR`, `KIRO_TUI_*`).

## Verify

```sh
npm --prefix integrations/kiro test
```

The tests use a Node fixture instead of Kiro CLI, so they need no model account and no network access.
