# Organize records in a board

Choose Spaces when several items have the same properties. For a reading list, for
example, give books a status so you can group them by what to read next.
Start with a template if it already describes the records you need.

To keep a separate conversation about those books, use [Space Conversations](space-conversations.md).
A board organizes records. A conversation space carries its own chat and instructions.

[Templates](../../extensions/spaces/internal/templates) · [Board and progress examples](../../extensions/spaces/internal/ui/ui_test.go)

## Import browser bookmarks

Use a browser's bookmark export to add selected articles to a space
created from the reading template. Export an HTML file in the Netscape
bookmark format. Keep the original until you have checked the imported
clips. The importer never opens links, reads a browser profile or downloads
icons. It ignores scripts, icons and bookmark descriptions.

### Review before saving

Choose the reading space and preview the file. Check the title, website,
folder and row number for each bookmark you want. Titles and folders can
contain private information. The preview omits the full address. When
labels are similar, check the original file before deciding.

- A new row can be added as an unread clip. Its title and folder path
  become the title and source. An empty title uses the website name.
- An existing link keeps its current title, notes and reading status.
- A repeated row points to the first occurrence in this export. Select
  the first eligible occurrence.
- Unsupported addresses, credentials in the address, ambiguous links and
  oversized labels are skipped. An incomplete folder or link stops the
  preview. A failed selection saves nothing.

Matching ignores host and scheme case, a default port and the difference
between a bare host and its trailing slash. HTTP and HTTPS stay separate.
Path case, escaped separators, query order and distinct fragments matter.
Saving keeps the full address. Review query strings and access links
before adding anything to a shared space.

### Keep the export on your computer

Run the local command with the Spaces data directory that owns your
reading space. Obtain its exact ID from the space schema. Replace the
placeholders with the values from your own preview.

```sh
spaces bookmarks preview --space SPACE_ID < bookmarks.html
spaces bookmarks preview --space SPACE_ID --revision PREVIEW --offset 12 < bookmarks.html
spaces bookmarks apply --space SPACE_ID --revision PREVIEW --select 1,3 < bookmarks.html
```

The commands also accept `--data DIR`. The input must be UTF-8 and at most
1 MiB with up to 2,000 links and 24 folder levels. An individual HTML
token, including embedded icon data, must fit in 256 KiB. Split larger
exports into smaller folders before importing.

The Assistant tools `bookmark_preview` and `bookmark_apply` accept the
supplied export as `html` and the exact `space_id`. Sending the entire file
to Assistant can reveal private bookmarks. Use the local command for
sensitive exports. The preview returns up to twelve rows and the full
counts. Continue with `revision` and `next_offset` as `offset`. Apply the
same input with `revision` and 1–25 distinct new `rows`. After a save or
any change to the export or target clips, review a fresh preview. You can
edit or remove individual clips later in Spaces.

## Plan a project

Start with the project template. Link tasks to one goal, enter the work
in hours and mark which tasks depend on others. Ask Assistant “What can
I start now? Can I finish by Friday if I have three hours a day? What
would change with four hours?”

### Read the plan

The default plan starts today and uses four hours per weekday. Set the
start date, working weekdays and days off to match your actual availability.
Spaces uses the Persona server's local date. It does not look up meetings
or book calendar events. A task in progress still uses its full recorded
estimate. Update that estimate if only part of the work remains.

A completed prerequisite frees the next task. A canceled prerequisite or
one still open outside this goal needs a decision. If a set of tasks forms
a loop, the review identifies those tasks separately from others waiting
on the loop. Resolve the links and ask again. Independent tasks can still
have dates. The plan withholds the overall finish while any open work has
no finish date.

The longest chain is the time needed along one sequence of dependent tasks
among the work that can be planned. For example, after one hour of outlining,
a draft needs three hours and diagrams need two. Publishing takes half an
hour and needs both. The longest chain takes four and a half hours. Doing
everything yourself takes six and a half hours. The calendar plans one
person's work and lets several tasks share a day.

When several tasks could start, Spaces considers the earliest deadline
on each task or any task waiting on it. Ties favor the longer remaining
chain, then the task ID. A started task continues until finished. This
order provides an estimate. A missed deadline is a reason to review the
plan, even when another order might fit.

### Keep dates you choose

Ask Assistant to fill selected blank due dates. Check each proposed date
before confirming. An existing deadline stays in place even when the plan
misses it. The comparison budget never supplies dates to save. To try that
budget instead, request a new plan. After a save, edit or clear a task's
date in Spaces as usual. Adding deadlines can change the order next time.

Use `project_plan` with `goal_id`. Optional `start` is a local YYYY-MM-DD
date from today onward. Both `daily_minutes` and `compare_minutes` accept
1–720 minutes. Use different values to compare two budgets. The `weekdays`
list runs from Monday (1) to Sunday (7). Set up to 60 distinct `days_off`
within the 366 calendar days from the start. Positive estimates of up to
10,000 hours must resolve to whole minutes. A goal can have up to 300 open
tasks and 3,000 prerequisite links in this calculation.

The `section` can be `tasks`, `ready`, `review`, `chain`, `late` or `days`.
Pages hold up to eight rows. Use `next_offset` and `revision` with the
same calendar for more rows. `project_fill_dates` accepts up to twelve
`dates` entries. Each needs the selected `task_id` and its exact proposed
`due` date from the primary plan. A change to the local day, plan or calendar
requires another preview. No dates are saved if any selection fails.

### Share time across goals

Ask Assistant “Can I finish both the draft and the handover by Friday if
I have three hours a day in total? What if I have four?” Select two to
eight open goals on one project board. Spaces builds a single calendar
for one person. The time on each day is shared across all selected goals.
No meeting, deadline or record changes.

For example, on a Friday morning two tasks of two hours each can appear
to fit when planned separately. With 180 minutes in total on Friday,
one hour still needs a place on the next working day. With 240 available
minutes both fit. The comparison assumes you can use the full stated
budget, even today. Set a later start if today's hours are no longer
available. Update the effort of ongoing tasks to reflect work remaining.

Use `project_workload` with the IDs of the goals you chose. For example

```json
{
  "goal_ids": ["e1", "e2"],
  "daily_minutes": 180,
  "compare_minutes": 240,
  "section": "deadlines"
}
```

The same `start`, `weekdays` and `days_off` rules as `project_plan` apply.
The limit across all selected goals is 300 open tasks and 3,000 links.
The forecast counts each task once. A task with no deadline can inherit
one from its own goal or from work that depends on it in another goal.
The earliest applicable deadline wins for planning. Original dates stay
unchanged.

#### Interpret the deadline totals

- Each deadline row adds up the work due **through** that date. Do not
  add the rows together. Compare those minutes with the available workdays
  times the daily budget. The first positive gap is `first_shortfall`.
  A gap can appear long before the last deadline.
- `demand.minimum_daily_minutes` is the highest daily requirement across
  the dated work and all its prerequisites. The requirement for one date
  rounds up the cumulative minutes divided by the number of available
  workdays. Undated work with no dated dependents still appears on the
  calendar. It does not raise this minimum. A value above 720 exceeds
  the daily limit. Review the scope or deadlines in that case.
- A missing effort, dependency cycle, canceled prerequisite or open task
  outside the selected goals can hold back work. `excluded_tasks` counts
  tasks left out of deadline totals for these reasons. The totals then
  describe only the work that could be planned. `known_work_minutes`
  still includes recorded effort on held tasks.
- There is no overall minimum when tasks are excluded, no work is dated,
  a deadline has no working day or a deadline lies beyond 366 calendar
  dates. A deadline before the first working day has zero capacity.
  A date beyond the window has unknown capacity. Its shortfall is omitted.
- A goal with unresolved work has no finish estimate. Independent goals
  can still have one. A goal without open tasks has no work to schedule.
  A task's own deadline can be missed even if its goal finishes on time.

#### Inspect the plan

Use `section` to request `deadlines` (default), `days`, `tasks`, `ready`,
`review`, `late`, `chain` or `dependencies`. Daily blocks give both the goal
and task IDs. The dependency section covers open links between selected
tasks. Each task preview shows up to twelve prerequisite IDs per list.
When `prerequisites_clipped` appears, page through `dependencies` for
the full list. Unselected open tasks are counted without their titles.

Each page holds up to eight entries with a summary of the same goals.
Use the returned `next_offset` as `offset` with the same `revision`, goals,
calendar and section. Request a fresh forecast after changing the inputs
or after a local date change. The alternative gives separate estimates,
while daily blocks and task details always reflect the primary budget.
A workload revision cannot be used to fill dates in a single-goal plan.

## Plan subscription spending

Start from the subscription template. Ask “What could renew in the next
six months? How much would I save if I stopped the video service before
it renews?” You can also ask for the dates in a busy month or for a check
of the payments you recorded. Spaces uses the records in one space.
It never contacts providers, cancels a service or adds a payment.

### Read the forecast

The first month starts today on the Persona server. The last month runs
through its final day. A monthly bill due on January 31 moves to the last
day of February, then back to March 31. A yearly bill due on February 29
uses February 28 in a shorter year. A date in the past needs a new anchor.
Spaces cannot tell from that date whether you paid or canceled.

Active prices, trials and pending cancellations have separate totals.
The high estimate assumes all three renew at their recorded prices.
A comparison removes the selected subscriptions from that estimate.
It separates potential savings on active services from those on trials
and pending cancellations. Both peaks use the first month with the highest
positive amount. A zero total has no peak. Canceled subscriptions contribute
only to payment history.

For example, suppose a monthly subscription costs 8 and an annual one
costs 60. Both renew in February. If the monthly one renews each month from
January through March, the three months cost 8, 68 and 8. Stopping the
monthly one before January saves 24 across the three months. February
still costs 60. If the monthly service is on trial, that 24 is conditional.

### Check recorded payments

The payment window ends today and starts on the first day of the earliest
included month. Negative entries count as refunds. The net subtracts
refunds from charges. A zero entry counts as one record. A positive charge
that differs from the current price can reflect an earlier price or a
discount. Entries for the same subscription with the same date and amount
are flagged together and kept in the total. Check the original receipts
before making a correction.

A charge on the saved next renewal date makes the schedule uncertain.
Review the date before counting that subscription again. Check the review
list for missing links, future payments and incomplete records too. Totals
marked incomplete cover only accepted records. Spaces keeps the subscription
and payment totals separate. Use the same nonempty unit for both types.
Amounts must be smaller than one billion in magnitude, with at most three
decimal places. There is no currency conversion or automatic rounding.

### Request a report

The read-only `subscription_plan` tool accepts the exact `space` ID. Omit
it for a single space. Set `months` from 1 to 24 (default 6) and
`history_months` from 1 to 12 (default 3). Both include this month.
Supply up to 32 distinct subscription IDs in `exclude` for a comparison.
An excluded subscription stays in the original forecast and history.

Choose a `section` of `subscriptions`, `calendar`, `payments` or `review`.
The calendar accepts a `month` such as `2028-02` inside the forecast and
defaults to this month. Each page has up to ten rows. Monthly and overall
totals cover the full windows. Follow `next_offset` with the same section,
options and `revision`. Restart when a report changes. Only subscription
titles appear in the report. Payment titles, notes and management links
stay in the space.

## Plan a trip

Start with the travel template in Spaces. Create a trip, then link plans and packing items
to it. Existing trips still work with dates alone. Ask Assistant “How much have I recorded
for my weekend away, and what have I still got to pack?” for a summary without changing
any records.

For a timed trip, ask “Show the itinerary for this trip. Use Paris time and allow 45 minutes
between plans.” After confirmation, open the trip in Spaces and choose **Itinerary**.
Setup adds optional time fields to the trip and plan forms throughout that space. Only the
chosen trip gets an itinerary. To hide it again, edit the trip and turn off **Show itinerary**,
or ask Assistant. Your dates and time fields stay available. Upgrading never runs setup.

### Read the itinerary

- **Days** groups plans by their local start date. Within each date, timed plans follow
  the actual departure order across zones. Open a row to edit the original plan.
- **Review** finds plans with no date, incomplete or invalid times, dates outside the trip,
  overlaps and short connections. Date-only plans appear in Days but cannot establish
  whether you have time for a connection.
- **Costs** adds the recorded prices in the space's own unit, including refunds and zero
  prices. The remaining budget subtracts that amount from the trip budget. A missing price
  stays on the list to fill in. Category totals use the same prices. There is no currency
  conversion. Trips with different budget and cost units need matching units before setup.
- **Packing** counts each linked item once. Only checked items count as packed. Check or
  uncheck one on the page, or open it to change the item itself.

### Reuse packing lists

Ask Assistant “What did I actually pack on both of my last two trips
that is missing from this one?” Choose the destination and the earlier
trips. All must belong to the same travel space. This works on the
original travel template, including trips without a timed itinerary.

For example, use `trip_packing` with the destination `trip_id` and up
to six distinct reference trips. Replace the example IDs with your own.

```json
{
  "trip_id": "e9",
  "source_ids": ["e1", "e5"],
  "packed_only": true,
  "min_trips": 2,
  "section": "missing"
}
```

- Without reference trips, inspect the current list and category totals.
  Use `current` for all destination items, `unpacked` for unchecked ones
  and `duplicates` to review possible repeats. Each physical row counts
  once in progress. A repeated name is a reason to check the list,
  not a quantity or a reason to delete anything.
- `packed_only` selects checked reference items. Otherwise all reference
  items count. `min_trips` applies to an exact title and category, with
  a default of one. Multiple appearances on one trip count once in
  `trips`. `packed_trips` counts trips with at least one checked copy.
- `missing` lists eligible additions. `present` shows items that may
  already be on this list. Capitalization and repeated whitespace do
  not make a new name for that check. `variants` shows different exact
  spellings and categories sharing one name. Review the alternatives
  before choosing a single version. `all` shows all eligible and
  already present variants. `summary` is the default.
- `missing_names` and `present_names` count distinct names after the
  filters. `candidate_count` counts exact variants. `reference_items`
  counts all reference rows before filtering. The comparison covers
  up to 600 entries total, including the destination.
- Each detail page has at most eight rows. Use `next_offset` as `offset`
  with the same `revision`, trips, section and filters. Inspecting a
  different section from the beginning can use the same revision.

#### Confirm packing changes

Choose exact `copy_id` values from missing suggestions and `item_id`
values from the destination list. Use `trip_packing` again with
`changes` instead of a section or offset. A batch can include up to
twelve additions and check mark changes together.

```json
{
  "trip_id": "e9",
  "source_ids": ["e1", "e5"],
  "packed_only": true,
  "min_trips": 2,
  "revision": "<packing revision>",
  "changes": {
    "copy_ids": ["e3"],
    "pack_ids": ["e10"],
    "unpack_ids": ["e11"]
  }
}
```

Review the exact actions, item names, categories and projected totals.
To accept them, pass the same request with the resulting `preview` to
`trip_packing_apply`. The program rechecks the entire batch before
saving. An existing item can be explicitly checked or unchecked.
A new item always starts unchecked. It takes only the selected title
and category. Private notes, other fields, old links and earlier check
marks stay on the original trip.

The receipt reports new item IDs and resulting progress. A change to
a source list or the destination after review can invalidate the
preview. If a reply is lost, read the current list before trying again.
You can edit an item or correct its check mark in Spaces as usual.

### Find time for an activity

On a trip with its itinerary enabled, ask “When could I fit in 90 minutes at
the museum on Friday or Saturday? I prefer to start at 11 in the morning.”
Specify a destination time zone if you will be away from the trip's usual zone.

Spaces checks the saved itinerary. It does not check opening hours, tickets,
traffic or real travel times. The default search runs from 09:00 to 18:00
on each selected date. Both the start and the finish must fit inside that
day's window. You can compare up to 14 consecutive dates within the trip's
saved departure and return dates.

- Each timed plan reserves the saved connection allowance before and after
  the plan. A train arriving at 10:30 and another plan starting at 13:30
  leave 11:15–12:45 for an activity with a 45-minute connection allowance.
  Overlapping reservations count once. A reservation just beyond midnight
  can still need transfer time inside the search window.
- Plans marked as parallel, such as a hotel stay, leave the time available.
  A date-only plan blocks every date it covers, including its last date.
  An undated or invalid nonparallel plan needs review before Spaces can
  establish availability. Check the suggested records in the itinerary.
- Each day lists its total free minutes, longest continuous opening and
  number of matches. A skipped or repeated local time can make a requested
  window ambiguous. Check the affected date and use an explicit offset
  for a repeated clock time, such as `01:15-04:00`.
- Each matching opening supplies one start and finish. Without a preference,
  the search proposes the earliest fitting start. With a preference, it
  proposes the closest fitting start in each opening, then ranks the results
  by the distance from the preferred local start and breaks ties by time.
  A clock change can make the printed times look shorter or longer than the
  elapsed duration.

**Save an activity.** Give it a title and optionally a place. Confirm the
date, local times, zone and location. Spaces rechecks that choice and adds
one plan. Existing bookings, prices and packing records stay intact. The
new plan has no recorded price. No ticket is purchased or calendar updated.
If the save reply is lost, check the trip before trying again.

For direct tool calls, `trip_openings` accepts a search such as

```json
{
  "trip_id": "e2",
  "from": "2026-04-03",
  "through": "2026-04-04",
  "zone": "Europe/Paris",
  "earliest": "09:00",
  "latest": "18:00",
  "preferred": "11:00",
  "minutes": 90,
  "title": "Museum"
}
```

Use the ID of an existing trip. Omit `through` for a single date and omit
`title` for a search without save proposals. Continue with `next_offset` as
`offset` and the same `revision`. To save, call `trip_add_activity` with the
original search and the chosen option's `preview`. Omit paging arguments.
Changing the title, place or search requires a fresh preview. The preview
also changes after an itinerary edit, so a replay cannot duplicate a plan.

### Share trip costs

On a trip with the itinerary enabled, ask Assistant to split the recorded prices.
Use short names for two to twelve people. Confirm their order and how many decimal
places the trip's unit uses (zero to three). Member numbers and precision stay fixed.
The first setup adds three fields to the space for the group, payment history and
each plan's allocation. It leaves the budget and recorded prices intact. No field
is installed on upgrade.

Choose who paid each expense. A refund has a negative plan price. Its payer is the
person who received the refund. Choose how the others shared the expense.

| Method | Example |
| --- | --- |
| Equal | A fare of 10 shared three ways gives 3.34, 3.33 and 3.33 at two decimal places. |
| Weighted | A room for three nights split in a 2 to 1 ratio gives two thirds to one person. |
| Fixed | For a refund of 10, give the original shares as 8.05 and 1.95. Both credits appear with negative signs. |
| Personal | Exclude the plan from the group calculation, even if its price is missing. |
| Clear | Return the plan for review. |

The calculator uses the original unit without conversion. It rejects prices that
would need rounding. When division leaves spare minor units, the largest fractional
remainders get them first. Ties follow the confirmed group order. A payer can cover
an expense without taking a share.

Check missing prices and changed allocations before settling. A cancellation removes
the plan from the calculation and preserves the split for recovery. Reimbursements
already recorded stay in the ledger. When a plan moves to another trip, its group
allocation stays out of the new trip. A copied plan needs its own allocation.

Once all active plans are accounted for, a positive balance means money to receive
and a negative balance means money owed. Suggestions match the largest outstanding
amounts first. Ask Assistant to record a payment **after** it happens. A partial
payment can go from any debtor to any creditor up to the smaller remaining balance.
To correct a mistake, void the numbered receipt. Voided records remain in the
history, which holds up to 32 receipts. Spaces never transfers money or contacts
travelers.

To see names and balances on the trip page, explicitly ask to show shared costs.
The optional section appears under **Costs**. Turning it off hides that display and
preserves the records. Treat exports of the space as private.

**Tool details.** Read `trip_expenses` using its revision for later pages. Use
`trip_split_preview` with one change at a time. Review up to twenty plan assignments
in a batch. `trip_split_apply` takes the same change and the returned preview token.
If a result is uncertain or stale, read the report again before another change.

### Add a traveler or check one person's statement

Ask Assistant to add a person who joins partway through the trip. The preview
shows the group before and after the change and counts previous shared plans,
cancellations and receipts. A new traveler is appended to the group. Their
starting balance is zero. Earlier whole-group splits retain the participants
who were there at the time, even on a booking that is canceled and later
restored. A new whole-group split includes the new traveler.

To correct a spelling, identify the same person by their number and give the
correct name. Receipts keep their original numbers. Changing a name cannot
transfer a balance to another member. Removing, reordering and replacing
members are unsupported. The limit remains twelve people.

Ask “What have I paid, what is my share and which repayments count?” for an
individual statement. It shows the selected traveler's paid amounts, shares,
refunds and related receipts. A receipt with a correction stays in the list
with zero effect. The other party appears by number. If active prices still
need review, known subtotals remain available and the final net is withheld.
The statement stays in the conversation. It is never sent to another traveler.

For a name correction or addition use `change.travelers` in `trip_split_preview`.
Supply either `rename` with `member` and `name` or `append` with the new names.
Follow the same confirmation step with `trip_split_apply`. The group, reviewed
allocations and journal update together using the existing storage format.
The `trip_statement` read accepts `trip_id` and `member`. Paging uses that
traveler's own `revision` with `next_offset`. Restart from the first page when
the ledger changes.

### Set local times

For a London to Paris train, enter the date, `08:30` and `Europe/London` at the start,
then `12:00` and `Europe/Paris` at the end. The journey takes 2 hours and 30 minutes
when Paris is an hour ahead. A lunch at 12:20 in Paris would leave just 20 minutes.
An omitted start zone uses the trip zone. The end uses the start zone and date unless
you specify another. Enter an end date for an overnight trip or a date-line crossing.
Use **Allow overlap** for a hotel stay that should leave the day free.

Both local clocks must resolve to a real instant. If a clock repeats, specify the offset
for that occurrence, such as `01:30-04:00`. A time skipped when the clocks advance needs
another time. An end at or before the start is flagged. Spaces never guesses the next day.

Each timed start is checked against the latest finish of earlier nonparallel plans.
One start counts at most once. A negative gap is an overlap. A gap from zero up to,
but excluding, your chosen minimum is a short connection. Setting the minimum to zero
keeps the overlap checks. The minimum does not estimate travel time between addresses.

### Check a delay

Ask Assistant “My train will arrive 50 minutes late. I can move the
walk by up to 45 minutes. Can I still reach the timed entry with my
usual connection allowance?” Start with an enabled itinerary. Check
the train and walk IDs in `trip_report`. Use `trip_delay` with the
selected trip and replace the example IDs with the saved ones.

```json
{
  "trip_id": "e1",
  "plan_id": "e2",
  "mode": "arrival",
  "delay_minutes": 50,
  "flexible": [
    {"plan_id": "e3", "max_delay_minutes": 45}
  ]
}
```

`arrival` changes only the end of the selected plan. Use `whole` when
departure and arrival move by the same number of elapsed minutes.
Choose 1–2,880 minutes of delay. By default all other stops remain
fixed. List up to 12 later activities the traveler would be willing to
start later and a limit of 1–2,880 minutes for each. Their durations
stay unchanged. Stays and other entries marked to allow overlap do not
constrain the sequence.

#### Read the connections

Consider a 10:00 arrival, an 11:00–12:00 walk and a 13:30 reservation,
all in one zone. With a 45-minute minimum, there are 15 minutes to
spare before the walk. A 50-minute delay requires starting the walk
at 11:35. Finishing at 12:35 still leaves 55 minutes for the next
connection. In this example the maximum absorbable delay rises from
15 to 60 minutes when the walk can move by 45 minutes.

- `connection_headroom` uses the original gaps, the saved minimum and
  the explicitly allowed shifts. It considers connections only. The
  trip boundaries, booking restrictions and live availability are
  separate. A missing estimate can mean there is no later timed stop,
  incomplete time information or an existing connection problem.
- `effects` follows the original order of real instants. Each row
  shows both local endpoints, including offsets. The latest preceding
  finish controls a transfer. An overlap has a negative gap. The
  required extra minutes include any overlap and the saved minimum.
- The calculation moves a flexible activity only as far as needed to
  compensate for this delay, up to its limit. Existing short connections
  stay separate. Check the first new or worse gap before relying on
  subsequent conditional times. Fixed tickets are never moved silently.
  Once the projected latest finish returns to the original timeline,
  later unaffected stops are omitted.
- Review up to 40 affected rows. If any are missing, `omitted_effects`
  reports the number and no change can be applied. The report excludes
  prices, addresses, booking identifiers and private notes. Plan titles
  can still be sensitive.

#### Save local clock changes

A preview with `can_apply` requires complete trip boundaries, no
unresolved times on sequential plans, no current or new connection
problems, and all dates within the trip. Linked calendar bookings
can be simulated. A proposed edit to one prevents saving. Unchanged
bookings can still serve as fixed constraints.

After reviewing all local changes, pass the same parameters to
`trip_delay_apply` along with the returned `revision` and `preview`.
The storage update rebuilds the scenario and verifies the resulting
instants before replacing any records. Only the named stop and the
flexible plans that need adjustment change. Each keeps its own zones,
with explicit offsets for repeated clock times. A date can roll over
at midnight. Trip dates, costs, packing and notes are preserved.

Check `trip_report` after a lost response. Applying the same preview
again cannot add a second delay. These tools have no live transport
data and make no changes to external reservations or calendars.

### Move or export dates

Choose **Change dates**, enter a new departure day and preview the result. Review the
dates and any new conflicts before saving. The trip boundaries and each dated plan move
by the same number of calendar days. Local times stay fixed, so elapsed time can change
across daylight saving transitions. Undated entries and packing stay where they were.
Resolve invalid times before moving. Use **Undo date change** on the returned page to go
back. If the trip has changed since the preview or save, review it again.

Only the records in Spaces change. You still need to update actual reservations and any
external calendars yourself. To get calendar files, ask Assistant to export this trip.
Timed events use UTC and date-only plans become all-day events. Check the skipped count
for undated or invalid entries. Large exports are split into complete files. Titles and
places are included, so review the contents before sharing.

### Bring in calendar invitations

Supply the calendar text or an `.ics` file to Assistant and name the trip. Ask it to
preview the bookings from a source such as “Rail tickets”. Reuse that source name for
later versions. The same event in a different source or trip gets a separate identity.
Keep the original file until you have checked the result.

The itinerary must be enabled. The first confirmed import adds three optional fields
to the plan type. These keep the calendar name, a recoverable cancellation link and
a revision record. No setup occurs during preview. The importer does not read a mailbox,
fetch links, open attachments or make changes at a booking service.

- **Added** creates a linked plan. **Updated** changes the fields that came from the
  invitation. Your costs, category and notes stay in place. A revision-only change
  records a newer version without changing your schedule.
- **Conflict** means both sides changed the same value, or two different revisions
  cannot be ordered. Choose which version of a conflicting field to keep, or leave the
  row out. Both endpoints of a journey are one choice. A conflict over the arrival
  time cannot create a route with an unrelated departure.
- **Canceled** removes the plan from the active itinerary and its cost from the trip's
  total. Ask for canceled bookings to restore the original plan, including its notes
  and recorded price. This does not reinstate an external reservation. A later file
  that simply omits an event never cancels it.
- **Unchanged**, **stale** and **skipped** rows cannot be applied. Review the reason
  for a skipped row. Duplicate identifiers in one file are ambiguous. A calendar
  exported by this trip can be read back without duplicating its events.

The preview shows the estimated impact of accepting all nonconflicting rows. The
receipt counts only selected rows and reports the resulting trip totals. An edit
between preview and save invalidates the preview. If a response was lost, preview
again before trying another change.

The reader accepts one iCalendar 2.0 document with at most 100 events and 256 KiB
of input. It handles dates, UTC and named time zones. A floating time uses the
supplied zone or the trip's zone. A date-only end is exclusive in the file and
inclusive on the itinerary. Enter a separate plan for a recurring event or a time
the itinerary cannot represent, such as a repeated local minute without an offset,
a time with nonzero seconds, or a custom time zone. Embedded time zone definitions
are not executed. Named zones use the installed time zone database.

Moving an imported plan to another trip makes it a local entry in the destination.
Deriving a copy also leaves the original calendar identity with the original plan.

#### Local terminal

Use `spaces calendar help` for all flags. These examples read one file from standard
input in an existing Spaces installation. Replace the example trip and plan IDs
with the IDs from your own records. The preview value belongs to one file and trip.

```sh
spaces calendar preview --trip e2 --calendar Rail < bookings.ics
spaces calendar apply --trip e2 --calendar Rail --preview "$PREVIEW" --select 1,3 < bookings.ics
spaces calendar canceled --trip e2
spaces calendar restore --trip e2 --plan e6 --preview "$RESTORE_PREVIEW"
```

The second command approves only rows 1 and 3. For conflicts use `--calendar-wins`
or `--local-wins` with the row numbers only if that decision is offered. Include the
same `--zone` and `--locale` arguments on both commands if used. To inspect a separate
store, supply the same `--data` directory on every command.

### Implementation

The [travel projection](../../extensions/spaces/internal/travel) reads the existing records
inside one Spaces storage callback. The page and Assistant use the same calculations.
No new storage location, service or client contract is needed. An incompatible or partial
field definition prevents setup without overwriting the owner's schema.

The [Assistant tools](../../extensions/spaces/internal/mcp/travel.go) return up to 20 rows
per report or preview. Keep the same revision when following `next_offset`. Calendar parts
are limited to 48 KiB. Each move guard covers the trip, linked plans and packing items,
their definitions and the proposed departure. The writer checks that guard inside the
storage update and rebuilds the changes from the stored dates. Changes to unrelated
trips do not invalidate the preview. Restoring dates requires the guard returned at save.
