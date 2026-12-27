# Find a pull request outside the Inbox

Open the GitHub page or ask the assistant to look up the pull request.
Filtering the Inbox leaves both ways of reading your repositories available.

For future notifications, check the repository list first. An empty list includes all
repositories. Exclusions apply afterwards, including to repositories matched by an
organization-wide rule. A filter change leaves existing Inbox items untouched.

[Inbox settings](../../extensions/github/persona-extension.json) · [Filter examples](../../extensions/github/internal/github/filter_test.go)

## Return to a pull request after reviewing it

Ask Assistant “What changed in example-org/example-repo pull request 17 since my
last review?” Then ask for a file by its current or previous path. To review
the whole pull request, ask for the full diff.

Version 0.7 of the marketplace connector adds `github_review_changes`. Its
read-only catalog name is `review_changes`. Both return the same JSON. The
first call takes `repo` and `number`. To read another page, pass `next_offset`
as `offset`. To inspect a single file, pass `path` in place of `offset`.
Include the returned `head` and `review.review_id` in either follow-up. If either
has changed, start a fresh comparison. The tool never posts or submits a review.

### What the comparison means

The connector checks the signed-in account's numeric ID. It selects that
person's latest submitted review by submission time, using the higher review ID
to break a tie. Pending drafts are skipped. A comment or a dismissed review
still identifies a commit the reviewer saw. No result implies approval.

| Outcome | How to proceed |
| --- | --- |
| `changes` | Read the file counts and request a patch for the path of interest. The reviewed commit is an ancestor of the current head. |
| `unchanged` | The reviewed commit still heads the pull request. New discussion or a changed target branch can still require attention. |
| `no_submitted_review` | No submitted review by this account was found. Read the full pull request. |
| `incomplete_review_history` | The review list exceeds 500 records. Check the reviews on GitHub. |
| `rewritten_history` | The reviewed commit is no longer an ancestor. The result includes the common ancestor and commit counts. Read the current full diff before reviewing again. |
| `comparison_unavailable` | GitHub could not compare the two commits. The previous commit may no longer be available. |

GitHub returns up to 300 files on the first comparison page. At that limit
`comparison.changes.complete` is false and the observed counts are lower bounds.
The tool returns up to 30 paths per answer, ordered by current path. A missing
path in a partial list has selection `not_in_returned_files`. When an old name
also identifies another file, `ambiguous_path` prevents a guess. GitHub can
omit a patch for a binary or large file. The tool marks an omitted patch
`unavailable` and a locally shortened patch `truncated`. Patches are capped
at 20,000 bytes and comparison JSON at 32 KiB.

Each request rechecks the review list, head and account before returning a
result. A changed credential or an inconsistent read discards the result.
The connector uses its existing authenticated GET requests, a 25-second
deadline and no new storage or permissions.
