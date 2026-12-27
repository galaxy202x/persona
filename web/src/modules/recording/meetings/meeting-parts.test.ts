// Which sound sources a meeting can be recorded from here, and their words (#21411, docs/web/web.md "Meetings"): in
// Chrome and Edge a tab and the screen; in Safari and Firefox the microphone only; in the desktop app never a tab, the
// screen once the app shares it, named for its picture only where its sound does not come (macOS).
import { afterEach, describe, expect, it, vi } from "vitest";
import { t } from "../../../i18n";
import { liveClock, readKeptJoin, sourceSupport, sourceWords, startGrantPoll, startWaitingPoll } from "./meeting-parts";

const nav = (ua: string, display = true) =>
  ({ userAgent: ua, mediaDevices: { getUserMedia: () => {}, ...(display ? { getDisplayMedia: () => {} } : {}) } }) as unknown as Navigator;
const chrome = "Mozilla/5.0 (Macintosh) AppleWebKit/537.36 Chrome/131.0 Safari/537.36";
const safari = "Mozilla/5.0 (Macintosh) AppleWebKit/605.1.15 Version/18.0 Safari/605.1.15";
const electron = "Mozilla/5.0 (Macintosh) AppleWebKit/537.36 Chrome/140.0 Electron/45.3.2 Safari/537.36";

describe("the meeting's sound sources", () => {
  it("in a browser: a tab and the screen with their sound in Chrome and Edge, the microphone only elsewhere", () => {
    expect(sourceSupport(nav(chrome), undefined)).toEqual({ ok: { mic: true, tab: true, screen: true }, inApp: false, screenSound: true });
    expect(sourceSupport(nav(safari), undefined).ok).toEqual({ mic: true, tab: false, screen: false });
    expect(sourceWords("tab", sourceSupport(nav(safari), undefined)).detail).toBe(t("recording.meet_source_off_tab"));
    expect(sourceWords("screen", sourceSupport(nav(chrome), undefined)).label).toBe(t("recording.meet_source_screen"));
  });

  it("in the desktop app: never a tab; the screen once the app shares it, its picture only on macOS", () => {
    const mac = sourceSupport(nav(electron), { displayCapture: () => ({ sound: false }) });
    expect(mac).toEqual({ ok: { mic: true, tab: false, screen: true }, inApp: true, screenSound: false });
    expect(sourceWords("screen", mac)).toEqual({ label: t("recording.meet_source_screen_picture"), detail: t("recording.meet_source_screen_picture_hint") });
    expect(sourceWords("tab", mac).detail).toBe(t("recording.meet_source_off_tab_app"));
    const windows = sourceSupport(nav(electron), { displayCapture: () => ({ sound: true }) });
    expect(windows.screenSound).toBe(true);
    expect(sourceWords("screen", windows).label).toBe(t("recording.meet_source_screen"));
    // an app from before shares nothing: the screen says to update it
    const old = sourceSupport(nav(electron), {});
    expect(old.ok).toEqual({ mic: true, tab: false, screen: false });
    expect(sourceWords("screen", old).detail).toBe(t("recording.meet_source_off_screen_app"));
  });
});

describe("meeting liveClock, kept-join storage, and polling cleanup", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("formats non-finite and negative durations as 00:00 instead of NaN", () => {
    expect(liveClock(0)).toBe("00:00");
    expect(liveClock(192_400)).toBe("03:12");
    expect(liveClock(3_792_000)).toBe("1:03:12");
    expect(liveClock(Number.NaN)).toBe("00:00");
    expect(liveClock(Number.POSITIVE_INFINITY)).toBe("00:00");
    expect(liveClock(Number.NEGATIVE_INFINITY)).toBe("00:00");
    expect(liveClock(-1_000)).toBe("00:00");
  });

  it("rejects JSON arrays in readKeptJoin", () => {
    const store = new Map<string, string>([
      ["kept-join-array", "[]"],
      ["kept-join-object", JSON.stringify({ id: "m1" })],
    ]);
    vi.stubGlobal("localStorage", {
      getItem: (key: string) => store.get(key) ?? null,
    });
    expect(readKeptJoin("kept-join-array")).toBeNull();
    expect(readKeptJoin("kept-join-object")).toEqual({ id: "m1" });
  });

  it("does not reschedule startWaitingPoll or startGrantPoll when stopped during a tick", () => {
    vi.useFakeTimers();
    const listeners = new Set<() => void>();
    vi.stubGlobal("document", {
      visibilityState: "visible",
      addEventListener: (_type: string, fn: () => void) => listeners.add(fn),
      removeEventListener: (_type: string, fn: () => void) => listeners.delete(fn),
    });

    let waitingCalls = 0;
    let stopWaiting: () => void = () => {};
    stopWaiting = startWaitingPoll(Date.now(), () => {
      waitingCalls += 1;
      stopWaiting();
    }, 1_000);
    vi.advanceTimersByTime(5_000);
    expect(waitingCalls).toBe(1);
    expect(listeners.size).toBe(0);

    let grantCalls = 0;
    let stopGrant: () => void = () => {};
    stopGrant = startGrantPoll(() => {
      grantCalls += 1;
      stopGrant();
    }, 1_000, 10_000);
    vi.advanceTimersByTime(5_000);
    expect(grantCalls).toBe(1);
  });
});
