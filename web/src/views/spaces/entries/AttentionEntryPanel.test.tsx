// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AttentionReply } from "../../../lib/space-entries";
import * as entries from "../../../lib/space-entries";
import { AttentionEntryPanel } from "./AttentionEntryPanel";

vi.mock("../../../lib/space-entries", async (orig) => {
  const actual = await orig<typeof import("../../../lib/space-entries")>();
  return {
    ...actual,
    getAttention: vi.fn(),
    setAttention: vi.fn(),
  };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const replyOf = (mode: "normal" | "fragment" | "immersive" | "quiet"): AttentionReply => ({
  attention: {
    mode,
    until: mode === "normal" ? undefined : new Date(Date.now() + 3_600_000).toISOString(),
  },
  modes: ["normal", "fragment", "immersive", "quiet"],
  can_write: true,
  max_minutes: 1440,
});

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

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

describe("AttentionEntryPanel", () => {
  it("prevents rapid double-clicks on apply from sending duplicate setAttention requests", async () => {
    let resolveApply!: (reply: AttentionReply) => void;
    vi.mocked(entries.getAttention).mockResolvedValue(replyOf("normal"));
    vi.mocked(entries.setAttention).mockImplementation(() => new Promise<AttentionReply>((r) => { resolveApply = r; }));

    await act(async () => {
      root.render(<AttentionEntryPanel slug="alpha" spaceTitle="Alpha" />);
    });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="space-attention-mode-quiet"]')!.click();
    });
    const applyBtn = host.querySelector<HTMLButtonElement>('[data-testid="space-attention-apply"]')!;
    await act(async () => {
      applyBtn.click();
      applyBtn.click();
    });
    expect(entries.setAttention).toHaveBeenCalledTimes(1);

    resolveApply(replyOf("quiet"));
    await flush();
  });

  it("ignores stale getAttention responses that settle out of order after a retry", async () => {
    let resolveFirst!: (reply: AttentionReply) => void;
    let resolveSecond!: (reply: AttentionReply) => void;
    vi.mocked(entries.getAttention)
      .mockRejectedValueOnce(new Error("temporary"))
      .mockImplementationOnce(() => new Promise<AttentionReply>((r) => { resolveFirst = r; }))
      .mockImplementationOnce(() => new Promise<AttentionReply>((r) => { resolveSecond = r; }));

    await act(async () => {
      root.render(<AttentionEntryPanel slug="alpha" spaceTitle="Alpha" />);
    });
    await flush();

    // Retry once (slow), then trigger a second retry (fast) before the first settles.
    const retryBtn = host.querySelector<HTMLButtonElement>('[data-testid="space-entry-error-attention"] button')!;
    await act(async () => {
      retryBtn.click();
      retryBtn.click();
    });

    resolveSecond(replyOf("immersive"));
    await flush();
    expect(host.querySelector('[data-testid="space-attention-mode-immersive"]')?.getAttribute("aria-checked")).toBe("true");

    // Earlier slow load resolves with "quiet" and must not overwrite "immersive".
    resolveFirst(replyOf("quiet"));
    await flush();
    expect(host.querySelector('[data-testid="space-attention-mode-immersive"]')?.getAttribute("aria-checked")).toBe("true");
  });

  it("suppresses onMutated when setAttention settles after unmount or space switch", async () => {
    let resolveApply!: (reply: AttentionReply) => void;
    const onMutated = vi.fn();
    vi.mocked(entries.getAttention).mockResolvedValue(replyOf("normal"));
    vi.mocked(entries.setAttention).mockImplementation(() => new Promise<AttentionReply>((r) => { resolveApply = r; }));

    await act(async () => {
      root.render(<AttentionEntryPanel slug="alpha" spaceTitle="Alpha" onMutated={onMutated} />);
    });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="space-attention-mode-immersive"]')!.click();
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="space-attention-apply"]')!.click();
    });

    act(() => root.unmount());
    resolveApply(replyOf("immersive"));
    await flush();
    expect(onMutated).not.toHaveBeenCalled();
  });
});
