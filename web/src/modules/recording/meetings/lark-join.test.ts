// The Feishu meeting number field (docs/web/web.md "Meetings", Feishu meeting): what the owner types or pastes, shown in
// threes, and the 9 digits the join sends; a meeting link gives its /j/<digits>, anything else is no meeting number.
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../../../lib/api";

const apiMock = vi.hoisted(() => vi.fn());

vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  api: apiMock,
}));

const {
  cancelLark,
  groupDigits,
  joinLark,
  larkState,
  leaveLark,
  meetingDigits,
  numberField,
  pollLark,
  resetLarkForTest,
} = await import("./lark-join");

describe("meeting numbers", () => {
  it("reads 9 digits typed with spaces or dashes", () => {
    expect(meetingDigits("123456789")).toBe("123456789");
    expect(meetingDigits("123 456 789")).toBe("123456789");
    expect(meetingDigits(" 123-456-789 ")).toBe("123456789");
  });

  it("reads the number from a pasted meeting link", () => {
    expect(meetingDigits("https://vc.feishu.cn/j/123456789")).toBe("123456789");
    expect(meetingDigits("https://vc.larksuite.com/j/987654321?from=calendar")).toBe("987654321");
  });

  it("refuses anything that is no 9-digit meeting number", () => {
    expect(meetingDigits("")).toBeNull();
    expect(meetingDigits("12345678")).toBeNull();
    expect(meetingDigits("1234567890")).toBeNull();
    expect(meetingDigits("12345678a")).toBeNull();
    expect(meetingDigits("https://vc.feishu.cn/j/1234567890")).toBeNull();
    expect(meetingDigits("https://example.com/calendar/event")).toBeNull();
  });

  it("shows digits in threes as they are typed, and a link or an invitation as its number", () => {
    expect(groupDigits("123456789")).toBe("123 456 789");
    expect(numberField("1234")).toBe("123 4");
    expect(numberField("123 456 7")).toBe("123 456 7");
    expect(numberField("123-456-789")).toBe("123 456 789");
    expect(numberField("https://vc.feishu.cn/j/123456789")).toBe("123 456 789");
    expect(numberField("Meeting ID: 123 456 789")).toBe("123 456 789");
    // two numbers in the text: which one is not guessed
    expect(numberField("123 456 789 or 987 654 321")).toBe("123 456 789 or 987 654 321");
    expect(numberField("weekly sync")).toBe("weekly sync");
  });
});

describe("cancelLark and pollLark fencing", () => {
  beforeEach(() => {
    apiMock.mockReset();
    resetLarkForTest();
  });

  it("ignores in-flight pollLark responses and errors while cancelLark is pending and deduplicates repeat cancels", async () => {
    let resolvePoll!: (v: unknown) => void;
    let resolveStop!: (v: unknown) => void;

    apiMock.mockResolvedValueOnce({ state: "waiting", recording_id: "rec-1", message: "Waiting" });
    await joinLark({ meeting_no: "123456789" }, "Standup");
    expect(larkState().join?.phase).toBe("waiting");

    apiMock.mockImplementationOnce(() => new Promise((res) => { resolvePoll = res; }));
    const pollPromise = pollLark();

    apiMock.mockImplementationOnce(() => new Promise((res) => { resolveStop = res; }));
    const cancel1 = cancelLark();
    expect(larkState().join?.cancelling).toBe(true);

    // A second cancel while the first is in flight must not issue another stop POST.
    const cancel2 = await cancelLark();
    expect(cancel2).toBe(true);
    expect(apiMock).toHaveBeenCalledTimes(3); // join + poll + 1 stop

    // The earlier poll resolves while cancel is still in flight; it must not clear `cancelling`.
    resolvePoll({ state: "waiting", recording_id: "rec-1", message: "Still waiting" });
    await pollPromise;
    expect(larkState().join?.cancelling).toBe(true);
    expect(larkState().join?.phase).toBe("waiting");

    resolveStop({ state: "stopped" });
    expect(await cancel1).toBe(true);
    expect(larkState().join).toBeNull();
  });

  it("ignores a stale pollLark error while cancelLark is pending and fences stale cancelLark completions across generations", async () => {
    let rejectPoll!: (err: unknown) => void;
    let resolveStop!: (v: unknown) => void;

    apiMock.mockResolvedValueOnce({ state: "waiting", recording_id: "rec-2", message: "Waiting" });
    await joinLark({ meeting_no: "123456789" }, "Sync");

    apiMock.mockImplementationOnce(() => new Promise((_res, rej) => { rejectPoll = rej; }));
    const pollPromise = pollLark();

    apiMock.mockImplementationOnce(() => new Promise((res) => { resolveStop = res; }));
    const cancelPromise = cancelLark();
    expect(larkState().join?.cancelling).toBe(true);

    // Poll rejects with join_not_found while cancel is pending; must not clear join out from under cancel.
    rejectPoll(new ApiError(404, "not found", { error: "not found", code: "join_not_found" }));
    await pollPromise;
    expect(larkState().join?.cancelling).toBe(true);

    // Leave and rejoin the same recording before the old stop finishes.
    leaveLark();
    apiMock.mockResolvedValueOnce({ state: "waiting", recording_id: "rec-2", message: "Rejoined" });
    await joinLark({ meeting_no: "123456789" }, "Sync");

    resolveStop({ state: "stopped" });
    await cancelPromise;
    expect(larkState().join?.recordingId).toBe("rec-2");
    expect(larkState().join?.message).toBe("Rejoined");
  });
});
