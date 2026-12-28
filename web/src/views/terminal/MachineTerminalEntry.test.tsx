// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { api } from "../../lib/api";
import { navigate } from "../../lib/router";
import type { Listing } from "../../lib/terminal-panes";
import type { Machine } from "../../lib/types";
import { MachineTerminalEntry } from "./MachineTerminalEntry";

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: vi.fn(),
}));
vi.mock("../../lib/router", async (orig) => ({
  ...(await orig<typeof import("../../lib/router")>()),
  navigate: vi.fn(),
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const machineOf = (id: string, name: string): Machine => ({
  id,
  name,
  online: true,
} as Machine);

const listingOf = (workspaceId: string, cwd: string): Listing => ({
  data: {
    hosts: [
      {
        kind: "herdr",
        control: true,
        stream: true,
        new_tab: true,
        workspaces: [{ id: workspaceId, label: "App", cwd }],
        tabs: [],
        panes: [],
      },
    ],
  },
});

const button = (label: string) =>
  [...document.querySelectorAll("button")].find((el) => el.textContent?.includes(label)) as HTMLButtonElement | undefined;

beforeEach(() => {
  vi.resetAllMocks();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

describe("MachineTerminalEntry", () => {
  it("prevents rapid double-clicks before re-render from creating duplicate terminals", async () => {
    let resolveReq!: (value: { terminal: string }) => void;
    vi.mocked(api).mockImplementation(() => new Promise((r) => { resolveReq = r; }));

    await act(async () => {
      root.render(
        <MachineTerminalEntry
          target={{ mid: "m1", cwd: "/work/a", workspaceId: "w1", host: "herdr" }}
          machine={machineOf("m1", "Alpha")}
          listing={listingOf("w1", "/work/a")}
          canCreateSpace
          canOpenFolder
          retry={vi.fn()}
        />,
      );
    });

    const btn = button(t("terminal-terminalpage.new_terminal"))!;
    await act(async () => {
      btn.click();
      btn.click();
    });
    expect(api).toHaveBeenCalledTimes(1);

    await act(async () => { resolveReq({ terminal: "pane:1" }); });
    expect(navigate).toHaveBeenCalledTimes(1);
    expect(navigate).toHaveBeenCalledWith({ name: "terminal", mid: "m1", id: "pane:1", view: "terminals" }, true, {});
  });

  it("fences stale navigation and errors when switching targets while creation is in flight", async () => {
    let resolveFirst!: (value: { terminal: string }) => void;
    let resolveSecond!: (value: { terminal: string }) => void;
    vi.mocked(api)
      .mockImplementationOnce(() => new Promise((r) => { resolveFirst = r; }))
      .mockImplementationOnce(() => new Promise((r) => { resolveSecond = r; }));

    await act(async () => {
      root.render(
        <MachineTerminalEntry
          target={{ mid: "m1", cwd: "/work/a", workspaceId: "w1", host: "herdr" }}
          machine={machineOf("m1", "Alpha")}
          listing={listingOf("w1", "/work/a")}
          canCreateSpace
          canOpenFolder
          retry={vi.fn()}
        />,
      );
    });
    await act(async () => { button(t("terminal-terminalpage.new_terminal"))!.click(); });

    // Switch target to machine m2 while m1's creation request is still pending.
    await act(async () => {
      root.render(
        <MachineTerminalEntry
          target={{ mid: "m2", cwd: "/work/b", workspaceId: "w2", host: "herdr" }}
          machine={machineOf("m2", "Beta")}
          listing={listingOf("w2", "/work/b")}
          canCreateSpace
          canOpenFolder
          retry={vi.fn()}
        />,
      );
    });

    // User can immediately start a terminal on m2 without being blocked by m1's abandoned request.
    await act(async () => { button(t("terminal-terminalpage.new_terminal"))!.click(); });
    expect(api).toHaveBeenCalledTimes(2);

    // Late resolution from m1 must not hijack navigation away from m2.
    await act(async () => { resolveFirst({ terminal: "pane:stale-m1" }); });
    expect(navigate).not.toHaveBeenCalled();

    // Resolving m2 navigates to m2's terminal.
    await act(async () => { resolveSecond({ terminal: "pane:fresh-m2" }); });
    expect(navigate).toHaveBeenCalledTimes(1);
    expect(navigate).toHaveBeenCalledWith({ name: "terminal", mid: "m2", id: "pane:fresh-m2", view: "terminals" }, true, {});
  });

  it("clears stale error when switching targets and ignores late rejections from a previous target", async () => {
    let rejectFirst!: (err: Error) => void;
    vi.mocked(api).mockImplementationOnce(() => new Promise((_r, rej) => { rejectFirst = rej; }));

    await act(async () => {
      root.render(
        <MachineTerminalEntry
          target={{ mid: "m1", cwd: "/work/a", workspaceId: "w1", host: "herdr" }}
          machine={machineOf("m1", "Alpha")}
          listing={listingOf("w1", "/work/a")}
          canCreateSpace
          canOpenFolder
          retry={vi.fn()}
        />,
      );
    });
    await act(async () => { button(t("terminal-terminalpage.new_terminal"))!.click(); });

    await act(async () => {
      root.render(
        <MachineTerminalEntry
          target={{ mid: "m2", cwd: "/work/b", workspaceId: "w2", host: "herdr" }}
          machine={machineOf("m2", "Beta")}
          listing={listingOf("w2", "/work/b")}
          canCreateSpace
          canOpenFolder
          retry={vi.fn()}
        />,
      );
    });
    await act(async () => { rejectFirst(new Error("m1 failed")); });
    expect(document.querySelector('[role="alert"]')).toBeNull();
  });
});
