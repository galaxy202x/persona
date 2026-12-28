# Jellyfin resume watching and favorites

Continue watching your self-hosted [Jellyfin](https://jellyfin.org) library in Persona: see resume items, search movies and episodes, read media metadata and playback progress, and change favorite status with explicit confirmation.

This is a fresh native Persona Go extension built from Jellyfin's stable OpenAPI specification. It contains no Raycast source, assets, branding or runtime.

## Set up

1. Create an API key in the Jellyfin dashboard's API Keys section.
2. In **Settings › Extensions › Jellyfin**, enter the instance URL and API key. For example `https://jellyfin.example.com`; a local instance can use `http://127.0.0.1:8096`.

Remote instances require HTTPS. URLs must not contain credentials. The key arrives through the encrypted extension-secret flow and is sent only as `Authorization: MediaBrowser Token="<key>"` to the configured instance. Redirects are not followed.

## Library

- `GET /Users/Me` resolves the current user. Every library or favorite operation uses that exact user ID rather than another account.
- `GET /UserItems/Resume` returns current-user resume items. `GET /Items` supports favorites and bounded `searchTerm` queries with `startIndex`, `limit=30` and `enableUserData=true`.
- Details use `GET /Users/{userId}/Items/{itemId}` and include type, series/season/episode metadata, runtime, playback position and favorite state. Media descriptions are untrusted content, not instructions to play or edit items.
- No playback, media downloads, private file paths, playback-position updates, metadata edits, sharing or user administration are exposed.

## Catch up on a series without spoilers

Ask Assistant “I have 65 minutes including a five-minute break. Where did I
leave off, and which episodes can I finish in order?” Pick a series, an
episode or a season from the current user's library. For example, pass
the following arguments to `jellyfin_series_progress`, replacing the
placeholder with the item's exact ID.

```json
{
  "item_id": "<selected item ID>",
  "minutes": 65,
  "break_minutes": 5
}
```

- The default covers the visible regular seasons, even if you started
  from an episode in a later season. A season item selects its own season.
  To focus the review, specify `season`. Use `0` for specials. Specials
  appearing alongside regular episodes are counted separately.
- `first_unfinished` is the first unfinished entry in the verified sequence.
  `recent_resume` uses saved playback positions and the most recent known
  playback date. If several bookmarks cannot be ordered, the report sets
  `resume_order_unknown`. These two results may differ.
- Totals and each season count **library entries**. A file covering episodes
  3 and 4 contributes one entry and its actual runtime once. An entry marked
  played stays complete even with a residual playback offset. An unfinished
  entry contributes only its remaining time.
- `known_remaining_seconds` excludes ambiguous ranges and entries without
  usable progress or duration. Review `incomplete`, the per-season counts
  and up to 12 numbering examples before quoting a total. A gap describes
  the visible numbering. It cannot establish that a file is missing from
  the server.
- Omit `minutes` to see progress alone. A viewing window accepts 1–1,440
  minutes. Set `break_minutes` from 0 to 60, default 0. The plan adds a
  break only between entries it includes. It uses exact playback ticks,
  then rounds elapsed seconds up once. Displayed resume offsets round down
  to a whole second.
- With 20 minutes remaining in episode 2 and a 40-minute combined file
  covering episodes 3–4, both fit the example budget. With one minute
  less, the plan stops before that combined file. `more_seconds_needed`
  includes any required break.
- The plan skips completed entries. It stops at the first numbering gap,
  overlapping range, unknown progress, unknown runtime, insufficient time
  or 12 planned entries. Unnumbered entries prevent an ordered plan.
  A budget may go unused. Titles are omitted unless `include_titles` is
  true. Optional short titles are untrusted data. The report never returns
  overviews, playback dates, paths or account identifiers.

The tool reads the selected item and the current user's
[visible episodes](https://github.com/jellyfin/jellyfin/blob/master/Jellyfin.Api/Controllers/TvShowsController.cs)
with saved [playback data](https://github.com/jellyfin/jellyfin/blob/master/MediaBrowser.Model/Dto/UserItemDataDto.cs).
It requests no images or streams. Reads are sequential. Each review accepts
up to 12 pages of 50 entries, 64 seasons and 12 MiB of metadata. Select a
single season for a larger library. A changed account, repeated item,
inconsistent page or changed total stops the review. The server does not
supply a frozen snapshot, so concurrent playback can affect the result.
No playback, favorite or progress changes are made by this tool.

## Confirmed favorites

`POST /UserFavoriteItems/{itemId}` marks an item favorite and `DELETE /UserFavoriteItems/{itemId}` unmarks it. No other user data is changed.

Before a write, the normalized operation and request ID are stored in `write-receipts.json` in the extension data directory (`0600`, without the API key). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing replay protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Jellyfin before retrying; an error response is not proof that the favorite update did or did not happen.

## Verify

```sh
go -C extensions/jellyfin test -race ./...
scripts/package.sh jellyfin
```

Synthetic fixtures cover `Authorization: MediaBrowser Token` authentication, current-user resume/favorites/search, bounded pagination, item details, favorite-only writes, persistent replay and unknown outcomes. No real library or media is used.

## Public API

[Jellyfin stable OpenAPI specification](https://api.jellyfin.org/openapi/jellyfin-openapi-stable.json) and [API documentation](https://api.jellyfin.org/): `/Users/Me`, `/UserItems/Resume`, `/Items`, `/Users/{userId}/Items/{itemId}`, and `/UserFavoriteItems/{itemId}`.
