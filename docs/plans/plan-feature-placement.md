# Plan: where each feature belongs

Status: target placement (#42905). No code has moved. Missing entry points were checked in the source on 2026-12-27.
Audience: maintainers who move a feature out of Persona Core, and reviewers of those PRs.

The conditions for a built-in module are in
[How to add a module](../architecture/core-and-modules.md#how-to-add-a-module).

## Move to a marketplace extension

Tracked by #38391 unless the table says otherwise. Each move gets its own issue.

| Feature | What is missing today | Notes |
| --- | --- | --- |
| Source subscriptions | No permission lets an extension call another connector's read-only tools. `server/internal/extmgr` also imports `internal/subscriptions` directly (for example `manager.go`, `inbox_sources.go`, `integration_reads.go`), so that use must be narrowed first | The pilot |
| Personal to-dos | Not confirmed; depends on how the task domain is split | Tracked by #19908, which describes an optional built-in module. The target here is an extension, so this waits for that split |
| Translation, server side | An extension can already call a model (`models`). There is no generic way for the apps to ask an extension for a translation: Core owns `/api/v1/translate`, and `text_lookup` only looks up words | The translation interface stays in the apps |
| Running code reviews | `review.run` covers one review of a plan or pending decision. There is no entry point for an extension's review to feed the acceptance check | The acceptance decision stays in Core |

## Move from Core to a built-in module

Existing switches keep working. The move PR names the condition 1 reason; where the table says "not confirmed", the
feature is not admitted as a module until that is settled.

| Feature | Condition 1 reason | What is missing today | Tracking |
| --- | --- | --- | --- |
| Smart Inbox features | Not confirmed | `modapi.Host` has no Inbox port | Control-plane refactor (current batch #42495); not listed there yet, no issue of its own |
| Memory consolidation and rule suggestions | Writing memory is not open to extensions (`assistant.memory.read` is read-only) | `modapi.Host` has no port for writing memory. Reading the owner's words is not a gap: extensions have `activity.read:owner_words` | Control-plane refactor (current batch #42495); not listed there yet, no issue of its own |
| Multi-Agent collaboration groups | Not confirmed | `modapi.Host` has no Messages source port; routes and the `collab.enabled` switch live in `server/internal/extmgr`; `modules/all/collab.go` has no build constraint | #34788 |

These belong to the Core refactor and are not tracked again under #38391.

## Stay in Core

| Feature | Tracking for internal cleanup |
| --- | --- |
| Layered roles | Control-plane refactor (current batch #42495); not listed there yet, no issue of its own |
| Shared resource queue | Control-plane refactor (current batch #42495); not listed there yet, no issue of its own |

## No change

| Feature | Placement |
| --- | --- |
| Task workspace, execution pools, screen sharing, device control | Already built-in modules |
| Extra terminal engines | Already a built-in module; tracked by #33387 |
| Desktop workbench, knowledge map, native appearance styles, phone system features, glasses capture | Client interface |

## Order

1. Finish the remaining recording work and retire the first built-in extensions.
2. Move source subscriptions as the pilot.
3. Move the others one at a time, each under its own issue.

A new stable public method needs production use by two independent extensions, from two business domains, before it merges
([Extension admission](../extensions/extensions.md#extension-admission)).

`schema/module-classification.txt` does not change with this plan. It feeds the Core change check and the owners'
review, so a unit is reclassified only in the PR that moves its code.
