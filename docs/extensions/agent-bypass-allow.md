# Check what still needs approval

A prompt from Claude Code can be intentional even when Bypass Auto-Allow is active.
The extension leaves a request to Claude Code when it matches a user rule that asks for confirmation
or denies the action. Protected deletion targets also stay outside automatic approval.

Review the requested action before deciding. The hook checks the local node's heartbeat.
Once that heartbeat is five minutes old, the hook no longer grants approval. See the [Claude Code decision rules](../../extensions/agent-bypass-allow/hook.go)
and [protected target tests](../../extensions/agent-bypass-allow/parser_confirmations_test.go).

## Codex CLI and TRAE CLI hook review on upgrade

Codex CLI and TRAE CLI review retained `PermissionRequest` hooks by their command definition.
This extension points their hook command at `hook-bin` in the node program's private data directory
instead of embedding a package version directory in `hooks.json`.

- **First migration:** switching from a versioned hook command to `hook-bin` changes the command once, so you must manually review and approve the new command in Codex or TRAE. The extension never writes trust decisions on your behalf.
- **Later package-only upgrades:** the node probes the installed executable first and atomically switches the `hook-bin` link to the tested binary, keeping the command text in `hooks.json` stable. If the probe fails or a regular file occupies `hook-bin`, the extension disables the affected hook entry instead of publishing an untested target.
- **When another review may still appear:** any other change to the hook definition (such as matcher, arguments, or configured directories) can still require manual review.
- **Cleanup after stopping:** ordinary exits retain Codex and TRAE entries in `hooks.json` while deleting the heartbeat so they fail closed. For explicit cleanup after stopping the node program, run the extension binary with `uninstall-hooks ~/.codex ~/.trae/cli` (substituting your configured directories) to remove tagged entries while keeping unrelated handlers.

See [Codex and TRAE link handling](../../extensions/agent-bypass-allow/codex.go), [extension README](../../extensions/agent-bypass-allow/README.md), and [settings](../../extensions/agent-bypass-allow/persona-extension.json).
