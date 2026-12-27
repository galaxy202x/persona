# model-names

How every client names a model (#26534): the name a person reads for a model id, the context window its id carries,
and whether the model that answered is the one picked.

- `display`: `[id, name, context]`. `name` is the id as people read it, without where it runs (a gateway's route,
  Bedrock's region and vendor, Vertex's `@date`, a snapshot's 8-digit `-YYYYMMDD` or valid 6-digit `-YYMMDD` date stamp,
  each with an optional 1–2 digit `-N` build counter) and without its context-window marker;
  `context` is what that marker says (`"1M"`), `""` when there is none. A 6-digit stamp is stripped only when a non-empty
  model prefix precedes it and its month (`01`..`12`) and day (`01`..`31`) are valid, so non-date numeric suffixes such
  as `model-999999` or `model-123456` stay intact. Requests always carry the raw id. A name given
  instead of an id (Claude Code's confirmation, a stored switch: "`seed Lite`", "Opus (1M context)") is read without
  its wrapping, and a name's "(1M context)" is its context.
- `same`: `[picked, answered, same]`. Whether a reply written by `answered` (what the transcript or gateway reported)
  ran the model `picked`. A reply that did not is said on that reply ("Answered by X (you picked Y)"). Compared by what
  each names, never by text: any case and separators, an id and the name it reads as.
- `compact`: `[input, compact]`. A deterministic, display-only shortened model name for narrow mobile composer pills
  that cannot fit the full display name without mid-word truncation:
  - **Gemini**: standalone codenames drop `Gemini` and the version (`Gemini 4 Neon` -> `Neon`, `Gemini 4 Carbon` -> `Carbon`,
    `Gemini 4 Argon` -> `Argon`, `Gemini 4 Hydrogen` -> `Hydrogen`); cross-version tiers (`Flash`, `Pro`, `Ultra`, `Nano`,
    `Lite`) drop `Gemini` while keeping version + tier (`Gemini 4 Flash` -> `4 Flash`, `Gemini 3.8 Flash Lite` -> `3.8 Flash Lite`,
    `Gemini 3 Pro` -> `3 Pro`); `Orchestrator` drops `Gemini` and an immediately following `Pro` (`Gemini Pro Orchestrator Neon` ->
    `Orchestrator Neon`).
  - **GPT**: named variants drop `GPT-` and keep version + variant (`GPT-6.2 Sol` -> `6.2 Sol`, `GPT-5.5 Codex` -> `5.5 Codex`,
    `GPT-4o Mini` -> `4o Mini`); bare version names stay intact (`GPT-5.5` -> `GPT-5.5`).
  - **Claude & Seed**: keep their full version/prefix (`Opus 5.5`, `Sonnet 4.5`, `Seed Ultrafast`, `Seed 2.1 Pro`);
    `Doubao Seed <ver> Thinking` reduces to `Seed <ver>` (`Doubao Seed 1.6 Thinking` -> `Seed 1.6`).
  - **DeepSeek**: abbreviates `DeepSeek` to `DS` (`DeepSeek V4` -> `DS V4`, `DeepSeek 3.2` -> `DS 3.2`).
  - **Kimi / MiniMax / Qwen**: drops the brand prefix where the remainder stays identifiable (`Kimi K2 Turbo` -> `K2 Turbo`,
    `Kimi K2.5 Thinking` -> `K2.5`, `MiniMax M2` / `MiniMax-M2` -> `M2`, `MiniMax M2.5 Highspeed` -> `M2.5`,
    `Qwen VL Max` -> `VL Max`), while keeping `Qwen3 32B` / `Qwen3.8 Max`, `GLM`, `o3`, `o4 Mini`, and status labels
    (`Default`, `Auto`, `Reading`) intact.
  - **Qualifiers & context window**: drops non-window parenthetical qualifiers (`Default (recommended)` -> `Default`,
    `GPT-5 (beta)` -> `GPT-5`) and preserves trailing context-window markers in short form (`Opus 5.5 (1M context)` ->
    `Opus 5.5 1M`, `gemini-4-neon[1m]` -> `Neon 1M`, `seed-ultrafast[1m]` -> `Seed Ultrafast 1M`).
  - Pure display only: never flows back into requests, wire IDs, picker selections, tooltips, or accessibility labels.

Checked by the hub (`server/internal/modelname`: `Display`, `CompactDisplay`, `ContextSize`, `Same`), the web
(`web/src/lib/model-display.test.ts`), Android (`ModelNamesFixtureTest`), Harmony (`harmony/tests/reply-model.test.mjs`),
and Apple (`ModelNamesFixtureTests`). A new client implements the same file before it names a model.
