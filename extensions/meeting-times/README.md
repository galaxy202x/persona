# Meeting Times

Ask Assistant “Find a 45-minute call next week that works in Paris and New
York. Show both local times.” This optional Persona extension compares the
hours you supply. It never connects to a calendar, looks up contacts, stores
your schedules, books a room or sends an invitation.

Use short group labels if they help. A time zone alone is enough for someone
who is usually available Monday through Friday from 09:00 to 17:00. Include
known commitments and days off when they matter. Only the supplied constraints
are checked. Verify other commitments with participants before making plans.

## Find shared time

The first participant sets the organizer's calendar dates and grid of start
times. For example, this `meetingtimes_find` request compares a split shift
with a workday in another time zone. Replace the date and schedules with
your own. The weekday list uses Monday as 1 through Sunday as 7.

```json
{
  "participants": [
    {
      "zone": "Europe/Paris",
      "hours": [
        {"start": "09:00", "end": "12:00"},
        {"start": "13:30", "end": "18:00"}
      ],
      "days_off": ["2028-03-01"]
    },
    {
      "zone": "America/New_York",
      "hours": [{"start": "08:00", "end": "15:00", "weekdays": [1, 2, 3, 4, 5]}],
      "busy": [
        {"start": "2028-02-29T09:00:00-05:00", "end": "2028-02-29T10:15:00-05:00"}
      ]
    }
  ],
  "from": "2028-02-28",
  "days": 5,
  "duration_minutes": 45,
  "step_minutes": 30,
  "limit": 3
}
```

- Compare 2–8 participants. Supply a named time zone from the
  [IANA database](https://www.iana.org/time-zones) or UTC. An optional
  `label` can have up to 32 characters. Avoid addresses or event details.
- Give each person up to four `hours` windows, 28 distinct `days_off` and
  16 `busy` intervals. Omit `hours` for the weekday default. Overlapping or
  adjoining windows work together. Use 00:00–24:00 for a whole available day.
- A shift from 22:00 to 06:00 starts on the listed weekdays. Its early
  hours carry over to the following day. A day off excludes the entire
  actual local date, including any part of an overnight shift on that date.
- Busy times use explicit offsets and whole minutes. An appointment ending
  at 12:00 allows another one to start at 12:00. Even one minute of overlap
  removes a candidate.
- The search considers upcoming starts on 1–14 consecutive organizer
  dates, starting at `from`. The default is 7 dates. The meeting can end on
  the next date if every participant remains available. Durations range
  from 1 to 240 elapsed minutes, default 30. Choose a 15, 30 or 60 minute
  grid, default 30. Up to five options can be returned, default three.

### Read the results

Each choice gives one absolute interval plus everyone's local dates, times
and offsets. The search counts every matching start, including overlapping
possibilities. It presents alternatives on distinct dates first, then fills
remaining places with non-overlapping options.

The margin for a person is the smaller of the free time immediately before
and after the meeting, capped at two hours on each side. Ranking maximizes
the smallest individual margin, then the total margin, then favors the
earlier instant. This gives priority to someone close to a shift boundary
even when everyone else has plenty of time.

`coverage` counts how many candidate starts each participant could attend.
For a conflict, the first unavailable minute determines its category. Time
off takes precedence over working hours and then busy intervals. If no time
fits, `conflict_example` illustrates a conflict involving as few participants
as possible. It has no export token. A search containing no upcoming starts
can also have no example.

## Check one time

Use `meetingtimes_check` with the same `participants` and `duration_minutes`
and one `start` timestamp such as `2028-02-28T15:00:00Z`. Omit the date
range, grid and limit. This is also useful for times outside the search
grid. The check shows the first conflict in each local zone. A past
instant can be checked but cannot produce a calendar file.

All durations are elapsed time. The planner indexes real minutes and applies
local weekday and clock rules at each minute. The two occurrences of a
repeated wall time therefore have distinct offsets. A skipped hour contributes
no starts. The extension bundles time-zone data for hosts without a local copy.

## Prepare a private calendar file

On request, use `meetingtimes_calendar` with the original participants and
duration, the chosen time's `start` and `preview`, and a short `title`.
A changed schedule, past start or unavailable participant requires another
check. The extension returns [iCalendar](https://www.rfc-editor.org/rfc/rfc5545)
text for one private event. Save the decoded `icalendar` string as a UTF-8
`.ics` file to import locally. The file contains the requested title and UTC
times. Participant labels, time zones, availability and conflicts stay out
of it. No attendees, alarms or invitation requests are created.

## Plan a weekly or less frequent call

Ask Assistant “What happens to our 15:00 Paris call over the next five
Mondays in New York? If a date doesn't work, look up to half an hour on
either side.” For example, `meetingtimes_series` accepts

```json
{
  "participants": [
    {"zone": "Europe/Paris"},
    {
      "zone": "America/New_York",
      "busy": [
        {"start": "2028-03-06T14:00:00Z", "end": "2028-03-06T14:15:00Z"}
      ]
    }
  ],
  "from": "2028-03-06",
  "at": "15:00",
  "count": 5,
  "interval_weeks": 1,
  "duration_minutes": 30,
  "flex_minutes": 30
}
```

The organizer is the first participant. Their local calendar date and
clock time anchor the series. Check 2–12 dates spaced 1–4 weeks apart.
Omit `interval_weeks` for weekly, `duration_minutes` for 30 minutes or
`flex_minutes` to check only the original time. Use the same schedules,
hours and date exceptions as in an individual search.

On these dates, 15:00 in Paris corresponds to 09:00, 10:00, 10:00,
09:00 and 09:00 in New York. The first date conflicts with the supplied
commitment. The planner suggests 15:15 in Paris for just that call.
The remaining dates stay at 15:00.

- `exact_dates` counts dates with at least one selectable requested
  instant. `alternative_dates` counts dates with a proposal to move the
  meeting. `unresolved_dates` counts all other dates, including past ones.
  The three counts add up to `count`.
- Each `requested` list has one entry for an ordinary time, none for a
  skipped minute (`gap`) and two for a repeated minute (`repeated`).
  Keep the UTC offset when deciding between the two. A meeting already
  underway cannot be selected. Conflicts name the participant number,
  reason and first affected minute.
- A nonzero `local_shift_minutes` describes the change in a person's
  local start relative to the last unambiguous requested date shown
  in `compared_to`. Positive means later. This comparison ignores any
  proposed moves. Local dates and offsets are included for every start
  and end, including meetings crossing midnight.
- If the original time is unavailable, allow up to 180 minutes of
  flexibility in 15-minute increments. The planner considers that same
  local date only. The closest start on the organizer's clock wins,
  then the usual margin ranking. `move_minutes` shows the proposed
  change. The planner never moves past meetings forward.

### Export only chosen dates

Review the options with the participants first. For example, to take
the first alternative and the fourth regular date, send the same request
to `meetingtimes_series_calendar` with three more properties

```json
{
  "title": "Planning",
  "preview": "<preview from the series>",
  "starts": ["2028-03-06T14:15:00Z", "2028-03-27T13:00:00Z"]
}
```

Use exact `selectable` starts, at most one per organizer date. The tool
rechecks the full series. A changed schedule, expired choice, duplicate
or unrecognized instant rejects the whole selection. Review a fresh
preview if a date has passed. The original request need not spell out
default values that were previously omitted.

`exported_starts` lists the included instants in order. The private
iCalendar text contains one independent event per selected date. It
does not generate additional occurrences, send invitations or keep later
edits in sync. The file excludes the schedules and participant labels.
Review the event title before sharing the file.

## Schedule separate interviews or check-ins

Ask Assistant “I have one hour. One person can do either half and another
can only do the first half. Can I meet both?” Use `meetingtimes_individual`
for a series of separate conversations with one organizer. The first
participant is the organizer. Number the guests from 2 in input order.

```json
{
  "participants": [
    {"zone": "UTC", "hours": [{"start": "09:00", "end": "10:00"}]},
    {"zone": "UTC", "hours": [{"start": "09:00", "end": "10:00"}]},
    {"zone": "UTC", "hours": [{"start": "09:00", "end": "09:30"}]}
  ],
  "from": "2028-02-28",
  "days": 1,
  "session_minutes": [30, 30],
  "gap_minutes": 0
}
```

For that Monday the planner gives 09:00 to participant 3 and 09:30 to
participant 2. These meetings share the organizer only. Each session shows
the UTC interval and both people's local date, time and offset.

- Supply one to seven guests. Each can use the same split shifts, days
  off and busy intervals as in a shared search. Enter one duration of
  1–240 minutes per guest in order, or omit `session_minutes` for 30 each.
- Start on one of 1–14 organizer dates, default 7. `step_minutes` can be
  15, 30 or 60, default 30. The last session can end after midnight.
  Repeated wall times have separate offsets. Only future or current starts
  are eligible.
- `gap_minutes` requires 0–120 elapsed minutes between any two sessions,
  default 0. It does not reserve a break before or after existing events.
  Block off additional preparation time in the supplied schedule.
- Set `priority_participants` only when some guests should take precedence.
  For example, `[2]` gives participant 2 priority even if that reduces
  overall attendance. A priority guest still needs a shared opening.

### Understand the proposed order

The planner maximizes priority attendance, then total attendance. For tied
counts it prefers groups with fewer shared openings in total, then more
room around their meetings and an earlier finish. The room for a meeting
is the smaller of the two people's margins in their supplied schedules,
before adding these interviews. Input positions and start order break
remaining ties. The solver considers each subset of guests on a bounded
timeline, so an earlier flexible guest cannot consume a unique opening
that is essential for a better overall schedule.

Each guest's `shared_starts` counts possible starts with the organizer,
including overlapping options. The two coverage summaries count how often
each person's own constraints fit that session length. A missing guest
can have no upcoming starts, no shared opening, or competition with other
appointments. In the last case, `if_included` explains a feasible trade-off.
It shows the example time, how many guests would fit and who would be
added, moved or displaced. To change priorities, request a fresh plan.

### Keep times you have already agreed to

If participant 2 has already accepted 10:10, keep that start fixed and
let Assistant find the other openings around it. This example keeps a
20-minute appointment and leaves at least 10 minutes between meetings.

```json
{
  "participants": [
    {"zone": "UTC", "hours": [{"start": "09:00", "end": "12:00"}]},
    {"zone": "UTC"},
    {"zone": "Europe/Paris"}
  ],
  "from": "2028-02-28",
  "days": 1,
  "session_minutes": [20, 30],
  "gap_minutes": 10,
  "fixed_sessions": [
    {"participant": 2, "start": "2028-02-28T10:10:00Z"}
  ]
}
```

Use a full timestamp with an explicit offset, to the minute. Place the
start on an upcoming organizer date within the search range. Each guest
can have one fixed time. The host is always participant 1. A fixed guest
still uses the corresponding duration in `session_minutes`. The example
above therefore requires both people to be available at 10:10 for that
whole duration.

- An agreed start can fall between grid points. Other appointments still
  start on the grid. Each proposed session and each trade-off preserves
  every fixed time and the minimum gap. This applies even when a different
  guest has priority.
- `shared_starts` counts the original grid openings for the pair.
  `compatible_starts` counts openings left after fixing the agreed times.
  A fixed guest has one accepted start even if it is off the grid.
  `blocked_by_fixed_participants` lists fixed guests whose appointments
  rule out at least one otherwise available grid time. A guest left with
  no start because of those commitments has reason `fixed_sessions`.
- If any agreement is impossible, `fixed_conflicts` explains the problems
  and there are no sessions or export preview. Check dates, already-started
  meetings, the relevant person's first unavailable minute and conflicting
  appointments. A negative elapsed gap indicates overlap. Existing busy
  periods still apply, including a busy period at a fixed time. Verify
  whether that period is the meeting itself before changing the inputs.
- Only successful plans with the same reviewed fixed sessions can be
  exported. Adding or releasing an agreement requires a new preview.
  Holding an otherwise unchanged meeting does not give its calendar
  event a new identifier. A fixed session is still optional at export.

### Save a subset of the appointments

Use `meetingtimes_individual_calendar` with the original rules and
participants, the returned `preview` and the desired `selected` entries.
Give each chosen guest's number once, with an explicit event title.
For the example above, the additional fields could look like this.

```json
{
  "preview": "<preview from the schedule>",
  "selected": [
    {"participant": 3, "title": "First conversation"},
    {"participant": 2, "title": "Follow-up conversation"}
  ]
}
```

The calendar contains only the chosen sessions in chronological order.
It uses the supplied titles and UTC times without automatically adding
labels, attendees, availability or alerts. The organizer can save a subset
even if some guests have no appointment. Unselected trade-offs cannot be
exported. A changed plan or expired session requires another preview.
Exporting a file does not reserve time or contact anyone.

### Reuse equivalent schedules

Shared, recurring and individual calls use the same interpretation of
omitted hours and weekdays. Describing the weekday defaults explicitly,
reordering windows, weekdays or days off, or expressing the same busy
interval with another UTC offset preserves a preview. An explicitly empty
hours or weekday list remains invalid. Participant order, labels, real
time constraints and the reviewed appointments still matter. If an older
version's preview is rejected after upgrading, check the plan again.

## Bring busy times from a calendar

Ask Assistant “Use this calendar export to check my busy times in Paris
next week.” Supply only text you are comfortable sharing with Assistant.
A free/busy export can avoid sharing private event descriptions. Use
`meetingtimes_import_busy` with a single iCalendar 2.0 document, the
participant's time zone and their first local date. For example

```json
{
  "zone": "Europe/Paris",
  "from": "2028-03-06",
  "days": 7,
  "icalendar": "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VFREEBUSY\r\nDTSTART:20280305T230000Z\r\nDTEND:20280312T230000Z\r\nFREEBUSY:20280306T100000Z/PT1H\r\nEND:VFREEBUSY\r\nEND:VCALENDAR\r\n"
}
```

The response contains a `participant` with the chosen time zone and UTC
busy periods. The example reserves 11:00–12:00 on Monday in Paris. Use
the result for that person in a meeting search, check or series within
the selected dates. Keep any other working hours, days off and existing
conflicts when putting the schedules together. Check extra dates when a
meeting could run past the end of the supplied range.

### Read the boundaries

- Check 1–14 consecutive dates, default 7. `window_minutes` reflects
  the actual local day lengths. `published_window_minutes` counts the
  union of declared free/busy windows inside that range. If the published
  windows cover only part of it, `free_busy_window_incomplete` is true.
  An event list by itself cannot establish a complete view of someone's
  availability. A free period never cancels a conflicting event.
- Occupied intervals are clipped to the selected range and rounded out
  to whole minutes. Overlapping and adjacent periods count once.
  `busy_minutes` is their combined length. If you explicitly request
  `join_gap_minutes` from 1 to 60, short gaps also become unavailable.
  `additional_minutes` counts that extra time. The default is 0.
- More than 16 remaining intervals produces `too_many_intervals` and
  no participant. Shorten the date range or explicitly allow joining
  gaps. The tool never discards a conflicting period to make a list fit.

### Check individual dates

`dates` has one row per requested local date. The duration in
`window_minutes` is based on the real instants assigned to that date.
A day with a skipped midnight starts at its first real minute. If the
clock repeats midnight, an all-day hold includes both occurrences. For
example, a single all-day event in Havana covers 1,380 minutes on
March 8, 2026 and 1,500 minutes on November 2, 2025.

A local date with no real instants has `skipped` set and zero minutes.
If the entire selection is skipped, `no_elapsed_window` is true and no
participant is returned. An absent day cannot provide a free opening.

For each date, `busy_minutes` counts occupied minutes once, including
any outward rounding. `additional_minutes` counts only the gaps joined
at the owner's request. Their sum is `reserved_minutes`. The same totals
remain available when too many intervals prevent a participant export.
The per-date `published_window_seconds` fields add up to the exact
published coverage. The summary `published_window_minutes` rounds that
total down once, preserving partial minutes across a date boundary.

Date-only events use the dates on the calendar, including for exclusive
ends and durations in days. A specifically timed event still needs a
unique instant. If local 00:15 is repeated or skipped, supply an explicit
UTC timestamp instead.

### What the converter accepts

The reader supports [iCalendar events and free/busy data](https://www.rfc-editor.org/rfc/rfc5545.html).
A timed event can use UTC, a named IANA zone or a floating clock time in
the participant's zone. Floating events are counted. A date-only end is
exclusive. Without an end or duration, a date occupies one local day and
a timed event occupies no time. Durations can use calendar days or weeks
and elapsed hours, minutes and seconds, up to 366 days. A canceled or
transparent event does not block time. Tentative events do.

Free/busy periods use UTC. Supply a calendar export, a publication or a
free/busy reply. Export repeating events as individual occurrences first.
The reader rejects incomplete or ambiguous input, recurring rules and
exceptions, repeated event identifiers, nonexistent or repeated wall
times, and unsupported components. Use UTC for ambiguous clock readings.
Embedded time zone definitions do not override the installed time zone
database.

One request accepts up to 64 KiB of decoded calendar text, 128 events
and free/busy components combined, 256 published periods and 16 named
zones including the participant's. The limits are 4,096 physical lines
and 8 KiB per unfolded line. The converter neither reads files nor opens
links. It does not store the document or return event text, IDs, alarms,
attendees or locations.

## Integration

This standalone package uses eight read-only Assistant tools and starts on
demand. It requires no settings, account, network access or storage. Weekly
Review's own appointment flow remains independent. Install Meeting Times from
the Persona extension marketplace when available.

The tests use fixed clocks, synthetic schedules and the SDK's in-process
host. They cover request validation, timezone transitions, split shifts,
minute-level conflicts, candidate ranking, localization and calendar output.
