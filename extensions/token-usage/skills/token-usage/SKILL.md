---
name: token-usage
description: Use Token Usage to answer questions about token counts by model, computer, launcher or day, including which model used the most tokens this month. Check remaining budgets and manage daily or weekly limits when asked.
---

# Token usage

Answer in the user's language. Use only records returned by the Token Usage tools.
Input, output, cache reads and cache writes count as tokens. Requests do not.

## This month

For “Which model used the most tokens this month, and how many did I use in total?”,
call `usage_summary` once with `{"range":"month_to_date","group_by":"model"}`.

- First check that the tool offers `month_to_date`. If it is missing or rejected,
  explain that this installation cannot report the calendar month. Never substitute `30d`.
- Give the inclusive dates from `start_date` through `end_date` in `time_zone`.
  Qualify the figures as recorded usage. A recent installation or a sync gap can leave days missing.
  An empty ranking means there are no records. Do not name a winner or claim zero use.
- Use the top-level `token_count` for all models and each `by_model` entry's `token_count`
  for that model. Report all models tied for first. There is no prior-month comparison.
- For a limited list such as the top three computers this month, use
  `usage_top` with `{"range":"month_to_date","dim":"machine","n":3}`.

## Other usage questions

- Use `usage_summary` with `today`, `7d` or `30d` for today, the last seven days or the last
  30 days. Compare `total` with `before` for the preceding equal number of days.
  For example, `{"range":"7d"}` includes all breakdowns. Add `group_by` to request
  just `model`, `machine`, `launcher` or `day`.
- For a ranking, use `usage_top`, for example `{"range":"30d","dim":"model","n":5}`.
  Choose `model`, `machine` or `launcher` for `dim`.
- Use the model and computer names. An empty launcher means the session started directly in a terminal.
  If there are no records, say so. Never estimate usage from the examples.

## Budgets

The usage tools and `budget_status` are read-only. Use `budget_status` with `{}` for limits,
usage and remaining budget. The following two tools change budgets. Include `model` for a
specific model. Omitting it selects the global budget.

- `budget_set` accepts a daily or weekly token limit, for example `{"span":"day","limit":1000000}`.
  Use `week` for a weekly limit.
- Confirm with the user before calling `budget_delete`, for example `{"span":"day"}`.

The extension alerts at 80% and 100% of a limit, once per threshold per day.
It also warns when a model's hourly usage exceeds five times its average for the
same hour over the previous seven days.
