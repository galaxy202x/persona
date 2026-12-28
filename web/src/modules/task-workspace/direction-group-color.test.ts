import { describe, expect, it } from "vitest";
import type { AssistantInfo, Session } from "../../lib/types";
import {
  buildDirectionGroupMap,
  directionGroupCapsuleStyle,
  directionGroupDotStyle,
  directionGroupHueVar,
} from "./direction-group-color";

function conv(session_id: string, tags?: string[]): Session {
  return {
    machine_id: "hub",
    session_id,
    title: session_id,
    status: "idle",
    state: "idle",
    assistant: true,
    tags,
  } as Session;
}

function makeAssistant(overrides: Partial<AssistantInfo> = {}): AssistantInfo {
  return {
    machine_id: "hub",
    main: "main",
    conversation_groups_conditional: true,
    conversation_groups: [
      { tag: "planning", color: "blue" },
      { tag: "trip", color: "pink" },
      { tag: "ops", color: "green" },
    ],
    conversations: [
      conv("dir_plan", ["planning"]),
      conv("dir_both", ["trip", "planning"]),
      conv("dir_trip", ["trip"]),
      conv("dir_plain", ["loose-only"]),
      conv("dir_untagged"),
    ],
    ...overrides,
  } as AssistantInfo;
}

describe("direction-group-color", () => {
  it("maps directions to their first matching conversation_groups entry (matching groupConversations order)", () => {
    const map = buildDirectionGroupMap(makeAssistant());
    expect(map.get("dir_plan")).toEqual({ tag: "planning", color: "blue" });
    // Carries both "trip" and "planning"; "planning" comes first in conversation_groups.
    expect(map.get("dir_both")).toEqual({ tag: "planning", color: "blue" });
    expect(map.get("dir_trip")).toEqual({ tag: "trip", color: "pink" });
    expect(map.has("dir_plain")).toBe(false);
    expect(map.has("dir_untagged")).toBe(false);
  });

  it("falls back to conversation_tag_filters when conversation_groups is absent", () => {
    const assistant = makeAssistant({
      conversation_groups: undefined,
      conversation_tag_filters: ["alpha", "beta"],
      conversations: [conv("d1", ["alpha"]), conv("d2", ["beta"])],
    });
    const map = buildDirectionGroupMap(assistant);
    expect(map.get("d1")).toEqual({ tag: "alpha", color: "blue" });
    expect(map.get("d2")).toEqual({ tag: "beta", color: "green" });
  });

  it("applies optimistic GroupPreview groups and pending tags", () => {
    const assistant = makeAssistant();
    const map = buildDirectionGroupMap(assistant, undefined, {
      groups: [
        { tag: "planning", color: "purple" },
        { tag: "trip", color: "amber" },
      ],
      tags: new Map([
        ["dir_plain", ["trip"]],
        ["dir_plan", []],
      ]),
    });
    expect(map.has("dir_plan")).toBe(false);
    expect(map.get("dir_both")).toEqual({ tag: "planning", color: "purple" });
    expect(map.get("dir_plain")).toEqual({ tag: "trip", color: "amber" });
  });

  it("isolates group colors by manager so another assistant's colors never bleed across managers", () => {
    const assistant = makeAssistant({ manager: "mgr-a" });
    expect(buildDirectionGroupMap(assistant, "mgr-a").get("dir_plan")).toEqual({ tag: "planning", color: "blue" });
    expect(buildDirectionGroupMap(assistant, "mgr-b").size).toBe(0);
    expect(buildDirectionGroupMap(null, "mgr-a").size).toBe(0);
  });

  it("emits semantic --hue-* tokens and never hardcoded hex colors", () => {
    const dot = directionGroupDotStyle("teal");
    const capsule = directionGroupCapsuleStyle("amber");
    const hueVar = directionGroupHueVar("purple") as Record<string, string>;

    expect(dot.background).toBe("var(--hue-teal)");
    expect(capsule.background).toBe("color-mix(in srgb, var(--hue-amber) 18%, transparent)");
    expect(hueVar["--tw-group-hue"]).toBe("var(--hue-purple)");

    for (const val of [String(dot.background), String(capsule.background), hueVar["--tw-group-hue"]]) {
      expect(val).not.toMatch(/#[0-9a-f]{3,8}/i);
    }
  });
});
