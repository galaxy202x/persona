import { expect, test } from "vitest";
import { managerBadges, personaConversationCards } from "./manager-attention";
import type { ManagerList } from "./managers";
import type { Interaction, Session } from "./types";

test("adds Persona conversation cards and Inbox attention to canonical Agent counts", () => {
  const roster: ManagerList = {
    default: "personal",
    managers: [
      { id: "personal", name: "Personal", online: true },
      { id: "work", name: "Work", online: true, inbox_needs_you: 3 },
    ],
  };
  const sessions = [
    { manager: "work", machine_id: "computer", session_id: "conversation", assistant: true } as Session,
  ];
  const cards = [
    { id: "first", manager: "work", machine_id: "computer", session_id: "conversation" } as Interaction,
    { id: "second", manager: "work", machine_id: "computer", session_id: "conversation" } as Interaction,
    { id: "agent-card", manager: "work", machine_id: "computer", session_id: "agent" } as Interaction,
  ];
  const mutes = { spaces: [], sessions: [] };
  expect(personaConversationCards(roster, sessions, cards, mutes)).toEqual({ work: 1 });
  expect(managerBadges(roster, sessions, cards, mutes, (id) => id === "work" ? 2 : 0)).toEqual({
    personal: 0,
    work: 6,
  });
});
