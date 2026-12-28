import {
  canDeleteAssistantConversation,
  canRemoveMachine,
  isDeletedConversation,
  isMachineRemovalVisible,
  machineRemoveDisabledReason,
  mapRemovalError,
  parseConversationDeleteResult,
  parseMachineRemoveResult
} from '../core/RemovalRules';
import { canOfferChatShare } from '../core/AgentSharing';
import {
  applyPinChangeToSidebarConfig,
  conversationPinsSupported,
  effectiveConversationPins,
  isConversationGrouped,
  isConversationPinned,
  mapConversationPinErrorCode,
  matchesConversationPin,
  stripConversationGroupTags
} from '../core/ConversationPins';
import { withConversationTags } from '../models/ConversationMembership';
import type { ChatActionEntry } from './SessionReviewMenu';
import { deviceLookInterfaceTint, deviceLookSelectedFilterInk, deviceLookSurface, usesSystemStyleColors } from '../core/DeviceLook';
import { phoneInterfaceStyleID } from '../core/PhoneInterfaceStyle';
import { shellBannerMetrics } from '../models/ShellBannerMetrics';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { nativeLookTheme } from '../design/LookTheme';
import { PersonaSectionLabel } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { ThemeScope } from '../design/ThemeScope';
import { Tokens } from '../design/Tokens';
import { ClientModel } from '../models/ClientModel';
import { DeviceLook } from '../models/DeviceLook';
import { toastCenter } from '../models/ToastCenter';
import { ResourceRow, Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { conversationDeveloperMenu } from './ConversationDeveloper';
import { AgentSharingSheet } from './AgentSharingSheet';
import { HomeTerminalPage } from './HomeTerminalPage';
import { WebPublishPage } from './WebPublishPage';

export interface ConversationDeleteCallbacks {
  readonly onDeleted?: (conversationId: string, alreadyDeleted: boolean) => void;
  readonly onBusyChange?: (busy: boolean) => void;
}

interface MachineTargetInfo {
  readonly id: string;
  readonly kind: string;
  readonly linkSwitchRunning: boolean;
}

export function canDeleteConversationRecord(
  owner: ClientModel,
  row: ResourceRow | undefined,
  extraBusy: boolean = false
): boolean {
  if (!row) return false;
  const data = row.data();
  const sid = row.session || row.id;
  const cfg = Wire.parse(owner.sidebarConfig);
  const bgSupervisor = Wire.text(cfg, 'background_supervisor');
  const leaders = Wire.strings(cfg, 'leaders');
  const mainId = owner.mainId || Wire.text(cfg, 'main');
  const mainMachineId = owner.mainMachineId || Wire.text(cfg, 'main_machine_id');
  const isMain = (!!mainId && sid === mainId && (!mainMachineId || row.machine === mainMachineId)) ||
    (!!bgSupervisor && sid === bgSupervisor);
  const isBgSupervisor = (!!bgSupervisor && sid === bgSupervisor) ||
    Wire.text(data, 'role') === 'background_supervisor' || Wire.bool(data, 'background_supervisor');
  const isDirLead = leaders.includes(sid) || Wire.bool(data, 'direction_lead') || Wire.text(data, 'role') === 'direction_lead';
  const isArchived = Wire.bool(data, 'archived');
  const rowTags = Wire.strings(data, 'tags');
  // Archived chats keep their stored tags, so only unarchived chats belong to an active sidebar group.
  const isGrouped = !isArchived && isConversationGrouped(cfg, rowTags);
  const groupedIds = isGrouped ? new Set<string>([sid]) : undefined;
  const isPinned = matchesConversationPin(effectiveConversationPins(cfg, groupedIds), sid, row.machine);
  const rawQueued = data['queued'];
  const hasQueued = (Array.isArray(rawQueued) && (rawQueued as Object[]).length > 0) ||
    Wire.number(data, 'queued', 0) > 0 || Wire.bool(data, 'queued');
  const compactionState = Wire.text(Wire.object(data, 'compaction'), 'state');
  return canDeleteAssistantConversation(owner.features, {
    conversationId: sid,
    machineId: row.machine,
    kind: row.kind,
    assistant: row.kind === 'conversation' || Wire.bool(data, 'assistant'),
    isMain,
    isBackgroundSupervisor: isBgSupervisor,
    isDirectionLead: isDirLead,
    isPinned,
    isGrouped,
    archived: isArchived,
    state: row.state || Wire.text(data, 'state'),
    status: Wire.text(data, 'status'),
    busy: extraBusy,
    starting: Wire.bool(data, 'starting'),
    listWaiting: Wire.bool(data, 'list_waiting'),
    pendingInteractions: Wire.number(data, 'pending_interactions', 0),
    queued: hasQueued,
    queuedRelayed: Wire.number(data, 'queued_relayed', 0),
    backgroundWaiting: Wire.bool(data, 'background_waiting'),
    compactionState,
    working: Wire.bool(data, 'working') || Wire.bool(data, 'background_working'),
    deleted: isDeletedConversation(data)
  }, owner.demo);
}

function canMutateSelectedConversationPinOrDirection(owner: ClientModel, row: ResourceRow, isSubagentChat: boolean): boolean {
  if (!owner.connected || owner.demo || owner.viewerRole !== 'full' || row.kind !== 'conversation' || isSubagentChat) return false;
  const sid = (row.session || row.id || '').trim();
  if (!sid || sid.includes('@')) return false;
  const cfg = Wire.parse(owner.sidebarConfig);
  const bg = Wire.text(cfg, 'background_supervisor');
  const mainId = owner.mainId || Wire.text(cfg, 'main');
  const mainMachineId = owner.mainMachineId || Wire.text(cfg, 'main_machine_id');
  if (sid === bg || (!!mainId && sid === mainId && (!mainMachineId || row.machine === mainMachineId))) return false;
  const data = row.data();
  if (Wire.bool(data, 'archived') || isDeletedConversation(data) || Wire.text(data, 'origin').trim() === 'aside') return false;
  return !owner.conversations.some((item: ResourceRow) =>
    (item.session || item.id) === sid && item.machine !== row.machine &&
    (!item.group || item.group === owner.profile.id) && (!item.manager || item.manager === owner.profile.manager));
}

function runSelectedConversationAction(
  owner: ClientModel,
  row: ResourceRow,
  generation: number,
  scope: string,
  pinRoute: boolean,
  execute: () => Promise<Record<string, Object>>,
  applyLocal: (config: Record<string, Object>) => Record<string, Object>,
  successKey: string
): void {
  if (!owner.owns(generation, scope)) return;
  execute().then(() => {
    if (!owner.owns(generation, scope)) return;
    const currentCfg = Wire.parse(owner.sidebarConfig);
    const nextCfg = applyLocal(currentCfg);
    owner.sidebarConfig = JSON.stringify(nextCfg);
    const targetSid = (row.session || row.id || '').trim();
    if (pinRoute && targetSid && isConversationPinned(nextCfg, targetSid)) {
      let changed = false;
      const updatedRows = owner.conversations.map((item: ResourceRow): ResourceRow => {
        if ((item.session || item.id) !== targetSid || item.machine !== row.machine) return item;
        const nextTags = stripConversationGroupTags(nextCfg, Wire.strings(item.readData(), 'tags'));
        const updated = withConversationTags(item, nextTags);
        if (updated !== item) changed = true;
        return updated;
      });
      if (changed) owner.conversations = updatedRows;
    }
    Haptics.success();
    toastCenter.success(tr(successKey));
    owner.refreshAssistantSettings().catch(() => {});
    owner.refresh().catch(() => {});
  }).catch((err: Object) => {
    if (!owner.owns(generation, scope)) return;
    Haptics.error();
    const data = err as Object as Record<string, Object>;
    const code = typeof data['code'] === 'string' ? String(data['code']) : (err as Error).message || 'failed';
    const status = typeof data['status'] === 'number' ? Number(data['status']) : 0;
    const key = mapConversationPinErrorCode(code, status, pinRoute);
    if (key === 'phone_chat_pins_unavailable' || code === 'configuration_conflict' || status === 409) {
      owner.refreshAssistantSettings().catch(() => {});
    }
    toastCenter.error(trError(key));
  });
}

export function buildWave40ChatActions(
  ui: UIContext,
  owner: ClientModel,
  valid: () => boolean,
  sheets: ChatActionEntry[],
  isSubagentChat: boolean,
  onOpenShare: (row: ResourceRow) => void,
  onDeleted: (deletedId: string) => void
): void {
  const sid = owner.selected.session || owner.selected.id;
  const selectedData = owner.selected.data();
  if (canMutateSelectedConversationPinOrDirection(owner, owner.selected, isSubagentChat)) {
    const row = owner.selected;
    const cfg = Wire.parse(owner.sidebarConfig);
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    const manager = (row.manager || owner.profile.manager || owner.rosterDefaultId || '').trim();
    const isExternal = Wire.bool(selectedData, 'external');
    const pinsOk = conversationPinsSupported(cfg);
    const isPin = isConversationPinned(cfg, sid, Wire.strings(selectedData, 'tags'));
    const admit = (): boolean => owner.owns(generation, scope);
    if (pinsOk && !isExternal) {
      sheets.push({
        title: tr(isPin ? 'phone_chat_unpin_ordinary' : 'phone_chat_pin_ordinary'),
        identity: isPin ? 'chat.actions.unpin_ordinary' : 'chat.actions.pin_ordinary',
        group: 'chat',
        symbol: $r('sys.symbol.pin'),
        action: () => {
          if (!valid()) return;
          runSelectedConversationAction(
            owner, row, generation, scope, true,
            () => isPin ? owner.repo().unpinConversation(sid, manager, admit) : owner.repo().pinConversation(sid, manager, admit),
            (current: Record<string, Object>) => applyPinChangeToSidebarConfig(current, sid, row.machine, !isPin),
            isPin ? 'phone_chat_unpinned_ordinary' : 'phone_chat_pinned_ordinary'
          );
        }
      });
    }
  }
  if (owner.viewerRole === 'full' && canOfferChatShare({
    connected: owner.connected,
    isDemo: owner.demo,
    kind: owner.selected.kind,
    sessionId: sid,
    machineId: owner.selected.machine,
    space: Wire.text(selectedData, 'space'),
    isSubagent: isSubagentChat
  })) {
    sheets.unshift({
      title: tr('share_action_share'),
      identity: 'chat.actions.share',
      group: 'chat',
      symbol: $r('sys.symbol.share'),
      action: () => { if (valid() && owner.connected && !owner.demo && owner.viewerRole === 'full') onOpenShare(owner.selected); }
    });
  }
  if (owner.selected.kind === 'conversation' && !isSubagentChat && owner.viewerRole === 'full' &&
    !owner.demo && Wire.text(selectedData, 'space') !== 'health') {
    sheets.push({ title: tr('sharing_developer'), identity: 'chat.actions.developer', group: 'chat',
      symbol: $r('sys.symbol.code'), action: () => conversationDeveloperMenu(ui, owner, valid) });
  }
  if (canDeleteConversationRecord(owner, owner.selected)) {
    sheets.push({
      title: tr('removal_delete_conversation_action'),
      identity: 'chat.actions.delete',
      group: 'chat',
      symbol: $r('sys.symbol.trash'),
      action: () => {
        if (valid()) {
          confirmAndDeleteAssistantConversation(ui, owner, owner.selected, {
            onDeleted: (deletedId: string) => onDeleted(deletedId)
          });
        }
      }
    });
  }
}

/**
 * Shared confirmation dialog & permanent delete flow for `assistant-conversation-delete`
 * (#24997 / #25118). Treats idempotent `conversation_deleted` responses as success.
 */
export function confirmAndDeleteAssistantConversation(
  ui: UIContext,
  model: ClientModel,
  row: ResourceRow,
  callbacks?: ConversationDeleteCallbacks
): void {
  const convId = (row.session || row.id || '').trim();
  if (!convId || model.demo) return;
  const title = row.title || convId;
  const owner = model;
  const scope = owner.scope();
  const generation = owner.connectionGeneration();
  ui.showAlertDialog({
    title: tr('removal_delete_conversation_title'),
    message: tr('removal_delete_conversation_body').replace('{name}', title),
    primaryButton: { value: tr('cancel'), action: () => {} },
    secondaryButton: {
      value: tr('removal_delete_conversation_action'),
      fontColor: Colors.danger,
      action: () => {
        if (!owner.owns(generation, scope)) return;
        callbacks?.onBusyChange?.(true);
        const manager = (row.manager || owner.profile.manager || '').trim();
        owner.repo().deleteAssistantConversation(convId, row.machine || '', manager).then((res: Record<string, Object>) => {
          const parsed = parseConversationDeleteResult(res);
          if (!owner.owns(generation, scope)) return;
          Haptics.success();
          toastCenter.success(tr(parsed.alreadyDeleted ? 'conversation_deleted_notice' : 'conversation_deleted_toast'));
          callbacks?.onDeleted?.(convId, parsed.alreadyDeleted);
          owner.refresh().catch(() => {});
        }).catch((err: Object) => {
          if (!owner.owns(generation, scope)) return;
          const mapped = mapRemovalError(err, 'conversation');
          if (mapped.isIdempotentSuccess) {
            toastCenter.info(tr(mapped.messageKey));
            callbacks?.onDeleted?.(convId, true);
            owner.refresh().catch(() => {});
          } else {
            Haptics.error();
            toastCenter.error(tr(mapped.messageKey));
          }
        }).finally(() => {
          if (owner.owns(generation, scope)) callbacks?.onBusyChange?.(false);
        });
      }
    }
  });
}

/**
 * Reusable destructive Remove Computer card for `machine-remove` (#24997 / #25118).
 * Hidden for Hub rows and older hubs lacking `machine_remove`.
 */
@ComponentV2
export struct MachineRemoveSection {
  @Require @Param model: ClientModel;
  @Require @Param machine: ResourceRow;
  @Event onRemoved: (machineId: string) => void = (_machineId: string): void => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private busy: boolean = false;
  @Local private errorText: string = '';

  private machineTarget(): MachineTargetInfo {
    const data = this.machine.data();
    return {
      id: this.machine.id,
      kind: Wire.text(data, 'kind'),
      linkSwitchRunning: Wire.bool(data, 'link_switch_in_progress') || Wire.bool(data, 'link_switch_running')
    };
  }

  private isVisible(): boolean {
    return isMachineRemovalVisible(this.model.features, this.machineTarget(), this.model.demo);
  }

  private canTapRemove(): boolean {
    return !this.busy && this.model.connected &&
      canRemoveMachine(this.model.features, this.machineTarget(), this.model.demo);
  }

  private confirmRemove(): void {
    const target = this.machineTarget();
    if (!this.canTapRemove()) return;
    const owner = this.model;
    const scope = owner.scope();
    const generation = owner.connectionGeneration();
    const label = this.machine.title || target.id;
    this.errorText = '';
    this.getUIContext().showAlertDialog({
      title: tr('removal_remove_machine_title'),
      message: tr('removal_remove_machine_body').replace('{name}', label),
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: {
        value: tr('removal_remove_machine_action'),
        fontColor: Colors.danger,
        action: () => {
          if (!owner.owns(generation, scope)) return;
          this.busy = true;
          owner.repo().deleteMachine(target.id).then((raw: Record<string, Object>) => {
            if (!owner.owns(generation, scope)) return;
            const parsed = parseMachineRemoveResult(raw);
            Haptics.success();
            if (parsed.restartRequired) {
              toastCenter.info(tr('removal_machine_restart_required'));
            } else {
              toastCenter.success(tr('removal_machine_removed_toast').replace('{name}', label));
            }
            this.onRemoved(target.id);
            owner.refresh().catch(() => {});
          }).catch((err: Object) => {
            if (!owner.owns(generation, scope)) return;
            const mapped = mapRemovalError(err, 'machine');
            this.errorText = tr(mapped.messageKey);
            Haptics.error();
            toastCenter.error(this.errorText);
          }).finally(() => {
            if (owner.owns(generation, scope)) this.busy = false;
          });
        }
      }
    });
  }

  build() {
    if (this.isVisible()) {
      Column({ space: Tokens.spaceS }) {
        PersonaSectionLabel({ text: tr('removal_danger_zone') })
        Column({ space: Tokens.spaceS }) {
          Text(tr('removal_remove_machine_hint'))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.env.isCompactSlab))
            .fontColor(Colors.secondary)
            .width('100%')

          if (machineRemoveDisabledReason(this.machineTarget())) {
            Text(tr(machineRemoveDisabledReason(this.machineTarget())))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.working)
              .width('100%')
              .id('machine.remove.blocked')
          }

          if (this.errorText) {
            Text(this.errorText)
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
              .width('100%')
              .id('machine.remove.error')
          }

          Button({ type: ButtonType.Capsule }) {
            Row({ space: Tokens.spaceXs }) {
              if (this.busy) {
                LoadingProgress().width(16).height(16).color(Colors.danger)
              } else {
                SymbolGlyph($r('sys.symbol.trash')).fontSize('15vp').fontColor([Colors.danger]).accessibilityLevel('no')
              }
              Text(tr('removal_remove_machine_action'))
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.danger)
            }
          }
          .constraintSize({ minHeight: Tokens.touch })
          .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
          .backgroundColor(Colors.dangerWash)
          .enabled(this.canTapRemove())
          .onClick(() => {
            Haptics.attention();
            this.confirmRemove();
          })
          .id('machine.remove.button')
        }
        .width('100%')
        .alignItems(HorizontalAlign.Start)
        .padding(Tokens.spaceL)
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
      }
      .width('100%')
      .id('machine.remove.section')
    }
  }
}

/**
 * Clean Demo Mode banner strip taking its own vertical layout room above content
 * so top bar controls are never overlapped or clipped (#25367 / #25421).
 */
@ComponentV2
export struct DemoModeStrip {
  @Event onExit: () => void = (): void => {};
  @Local private env: NativeEnvironment = nativeEnvironment;

  aboutToDisappear(): void {
    shellBannerMetrics.setDemoStripHeight(0);
  }

  build() {
    Row({ space: Tokens.spaceS }) {
      Row()
        .width(1)
        .height(1)
        .opacity(0)
        .position({ x: 0, y: 0 })
        .hitTestBehavior(HitTestMode.None)
        .accessibilityLevel('no')
        .id(this.env.dark ? 'demo.theme.dark' : 'demo.theme.light')
      SymbolGlyph($r('sys.symbol.wand_and_stars'))
        .fontSize('14vp')
        .fontColor([Colors.working])
        .accessibilityLevel('no')
      Text(tr('demo_mode_banner_text'))
        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontWeight(600)
        .fontColor(Colors.ink)
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
        .layoutWeight(1)
        .id('demo.banner.label')
      Button(tr('demo_mode_exit'), { type: ButtonType.Capsule })
        .constraintSize({ minHeight: 30 })
        .padding({ left: 10, right: 10 })
        .responseRegion(ButtonStyles.barTouchRegion(30))
        .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('label'))
        .maxFontScale(Tokens.typeMaxScale('label'))
        .fontWeight(FontWeight.Bold)
        .fontColor(Colors.link)
        .backgroundColor(Colors.control)
        .onClick(() => {
          Haptics.tap();
          this.onExit();
        })
        .id('demo.banner.exit')
    }
    .width('100%')
    .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
    .backgroundColor(Colors.workingWash)
    .border({ width: { bottom: PhoneStyle.surfaceEdgeWidth(0.5) }, color: Colors.divider })
    .alignItems(VerticalAlign.Center)
    .onAreaChange((_old: Area, area: Area) => {
      shellBannerMetrics.setDemoStripHeight(Number(area.height));
    })
    .id('demo.banner.strip')
  }
}

/**
 * Reusable WithTheme + ThemeScope wrapper for modal sheets.
 */
@ComponentV2
export struct LookSheetScope {
  @Require @Param model: ClientModel;
  @Require @Param look: DeviceLook;
  @Require @Param env: NativeEnvironment;
  @BuilderParam content: () => void;

  build() {
    WithTheme({
      theme: nativeLookTheme(this.look, this.model.style, this.env.dark),
      colorMode: this.env.dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT
    }) {
      ThemeScope({
        systemControls: this.look.accentId === 'style' && usesSystemStyleColors(this.model.style),
        styleID: phoneInterfaceStyleID(this.model.style),
        interfaceAccent: deviceLookInterfaceTint(
          this.look.accentId,
          this.model.style,
          this.env.dark,
          this.env.dark ? this.look.palette(this.model.style).dark : this.look.palette(this.model.style).light
        ),
        surfaces: deviceLookSurface(this.model.style, this.look.accentId, this.env.dark, this.look.palette(this.model.style)),
        selectedAccentInk: deviceLookSelectedFilterInk(this.look.palette(this.model.style), this.env.dark)
      }) {
        this.content()
      }
    }
  }
}

/**
 * Shared modal host for Wave 40D sheets (`HomeTerminalPage`, `AgentSharingSheet`,
 * `WebPublishPage`) keeping `Index.ets` concise and modular.
 */
@ComponentV2
export struct Wave40SheetHost {
  @Require @Param model: ClientModel;
  @Require @Param look: DeviceLook;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Param homeTerminalOpen: boolean = false;
  @Param homeTerminalMachineId: string = '';
  @Param agentShareOwner: ClientModel | undefined = undefined;
  @Param agentShareOpen: boolean = false;
  @Param agentShareRow: ResourceRow | undefined = undefined;
  @Param webPublishOpen: boolean = false;
  @Param isWide: boolean = false;
  @Event onCloseHomeTerminal: () => void = (): void => {};
  @Event onCloseAgentShare: () => void = (): void => {};
  @Event onCloseWebPublish: () => void = (): void => {};
  @Event onOpenSession: (row: ResourceRow) => void = (_row: ResourceRow): void => {};
  @Event onOpenAllTerminals: (machine?: ResourceRow) => void = (_machine?: ResourceRow): void => {};
  @Event onOpenLink: (address: string) => void = (_address: string): void => {};
  @Event onOpenAgentById: (machineId: string, sessionId: string) => void = (_m: string, _s: string): void => {};

  @Builder homeTerminalBuilder() {
    LookSheetScope({ model: this.model, look: this.look, env: this.env }) {
      HomeTerminalPage({
        model: this.model,
        initialMachineId: this.homeTerminalMachineId, placementFormFactor: this.isWide ? 'regular' : 'compact',
        onOpenSession: (row: ResourceRow) => {
          this.onCloseHomeTerminal();
          this.onOpenSession(row);
        },
        onOpenAllTerminals: (machine?: ResourceRow) => {
          this.onCloseHomeTerminal();
          this.onOpenAllTerminals(machine);
        },
        onClose: () => this.onCloseHomeTerminal()
      })
    }
  }

  @Builder agentShareBuilder() {
    if (this.agentShareRow && this.agentShareOwner) {
      LookSheetScope({ model: this.agentShareOwner, look: this.look, env: this.env }) {
        AgentSharingSheet({
          model: this.agentShareOwner,
          sessionRow: this.agentShareRow,
          onClose: () => this.onCloseAgentShare()
        })
      }
    }
  }

  @Builder webPublishBuilder() {
    LookSheetScope({ model: this.model, look: this.look, env: this.env }) {
      WebPublishPage({
        model: this.model,
        onOpenLink: (address: string) => this.onOpenLink(address),
        onOpenAgentSession: (machineId: string, sessionId: string) => {
          this.onCloseWebPublish();
          this.onOpenAgentById(machineId, sessionId);
        },
        onClose: () => this.onCloseWebPublish()
      })
    }
  }

  build() {
    Stack() {
      Column().width(0).height(0).bindSheet(this.homeTerminalOpen, this.homeTerminalBuilder(), {
        height: SheetSize.LARGE,
        preferType: this.isWide ? SheetType.CENTER : SheetType.BOTTOM,
        dragBar: true,
        keyboardAvoidMode: SheetKeyboardAvoidMode.RESIZE_ONLY,
        showClose: false,
        backgroundColor: Colors.sheetBackground,
        onWillDismiss: (d: DismissSheetAction) => { this.onCloseHomeTerminal(); d.dismiss(); },
        onDisappear: () => this.onCloseHomeTerminal()
      })
      Column().width(0).height(0).bindSheet(this.agentShareOpen, this.agentShareBuilder(), {
        height: SheetSize.LARGE,
        preferType: this.isWide ? SheetType.CENTER : SheetType.BOTTOM,
        dragBar: true,
        keyboardAvoidMode: SheetKeyboardAvoidMode.RESIZE_ONLY,
        showClose: false,
        backgroundColor: Colors.sheetBackground,
        onWillDismiss: (d: DismissSheetAction) => { this.onCloseAgentShare(); d.dismiss(); },
        onDisappear: () => this.onCloseAgentShare()
      })
      Column().width(0).height(0).bindSheet(this.webPublishOpen, this.webPublishBuilder(), {
        height: SheetSize.LARGE,
        preferType: this.isWide ? SheetType.CENTER : SheetType.BOTTOM,
        dragBar: true,
        keyboardAvoidMode: SheetKeyboardAvoidMode.RESIZE_ONLY,
        showClose: false,
        backgroundColor: Colors.sheetBackground,
        onWillDismiss: (d: DismissSheetAction) => { this.onCloseWebPublish(); d.dismiss(); },
        onDisappear: () => this.onCloseWebPublish()
      })
    }.width(0).height(0)
  }
}
