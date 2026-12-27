# Contributing to Persona

Thanks for helping. This page is the starting point for people. The complete rulebook, which people and Agents follow alike,
is [`CLAUDE.md`](CLAUDE.md); [`docs/SUPER_RULES.md`](docs/SUPER_RULES.md) takes precedence over everything else. When this page
and those disagree, they win.

## What Persona is

Persona is a self-hosted personal SuperAgent, and an Agent product for everyone, not only for software developers. A Go
server (`personad`) runs as the **hub** on an always-on machine and holds all state; the iPhone, Apple Watch, Vision Pro,
Android, HarmonyOS, desktop and web clients talk only to it, and each of your computers runs a **node** where coding Agents
run. **Assistant** is for everyday people; **Agents** is for people who work directly with Claude Code and other Agents.
Before any design decision, ask who it serves. See [the architecture](docs/server/architecture.md) and
[the design principles](docs/design/PRINCIPLES.md).

## Getting set up

- **Try it**: [Getting started](docs/operations/getting-started.md) installs a hub with one command and pairs a phone.
- **Build from source**: [config](docs/operations/config.md) (`~/.config/persona/config.json` for build and deploy values;
  values specific to your machines and accounts for Agents go in `CLAUDE.local.md`, which is not committed), then the area
  you work on:
  - the hub and nodes: [`docs/server/server.md`](docs/server/server.md)
  - the web app: [`docs/web/web.md`](docs/web/web.md) (needs Node.js and Go)
  - iPhone, Watch and Vision Pro: [`docs/apple/ios.md`](docs/apple/ios.md) (Xcode 26.0 or later).
    The default [Apple checks](scripts/ci/apple.sh) require macOS 26 or later and Xcode 26.0.x.
    Set `DEVELOPER_DIR` if Xcode 26.0.x is installed outside the default path.
  - Android: [`docs/android/android.md`](docs/android/android.md)
  - HarmonyOS: [`harmony/README.md`](harmony/README.md)
  - desktop: [`docs/desktop/desktop.md`](docs/desktop/desktop.md)
  - extensions and Agent runtimes: [`docs/extensions/extensions.md`](docs/extensions/extensions.md),
    [`docs/integrations/runtimes.md`](docs/integrations/runtimes.md)
- Where things live: the "Layout" table in [`docs/README.md`](docs/README.md#layout); every maintained doc is in its "Docs index".

## How a change gets in

Every change, code, docs or config, goes **issue → claim → branch → PR → verification → `ma-merge`**. Details
and copyable `gh` commands: [`docs/operations/collaboration.md`](docs/operations/collaboration.md).
New vertical features belong in standalone extensions under top-level `extensions/<id>/` (via the extension SDK) by default rather than Persona Core.

1. **Look for duplicates**: open and closed issues and PRs, so nobody redoes finished work.
2. **Find or open an issue** that says what and why (`bug` or `enhancement`).
3. **Claim it** with a comment starting `Claim:`, then `Plan:` and `ETA:`. Work that touches UI, settings, defaults or how
   something is counted adds `Acceptance:`, written against [the design principles](docs/design/PRINCIPLES.md). If an Agent
   does the work, add `Agent: yes (<machine id> / <branch>)`. Someone else's claim updated in the last 24 hours means leave
   it alone; after 24 hours without an update you may post `Take over:` with the reason.
4. **Work on your own branch** named with the issue number (`fix/123-short-name`). Bring it up to date by merging
   `origin/main` (preferred over a rebase), and never force-push.
5. **Open one PR per issue**, in English, with `Fixes #N` / `Closes #N` (or `Refs #N`) in the body, and fill in
   [the PR template](.github/pull_request_template.md). A PR that links no issue is closed until it does.
6. **Verify locally and hand off to `ma-review` / `ma-merge`.** PR Fast Guards, Core UI Governance and the Android release
   compile cover a subset of CI. Say what you ran locally and what you skipped. Normal merges go through the managed
   `ma-merge` pipeline; do not merge directly around `ma-merge` (emergency bypasses via `scripts/hooks/merge-pr.sh` are
   reserved for explicitly authorized maintainers).

## Changing Persona Core

**Persona Core has no UI.** It is the abilities and interfaces for Agents, sessions, tasks and to-dos: the hub API and the data
model, the clients' headless code (wire types, hub client, data models) and the interfaces modules plug into. The three clients'
interfaces are one default panel built on Core. Changes to Core affect every module, panel and user, so it gets a little more
care; the panel and modules do not.

**Two tiers.** [`schema/core-paths.txt`](schema/core-paths.txt) is the list.

- **Core** (strict): the server and Go SDK units [`schema/module-classification.txt`](schema/module-classification.txt) classifies
  `core`; the clients' headless directories named one by one (a test proves none imports a UI framework); the foundation
  interfaces (module API, module switch, composition roots, guards, hub feature flags). Rules: the label + reason below, the
  owners' review, and no module references.
- **Panel** (the default panel: the clients' interface code, such as `web/src` outside `modules/`, `android/app`,
  `android/feature/*`, `apple/Persona`). Rule: no module references. No label, no generated owner.
- **Modules** (their own directories): free.

A change that touches only tests inside a core path (`*_test.go`, `*.test.ts(x)`, test source sets, `testdata`, and under
`native/app-core` only: Cargo integration-test directories `tests/**/*.rs` and `crates/<crate>/tests/**/*.rs`, or
`src/**/tests.rs` declared `#[cfg(test)] mod tests;`) is not a core change: add tests freely. `Cargo.toml`, `Cargo.lock`,
`build.rs`, production `.rs` files, `tests/` directories under `src/`, `scripts/`, `examples/` or `benches/`, the C ABI
smoke test and the packaging test scripts stay core. `python3 scripts/test/core_paths.py --tiers` counts the files.

**What to do when your PR touches it:**

1. Triage extension-first ([Extension admission](docs/extensions/extensions.md#extension-admission)): a new vertical feature defaults to a standalone extension under top-level `extensions/<id>/`; if a seam is missing, add only the thinnest generic or explicitly experimental Core seam and keep the business in the extension. Bundling `server/extensions/<id>` is an exception for a hard offline-first / startup-before-install / migration constraint with `builtin_standard` approval. A built-in module must meet the three conditions in [How to add a module](docs/architecture/core-and-modules.md#how-to-add-a-module), and registering it is a Core change. State in the issue why none of those works.
2. Add the label `core-change` to the PR.
3. Fill in the section `## Why this must change the core` in the PR template with real answers (not "n/a") to the three falsifiable questions: why it cannot be an external extension; why it cannot be a thin Core seam plus extension business; and confirmation that no single channel, vendor or vertical workflow is hardcoded in Core.
4. Expect the owners' review. `.github/CODEOWNERS` requests it for core paths; whether it is *required* before a merge is
   a branch setting the repository administrator controls. Core changes get strict review (wire/protocol compatibility,
   no module references, no UI dependency, typed core values, careful data-model changes).

**Checks.** PR Fast Guards checks the label and explanation against the merge parent’s Core paths. Editing the
description or adding a label reruns the check. The local `scripts/hooks/core-change-check.py <PR number>` stays advisory
for visibility (#17195), while `ma-review` and `ma-merge` enforce the Extension-First ladder and Q1–Q3 admission rules
semantically before merging. `scripts/test/test_core_paths.py`,
`scripts/test/test_codeowners.py` (regenerate the block with `python3 scripts/hooks/codeowners.py --write` after editing the
list) and `scripts/test/test_core_references_no_module.py` (core and panel never import a module) run in `scripts/ci/scripts.sh`.
Run any of them locally with `python3 scripts/test/<name>.py`.

## Verifying your change

Run the privacy scan for every change and the checks for each area you touched.
[Build and verify](docs/operations/development-workflow.md#build-and-verify) lists the portable CI scripts and the full set of local docs checks.

`git config core.hooksPath scripts/hooks` runs the privacy scan on every commit and push. UI changes need screenshots in
light and dark, which you actually looked at ([`docs/operations/testing.md`](docs/operations/testing.md)), shown in the PR and
never committed ([`docs/operations/collaboration.md`](docs/operations/collaboration.md), "Screenshots in PRs"), plus the
"UI change self-check" from [`docs/design/DESIGN_SYSTEM.md`](docs/design/DESIGN_SYSTEM.md). Say in the PR which checks you
couldn't run (a missing toolchain, no device) rather than leaving them out.

## Rules that catch most first PRs

- **This repository is public**, and so is its history: code, docs, fixtures, commit messages, issues and PRs never hold
  private information (domains, IPs, host names, real people's names, accounts, mail addresses, tokens, keys) or internal
  company names. Use placeholders such as `<hub address>` and `me@example.com`. Secrets never enter the repository.
- **English** for everything people read in the repository. `README.md` and `README.zh-CN.md` change together.
- **User-facing text goes through localization resources**, and every new string ships in `en`, `zh-Hans` and `ja`
  ([`docs/protocol/i18n.md`](docs/protocol/i18n.md)).
- **UI uses only the design system's tokens and components, and new optional UI entries ship hidden by default**: register
  optional entries under `spec/ui-governance/slots.json`, do not change default visibility or layouts as an unrequested side
  effect of another feature, and attach scrubbed light/dark before-and-after screenshots
  ([`docs/architecture/core-ui-governance.md`](docs/architecture/core-ui-governance.md),
  [`docs/design/DESIGN_SYSTEM.md`](docs/design/DESIGN_SYSTEM.md)).
- **Server logic goes into the managers**, not the hub ([`docs/server/architecture.md`](docs/server/architecture.md)).
- **New assistant code goes into a module or its component package**, never a new file or `Service` field in the root
  package `server/internal/assistant` ([`docs/server/architecture.md`](docs/server/architecture.md),
  "The assistant root package").
- Pitfalls others already hit are in [`docs/lessons/`](docs/lessons/README.md); read the file for your area first.

## Working with an AI Agent

Agents are welcome and follow the same rules. [`CLAUDE.md`](CLAUDE.md) is written to be read by Agents as their
instructions; point yours at it, and at this page for the workflow. The person whose GitHub account posts the claim and the
PR is responsible for the Agent's work.

`AGENTS.md` is the same file through a symlink, for Agents that read that name instead, such as Codex
(`scripts/test/test_agents_md.py` keeps it a link, so edit `CLAUDE.md`). Only the repository-wide gates and short navigation
pointers stay there; detailed workflow, platform/UI, layout and documentation indexes live under `docs/`.
