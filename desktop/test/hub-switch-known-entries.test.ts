import assert from "node:assert/strict";
import test from "node:test";
import { applyKnownHubEntries, type HubHandoffEntry } from "../src/hub-switch.js";

test("removing a hub by primary address removes its alt address and blocks alt-address resurrection", () => {
  const primary = "https://center.example";
  const alt = "https://alt.example";
  const other = "https://other.example";
  const retained = new Map<string, { primary: string; alts: Set<string> }>([
    [`${primary}/`, { primary: `${primary}/`, alts: new Set([`${alt}/`]) }],
  ]);
  const removedCalls: string[] = [];
  const resolvePrimary = (address: string): string | undefined => {
    for (const entry of retained.values()) {
      if (entry.primary === address || entry.alts.has(address)) return entry.primary;
    }
    return undefined;
  };
  const onRemoved = (address: string) => {
    removedCalls.push(address);
    // Production main.ts forgets the retained view inside onRemoved, so resolvePrimary
    // can no longer see the alt -> primary mapping afterwards if it was only in retainedHub.
    for (const [key, entry] of retained) {
      if (entry.primary === address || entry.alts.has(address)) retained.delete(key);
    }
  };

  const hubLabels = new Map<string, string>([
    [alt, "Alt Label"],
    [other, "Other Hub"],
  ]);
  const entries: HubHandoffEntry[] = [
    { removed: primary, at: 200 },
    { url: alt, label: "Resurrected Alt", added: 100 },
    { url: other, label: "Other Updated", added: 150 },
  ];

  const recent = applyKnownHubEntries({
    entries,
    recentHubs: [alt, other],
    hubLabels,
    limit: 5,
    replacedInSetup: false,
    activeKey: other,
    resolvePrimary,
    isRetained: address => Boolean(resolvePrimary(address)),
    onRemoved,
  });

  assert.deepEqual(recent, [other], "removed hub's alt address must be evicted and not resurrected");
  assert.equal(hubLabels.has(alt), false, "removed hub's alt label must not be kept or re-added");
  assert.equal(hubLabels.get(other), "Other Updated");
  assert.deepEqual(removedCalls, [`${primary}/`]);
});

test("removing a hub by one alt address evicts primary and sibling alt addresses and suppresses removed activeKey", () => {
  const primary = "https://center.example";
  const alt1 = "https://alt-1.example";
  const alt2 = "https://alt-2.example";
  const resolvePrimary = (address: string): string | undefined => {
    if ([`${primary}/`, `${alt1}/`, `${alt2}/`].includes(address)) return `${primary}/`;
    return undefined;
  };

  const hubLabels = new Map<string, string>([
    [primary, "Center"],
    [alt1, "Alt 1"],
    [alt2, "Alt 2"],
  ]);
  const entries: HubHandoffEntry[] = [
    { removed: alt1, at: 300 },
    { url: alt2, label: "Sibling Alt", added: 100 },
    { url: primary, label: "Center Resurrect", added: 100 },
  ];

  const recent = applyKnownHubEntries({
    entries,
    recentHubs: [primary, alt2],
    hubLabels,
    limit: 5,
    replacedInSetup: false,
    activeKey: alt2,
    resolvePrimary,
    isRetained: () => false,
    onRemoved: () => {},
  });

  assert.deepEqual(recent, [], "removing via one alt must evict primary, sibling alts, and matching activeKey");
  assert.equal(hubLabels.size, 0, "all labels associated with the removed hub must be cleared");
});
