import assert from "node:assert/strict";
import { test } from "node:test";
import { assistantSessionLookup } from "../src/lib/sessions-delta.ts";

const row = (session_id, machine_id) => ({ session_id, machine_id });

test("a shared id keeps the first compatible row, including a wildcard before an exact match", () => {
  const rows = [row("id", "a"), row("id", "b"), row("id", "b"), { session_id: "id" }, row("id", "c")];
  const lookup = assistantSessionLookup(rows);
  assert.equal(lookup(row("id", "b")), rows[1]);
  assert.equal(lookup(row("id", "c")), rows[3]);
  assert.equal(lookup(row("id", "d")), rows[3]);
  assert.equal(lookup({ session_id: "id" }), rows[0]);
  assert.equal(lookup(row("id", "")), rows[0]);
  assert.equal(lookup(row("other", "a")), undefined);
});

test("a small upsert stops at the first match without indexing the rest", () => {
  const first = row("id", "a");
  let reads = 0;
  const last = { get session_id() { reads++; return "last"; } };
  const lookup = assistantSessionLookup([first, row("id", "b"), row("id", ""), last]);
  assert.equal(lookup(first), first);
  assert.equal(reads, 0);
});

test("single upserts and full frames select the same objects as the original scan", () => {
  const machines = ["a", "b", "", "c", undefined, " "];
  const rows = Array.from({ length: 150 }, (_, i) => ({
    ...row(String(i % 17), machines[i % machines.length]), title: String(i), queued: [String(i)],
  }));
  for (const size of [0, 1, 4, 5, rows.length]) {
    const admitted = rows.slice(0, size);
    const lookup = assistantSessionLookup(admitted);
    for (const c of [...rows, row("0", "other"), row("missing", "a")]) {
      const expected = admitted.find((x) => x.session_id === c.session_id && (!x.machine_id || !c.machine_id || x.machine_id === c.machine_id));
      assert.equal(lookup(c), expected);
    }
  }
});

test("repeated lookups of one shared id take linear work even when no machine matches", () => {
  let reads = 0;
  const rows = Array.from({ length: 150 }, (_, i) => ({
    session_id: "id",
    get machine_id() { reads++; return String(i); },
  }));
  const lookup = assistantSessionLookup(rows);
  for (let i = 0; i < rows.length; i++) assert.equal(lookup(row("id", "other-" + i)), undefined);
  assert.ok(reads < 10 * rows.length);
});
