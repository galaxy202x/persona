import { BACKGROUND_ACTIVITY_PLACEMENT_ID, composerModelEditor, deviceChatToolRows, conversationPlacementReset,
  conversationPlacementRows, messageProcessBlocksRegion, modelID } from '../core/ConversationPlacements';
import type { ComposerModelChoice, ComposerModelEditor, ComposerModelVariant, ConversationHeaderAction, ConversationPlacementSection } from '../core/ConversationPlacements';
import { savedPromptPlacementRegion, savedPromptPlacementReset, savedPromptPlacementRows } from '../core/SavedPromptPlacements';
import { secondaryPlacementReset, secondaryPlacementRows, secondaryPlacementSections, secondarySectionLabel,
  sidebarConversationsVariantEditor } from '../core/SecondaryPlacements';
import type { SecondaryPlacementGroup, SecondaryPlacementSection, SidebarConversationVariantChoice,
  SidebarConversationVariantEditor } from '../core/SecondaryPlacements';
import { isSidebarDerivedNavEnabled } from '../core/LabsSettings';
import { layoutSectionTitleKey } from '../core/LayoutSections';
import type { LayoutSection } from '../core/LayoutSections';
import { harmonyTimelineEditor, resolveTimelineTakeoverOutcome, timelineClassLabelKey, timelineClearOverridePatch,
  timelineInactiveChoiceLabelKeys, timelinePositionEditPatch, timelineTakeoverStillCurrent } from '../core/TimelineEdits';
import type { HarmonyTimelineClassRow, HarmonyTimelineEditor, HarmonyTimelineInactiveChoice,
  HarmonyTimelinePositionChoice } from '../core/TimelineEdits';
import {
  applyServerPlanPatch,
  COMPACT_FOCUS_PRESET_ID,
  defaultSelectedPlanKeys,
  formatPlanValueLabel,
  groupPlanChangesByRegion,
  harmonyPlacementScope,
  overallRecommendationDismissKey,
  placementEditorWritable,
  placementMovePatch,
  planOverrideCount,
  planTotalChangeCount,
  presetApplicableKeys,
  presetChangeCount,
  presetGlobalChangeCount,
  protectedUndoPatch,
} from '../core/UIPlacementProjection';
import type {
  ServerPlanRegionGroup,
  UIPlacementChoice,
  UIPlacementFormFactor,
  UIPlacementRow,
} from '../core/UIPlacementProjection';
import { placementEditorNoticeKey } from '../core/UIPlacementReads';
import type { UIPlacementOverallOutcome } from '../core/UIPlacementReads';
import type {
  UIPlacementID,
  UIPlacementPatch,
  UIPlacementPlan,
  UIPlacementPlanChange,
  UIPlacementRegionID,
  UIPlacementScope,
  UIPlacementTimelinePlanChange,
  UIPlacementTimelinePosition,
} from '../models/UIPlacementsWire';
import { Colors } from '../design/Colors';
import { ButtonStyles, SelectStyles } from '../design/Controls';
import { PhoneSettingsRow } from '../design/PhoneStyle';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { isSingularCount } from '../core/LocalePluralize';
import { tr } from '../design/Strings';
import { DeviceLook, deviceLook } from '../models/DeviceLook';
import { ClientModel } from '../models/ClientModel';
import { savedPromptsFor, SavedPromptsStore } from '../models/SavedPromptsStore';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { overallRecommendationPreference } from '../platform/OverallRecommendationPreference';
import { common } from '@kit.AbilityKit';
import { nativeSheetInset } from '../platform/NativeInsets';
import { ComposerModelLabel } from './ComposerModelLabel';
import { SidebarLayoutSettings } from './SidebarLayoutSettings';
import { LayoutMoveButtons } from './LayoutMoveButtons';

const secondaryGroups: SecondaryPlacementGroup[] = ['inbox', 'tasks', 'agents', 'terminal', 'files'];
function groupLabel(group: SecondaryPlacementGroup): string {
  return group === 'tasks' ? 'conversation_layout_tasks' : group;
}

interface PendingTimelineEdit {
  readonly classId: HarmonyTimelineClassRow['classId'];
  readonly position: UIPlacementTimelinePosition;
  readonly summary: string;
}

@ComponentV2
export struct ConversationLayoutSettings {
  @Require @Param model: ClientModel;
  @Require @Param formFactor: UIPlacementFormFactor;
  @Require @Param active: boolean;
  @Local private look: DeviceLook = deviceLook;
  @Local private environment: NativeEnvironment = nativeEnvironment;
  @Local private expandedGroup: SecondaryPlacementGroup | undefined = undefined;
  @Local private styleOpen: boolean = false;
  @Local private pendingStyle: ComposerModelVariant | undefined = undefined;
  @Local private styleInset: number = 0;
  @Local private overallInset: number = 0;
  @Local private overallOpen: boolean = false;
  @Local private overallSelected: string[] = [];
  @Local private overallApplying: boolean = false;
  @Local private overallError: string = '';
  @Local private dismissedRecommendationKeys: string[] = [];
  @Local private undoingProtected: boolean = false;
  @Local private serverRecommendationPlan: UIPlacementPlan | undefined = undefined;
  @Local private serverPresetPlan: UIPlacementPlan | undefined = undefined;
  @Local private timelineTakeoverOpen: boolean = false;
  @Local private timelineKeepInactive: boolean = false;
  @Local private timelinePendingEdit: PendingTimelineEdit | undefined = undefined;
  @Local private timelineApplying: boolean = false;
  @Local private timelineTakeoverError: string = '';
  @Local private timelineTakeoverInset: number = 0;
  private overallRevision: string = '';
  private overallPlanDigest: string = '';
  private planLoadGeneration: number = 0;
  private timelineTakeoverScope: UIPlacementScope = '';
  private timelineTakeoverRevision: string = '';
  private timelineTakeoverDigest: string = '';
  private styleOwner: string = '';
  private get promptStore(): SavedPromptsStore { return savedPromptsFor(this.model); }

  private rows(section: LayoutSection): UIPlacementRow[] {
    if (section === 'device') return deviceChatToolRows(this.formFactor, this.look.hiddenChatTools, this.look.ready);
    if (section === 'prompts') return this.promptRows;
    const read = this.model.publicPlacementRead, status = this.model.publicPlacementEditorStatus;
    if (section === 'header' || section === 'messages' || section === 'composer') {
      return conversationPlacementRows(read, this.formFactor, status, section);
    }
    return secondaryPlacementRows(read, this.formFactor, status, section);
  }

  @Computed get promptRows(): UIPlacementRow[] {
    return savedPromptPlacementRows(this.model.activePrivatePlacements(), this.formFactor,
      this.model.privatePlacementEditorStatus, this.promptStore.promptsFor(this.model));
  }

  aboutToAppear(): void {
    this.model.setPlacementFormFactor(this.formFactor);
    overallRecommendationPreference.load(this.getUIContext().getHostContext() as common.Context | undefined);
    this.dismissedRecommendationKeys = overallRecommendationPreference.snapshot();
    this.loadPrompts();
    this.refreshServerPlans();
  }

  @Monitor('active', 'model', 'model.profile', 'model.connected')
  loadPrompts(): void {
    if (this.active) this.promptStore.configure(this.model);
  }

  @Monitor('active', 'formFactor', 'model', 'model.connected', 'model.publicPlacementRead')
  refreshServerPlans(): void {
    const read = this.model.publicPlacementRead;
    const gen = ++this.planLoadGeneration;
    if (!this.active || !this.model.connected || !read || read.planSupported !== true) {
      this.serverRecommendationPlan = undefined;
      this.serverPresetPlan = undefined;
      return;
    }
    const revision = read.layout.revision;
    const formFactor = this.formFactor;
    void this.model.fetchUIPlacementPlan(formFactor, { kind: 'recommendation' }).then((plan: UIPlacementPlan | undefined): void => {
      if (this.planLoadGeneration !== gen || this.formFactor !== formFactor ||
        this.model.publicPlacementRead?.layout.revision !== revision) return;
      this.serverRecommendationPlan = plan;
    });
    void this.model.fetchUIPlacementPlan(formFactor, { kind: 'preset', preset_id: COMPACT_FOCUS_PRESET_ID }).then((plan: UIPlacementPlan | undefined): void => {
      if (this.planLoadGeneration !== gen || this.formFactor !== formFactor ||
        this.model.publicPlacementRead?.layout.revision !== revision) return;
      this.serverPresetPlan = plan;
    });
  }
  private choices(row: UIPlacementRow): UIPlacementChoice[] {
    if (row.id === 'core/navigation.conversation-row-direction-badge') {
      return row.canRestore ? ['pinned', 'hidden', 'restore'] : ['pinned', 'hidden'];
    }
    if (row.menuOnly) return row.canRestore ? ['more', 'hidden', 'restore'] : ['more', 'hidden'];
    return row.canRestore ? ['pinned', 'more', 'hidden', 'restore'] : ['pinned', 'more', 'hidden'];
  }

  private positionLabel(choice: UIPlacementChoice, section: LayoutSection): string {
    switch (choice) {
      case 'pinned':
        if (section === 'prompts') return tr('conversation_layout_above_draft');
        if (section === 'messages') return tr('conversation_layout_below_message');
        if (section === 'header') return tr('conversation_layout_in_title');
        return tr(section === 'composer' ? 'conversation_layout_in_composer' : 'conversation_layout_shown');
      case 'more':
        if (section === 'prompts') return tr('conversation_layout_in_quick_commands');
        if (section === 'messages') return tr('conversation_layout_in_message_menu');
        return tr(section === 'composer' ? 'conversation_layout_in_tool_menu' : 'conversation_layout_in_more');
      case 'hidden': return tr('conversation_layout_hidden');
      case 'restore': return tr('conversation_layout_restore');
    }
  }

  private editorKey(): string {
    return JSON.stringify([this.model.scope(), this.model.connectionGeneration(), this.formFactor]);
  }

  @Computed get modelStyle(): ComposerModelEditor | undefined {
    return composerModelEditor(this.model.publicPlacementRead, this.formFactor);
  }

  @Computed get modelRow(): UIPlacementRow | undefined {
    return this.rows('composer').find((row: UIPlacementRow) => row.id === modelID);
  }

  @Monitor('active', 'model', 'model.profile', 'model.connected', 'model.publicPlacementRead', 'formFactor')
  closeStaleStyle(): void {
    if (!this.active || !this.model.connected || this.styleOwner !== this.editorKey() || !this.modelStyle) {
      this.styleOpen = false;
      this.pendingStyle = undefined;
    }
  }

  @Monitor('environment.safeBottomPx')
  measureStyleSheet(): void {
    if (this.styleOpen) {
      this.styleInset = nativeSheetInset(this.getUIContext(), 'settings.model.sheet', this.environment.safeBottomPx);
    }
  }

  @Monitor('environment.safeBottomPx')
  measureOverallSheet(): void {
    if (this.overallOpen) {
      this.overallInset = nativeSheetInset(this.getUIContext(), 'settings.overall-recommendation.sheet', this.environment.safeBottomPx);
    }
  }

  @Monitor('environment.safeBottomPx')
  measureTimelineTakeoverSheet(): void {
    if (this.timelineTakeoverOpen) {
      this.timelineTakeoverInset = nativeSheetInset(
        this.getUIContext(), 'settings.timeline-takeover.sheet', this.environment.safeBottomPx);
    }
  }

  @Computed get timelineEditor(): HarmonyTimelineEditor | undefined {
    return harmonyTimelineEditor(this.model.publicPlacementRead, this.formFactor, this.model.publicPlacementEditorStatus);
  }

  @Monitor('active', 'model', 'model.connected', 'formFactor', 'model.publicPlacementRead')
  closeTimelineTakeoverOnChange(): void {
    if (!this.timelineTakeoverOpen || this.timelineApplying) return;
    if (!this.active || !this.model.connected ||
      !timelineTakeoverStillCurrent(this.timelineEditor, this.timelineTakeoverScope,
        this.timelineTakeoverRevision, this.timelineTakeoverDigest)) {
      this.resetTimelineTakeover();
    }
  }

  private modelStyleLabel(choice: ComposerModelVariant): string {
    return tr(choice === 'full' ? 'conversation_layout_model_full' : 'conversation_layout_model_compact');
  }

  private canEditStyle(): boolean {
    return this.active && this.model.connected && this.model.viewerRole === 'full' &&
      placementEditorWritable(this.model.publicPlacementEditorStatus);
  }

  private overallWritable(): boolean {
    return this.active && this.model.connected && this.model.viewerRole === 'full' &&
      placementEditorWritable(this.model.publicPlacementEditorStatus);
  }

  private secondarySections(): SecondaryPlacementSection[] {
    const sections: SecondaryPlacementSection[] = ['sidebarConversations'];
    for (const group of secondaryGroups) {
      for (const section of secondaryPlacementSections(group)) sections.push(section);
    }
    return sections;
  }

  private managedSections(): LayoutSection[] {
    const sections: LayoutSection[] = ['header', 'messages', 'composer'];
    for (const section of this.secondarySections()) sections.push(section);
    return sections;
  }

  @Computed get overallRecommendationPlan(): UIPlacementPlan | undefined {
    const read = this.model.publicPlacementRead;
    const plan = this.serverRecommendationPlan;
    if (!read || read.planSupported !== true || !plan ||
      plan.revision !== read.layout.revision || plan.scope !== harmonyPlacementScope(this.formFactor)) {
      return undefined;
    }
    return plan;
  }

  private overallScopeKey(): string {
    const owner = this.model.publicPlacementRead?.layout.owner;
    return JSON.stringify([this.model.scope(), owner?.hub_scope ?? '', owner?.manager_id ?? '']);
  }

  @Computed get showOverallRecommendation(): boolean {
    const read = this.model.publicPlacementRead;
    const plan = this.overallRecommendationPlan;
    if (!this.overallWritable() || !read?.recommendation.digest || !plan || planTotalChangeCount(plan) === 0) return false;
    const key = overallRecommendationDismissKey(this.overallScopeKey(), this.formFactor, read.recommendation.digest);
    return !this.dismissedRecommendationKeys.includes(key);
  }

  @Computed get showProtectedUndo(): boolean {
    const read = this.model.publicPlacementRead;
    if (!read || !read.protectedUndo) return false;
    if (read.protectedUndo.preset_id === COMPACT_FOCUS_PRESET_ID) return false;
    return this.overallWritable() && read.protectedUndo.revision === read.layout.revision;
  }

  @Monitor('formFactor', 'model.publicPlacementRead', 'serverRecommendationPlan')
  closeOverallOnRevisionChange(): void {
    if (!this.overallOpen) return;
    const read = this.model.publicPlacementRead;
    const revision = read?.layout.revision ?? '';
    const planDigest = this.overallRecommendationPlan?.plan_digest ?? '';
    if (!read?.planSupported || revision !== this.overallRevision || planDigest !== this.overallPlanDigest) {
      this.overallOpen = false;
    }
  }

  private onExpand(): void {
    const plan = this.overallRecommendationPlan;
    if (!this.showOverallRecommendation || !plan) return;
    this.overallSelected = Array.from(defaultSelectedPlanKeys(plan));
    this.overallRevision = plan.revision;
    this.overallPlanDigest = plan.plan_digest;
    this.overallError = '';
    this.overallOpen = true;
  }

  private resetTimelineTakeover(): void {
    this.timelineTakeoverOpen = false;
    this.timelinePendingEdit = undefined;
    this.timelineKeepInactive = false;
    this.timelineTakeoverError = '';
    this.timelineTakeoverScope = '';
    this.timelineTakeoverRevision = '';
    this.timelineTakeoverDigest = '';
  }

  private onCancel(): void {
    if (this.timelineTakeoverOpen) {
      if (!this.timelineApplying) this.resetTimelineTakeover();
      return;
    }
    this.overallOpen = false;
  }

  private onDismiss(): void {
    const digest = this.model.publicPlacementRead?.recommendation.digest;
    if (!digest) return;
    overallRecommendationPreference.dismiss(
      overallRecommendationDismissKey(this.overallScopeKey(), this.formFactor, digest));
    this.dismissedRecommendationKeys = overallRecommendationPreference.snapshot();
    this.overallOpen = false;
  }

  private toggleOverallChange(key: string, selected: boolean): void {
    if (this.overallApplying) return;
    const next = this.overallSelected.filter((value: string) => value !== key);
    if (selected) next.push(key);
    this.overallSelected = next;
    this.overallError = '';
  }

  private async onConfirm(): Promise<void> {
    if (this.timelineTakeoverOpen) {
      await this.confirmTimelineTakeover();
      return;
    }
    if (this.overallApplying) return;
    const plan = this.overallRecommendationPlan;
    if (!plan || plan.revision !== this.overallRevision || plan.plan_digest !== this.overallPlanDigest) {
      this.overallOpen = false;
      return;
    }
    if (this.overallSelected.length === 0) {
      this.overallError = 'conversation_layout_recommendation_empty';
      return;
    }
    this.overallApplying = true;
    this.overallError = '';
    const outcome: UIPlacementOverallOutcome = await this.model.applyOverallRecommendation(
      plan, this.overallSelected);
    this.overallApplying = false;
    if (outcome === 'applied' || outcome === 'noop' || outcome === 'conflict') {
      this.overallOpen = false;
    } else if (outcome === 'invalid') {
      this.overallError = 'conversation_layout_recommendation_limit';
    } else if (outcome === 'unavailable') {
      this.overallError = 'conversation_layout_offline';
    } else {
      this.overallError = 'conversation_layout_unconfirmed';
    }
  }

  private async onRestore(): Promise<void> {
    if (this.undoingProtected || !this.showProtectedUndo) return;
    this.undoingProtected = true;
    await this.model.undoPublicProtectedPlacement();
    this.undoingProtected = false;
  }

  private overallLeafLabel(leaf: string): string {
    switch (leaf) {
      case 'binding': return tr('conversation_layout_leaf_binding');
      case 'visibility': return tr('conversation_layout_leaf_visibility');
      case 'order': return tr('conversation_layout_leaf_order');
      case 'limit': return tr('conversation_layout_leaf_limit');
      case 'variant': return tr('conversation_layout_leaf_variant');
      case 'slot': return tr('conversation_layout_leaf_slot');
      case 'entry_variant': return tr('conversation_layout_leaf_entry_variant');
      case 'indent': return tr('conversation_layout_leaf_indent');
      default: return tr('conversation_layout_recommendation_item');
    }
  }

  private overallValueLabel(value: string | undefined): string {
    if (value === undefined) return tr('conversation_layout_recommendation_unset');
    switch (value) {
      case 'pinned': return tr('conversation_layout_value_pinned');
      case 'more': return tr('conversation_layout_value_more');
      case 'hidden': return tr('conversation_layout_hidden');
      case 'full': return tr('conversation_layout_model_full');
      case 'compact': return tr('conversation_layout_model_compact');
      case 'inside': return tr('conversation_layout_background_fold');
      case 'outside': return tr('agent_expand');
      default: return value;
    }
  }

  private overallEntryLabel(regionId: string, entryId: string): string {
    if (entryId === BACKGROUND_ACTIVITY_PLACEMENT_ID) return tr('background_activity');
    for (const section of this.managedSections()) {
      const row = this.rows(section).find((candidate: UIPlacementRow) =>
        candidate.region.id === regionId && candidate.id === entryId);
      if (row) return tr(row.label);
    }
    return tr('conversation_layout_recommendation_item');
  }

  private overallRegionTitle(regionId: string): string {
    if (regionId === 'core/conversation.header') return tr(layoutSectionTitleKey('header'));
    if (regionId === 'core/message.footer') return tr(layoutSectionTitleKey('messages'));
    if (regionId === 'core/composer.actions') return tr(layoutSectionTitleKey('composer'));
    if (regionId === savedPromptPlacementRegion) return tr(layoutSectionTitleKey('prompts'));
    if (regionId === messageProcessBlocksRegion) return tr('background_activity');
    // Device-only tools share the message and composer Hub regions. Their own settings heading uses
    // layoutSectionTitleKey('device'); an overall region is titled by the shared Hub region above.
    for (const section of this.secondarySections()) {
      const first = this.rows(section)[0];
      if (first?.region.id === regionId) return tr(layoutSectionTitleKey(section));
    }
    return tr('conversation_layout_recommendation_region');
  }

  private overallChangeTitle(change: UIPlacementPlanChange): string {
    const leaf = this.overallLeafLabel(change.leaf);
    if (!change.id) return leaf;
    return this.overallEntryLabel(change.region_id, change.id) + ' · ' + leaf;
  }

  private overallChangeDetail(change: UIPlacementPlanChange): string {
    const entryLabel = (regionId: UIPlacementRegionID, entryId: UIPlacementID): string =>
      this.overallEntryLabel(regionId, entryId);
    const valueLabel = (value: string | undefined): string => this.overallValueLabel(value);
    const currentLabel = formatPlanValueLabel(change.region_id, change.current, change.leaf, entryLabel, valueLabel);
    const targetLabel = formatPlanValueLabel(change.region_id, change.target, change.leaf, entryLabel, valueLabel);
    const current = currentLabel === undefined ? tr('conversation_layout_recommendation_new') :
      tr('conversation_layout_recommendation_current').replace('{value}', currentLabel);
    const recommended = tr('conversation_layout_recommendation_next')
      .replace('{value}', targetLabel ?? this.overallValueLabel(undefined));
    return current + ' · ' + recommended;
  }

  private timelineChangeDetail(change: UIPlacementTimelinePlanChange): string {
    const current = change.current === undefined ? tr('conversation_layout_recommendation_new') :
      tr('conversation_layout_recommendation_current')
        .replace('{value}', this.overallValueLabel(change.current));
    const recommended = tr('conversation_layout_recommendation_next')
      .replace('{value}', this.overallValueLabel(change.target));
    return current + ' · ' + recommended;
  }

  private async editModelStyle(choice: ComposerModelChoice): Promise<void> {
    const key = this.editorKey();
    if (!this.styleOpen || key !== this.styleOwner || !this.canEditStyle() ||
      !this.modelStyle?.choices.includes(choice) || choice === this.modelStyle.variant) return;
    this.pendingStyle = choice === 'restore' ? undefined : choice;
    try {
      await this.model.editComposerModelVariant(this.formFactor, choice);
    } finally {
      if (this.styleOwner === key) this.pendingStyle = undefined;
    }
  }

  private async editBackgroundFold(folded: boolean): Promise<void> {
    if (!this.active || !this.model.connected || this.model.viewerRole !== 'full') return;
    await this.model.setBackgroundFolded(folded, this.formFactor);
  }

  private edit(row: UIPlacementRow, index: number, key: string, section: LayoutSection): void {
    const choice = this.choices(row)[index];
    if (!this.active || key !== this.editorKey() || !choice || choice === row.visibility) return;
    const current = this.rows(section).find((entry: UIPlacementRow) => entry.id === row.id);
    if (current?.canEdit && current.visibility === row.visibility && (choice !== 'restore' || current.canRestore)) {
      if (section === 'device') void this.look.setChatToolVisible(row.id, choice === 'more');
      else if (section === 'prompts') void this.model.editSavedPromptPlacement(this.formFactor, row.id, choice);
      else if (section === 'header') void this.model.editConversationHeader(this.formFactor, row.id as ConversationHeaderAction, choice);
      else if (section === 'messages' || section === 'composer') void this.model.editConversationActions(this.formFactor, section, row.id, choice);
      else void this.model.editSecondaryPlacement(this.formFactor, section, row.id, choice);
    }
  }

  private move(row: UIPlacementRow, delta: -1 | 1, key: string, section: LayoutSection): void {
    if (!this.active || key !== this.editorKey()) return;
    const read = section === 'prompts' ? this.model.activePrivatePlacements() : this.model.publicPlacementRead;
    const current = this.rows(section).find((entry: UIPlacementRow) => entry.id === row.id);
    if (!read || !current || current.visibility !== row.visibility ||
      current.moveUp !== row.moveUp || current.moveDown !== row.moveDown) return;
    const patch = placementMovePatch(read, this.formFactor, current, delta);
    if (patch) void this.model.movePlacement(patch);
  }

  private canReset(section: ConversationPlacementSection | 'prompts'): boolean {
    if (!this.active) return false;
    const rows = this.rows(section);
    if (!rows.some((row: UIPlacementRow) => row.canEdit)) return false;
    if (section === 'prompts') {
      const read = this.model.activePrivatePlacements();
      return read !== undefined && savedPromptPlacementReset(read, this.formFactor, rows.map((row: UIPlacementRow) => row.id)) !== undefined;
    }
    const read = this.model.publicPlacementRead;
    return read !== undefined && conversationPlacementReset(read, this.formFactor, section) !== undefined;
  }

  private reset(section: ConversationPlacementSection | 'prompts', key: string): void {
    if (key !== this.editorKey() || !this.canReset(section)) return;
    if (section === 'prompts') {
      void this.model.resetSavedPromptPlacements(this.formFactor, this.promptRows.map((row: UIPlacementRow) => row.id));
    } else {
      void this.model.resetConversationPlacements(this.formFactor, section);
    }
  }

  private groupEditable(group: SecondaryPlacementGroup): boolean {
    return secondaryPlacementSections(group).some((section: SecondaryPlacementSection) =>
      this.rows(section).some((row: UIPlacementRow) => row.canEdit));
  }

  private canResetGroup(group: SecondaryPlacementGroup): boolean {
    const read = this.model.publicPlacementRead;
    return this.active && read !== undefined && this.groupEditable(group) && secondaryPlacementReset(read, this.formFactor, group) !== undefined;
  }

  @Builder detail(key: string) {
    Text(tr(key))
      .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('secondary'))
      .maxFontScale(Tokens.typeMaxScale('secondary'))
      .fontColor(Colors.secondary)
      .width('100%')
  }

  @Builder rowTitle(label: string) {
    Text(label)
      .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('cardTitle'))
      .maxFontScale(Tokens.typeMaxScale('cardTitle'))
      .fontColor(Colors.ink)
      .constraintSize({ maxWidth: '100%' })
      .padding({ right: Tokens.inset, top: Tokens.fine, bottom: Tokens.fine })
  }

  @Builder modelSample(variant: ComposerModelVariant) {
    ComposerModelLabel({ compact: variant === 'compact', name: tr('conversation_layout_sample_model'), effort: tr('medium') })
      .padding(Tokens.gap).backgroundColor(Colors.control).borderRadius(Tokens.capsule).accessibilityLevel('no')
  }

  @Builder modelStyleRow(row: UIPlacementRow) {
    Button({ type: ButtonType.Normal }) {
      Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
        this.rowTitle(tr('model') + ' · ' + this.positionLabel(row.visibility, 'composer'))
        Row({ space: Tokens.gap }) {
          this.modelSample(this.modelStyle?.variant ?? 'full')
          SymbolGlyph(Symbols.expand).fontSize(Tokens.symbolFont).fontColor([Colors.secondary]).accessibilityLevel('no')
        }
      }.width('100%')
    }.attributeModifier(ButtonStyles.quiet).width('100%').enabled(this.active && this.model.connected)
      .accessibilityText(tr('conversation_layout_model_style') + ' · ' + this.positionLabel(row.visibility, 'composer') +
        ' · ' + this.modelStyleLabel(this.modelStyle?.variant ?? 'full'))
      .accessibilityDescription(tr('conversation_layout_model_hint'))
      .onClick(() => { this.styleOwner = this.editorKey(); this.styleOpen = true; })
      .id('settings.conversation-layout.model-style')
  }

  @Builder styleChoice(variant: ComposerModelVariant) {
    Button({ type: ButtonType.Normal }) {
      Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
        Row({ space: Tokens.gap }) {
          this.rowTitle(this.modelStyleLabel(variant))
          if ((this.pendingStyle ?? this.modelStyle?.variant) === variant) {
            SymbolGlyph(Symbols.check).fontSize(Tokens.symbolFont).fontColor([Colors.link]).accessibilityLevel('no')
          }
        }
        this.modelSample(variant)
      }.width('100%')
    }.attributeModifier(ButtonStyles.quiet).width('100%').enabled(this.canEditStyle())
      .accessibilityText(this.modelStyleLabel(variant))
      .accessibilityDescription(tr(variant === 'compact' ? 'conversation_layout_compact_hint' : 'conversation_layout_full_hint'))
      .accessibilitySelected((this.pendingStyle ?? this.modelStyle?.variant) === variant)
      .onClick(() => { void this.editModelStyle(variant); })
      .id('settings.model.style.' + variant)
  }

  @Builder styleSheet() {
    Scroll() {
      Column({ space: Tokens.gap }) {
        if (placementEditorNoticeKey(this.model.publicPlacementEditorStatus)) {
          this.detail(placementEditorNoticeKey(this.model.publicPlacementEditorStatus))
        }
        if (this.modelStyle && this.modelRow) {
          this.modelSample(this.pendingStyle ?? this.modelStyle.variant)
          this.detail('conversation_layout_model_hint')
          this.positionRow(this.modelRow, tr('model'), this.styleOwner, 'composer')
          Divider().strokeWidth(Tokens.divider).color(Colors.divider)
          if (this.modelStyle.choices.includes('full')) this.styleChoice('full')
          if (this.modelStyle.choices.includes('compact')) this.styleChoice('compact')
          if (this.modelStyle.choices.includes('restore')) {
            Button(tr('conversation_layout_restore_style')).attributeModifier(ButtonStyles.quiet)
              .enabled(this.canEditStyle()).onClick(() => { void this.editModelStyle('restore'); })
              .id('settings.model.style.restore')
          }
        }
      }.width('100%').padding({ left: Tokens.page, right: Tokens.page, bottom: Tokens.page + this.styleInset })
    }.width('100%').id('settings.model.sheet').onAreaChange(() => this.measureStyleSheet())
  }

  @Builder positionRow(row: UIPlacementRow, label: string, key: string, section: LayoutSection) {
    Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
      this.rowTitle(label)
      Select(this.choices(row).map((choice: UIPlacementChoice): SelectOption => ({ value: this.positionLabel(choice, section) })))
        .attributeModifier(SelectStyles.inline)
        .selected(this.choices(row).indexOf(row.visibility))
        .value(this.positionLabel(row.visibility, section))
        .enabled(this.active && row.canEdit)
        .accessibilityText(label + ' · ' + this.positionLabel(row.visibility, section))
        .accessibilityDescription(tr('conversation_layout_position_hint'))
        .onSelect((index: number) => this.edit(row, index, key, section))
        .id('settings.conversation-layout.' + row.id)
      if (row.moveUp || row.moveDown) {
        LayoutMoveButtons({ label: label + ' · ' + this.positionLabel(row.visibility, section),
          identity: 'settings.conversation-layout.' + row.id,
          canMoveUp: this.active && row.canEdit && !!row.moveUp, canMoveDown: this.active && row.canEdit && !!row.moveDown,
          onMove: (delta: -1 | 1) => this.move(row, delta, key, section) })
      }
    }.width('100%').padding(Tokens.inset)
  }

  private backgroundFoldOptions(): SelectOption[] {
    return [
      { value: tr('conversation_layout_background_fold') },
      { value: tr('agent_expand') },
    ];
  }

  private backgroundFoldLabel(folded: boolean): string {
    return folded ? tr('conversation_layout_background_fold') : tr('agent_expand');
  }

  @Computed get sidebarVariantEditor(): SidebarConversationVariantEditor | undefined {
    return sidebarConversationsVariantEditor(
      this.model.publicPlacementRead,
      this.formFactor,
      this.model.legacySidebarDerivedNavServer,
      isSidebarDerivedNavEnabled(),
    );
  }

  private sidebarVariantLabel(choice: SidebarConversationVariantChoice): string {
    if (choice === 'three-column') return tr('conversation_layout_sidebar_mode_three_column');
    if (choice === 'restore') return tr('conversation_layout_restore');
    return tr('conversation_layout_sidebar_mode_default');
  }

  private sidebarVariantOptions(editor: SidebarConversationVariantEditor): SelectOption[] {
    return editor.choices.map((choice: SidebarConversationVariantChoice): SelectOption => ({
      value: this.sidebarVariantLabel(choice),
    }));
  }

  @Builder sidebarVariantRow(editor: SidebarConversationVariantEditor) {
    Column() {
      Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
        this.rowTitle(tr('conversation_layout_sidebar_mode'))
        Select(this.sidebarVariantOptions(editor))
          .attributeModifier(SelectStyles.inline)
          .selected(Math.max(0, editor.choices.indexOf(editor.variant)))
          .value(this.sidebarVariantLabel(editor.variant))
          .enabled(this.canEditStyle())
          .accessibilityText(tr('conversation_layout_sidebar_mode') + ' · ' + this.sidebarVariantLabel(editor.variant))
          .onSelect((index: number) => {
            const choice = editor.choices[index];
            if (choice) void this.model.editSidebarConversationVariant(this.formFactor, choice);
          })
          .id('settings.conversation-layout.sidebar-variant')
      }.width('100%').padding(Tokens.inset)
    }.backgroundColor(Colors.surface).borderRadius(Tokens.card).width('100%')
  }

  @Builder backgroundActivityRow() {
    Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
      this.rowTitle(tr('background_activity'))
      Select(this.backgroundFoldOptions())
        .attributeModifier(SelectStyles.inline)
        .selected(this.model.backgroundFoldEnabled() ? 0 : 1)
        .value(this.backgroundFoldLabel(this.model.backgroundFoldEnabled()))
        .enabled(this.active && this.model.connected && this.model.viewerRole === 'full')
        .accessibilityText(tr('background_activity') + ' · ' +
          this.backgroundFoldLabel(this.model.backgroundFoldEnabled()))
        .accessibilityDescription(tr('conversation_layout_background_activity_hint'))
        .onSelect((index: number) => { void this.editBackgroundFold(index === 0); })
        .id('settings.conversation-layout.background-activity')
    }.width('100%').padding(Tokens.inset)
  }

  @Computed get compactFocus(): UIPlacementPlan | undefined {
    const read = this.model.publicPlacementRead;
    const plan = this.serverPresetPlan;
    if (!read || read.planSupported !== true || !plan ||
      plan.revision !== read.layout.revision || plan.scope !== harmonyPlacementScope(this.formFactor)) {
      return undefined;
    }
    return plan;
  }

  @Computed get undoFocus(): boolean {
    const read = this.model.publicPlacementRead;
    return read?.protectedUndo?.preset_id === COMPACT_FOCUS_PRESET_ID && protectedUndoPatch(read) !== undefined;
  }

  private changeFocus(key: string, plan: UIPlacementPlan | undefined, undo: boolean): void {
    const read = this.model.publicPlacementRead;
    if (!read || !this.canEditStyle() || key !== this.editorKey() || plan !== this.compactFocus || undo !== this.undoFocus) return;
    const patch = undo
      ? protectedUndoPatch(read)
      : (plan ? applyServerPlanPatch(read, plan, presetApplicableKeys(plan)) : undefined);
    if (patch) void this.model.movePlacement(patch);
  }

  @Builder focusSection(plan: UIPlacementPlan | undefined, undo: boolean, key: string) {
    Column({ space: Tokens.gap }) {
      if (undo) {
        this.detail('conversation_layout_compact_restore')
      } else if (plan) {
        Text(tr(isSingularCount(planOverrideCount(plan))
          ? 'conversation_layout_compact_preview_one' : 'conversation_layout_compact_preview')
          .replace('{count}', String(presetChangeCount(plan)))
          .replace('{custom}', String(planOverrideCount(plan))))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).width('100%')
        if (presetGlobalChangeCount(plan) > 0) this.detail('conversation_layout_compact_global')
      }
      PhoneSettingsRow({ label: tr(undo ? 'conversation_layout_compact_undo' : 'conversation_layout_compact_apply'),
        symbol: undo ? Symbols.refresh : Symbols.appearance, tint: Colors.link, last: true,
        identity: 'settings.conversation-layout.compact-focus', action: () => this.changeFocus(key, plan, undo) })
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  private timelinePositionChoices(row: HarmonyTimelineClassRow): HarmonyTimelinePositionChoice[] {
    return row.canRestore ? ['inside', 'outside', 'restore'] : ['inside', 'outside'];
  }

  private timelinePositionLabel(choice: HarmonyTimelinePositionChoice): string {
    switch (choice) {
      case 'inside': return tr('timeline_editor_position_inside');
      case 'outside': return tr('timeline_editor_position_outside');
      case 'restore': return tr('conversation_layout_restore');
    }
  }

  private timelineInactiveChoiceLabel(choice: HarmonyTimelineInactiveChoice): string {
    return timelineInactiveChoiceLabelKeys(choice).map((key: string) => tr(key)).join(' · ');
  }

  private timelineInactiveChoiceKey(choice: HarmonyTimelineInactiveChoice): string {
    return choice.scope + ':' + choice.kind + ':' + (choice.classId ?? '') + ':' +
      (choice.position ?? choice.disclosure ?? choice.grouping ?? choice.style ?? '');
  }

  private requestTimelinePosition(row: HarmonyTimelineClassRow, index: number, key: string): void {
    if (!this.active || key !== this.editorKey() || this.model.viewerRole !== 'full') return;
    const editor = this.timelineEditor;
    const read = this.model.publicPlacementRead;
    if (!editor || !read || !editor.canEdit) return;
    const current = editor.rows.find((candidate: HarmonyTimelineClassRow) => candidate.classId === row.classId);
    const choice = this.timelinePositionChoices(row)[index];
    if (!current || !choice || choice === current.position) return;
    if (choice === 'restore') {
      const patch = timelineClearOverridePatch(read, this.formFactor, current.classId);
      if (patch) void this.model.editTimelinePlacement(patch);
      return;
    }
    if (editor.needsTakeover) {
      this.timelinePendingEdit = {
        classId: current.classId,
        position: choice,
        summary: tr(current.labelKey) + ' · ' + this.timelinePositionLabel(choice),
      };
      this.timelineKeepInactive = false;
      this.timelineTakeoverError = '';
      this.timelineTakeoverScope = editor.scope;
      this.timelineTakeoverRevision = editor.revision;
      this.timelineTakeoverDigest = editor.recommendationDigest;
      this.timelineTakeoverOpen = true;
      return;
    }
    const patch = timelinePositionEditPatch(read, this.formFactor, current.classId, choice);
    if (patch) void this.model.editTimelinePlacement(patch);
  }

  private async confirmTimelineTakeover(): Promise<void> {
    if (this.timelineApplying) return;
    const editor = this.timelineEditor;
    const read = this.model.publicPlacementRead;
    const pending = this.timelinePendingEdit;
    if (!this.active || !this.model.connected || !editor || !read || !pending ||
      !timelineTakeoverStillCurrent(editor, this.timelineTakeoverScope,
        this.timelineTakeoverRevision, this.timelineTakeoverDigest)) {
      this.resetTimelineTakeover();
      return;
    }
    if (this.model.viewerRole !== 'full' || !editor.canEdit) {
      this.timelineTakeoverError = placementEditorNoticeKey(this.model.publicPlacementEditorStatus);
      return;
    }
    const keepInactive = editor.inactiveChoices.length > 0 ? this.timelineKeepInactive : undefined;
    const patch: UIPlacementPatch | undefined = timelinePositionEditPatch(
      read, this.formFactor, pending.classId, pending.position, keepInactive);
    if (!patch) {
      this.resetTimelineTakeover();
      return;
    }
    this.timelineApplying = true;
    this.timelineTakeoverError = '';
    let saved = false;
    try {
      saved = await this.model.editTimelinePlacement(patch);
    } finally {
      this.timelineApplying = false;
    }
    const outcome = resolveTimelineTakeoverOutcome(
      saved,
      this.active && this.model.connected ? this.timelineEditor : undefined,
      this.timelineTakeoverScope,
      this.timelineTakeoverRevision,
      this.timelineTakeoverDigest,
      this.model.publicPlacementEditorStatus,
    );
    if (outcome.close) {
      this.resetTimelineTakeover();
    } else {
      this.timelineTakeoverError = outcome.errorKey;
    }
  }

  @Builder timelineClassRow(row: HarmonyTimelineClassRow, key: string) {
    Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
      this.rowTitle(tr(row.labelKey))
      Select(this.timelinePositionChoices(row).map((choice: HarmonyTimelinePositionChoice): SelectOption => ({
        value: this.timelinePositionLabel(choice),
      })))
        .attributeModifier(SelectStyles.inline)
        .selected(Math.max(0, this.timelinePositionChoices(row).indexOf(row.position)))
        .value(this.timelinePositionLabel(row.position))
        .enabled(this.active && this.model.viewerRole === 'full' && row.canEdit)
        .accessibilityText(tr(row.labelKey) + ' · ' + this.timelinePositionLabel(row.position))
        .onSelect((index: number) => this.requestTimelinePosition(row, index, key))
        .id('settings.conversation-layout.timeline.' + row.classId)
    }.width('100%').padding(Tokens.inset)
  }

  @Builder timelineTakeoverSheet() {
    Scroll() {
      Column({ space: Tokens.gap }) {
        this.detail('timeline_takeover_all_assistants_notice')
        if (this.timelinePendingEdit) {
          Column() {
            Text(this.timelinePendingEdit.summary)
              .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontColor(Colors.ink).width('100%').padding(Tokens.inset)
          }.backgroundColor(Colors.surface).borderRadius(Tokens.card).width('100%')
        }
        if (this.timelineEditor && this.timelineEditor.inactiveChoices.length > 0) {
          this.sectionHeading('timeline_takeover_inactive_heading')
          Column() {
            ForEach(this.timelineEditor.inactiveChoices, (choice: HarmonyTimelineInactiveChoice, index: number) => {
              if (index > 0) Divider().strokeWidth(Tokens.divider).color(Colors.divider)
              Text(this.timelineInactiveChoiceLabel(choice))
                .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.secondary).width('100%').padding(Tokens.inset)
            }, (choice: HarmonyTimelineInactiveChoice) => this.timelineInactiveChoiceKey(choice))
          }.backgroundColor(Colors.surface).borderRadius(Tokens.card).width('100%')
          Row({ space: Tokens.gap }) {
            this.rowTitle(tr('timeline_takeover_keep_inactive'))
            Blank().layoutWeight(1)
            Checkbox({ name: 'settings.timeline-takeover.keep-inactive' })
              .select(this.timelineKeepInactive)
              .selectedColor(Colors.action)
              .enabled(!this.timelineApplying)
              .accessibilityText(tr('timeline_takeover_keep_inactive'))
              .onChange((selected: boolean) => { this.timelineKeepInactive = selected; })
              .id('settings.timeline-takeover.keep-inactive')
          }.width('100%').padding(Tokens.inset).backgroundColor(Colors.surface).borderRadius(Tokens.card)
        }
        if (this.timelineTakeoverError) this.detail(this.timelineTakeoverError)
        Button(tr('timeline_takeover_confirm'))
          .attributeModifier(ButtonStyles.primary)
          .width('100%')
          .enabled(!this.timelineApplying)
          .onClick(() => { void this.onConfirm(); })
          .id('settings.timeline-takeover.confirm')
      }.width('100%').padding({ left: Tokens.page, right: Tokens.page, bottom: Tokens.page + this.timelineTakeoverInset })
    }.width('100%').id('settings.timeline-takeover.sheet').onAreaChange(() => this.measureTimelineTakeoverSheet())
  }

  @Builder backgroundActivitySection() {
    Column({ space: Tokens.gap }) {
      this.sectionHeading('background_activity')
      if (this.timelineEditor) {
        if (this.timelineEditor.needsTakeover) this.detail('timeline_takeover_all_assistants_notice')
        Column() {
          ForEach(this.timelineEditor.rows, (row: HarmonyTimelineClassRow, index: number) => {
            if (index > 0) Divider().strokeWidth(Tokens.divider).color(Colors.divider)
            this.timelineClassRow(row, this.editorKey())
          }, (row: HarmonyTimelineClassRow) => this.editorKey() + ':' + row.classId + ':' +
            row.position + ':' + String(row.canEdit) + ':' + String(row.canRestore))
        }.backgroundColor(Colors.surface).borderRadius(Tokens.card).width('100%')
      } else {
        Column() {
          this.backgroundActivityRow()
        }.backgroundColor(Colors.surface).borderRadius(Tokens.card).width('100%')
        this.detail('conversation_layout_background_activity_hint')
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
      .bindSheet($$this.timelineTakeoverOpen, this.timelineTakeoverSheet(), {
        title: { title: tr('timeline_takeover_title') }, height: SheetSize.MEDIUM, showClose: true,
        onAppear: () => this.measureTimelineTakeoverSheet(),
        onWillDismiss: (dismiss: DismissSheetAction): void => {
          if (!this.timelineApplying) {
            this.onCancel();
            dismiss.dismiss();
          }
        },
        onDisappear: (): void => {
          if (!this.timelineTakeoverOpen && !this.timelineApplying) {
            this.resetTimelineTakeover();
          }
        }
      })
  }

  @Builder placementRows(section: LayoutSection) {
    Column() {
      ForEach(this.rows(section), (row: UIPlacementRow, index: number) => {
        if (index > 0) Divider().strokeWidth(Tokens.divider).color(Colors.divider)
        if (section === 'composer' && row.id === modelID && this.modelStyle) {
          this.modelStyleRow(row)
        } else {
          this.positionRow(row, section === 'prompts' ? row.label : tr(row.label), this.editorKey(), section)
        }
      }, (row: UIPlacementRow, index: number) => this.editorKey() + ':' + row.id + ':' +
        (section === 'prompts' ? row.label : tr(row.label)) + ':' + this.positionLabel(row.visibility, section) +
        ':' + String(row.canEdit) + ':' + String(row.canRestore) + ':' + String(index === 0) + ':' +
        JSON.stringify([row.moveUp, row.moveDown]))
    }.backgroundColor(Colors.surface).borderRadius(Tokens.card).width('100%')
  }

  @Builder sectionHeading(key: string) {
    Text(tr(key))
      .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('cardTitle'))
      .maxFontScale(Tokens.typeMaxScale('cardTitle'))
      .fontColor(Colors.ink)
      .accessibilityGroup(true)
  }

  @Builder areaHeading(key: string) {
    Text(tr(key)).fontSize(Tokens.typeSize('pageTitle', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('pageTitle')).maxFontScale(Tokens.typeMaxScale('pageTitle'))
      .fontWeight(FontWeight.Bold).fontColor(Colors.ink).accessibilityGroup(true)
  }

  @Builder restoreSection(section: ConversationPlacementSection | 'prompts', title: string, key: string) {
    Button(tr('conversation_layout_restore_section'))
      .attributeModifier(ButtonStyles.quiet)
      .enabled(this.canReset(section))
      .accessibilityText(tr(title) + ' · ' + tr('conversation_layout_restore_section'))
      .onClick(() => this.reset(section, key))
      .id('settings.conversation-layout.restore.' + section)
  }

  @Builder secondaryGroup(group: SecondaryPlacementGroup, key: string) {
    Column({ space: Tokens.gap }) {
      Button({ type: ButtonType.Normal }) {
        Row({ space: Tokens.gap }) {
          this.sectionHeading(groupLabel(group))
          Blank().layoutWeight(1)
          SymbolGlyph(this.expandedGroup === group ? Symbols.up : Symbols.down)
            .fontSize(Tokens.symbolFont).fontColor([Colors.secondary]).accessibilityLevel('no')
        }.width('100%').padding(Tokens.inset)
      }
      .attributeModifier(ButtonStyles.secondary)
      .width('100%').constraintSize({ minHeight: Tokens.touch })
      .accessibilityText(tr(groupLabel(group)))
      .accessibilityDescription(tr(this.expandedGroup === group ? 'agent_collapse' : 'agent_expand'))
      .onClick(() => { this.expandedGroup = this.expandedGroup === group ? undefined : group; })
      .id('settings.conversation-layout.group.' + group)
      if (this.expandedGroup === group) {
        ForEach(secondaryPlacementSections(group), (section: SecondaryPlacementSection) => {
          this.sectionHeading(secondarySectionLabel(section))
          this.placementRows(section)
        }, (section: SecondaryPlacementSection) => section)
        if (this.model.publicPlacementEditorStatus === 'ready' && !this.groupEditable(group)) this.detail('conversation_layout_legacy')
        Button(tr('conversation_layout_restore_group'))
          .attributeModifier(ButtonStyles.quiet)
          .enabled(this.canResetGroup(group))
          .accessibilityText(tr(groupLabel(group)) + ' · ' + tr('conversation_layout_restore_group'))
          .onClick(() => {
            if (this.editorKey() === key && this.canResetGroup(group)) void this.model.resetSecondaryPlacements(this.formFactor, group);
          })
          .id('settings.conversation-layout.restore-group.' + group)
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder publicSection(section: ConversationPlacementSection, title: string) {
    Column({ space: Tokens.gap }) {
      this.sectionHeading(title)
      this.placementRows(section)
      if (section === 'header') this.detail('conversation_layout_title_overflow')
      if (this.model.publicPlacementEditorStatus === 'ready' &&
        this.rows(section).every((row: UIPlacementRow) => !row.canEdit)) this.detail('conversation_layout_legacy')
      this.restoreSection(section, title, this.editorKey())
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder promptSection() {
    this.sectionHeading(layoutSectionTitleKey('prompts'))
    this.detail('conversation_layout_prompt_scope')
    if (this.promptRows.length > 0) {
      this.placementRows('prompts')
      this.restoreSection('prompts', layoutSectionTitleKey('prompts'), this.editorKey())
    } else if (this.promptStore.state === 'ready') {
      this.detail('conversation_layout_no_prompts')
    }
    if (placementEditorNoticeKey(this.model.privatePlacementEditorStatus)) {
      this.detail(placementEditorNoticeKey(this.model.privatePlacementEditorStatus))
    }
    if (this.promptStore.state === 'failed') {
      Text(this.promptStore.error)
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary)
    }
    if (this.model.privatePlacementEditorStatus === 'unavailable' || this.promptStore.state === 'failed') {
      Button(tr('retry')).attributeModifier(ButtonStyles.quiet).enabled(this.active)
        .onClick(() => {
          if (!this.active) return;
          if (this.model.privatePlacementEditorStatus === 'unavailable') void this.model.retryPrivatePlacements();
          if (this.promptStore.state === 'failed') void this.promptStore.refresh(this.model);
        }).id('settings.conversation-layout.prompts.retry')
    }
  }

  @Builder protectedUndoCard() {
    Button(tr('conversation_layout_undo_last_layout_change'))
      .attributeModifier(ButtonStyles.quiet)
      .width('100%').enabled(!this.undoingProtected)
      .accessibilityText(tr('conversation_layout_undo_last_layout_change'))
      .onClick(() => { void this.onRestore(); })
      .id('settings.conversation-layout.undo-protected')
  }

  @Builder overallRecommendationCard() {
    Column({ space: Tokens.fine }) {
      Button({ type: ButtonType.Normal }) {
        Row({ space: Tokens.gap }) {
          SymbolGlyph(Symbols.refresh).fontSize(Tokens.symbolFont).fontColor([Colors.link]).accessibilityLevel('no')
          Column({ space: Tokens.fine }) {
            this.rowTitle(tr('conversation_layout_recommendation_title'))
            Text(tr('conversation_layout_recommendation_changes')
              .replace('{count}', String(this.overallRecommendationPlan ? planTotalChangeCount(this.overallRecommendationPlan) : 0)))
              .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.secondary)
          }.alignItems(HorizontalAlign.Start).layoutWeight(1)
          SymbolGlyph(Symbols.expand).fontSize(Tokens.symbolFont).fontColor([Colors.secondary]).accessibilityLevel('no')
        }.width('100%').padding(Tokens.inset)
      }.attributeModifier(ButtonStyles.quiet).width('100%')
      .accessibilityText(tr('conversation_layout_recommendation_title') + ' · ' +
        tr('conversation_layout_recommendation_changes')
          .replace('{count}', String(this.overallRecommendationPlan ? planTotalChangeCount(this.overallRecommendationPlan) : 0)))
      .onClick(() => this.onExpand())
      .id('settings.conversation-layout.recommendation')
      Button(tr('conversation_layout_recommendation_dismiss'))
        .attributeModifier(ButtonStyles.quiet)
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .enabled(!this.overallApplying)
        .onClick(() => this.onDismiss())
        .id('settings.conversation-layout.recommendation.dismiss')
    }.width('100%').backgroundColor(Colors.surface).borderRadius(Tokens.card)
  }

  @Builder overallChangeRow(change: UIPlacementPlanChange) {
    Row({ space: Tokens.gap }) {
      Checkbox({ name: change.key })
        .select(this.overallSelected.includes(change.key))
        .selectedColor(Colors.action).unselectedColor(Colors.secondary)
        .enabled(!this.overallApplying)
        .accessibilityText(this.overallChangeTitle(change))
        .onChange((selected: boolean) => this.toggleOverallChange(change.key, selected))
      Column({ space: Tokens.fine }) {
        Text(this.overallChangeTitle(change))
          .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .fontColor(Colors.ink).width('100%')
        Text(this.overallChangeDetail(change))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).width('100%')
        if (change.state === 'overrides' || change.state === 'dormant') {
          Text(tr('conversation_layout_recommendation_override'))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary).width('100%')
        }
      }.alignItems(HorizontalAlign.Start).layoutWeight(1)
    }.width('100%').padding(Tokens.inset)
  }

  @Builder overallRegionGroup(group: ServerPlanRegionGroup) {
    Column({ space: Tokens.fine }) {
      this.sectionHeading(this.overallRegionTitle(group.regionId))
      Column() {
        ForEach(group.changes, (change: UIPlacementPlanChange, index: number) => {
          if (index > 0) Divider().strokeWidth(Tokens.divider).color(Colors.divider)
          this.overallChangeRow(change)
        }, (change: UIPlacementPlanChange) => change.key + ':' +
          String(this.overallSelected.includes(change.key)))
      }.backgroundColor(Colors.surface).borderRadius(Tokens.card).width('100%')
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder overallTimelineChangeRow(change: UIPlacementTimelinePlanChange) {
    Row({ space: Tokens.gap }) {
      Checkbox({ name: change.key })
        .select(this.overallSelected.includes(change.key))
        .selectedColor(Colors.action).unselectedColor(Colors.secondary)
        .enabled(!this.overallApplying)
        .accessibilityText(tr(timelineClassLabelKey(change.class_id)))
        .onChange((selected: boolean) => this.toggleOverallChange(change.key, selected))
      Column({ space: Tokens.fine }) {
        Text(tr(timelineClassLabelKey(change.class_id)))
          .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .fontColor(Colors.ink).width('100%')
        Text(this.timelineChangeDetail(change))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).width('100%')
        if (change.state === 'overrides' || change.state === 'dormant') {
          Text(tr('conversation_layout_recommendation_override'))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary).width('100%')
        }
      }.alignItems(HorizontalAlign.Start).layoutWeight(1)
    }.width('100%').padding(Tokens.inset)
  }

  @Builder overallTimelineGroup(changes: readonly UIPlacementTimelinePlanChange[]) {
    Column({ space: Tokens.fine }) {
      this.sectionHeading('background_activity')
      Column() {
        ForEach(changes, (change: UIPlacementTimelinePlanChange, index: number) => {
          if (index > 0) Divider().strokeWidth(Tokens.divider).color(Colors.divider)
          this.overallTimelineChangeRow(change)
        }, (change: UIPlacementTimelinePlanChange) => change.key + ':' +
          String(this.overallSelected.includes(change.key)))
      }.backgroundColor(Colors.surface).borderRadius(Tokens.card).width('100%')
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder overallSheet() {
    Scroll() {
      Column({ space: Tokens.gap }) {
        this.detail('conversation_layout_recommendation_hint')
        if (this.overallError) this.detail(this.overallError)
        if (this.overallRecommendationPlan) {
          ForEach(groupPlanChangesByRegion(this.overallRecommendationPlan), (group: ServerPlanRegionGroup) => {
            this.overallRegionGroup(group)
          }, (group: ServerPlanRegionGroup) => group.regionId)
          if (this.overallRecommendationPlan.timeline_changes && this.overallRecommendationPlan.timeline_changes.length > 0) {
            this.overallTimelineGroup(this.overallRecommendationPlan.timeline_changes)
          }
        }
        Row({ space: Tokens.gap }) {
          Button(tr('cancel')).attributeModifier(ButtonStyles.secondary).layoutWeight(1)
            .enabled(!this.overallApplying).onClick(() => this.onCancel())
          Button(tr('conversation_layout_recommendation_apply')
            .replace('{count}', String(this.overallSelected.length)))
            .attributeModifier(ButtonStyles.primary).layoutWeight(1)
            .enabled(!this.overallApplying && this.overallSelected.length > 0)
            .onClick(() => { void this.onConfirm(); })
            .id('settings.conversation-layout.recommendation.apply')
        }.width('100%')
      }.width('100%').padding({ left: Tokens.page, right: Tokens.page, bottom: Tokens.page + this.overallInset })
    }.width('100%').id('settings.overall-recommendation.sheet').onAreaChange(() => this.measureOverallSheet())
  }

  build() {
    Scroll() {
      Column({ space: Tokens.inset }) {
        if (this.showOverallRecommendation) this.overallRecommendationCard()
        if (this.showProtectedUndo) this.protectedUndoCard()
        this.areaHeading('conversation_layout_sidebar')
        SidebarLayoutSettings({ model: this.model, active: this.active, collapsible: true })
        this.sectionHeading(secondarySectionLabel('sidebarConversations'))
        if (this.sidebarVariantEditor) this.sidebarVariantRow(this.sidebarVariantEditor)
        this.placementRows('sidebarConversations')
        this.areaHeading('conversation_layout_chat')
        this.detail(this.formFactor === 'compact' ? 'conversation_layout_scope_compact' : 'conversation_layout_scope_regular')
        if (placementEditorNoticeKey(this.model.publicPlacementEditorStatus)) {
          this.detail(placementEditorNoticeKey(this.model.publicPlacementEditorStatus))
        }
        if (this.model.publicPlacementEditorStatus === 'unavailable') {
          Button(tr('retry'))
            .attributeModifier(ButtonStyles.quiet)
            .enabled(this.active)
            .onClick(() => { if (this.active) void this.model.retryPublicPlacements(); })
            .id('settings.conversation-layout.retry')
        }
        if (this.canEditStyle() && (this.undoFocus || (this.compactFocus !== undefined && presetChangeCount(this.compactFocus) > 0))) {
          this.focusSection(this.compactFocus, this.undoFocus, this.editorKey())
        }
        this.publicSection('composer', 'conversation_layout_composer')
        this.publicSection('header', 'conversation_layout_header')
        this.publicSection('messages', 'conversation_layout_messages')
        this.backgroundActivitySection()
        this.promptSection()
        this.sectionHeading(layoutSectionTitleKey('device'))
        this.placementRows('device')
        if (this.look.error === 'device_look_storage_failed') this.detail(this.look.error)
        this.areaHeading('conversation_layout_other')
        ForEach(secondaryGroups, (group: SecondaryPlacementGroup) => {
          this.secondaryGroup(group, this.editorKey())
        }, (group: SecondaryPlacementGroup) => this.editorKey() + ':' + group)
      }.width('100%').padding(Tokens.page).alignItems(HorizontalAlign.Start)
        .bindSheet($$this.overallOpen, this.overallSheet(), {
          title: { title: tr('conversation_layout_recommendation_title') }, height: SheetSize.LARGE, showClose: true,
          onAppear: () => this.measureOverallSheet()
        })
    }.width('100%').height('100%').align(Alignment.TopStart)
      .backgroundColor(Colors.sheetBackground)
      .id('settings.conversation-layout')
      .bindSheet($$this.styleOpen, this.styleSheet(), {
        title: { title: tr('conversation_layout_model_style') }, height: SheetSize.MEDIUM, showClose: true,
        onAppear: () => this.measureStyleSheet()
      })
  }
}
