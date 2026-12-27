# Quick capture

Save a note or link at once, without starting a conversation. Captures are kept in this extension's own records.

## What it does

- Saves from its page and from the **Save a quick note** shortcut. A save is acknowledged only after it is stored, and
  sending the same operation again returns the first capture.
- Sorts each new capture with one model call: a short title, what to do with it, and which kinds of personal information
  it carries. A call that fails is tried again on a later round, five times at most; then the capture is left for the
  owner as "Needs review". A model that is paused or not set up does not count as a try.
- Files each sorted capture as one knowledge base document: the sorted title, the note and link as they were saved, a
  space hint if there was one, and the time of the capture. The capture then leaves the list.
- Sends one quiet notification for each sorted capture, which says so when the capture is already in the knowledge base.
  The notice is stored together with the sort result and carries a stable occurrence key, so a retry or a restart does
  not send it twice. It is given up on after five failed tries.
- Gives scheduled briefings how many captures wait, and those filed in the last 24 hours.

A capture that carries a kind of personal information, or that has not been sorted yet, is only ever counted outside the
owner's own list and documents: notifications and briefings never contain its title, text, link or track.

## Filing

- **One document per capture.** The document's ID is made from the capture's ID, and the write only ever creates. When a
  reply is lost, the next try finds the document there and marks the capture as filed. It does not write again, so what
  the owner changed in the document stays, and a document deleted after its capture was filed does not come back.
- **Sensitive captures.** A capture with any kind of personal information becomes a document marked sensitive. With exactly
  one kind, the document also gets it as its category. With several it gets none, because a reader allowed one of them
  must not see the others.
- **When a write fails.** It is tried again on a later round, five times at most; then the capture stays in the list as
  "Sorted". A knowledge base that is away, read-only or switched off, or a missing permission, does not count as a try.
- **Notifications do not wait for it.** A capture that could not be filed in the round that sorted it is announced as
  sorted, and is not announced again when it is filed later.
- A capture that could not be sorted is never filed.

## Permissions

| Permission | Why |
| --- | --- |
| `storage.records` | Keep the captures and their indexes. |
| `models` | Sort captures with the model the owner picks for this extension. The extension never sees a key. |
| `notify` | Tell the owner that a capture was sorted. |
| `kb.write` | Write each sorted capture as this extension's own knowledge base document. It gives no access to read the knowledge base. |
| `routine_facts` | Add the counts and the captures that may be named to scheduled briefings. |

`models`, `notify` and `routine_facts` are new in 0.2.0, `kb.write` in 0.3.0. Persona asks the owner before an upgrade that adds permissions
and does not install it by itself. Each one is optional at run time: without it, saving works and that step is skipped.
Without `kb.write`, sorted captures stay in the list; those are filed too once the owner agrees.

## The built-in quick capture

The built-in module still receives what the apps, the watch and Siri send. This extension asks for no permission that
reads those captures and works only on the ones saved to it, so the two never handle the same capture. Installing it does
not switch the apps over. Files that the built-in module already wrote to space folders stay where they are.
