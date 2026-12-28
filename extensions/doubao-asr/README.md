# Doubao ASR (`doubao-asr`)

[简体中文](README.zh-CN.md) · [Extension development](../../docs/development.md) · [Installation](../../docs/installation.md)

A `transcription` provider for Persona built on the **non-official private voice interface used by the Doubao IME Android client**. It supplies the standard Persona Transcription Protocol for dictation, meeting and audio-file transcription, plus assistant tools for file transcription and local term correction.

> [!WARNING]
> **Compliance and stability notice**
> - This extension is an unofficial, reverse-engineered integration with the Doubao IME Android client's private speech endpoint. It is **not** an official Doubao/ByteDance cooperation and ByteDance gives no stability promise; the endpoint may change, rate-limit or stop working at any time.
> - It is provided for **personal learning and local self-use only**. You are responsible for complying with the applicable terms of service and law in your jurisdiction.
> - Audio is sent to Doubao service hosts (`frontier-audio-ime-ws.doubao.com`); device registration goes to `log-klink.zijieapi.com`.
> - The extension embeds a fixed **client identifier** (`app_key`) that is the same in every version-matched Android client. It is a public client-side constant, **not** an account, device or personal secret. The per-device ID is registered and issued by the server at first run. If the upstream client rotates the fixed value, override it with the optional `app_key` secret.

## Extension points

| Point | Contribution | Behavior |
| --- | --- | --- |
| `transcription` | `doubaoasr` | Live and replay jobs over the hub transcription WebSocket (`GET /transcription/doubaoasr/ws`), with interim text; `GET /transcription/doubaoasr/info` reports readiness. Up to two concurrent jobs. |
| `mcp_tools` | `doubaoasr_transcribe` | Transcribe a local audio file path or base64 audio (16 kHz mono PCM/WAV; `ffmpeg` is used when present for m4a/mp3/ogg and similar containers). |
| `mcp_tools` | `doubaoasr_learn` | Write a local, deterministic term-correction rule to the extension data directory; rules apply to later transcripts and are never sent to Doubao. |
| `assistant` | `doubao-asr` | Instructions for when and how to call the transcription and learning tools. |

## Setup

1. Install the extension from the public market or a local package (see [installation](../../docs/installation.md)).
2. The optional **App Key** secret normally stays empty: the built-in fixed client identifier makes a fresh install work without manual configuration. Fill it only if the upstream client value changes and you have a replacement.
3. In the Persona app, choose **Doubao ASR (豆包语音识别)** as the transcription provider in recording/dictation settings, or set the extension via the hub CLI:

   ```sh
   personad settings set assistant.meeting_transcription_extension 'doubao-asr/doubaoasr' --apply
   personad settings set assistant.dictation_transcription_extension 'doubao-asr/doubaoasr' --apply
   ```

The extension contributes a standard `transcription` provider and needs no `speech.provide` hub scope: it only talks to the two declared network hosts. It requires Extension Protocol 1; the manifest declares Hub build `>=202612141557`.

## Local vocabulary and correction

Doubao's server does not support hot words. The extension post-processes recognized text locally, in this priority order:

1. Rules learned through `doubaoasr_learn` (`<DataDir>/vocabulary.json`, written atomically with mode `0600`);
2. The job-scoped `start.glossary` list sent by the hub (never persisted, isolated per concurrent job);
3. The static `vocabulary` setting in the extension configuration.

Each line is either a canonical word for whole-token normalization (for example `acme.billing_api`) or an exact mapping (`recognized=>canonical`, a single `=` is accepted); `#` starts a comment. English entries match on word boundaries; Chinese entries match as substrings.

## Audio support

- WAV with 16-bit PCM or 32-bit float (downmixed and resampled to 16 kHz mono), raw 16 kHz mono PCM16, or base64 audio.
- When `ffmpeg` is available on the hub machine, common compressed containers (m4a, mp3, ogg, …) are converted first.
- With the hub sandbox enabled, the file tool can only read sandbox-visible paths; pass `audio_base64` for files outside the visible area.

## Known limitations

- No word-level timestamps or speaker diarization; sentence times are PCM window positions.
- The first device registration is cached in `<DataDir>/doubao-device.json` (`0600`). A new device ID can take a few seconds to propagate; the extension retries the same ID with backoff and re-registers once before giving up.
- The private protocol is undocumented and can break without notice; failures are reported as errors rather than falling back to another provider.

## Development

```sh
go -C extensions/doubao-asr test .
gofmt -l extensions/doubao-asr
```

The tests use fake HTTP/WebSocket endpoints and never contact Doubao. The extension is packaged with the repository script:

```sh
scripts/package.sh doubao-asr
```

## License

The extension code is provided under the [MIT License](assets/LICENSE). The icon is original artwork by this extension's contributors; the same file contains the full icon attribution.
