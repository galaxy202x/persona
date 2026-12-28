# Choose a note source and daily review load

Select the computer that holds the notes, then check how it identifies a card.

- **Obsidian.** Set the vault path and enter the flashcard tag without its leading `#` in the [import settings](../../extensions/study/persona-extension.json).
- **Logseq.** Set the graph path. Mark a question block with `#card` and put the answer in its child blocks. The [Logseq importer](../../extensions/study/parse.go) uses its own card markers.

To catch up on existing cards, set `new_per_day` to zero. Reviews already due still
appear. Increasing the limit adds new cards after the due cards, taking into account
how many new ones you started today.

[How Study orders the review queue](../../extensions/study/sched.go)

## Compare review history

Ask Assistant “How often did I remember a card on the first try this week?
When I missed it, did I remember it by the end of the day?” Use
`study_review_history` with an empty object to compare the last 14 complete
local dates with the preceding 14. For example, to see each day of two
consecutive weeks, use

```json
{
  "days": 7,
  "through": "2028-03-05",
  "section": "days",
  "language": "en"
}
```

The newer period runs from February 28 through March 5. The previous one
runs from February 21 through February 27. Both include all seven dates.
The report uses the Study time zone. This example spans February 29.

- Choose 1–90 days per period. `through` includes the specified date.
  It defaults to yesterday. If it is today, `includes_today` indicates an
  unfinished last day. Future dates are rejected and future timestamps
  do not count. Dates skipped by local clock changes are marked separately.
- A day is active if a review or practice answer was recorded. Distinct
  reviewed cards count once in a period even when reviewed on several
  dates. Pausing a card preserves its history.
- `first_per_card_day` counts the first retained grade for a card on each
  date. `later_same_day` counts all subsequent grades for that card on
  that date. Again is a miss. Hard, Good and Easy count as recalled.
  `first_marked_new` counts first grades recorded as new.
- `first_misses_retried` counts failed first attempts followed by another
  grade that day. `first_misses_recalled_by_last` counts the subset whose
  final grade indicates recall. A later miss after an earlier recovery
  still ends the day as a miss.
- `standalone_practice` counts correct, partial and wrong practice answers.
  Only correct answers count as successful. `excluded_rated_practice`
  counts practice already recorded as a grade, excluded here to avoid
  counting it twice. A retained practice item never creates a missing grade.
- Percentages include the numerator and denominator. With no observations
  the rate is `null`. Changes in rates use percentage points computed from
  the underlying counts, with no comparison when either sample is empty.

### Review timing and coverage

For each first grade on a date, the report compares that local date with
the **previous** saved grade's next due date for the same card. The earlier
grade can fall outside both periods. The groups distinguish new cards,
unknown prior due dates, early reviews, reviews on the due date and reviews
1–3, 4–7 or at least 8 calendar days late. A grade earlier in the day than
its due time still counts as on the due date. These records describe what
happened and cannot establish why recall changed.

The two retained logs have separate limits of 20,000 grades and 5,000
practice answers. The report flags each log at capacity. Older records may
be missing, including earlier grades on a date. Timing can be unknown even
when the card has a current due date. The report never infers old due dates
from the current schedule.

### Read daily or topic details

- `section` defaults to `summary`. Choose `days` for dates in order, including
  quiet ones. Each row pairs the same position in the two periods. Choose
  `topics` to show names, including topics active only in the previous
  period. Topic rows sort by the number of grades and standalone answers
  in the newer period, then the previous period, then by name.
- Set `topic` to one exact effective name to filter any section. A linked
  card uses its current knowledge point, including the source title fallback.
  A practice answer without a saved card uses its recorded topic when
  available. An unattributed row keeps the remaining history visible.
- Detail pages hold up to 10 rows. Pass `next_offset` as `offset` with the
  same `revision`, dates, filter, section and language. Start again after a
  changed result or extension restart. The default report omits topic names.
  Neither detail mode returns card IDs, questions, answers or links to notes.

The tool reads only saved metadata. It never opens source notes, invokes a
model, changes the queue, writes grades or prepares a deck action.

## Review a deck

Ask Assistant “Are any of my cards repeated?” or “Which biology cards
have I forgotten more than once?” The review uses your saved Study cards
and recorded grades. It does not open the original notes, call a model,
grade a card or change a review date. Drafts are excluded.

Start with `study_deck_review` and an empty object for counts only.
Add an exact `topic` to work on one knowledge point. A card uses its
own topic, otherwise its source title, otherwise Study's unclassified
topic. The summary includes paused cards. Counts can overlap. A repeated
card can also be one you often forget.

### Inspect a group

For example, to look for exact copies in a topic and see short question
excerpts, use

```json
{
  "topic": "Biology",
  "section": "copies",
  "include_questions": true,
  "language": "en"
}
```

- `copies` lists extra **active** cards with the same saved question,
  answer and effective topic. Case, punctuation and internal spaces matter.
  By default, keep the card with the most recorded repetitions. Ties
  favor earlier creation and then the smaller card ID. To keep another
  active copy instead, pass its `keep_id` in a fresh query. This narrows
  the rows to its group. Counts still describe the chosen topic or deck.
- `conflicts` shows every card in a question group with different answers,
  even a paused card. Cards with the same `answer_variant` within that
  group have the same answer. The number expresses no preference. The
  tool never selects a correct answer or proposes to pause a conflicting
  group. Inspect any particular answer separately with `study_card`.
- `difficult` lists active cards with at least two Again grades among up
  to five recent retained grades. Practice attempts already recorded as
  grades count once. This is a prompt for review, independent of the
  lifetime lapse count or mastery score.
- `paused` lists all paused cards, including ones paused on the Study page.

Details omit answers, source references and links. Question excerpts and
topic names are off by default. Each page has at most eight cards. Use
`next_offset` as `offset` with the same `revision`, section and options.
A change affecting the reviewed cards requires a new page.

### Pause and resume

The `copies` and `paused` pages can issue a temporary `preview`. Check the
card IDs and which copy stays active. The owner can confirm a subset of
one page using `study_change_review_status`. For example

```json
{
  "operation": "pause",
  "preview": "<preview from copies>",
  "card_ids": ["<card_id from a reviewed row>"]
}
```

Use `resume` with the preview from `paused` to put selected cards back
into rotation. Each card retains its own ID, answers, source, review
history and scheduled date. A resumed card that is due may reappear
immediately. The action never merges grades or deletes cards.

Previews last 15 minutes, with at most eight held in memory. A restart
or successful batch clears them. A saved card edit on the Study page
or through Assistant also retires affected previews, even if you later
undo the edit. Moving a card affects both its old and new topic and
any whole-deck preview. A draft that has not been kept yet does not
change a card review. An expired or changed selection leaves the
whole batch untouched. After an uncertain result, read the deck
again before deciding what to do. Choose `en`, `zh-Hans` or `ja` for
the confirmation and receipt.

## Import a table of flashcards

Ask Assistant to check a CSV or tab-separated table before adding questions to Study.
By default, use the first row for `front`, `back` and an optional `topic` column in any order.
The title names the source and supplies the topic when the topic cell is blank.
For example, the following table has two eligible records and a repeated question.

```csv
front,back,topic
What is the smallest prime?,2,Numbers
"Name the first two positive even numbers.","2, 4",Numbers
What is the smallest prime?,2,Numbers
```

First, `study_preview_table` checks the text without saving anything to the deck.
The first data record is `row` 1. Its `line` counts physical lines starting at 1,
including the header and blank lines. A quoted field may contain a newline, an
escaped double quote or the delimiter. Use the record numbers to make a selection.

| Status | Meaning |
| --- | --- |
| `ready` | A new question that can be selected. |
| `duplicate` | Another valid row has the same question, answer and topic. See `duplicate_of`. |
| `conflict` | Valid rows disagree on the answer or topic. Correct the entire group before importing. |
| `saved` or `pending` | A matching card or draft already exists, possibly from another source. |
| `saved_conflict` | A saved card or draft has this question with a different answer or topic. |
| `missing_front`, `missing_back` or `wrong_columns` | The record is incomplete or has the wrong width. |
| `front_too_long`, `back_too_long`, `topic_too_long` or `unsupported_control` | Correct the field in the source table. Study does not truncate it. |

Study compares questions and topics after folding case and whitespace. Answers
retain case and internal spacing. Outer whitespace is trimmed and CRLF is read
as a newline. Study preserves question wording, normalizes topic spacing and
never asks a model to rewrite a cell. Each table holds 1–100 records and at most
64 KiB of UTF-8 text. Limits are 600 characters per front, 2,000 per back and 80
per topic or source title. Use smaller batches for large tables. Bad headers or
broken quoting stop the preview without returning a partial list.

### Choose columns from an export

If the table already has extra fields, different header names or no header,
tell the Assistant which columns contain your questions, answers and topics.
Count columns from 1. For example, suppose the first column is an internal
ID, the second is the answer, the third is the question, the fourth holds a
private note and the fifth is a topic. To preview it, use these tool arguments
with the original table text.

```json
{
  "title": "Vocabulary",
  "format": "csv",
  "columns": {"front": 3, "back": 2, "topic": 5},
  "header": true,
  "table": "ID,Meaning,Term,Note,Unit\n1,A small boat,Canoe,Example,Travel"
}
```

- The first record sets the width. With `header` true (the default), it is
  skipped. With `header` false, supply explicit column positions. The first
  record then becomes data row 1. Study never guesses whether a header exists.
- Select distinct positions within the original record, up to 32 columns.
  Omit `topic` to use the source title. A record of the wrong width is flagged
  even if the missing cells would have been skipped.
- Check `layout` in the preview and the positions in the approval. To switch
  columns or change header handling, request a fresh preview. The save action
  cannot replace the reviewed mapping.
- The table supplied to the Assistant includes every column. Remove sensitive
  fields before sharing. Study retains only eligible selected cells in its
  short-lived preview. The preview result excludes cell text and header names.
- The 64 KiB limit applies to the decoded UTF-8 table, including ignored cells
  and headers. HTML punctuation such as `<` or `&` can take more bytes in transit.
  That transport escaping leaves the data allowance unchanged.

### Save selected records

Choose the ready record numbers, for example 1 and 2 in the first
table. The Assistant passes the preview identifier and `rows` to
`study_save_table_drafts`. The approval shows the source, count and selection.
The saved drafts keep the table order. They have no review date until you keep
them in Study. A changed question or too little space cancels the whole selection.
An unrelated change leaves the remaining selection usable.

The extension keeps at most eight pending previews in memory. Each contains only
eligible rows and is valid for 15 minutes. Expired previews are cleared on the next
preview or selection. Restarting Study forgets pending imports. A successful save
consumes the preview. To select more rows, check the table again. A retry with the
same request and arguments uses the existing action receipt while it is available.
The extension never opens a file path or connects to another service for an import.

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

## Prepare for an exam

Ask Assistant “My geometry exam is next Friday. I have 15 minutes after
dinner and Sunday off. Which topics will I miss? Give me three practice
questions.” Study uses the topics on your knowledge map and your saved
flashcards. The plan leaves your actual review queue, reminder, grades
and daily limit alone.

### Compare two schedules

The usual schedule includes all active cards. Time spent on other topics
still uses the daily budget. The focused estimate considers only the topics
you choose. Other reviews may pile up if you follow that approach. Both
estimates account for cards already started today across your whole deck.
Each uses the same time per answer, assumed rating and available minutes.

Sessions run from today through the day before your exam. A start time
that passed today moves to now. Breaks between attempts use part of the
time. A day off has no attempts. Check the local dates and clock adjustments
when the clocks change.

**Read coverage and workload separately.** Practicing one card three
times uses three answers and covers one card. Each active card in a topic
falls into one of the following groups.

| Group | Meaning |
| --- | --- |
| Practiced | At least one answer is projected before the exam. |
| Still new | No first answer fits the schedule. |
| Missed | An existing review falls before the exam but gets no answer. |
| Due later | The first scheduled review falls on or after the exam date. |

Suspended cards stay outside these groups. The remaining due count can
include a practiced card whose next review comes around again. It can
overlap the coverage groups. No count measures your chance of passing.

For example, if two minutes allow four answers, two repeated attempts on
one card and two answers on other cards cover three distinct cards. When
one of those other cards belongs to a different course, the usual plan
covers two exam cards. The focused estimate uses the available time on
the exam topics instead. A future due date can still leave time unused.

### Try an ungraded question

The planner offers questions only when asked. It prioritizes reviews
missed in the usual schedule, then new cards, later reviews and cards
already covered by that estimate. It alternates between topics within
each group. After answering, ask to check the saved answer. You can ask
for another set if the card changed or Study restarted. Rehearsal does
not generate new material or record a grade.

### Exam tool options

Use `study_exam_plan` with `exam_date` (YYYY-MM-DD, one to 28 local days
away) and `topics` (one to eight exact names). Options `minutes`,
`seconds_per_answer`, `session_time`, `days_off`, `rating` and
`new_per_day` follow the workload forecast above. The exam date itself
has no study session. A date that does not exist in the local time zone
needs correction.

Omit `rehearse` to receive counts without card IDs or text. Set it to
1–10 for questions. The response keeps whole questions within 32 KiB and
reports `practice_limited` if the size limit reduced the set. Use
`study_exam_answer` with the returned `card` and `revision` for one saved
answer. The revision is specific to that question and the current Study
process. A changed, suspended or removed card needs a new question.
