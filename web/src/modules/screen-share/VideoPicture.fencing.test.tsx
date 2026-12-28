// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { runMbtAsync } from "../../test/mbt-engine";
import type { Budget } from "./data-use";
import type { Fallback, Reading, Want } from "./video-link";
import type { VideoCodec } from "./video-probe";

interface MockLinkInstance {
  id: number;
  showing: boolean;
  fallback: Fallback | null;
  rect: [number, number, number, number] | null;
  codec: string | null;
  size: { width: number; height: number } | null;
  tiers: boolean;
  tier: null;
  tierAt: null;
  reading: Reading;
  decoderFailed: boolean;
  closed: boolean;
  onShowing: (on: boolean) => void;
  onPicture: (p: { close: () => void }) => void;
  onReading: (r: Reading) => void;
  onChange: () => void;
  want: (w: Want | null) => void;
  rfb: (r: { pair: string } | null) => void;
  hold: (reason: string, on: boolean) => void;
  setBudget: (plain: Budget, tiered?: Budget) => void;
  setQuality: (q: string) => void;
  shown: (replaced: boolean) => void;
  close: () => void;
  setShowing: (on: boolean) => void;
}

const mockState = vi.hoisted(() => ({
  links: [] as MockLinkInstance[],
  nextLinkId: 1,
  heldRfbs: new Set<object>(),
  holdCalls: [] as Array<{ rfb: object; on: boolean }>,
}));

vi.mock("./video-link", () => {
  class MockScreenVideoLink implements MockLinkInstance {
    id = mockState.nextLinkId++;
    showing = false;
    fallback: Fallback | null = null;
    rect: [number, number, number, number] | null = null;
    codec: string | null = "H.264";
    size: { width: number; height: number } | null = { width: 1280, height: 720 };
    tiers = false;
    tier = null;
    tierAt = null;
    reading: Reading = { fps: 30 };
    decoderFailed = false;
    closed = false;
    onShowing: (on: boolean) => void = () => {};
    onPicture: (p: { close: () => void }) => void = () => {};
    onReading: (r: Reading) => void = () => {};
    onChange: () => void = () => {};

    constructor() {
      mockState.links.push(this);
    }

    want = vi.fn();
    rfb = vi.fn();
    hold = vi.fn();
    setBudget = vi.fn();
    setQuality = vi.fn();
    shown = vi.fn();

    setShowing(on: boolean) {
      if (this.showing === on) return;
      this.showing = on;
      this.onShowing(on);
      this.onChange();
    }

    close() {
      if (this.closed) return;
      this.closed = true;
      // Mirrors real ScreenVideoLink.close() -> stop(), which resets showing and calls onChange().
      if (this.showing) {
        this.showing = false;
        this.onShowing(false);
      }
      this.onChange();
    }
  }
  return { ScreenVideoLink: MockScreenVideoLink };
});

vi.mock("./rfb-hold", () => ({
  holdUpdates: vi.fn((rfb: object, on: boolean) => {
    mockState.holdCalls.push({ rfb, on });
    if (on) mockState.heldRfbs.add(rfb);
    else mockState.heldRfbs.delete(rfb);
    return true;
  }),
}));

import { MobileDataCard, VideoChannel, type VideoState } from "./VideoPicture";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const CODECS: VideoCodec[] = ["h264"];
const BUDGET: Budget = { maxKbps: 4000, fps: 30, maxScale: 2 };

function makeScreenHost(): { screen: HTMLDivElement; vncCanvas: HTMLCanvasElement } {
  const screen = document.createElement("div");
  const vncCanvas = document.createElement("canvas");
  vncCanvas.width = 1280;
  vncCanvas.height = 720;
  screen.appendChild(vncCanvas);
  document.body.appendChild(screen);
  return { screen, vncCanvas };
}

let host: HTMLDivElement;
let root: Root;
let cleanupScreens: HTMLElement[];

beforeEach(async () => {
  await initI18n("en");
  mockState.links = [];
  mockState.nextLinkId = 1;
  mockState.heldRfbs.clear();
  mockState.holdCalls = [];
  cleanupScreens = [];
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  for (const s of cleanupScreens) s.remove();
  vi.restoreAllMocks();
});

describe("VideoChannel canvas cleanup, rfb/screen resync, and teardown fencing", () => {
  it("hides the video canvas on cleanup when screen detaches or link recreates, preventing a frozen frame over live VNC", async () => {
    const { screen, vncCanvas } = makeScreenHost();
    cleanupScreens.push(screen);
    const rfb1 = { name: "rfb-1" };
    const states: VideoState[] = [];

    await act(async () => {
      root.render(
        <VideoChannel
          rfb={rfb1}
          screen={screen}
          pair="pair-1"
          want={{ display: null, rect: null }}
          codecs={CODECS}
          budget={BUDGET}
          mid="m1"
          token="tok-1"
          onState={(s) => states.push(s)}
        />,
      );
    });

    expect(mockState.links).toHaveLength(1);
    const link1 = mockState.links[0];
    const videoCanvas = host.querySelector<HTMLCanvasElement>('[data-testid="screen-video-picture"]')!;
    expect(videoCanvas.style.display).toBe("none");

    // Enter showing state: video canvas visible, VNC transparent, RFB held.
    act(() => {
      link1.setShowing(true);
    });
    expect(videoCanvas.style.display).toBe("");
    expect(vncCanvas.style.opacity).toBe("0");
    expect(mockState.heldRfbs.has(rfb1)).toBe(true);

    const statesBeforeRecreate = states.length;

    // Recreate link via token refresh (e.g. reconnect / re-auth) while showing was true.
    await act(async () => {
      root.render(
        <VideoChannel
          rfb={rfb1}
          screen={screen}
          pair="pair-1"
          want={{ display: null, rect: null }}
          codecs={CODECS}
          budget={BUDGET}
          mid="m1"
          token="tok-2"
          onState={(s) => states.push(s)}
        />,
      );
    });

    // Superseded link1 must NOT have emitted stale onState during cleanup.
    expect(states.length).toBe(statesBeforeRecreate);
    // Video canvas MUST be hidden again so live VNC underneath is visible until link2 shows.
    expect(videoCanvas.style.display).toBe("none");
    expect(vncCanvas.style.opacity).toBe("");
    expect(mockState.heldRfbs.has(rfb1)).toBe(false);
  });

  it("resyncs holdUpdates, VNC opacity, and video canvas when rfb or screen changes while link.showing is already true", async () => {
    const s1 = makeScreenHost();
    const s2 = makeScreenHost();
    cleanupScreens.push(s1.screen, s2.screen);
    const rfb1 = { name: "rfb-1" };
    const rfb2 = { name: "rfb-2" };

    await act(async () => {
      root.render(
        <VideoChannel
          rfb={rfb1}
          screen={s1.screen}
          pair="pair-1"
          want={{ display: null, rect: null }}
          codecs={CODECS}
          budget={BUDGET}
          mid="m1"
          token="tok-1"
          onState={() => {}}
        />,
      );
    });

    const link1 = mockState.links[0];
    const videoCanvas = host.querySelector<HTMLCanvasElement>('[data-testid="screen-video-picture"]')!;

    act(() => {
      link1.setShowing(true);
    });
    expect(mockState.heldRfbs.has(rfb1)).toBe(true);
    expect(s1.vncCanvas.style.opacity).toBe("0");
    expect(videoCanvas.style.display).toBe("");

    // Switch rfb and screen while link1.showing remains true.
    await act(async () => {
      root.render(
        <VideoChannel
          rfb={rfb2}
          screen={s2.screen}
          pair="pair-1"
          want={{ display: null, rect: null }}
          codecs={CODECS}
          budget={BUDGET}
          mid="m1"
          token="tok-1"
          onState={() => {}}
        />,
      );
    });

    // Old rfb/screen released; new rfb/screen synchronized to link1.showing === true.
    expect(mockState.heldRfbs.has(rfb1)).toBe(false);
    expect(s1.vncCanvas.style.opacity).toBe("");
    expect(mockState.heldRfbs.has(rfb2)).toBe(true);
    expect(s2.vncCanvas.style.opacity).toBe("0");
    expect(videoCanvas.style.display).toBe("");
  });

  it("does not fire onState from superseded link.close() on unmount", async () => {
    const { screen } = makeScreenHost();
    cleanupScreens.push(screen);
    const rfb1 = { name: "rfb-1" };
    const onState = vi.fn();

    await act(async () => {
      root.render(
        <VideoChannel
          rfb={rfb1}
          screen={screen}
          pair="pair-1"
          want={{ display: null, rect: null }}
          codecs={CODECS}
          budget={BUDGET}
          mid="m1"
          token="tok-1"
          onState={onState}
        />,
      );
    });

    act(() => {
      mockState.links[0].setShowing(true);
    });
    const beforeUnmount = onState.mock.calls.length;

    act(() => {
      root.unmount();
    });
    expect(onState.mock.calls.length).toBe(beforeUnmount);
    // Re-create root for afterEach cleanup safety.
    root = createRoot(host);
  });
});

describe("MobileDataCard unmount guard", () => {
  it("does not mutate detached DOM styles when document.fonts.ready resolves after unmount", async () => {
    let resolveFonts!: () => void;
    const fontsReady = new Promise<void>((res) => {
      resolveFonts = res;
    });
    const origFonts = Object.getOwnPropertyDescriptor(document, "fonts");
    Object.defineProperty(document, "fonts", {
      configurable: true,
      value: { ready: fontsReady },
    });

    try {
      await act(async () => {
        root.render(<MobileDataCard onChoose={() => {}} onClose={() => {}} />);
      });
      const row = host.querySelector<HTMLDivElement>('[data-testid="screen-mobile-data"] > div:last-child')!;
      let flexMutations = 0;
      const origStyle = row.style;
      Object.defineProperty(row.style, "flexDirection", {
        configurable: true,
        get() {
          return "";
        },
        set() {
          flexMutations += 1;
        },
      });
      void origStyle;

      act(() => {
        root.unmount();
      });
      root = createRoot(host);

      await act(async () => {
        resolveFonts();
        await Promise.resolve();
        await Promise.resolve();
      });

      expect(flexMutations).toBe(0);
    } finally {
      if (origFonts) Object.defineProperty(document, "fonts", origFonts);
      else delete (document as { fonts?: unknown }).fonts;
    }
  });
});

describe("MBT: VideoChannel display/rfb/link lifecycle", () => {
  it("keeps canvas visibility, VNC opacity, RFB hold, and onState fencing consistent under seeded interleavings", async () => {
    const cov = {
      recreateWhileShowing: 0,
      rfbSwitchWhileShowing: 0,
      screenDetachWhileShowing: 0,
      staleLinkCallbackIgnored: 0,
      showingToggledOff: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      mockState.links = [];
      mockState.nextLinkId = 1;
      mockState.heldRfbs.clear();
      mockState.holdCalls = [];

      const s1 = makeScreenHost();
      const s2 = makeScreenHost();
      cleanupScreens.push(s1.screen, s2.screen);
      const rfb1 = { name: `rfb1-${seed}` };
      const rfb2 = { name: `rfb2-${seed}` };

      let activeRfb: object = rfb1;
      let activeScreen: HTMLDivElement | null = s1.screen;
      let tokenSeq = 1;
      let activeLinkId = 0;
      let staleStateCalls = 0;

      const onState = (_s: VideoState) => {
        const latestLink = mockState.links.at(-1);
        if (!latestLink || latestLink.closed || latestLink.id !== activeLinkId) {
          staleStateCalls += 1;
        }
      };

      const renderCurrent = async () => {
        await act(async () => {
          root.render(
            <VideoChannel
              rfb={activeRfb}
              screen={activeScreen}
              pair="pair-1"
              want={{ display: null, rect: null }}
              codecs={CODECS}
              budget={BUDGET}
              mid="m1"
              token={`tok-${seed}-${tokenSeq}`}
              onState={onState}
            />,
          );
        });
        activeLinkId = mockState.links.at(-1)?.id ?? 0;
      };

      await renderCurrent();

      type Action =
        | { type: "toggleShowing" }
        | { type: "switchRfb" }
        | { type: "cycleScreen" }
        | { type: "recreateLink" }
        | { type: "pokeStaleLink" };

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "VideoChannel.fencing",
          initial: () => ({}),
          actions: () => {
            const choices: Action[] = [
              { type: "toggleShowing" },
              { type: "toggleShowing" },
              { type: "switchRfb" },
              { type: "cycleScreen" },
              { type: "recreateLink" },
            ];
            if (mockState.links.length > 1) {
              choices.push({ type: "pokeStaleLink" });
            }
            return choices;
          },
          step: async (state, action) => {
            const currentLink = mockState.links.at(-1)!;
            if (action.type === "toggleShowing") {
              const next = !currentLink.showing;
              act(() => {
                currentLink.setShowing(next);
              });
              if (!next) cov.showingToggledOff += 1;
            } else if (action.type === "switchRfb") {
              if (currentLink.showing && activeScreen) cov.rfbSwitchWhileShowing += 1;
              activeRfb = activeRfb === rfb1 ? rfb2 : rfb1;
              await renderCurrent();
            } else if (action.type === "cycleScreen") {
              const nextScreen =
                activeScreen === s1.screen ? s2.screen : activeScreen === s2.screen ? null : s1.screen;
              if (currentLink.showing && nextScreen === null) cov.screenDetachWhileShowing += 1;
              activeScreen = nextScreen;
              await renderCurrent();
            } else if (action.type === "recreateLink") {
              if (currentLink.showing) cov.recreateWhileShowing += 1;
              tokenSeq += 1;
              await renderCurrent();
            } else if (action.type === "pokeStaleLink" && mockState.links.length > 1) {
              const stale = mockState.links[0];
              const before = staleStateCalls;
              act(() => {
                stale.onChange();
                stale.onReading({ fps: 1 });
              });
              if (staleStateCalls === before) cov.staleLinkCallbackIgnored += 1;
            }
            return { state, observed: {} };
          },
          invariants: () => {
            const violations: string[] = [];
            if (staleStateCalls > 0) {
              violations.push(`superseded link triggered onState ${staleStateCalls} time(s)`);
            }
            const currentLink = mockState.links.at(-1)!;
            const videoCanvas = host.querySelector<HTMLCanvasElement>('[data-testid="screen-video-picture"]')!;
            const shouldShow = Boolean(activeScreen && currentLink.showing);
            const expectedDisplay = shouldShow ? "" : "none";
            if (videoCanvas.style.display !== expectedDisplay) {
              violations.push(`videoCanvas.style.display=${JSON.stringify(videoCanvas.style.display)} expected ${JSON.stringify(expectedDisplay)}`);
            }
            const inactiveRfb = activeRfb === rfb1 ? rfb2 : rfb1;
            if (mockState.heldRfbs.has(inactiveRfb)) {
              violations.push("inactive RFB remained held");
            }
            if (shouldShow) {
              if (!mockState.heldRfbs.has(activeRfb)) violations.push("active RFB not held while showing");
              const activeVnc = activeScreen === s1.screen ? s1.vncCanvas : s2.vncCanvas;
              const inactiveVnc = activeScreen === s1.screen ? s2.vncCanvas : s1.vncCanvas;
              if (activeVnc.style.opacity !== "0") violations.push("active VNC canvas not hidden while showing");
              if (inactiveVnc.style.opacity !== "") violations.push("inactive VNC canvas remained hidden");
            } else {
              if (mockState.heldRfbs.size > 0) violations.push("RFB remained held while not showing");
              if (s1.vncCanvas.style.opacity !== "" || s2.vncCanvas.style.opacity !== "") {
                violations.push("VNC canvas remained hidden while not showing");
              }
            }
            return violations;
          },
        },
        seed,
        { steps: 25 },
      );

      expect(result.ok, result.violation ? result.violation.message : undefined).toBe(true);
      act(() => root.unmount());
      root = createRoot(host);
    }

    expect(cov.recreateWhileShowing).toBeGreaterThan(0);
    expect(cov.rfbSwitchWhileShowing).toBeGreaterThan(0);
    expect(cov.screenDetachWhileShowing).toBeGreaterThan(0);
    expect(cov.staleLinkCallbackIgnored).toBeGreaterThan(0);
    expect(cov.showingToggledOff).toBeGreaterThan(0);
  });
});
