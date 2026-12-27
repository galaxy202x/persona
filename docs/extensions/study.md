# Choose a note source and daily review load

Select the computer that holds the notes, then check how it identifies a card.

- **Obsidian.** Set the vault path and enter the flashcard tag without its leading `#` in the [import settings](../../extensions/study/persona-extension.json).
- **Logseq.** Set the graph path. Mark a question block with `#card` and put the answer in its child blocks. The [Logseq importer](../../extensions/study/parse.go) uses its own card markers.

To catch up on existing cards, set `new_per_day` to zero. Reviews already due still
appear. Increasing the limit adds new cards after the due cards, taking into account
how many new ones you started today.

[How Study orders the review queue](../../extensions/study/sched.go)

## Plan around a busy week

Ask Assistant “I have 15 minutes after dinner and need Friday off. What changes
if I start five cards a day?” Study compares the saved new-card limit, the
proposed limit and a pause on new cards. An estimate never changes your grades,
due dates, reminder or saved limit.

**Read today's queue first.** It counts cards due right now and the new cards
available under your saved setting. The forecast is a separate exercise. It
starts each session at the chosen local time or, if today's time has passed,
at the current time. Today's minutes are additional time. New cards you already
started today count against the cap.

**Allow for repeats.** Each session takes due cards first in their usual order,
then the oldest unseen cards. A card that comes due again during the session
can take another slot. Waiting for a due card also uses session time. Study
stops before a response would land on the next date. Suspended cards are omitted.

**Compare the limits.** A tested limit fits when every attended session clears
all work due by its end and starts as many new cards as the allowance and deck
permit. Of those plans, the estimate favors the one that starts the most new
cards. A tie favors the smaller cap. Cards becoming due after the session or on
a day off can still need attention. No suggested limit is returned if none of
the tested plans fit, no new cards remain or no answers fit the available time.

### Forecast options

The `study_forecast` read defaults to seven days, twenty minutes per session,
thirty seconds per answer, the saved reminder time and a rating of `good`.
Choose 1–28 days, 1–120 minutes and 5–180 seconds per answer. The annual clock
change can skip or repeat a local time. Study uses the next valid minute after
a gap and the first occurrence of a repeated time. A wholly skipped date has
no session. The daily result identifies clock adjustments.

Select a daily limit with `new_per_day` and up to three more with
`compare_limits`. Each limit is between zero and 200. Select local dates within
the forecast in `days_off`. Only the selected limit has a full daily table.
All scenarios use the same snapshot, retention target and assumed answer rating
(`again`, `hard`, `good` or `easy`). The estimate turns off FSRS interval
randomization. Real grades keep the normal scheduling rules.

The returned numbers contain no questions, answers, topics, source references or
card IDs. Study runs the projection locally without invoking a model or rereading
your notes.
