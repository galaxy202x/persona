# Choose a message format and trigger

## Markdown rich text sending

Use Markdown for lists, code blocks or labeled links. A bare URL or a name with
underscores can stay plain text. See [how formatting falls back](../../extensions/larkx/README.md#send-markdown-rich-text)
if the recipient sees an unformatted message.

## Pictures and files

A picture or file must be available on the computer running the hub. Text, a picture and
a file arrive as separate messages in that order. Check [attachment requirements](../../extensions/larkx/README.md#send-pictures-and-files)
before retrying a partial send.

In an `/agent` turn whose final answer is auto-posted back to the source chat, send a
picture or file with `larkx_send`/`larkx_send_dm` using only `image` or `file` and an empty
`text`; the written answer belongs in the final reply. The hub lets that textless media
call through its same-source duplicate guard and backfills the source message as `reply_to`
so the media lands in the same topic. A call that also carries text is refused with the
correct instruction. Guest/visitor turns (non-owner triggers) stay refused even for media;
the assistant-layer guest allowlist is the primary boundary and the guard is defense in
depth. This does not cover images embedded in the final answer itself: the larkx channel does
not declare `images_out`, and the local-image answer path is private-chat only.

## Command hooks

A configured command in your own new message can send the command to an external service
instead of the assistant. Review the destination before including private information.
[Trusted senders](../../extensions/larkx/README.md#trusted-sender-rules-080) cannot trigger your own command hooks.

For receivers, the [JSON payload](../../extensions/larkx/src/larkx_persona/connector.py) includes the
command, text and message details. It can include a quoted message and recent context.
Verify `X-Larkx-Signature` when a shared secret is configured and deduplicate by `delivery_id`.
Ordinary delivery can retry up to three times after a connection failure, timeout, HTTP 429 or 5xx.
A target configured to [reply to the command](../../extensions/larkx/src/larkx_persona/hooks.py) gets one attempt.
