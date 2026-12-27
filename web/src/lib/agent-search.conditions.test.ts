import { describe, expect, it } from "vitest";
import { conditionValues, dropConditions, toggleCondition } from "./agent-search";

describe("search condition aliases", () => {
  it("reads pin as the canonical pinned value", () => {
    expect(conditionValues("is:pin", "is")).toEqual(["pinned"]);
  });

  it.each([
    ["is:pin", "is", "pinned", false],
    ["host:box", "machine", "box", false],
    ["repo:/work", "project", "/work", false],
    ["status:working", "state", "working", false],
    ["after:7d", "since", "7d", true],
  ])("toggles %s off instead of duplicating its canonical operator", (query, key, value, only) => {
    expect(toggleCondition(query, key, value, only)).toBe("");
  });

  it("drops every key alias without removing other operators", () => {
    expect(dropConditions("repo:/work status:working after:7d", "project")).toBe("status:working after:7d");
    expect(dropConditions("host:box after:7d", "since")).toBe("host:box");
  });

  it("recognizes is:<state>, since window aliases, and is:error aliases matching parseSearchQuery", () => {
    expect(conditionValues("is:working", "state")).toEqual(["working"]);
    expect(conditionValues("is:working", "is")).toEqual([]);
    expect(toggleCondition("is:working", "state", "working")).toBe("");
    expect(dropConditions("is:working machine:box", "state")).toBe("machine:box");

    expect(conditionValues("after:1w", "since")).toEqual(["7d"]);
    expect(conditionValues("since:1d", "since")).toEqual(["24h"]);
    expect(conditionValues("updated:1m", "since")).toEqual(["30d"]);
    expect(toggleCondition("after:1w", "since", "7d", true)).toBe("");
    expect(toggleCondition("after:1w", "since", "24h", true)).toBe("since:24h");

    expect(conditionValues("is:errors", "is")).toEqual(["error"]);
    expect(conditionValues("is:failed", "is")).toEqual(["error"]);
    expect(conditionValues("is:blocked", "is")).toEqual(["error"]);
    expect(toggleCondition("is:errors", "is", "error")).toBe("");
    expect(toggleCondition("is:failed", "is", "error")).toBe("");
  });

  it("does not treat unrecognized state/since/is colon tokens as filter conditions", () => {
    expect(conditionValues("status:pending after:meeting is:unknown", "state")).toEqual([]);
    expect(conditionValues("status:pending after:meeting is:unknown", "since")).toEqual([]);
    expect(conditionValues("status:pending after:meeting is:unknown", "is")).toEqual([]);
    expect(dropConditions("status:pending state:working", "state")).toBe("status:pending");
    expect(toggleCondition("after:meeting", "since", "7d", true)).toBe("after:meeting since:7d");
  });
});
