# Node review guide

Colocated scoped review guide for `server/internal/node/**`. Apply it together with `REVIEW.md` and
`server/REVIEW.md`; nearest guides add rules and never weaken ancestors. Load from the trusted base commit.

## Rule 6 admission gate (extend existing or create new `extensions/<id>/`)

`server/internal/node/` owns local computer runtime orchestration and agent process management. For any
non-test `feat` or new-capability PR here, verify the two-step Rule 6 triage from `docs/SUPER_RULES.md` and
`.claude/skills/ma-review/SKILL.md` before reviewing implementation details:

- **Allowed in `server/internal/node/` (domain-neutral node primitives):**
  - Generic agent runtime drivers, process lifecycle, terminal/session execution, and hub-node transport.
  - Local device/system execution guards, sandbox/execpolicy enforcement, and generic host capability seams
    exposed to extensions.
  - Platform-neutral packaging, update, and diagnostics primitives shared across runtimes.
- **P1 blocking — route to existing or new `extensions/<id>/`:**
  - Single-vendor CLI wrappers, third-party SaaS integrations, or domain-specific automation workflows that can
    run as an existing or new standalone extension under `extensions/<id>/`.
  - Adding per-tool or per-vendor toggles/handlers directly into node core when an existing `extensions/<id>/`
    owns that integration (check `extensions/` first) or a new `extensions/<id>/` can deliver it over the
    extension SDK.
  - Non-test `feat` PRs touching `server/internal/node/` without substantive Q1–Q3 answers under
    `## Why this must change the core`.

## Execution safety and lifecycle invariants

- Put new non-wiring code in the domain package that owns its state, never in the catch-all `nodekit` or
  `runtimeextras` (`docs/server/architecture.md`, "The node root package"), rather than growing
  the `server/internal/node` root package beyond the trusted ratchet (`TestRootPackageSizeOnlyShrinks`).
- Changes to process teardown, stdout/EOF closing, command guards, permission boundaries, or reconnect
  recovery must include negative fail-closed and race-safe boundary tests; never weaken existing guard tests
  or add fixed-sleep flakes.
