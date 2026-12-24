// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Session } from "../../lib/types";
import { getSession, reset } from "../../lib/store";

const mocks = vi.hoisted(() => ({
  startConversation: vi.fn(),
  navigate: vi.fn(),
  refreshAssistant: vi.fn(() => Promise.resolve()),
}));

vi.mock("../../lib/assistant-start", () => ({
  startConversation: mocks.startConversation,
}));
vi.mock("../../lib/router", async (original) => ({
  ...await original<typeof import("../../lib/router")>(),
  navigate: mocks.navigate,
}));
vi.mock("../../lib/store", async (original) => {
  const real = await original<typeof import("../../lib/store")>();
  return { ...real, refreshAssistant: mocks.refreshAssistant };
});

const { startFromStarter } = await import("./start-conversation");

describe("startFromStarter store seeding", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    reset();
  });
  afterEach(() => {
    reset();
  });

  it("seeds started.session into the store before navigating so ChatView never flashes unavailable", async () => {
    const started: Session = {
      machine_id: "devbox",
      session_id: "0cc1bb7d-8fef-45bf-a645-ea48416b0aa5",
      assistant: true,
      title: "",
      cwd: "/home/user/.persona/assistant",
      status: "working",
      state: "working",
      launcher: "claude",
    };
    mocks.startConversation.mockResolvedValueOnce({ session: started });

    let sessionAtNavigate: Session | undefined;
    mocks.navigate.mockImplementationOnce(() => {
      sessionAtNavigate = getSession(started.machine_id, started.session_id);
    });

    const starting = new Set<string>();
    const failed = vi.fn();
    const res = await startFromStarter({
      out: { text: "Check the source code", images: [] },
      wanted: () => true,
      main: false,
      assistant: { machine_id: "devbox", main: "main-1", conversations: [] } as never,
      retry: { current: null },
      starting,
      chosen: "m-work",
      from: "m-work",
      failed,
    });

    expect(failed).not.toHaveBeenCalled();
    expect(res).toEqual(started);
    expect(sessionAtNavigate).toMatchObject({
      machine_id: "devbox",
      session_id: started.session_id,
      assistant: true,
      status: "working",
      manager: "m-work",
    });
    expect(starting.has(started.session_id)).toBe(true);
    expect(mocks.navigate).toHaveBeenCalledTimes(1);
  });
});
