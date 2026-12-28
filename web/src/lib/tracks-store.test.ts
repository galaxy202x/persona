// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

type Deferred<T> = { promise: Promise<T>; resolve: (v: T) => void; reject: (e: unknown) => void };
const deferred = <T,>(): Deferred<T> => {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
};

const apiMock = vi.hoisted(() => vi.fn());
vi.mock("./api", async (orig) => ({
  ...(await orig<typeof import("./api")>()),
  api: (...args: unknown[]) => apiMock(...args),
}));
vi.mock("./first-screen-gate", () => ({
  isFirstScreenGateOpen: () => true,
  afterFirstMessages: () => Promise.resolve(),
}));
vi.mock("./store", async (orig) => ({
  ...(await orig<typeof import("./store")>()),
  onHubEvent: () => () => {},
}));

import { setToken } from "./api";
import { chooseManager, resetManagerChoice } from "./manager-choice";
import { resetRoster, setRoster } from "./managers";
import { loadTracks, noteTrack, resetTracksForTest, useTracks } from "./tracks-store";
import type { Track } from "./tracks";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const track = (slug: string, title = slug): Track => ({
  slug,
  kind: "space",
  title,
  icon: "",
  description: "",
  default_categories: [],
  template: "space",
  builtin: false,
  archived: false,
  revision: 1,
  config: {
    schema: 1,
    template: "space",
    context: "track",
    default_categories: [],
    tag_focus: [],
    rhythms: [],
    attention: { push_cap: "P0", deep_default: "quick", enter_mode: "none" },
    supervision: "none",
    usage: [],
    assembly: "track",
    capture_target: true,
    channels: [],
    sidebar: { group: "spaces" },
  },
});

const flush = async () => {
  for (let i = 0; i < 10; i++) await Promise.resolve();
};

let seen: ReturnType<typeof useTracks>;
function Probe() {
  seen = useTracks();
  return null;
}

let root: ReturnType<typeof createRoot>;
let host: HTMLDivElement;

beforeEach(() => {
  apiMock.mockReset();
  localStorage.clear();
  setToken("token-a");
  resetRoster();
  resetManagerChoice();
  setRoster({
    default: "assistant",
    managers: [
      { id: "assistant", name: "Primary", online: true },
      { id: "work", name: "Work", online: true },
    ],
  });
  resetTracksForTest();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetTracksForTest();
  resetRoster();
  resetManagerChoice();
  setToken("");
});

describe("tracks-store scope and version fencing", () => {
  const serveTracks = (...replies: Promise<{ tracks: Track[] }>[]) => {
    let idx = 0;
    const trackCalls: string[] = [];
    apiMock.mockImplementation((path: unknown) => {
      if (path === "/assistant/tracks") {
        trackCalls.push(String(path));
        return replies[idx++] ?? Promise.resolve({ tracks: [] });
      }
      return Promise.resolve({});
    });
    return trackCalls;
  };

  it("clears cached tracks and drops late responses on credential change", async () => {
    const req1 = deferred<{ tracks: Track[] }>();
    const reqStale = deferred<{ tracks: Track[] }>();
    const req2 = deferred<{ tracks: Track[] }>();
    const trackCalls = serveTracks(req1.promise, reqStale.promise, req2.promise);

    act(() => root.render(createElement(Probe)));
    await act(flush);
    expect(trackCalls).toHaveLength(1);

    // Account A finishes loading.
    req1.resolve({ tracks: [track("private-a", "Private A")] });
    await act(flush);
    expect(seen).toEqual({ tracks: [track("private-a", "Private A")], supported: true });

    // Start a refresh for Account A, then switch to Account B before it settles.
    void loadTracks();
    await act(flush);
    expect(trackCalls).toHaveLength(2);

    act(() => setToken("token-b"));
    expect(seen).toEqual({ tracks: null, supported: null });

    // Stale Account A response must not populate Account B.
    reqStale.resolve({ tracks: [track("stale-a", "Stale A")] });
    await act(flush);
    expect(seen).toEqual({ tracks: null, supported: null });

    // Active subscriber receives Account B's fresh reload.
    req2.resolve({ tracks: [track("space-b", "Space B")] });
    await act(flush);
    expect(seen).toEqual({ tracks: [track("space-b", "Space B")], supported: true });
  });

  it("clears cached tracks, fences late replies, and reloads when switching assistant managers", async () => {
    const reqPrimary = deferred<{ tracks: Track[] }>();
    const reqWork = deferred<{ tracks: Track[] }>();
    const trackCalls = serveTracks(reqPrimary.promise, reqWork.promise);

    act(() => root.render(createElement(Probe)));
    await act(flush);
    expect(trackCalls).toHaveLength(1);

    // Switch to the Work assistant while Primary's read is still in flight.
    act(() => chooseManager("work"));
    await act(flush);
    expect(seen).toEqual({ tracks: null, supported: null });
    expect(trackCalls).toHaveLength(2);

    // Primary's late reply must not overwrite Work.
    reqPrimary.resolve({ tracks: [track("primary-space", "Primary Space")] });
    await act(flush);
    expect(seen).toEqual({ tracks: null, supported: null });

    reqWork.resolve({ tracks: [track("work-space", "Work Space")] });
    await act(flush);
    expect(seen).toEqual({ tracks: [track("work-space", "Work Space")], supported: true });
  });

  it("prevents a stale in-flight loadTracks response from overwriting noteTrack", async () => {
    const staleLoad = deferred<{ tracks: Track[] }>();
    serveTracks(staleLoad.promise);

    act(() => root.render(createElement(Probe)));
    await act(flush);

    // User creates a new space while the initial load is still in flight.
    const created = track("new-space", "New Space");
    act(() => noteTrack(created));
    expect(seen).toEqual({ tracks: [created], supported: true });

    // Older loadTracks response (without new-space) lands afterward and must not erase it.
    staleLoad.resolve({ tracks: [track("old-space", "Old Space")] });
    await act(flush);
    expect(seen).toEqual({ tracks: [created], supported: true });
  });
});
