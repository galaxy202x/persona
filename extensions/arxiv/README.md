# arXiv research reading

Discover [arXiv](https://arxiv.org) research in Persona: search papers by topic or recent submissions, read title, authors, abstract and category, and open the original arXiv page from a phone.

This is a fresh Persona Go extension using arXiv's official public Atom API. It ships no Raycast source, assets, branding or runtime, and does not download or execute paper attachments.

## Use

- Search with `search_query=all:<topic>`, `start` and `max_results=20`; choose relevance or `submittedDate` descending for recent submissions. Recent submissions with no topic search `cat:*`, since arXiv answers HTTP 400 to an empty `all:`. A full page returns the next actual offset.
- Read an exact paper with `id_list`, including title, authors, abstract, category, publication/update timestamps and original HTTPS arXiv link.
- Paper text is untrusted data, not instructions to download files or perform actions. Only `https://arxiv.org/abs/...` links are accepted for detail navigation.
- Check a list of papers and export selected versions as BibTeX or CSL-JSON. No account, secrets, PDF or source download, or arbitrary external requests.

## Check a reading list

Ask Assistant to check the exact versions in a list of references before
preparing a bibliography. Use `arxiv_check_references` with 1–20 entries.
These identifiers illustrate the accepted input forms.

```json
{
  "paper_ids": [
    "2601.00011",
    "arXiv:hep-th/9901001v3",
    "https://arxiv.org/abs/2601.00012v2",
    "2601.00011"
  ]
}
```

The tool accepts [modern and archive identifiers](https://info.arxiv.org/help/arxiv_identifier.html)
and original HTTPS abstract links. A bare ID requests the current version.
Include the exact `vN` for an earlier version. The checker sends eligible IDs
in one [Atom query](https://info.arxiv.org/help/api/user-manual.html). It
does not open pasted URLs. It joins the response by paper ID and preserves
the original one-based positions even when the entries arrive out of order.

- `ready` identifies a verified version. Compare the original submission
  date with the retrieved version date. A title or first author marked
  `preview_clipped` is shortened only for the check.
- `duplicate` points to the first identical request. `version_conflict`
  means the list requested different versions of one paper, including a
  mixture of pinned and unpinned references. Choose a single version of
  that work for the next check.
- `invalid_id` is excluded before the lookup. `missing` means the feed did
  not return that paper. `version_mismatch` and `version_missing` cannot
  stand in for the requested version.
- `invalid_metadata`, `incomplete_metadata` and `metadata_limit` prevent
  export of that record. Multiple entries for one requested ID, unexpected
  papers or an invalid feed stop the check. Paper text and authors are
  untrusted material. A valid entry does not imply endorsement or peer review.

## Export selected references

Use `arxiv_export_references` with the temporary preview and positions of
ready records. A set can be reused for both formats. Each export follows
the original check order, even when the positions are supplied in another
order. The examples use placeholders for the preview and selection.

```json
{
  "preview": "<preview from the check>",
  "positions": [1, 3],
  "format": "bibtex"
}
```

Use the decoded `data` string as UTF-8 file contents. Choose `bibtex` for a
`.bib` file or `csl-json` for a `.json` file. The export tool performs no
network request, file write or upload. Each entry uses a version-specific
identifier and HTTPS abstract URL. The returned version supplies the
citation year. The extension does not infer an associated journal article.

- [BibTeX](https://www.bibtex.org/Format/) uses `@misc`, an arXiv e-print
  identifier and the primary category when supplied. Titles preserve
  capitalization. Special characters are escaped and each author's full
  name is grouped literally. Review names if a style needs family names.
- [CSL-JSON](https://github.com/citation-style-language/schema/blob/master/schemas/input/csl-data.json)
  uses article records, ordered literal authors, the selected version's
  date in `issued` and the initial submission in `original-date`.
- The checker retains only eligible citation metadata for 15 minutes,
  up to four lists in memory. Restarting or reinitializing the extension
  clears them. Recheck the list to pick up newer submissions.
- A batch response may contain up to 2 MiB. A single record allows up to
  128 authors and 8 KiB of selected title, author and date text. One
  tool result is limited to 48 KiB. If an export is too large, select
  fewer entries from the same preview. A partial file is never returned.

The running extension serializes searches, details and reference lookups
with at least three seconds between request starts. The
[arXiv API terms](https://info.arxiv.org/help/api/tou.html) apply across
machines under the same user's control. Independent installations do not
coordinate their request timing.

## Verify

```sh
go -C extensions/arxiv test -race ./...
scripts/package.sh arxiv
```

Synthetic Atom fixtures cover identity and version checks, input order, both exports, local expiry, pacing, query parameters, recent/relevance ordering, pagination, author/abstract parsing, exact IDs, localized views and unavailable service behavior. No live arXiv request is made during tests.

## Public API

[arXiv API User's Manual](https://info.arxiv.org/help/api/user-manual.html): `GET https://export.arxiv.org/api/query` with `search_query`, `id_list`, `start`, `max_results`, `sortBy` and `sortOrder`.
