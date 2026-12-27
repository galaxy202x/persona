import type { Page } from "@playwright/test";
import type { Item } from "../../src/lib/types";
import { AT, MACHINE, MAIN_ID, expect, test, type OpenAppFn } from "./fixtures/mock-hub";

// The main chat is opened again after it went on elsewhere. It starts from what this browser saved: the last turns at
// once, the older ones a moment later. The hub answers with the newest two turns. Whatever comes in first, no turn in
// between may be left out.

type Row = Item & { ts: string };
/** Turns of two messages. Each starts with a line of the record that is no message, as real ones do. */
const turns = (count: number) => Array.from({ length: count * 2 }, (_, index): Row => {
  const turn = (index >> 1) + 1, mine = index % 2 === 0;
  return { id: `${mine ? "u" : "a"}${turn}#0`, seq: index + turn + 1, role: mine ? "user" : "assistant", kind: "text", text: mine ? `Question ${turn}:` : `Answer ${turn}. ${"It explains the step in a few plain sentences. ".repeat(40)}`, ts: new Date(Date.parse(AT) + index * 30_000).toISOString() };
});

/** Opens a chat of eight turns, reads up to its start, and leaves it. `starts`: the hub says from which line on it
 *  answers what is new; an older one does not. */
async function openAndLeave(page: Page, openApp: OpenAppFn, starts = true) {
  const hub = { all: turns(8), offline: false };
  let send: ((message: Record<string, unknown>) => void) | undefined;
  await openApp({
    path: `/persona/${MAIN_ID}`, viewport: { width: 1000, height: 760 },
    onSocketMessage: (_, reply) => { send = reply; },
    api: ({ path, search }) => {
      const query = new URLSearchParams(search);
      if (path !== `/sessions/${MACHINE.id}/${MAIN_ID}/items` || query.get("user_inputs") === "1") return undefined;
      const after = query.get("after_seq"), tail = hub.all.at(-1)!.seq;
      if (hub.offline) {
        test.info().annotations.push({ type: "expected-http-502", description: new URL(`/api/v1${path}${search}`, page.url()).href });
        return { status: 502, body: { error: "hub_unreachable" } };
      }
      if (after) return { body: { items: hub.all.filter((item) => item.seq > Number(after)), history: "one", from_seq: starts ? Number(after) : undefined, to_seq: tail, has_more: false } };
      const before = Number(query.get("before_seq") ?? Infinity), range = hub.all.filter((item) => item.seq < before);
      const first = range.filter((item) => item.role === "user").at(-2)?.seq ?? 1, shown = range.filter((item) => item.seq >= first);
      return { body: { items: shown, history: "one", to_seq: Number.isFinite(before) ? shown.at(-1)?.seq ?? 0 : tail, has_more: shown.length < range.length } };
    },
  });
  await expect(page.locator("[data-chat-scroll]")).toContainText("Answer 8.");
  await expect.poll(async () => (await shown(page))[0]).toBe(1);
  await page.waitForTimeout(3000); // the chat is saved
  const url = page.url();
  await page.goto("about:blank");
  return { hub, back: (query = "") => page.goto(url + query), say: (row: Row) => {
    const last = hub.all.at(-1)!;
    hub.all = [...hub.all, row];
    send!({ type: "items", machine_id: MACHINE.id, session_id: MAIN_ID, history: "one", from_seq: last.seq, to_seq: row.seq, items: [row] });
  } };
}

/** The turns on the page, after going up as far as it takes. */
const shown = (page: Page) => page.evaluate(async () => {
  const view = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
  for (let step = 0; step < 6; step++) {
    view.dispatchEvent(new WheelEvent("wheel", { deltaY: -400, bubbles: true }));
    view.scrollTop = 0;
    await new Promise((resolve) => setTimeout(resolve, 150));
  }
  return [...view.querySelectorAll("[data-user-bubble]")].map((bubble) => Number(/Question (\d+)/.exec(bubble.textContent ?? "")?.[1]));
});
const all = (count: number) => Array.from({ length: count }, (_, index) => index + 1);

for (const starts of [true, false]) for (const more of [2, 3, 6]) test(`${more} turns later every turn is there${starts ? "" : ", from an older hub"}`, async ({ page, openApp }) => {
  const { hub, back } = await openAndLeave(page, openApp, starts);
  hub.all = turns(8 + more);
  await back();
  await expect(page.locator("[data-chat-scroll]")).toContainText(`Answer ${8 + more}.`);
  await expect.poll(() => shown(page)).toEqual(all(8 + more));
});

test("what is saved after coming back has every turn as well", async ({ page, openApp }) => {
  const { hub, back, say } = await openAndLeave(page, openApp);
  hub.all = turns(14);
  await back();
  await expect(page.locator("[data-chat-scroll]")).toContainText("Answer 14.");
  await shown(page);
  say(turns(15).at(-2)!);
  await expect(page.locator("[data-chat-scroll]")).toContainText("Question 15:");
  await page.waitForTimeout(6000); // the chat is saved
  await page.reload();
  await expect(page.locator("[data-chat-scroll]")).toContainText("Question 15:");
  await expect.poll(() => shown(page)).toEqual(all(15));
});

// The next ones ask an older hub, whose newest page leaves turns 9 to 12 to be loaded.
const between = async (page: Page, openApp: OpenAppFn) => {
  const chat = await openAndLeave(page, openApp, false);
  chat.hub.all = turns(14);
  return chat;
};
const question = (page: Page, turn: number) => page.locator("[data-user-bubble]").filter({ hasText: `Question ${turn}:` });

test("a link to a turn between the saved ones and the newest page", async ({ page, openApp }) => {
  const { back } = await between(page, openApp);
  await back(`?at=${encodeURIComponent("u10#0")}`);
  await expect(question(page, 10)).toBeInViewport();
});

test("searching for a turn between the saved ones and the newest page", async ({ page, openApp }) => {
  const { back } = await between(page, openApp);
  await back();
  await expect(page.locator("[data-chat-scroll]")).toContainText("Answer 14.");
  await page.locator("header").getByRole("button", { name: /more/i }).last().click();
  await page.getByRole("menuitem", { name: "Search in chat" }).click();
  await page.locator("[data-chat-search] input").fill("Question 10:");
  const hit = page.locator("[data-search-result]").filter({ hasText: "Question 10:" });
  const load = page.getByRole("button", { name: "Load earlier and keep searching" });
  await expect(hit.or(load)).toBeVisible();
  if (await load.isVisible()) await load.click();
  await hit.click();
  await expect(question(page, 10)).toBeInViewport();
});

test("what is being read stays while the turns between are loaded above it", async ({ page, openApp }) => {
  const { hub, back } = await between(page, openApp);
  hub.all = turns(30); // enough of them for a window of rows to take over on the way
  let land = () => {};
  await page.route("**/items?**before_seq=**", async (route) => { await new Promise<void>((resolve) => { land = resolve; }); await route.fallback(); });
  await back();
  await expect(page.locator("[data-chat-scroll]")).toContainText("Answer 30.");
  const place = (turn: number) => question(page, turn).evaluate((row) => row.getBoundingClientRect().top);
  for (let turn = 29; turn > 3; turn -= 2) {
    await question(page, turn).evaluate((row) => { // the first row of what is loaded, a little under the top
      const view = row.closest("[data-chat-scroll]")!;
      view.dispatchEvent(new WheelEvent("wheel", { deltaY: -200, bubbles: true }));
      view.scrollTop += row.getBoundingClientRect().top - view.getBoundingClientRect().top - 100;
    });
    await page.waitForTimeout(300); // the page heard of it, and wants the page before
    const before = await place(turn);
    land();
    await expect(question(page, turn - 2)).toBeAttached();
    await page.waitForTimeout(300); // its rows are measured
    expect(Math.abs(await place(turn) - before)).toBeLessThanOrEqual(2);
  }
  await expect(page.locator("[data-virtual-transcript]")).toHaveCount(1);
});

test("going to the top before the hub has answered", async ({ page, openApp }) => {
  const { back } = await openAndLeave(page, openApp);
  await page.goto("/app-icon-64.png");
  expect(await breakSavedCopy(page)).toBe(10); // so only the last two turns come from it
  let answer = () => {};
  const held = new Promise<void>((resolve) => { answer = resolve; });
  await page.route("**/items?**after_seq=**", async (route) => { await held; await route.fallback(); });
  await back();
  await expect(page.locator("[data-chat-scroll]")).toContainText("Answer 8.");
  expect(await shown(page)).toEqual([7, 8]);
  answer();
  await expect(question(page, 6)).toBeAttached();
});

/** Makes the saved copy one from before: turns 4 to 6 are missing in it, and it does not say so. `short`: a good one that
 *  holds the last two turns alone. */
const breakSavedCopy = (page: Page, short = false) => page.evaluate((short) => new Promise<number>((resolve, reject) => {
  const open = indexedDB.open("persona-feed-cache");
  open.onerror = () => reject(open.error);
  open.onsuccess = () => {
    const pages = open.result.transaction("pages", "readwrite").objectStore("pages"), read = pages.getAll();
    read.onsuccess = () => {
      let kept = 0;
      for (const page of read.result as { whole?: boolean; hasMore: boolean; items: { id: string }[] }[]) {
        if (short) page.hasMore = true;
        else delete page.whole;
        page.items = page.items.filter((item) => short ? /^[ua][78]#/.test(item.id) : !/^[ua][456]#/.test(item.id));
        kept += page.items.length;
        pages.put(page);
      }
      pages.transaction.oncomplete = () => { open.result.close(); resolve(kept); };
    };
  };
}), short);

for (const offline of [false, true]) test(`a copy saved with a hole before is ${offline ? "still there to read while the hub is away" : "not taken for the whole chat"}`, async ({ page, openApp }) => {
  const { hub, back } = await openAndLeave(page, openApp);
  await page.goto("/app-icon-64.png"); // the app is not running, its storage is there
  expect(await breakSavedCopy(page)).toBe(10);
  hub.offline = offline;
  await back();
  await expect(page.locator("[data-chat-scroll]")).toContainText("Answer 8.");
  await expect.poll(() => shown(page)).toEqual(offline ? [1, 2, 3, 7, 8] : all(8));
  if (!offline) return;
  hub.offline = false; // what is being read stays, and the chat is whole when it is opened again
  await page.waitForTimeout(6000);
  expect(await shown(page)).toEqual([1, 2, 3, 7, 8]);
  await page.goto("about:blank");
  await back();
  await expect(page.locator("[data-chat-scroll]")).toContainText("Answer 8.");
  await expect.poll(() => shown(page)).toEqual(all(8));
});

test("a copy saved with a hole before gives way when the hub is back", async ({ page, openApp }) => {
  const { hub, back } = await openAndLeave(page, openApp);
  await page.goto("/app-icon-64.png");
  expect(await breakSavedCopy(page)).toBe(10);
  hub.offline = true;
  await back();
  await expect(question(page, 3)).toBeAttached(); // nobody has scrolled
  hub.offline = false;
  await expect(question(page, 3)).toHaveCount(0, { timeout: 15_000 });
  await expect(page.locator("[data-chat-scroll]")).toContainText("Answer 8.");
  await expect.poll(() => shown(page)).toEqual(all(8));
});

test("going to the top while the newest page is read again as the connection comes back", async ({ page, openApp }) => {
  const { back } = await openAndLeave(page, openApp);
  await page.goto("/app-icon-64.png");
  expect(await breakSavedCopy(page, true)).toBe(4); // only the last two turns come from it
  await page.addInitScript(() => {
    const Socket = window.WebSocket;
    window.WebSocket = class extends Socket { constructor(url: string | URL, protocols?: string | string[]) { super(url, protocols); addEventListener("test-drop", () => this.close(), { once: true }); } };
  });
  const read = page.waitForResponse((response) => response.url().includes("after_seq="));
  await back();
  await read;
  await expect(page.locator("[data-chat-scroll]")).toContainText("Answer 8.");
  await page.waitForTimeout(1000); // whatever came with the first connection is over, a first page of older turns too
  const top = Number(/Question (\d+)/.exec(await page.locator("[data-user-bubble]").first().innerText())![1]);
  expect(top).toBeGreaterThan(1);
  let answer = () => {}, asked = false;
  const held = new Promise<void>((resolve) => { answer = resolve; });
  await page.route(/\/items\?(?!.*(before_seq|after_seq|user_inputs))/, async (route) => { asked = true; await held; await route.fallback(); });
  await page.evaluate(() => dispatchEvent(new Event("test-drop")));
  await expect.poll(() => asked, { timeout: 15_000 }).toBe(true);
  expect((await shown(page))[0]).toBe(top);
  answer();
  await expect(question(page, top - 1)).toBeAttached();
});

test("at the top while the hub is away for a moment", async ({ page, openApp }) => {
  const { hub, back } = await openAndLeave(page, openApp);
  await page.goto("/app-icon-64.png");
  expect(await breakSavedCopy(page, true)).toBe(4);
  hub.all = turns(9);
  let answer = () => {};
  const held = new Promise<void>((resolve) => { answer = resolve; });
  await page.route("**/items?**after_seq=**", async (route) => { await held; await route.fallback(); }, { times: 1 });
  await back();
  await expect(page.locator("[data-chat-scroll]")).toContainText("Answer 8.");
  expect(await shown(page)).toEqual([7, 8]);
  hub.offline = true;
  answer();
  await page.waitForTimeout(3500); // the request tries again by itself: only then has the first read failed
  hub.offline = false;
  await expect(page.locator("[data-chat-scroll]")).toContainText("Answer 9.", { timeout: 20_000 });
  await expect(question(page, 6)).toBeAttached();
});
