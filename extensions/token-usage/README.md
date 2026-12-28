# Token usage

A navigation page and an overview card show how many tokens each computer used. The extension keeps up to 400 days of records.

The page has three tabs:

- **总览** — today's, 7-day and 30-day totals, each against the period before it; a daily bar chart for 7, 30 or 90 days; the top models, machines and launchers, with the rest folded into 其他.
- **明细** — the same ranges filtered by machine, model or launcher, one row per day. 「显示 CSV 文本」 shows the rows as CSV text in a code block on the page, to copy into a spreadsheet: the extension protocol has no way to hand the apps a file (an action answers with a view, a toast, a link, a page or lines).
- **预算** — a daily or weekly limit, for one model or for everything, with the share used so far.

The overview card, titled 「Token 用量 · 概况」 so that the hub's settings page does not list it as a second 「Token 用量」, shows today's total against the 7-day daily average and the model that used the most today.

Numbers are written in K and M. The page redraws itself once a minute and is readable at a phone's width.

## Where the numbers come from

Only the hub's existing endpoints, nothing added for this extension:

- `GET /api/v1/machines` for the computers, and `GET /api/v1/machines/{id}/usage?range=1h|24h|7d` for each one's usage per minute, model and launcher (the `machines.read` scope).
- `usage.gateway_accounts` for the account-pool gateways' quota, shown on the overview when the hub provides it and hidden when it does not (the `usage_gateways` permission).

The extension checks each computer every 10 minutes. It asks for the last 7 days on startup and normally reads the last 24 hours after that. If a computer has gone too long without a successful sync for the 24-hour window to cover the gap, the extension asks for the available week again. Other computers keep their usual schedule. Each minute's total for a model and launcher replaces the previous value, so repeated pulls do not count it twice.

## What is stored

Usage is kept for 400 calendar days in one compact JSON file in the extension's data directory. Minute buckets cover the latest recorded date and the preceding eight calendar days. Older dates retain hourly totals per machine, model and launcher. A write takes an exclusive `flock` and replaces the file atomically when usage changes. The first such write also upgrades a legacy minute-only file.

Budgets and the record of sent alerts live in a second file in the same directory. The assistant and the extension take the same directory lock before reading and updating this file, so simultaneous changes preserve each other. Read-only queries still use the last complete snapshot. Invalid or unsupported files are left untouched.

If the budget file contains unknown fields or more than one limit for the same model and period, budget edits and alerts pause. Keep a copy of the file before repairing it. Restore a compatible file with one limit per scope. The next read picks up the correction without a restart.

## Budgets and alerts

A budget alerts through `POST /api/v1/notify` (the `notify` scope) at 80% and at 100%, each once per day. A model whose current hour is more than five times its average for that same hour over the past seven days alerts once that day too. Alerts already sent are remembered, so the same one is not sent again the same day.

## The assistant

Ask the Claude assistant “Which model used the most tokens this month, and how many did I use in total?”
One `usage_summary` call with `{"range":"month_to_date","group_by":"model"}` returns the total
`token_count` and the ranked models with their own counts, including cache reads and writes.
Use `usage_top` with `{"range":"month_to_date","dim":"model","n":3}` for a short list.

For “Which model used the most tokens on this computer this month?”, call
`usage_summary` with `{"range":"month_to_date","group_by":"model","filter":{"machine":"desk"}}`.
Use the exact computer name from the records. For the top three computers running one model,
use `usage_top` with `{"range":"7d","dim":"machine","n":3,"filter":{"model":"alpha"}}`.

Both tools apply every field in `filter` before counting, grouping and truncating. The same
scope applies to the preceding totals where available. Omit `launcher` to include all launchers
or pass `"launcher":""` for terminal sessions alone. Omit `filter` entirely for all records.
A filtered reply echoes the filter and counts distinct matching dates in `recorded_days`.
Check the installed command supports the filter before relying on a scoped answer.
The separate `usage_changes` tool still takes its exact names at the top level.

For “Which model used the most tokens last month?”, use
`usage_summary` with `{"range":"last_month","group_by":"model"}`. For the top three computers
last month, use `usage_top` with `{"range":"last_month","dim":"machine","n":3}`.
Both tools use the stored time zone. `last_month` covers the previous calendar month from
its first through its last date. `month_to_date` starts on the first of this month and ends today.
Neither includes `before` because an equally long window can cross a month boundary.

For `last_month`, `recorded_days` counts dates with usage records across all computers.
Two computers on the same date count once. The initial sync covers up to a week, so a new
installation may have little or no history for last month. Even a date with records may
be incomplete. An empty ranking cannot establish that there was no usage.

Check that the installed `token-usage` command advertises the requested range in `tools/list`
and reads the extension's data directory. The rolling `30d` window can rank a different model first.

For “How much is left in my token budget and when does it reset?”, call `budget_status`
with `{}`. Read `remaining` and `over_by` as token counts for each budget separately.
Both are zero at the limit. The existing `ratio` can round to 1 even with a token left.
The next period starts on `resets_on` in the reported `time_zone`, tomorrow for daily
budgets and next Monday for weekly budgets. Missing balances mean the command is older
or the underlying numbers are invalid. Recorded usage can lag behind activity, and these
limits do not measure remaining provider credit.

For budget changes, omit `model` to target the global budget. For a single model, pass its name in `model`.
Unknown fields and null arguments return a tool error before any budget changes.
Omit `group_by` for all summary groups. The ranking size `n` defaults to 8 and accepts 1 through 50.

## What changed since the previous period?

Ask “Which models account for the increase over the last seven complete days?”
The Assistant calls `usage_changes` with `{"dim":"model"}`. It compares yesterday and the six days
before it with the preceding seven calendar dates in the reporting time zone. Today is still in progress,
so its records are excluded. Both inclusive ranges appear in the answer.

- Choose `model`, `machine` or `launcher` for `dim`. Set `days` to 1–90 for each period.
- The default metric is `tokens`. To investigate a specific component, choose `in`, `out`,
  `cache_read`, `cache_write` or `req`. Requests count separately from tokens.
- To narrow the result, combine exact `model`, `machine` and `launcher` filters. Omit a filter for
  all values. An empty launcher selects only sessions started directly in a terminal.
- For example, `{"days":14,"dim":"machine","metric":"out","model":"example","n":3}`
  ranks the computers with the largest increases and decreases in recorded output for one model.

Each period shows its `total`, the number of distinct matching dates (`recorded_days`) and how many
of those dates include hourly totals (`hourly_days`). Multiple computers on one date count once.
A date without a match may reflect inactivity, a filter, a sync gap or an installation with a short history.
Even a date with records may be incomplete. No additional sync runs during a comparison.

The signed `delta` is recent minus previous. Both `increases` and `decreases` include a full group
count and delta. The `top` names on each side are ordered by the size of the selected change, then by
name for ties. The per-side limit `n` defaults to 5 and accepts 1–20. `other_groups` and `other_delta`
account for the rest. `unchanged` includes groups with a flat selected metric whose other counts may
still have changed. Add all three deltas to recover the overall change for every counter.

A model with 300 more tokens and another with 300 fewer produce a net change of zero. The report keeps
both rows and avoids dividing their changes by that net. `previous_only` and `recent_only` describe
where records were seen. They cannot establish that a model was introduced or retired.

The comparison uses one local snapshot and up to 4,096 distinct group names of at most 512 bytes each.
If a limit is exceeded, narrow the period or filters. The tool refuses invalid counts and arithmetic
overflow instead of presenting partial rankings. It never estimates prices or changes budgets.

## Command setup

`token-usage mcp` serves six tools over stdio. `usage_summary`, `usage_top`, `usage_changes` and
`budget_status` are read-only. `budget_set` and `budget_delete` change a budget.
The `skills/token-usage` skill guides the Assistant. Put the `token-usage` binary on `PATH` or in
`~/bin`, or set `PERSONA_TOKEN_USAGE_BIN` to its path. Check `tools/list` before using a new tool
with a separately installed command.
