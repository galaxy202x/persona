// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { runFeedCacheSync } from "./feed-cache-sync";
import type { Item, ItemsPage } from "./types";

const item = (seq: number, role: Item["role"] = "assistant", patch: Partial<Item> = {}): Item =>
  ({ id: `item-${seq}`, seq, role, kind: "text", text: `Message ${seq}`, ...patch });

const latest: Item[] = [item(10, "user"), item(11)];

const reconcile = (page: ItemsPage, clearFloor: number | undefined = 0, seed: Item[] = latest, covered = 11, more = false) =>
  runFeedCacheSync(6, { history: "h1", covered }, page, clearFloor, seed, more);

describe("cached delta reconciliation verdict", () => {
  it("merges a contiguous growth page and keeps the delta's trusted top cursor", async () => {
    const verdict = await reconcile({ history: "h1", items: [item(12)], to_seq: 12, from_seq: 11 });
    expect(verdict).toMatchObject({ status: "merged" });
    const page = (verdict as { page: ItemsPage }).page;
    expect(page.items.map((row) => row.seq)).toEqual([10, 11, 12]);
    expect(page.to_seq).toBe(12);
  });

  it("leaves a line from before the cached tail to its own page while older ones are not loaded", async () => {
    const again = (): ItemsPage => ({ history: "h1", items: [item(4), item(11, "assistant", { text: "done" }), item(12)], to_seq: 13, from_seq: 11 });
    const partial = (await reconcile(again(), 0, latest, 11, true) as { page: ItemsPage }).page;
    expect(partial.items.map((row) => row.seq)).toEqual([10, 11, 12]);
    expect(partial.items[1].text).toBe("done");
    expect(partial).toMatchObject({ to_seq: 13, has_more: true });
    const whole = (await reconcile(again()) as { page: ItemsPage }).page;
    expect(whole.items.map((row) => row.seq)).toEqual([4, 10, 11, 12]);
  });

  it("accepts an empty no-op delta whose cursor equals the covered cursor", async () => {
    const verdict = await reconcile({ history: "h1", items: [], to_seq: 11, more_after: false });
    expect(verdict).toMatchObject({ status: "merged" });
    const page = (verdict as { page: ItemsPage }).page;
    expect(page.items.map((row) => row.seq)).toEqual([10, 11]);
    expect(page.to_seq).toBe(11);
  });

  it("flags a same-generation tail shrink as authoritative instead of preserving the high cursor", async () => {
    // The cached tail reached seq 11, but the same history now ends at seq 8 (a same-generation rewrite/truncation).
    const verdict = await reconcile({ history: "h1", items: [], to_seq: 8 });
    expect(verdict).toEqual({ status: "authoritative", reason: "shrink" });
  });

  it("flags an untrusted range that jumps past the covered cursor as authoritative", async () => {
    const verdict = await reconcile({ history: "h1", items: [item(14)], to_seq: 14, from_seq: 13 });
    expect(verdict).toEqual({ status: "authoritative", reason: "range" });
  });

  it("goes by the line the hub says it answers from: lines that are no messages count", async () => {
    // Lines 12 and 13 of the record are no messages.
    const verdict = await reconcile({ history: "h1", items: [item(14, "user"), item(15)], to_seq: 15, from_seq: 11 });
    expect(verdict).toMatchObject({ status: "merged", page: { to_seq: 15 } });
    expect((verdict as { page: ItemsPage }).page.items.map((row) => row.seq)).toEqual([10, 11, 14, 15]);
  });

  it("needs the very next line when the hub does not say, or its answer is cut short", async () => {
    const range = { status: "authoritative", reason: "range" };
    expect(await reconcile({ history: "h1", items: [item(14)], to_seq: 14 })).toEqual(range);
    expect(await reconcile({ history: "h1", items: [item(14)], to_seq: 14, from_seq: 11, more_after: true })).toEqual(range);
    expect(await reconcile({ history: "h1", items: [item(12)], to_seq: 12 })).toMatchObject({ status: "merged" });
    expect(await reconcile({ history: "h1", items: [item(12)], to_seq: 12, from_seq: 11, more_after: true })).toMatchObject({ status: "merged" });
  });

  it("flags a declared to_seq below an included item as an untrusted range", async () => {
    const verdict = await reconcile({ history: "h1", items: [item(12), item(13)], to_seq: 12 });
    expect(verdict).toEqual({ status: "authoritative", reason: "range" });
  });

  it("flags an impossible committed cursor above the page top as authoritative", async () => {
    const verdict = await reconcile({ history: "h1", items: [item(12)], to_seq: 12, committed_to_seq: 99 });
    expect(verdict).toEqual({ status: "authoritative", reason: "cursor" });
  });

  it("accepts a committed cursor at or below the page top", async () => {
    const verdict = await reconcile({ history: "h1", items: [item(12)], to_seq: 13, committed_to_seq: 12 });
    expect(verdict).toMatchObject({ status: "merged" });
  });

  it("flags a history rotation as authoritative with the history reason", async () => {
    const verdict = await reconcile({ history: "h2", items: [item(1)], to_seq: 1 });
    expect(verdict).toEqual({ status: "authoritative", reason: "history" });
  });

  it("flags an advanced clear floor as authoritative with the clear reason", async () => {
    const verdict = await reconcile({ history: "h1", items: [item(12)], to_seq: 12, clear_floor_seq: 5 }, 0);
    expect(verdict).toEqual({ status: "authoritative", reason: "clear" });
  });

  it("keeps a fallback page as null so the caller preserves its partial semantics", async () => {
    const verdict = await reconcile({ history: "h1", items: [item(12)], to_seq: 12, fallback: true });
    expect(verdict).toBeNull();
  });
});
