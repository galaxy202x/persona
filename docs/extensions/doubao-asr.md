# Doubao ASR (豆包语音转写) <!-- i18n-ignore -->

`doubao-asr` is a Persona transcription provider built on the **non-official private voice interface of the Doubao IME Android client**. It implements the standard Persona Transcription Protocol and adds two assistant tools for file transcription and local term correction.

The extension directory is [`extensions/doubao-asr/`](../../extensions/doubao-asr/README.md); this guide covers setup, network and privacy details, troubleshooting and the protocol behavior.

> [!WARNING]
> **Unofficial integration.** This is reverse-engineered from the public Android client and is not an official Doubao/ByteDance product or partnership. The private endpoint can change, be rate-limited or disappear without notice. Use it only for personal learning and local self-use, and comply with the service terms and law in your jurisdiction.

## What it provides

- A `transcription` contribution (`doubaoasr`) used by dictation, meeting and recording transcription:
  - `GET /transcription/doubaoasr/info` reports readiness and setup state.
  - `GET /transcription/doubaoasr/ws` is the hub transcription WebSocket. It supports `live` (with interim text), `replay` and `interim` features, and accepts seek, flush and end frames. Up to two jobs run concurrently.
- `doubaoasr_transcribe`: transcribes a local absolute file path or base64 audio. Supports 16 kHz mono PCM/WAV; when `ffmpeg` is on the hub `PATH`, m4a/mp3/ogg and similar containers are converted first.
- `doubaoasr_learn`: writes a local correction rule to the extension data directory; the rule is applied to every later transcript without restarting.
- An assistant instruction contribution (`doubao-asr`) describing when to call the tools.

The manifest declares a standard `transcription` contribution and no `speech.provide` hub scope; the program only reaches the two explicit network hosts. It requires Extension Protocol 1; the manifest floor is Hub build `>=202612141557`.

## The built-in client identifier

The extension embeds a fixed `app_key` constant taken from the version-matched Doubao IME Android client (aid `401734`). Important distinctions:

- It is a **client identifier**, identical across every install of the same client version, like a public API client constant.
- It is **not** tied to a Persona account, a Doubao account, a device or a user secret.
- The per-device ID is generated and issued by the registration server on first run and cached in `<DataDir>/doubao-device.json` with mode `0600`.

A fresh install therefore needs no key. The optional `app_key` secret exists only as an override if the upstream client rotates the fixed value. The secret is stored by the hub's encrypted secret flow and sent only to the Doubao hosts below.

## Network endpoints

Only two hosts are declared:

| Host | Purpose |
| --- | --- |
| `frontier-audio-ime-ws.doubao.com` | Streaming recognition WebSocket (`wss://`). |
| `log-klink.zijieapi.com` | One-time device registration (`https://`). Redirects away from this host are refused. |

Audio is sent to the recognition endpoint. The local vocabulary rules are **never** uploaded: correction is applied on the hub after recognition.

## Installation and enabling

Install from the Persona marketplace or a local package, then pick **豆包语音识别 / Doubao ASR** in the app's transcription settings. <!-- i18n-ignore --> From the hub CLI:

```sh
personad settings set assistant.dictation_transcription_mode hub --apply
personad settings set assistant.dictation_transcription_extension 'doubao-asr/doubaoasr' --apply
personad settings set assistant.meeting_transcription_extension 'doubao-asr/doubaoasr' --apply
```

To override the built-in client key (normally unnecessary):

```sh
personad extension secret doubao-asr app_key
```

## Local vocabulary and correction

The Doubao endpoint ignores hot-word fields, so the extension rewrites recognized text locally. Priority is:

1. Learned rules from `doubaoasr_learn`, stored in `<DataDir>/vocabulary.json` (atomic write, `0600`, at most 2000 entries).
2. The job-scoped `start.glossary` list from the hub; it is never persisted and jobs cannot see each other's lists.
3. The static `vocabulary` configuration array in the extension settings (at most 2000 lines).

Line syntax:

- `acme.billing_api` — canonical-only entry: whole-token normalization of recognized variants.
- `acme billing api=>acme.billing_api` or `acme billing api=acme.billing_api` — exact mapping (`=>` and a single `=`).
- Lines starting with `#` are comments.

Matching lowercases and folds punctuation/whitespace. English/Latin entries use word boundaries so `app` does not match inside `apple`; Chinese entries match as substrings. Rules are compiled longest-first and the replacement text is never rescanned. A corrupt `vocabulary.json` is ignored for recognition rather than failing the job.

## Audio handling

- WAV PCM16 and 32-bit float are decoded, downmixed and resampled linearly to 16 kHz mono.
- Raw PCM is assumed 16 kHz mono 16-bit little-endian; pass `format: "pcm"` when there is no RIFF header.
- `audio_base64` accepts standard or raw base64 and an optional `data:audio/...;base64,` prefix.
- Payloads are capped at about 100 MB; transcription has a 3-minute timeout.
- With the hub sandbox enabled, file paths are limited to sandbox-visible directories; use `audio_base64` for other files.

## Device registration and retries

On first run the extension registers a device and waits briefly for server-side propagation. If recognition returns code `40200001` (device not ready), it:

1. Retries the same cached device ID with backoff (1.5 s, 3 s, 5 s), replaying buffered audio;
2. Re-registers exactly once and retries with a shorter schedule;
3. Reports an upstream-unavailable error if propagation still has not completed.

Other upstream errors fail immediately. The device cache and learned vocabulary live in the extension data directory and are removed with the extension's data.

## Troubleshooting

- **"豆包设备注册后尚未生效（40200001）"**: the registration record is still propagating or the network cannot reach `log-klink.zijieapi.com`; retry after a few seconds. Repeated failure may mean the endpoint changed or is blocked on the network. <!-- i18n-ignore -->
- **"未配置 app_key"**: the built-in constant was removed; save a replacement in the optional `app_key` secret. <!-- i18n-ignore -->
- **`invalid_audio` / ffmpeg errors**: convert the file to 16 kHz mono WAV locally, pass raw PCM with `format: "pcm"`, or install `ffmpeg` on the hub.
- **Sandbox file access errors**: pass the audio as `audio_base64` or move it into a sandbox-visible path.
- **No text returned**: the private protocol may have changed; check the extension version and the upstream client version, and report the failure with the extension logs.

## Limitations

- No word-level timestamps, speakers or exact-time alignment; sentence boundaries are PCM window positions.
- The protocol is undocumented and may break with a client update.
- There is no official SLA, support channel or guarantee of continued availability.

## Development

```sh
go -C extensions/doubao-asr test .
gofmt -l extensions/doubao-asr
scripts/package.sh doubao-asr
```

Tests run against in-process fake HTTP/WebSocket servers; no real Doubao request is made. The icon is original artwork generated by `extensions/doubao-asr/tools/draw_icon.go`; Doubao and ByteDance names identify the public service and imply no affiliation.
