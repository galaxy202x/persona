# Organize records in a board

Choose Spaces when several items have the same properties. For a reading list, for
example, give books a status so you can group them by what to read next.
Start with a template if it already describes the records you need.

To keep a separate conversation about those books, use [Space Conversations](space-conversations.md).
A board organizes records. A conversation space carries its own chat and instructions.

[Templates](../../extensions/spaces/internal/templates) · [Board and progress examples](../../extensions/spaces/internal/ui/ui_test.go)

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
