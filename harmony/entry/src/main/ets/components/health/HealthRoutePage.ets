import { Colors } from '../../design/Colors';
import { PhoneStyle } from '../../design/PhoneStyle';
import { Tokens } from '../../design/Tokens';
import { tr } from '../../design/Strings';
import type { ExtensionConversationHost } from '../../core/ExtensionConversation';
import {
  HEALTH_EXTENSION_HOME_UI_ID,
  HEALTH_EXTENSION_ID,
  hasHealthExtensionHomeSlot,
  healthExtensionScopeMatchesDefault,
  isHealthRouteTabAvailable,
  parseHealthExtensionHomeFromSlotsPayload,
  resolveHealthRouteDefaultTab,
  resolveHealthRouteMode,
  supportsExtensionUISlots
} from '../../core/HealthRouteResolver';
import type { HealthRouteMode, HealthRouteTab } from '../../core/HealthRouteResolver';
import { workspaceHorizontalPadding } from '../../core/WorkspaceGrid';
import { ClientModel } from '../../models/ClientModel';
import { extensionSlotsPath } from '../../models/Compatibility';
import { ExtensionNavigation } from '../../models/ExtensionNavigation';
import type { ExtensionUINavigationEffect } from '../../models/ExtensionUI';
import { ResourceRow, Wire } from '../../models/Wire';
import { Haptics } from '../../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../../platform/NativeEnvironment';
import { ExtensionPage } from '../ExtensionPage';
import { HealthWorkspacePage } from '../HealthWorkspacePage';
import { HealthReadOnlyHistorySection } from './HealthReadOnlyHistorySection';
import { HealthSyncSettingsCard } from './HealthSyncSettingsCard';

const EXTENSION_HOME_TABS: readonly HealthRouteTab[] = ['extension_home', 'workspace', 'history'];

/**
 * Health route host (#41710):
 * - Takes over with the `extensions/health` `home` declarative `ExtensionPage` when active on the
 *   default Manager while retaining companion access to `HealthWorkspacePage` (8-item / 32 MiB
 *   `PhotoViewPicker` & PDF uploads, report management, memory editing, draft race protection, and
 *   Health space chats) and permanent read-only history & export.
 * - Automatically falls back to legacy `HealthWorkspacePage` for older / unmigrated Managers and
 *   demo sessions.
 * - Presents permanent host-owned read-only history & export when Health is disabled or uninstalled
 *   with data retained.
 */
@ComponentV2
export struct HealthRoutePage {
  @Require @Param model: ClientModel;
  @Require @Param applications: ExtensionNavigation;
  @Param active: boolean = true;
  @Param conversationHost: ExtensionConversationHost | undefined = undefined;
  @Param refreshRevision: number = 0;
  @Event onOpenResource: (row: ResourceRow) => void = (_row: ResourceRow) => {};
  @Event onChat: (row: ResourceRow) => void = (_row: ResourceRow) => {};
  @Event onLink: (address: string) => void = (_address: string) => {};
  @Event onOpenHealthSettings: () => void = () => {};
  @Event onExtensionNavigate: (owner: ClientModel, effect: ExtensionUINavigationEffect) => void =
    (_owner: ClientModel, _effect: ExtensionUINavigationEffect) => {};
  @Event onBack: () => void = () => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private paneWidth: number = 0;
  @Local private selectedTab: HealthRouteTab = 'workspace';
  @Local private defaultOwnerClient: ClientModel | undefined = undefined;
  @Local private defaultOwnerSlotsReady: boolean = false;
  @Local private defaultOwnerHasExtensionHome: boolean = false;
  private mounted: boolean = false;
  private probeSeq: number = 0;
  private lastMode: HealthRouteMode = 'legacy';

  aboutToAppear(): void {
    this.mounted = true;
    this.probeDefaultExtensionHome().catch(() => {});
    this.syncTabForMode(true);
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.probeSeq++;
    this.defaultOwnerClient = undefined;
    this.defaultOwnerSlotsReady = false;
    this.defaultOwnerHasExtensionHome = false;
  }

  @Monitor('model', 'model.profile', 'model.connected', 'model.features', 'model.rosterDefaultId')
  ownerOrConnectionChanged(): void {
    if (!this.mounted) return;
    this.probeDefaultExtensionHome().catch(() => {});
    this.syncTabForMode(true);
  }

  @Monitor('applications.ready', 'applications.revision', 'applications.entries')
  applicationsChanged(): void {
    if (!this.mounted) return;
    this.syncTabForMode(false);
  }

  private usesActiveApplications(): boolean {
    return healthExtensionScopeMatchesDefault(this.model.profile.manager, this.model.rosterDefaultId);
  }

  private extensionOwnerClient(): ClientModel {
    return this.usesActiveApplications() ? this.model : (this.defaultOwnerClient || this.model);
  }

  private hasExtensionHome(): boolean {
    if (this.usesActiveApplications()) {
      return this.applications.ready && hasHealthExtensionHomeSlot(this.applications.entries);
    }
    return this.defaultOwnerSlotsReady && this.defaultOwnerHasExtensionHome && !!this.defaultOwnerClient?.connected;
  }

  private extensionSlotsReady(): boolean {
    if (this.usesActiveApplications()) return this.applications.ready;
    return this.defaultOwnerSlotsReady;
  }

  @Computed get routeMode(): HealthRouteMode {
    return resolveHealthRouteMode({
      demo: this.model.demo || this.model.profile.id === 'demo',
      connected: this.model.connected,
      features: this.model.features,
      hasExtensionHome: this.hasExtensionHome(),
      extensionSlotsReady: this.extensionSlotsReady()
    });
  }

  private syncTabForMode(forceReset: boolean): void {
    const mode = this.routeMode;
    if (forceReset || mode !== this.lastMode || !isHealthRouteTabAvailable(mode, this.selectedTab)) {
      this.lastMode = mode;
      this.selectedTab = resolveHealthRouteDefaultTab(mode);
    }
  }

  private async probeDefaultExtensionHome(): Promise<void> {
    const seq = ++this.probeSeq;
    const owner = this.model;
    const scope = owner.scope();
    const generation = owner.connectionGeneration();
    this.defaultOwnerClient = undefined;
    this.defaultOwnerSlotsReady = false;
    this.defaultOwnerHasExtensionHome = false;

    if (owner.demo || owner.profile.id === 'demo' || !owner.connected || !supportsExtensionUISlots(owner.features)) {
      return;
    }
    if (this.usesActiveApplications()) {
      if (!this.applications.ready && !this.applications.loading) {
        this.applications.refresh().catch(() => {});
      }
      return;
    }

    try {
      const roster = await owner.repo().call('/api/v1/managers');
      if (!this.mounted || seq !== this.probeSeq || this.model !== owner || !owner.owns(generation, scope)) return;
      const defaultManager = Wire.text(roster, 'default');
      if (!defaultManager) {
        this.defaultOwnerSlotsReady = true;
        this.defaultOwnerHasExtensionHome = false;
        this.syncTabForMode(false);
        return;
      }
      const info = Wire.rows(roster, 'managers').find((row: Record<string, Object>) => Wire.text(row, 'id') === defaultManager);
      if (!info || Wire.bool(info, 'installing') || !Wire.bool(info, 'online')) {
        this.defaultOwnerSlotsReady = true;
        this.defaultOwnerHasExtensionHome = false;
        this.syncTabForMode(false);
        return;
      }
      const reference = ResourceRow.from(info, 'manager');
      reference.manager = defaultManager;
      const view = await owner.viewFor(reference);
      if (!this.mounted || seq !== this.probeSeq || this.model !== owner || !owner.owns(generation, scope) || !view.connected) return;
      const slots = await view.repo().call(extensionSlotsPath());
      if (!this.mounted || seq !== this.probeSeq || this.model !== owner || !owner.owns(generation, scope) || !view.connected) return;
      this.defaultOwnerClient = view;
      this.defaultOwnerHasExtensionHome = parseHealthExtensionHomeFromSlotsPayload(slots);
      this.defaultOwnerSlotsReady = true;
      this.syncTabForMode(false);
    } catch (_) {
      if (this.mounted && seq === this.probeSeq && this.model === owner) {
        this.defaultOwnerClient = undefined;
        this.defaultOwnerHasExtensionHome = false;
        this.defaultOwnerSlotsReady = true;
        this.syncTabForMode(false);
      }
    }
  }

  private isCompact(): boolean {
    return this.env.isCompactSlab || Tokens.isCompactWidth(this.paneWidth);
  }

  private sidePadding(): number {
    return workspaceHorizontalPadding(this.paneWidth);
  }

  private tabLabelKey(tab: HealthRouteTab): string {
    if (tab === 'extension_home') return 'health_route_tab_home';
    if (tab === 'workspace') return 'health_route_tab_workspace';
    return 'health_route_tab_history';
  }

  @Builder modeTabBar() {
    Row({ space: Tokens.spaceS }) {
      ForEach(Array.from(EXTENSION_HOME_TABS), (tab: HealthRouteTab) => {
        Button({ type: ButtonType.Capsule, buttonStyle: ButtonStyleMode.NORMAL }) {
          Text(tr(this.tabLabelKey(tab)))
            .fontSize(Tokens.typeSize('caption', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(this.selectedTab === tab ? FontWeight.Medium : FontWeight.Regular)
            .fontColor(this.selectedTab === tab ? Colors.onAction : Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
        .constraintSize({ minHeight: Tokens.controlBar })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
        .backgroundColor(this.selectedTab === tab ? Colors.healthRose : Colors.surface)
        .accessibilitySelected(this.selectedTab === tab)
        .onClick(() => {
          Haptics.selection();
          this.selectedTab = tab;
        })
        .id('health.route.tab.' + tab)
      }, (tab: HealthRouteTab) => tab)

      Blank().layoutWeight(1)

      Button({ type: ButtonType.Circle, buttonStyle: ButtonStyleMode.NORMAL }) {
        SymbolGlyph($r('sys.symbol.gearshape'))
          .fontSize(Tokens.symbolFont)
          .fontColor([Colors.ink])
      }
      .width(Tokens.controlBar)
      .height(Tokens.controlBar)
      .backgroundColor(Colors.surface)
      .accessibilityText(tr('health_kit_sync_title'))
      .bindTips(tr('health_kit_sync_title'))
      .onClick(() => {
        Haptics.tap();
        this.onOpenHealthSettings();
      })
      .id('health.route.settings')
    }
    .width('100%')
    .padding({ left: this.sidePadding(), right: this.sidePadding(), top: Tokens.spaceS, bottom: Tokens.spaceS })
    .backgroundColor(Colors.grouped)
    .alignItems(VerticalAlign.Center)
  }

  @Builder readOnlyArchiveView() {
    Scroll() {
      Column({ space: 14 }) {
        Column({ space: Tokens.spaceXs }) {
          Row({ space: Tokens.gap }) {
            SymbolGlyph($r('sys.symbol.heart'))
              .fontSize(Tokens.interfaceFontVp(17, this.env.fontScale))
              .fontColor([Colors.healthRose])
              .accessibilityLevel('no')
            Text(tr('health_readonly_archived_title'))
              .fontSize(Tokens.typeSize('cardTitle', this.isCompact()))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontWeight(600)
              .fontColor(Colors.ink)
              .layoutWeight(1)
          }
          .width('100%')
          Text(tr('health_readonly_archived_body'))
            .fontSize(Tokens.typeSize('secondary', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary)
            .width('100%')
        }
        .width('100%')
        .alignItems(HorizontalAlign.Start)
        .padding({ left: 20, right: 20, top: 16, bottom: 16 })
        .backgroundColor(Colors.surface)
        .borderRadius(Tokens.radiusPanel)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusPanel })
        .shadow(PhoneStyle.cardElevation(this.env.dark))
        .id('health.readonly.banner')

        HealthReadOnlyHistorySection({
          model: this.model,
          compact: this.isCompact()
        })

        HealthSyncSettingsCard({
          testId: 'health.readonly.sync_settings',
          compact: this.isCompact(),
          onOpenHealthSettings: () => this.onOpenHealthSettings()
        })
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .padding({ left: this.sidePadding(), right: this.sidePadding(), top: Tokens.spaceS, bottom: Tokens.page })
    }
    .scrollable(ScrollDirection.Vertical)
    .scrollBar(BarState.Off)
    .layoutWeight(1)
    .width('100%')
  }

  build() {
    Column() {
      if (this.routeMode === 'extension_home') {
        this.modeTabBar()
        if (this.selectedTab === 'extension_home') {
          ExtensionPage({
            model: this.extensionOwnerClient(),
            extensionId: HEALTH_EXTENSION_ID,
            uiId: HEALTH_EXTENSION_HOME_UI_ID,
            active: this.active && this.selectedTab === 'extension_home',
            authorized: this.hasExtensionHome(),
            conversationHost: this.conversationHost,
            refreshRevision: this.refreshRevision + this.applications.revision,
            onNavigate: (effect: ExtensionUINavigationEffect) => {
              this.onExtensionNavigate(this.extensionOwnerClient(), effect);
            },
            onLink: (address: string) => this.onLink(address),
            onBack: () => this.onBack()
          })
            .layoutWeight(1)
            .width('100%')
        } else if (this.selectedTab === 'workspace') {
          HealthWorkspacePage({
            model: this.model,
            showReadOnlyHistory: false,
            onOpenResource: (row: ResourceRow) => this.onOpenResource(row),
            onChat: (row: ResourceRow) => this.onChat(row),
            onLink: (address: string) => this.onLink(address),
            onOpenHealthSettings: () => this.onOpenHealthSettings()
          })
            .layoutWeight(1)
            .width('100%')
        } else {
          Scroll() {
            Column({ space: 14 }) {
              HealthReadOnlyHistorySection({
                model: this.model,
                compact: this.isCompact()
              })
            }
            .width('100%')
            .alignItems(HorizontalAlign.Start)
            .padding({ left: this.sidePadding(), right: this.sidePadding(), top: Tokens.spaceS, bottom: Tokens.page })
          }
          .scrollable(ScrollDirection.Vertical)
          .scrollBar(BarState.Off)
          .layoutWeight(1)
          .width('100%')
        }
      } else if (this.routeMode === 'readonly_history') {
        this.readOnlyArchiveView()
      } else {
        HealthWorkspacePage({
          model: this.model,
          showReadOnlyHistory: true,
          onOpenResource: (row: ResourceRow) => this.onOpenResource(row),
          onChat: (row: ResourceRow) => this.onChat(row),
          onLink: (address: string) => this.onLink(address),
          onOpenHealthSettings: () => this.onOpenHealthSettings()
        })
          .layoutWeight(1)
          .width('100%')
      }
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.grouped)
    .onAreaChange((_old: Area, area: Area) => {
      const w = Number(area.width);
      if (Number.isFinite(w) && w > 0 && Math.abs(w - this.paneWidth) > 0.5) this.paneWidth = w;
    })
    .id('health.route.' + this.routeMode)
  }
}
