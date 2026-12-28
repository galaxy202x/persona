// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Capture } from "../../../lib/space-entries";
import * as entries from "../../../lib/space-entries";
import { CaptureEntryPanel } from "./CaptureEntryPanel";

vi.mock("../../../lib/space-entries", async (orig) => {
  const actual = await orig<typeof import("../../../lib/space-entries")>();
  return {
    ...actual,
    listCaptures: vi.fn(),
    createCapture: vi.fn(),
  };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const captureOf = (id: string, text: string): Capture => ({
  id,
  client_id: `c-${id}`,
  created_at: "2026-12-05T10:00:00Z",
  source: "web",
  kind: "text",
  text,
  status: "new",
  categories: [],
  tagged: true,
});

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

const typeInto = (node: HTMLInputElement | HTMLTextAreaElement, value: string) =>
  act(async () => {
    const proto = node instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
    Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(node, value);
    node.dispatchEvent(new Event("input", { bubbles: true }));
  });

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

describe("CaptureEntryPanel", () => {
  it("prevents rapid double-submit via button clicks or Enter key from creating duplicate captures", async () => {
    let resolveCreate!: (cap: Capture) => void;
    vi.mocked(entries.listCaptures).mockResolvedValue([]);
    vi.mocked(entries.createCapture).mockImplementation(() => new Promise<Capture>((r) => { resolveCreate = r; }));

    await act(async () => {
      root.render(<CaptureEntryPanel slug="alpha" spaceTitle="Alpha" />);
    });
    await flush();

    // Switch to URL kind and hit Enter twice plus click submit while the first request is in flight.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="space-capture-kind-url"]')!.click();
    });
    const urlInput = host.querySelector<HTMLInputElement>('[data-testid="space-capture-url"]')!;
    await typeInto(urlInput, "https://example.com/item");

    const submitBtn = host.querySelector<HTMLButtonElement>('[data-testid="space-capture-submit"]')!;
    await act(async () => {
      urlInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
      urlInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
      submitBtn.click();
    });
    expect(entries.createCapture).toHaveBeenCalledTimes(1);

    resolveCreate(captureOf("cap-new", "https://example.com/item"));
    await flush();
  });

  it("ignores stale initial listCaptures response that resolves after a newer post-submit reload", async () => {
    let resolveInitial!: (caps: Capture[]) => void;
    let resolveAfterSubmit!: (caps: Capture[]) => void;
    vi.mocked(entries.listCaptures)
      .mockImplementationOnce(() => new Promise<Capture[]>((r) => { resolveInitial = r; }))
      .mockImplementationOnce(() => new Promise<Capture[]>((r) => { resolveAfterSubmit = r; }));
    vi.mocked(entries.createCapture).mockResolvedValue(captureOf("cap-2", "Fresh note"));

    await act(async () => {
      root.render(<CaptureEntryPanel slug="alpha" spaceTitle="Alpha" />);
    });

    await typeInto(host.querySelector<HTMLTextAreaElement>('[data-testid="space-capture-text"]')!, "Fresh note");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="space-capture-submit"]')!.click();
    });
    await flush();

    resolveAfterSubmit([captureOf("cap-2", "Fresh note")]);
    await flush();
    expect(host.textContent).toContain("Fresh note");

    // Stale initial list resolves later and must not overwrite the newer list.
    resolveInitial([captureOf("cap-old", "Stale note")]);
    await flush();
    expect(host.textContent).toContain("Fresh note");
    expect(host.textContent).not.toContain("Stale note");
  });

  it("suppresses onMutated and draft clearing when createCapture settles after unmount or space switch", async () => {
    let resolveCreate!: (cap: Capture) => void;
    const onMutated = vi.fn();
    vi.mocked(entries.listCaptures).mockResolvedValue([]);
    vi.mocked(entries.createCapture).mockImplementation(() => new Promise<Capture>((r) => { resolveCreate = r; }));

    await act(async () => {
      root.render(<CaptureEntryPanel slug="alpha" spaceTitle="Alpha" onMutated={onMutated} />);
    });
    await flush();

    await typeInto(host.querySelector<HTMLTextAreaElement>('[data-testid="space-capture-text"]')!, "Alpha note");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="space-capture-submit"]')!.click();
    });

    // Switch space and start typing a new note before alpha's create resolves.
    await act(async () => {
      root.render(<CaptureEntryPanel slug="beta" spaceTitle="Beta" onMutated={onMutated} />);
    });
    await flush();
    await typeInto(host.querySelector<HTMLTextAreaElement>('[data-testid="space-capture-text"]')!, "Beta draft");

    resolveCreate(captureOf("cap-alpha", "Alpha note"));
    await flush();
    expect(onMutated).not.toHaveBeenCalled();
    expect(host.querySelector<HTMLTextAreaElement>('[data-testid="space-capture-text"]')!.value).toBe("Beta draft");
  });
});
