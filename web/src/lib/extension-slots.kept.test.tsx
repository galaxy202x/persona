// @vitest-environment jsdom
// An extension slot snapshot is usable before hello when its manager and sign-in match the rendered slots.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const hub = vi.hoisted(() => ({ listeners: new Map<string, ((m: Record<string, unknown>) => void)[]>() }));
const STATE = vi.hoisted(() => ({ features: [] as string[], conn: "connecting", version: "1" }));
vi.mock("./store", async (original) => {
  const real = await original<typeof import("./store")>();
  return {
    ...real,
    getState: () => ({ ...real.getState(), ...STATE }),
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T): T => select({ ...real.getState(), ...STATE } as ReturnType<typeof real.getState>),
    onHubEvent: (type: string, l: (m: Record<string, unknown>) => void) => {
      hub.listeners.set(type, [...(hub.listeners.get(type) ?? []), l]);
      return () => {};
    },
  };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type Place = { extension: string; id: string; placement: string; title: string; icon?: string; nav_icon_url?: string; icon_url?: string; badge?: { text: string } };
const place = (id: string, title: string, badge?: string, nav_icon_url?: string): Place => ({ extension: "example-today", id, placement: "nav_page", title, icon: "calendar", ...(nav_icon_url ? { nav_icon_url } : {}), ...(badge ? { badge: { text: badge } } : {}) });
const emit = (type: string, msg: Record<string, unknown>) => hub.listeners.get(type)?.forEach((l) => l({ type, ...msg }));
let answer: Place[] = [];
let asked = 0;
let pending: { manager: string | null; answer: (places: Place[]) => void }[];
let defer: boolean;
let host: HTMLDivElement;
let root: Root;
let slots: typeof import("./extension-slots");
let feed: typeof import("./feed-cache");
let managers: typeof import("./manager-choice");
const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

/** A fresh page load: the modules read again, with what the last one kept. */
async function reload() {
  if (root) act(() => root.unmount());
  hub.listeners.clear();
  // a new page knows nothing of the hub before its hello
  STATE.features = [];
  STATE.conn = "connecting";
  vi.resetModules();
  feed = await import("./feed-cache");
  managers = await import("./manager-choice");
  slots = await import("./extension-slots");
  root = createRoot(host);
}

/** What the page would keep for the next load, as a load before it would have. */
function keep(manager: string, list: Place[]) {
  const key = feed.scopedKey(feed.feedCacheScope(), `ext-places:${manager}`)!;
  localStorage.setItem(key, JSON.stringify(list));
}

function Page({ manager }: { manager?: string }) {
  const entries = slots.useExtensionSlot("nav_page", manager);
  const open = slots.useExtensionPlace("example-today", "today", manager);
  const loaded = slots.useExtensionPlacesLoaded(manager);
  return (
    <>
      <p data-entries data-loaded={loaded}>{entries.map((u) => `${u.title}${u.badge ? `(${u.badge.text})` : ""}`).join(",")}</p>
      <p data-icons>{entries.map((u) => `${u.id}:${u.nav_icon_url ?? ""}`).join(",")}</p>
      <p data-legacy-icons>{entries.map((u) => `${u.id}:${String((u as { icon_url?: unknown }).icon_url ?? "")}`).join(",")}</p>
      <h1>{open?.title ?? "today"}</h1>
    </>
  );
}
const entries = () => host.querySelector("[data-entries]")!.textContent;
const loaded = () => host.querySelector("[data-entries]")!.getAttribute("data-loaded");
const title = () => host.querySelector("h1")!.textContent;
const draw = (manager?: string) => act(() => root.render(<Page manager={manager} />));
const response = (places: Place[]) => ({ ok: true, status: 200, text: async () => JSON.stringify({ ui: places }), headers: new Headers() });

async function hello() {
  STATE.features = ["extension_ui_slots", "extensions"];
  STATE.conn = "online";
  act(() => emit("hello", { server_version: "1" }));
  await flush();
}

beforeEach(async () => {
  localStorage.clear();
  localStorage.setItem("persona.token", "jd_example_browser_credential");
  answer = [place("today", "Today", "3"), place("lark", "Lark"), place("calendar", "Calendar")];
  asked = 0;
  pending = [];
  defer = false;
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    if (url.includes("/-/ui")) asked++;
    if (!defer) return response(answer);
    return new Promise((resolve) => pending.push({ manager: new Headers(init?.headers).get("X-Persona-Manager"), answer: (places) => resolve(response(places)) }));
  }));
  host = document.createElement("div");
  document.body.append(host);
  await reload();
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("the extensions' places on reload", () => {
  it("draws the last list, its titles and badges at first paint, before the hello, and the hub's answer replaces it", async () => {
    keep("m-1", [place("today", "Today", "2"), place("lark", "Lark")]);
    await reload();
    draw("m-1");
    expect(host.querySelector("[data-entries]")!.textContent).toBe("Today(2),Lark");
    expect(host.querySelector("h1")!.textContent).toBe("Today");
    expect(loaded()).toBe("false");
    expect(asked).toBe(0);

    await hello();
    expect(asked).toBe(1);
    expect(host.querySelector("[data-entries]")!.textContent).toBe("Today(3),Lark,Calendar");
    expect(loaded()).toBe("true");
    draw("m-2");
    expect(loaded()).toBe("false");
    await flush();
    expect(loaded()).toBe("true");
    // and kept for the next load
    await reload();
    draw("m-1");
    expect(host.querySelector("[data-entries]")!.textContent).toBe("Today(3),Lark,Calendar");
  });

  it("keeps a badge an extension_ui event changed", async () => {
    keep("m-1", [place("today", "Today", "2")]);
    await reload();
    act(() => managers.setRosterDefault("m-1"));
    draw();
    answer = [place("today", "Today", "2")];
    await hello();
    act(() => emit("extension_ui", { extension: "example-today", id: "today", badge: { text: "5" }, manager: "m-1" }));
    expect(host.querySelector("[data-entries]")!.textContent).toBe("Today(5)");
    await reload();
    draw("m-1");
    expect(host.querySelector("[data-entries]")!.textContent).toBe("Today(5)");
  });

  it("has nothing at first paint after signing out, with new credentials, or on another hub", async () => {
    keep("m-1", [place("today", "Today")]);
    feed.clearFeedCache();
    await reload();
    draw("m-1");
    expect(host.querySelector("[data-entries]")!.textContent).toBe("");
    expect(host.querySelector("h1")!.textContent).toBe("today");

    keep("m-1", [place("today", "Today")]);
    localStorage.setItem("persona.token", "jd_other_account");
    await reload();
    draw("m-1");
    expect(host.querySelector("[data-entries]")!.textContent).toBe("");

    keep("m-1", [place("today", "Today")]);
    vi.stubGlobal("location", { ...window.location, origin: "https://other.example.com" });
    await reload();
    draw("m-1");
    expect(host.querySelector("[data-entries]")!.textContent).toBe("");
  });

  it("uses only the requested manager's snapshot on the first paint and after switching", async () => {
    keep("m-1", [place("today", "First assistant", "3")]);
    keep("m-2", [place("today", "Second assistant", "7")]);
    managers.chooseManager("m-2");
    await reload();
    draw(managers.shownManager());
    expect(entries()).toBe("Second assistant(7)");
    expect(title()).toBe("Second assistant");
    draw("m-1");
    expect(entries()).toBe("First assistant(3)");
    expect(title()).toBe("First assistant");
    draw("m-3");
    expect(entries()).toBe("");
    expect(title()).toBe("today");
    expect(asked).toBe(0);
  });

  it("waits for the default manager and ignores an unpartitioned snapshot", async () => {
    localStorage.setItem(feed.scopedKey(feed.feedCacheScope(), "ext-places")!, JSON.stringify({ manager: "m-1", places: [place("today", "Old default")] }));
    keep("m-1", [place("today", "First assistant")]);
    keep("m-2", [place("today", "Second assistant")]);
    await reload();
    draw();
    expect(entries()).toBe("");
    expect(title()).toBe("today");
    act(() => managers.setRosterDefault("m-2"));
    expect(entries()).toBe("Second assistant");
    expect(title()).toBe("Second assistant");
  });

  it("supersedes each in-flight list on full refresh through an A to B to A switch", async () => {
    defer = true;
    managers.setRosterDefault("m-1");
    draw("m-1");
    await hello();
    draw("m-2");
    act(() => slots.refreshExtensionPlaces());
    draw("m-1");
    const first = pending.filter((r) => r.manager === "m-1");
    const second = pending.filter((r) => r.manager === "m-2");
    expect(first).toHaveLength(2);
    expect(second).toHaveLength(2);
    first[1].answer([place("today", "Latest A")]);
    second[1].answer([place("today", "Latest B")]);
    await flush();
    expect(entries()).toBe("Latest A");
    first[0].answer([place("today", "Older A")]);
    second[0].answer([place("today", "Older B")]);
    await flush();
    expect(entries()).toBe("Latest A");
    draw("m-2");
    expect(entries()).toBe("Latest B");
  });

  it("keeps a badge push over an older GET without touching the same extension on another manager", async () => {
    defer = true;
    draw("m-1");
    await hello();
    draw("m-2");
    act(() => emit("extension_ui", { extension: "example-today", id: "today", badge: { text: "7" }, manager: "m-1" }));
    pending.find((r) => r.manager === "m-1")!.answer([place("today", "First assistant", "3")]);
    pending.find((r) => r.manager === "m-2")!.answer([place("today", "Second assistant", "4")]);
    await flush();
    expect(entries()).toBe("Second assistant(4)");
    draw("m-1");
    expect(entries()).toBe("First assistant(7)");
    await reload();
    draw("m-1");
    expect(entries()).toBe("First assistant(7)");
  });

  it("routes a badge only to its source manager and ignores its old-name copy", async () => {
    keep("assistant", [place("today", "First assistant", "3")]);
    keep("m-2", [place("today", "Second assistant", "4")]);
    draw("m-2");
    draw("assistant");
    act(() => emit("plugin_ui", { plugin: "example-today", id: "today", badge: { text: "9" } }));
    expect(entries()).toBe("First assistant(3)");
    act(() => emit("extension_ui", { extension: "example-today", id: "today", badge: null }));
    expect(entries()).toBe("First assistant");
    draw("m-2");
    expect(entries()).toBe("Second assistant(4)");
    act(() => emit("extension_ui", { extension: "example-today", id: "today", badge: { text: "5" }, manager: "m-2" }));
    expect(entries()).toBe("Second assistant(5)");
  });

  it("retires mounted slots and pending reads when the same token is paired again", async () => {
    const { getToken, setPairedToken } = await import("./api");
    managers.setRosterDefault("m-1");
    draw("m-1");
    await hello();
    expect(entries()).toBe("Today(3),Lark,Calendar");
    defer = true;
    act(() => slots.refreshExtensionPlaces());
    act(() => setPairedToken(getToken()));
    expect(entries()).toBe("");
    expect(pending).toHaveLength(2);
    pending[0].answer([place("today", "Previous sign-in")]);
    await flush();
    expect(entries()).toBe("");
    pending[1].answer([place("today", "New sign-in")]);
    await flush();
    expect(entries()).toBe("New sign-in");
  });

  it("shows nothing on a hub without UI slots once its hello says so", async () => {
    keep("m-1", [place("today", "Today")]);
    await reload();
    draw("m-1");
    STATE.features = ["extensions"];
    STATE.conn = "online";
    act(() => emit("hello", { server_version: "1" }));
    await flush();
    expect(host.querySelector("[data-entries]")!.textContent).toBe("");
    expect(asked).toBe(0);
    await reload();
    draw("m-1");
    expect(host.querySelector("h1")!.textContent).toBe("today");
  });

  it("preserves nav_icon_url across ext-places cache reloads and badge updates, drops malformed values, and strips legacy icon_url", async () => {
    const navIconURL = "/api/v1/extensions/example-today/-/nav-icon?v=1.2.3";
    const legacyIconURL = "/api/v1/extensions/example-today/-/icon?v=1.2.3";
    keep("m-1", [
      { ...place("today", "Today", "1", navIconURL), icon_url: legacyIconURL },
      { ...place("lark", "Lark"), nav_icon_url: 42 as unknown as string, icon_url: legacyIconURL },
    ]);
    await reload();
    draw("m-1");
    expect(host.querySelector("[data-icons]")!.textContent).toBe(`today:${navIconURL},lark:`);
    expect(host.querySelector("[data-legacy-icons]")!.textContent).toBe("today:,lark:");

    act(() => managers.setRosterDefault("m-1"));
    answer = [
      { ...place("today", "Today", "1", navIconURL), icon_url: legacyIconURL },
      { ...place("lark", "Lark"), icon_url: legacyIconURL },
    ];
    await hello();
    act(() => emit("extension_ui", { extension: "example-today", id: "today", badge: { text: "4" }, manager: "m-1" }));
    expect(host.querySelector("[data-icons]")!.textContent).toBe(`today:${navIconURL},lark:`);
    expect(host.querySelector("[data-legacy-icons]")!.textContent).toBe("today:,lark:");

    await reload();
    draw("m-1");
    expect(host.querySelector("[data-entries]")!.textContent).toBe("Today(4),Lark");
    expect(host.querySelector("[data-icons]")!.textContent).toBe(`today:${navIconURL},lark:`);
    expect(host.querySelector("[data-legacy-icons]")!.textContent).toBe("today:,lark:");
  });
});
