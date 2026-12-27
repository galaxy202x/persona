import assert from "node:assert/strict";
import test from "node:test";
import { notificationRoute } from "../src/contract.cjs";
import { deriveHubLabel, formatHubPrefix, MultiHubShellAggregator } from "../src/multi-hub.js";
import { parseHubAddress } from "../src/urls.js";
import { seeded } from "./seeded.js";

test("labels use canonical handoff addresses, distinguish paths and bound idempotent prefixes", () => {
  const root = parseHubAddress("https://hub.example/");
  const sub = parseHubAddress("https://hub.example/sub/");
  assert.equal(deriveHubLabel(sub, new Map([["https://hub.example/sub", "Work"]])), "Work");
  assert.equal(deriveHubLabel(sub, new Map(), [root, sub]), "hub.example/sub");
  assert.equal(deriveHubLabel(sub, new Map(), [sub]), "hub.example");
  assert.equal(formatHubPrefix(undefined, "unchanged", 3), "unchanged");
  assert.equal(formatHubPrefix("Work", "[Work] Task", 9), "[Work] Ta");
  assert.equal(formatHubPrefix("Work", "😀", 8), "[Work] ");
});

test("labels prefer the saved primary address while a Hub uses an alternate", () => {
  const alternate = parseHubAddress("https://alternate.example/sub/");
  const labels = new Map([
    ["https://primary.example", "Primary Hub"],
    ["https://alternate.example/sub", "Alternate Hub"],
  ]);
  assert.equal(deriveHubLabel(alternate, labels, [alternate], "https://primary.example/"), "Primary Hub");
  assert.equal(deriveHubLabel(alternate, labels, [alternate], "https://unknown.example/"), "Alternate Hub");
});

test("badge snapshots normalize Hub keys and omit zero or removed entries", () => {
  const shell = new MultiHubShellAggregator();
  shell.setHubLabel("https://one.example/base///", "One");
  shell.setHubLabel("https://two.example", "Two");
  shell.setBadge("https://one.example/base///", 1_500_000);
  shell.setBadge("https://two.example", 0);
  assert.deepEqual(shell.badgeSnapshot(), { "https://one.example/base": 1_000_000 });
  shell.removeHub("https://one.example/base///");
  assert.deepEqual(shell.badgeSnapshot(), {});
});

test("island ranks by urgency and foreground and maps collisions around existing query parameters", () => {
  const shell = new MultiHubShellAggregator(({ needsYou, working, unread }) => `${needsYou} need you, ${working} working, ${unread} unread`);
  const row = (title: string, route: string, state = "needs_you") => ({ title, route, state });
  shell.setHubLabel("a", "Alpha");
  shell.setForeground("a");
  shell.setIsland("a", { needsYou: 999_999, summary: "Original", rows: [row("A", "/inbox?x=1"), row("Reserved", "/inbox?x=1&_persona_hub=0", "unread")] });
  assert.equal(shell.islandSnapshot().summary, "Original");
  assert.equal(shell.islandSnapshot().rows[0]?.route, "/inbox?x=1");
  shell.setHubLabel("b", "Beta");
  shell.setForeground("b");
  shell.setIsland("b", { needsYou: 4, working: 10, unread: 11, summary: "Beta only", rows: [row("B", "/inbox?x=1"), ...Array.from({ length: 4 }, (_, n) => row(`B${n}`, `/b${n}`, "working"))] });
  const snapshot = shell.islandSnapshot();
  assert.deepEqual([snapshot.needsYou, snapshot.working, snapshot.unread], [1_000_000, 10, 11]);
  assert.equal(snapshot.summary, "1000000 need you, 10 working, 11 unread");
  assert.deepEqual(snapshot.rows.map(r => r.title), ["[Beta] B", "[Alpha] A", "[Beta] B0", "[Beta] B1", "[Beta] B2"]);
  const [b, a] = snapshot.rows;
  assert.ok(a && b);
  assert.notEqual(a.route, b.route);
  assert.equal(notificationRoute(b.route), b.route);
  assert.deepEqual(shell.resolveIslandRoute(a.route), { hubKey: "a", route: "/inbox?x=1" });
  assert.deepEqual(shell.resolveIslandRoute(b.route), { hubKey: "b", route: "/inbox?x=1" });
  shell.removeHub("b");
  assert.equal(shell.resolveIslandRoute(b.route), undefined);
  assert.equal(shell.islandSnapshot().rows[0]?.route, "/inbox?x=1");
  assert.equal(shell.islandSnapshot().summary, "Original");
});

const offered = { call: true, meeting: true };
const ring = { id: "same", title: "Incoming", body: "", answer: "Answer", decline: "Decline" };
test("seeded shell transitions preserve counts, live owners, display identity and arrival order", () => {
  for (let seed = 1; seed <= 200; seed++) {
    const next = seeded(seed);
    const shell = new MultiHubShellAggregator();
    const hubs = new Map<string, { badge: number; count: number; call: number; recording: number; ring: number }>();
    let foreground: string | undefined;
    for (let step = 1; step <= 40; step++) {
      const key = String(next(3));
      const model = hubs.get(key);
      const value = next(2) ? step : 0;
      switch (next(8)) {
        case 0:
          shell.setHubLabel(key, key);
          if (!model) hubs.set(key, { badge: 0, count: 0, call: 0, recording: 0, ring: 0 });
          break;
        case 1:
          shell.removeHub(key);
          hubs.delete(key);
          if (foreground === key) foreground = undefined;
          break;
        case 2:
          shell.setForeground(key);
          foreground = model ? key : undefined;
          break;
        case 3:
          shell.setBadge(key, value * 100_000);
          if (model) model.badge = Math.min(1_000_000, value * 100_000);
          break;
        case 4:
          shell.resetBadge(key);
          if (model) model.badge = 0;
          break;
        case 5:
          shell.setIsland(key, { needsYou: value, unread: value, working: value, rows: value ? [{ title: key, state: "needs_you", route: "/inbox" }] : [] });
          if (model) model.count = value;
          break;
        case 6: {
          const record = next(2) ? step : 0;
          shell.setLive(key, { offers: offered, call: value ? { name: String(value) } : undefined, recording: record ? { name: String(record) } : undefined });
          if (model) { model.call = value; model.recording = record; }
          break;
        }
        case 7:
          shell.setRings(key, value ? [ring] : []);
          if (model) model.ring = value ? model.ring || value : 0;
          break;
      }
      const msg = `seed ${seed}, step ${step}`;
      const entries = [...hubs];
      const current = foreground === undefined ? undefined : hubs.get(foreground);
      const cap = (sum: number) => Math.min(1_000_000, sum);
      assert.equal(shell.totalBadge(), cap(entries.reduce((sum, [, h]) => sum + h.badge, 0)), msg);
      assert.deepEqual(shell.badgeSnapshot(), Object.fromEntries(entries.filter(([, h]) => h.badge > 0).map(([k, h]) => [k.replace(/\/+$/, ""), h.badge])), msg);
      const island = shell.islandSnapshot();
      const total = entries.reduce((sum, [, h]) => sum + h.count, 0);
      assert.deepEqual([island.needsYou, island.working, island.unread], [total, total, total], msg);
      const rowOwners = entries.filter(([, h]) => h.count).map(([k]) => k);
      if (foreground !== undefined && rowOwners.includes(foreground)) {
        rowOwners.splice(rowOwners.indexOf(foreground), 1);
        rowOwners.unshift(foreground);
      }
      assert.equal(new Set(island.rows.map(row => row.route)).size, island.rows.length, msg);
      assert.deepEqual(island.rows.map(row => shell.resolveIslandRoute(row.route)), rowOwners.map(hubKey => ({ hubKey, route: "/inbox" })), msg);
      const owner = (field: "call" | "recording") => current?.[field] ? foreground :
        entries.reduce<[string | undefined, number]>((winner, [k, h]) => h[field] > winner[1] ? [k, h[field]] : winner, [undefined, 0])[0];
      const callOwner = owner("call"), recordingOwner = owner("recording");
      assert.equal(shell.liveSnapshot().callOwnerKey, callOwner, msg);
      assert.equal(shell.liveSnapshot().recordingOwnerKey, recordingOwner, msg);
      for (const action of ["mute", "unmute", "hang-up"] as const) assert.equal(shell.liveActionTarget(action), callOwner, msg);
      for (const action of ["pause-recording", "resume-recording", "stop-recording"] as const) assert.equal(shell.liveActionTarget(action), recordingOwner, msg);
      assert.equal(shell.liveActionTarget("call"), foreground, msg);
      assert.equal(shell.liveActionTarget("start-meeting"), foreground, msg);
      const ringOwners = entries.filter(([, h]) => h.ring).sort((a, b) => a[1].ring - b[1].ring).map(([k]) => k);
      const rings = shell.ringsSnapshot();
      assert.equal(new Set(rings.map(r => r.id)).size, rings.length, msg);
      assert.ok(rings.every(r => /^[A-Za-z0-9_-]{1,100}$/.test(r.id)), msg);
      assert.deepEqual(rings.map(r => shell.resolveRingTarget(r.id)), ringOwners.map(hubKey => ({ hubKey, ringId: ring.id })), msg);
      assert.equal(shell.liveActionTarget("open"), ringOwners.at(-1) ?? callOwner ?? recordingOwner ?? foreground, msg);
      assert.equal(shell.liveActionTarget("open", "ring"), ringOwners.at(-1), msg);
      assert.equal(shell.liveActionTarget("open", "call"), callOwner, msg);
      assert.equal(shell.liveActionTarget("open", "recording"), recordingOwner, msg);
    }
  }
});
