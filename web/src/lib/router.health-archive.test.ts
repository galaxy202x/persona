// @vitest-environment jsdom
// The permanent Core read-only Health archive route keeps a message link's ?at= (lib/health-archive.ts):
// both /health/... and /tracks/health/... always route to the permanent read-only archive after #41609.
import { describe, expect, it } from "vitest";
import "../modules";
import { parse, routePath } from "./router";

describe("a space chat opened at a message", () => {
  it("keeps ?at= through the permanent read-only Health archive route", () => {
    const r = parse("/tracks/health/c1", "?at=u1%230");
    expect(r).toEqual({ name: "track", slug: "health", sid: "c1", at: "u1#0" });
    expect(routePath(r)).toBe("/tracks/health/c1?at=u1%230");
    // the old /health alias is the same archive address
    expect(parse("/health/c1", "?at=u1%230")).toEqual(r);
    // the archive home takes no message target
    expect(parse("/tracks/health", "")).toEqual({ name: "track", slug: "health", fresh: true });
    expect(parse("/health", "")).toEqual({ name: "track", slug: "health", fresh: true });
  });
});
