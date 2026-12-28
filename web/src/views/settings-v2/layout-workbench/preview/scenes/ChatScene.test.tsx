// @vitest-environment jsdom
import { renderToStaticMarkup } from "react-dom/server";
import { expect, it, vi } from "vitest";
import type { PublicPlacements } from "../../../../../lib/ui-placements-client";
import {
  uIPlacementEntryVariantID, uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision,
  uIPlacementScope, uIPlacementSlotID, type UIPlacementBucket,
} from "../../../../../lib/ui-placements-wire";
import { resolveComposerLayout } from "../../../../chat/composer-layout/resolve";
import {
  MESSAGE_FOOTER_DEFAULTS,
  MESSAGE_FOOTER_ENTRY_IDS,
  resolveMessageFooterPlacements,
} from "../../../../chat/message-footer-placements";
import { createWorkbenchProjection, selectFeedDomains, withNavigationPreferences } from "../../projection";
import { ChatScene } from "./ChatScene";

it.each(["regular", "compact"] as const)("uses the runtime's negotiated %s docks and remembers hidden slots", (factor) => {
  const scope = uIPlacementScope(`web:${factor}`);
  const region_id = uIPlacementRegionID("core/composer.actions");
  const inside = uIPlacementSlotID("in-composer");
  const bottom = uIPlacementSlotID("bottom-bar");
  const meter = uIPlacementID("core/composer.context-meter");
  const ring = uIPlacementEntryVariantID("ring");
  const binding = { hosts: ["web"] };
  const sheet: UIPlacementBucket[] = [{ scope, region_id, entries: [
    { id: uIPlacementID("core/composer.model"), binding, visibility: "pinned", slot: bottom, variant: uIPlacementEntryVariantID("compact") },
    { id: meter, binding, visibility: "pinned", slot: inside, variant: ring },
    { id: uIPlacementID("core/composer.status-source"), binding, visibility: "hidden", slot: inside },
    { id: uIPlacementID("core/composer.status-quota"), binding, visibility: "more", slot: bottom },
  ] }];
  const choice = { scope, region_id, id: meter, slots: [inside, bottom], variants: [ring] };
  const source: PublicPlacements = {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
      revision: uIPlacementRevision("revision"), baseline: sheet, overrides: [],
    },
    effective: sheet,
    recommendation: { digest: "catalog", baseline: sheet, entry_choices: [choice] },
  };
  const { regionsById, resolvedRegions } = withNavigationPreferences(createWorkbenchProjection(source)(scope, factor), [], false);
  const actions = regionsById.get(region_id)!;
  expect(actions.composerLayout).toEqual(resolveComposerLayout(source, factor));
  expect(actions.items.find(({ item }) => item.id === meter)?.entryChoices).toEqual(choice);
  expect(regionsById.get("core/composer.status-bar")!.items).toEqual([]);
  expect(selectFeedDomains(resolvedRegions, "all").flatMap(({ regions }) => regions.map(({ region }) => region.id)))
    .not.toContain("core/composer.status-bar");
  const scene = document.createElement("div");
  scene.innerHTML = renderToStaticMarkup(<ChatScene formFactor={factor} chatLogicalWidth={factor === "regular" ? 820 : 360}
    regionsById={regionsById} activeRegionId={region_id} focusedItemId={null} showHidden
    onSelectZone={vi.fn()} onSelectItem={vi.fn()} />);
  const bar = scene.querySelector('[data-testid="uil-preview-composer-status-bar"]')!;
  expect(bar.querySelector('[data-ui-placement="core/composer.model"]')).not.toBeNull();
  expect(bar.querySelector("[data-pill-effort]")).toBeNull();
  expect(scene.querySelector('[data-context-variant="ring"]')).not.toBeNull();
  expect(scene.querySelector('[data-ui-ghost="true"][data-ui-placement="core/composer.status-source"]')).not.toBeNull();
  expect(bar.querySelector('[data-context-variant], [data-ui-ghost="true"]')).toBeNull();
  expect(scene.querySelector('[data-ui-placement="core/composer.status-quota"]')).toBeNull();
});

it("renders core/message.background-activity as a clean redirect anchor to the Background & Timeline scene without legacy expanded preview (#37328 Slice 3)", async () => {
  const { act } = await import("react");
  const { createRoot } = await import("react-dom/client");
  const { initI18n, t } = await import("../../../../../i18n");
  const scope = uIPlacementScope("web:regular");
  const region_id = uIPlacementRegionID("core/message.process-blocks");
  const bgId = uIPlacementID("core/message.background-activity");
  const binding = { hosts: ["web"] };
  const buildRegions = (visibility: "hidden" | "pinned") => {
    const sheet: UIPlacementBucket[] = [{
      scope,
      region_id,
      entries: [
        { id: bgId, binding, visibility },
        { id: uIPlacementID("core/message.thinking-block"), binding, visibility: "pinned" },
        { id: uIPlacementID("core/message.work-steps"), binding, visibility: "pinned" },
        { id: uIPlacementID("core/message.answer-body"), binding, visibility: "pinned" },
        { id: uIPlacementID("core/message.turn-sources"), binding, visibility: "pinned" },
        { id: uIPlacementID("core/message.turn-changes"), binding, visibility: "pinned" },
      ],
    }];
    const source: PublicPlacements = {
      layout: {
        owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
        revision: uIPlacementRevision("rev-bg"),
        baseline: sheet,
        overrides: [],
      },
      effective: sheet,
      recommendation: { digest: "catalog", baseline: sheet },
    };
    return withNavigationPreferences(createWorkbenchProjection(source)(scope, "regular"), [], false).regionsById;
  };

  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  const onSelectItem = vi.fn();
  try {
    for (const lang of ["zh-Hans", "en", "ja"] as const) {
      await initI18n(lang);
      for (const visibility of ["hidden", "pinned"] as const) {
        await act(async () => {
          root.render(
            <ChatScene
              formFactor="regular"
              chatLogicalWidth={820}
              regionsById={buildRegions(visibility)}
              activeRegionId={region_id}
              focusedItemId={null}
              showHidden={false}
              onSelectZone={vi.fn()}
              onSelectItem={onSelectItem}
            />,
          );
        });
        const anchorBtn = host.querySelector<HTMLButtonElement>('[data-testid="uil-preview-background-activity"]')!;
        expect(anchorBtn, `${lang}:${visibility}`).not.toBeNull();
        expect(anchorBtn.dataset.bgActivityRedirect).toBe("true");
        expect(anchorBtn.textContent).toContain(t("settings-ui-layout.timeline_redirect_anchor_label"));
        expect(anchorBtn.textContent).toContain(t("settings-ui-layout.timeline_redirect_anchor_action"));
        expect(host.querySelector('[data-testid="uil-preview-background-activity-expanded"]')).toBeNull();

        await act(async () => { anchorBtn.click(); });
        expect(onSelectItem).toHaveBeenLastCalledWith("core/message.process-blocks", "core/message.background-activity", anchorBtn);
      }
    }
  } finally {
    act(() => root.unmount());
    host.remove();
    await initI18n("zh-Hans");
  }
});

it("counts all pinned footer actions before context filtering and collapses unadopted defaults under a zero limit", async () => {
  const { act } = await import("react");
  const { createRoot } = await import("react-dom/client");
  const { initI18n, t } = await import("../../../../../i18n");
  await initI18n("en");
  const scope = uIPlacementScope("web:regular");
  const regionId = uIPlacementRegionID("core/message.footer");
  const binding = { hosts: ["web"] };
  const buildSource = (adopted: readonly string[], limit: number): PublicPlacements => {
    const bucket: UIPlacementBucket = {
      scope,
      region_id: regionId,
      limit,
      entries: adopted.map((id) => ({ id: uIPlacementID(id), binding, visibility: "pinned" })),
    };
    return {
      layout: {
        owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
        revision: uIPlacementRevision("rev-footer-limit"),
        baseline: [bucket],
        overrides: [],
      },
      effective: [bucket],
      recommendation: {
        digest: "footer-defaults",
        baseline: [{
          scope,
          region_id: regionId,
          entries: MESSAGE_FOOTER_ENTRY_IDS.map((id) => ({
            id: uIPlacementID(id),
            binding,
            visibility: MESSAGE_FOOTER_DEFAULTS[id],
          })),
        }],
      },
    };
  };
  const renderFooter = (source: PublicPlacements) => {
    const { regionsById } = withNavigationPreferences(createWorkbenchProjection(source)(scope, "regular"), [], false);
    const scene = document.createElement("div");
    scene.innerHTML = renderToStaticMarkup(
      <ChatScene
        formFactor="regular"
        chatLogicalWidth={820}
        regionsById={regionsById}
        activeRegionId={regionId}
        focusedItemId={null}
        showHidden={false}
        onSelectZone={vi.fn()}
        onSelectItem={vi.fn()}
      />,
    );
    return scene.querySelector<HTMLElement>('[data-uil-slot="core/message.footer"]')!;
  };

  // translate is inactive on the sample reply and leaves the inline bar only after it has spent the fourth slot,
  // spilling the fifth non-exempt button (pin) while core/message.turn-usage stays pinned and exempt from the cap.
  const fullAdoption = buildSource([
    "core/message.copy", "core/message.fork", "core/message.quote",
    "core/message.translate", "core/message.turn-usage", "core/message.pin",
  ], 4);
  const fullResolved = resolveMessageFooterPlacements(fullAdoption, "regular");
  expect(fullResolved.visibility["core/message.pin"]).toBe("more");
  expect(fullResolved.visibility["core/message.turn-usage"]).toBe("pinned");
  const fullFooter = renderFooter(fullAdoption);
  expect(fullFooter.querySelector('[data-ui-placement="core/message.pin"]')).toBeNull();
  expect(fullFooter.querySelector('[data-ui-placement="core/message.turn-usage"]')).not.toBeNull();
  expect(fullFooter.querySelector('[data-ui-placement="core/message.copy"]')).not.toBeNull();

  // With limit 0 every pinned button—adopted or not—spills into More, while core/message.turn-usage stays inline
  // and is omitted from the preview More menu, matching resolveMessageFooterPlacements and ReplyBar.
  const partialAdoption = buildSource(["core/message.copy"], 0);
  const partialResolved = resolveMessageFooterPlacements(partialAdoption, "regular");
  expect(partialResolved.visibility["core/message.copy"]).toBe("more");
  expect(partialResolved.visibility["core/message.fork"]).toBe("more");
  expect(partialResolved.visibility["core/message.quote"]).toBe("more");
  expect(partialResolved.visibility["core/message.turn-usage"]).toBe("pinned");
  const partialFooter = renderFooter(partialAdoption);
  expect(partialFooter.querySelector('[data-ui-placement="core/message.copy"]')).toBeNull();
  expect(partialFooter.querySelector('[data-ui-placement="core/message.fork"]')).toBeNull();
  expect(partialFooter.querySelector('[data-ui-placement="core/message.quote"]')).toBeNull();
  expect(partialFooter.querySelector('[data-ui-placement="core/message.turn-usage"]')).not.toBeNull();

  // Verify the spilled unadopted defaults (e.g. fork, quote) are reachable in the preview More menu,
  // and core/message.turn-usage is never listed in More.
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  try {
    const { regionsById } = withNavigationPreferences(createWorkbenchProjection(partialAdoption)(scope, "regular"), [], false);
    await act(async () => {
      root.render(
        <ChatScene
          formFactor="regular"
          chatLogicalWidth={820}
          regionsById={regionsById}
          activeRegionId={regionId}
          focusedItemId={null}
          showHidden={false}
          onSelectZone={vi.fn()}
          onSelectItem={vi.fn()}
        />,
      );
    });
    const moreBtn = host.querySelector<HTMLButtonElement>('[data-uil-slot="core/message.more"] button')!;
    await act(async () => { moreBtn.click(); });
    const menuLabels = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((el) => el.textContent);
    expect(menuLabels).toContain(t("settings-ui-layout.item_msg_copy"));
    expect(menuLabels).toContain(t("settings-ui-layout.item_msg_branch"));
    expect(menuLabels).toContain(t("settings-ui-layout.item_msg_quote"));
    expect(menuLabels).not.toContain(t("settings-ui-layout.item_msg_usage"));
  } finally {
    act(() => root.unmount());
    host.remove();
    await initI18n("zh-Hans");
  }
});

it.each(["regular", "compact"] as const)(
  "exempts core/message.turn-usage from limit in ChatScene preview without spending a slot or listing it in More (%s)",
  async (formFactor) => {
    const { act } = await import("react");
    const { createRoot } = await import("react-dom/client");
    const { initI18n, t } = await import("../../../../../i18n");
    await initI18n("en");
    const scope = uIPlacementScope(`web:${formFactor}`);
    const regionId = uIPlacementRegionID("core/message.footer");
    const binding = { hosts: ["web"] };
    const chatLogicalWidth = formFactor === "regular" ? 820 : 360;

    const buildFooterSnapshot = (opts: {
      entries: Array<{ id: string; visibility: "pinned" | "more" | "hidden" }>;
      limit: number;
      order?: readonly string[];
    }): PublicPlacements => {
      const bucket: UIPlacementBucket = {
        scope,
        region_id: regionId,
        limit: opts.limit,
        ...(opts.order ? { order: opts.order.map(uIPlacementID) } : {}),
        entries: opts.entries.map(({ id, visibility }) => ({ id: uIPlacementID(id), binding, visibility })),
      };
      return {
        layout: {
          owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
          revision: uIPlacementRevision(`rev-usage-preview-${formFactor}-${opts.limit}`),
          baseline: [bucket],
          overrides: [],
        },
        effective: [bucket],
        recommendation: {
          digest: "footer-usage-rec",
          baseline: [{
            scope,
            region_id: regionId,
            entries: MESSAGE_FOOTER_ENTRY_IDS.map((id) => ({
              id: uIPlacementID(id),
              binding,
              visibility: MESSAGE_FOOTER_DEFAULTS[id],
            })),
          }],
        },
      };
    };

    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const renderAndOpenMore = async (source: PublicPlacements) => {
      const { regionsById } = withNavigationPreferences(createWorkbenchProjection(source)(scope, formFactor), [], false);
      await act(async () => {
        root.render(
          <ChatScene
            formFactor={formFactor}
            chatLogicalWidth={chatLogicalWidth}
            regionsById={regionsById}
            activeRegionId={regionId}
            focusedItemId={null}
            showHidden={false}
            onSelectZone={vi.fn()}
            onSelectItem={vi.fn()}
          />,
        );
      });
      const footer = host.querySelector<HTMLElement>('[data-uil-slot="core/message.footer"]')!;
      const moreBtn = host.querySelector<HTMLButtonElement>('[data-uil-slot="core/message.more"] button')!;
      await act(async () => { moreBtn.click(); });
      const menuLabels = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((el) => el.textContent);
      // Close menu before next render.
      await act(async () => { moreBtn.click(); });
      return { footer, menuLabels };
    };

    try {
      const usageLabel = t("settings-ui-layout.item_msg_usage");

      // 1. Adopted turn-usage at limit 0: stays inline and never appears in More.
      const adoptedZero = await renderAndOpenMore(buildFooterSnapshot({
        entries: [
          { id: "core/message.copy", visibility: "pinned" },
          { id: "core/message.fork", visibility: "pinned" },
          { id: "core/message.turn-usage", visibility: "pinned" },
        ],
        limit: 0,
      }));
      expect(adoptedZero.footer.querySelector('[data-ui-placement="core/message.turn-usage"]')).not.toBeNull();
      expect(adoptedZero.footer.querySelector('[data-ui-placement="core/message.copy"]')).toBeNull();
      expect(adoptedZero.menuLabels).toContain(t("settings-ui-layout.item_msg_copy"));
      expect(adoptedZero.menuLabels).not.toContain(usageLabel);

      // 2. Unadopted turn-usage at limit 0 (only copy adopted): stays inline and never appears in More.
      const unadoptedZero = await renderAndOpenMore(buildFooterSnapshot({
        entries: [{ id: "core/message.copy", visibility: "pinned" }],
        limit: 0,
      }));
      expect(unadoptedZero.footer.querySelector('[data-ui-placement="core/message.turn-usage"]')).not.toBeNull();
      expect(unadoptedZero.footer.querySelector('[data-ui-placement="core/message.copy"]')).toBeNull();
      expect(unadoptedZero.footer.querySelector('[data-ui-placement="core/message.fork"]')).toBeNull();
      expect(unadoptedZero.menuLabels).not.toContain(usageLabel);

      // 3. Intermediate limit 2 with turn-usage ordered first: turn-usage does NOT spend a slot,
      // so both copy and fork remain exposed inline while quote spills to More.
      const midOrdered = await renderAndOpenMore(buildFooterSnapshot({
        entries: [
          { id: "core/message.turn-usage", visibility: "pinned" },
          { id: "core/message.copy", visibility: "pinned" },
          { id: "core/message.fork", visibility: "pinned" },
          { id: "core/message.quote", visibility: "pinned" },
        ],
        order: ["core/message.turn-usage", "core/message.copy", "core/message.fork", "core/message.quote"],
        limit: 2,
      }));
      expect(midOrdered.footer.querySelector('[data-ui-placement="core/message.turn-usage"]')).not.toBeNull();
      expect(midOrdered.footer.querySelector('[data-ui-placement="core/message.copy"]')).not.toBeNull();
      expect(midOrdered.footer.querySelector('[data-ui-placement="core/message.fork"]')).not.toBeNull();
      expect(midOrdered.footer.querySelector('[data-ui-placement="core/message.quote"]')).toBeNull();
      expect(midOrdered.menuLabels).toContain(t("settings-ui-layout.item_msg_quote"));
      expect(midOrdered.menuLabels).not.toContain(usageLabel);

      // 4. Explicit hidden hides turn-usage inline and keeps it out of More under both limit 0 and limit 2.
      for (const limit of [0, 2]) {
        const hiddenSnap = await renderAndOpenMore(buildFooterSnapshot({
          entries: [
            { id: "core/message.copy", visibility: "pinned" },
            { id: "core/message.turn-usage", visibility: "hidden" },
          ],
          limit,
        }));
        expect(hiddenSnap.footer.querySelector('[data-ui-placement="core/message.turn-usage"]')).toBeNull();
        expect(hiddenSnap.menuLabels).not.toContain(usageLabel);
      }

      // 5. Even when turn-usage is set to "more", preview More menu omits it to match ReplyBar.
      const explicitMore = await renderAndOpenMore(buildFooterSnapshot({
        entries: [
          { id: "core/message.copy", visibility: "pinned" },
          { id: "core/message.turn-usage", visibility: "more" },
        ],
        limit: 2,
      }));
      expect(explicitMore.footer.querySelector('[data-ui-placement="core/message.turn-usage"]')).toBeNull();
      expect(explicitMore.menuLabels).not.toContain(usageLabel);
    } finally {
      act(() => root.unmount());
      host.remove();
      await initI18n("zh-Hans");
    }
  },
);

it("keeps all task-tray capsules visible in ChatScene even when a saved limit is present", async () => {
  const { initI18n } = await import("../../../../../i18n");
  await initI18n("en");
  const scope = uIPlacementScope("web:regular");
  const regionId = uIPlacementRegionID("core/conversation.task-tray");
  const binding = { hosts: ["web"] };
  const capsuleIds = [
    "core/conversation.task-tray-needs",
    "core/conversation.task-tray-running",
    "core/conversation.task-tray-verify",
    "core/conversation.task-tray-finished",
  ];
  for (const limit of [0, 1]) {
    const bucket: UIPlacementBucket = {
      scope,
      region_id: regionId,
      limit,
      entries: [
        { id: uIPlacementID("core/conversation.task-tray-bar"), binding, visibility: "pinned" },
        ...capsuleIds.map((id) => ({ id: uIPlacementID(id), binding, visibility: "pinned" as const })),
      ],
    };
    const source: PublicPlacements = {
      layout: {
        owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
        revision: uIPlacementRevision(`rev-tray-${limit}`),
        baseline: [bucket],
        overrides: [],
      },
      effective: [bucket],
      recommendation: { digest: "tray-rec", baseline: [bucket] },
    };
    const { regionsById } = withNavigationPreferences(createWorkbenchProjection(source)(scope, "regular"), [], false);
    expect(regionsById.get(regionId)?.region.limitConfig).toBeUndefined();
    const scene = document.createElement("div");
    scene.innerHTML = renderToStaticMarkup(
      <ChatScene
        formFactor="regular"
        chatLogicalWidth={820}
        regionsById={regionsById}
        activeRegionId={regionId}
        focusedItemId={null}
        showHidden={false}
        onSelectZone={vi.fn()}
        onSelectItem={vi.fn()}
      />,
    );
    const tray = scene.querySelector<HTMLElement>('[data-uil-slot="core/conversation.task-tray"]')!;
    for (const id of capsuleIds) {
      expect(tray.querySelector(`[data-ui-placement="${id}"]`), `limit=${limit} ${id}`).not.toBeNull();
    }
  }
  await initI18n("zh-Hans");
});

it("renders core/message.turn-memory at its configured vertical position in ChatScene preview (pinned, hidden, and ghost)", async () => {
  const { initI18n } = await import("../../../../../i18n");
  await initI18n("en");
  const scope = uIPlacementScope("web:regular");
  const regionId = uIPlacementRegionID("core/message.process-blocks");
  const binding = { hosts: ["web"] };
  const buildSource = (visibility: "pinned" | "hidden", orderOverride?: readonly string[]): PublicPlacements => {
    const baseline: UIPlacementBucket[] = [{
      scope,
      region_id: regionId,
      entries: [
        { id: uIPlacementID("core/message.background-activity"), binding, visibility: "hidden" },
        { id: uIPlacementID("core/message.turn-memory"), binding, visibility },
        { id: uIPlacementID("core/message.thinking-block"), binding, visibility: "pinned" },
        { id: uIPlacementID("core/message.work-steps"), binding, visibility: "pinned" },
        { id: uIPlacementID("core/message.answer-body"), binding, visibility: "pinned" },
        { id: uIPlacementID("core/message.turn-sources"), binding, visibility: "pinned" },
        { id: uIPlacementID("core/message.turn-changes"), binding, visibility: "pinned" },
      ],
    }];
    const overrides: UIPlacementBucket[] = orderOverride ? [{
      scope,
      region_id: regionId,
      order: orderOverride.map(uIPlacementID),
    }] : [];
    return {
      layout: {
        owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
        revision: uIPlacementRevision(`rev-turn-memory-${visibility}`),
        baseline,
        overrides,
      },
      recommendation: { digest: "catalog", baseline },
    };
  };
  const renderScene = (source: PublicPlacements, showHidden: boolean) => {
    const { regionsById } = withNavigationPreferences(createWorkbenchProjection(source)(scope, "regular"), [], false);
    const scene = document.createElement("div");
    scene.innerHTML = renderToStaticMarkup(
      <ChatScene
        formFactor="regular"
        chatLogicalWidth={820}
        regionsById={regionsById}
        activeRegionId={regionId}
        focusedItemId={null}
        showHidden={showHidden}
        onSelectZone={vi.fn()}
        onSelectItem={vi.fn()}
      />,
    );
    return scene.querySelector<HTMLElement>('[data-testid="uil-preview-process-blocks"]')!;
  };

  const reordered = [
    "core/message.answer-body",
    "core/message.turn-memory",
    "core/message.thinking-block",
    "core/message.work-steps",
    "core/message.turn-sources",
    "core/message.turn-changes",
  ];

  // 1. Pinned + reordered via real layout projection (no precomputed effective): renders once after answer-body and before thinking-block.
  const pinnedBlocks = renderScene(buildSource("pinned", reordered), false);
  const answerEl = pinnedBlocks.querySelector<HTMLElement>('[data-ui-placement="core/message.answer-body"]')!;
  const memoryEl = pinnedBlocks.querySelector<HTMLElement>('[data-ui-placement="core/message.turn-memory"]')!;
  const thinkingEl = pinnedBlocks.querySelector<HTMLElement>('[data-ui-placement="core/message.thinking-block"]')!;
  expect(pinnedBlocks.querySelectorAll('[data-ui-placement="core/message.turn-memory"]')).toHaveLength(1);
  expect(pinnedBlocks.dataset.processBlockOrder).toBe(reordered.join(","));
  expect(Boolean(answerEl.compareDocumentPosition(memoryEl) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
  expect(Boolean(memoryEl.compareDocumentPosition(thinkingEl) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);

  // 2. Hidden + order-only override: omitted when showHidden=false, rendered as ghost at the reordered slot when showHidden=true.
  const hiddenSource = buildSource("hidden", reordered);
  const hiddenBlocks = renderScene(hiddenSource, false);
  expect(hiddenBlocks.querySelectorAll('[data-ui-placement="core/message.turn-memory"]')).toHaveLength(0);

  const ghostBlocks = renderScene(hiddenSource, true);
  const ghostAnswer = ghostBlocks.querySelector<HTMLElement>('[data-ui-placement="core/message.answer-body"]')!;
  const ghostMemory = ghostBlocks.querySelector<HTMLElement>('[data-ui-placement="core/message.turn-memory"]')!;
  const ghostThinking = ghostBlocks.querySelector<HTMLElement>('[data-ui-placement="core/message.thinking-block"]')!;
  expect(ghostBlocks.querySelectorAll('[data-ui-placement="core/message.turn-memory"]')).toHaveLength(1);
  expect(ghostMemory.dataset.uiGhost).toBe("true");
  expect(Boolean(ghostAnswer.compareDocumentPosition(ghostMemory) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
  expect(Boolean(ghostMemory.compareDocumentPosition(ghostThinking) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);

  await initI18n("zh-Hans");
});
