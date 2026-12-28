// @vitest-environment jsdom
// Regression tests for double-submit guards, recording-switch state fencing, and thread fetch aborts in RecordingConversation.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import type { KBDetail } from "../../lib/kb";
import { recording } from "./module";
import {
  MeetingAttendance,
  MeetingPrivate,
  RecordingConversation,
  type MeetingState,
} from "./RecordingConversation";
import type { RecordingView } from "./recording-view";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type Deferred<T> = {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (reason?: unknown) => void;
};

function defer<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function setTextarea(el: HTMLTextAreaElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
  setter?.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

const settle = async (turns = 6) => {
  for (let i = 0; i < turns; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function makeDetail(id: string, running = false): KBDetail {
  return {
    kind: "recordings",
    id,
    path: `recordings/${id}`,
    meta: {
      title: `Meeting ${id}`,
      started_at: "2026-12-01T10:00:00Z",
      complete: !running,
      kind: "meeting",
      attendance: "listener",
      ...(running ? {} : { ended_at: "2026-12-01T11:00:00Z" }),
    },
    segments: [{ start: 0, end: 5, text: "Hello team." }],
  };
}

function makeRec(running = false): RecordingView {
  return {
    startedAt: "2026-12-01T10:00:00Z",
    device: "computer",
    partial: running,
    lines: [],
    attendance: "listener",
    notesOnly: false,
  };
}

function makeMeeting(over: Partial<MeetingState> = {}): MeetingState {
  return {
    on: true,
    meeting: true,
    roomMeeting: false,
    talk: true,
    private: true,
    attendance: "listener",
    canSpeak: true,
    photos: {
      on: false,
      images: { url: () => undefined, want: () => {} },
    },
    roomTick: 0,
    followupTick: 0,
    setPrivate: vi.fn().mockResolvedValue(undefined),
    setAttendance: vi.fn().mockResolvedValue(undefined),
    madeFollowup: vi.fn(),
    ...over,
  };
}

const auth = { token: "tok-test", tokenOwner: "owner-a", headers: {} };

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en", recording.locales!);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  if (root) act(() => root.unmount());
  host?.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("RecordingConversation fencing and lifecycle guards", () => {
  it("guards MeetingPrivate against synchronous double-toggles and clears stale state across recording switches", async () => {
    const reqA = defer<void>();
    const setPrivateA = vi.fn().mockReturnValue(reqA.promise);
    const setPrivateB = vi.fn().mockResolvedValue(undefined);

    await act(async () =>
      root.render(<MeetingPrivate meeting={makeMeeting({ private: true, setPrivate: setPrivateA })} />),
    );
    await settle(2);

    const toggleA = host.querySelector<HTMLButtonElement>("[role=switch]")!;
    act(() => {
      toggleA.click();
      toggleA.click();
    });
    await settle(2);

    expect(setPrivateA).toHaveBeenCalledTimes(1);

    // Switch to another recording with private: false while recording A's PUT is still in-flight.
    await act(async () =>
      root.render(<MeetingPrivate meeting={makeMeeting({ private: false, setPrivate: setPrivateB })} />),
    );
    await settle(2);

    const toggleB = host.querySelector<HTMLButtonElement>("[role=switch]")!;
    expect(toggleB.disabled).toBe(false);
    expect(toggleB.getAttribute("aria-checked")).toBe("false");

    // Recording A's stale PUT now fails — must NOT leak an error alert onto recording B.
    act(() => reqA.reject(new Error("recording A failed")));
    await settle();
    expect(host.querySelector("[role=alert]")).toBeNull();
  });

  it("guards MeetingAttendance against synchronous double-toggles and clears stale state across recording switches", async () => {
    const reqA = defer<void>();
    const setAttendanceA = vi.fn().mockReturnValue(reqA.promise);
    const setAttendanceB = vi.fn().mockResolvedValue(undefined);
    const runningRoom = { state: "ready" as const, machine_id: "server", session_id: "room-a" };

    await act(async () =>
      root.render(
        <MeetingAttendance
          detail={makeDetail("rec-a", true)}
          rec={makeRec(true)}
          meeting={makeMeeting({ room: runningRoom, attendance: "listener", canSpeak: true, setAttendance: setAttendanceA })}
        />,
      ),
    );
    await settle(2);

    const toggleA = host.querySelector<HTMLButtonElement>("[role=switch]")!;
    act(() => {
      toggleA.click();
      toggleA.click();
    });
    await settle(2);

    expect(setAttendanceA).toHaveBeenCalledTimes(1);

    // Switch to recording B (still listener) while recording A's switch is in-flight.
    await act(async () =>
      root.render(
        <MeetingAttendance
          detail={makeDetail("rec-b", true)}
          rec={makeRec(true)}
          meeting={makeMeeting({
            room: { state: "ready", machine_id: "server", session_id: "room-b" },
            attendance: "listener",
            canSpeak: true,
            setAttendance: setAttendanceB,
          })}
        />,
      ),
    );
    await settle(2);

    const toggleB = host.querySelector<HTMLButtonElement>("[role=switch]")!;
    expect(toggleB.disabled).toBe(false);
    expect(toggleB.getAttribute("aria-checked")).toBe("false");

    act(() => reqA.reject(new Error("attendance A failed")));
    await settle();
    expect(host.querySelector("[role=alert]")).toBeNull();
  });

  it("resets FollowupComposer draft, busy state, and stale errors when navigating to another recording", async () => {
    const postA = defer<Response>();
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string | URL | Request) => {
        const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
        if (url.includes("/recordings/rec-a/followup")) return postA.promise;
        return Promise.resolve(new Response("{}", { status: 404 }));
      }),
    );

    const current = () => true;
    await act(async () =>
      root.render(
        <RecordingConversation
          detail={makeDetail("rec-a", false)}
          rec={makeRec(false)}
          meeting={makeMeeting()}
          auth={auth}
          current={current}
          manager="assistant"
        />,
      ),
    );
    await settle(2);

    const areaA = host.querySelector<HTMLTextAreaElement>("textarea")!;
    act(() => setTextarea(areaA, "Draft for meeting A"));
    await settle(2);
    act(() => host.querySelector("form")!.requestSubmit());
    await settle(2);

    // Navigate to recording B while recording A's followup POST is still pending.
    await act(async () =>
      root.render(
        <RecordingConversation
          detail={makeDetail("rec-b", false)}
          rec={makeRec(false)}
          meeting={makeMeeting()}
          auth={auth}
          current={current}
          manager="assistant"
        />,
      ),
    );
    await settle(2);

    const areaB = host.querySelector<HTMLTextAreaElement>("textarea")!;
    expect(areaB.value).toBe("");
    expect(areaB.disabled).toBe(false);

    act(() => setTextarea(areaB, "Draft for meeting B"));
    await settle(2);

    // Recording A's stale POST fails — must not leak error or clear recording B's draft.
    act(() => postA.resolve(new Response(JSON.stringify({ error: "bad gateway" }), { status: 502 })));
    await settle();

    expect(host.querySelector("[role=alert]")).toBeNull();
    expect(host.querySelector<HTMLTextAreaElement>("textarea")?.value).toBe("Draft for meeting B");
  });

  it("aborts superseded thread fetches and clears thread error when switching recordings", async () => {
    const reqA = defer<Response>();
    const reqB = defer<Response>();
    const reqC = defer<Response>();
    let signalA: AbortSignal | undefined;

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string | URL | Request, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
        if (url.includes("/sessions/server/room-a/items")) {
          signalA = init?.signal ?? undefined;
          return reqA.promise;
        }
        if (url.includes("/sessions/server/room-b/items")) {
          return reqB.promise;
        }
        if (url.includes("/sessions/server/room-c/items")) {
          return reqC.promise;
        }
        return Promise.resolve(new Response("{}", { status: 404 }));
      }),
    );

    const current = () => true;
    await act(async () =>
      root.render(
        <RecordingConversation
          detail={makeDetail("rec-a", true)}
          rec={makeRec(true)}
          meeting={makeMeeting({
            roomMeeting: true,
            room: { state: "ready", machine_id: "server", session_id: "room-a" },
          })}
          auth={auth}
          current={current}
          manager="assistant"
        />,
      ),
    );
    await settle(2);
    expect(signalA).toBeDefined();

    // Switch to recording B — room-a's in-flight request must be aborted.
    await act(async () =>
      root.render(
        <RecordingConversation
          detail={makeDetail("rec-b", true)}
          rec={makeRec(true)}
          meeting={makeMeeting({
            roomMeeting: true,
            room: { state: "ready", machine_id: "server", session_id: "room-b" },
          })}
          auth={auth}
          current={current}
          manager="assistant"
        />,
      ),
    );
    await settle(2);
    expect(signalA?.aborted).toBe(true);

    // Fail room-b to show an error, then switch to room-c (pending) — room-b's error must not persist.
    act(() => reqB.resolve(new Response(JSON.stringify({ error: "room B unavailable" }), { status: 500 })));
    await settle();
    expect(host.querySelector("[role=alert]")?.textContent).toContain("room B unavailable");

    await act(async () =>
      root.render(
        <RecordingConversation
          detail={makeDetail("rec-c", true)}
          rec={makeRec(true)}
          meeting={makeMeeting({
            roomMeeting: true,
            room: { state: "ready", machine_id: "server", session_id: "room-c" },
          })}
          auth={auth}
          current={current}
          manager="assistant"
        />,
      ),
    );
    await settle(2);
    expect(host.querySelector("[role=alert]")).toBeNull();
  });
});
