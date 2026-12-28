# Telegram Bot

[Extension development](../../docs/development.md) · [Documentation](../../docs/extensions/telegram-bot.md)

A personal Telegram Bot API channel for Persona. Create your own bot with `@BotFather`, enter the bot token (and an optional HTTP/HTTPS proxy) in **Settings → Connectors → Telegram 机器人**, and send the 6-digit pairing code to your bot in a private Telegram chat.

- **Owner-only private DM**: Only the single bound Telegram user's private chat reaches Persona's main chat; groups are ignored and other senders receive a rate-limited notice.
- **Rich round-trip**: Text, quoted replies, photos (`<= 5 MiB`), files (`<= 10 MiB`), typing indicators, proactive pushes, and chunked plain-text replies (`4,000` characters).
- **Independent Go binary**: Uses the official Go extension SDK and standard library only (`api.telegram.org`), with credentials stored encrypted in the hub's connector secrets.

## Buttons

Questions, approvals and plans are answered with inline buttons (`asks: buttons`). The buttons are drawn under the question, a choice needing confirmation asks for a second tap, and the buttons are replaced with the result once the question ends. The bot subscribes to `callback_query` updates and reports each tap with `channel.press`.

**What buttons cannot approve.** Telegram is a chat app, so the hub only offers buttons for cards it allows a channel to approve. For a payment, an irreversible decision, an action that needs the owner in person, a secret or form, an extension page, or an owner-only batch, the hub sends the question as text and says it must be handled in the Persona app; a typed `allow` cannot settle that card in this button channel.

Persona servers older than 202612280452 (Persona 0.28.0) send no questions to a channel declaring `buttons`. The button path has been exercised only against the bot's test fake, not a real Telegram bot.

## Development

```sh
go -C extensions/telegram-bot test -race ./...
scripts/package.sh telegram-bot
```
