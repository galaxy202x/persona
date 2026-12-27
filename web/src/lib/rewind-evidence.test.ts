// What a rewind's evidence says about a card once it was cut to its bound. The rule is written twice on the web: for chats
// (feed.ts) and for the shared cases (chat-timeline-u7.ts). Both are asked about every kind of card here.
import { expect, it } from "vitest";
import { u7RewindVerdict, type U7FeedCard } from "./chat-timeline-u7";
import { feedCardBranchRewindVerdict, type FeedItem } from "./feed";

// Question 1 is on the page, 2 was taken back; nothing is known of 9.
const NAMES = [undefined, "u1", "u2", "u9"], CUT = [undefined, "removedItemIdsTruncated", "removedTurnIdsTruncated", "retiredCardIdsTruncated"];

function verdict(after_item_id: string | undefined, turn_id: string | undefined, cut: string | undefined, earlierHistoryPending: boolean) {
  const card = { id: "card", kind: "task", causal_seq: 5, causal_epoch: 1, ...(after_item_id && { after_item_id }), ...(turn_id && { turn_id }) };
  const sets = { toTurn: 1, anchorCausalSeqs: new Map([["u1", 1], ["u2", 2]]), removedItemIds: new Set(["u2"]), removedTurnIds: new Set(["u2"]), retiredCardIds: new Set<string>(),
    survivingTurnIds: new Set(["u1"]), earlierHistoryPending, ...(cut && { [cut]: true }) };
  const chats = feedCardBranchRewindVerdict({ ...card, conversation: "c", at: "2026-11-01T08:00:00Z" } as FeedItem, { ...sets, visibleItemIds: new Set(["u1"]), rewriteEpoch: 1 });
  expect(u7RewindVerdict(card as unknown as U7FeedCard, { ...sets, visibleItemIds: ["u1"], replacementCards: [] })).toBe(chats);
  return chats;
}

const each = CUT.flatMap((cut) => [true, false].map((pending) => ({ cut, pending })));

it.each(each)("keeps a card that names neither a row nor a turn (cut: $cut, older messages left: $pending)", ({ cut, pending }) => {
  expect(verdict(undefined, undefined, cut, pending)).toBe("keep");
});

it.each(each)("does not show a card of a turn it knows nothing of once evidence was cut (cut: $cut, older messages left: $pending)", ({ cut, pending }) => {
  expect(verdict(undefined, "u9", cut, pending)).toBe(!cut ? "keep" : pending ? "defer" : "retire");
  expect(verdict(undefined, "u1", cut, pending)).toBe("keep");
  expect(verdict(undefined, "u2", cut, pending)).toBe("retire");
});

it.each(each)("says the same in both places for every card (cut: $cut, older messages left: $pending)", ({ cut, pending }) => {
  for (const row of NAMES) for (const turn of NAMES) verdict(row, turn, cut, pending);
});
