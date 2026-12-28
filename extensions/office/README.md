# Office files (Office 文件)

[简体中文](README.zh-CN.md) · [Extension development](../../docs/development.md) · [Installation](../../docs/installation.md)

The official `persona-office` skill creates Word, PowerPoint and Excel files from Markdown, JSON and CSV. It also inspects existing Office files. Its bundled program runs locally without Office, Python or Node.

| Extension point | Contribution | Behavior |
| --- | --- | --- |
| `skills` | `persona-office` | The skill (`skills/persona-office/SKILL.md`) and its program `office`, one build per platform; `agents: true`. |

## Who gets it

- **The assistant**, on the computer that runs it.
- **The Claude Code Agents Persona starts on every computer** (`skills[].agents`): each node writes the skill into the plugin it loads for those Agents.
- Not Codex, nor the other runtimes: Persona has no per-session skills directory for them yet. Sessions you open yourself are not touched either; nothing is written into your own Claude Code or Codex skills directories.

## Requirements

- A Persona hub with nwverse/persona#20936, build `202612021428` or later (`engines.persona`); an older hub does not offer the package.
- **Installed from the official market**, the package's skill takes the built-in `persona-office`'s place for the assistant and the Agents, and its program runs without an approval card, but only at the exact path the node wrote it to and only while that copy still matches the digest the hub granted (`Bash(<skill>/bin/office *)`, the program run directly with no shell in between). A changed, moved or linked copy asks like any other command.
- **Installed from anywhere else** (a local upload, a private market) or under `personad extension dev`, the package is not granted: the built-in skill keeps the name `persona-office`, and this package's skill stays out (the name is reserved).
- Switching the package or its skill off, or uninstalling it, ends the grant, and the built-in comes back on the next sync. `personad office` stays in the hub during the cutover, so the built-in keeps working wherever the grant has not reached.
- Existing hubs do not install the package by themselves; install it from the market.

## Commands

The program is `<skill dir>/bin/office` (`bin/office.exe` on Windows; write the path with forward slashes there, `C:/…`, since Git Bash eats backslashes). Use this bundled command for the features below. An older `personad office` may have fewer options.

| Command | What it does |
| --- | --- |
| `office docx <file.md> [-o out.docx] [--title T]` | Word document, A4 |
| `office pptx <file.md> [-o out.pptx] [--title T]` | 16:9 presentation |
| `office xlsx <file.json\|file.csv> [-o out.xlsx]` | Excel workbook; formulas are computed into the file so previews show them |
| `office check <file.docx\|.xlsx\|.pptx>` | Reads the structure back: title, sheets, slide titles, tables, formula counts |
| `office notes-template talk.md` | Print an empty JSON speaker script with one row per slide |
| `office pptx talk.md --speaker-notes talk.notes.json` | Include the selected speaker notes in a newly generated deck |
| `office notes deck.pptx` | Locate speaker notes without displaying the text |
| `office word-diff old.docx new.docx` | Compare stored main text, including table paragraphs |
| `office compare old.xlsx new.xlsx` | Compare saved worksheet data, formulas and visibility |

Without `-o` the output goes next to the input. After writing it prints JSON with `file` (the absolute path), `bytes` and `check`. It never writes over its input, `-o` can only name a file of the same kind, and a failed write leaves the earlier file as it was. Exit codes: 0 success, 1 failure (one line on stderr), 2 bad usage. What the Markdown, JSON and CSV may contain is in `SKILL.md`.

## Review a Word file before sharing

From Office 1.4, ask “Are comments or earlier versions of the wording
still inside this document?” Run `office review report.docx`. It reads
the file locally and leaves it unchanged. The default report gives
categories, counts, part numbers and paragraph positions. It omits
document text, reviewer names, dates, paths and relationship targets.

- `tracking` reports the stored setting for future edits. Turning off
  tracking does not remove earlier revisions. A true setting alone does
  not count as a finding.
- Insertions, deletions, move sources and destinations, and property
  changes count saved markup elements. A single edit in Word can span
  several of them. Deleted text outside a deletion or move is reported
  separately.
- A comment row groups a body, document references and range marks by
  numeric ID. Check bodies without references, IDs without a body,
  extra references after the first, and ranges with missing or repeated
  ends. An unreferenced body can be a reply. The check does not infer
  whether a discussion is resolved.
- Hidden runs count directly marked runs containing stored text. A run
  with several hiding properties counts once. Inherited styles and the
  appearance of text in a particular viewer are outside the check.

The scan includes the main document, headers, footers, footnotes, endnotes,
comments and settings. It checks standard members even when detached, plus
supported internal parts declared in the content types or main document
relationships. Paragraphs count from one in each part in XML order,
including text boxes. A finding outside a paragraph has no paragraph number.

Use `--section comments`, `--section changes` or `--section hidden` to narrow
the list. `has_findings` and totals still refer to the whole scan. Use
`--excerpts` only when the text itself is needed. Excerpts stop at 120
characters and can contain private wording. Keep the same file, section
and excerpt option when passing `--offset` with `next_offset` and
`--revision` with the returned revision. The default page size is 20.
Use `--limit` for 1–100 rows.

The normal archive and XML limits apply, with at most 256 supported parts
and 10,000 findings. Check failures produce no partial report. A completed
scan cannot certify a document safe to share. Check metadata, embedded
files, images, unsupported markup and the final rendering separately.

### Review stored field instructions

Office 1.5 includes Word fields in the default review. Use
`office review report.docx --section fields` to list them separately.
A field can display a page number, date, link or value from another source.
The report looks only at the stored instruction. It never follows the
destination or updates the displayed result.

A simple field stores its instruction on one element. A complex field can
span multiple runs or paragraphs. Its instruction ends at the separator
before the displayed result, or at the end marker. Nested fields have their
own entries. Unattached instruction text counts as an incomplete field.
Unmatched markers are counted separately. A deleted instruction can appear
both as a field and as an edit. A hidden instruction can also be part of
a hidden run. These overlapping counts describe different aspects of the
same content.

The default report gives broad categories such as page, date, reference
or external content. An ordinary page number can produce a finding. A
category is a prompt to inspect the field, never a safety verdict.
Adding `--excerpts` can reveal a stored address, property name or other
private text. Do this only when you need to check the wording. Excerpts
for a deletion stop at the end of that deletion even if its enclosing
hidden run contains more text.

## Write a presentation with speaker notes

From Office 1.8, keep the text for the audience in Markdown and put speaking
cues in a separate JSON file. The ordinary `pptx` command still creates a deck
without notes.

1. Finalize the Markdown and local pictures. Run `office notes-template talk.md`.
   Save the printed JSON in a new private file such as `talk.notes.json`. The
   command itself writes no file. The template follows the real slide boundaries
   and contains empty rows, with no titles or body text.
2. Edit only the `text` values in `slides`. For example, a row could become
   `{"slide":2,"text":"Pause for questions.\nShow the sample."}`.
   Use one-based positions. Leave other rows blank or omit them. Each newline
   starts a paragraph. Links and Markdown remain plain text.
3. Run `office pptx talk.md --speaker-notes talk.notes.json -o speaker.pptx`.
   The program checks the source revision, writes native notes pages and reads
   each full note back before replacing the output. The result reports
   `speaker_note_pages` without quoting your script. Inspect positions with
   `office notes speaker.pptx`.

**Notes travel with the deck.** Anyone receiving the file can inspect them.
To make a separate audience copy, run `office pptx talk.md -o audience.pptx`.
On systems with Unix permissions, new decks with notes are owner-only.
Replacing a writable regular output preserves its previous permissions.

A change to the Markdown or an included image invalidates the template.
Regenerate it and check assignments before copying cues across. Changing the
output name leaves the template usable. The JSON file must contain a nonempty
note and fit in 2 MiB. Each page permits 8,000 Unicode code points and 200
paragraphs, with 128,000 code points and 4,096 paragraphs across the script.
Duplicate positions, invalid XML characters and unknown fields stop the write.

## Find PowerPoint speaker notes

From Office 1.7, ask “Which slides still have speaker notes?” Use the extension's
`office notes deck.pptx` command. It reads the presentation locally without editing
it or opening external links. The default JSON contains no titles, notes text,
relationship targets or file paths.

The report follows the presentation's slide order, including hidden pages. A
[notes slide](https://learn.microsoft.com/en-us/office/open-xml/presentation/working-with-notes-slides)
is a separate part. Its file number can differ from the slide position.

- `slides_with_notes_part` includes linked pages that are blank or contain only a template.
  `slides_with_text` counts slides with nonempty paragraphs in notes shapes, including
  grouped text boxes. Each slide lists its one-based position, hidden status, paragraph
  count and number of non-whitespace Unicode code points.
- `hidden_slides_with_text` counts the subset skipped by the default show.
  `unlinked_notes_parts` and `unlinked_parts_with_text` report detached parts found in
  the conventional notes directory or declared by a notes content type override.
  Detached text has no reliable position and is never included in an excerpt.
- `template_paragraphs` counts text in header, footer, date, slide number and slide
  image placeholders. `other_text_nodes` counts other nonempty DrawingML text nodes
  outside recognized notes runs, including tables. `pictures` counts picture elements.
  These three totals include detached parts. Images are never decoded or transcribed.

Use `office notes deck.pptx --slide 3` for just the third row. Totals still cover the deck.
To read one page, run `office notes deck.pptx --slide 3 --text --revision ID` with the
`revision` from the inventory. The optional revision check rejects a changed file.
`--text` requires a single slide. The excerpt joins formatting runs, normalizes spaces,
separates paragraphs with newlines and stops at 1,024 code points. `clipped` signals
omitted text. Counts always cover the full page.

The reader shares the Office archive and XML limits. Ambiguous links, contradictory
backlinks or damaged parts stop the report. This is a text inventory. It cannot rule
out private content in images, comments, notes masters or embedded files.

## Hidden PowerPoint slides

From Office 1.6.0, `office check deck.pptx` marks a slide with `"hidden": true` when it
is hidden from the default slide show. If the second of three slides is hidden, the
report still contains three entries in file order. Only the second has the marker.

The slide and its title stay in the file, and the raw report still contains the title.
The check does not change the presentation or predict which slides a custom show will
play. Ordinary slides and older versions omit the marker.

## Compare two Word drafts

When revision tracking was off or edits were accepted, compare the two saved files directly.
The order is earlier file first. Neither file is edited, rendered or sent anywhere.

```sh
office word-diff earlier.docx revised.docx
office word-diff earlier.docx revised.docx --section tables --limit 5
office word-diff earlier.docx revised.docx --section replaced --excerpts
```

- `before` and `after` give counts for both files. `totals` counts retained paragraphs,
  additions, removals, likely moves, replacements and unresolved ranges. `different`
  applies to all compared text. `matches` counts changes in the selected section.
  Choose `all` (default), `body`, `tables`, `added`, `removed`, `moved`, `replaced` or `unresolved`.
- Paragraph numbers start at one and include empty paragraphs. Table, row, physical cell
  and in-cell paragraph positions are also one-based. Nested tables have their own
  numbers in document order. Merged cells do not expand into extra columns.
- Text and filenames are omitted by default. `--excerpts` includes up to 120 Unicode code
  points per side, focused on the first difference for replacements. `excerpt_start` and
  `changed.start` count from one. `changed.length` spans the text between the common
  prefix and suffix. Zero length marks an insertion point. `clipped` signals omitted context.
- A page holds 20 changes by default. Use `--limit` from 1 to 100. Pass `next_offset`
  as `--offset` together with `--revision` from the previous page. Keep the same files,
  order, section and excerpt setting. Restart on any change to those inputs.

The comparison joins runs and preserves spaces, tabs and explicit breaks. It compares
nonempty paragraphs in the main document and table cells, including inserted text,
move destinations and saved field results. It excludes field instructions, deleted
and move-source containers, runs marked directly as hidden, other parts such as
headers and comments, drawings and math. Style-based visibility, numbering, layout,
table structure and accepting revisions are outside this comparison. Field results
can be stale. Use `review` to inspect retained markup in each file. Text boxes,
alternate content and embedded document references in the body stop the comparison.

A [row marked as deleted](https://learn.microsoft.com/en-us/dotnet/api/documentformat.openxml.wordprocessing.deleted?view=openxml-3.0.1)
or a [cell marked as deleted](https://learn.microsoft.com/en-us/dotnet/api/documentformat.openxml.wordprocessing.celldeletion?view=openxml-3.0.1)
can still hold ordinary text. The comparison skips its paragraphs and nested tables.
`excluded_deleted_rows` and `excluded_deleted_cells` count current deletion markers.
`excluded_deleted_table_paragraphs` counts the paragraphs skipped for those markers,
also included in `empty_or_excluded_paragraphs`. A deleted paragraph mark alone does
not exclude its text. Historical property snapshots do not change the current row.

The reported locations and structural counts use the original document. Matching
uses the surviving rows, cells and tables after these exclusions. A retained cell
can therefore match the same text in an earlier physical column when the preceding
cell deletion is accepted. A late or contradictory deletion marker stops comparison.
Exact text in the same surviving column and table can also survive a row insertion.
A unique paragraph crossing retained text can be reported as moved. An isolated pair
in the same body or table position can be reported as replaced. These are inferences
from stored text. Small gaps use a bounded common subsequence calculation. Larger
ones use unique paragraphs in increasing order. If a gap remains ambiguous,
`alignment_limited` is true. Inspect both endpoints in `--section unresolved` manually,
including any mixed body and table content. The tool never invents pairs for that gap.

Each file has the normal archive and XML limits, plus 20,000 main paragraphs, 8 MiB of
collected text and 256 KiB per paragraph. An invalid file or exceeded limit fails the
command without returning a partial comparison.

## Compare two Excel files

From Office 1.3, ask “What changed in the revised budget?” or run
`office compare previous.xlsx revised.xlsx`. The command reads both files
locally. It neither recalculates formulas nor opens any external link.

Start with the totals. The default output includes worksheet names and
addresses but omits cell values, formulas and file paths. Treat sheet
names as private. Use `--sheet "Annual budget"` to focus on one exact name.
Only add `--values` if you want the saved text or formula. A preview stops
at 160 characters and marks a shortened result with `clipped`. The comparison
uses the full content.

- A renamed sheet appears as a removal and an addition. Check sheet order,
  visibility and the workbook date system even when no cell changed.
- Each changed address appears once. `added` and `removed` cover cells
  present on only one side, including nonempty cells on added or removed
  sheets. `formula` includes switching to or from a constant. `cache` means
  the formula text stayed the same and its saved result changed. `value`
  covers other changes to saved types or values.
- Text and numbers stay distinct. Numeric spellings such as `1.00` and
  `1e0` compare equal. The report ignores styled empty cells, formatting,
  chart objects, comments and display formats. It compares coordinates.
  Inserting a row can change many addresses.

Use `--limit` from 1 to 100 (default 20). When `next_offset` appears,
pass it as `--offset` together with `--revision` and the revision from
that page. Keep file order, sheet selection and value visibility unchanged.
Totals always cover the selected scope. Replacing either file requires
starting again.

Each workbook has the same archive and XML limits as `check`, plus
100,000 cell elements, 100,000 shared strings and 32 MiB of referenced
cell text and formulas. A shared string counts at every reference. Shared,
array and data-table formulas, ambiguous addresses and unresolved worksheet
parts stop the comparison. A successful exit means the comparison ran.
Read `different` to see whether it found changes in the supported content.

### Match records after a sort

From Office 1.9, compare a table by a stable key when rows or columns
have moved. For an order number in A and a line number in C, run

```sh
office compare original.xlsx update.xlsx --sheet Orders --key A,C
```

The letters come from the **first** workbook. Columns in the second are
matched by exact, unique text headers. A later version can put the line
number in column F. For a single identifier use `--key A`. Use one to
four distinct letters or column names like `AA`, separated by commas
without spaces. The same sheet name must exist in both files.

- Headers default to row 1. Set `--header 3` for both files. Add
  `--after-header 4` if the revised header moved to row 4. Saved cells
  above the header are counted separately and excluded. Every populated
  row below it must belong to the table, including any totals row.
- Each key component must be a nonblank constant. Duplicate identifiers,
  formulas or saved errors in keys, ambiguous headers and fields without
  headers stop the comparison. Diagnostics identify workbook and
  coordinates without quoting private cells. Choose a reliable key or
  compare by address if the sheet lacks one.
- Case and whitespace in text matter. The text `001` differs from the
  number `1`. Numeric spellings such as `1.00` and `1e0` match. Compound
  keys compare each typed part separately. Changing a key removes one
  record and adds another. Renaming a non-key header removes one column
  and adds another.

Start with `rows` and `columns`. A matched row can be both `moved` and
`edited`. A move means its absolute row number changed, including shifts
after an insertion. `unchanged` counts matched rows without field edits.
`content_changed` includes added and removed headers, even empty columns.
`layout_changed` covers moved rows and columns, header position and sheet
position or visibility. `different` also includes `date_system_changed`.
Numeric dates compare as stored numbers. Check the date systems before
interpreting them.

`totals` counts changed data cells. `entry_count` also includes added or
removed headers and, with `--moves`, individual moves. Header changes
come first, then original rows, then new rows. A field identifies the
old and new coordinates where they exist, even for a previously blank
field, and whether its record was matched, added or removed. A formula
whose references were rewritten after sorting still counts as a raw
formula change. The tool never infers equivalent expressions.

Use `--values` only for an authorized content review. It reveals header
text, key components and changed values or formulas on that page.
Matched keys use the first file's spelling. The same preview limits as
the coordinate comparison apply. Keep the key order, header rows and
`--moves` setting unchanged when continuing with `--offset` and
`--revision`.

## Hidden Excel sheets

Before sharing a workbook, run `office check report.xlsx`. From Office 1.2.0, entries in `sheets`
include `"visibility": "hidden"` or `"visibility": "veryHidden"` when a sheet is hidden.
Both kinds still travel with the file. A very hidden sheet also stays out of Excel's Unhide dialog.

The check leaves the workbook unchanged. Its JSON still includes sheet names, first rows and
saved error summaries, so review the report itself before forwarding it. Visible sheets omit
`visibility`, as do unrecognized states and older tools. This check cannot establish that a file
is safe to share.

## Saved Excel errors

In Office 1.1.0, `office xlsx` reports saved errors in `check.sheets`. Running `office check` on the workbook
gives the same details in `sheets`. A sheet with one division error in B2 includes these fields.

```json
{"error_count": 1, "error_samples": [{"cell": "B2", "code": "#DIV/0!"}]}
```

The count includes cells with an Excel error type and a nonempty saved value, even without a formula.
At most five examples per sheet appear in file order. Unknown codes yield only an address.
Ordinary text such as `#N/A` does not count. Sheets without detected errors omit both fields.

The check neither recalculates formulas nor edits the workbook. Saved values may be missing or stale.
A successful exit means the command completed. It cannot certify every formula.
Older programs and the built-in command may omit these fields.

## Size and platforms

Each build is about 4.5 MB. The package holds six (macOS, Linux and Windows, each on amd64 and arm64), and each computer gets only its own platform's, at `bin/office` in the skill. The Windows builds are cross-compiled and have not been run on Windows yet; if Claude Code does not match the Windows approval rule, the command shows an approval card like any other.

## Network and data

None. The program reads only the files it is given (and the images its Markdown names), writes only the output file, and makes no network request: a remote image is not downloaded, only its caption kept. The package has no secrets, no settings and no hub program (`runtime` is absent), so nothing of it runs on the hub.

## How the port is kept honest

The original port is recorded in `port.json`. The fixtures in `testdata/parity` check compatibility with `personad office` at that commit. The standalone extension also reports saved Excel errors.

## Development

```sh
go -C extensions/office test -race ./...
scripts/package.sh office
```
