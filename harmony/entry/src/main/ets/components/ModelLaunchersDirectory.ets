import { Colors } from '../design/Colors';
import { ButtonStyles, SelectStyles } from '../design/Controls';
import { PersonaSectionLabel, PersonaSheetHeader, PersonaStatusPill } from '../design/NormalizedPrimitives';
import { PhoneSectionTitle, PhoneStyle } from '../design/PhoneStyle';
import { Symbols } from '../design/Symbols';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { cursorPermissionModes } from '../core/PhoneSettingsPermissions';
import {
  needsCursorModelConfigTierProbe,
  resolveAuthoritativeCursorPermissionTier,
  unifiedPermissionTierTitleKey
} from '../core/UnifiedPermissionTier';
import {
  extractUrlHost,
  formatQuotaAmount,
  GroupedLaunchersDirectory,
  groupLaunchersForDirectory,
  isManagedLauncher,
  LauncherCheck,
  LauncherQuotaAnswer,
  LauncherQuotaPool,
  LauncherQuotaUsage,
  LauncherQuotaWindow,
  LauncherSync,
  launcherTitle,
  LauncherView,
  parseLauncherCheck,
  parseLauncherQuota,
  parseLauncherSyncList,
  parseLauncherView,
  RcFileLauncherGroup
} from '../core/ProviderWizard';
import { AdminWorkspace } from '../models/AdminWorkspace';
import { ClientModel } from '../models/ClientModel';
import { settingsV2StateStore } from '../models/SettingsV2State';
import { toastCenter } from '../models/ToastCenter';
import { ResourceRow, Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { ProviderWizardSheet } from './ProviderWizardSheet';

@ComponentV2
export struct ModelLaunchersDirectory {
  @Require @Param model: ClientModel;
  @Require @Param workspace: AdminWorkspace;
  @Event onRefresh: () => void = () => {};
  @Event onOpenPermissions: () => void = () => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private query: string = '';
  @Local private showHidden: boolean = false;
  @Local private wizardOpen: boolean = false;
  @Local private wizardExisting: LauncherView | undefined = undefined;
  @Local private detailOpen: boolean = false;
  @Local private detailName: string = '';
  @Local private quotaLoading: boolean = false;
  @Local private quotaAnswer: LauncherQuotaAnswer | undefined = undefined;
  @Local private checkLoading: boolean = false;
  @Local private checkResult: LauncherCheck | undefined = undefined;
  @Local private showSourceDefinition: boolean = false;
  @Local private confirmDelete: boolean = false;
  @Local private persistedModelTier: string = '';
  @Local private savingCursorMode: boolean = false;
  @Local private cursorModeOverride: string = '';
  @Local private cursorModeError: string = '';
  @Local private actionBusy: boolean = false;
  private mounted: boolean = false;
  private cursorProbeSeq: number = 0;
  private quotaSeq: number = 0;
  private checkSeq: number = 0;
  private cursorSaveSeq: number = 0;
  private actionSeq: number = 0;
  private scopeSeq: number = 0;

  aboutToAppear(): void {
    this.mounted = true;
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.scopeSeq++;
    this.invalidateDetailOps();
  }

  @Monitor('model', 'model.profile')
  onScopeChanged(): void {
    this.scopeSeq++;
    this.invalidateDetailOps();
    this.detailOpen = false;
    this.wizardOpen = false;
    this.detailName = '';
    this.wizardExisting = undefined;
    this.confirmDelete = false;
  }

  @Monitor('detailOpen')
  onDetailOpenChanged(): void {
    if (!this.detailOpen) {
      this.invalidateDetailOps();
      this.confirmDelete = false;
    }
  }

  private invalidateDetailOps(): void {
    this.cursorProbeSeq++;
    this.quotaSeq++;
    this.checkSeq++;
    this.cursorSaveSeq++;
    this.actionSeq++;
    this.quotaLoading = false;
    this.checkLoading = false;
    this.savingCursorMode = false;
    this.actionBusy = false;
  }

  private ownerScope(owner: ClientModel): string {
    return typeof owner.scope === 'function' ? owner.scope() : (owner.profile?.id || '');
  }

  private ownerGeneration(owner: ClientModel): number {
    return typeof owner.connectionGeneration === 'function' ? owner.connectionGeneration() : 0;
  }

  private ownerStillOwns(owner: ClientModel, generation: number, scope: string): boolean {
    return owner === this.model && (typeof owner.owns === 'function' ? owner.owns(generation, scope) : true);
  }

  private machineNameMap(): Record<string, string> {
    const out: Record<string, string> = {};
    for (const row of this.workspace.machineRows) {
      out[row.id] = row.title || row.id;
    }
    for (const syncRow of this.syncItems()) {
      if (syncRow.name && !out[syncRow.machine]) out[syncRow.machine] = syncRow.name;
    }
    return out;
  }

  private machineName(id: string): string {
    return this.machineNameMap()[id] || id;
  }

  private parsedLaunchers(): LauncherView[] {
    return this.workspace.launchers
      .map((row: Record<string, Object>): LauncherView | undefined => parseLauncherView(row))
      .filter((l: LauncherView | undefined): boolean => l !== undefined) as LauncherView[];
  }

  private grouped(): GroupedLaunchersDirectory {
    return groupLaunchersForDirectory(this.parsedLaunchers(), this.query, this.machineNameMap());
  }

  private syncItems(): LauncherSync[] {
    return parseLauncherSyncList(this.workspace.launchersSync as Object);
  }

  private detailLauncher(): LauncherView | undefined {
    if (!this.detailName) return undefined;
    const fromDetail = Wire.text(this.workspace.launcherDetail, 'name') === this.detailName
      ? parseLauncherView(this.workspace.launcherDetail)
      : undefined;
    const fromList = this.parsedLaunchers().find((l: LauncherView): boolean => l.name === this.detailName);
    return fromDetail || fromList;
  }

  private syncSummary(s: LauncherSync): string {
    if (s.state === 'ok') {
      return s.rc_file ? tr('pw_dir_synced') + ' · ' + s.rc_file : tr('pw_dir_synced');
    }
    if (s.state === 'offline') return tr('pw_dir_offline');
    if (s.state === 'timeout') return tr('pw_dir_timeout');
    return tr('pw_dir_error') + (s.error ? ': ' + s.error : '');
  }

  private openDetail(l: LauncherView): void {
    this.invalidateDetailOps();
    this.detailName = l.name;
    this.checkResult = undefined;
    this.quotaAnswer = undefined;
    this.showSourceDefinition = false;
    this.confirmDelete = false;
    this.persistedModelTier = '';
    this.cursorModeOverride = '';
    this.cursorModeError = '';
    this.workspace.selectLauncher(l.name);
    this.workspace.reloadLauncherDetail(l.name).catch(() => undefined);
    this.detailOpen = true;
    if (l.kind !== 'api') {
      this.loadQuota(l.name, false).catch(() => undefined);
    }
    if (l.agent === 'cursor') {
      this.probeCursorUnifiedTier(l.name).catch(() => undefined);
    }
  }

  private authoritativeCursorTier(): string {
    const snap = settingsV2StateStore.snapshotFor(this.model);
    return resolveAuthoritativeCursorPermissionTier(
      snap.permission_tier,
      snap.permission_tier_explicit,
      this.persistedModelTier
    );
  }

  private cursorModeLabel(mode: string): string {
    const clean = (mode || '').trim();
    if (cursorPermissionModes.includes(clean) || clean === 'auto') {
      return tr('assistant_feed_permission_' + clean);
    }
    return clean ? tr(unifiedPermissionTierTitleKey(clean)) : tr('assistant_feed_permission_default');
  }

  private async probeCursorUnifiedTier(launcherName: string): Promise<void> {
    if (!this.model.connected || !this.mounted) return;
    const owner = this.model;
    const gen = this.ownerGeneration(owner);
    const scope = this.ownerScope(owner);
    const scopeSeq = this.scopeSeq;
    const seq = ++this.cursorProbeSeq;
    const isCurrent = (): boolean =>
      this.mounted &&
      this.detailOpen &&
      scopeSeq === this.scopeSeq &&
      seq === this.cursorProbeSeq &&
      this.detailName === launcherName &&
      this.ownerStillOwns(owner, gen, scope);
    const snap = settingsV2StateStore.snapshotFor(owner);
    let tier = snap.permission_tier;
    let explicit = snap.permission_tier_explicit;
    if (!tier) {
      try {
        const profile = await owner.repo().call('/api/v1/assistant');
        if (!isCurrent()) return;
        settingsV2StateStore.ingestAssistantRecord(owner, profile);
        tier = Wire.text(profile, 'permission_tier') || undefined;
        explicit = typeof profile['permission_tier_explicit'] === 'boolean'
          ? (profile['permission_tier_explicit'] as boolean)
          : undefined;
      } catch (_) {
        return;
      }
    }
    if (!needsCursorModelConfigTierProbe(tier, explicit)) return;
    try {
      const mc = await owner.repo().call('/api/v1/model-config');
      if (!isCurrent()) return;
      const mcTier = Wire.text(mc, 'permission_tier');
      if (mcTier) this.persistedModelTier = mcTier;
    } catch (_) {
      // Ignore probe failure on older hubs that do not project permission_tier on /model-config.
    }
  }

  private openSettings(): void {
    Haptics.tap();
    this.detailOpen = false;
    this.onOpenPermissions();
  }

  private async saveCursorDefaultMode(l: LauncherView, nextMode: string): Promise<void> {
    if (this.savingCursorMode || !this.mounted || !this.model.connected || !cursorPermissionModes.includes(nextMode)) return;
    const currentMode = this.cursorModeOverride || l.default_permission_mode || 'bypassPermissions';
    if (nextMode === currentMode) return;
    const owner = this.model;
    const gen = this.ownerGeneration(owner);
    const scope = this.ownerScope(owner);
    const scopeSeq = this.scopeSeq;
    const seq = ++this.cursorSaveSeq;
    const targetName = l.name;
    const isCurrent = (): boolean =>
      this.mounted &&
      this.detailOpen &&
      scopeSeq === this.scopeSeq &&
      seq === this.cursorSaveSeq &&
      this.detailName === targetName &&
      this.ownerStillOwns(owner, gen, scope);
    this.savingCursorMode = true;
    this.cursorModeError = '';
    try {
      const reply = await owner.repo().call(
        '/api/v1/launchers/' + encodeURIComponent(targetName),
        'PUT',
        Wire.payload(['default_permission_mode'], [nextMode])
      );
      if (!isCurrent()) return;
      const updated = Wire.object(reply, 'launcher');
      const echoed = Wire.text(updated, 'default_permission_mode') || nextMode;
      this.cursorModeOverride = echoed;
      if (Object.keys(updated).length > 0) {
        this.workspace.launcherDetail = updated;
      }
      toastCenter.success(tr('saved'));
      this.onRefresh();
    } catch (_) {
      if (isCurrent()) {
        this.cursorModeError = tr('failed');
      }
    } finally {
      if (this.mounted && scopeSeq === this.scopeSeq && seq === this.cursorSaveSeq) {
        this.savingCursorMode = false;
      }
    }
  }

  private async loadQuota(name: string, refresh: boolean): Promise<void> {
    if (this.quotaLoading || !this.mounted) return;
    const owner = this.model;
    const gen = this.ownerGeneration(owner);
    const scope = this.ownerScope(owner);
    const scopeSeq = this.scopeSeq;
    const seq = ++this.quotaSeq;
    const isCurrent = (): boolean =>
      this.mounted &&
      this.detailOpen &&
      scopeSeq === this.scopeSeq &&
      seq === this.quotaSeq &&
      this.detailName === name &&
      this.ownerStillOwns(owner, gen, scope);
    this.quotaLoading = true;
    try {
      const raw = await this.workspace.loadLauncherQuota(this.workspace.capture(), name, refresh);
      if (!isCurrent() || !raw) return;
      this.quotaAnswer = parseLauncherQuota(raw);
    } finally {
      if (this.mounted && scopeSeq === this.scopeSeq && seq === this.quotaSeq) {
        this.quotaLoading = false;
      }
    }
  }

  private async runCheck(name: string): Promise<void> {
    if (this.checkLoading || !this.mounted) return;
    const owner = this.model;
    const gen = this.ownerGeneration(owner);
    const scope = this.ownerScope(owner);
    const scopeSeq = this.scopeSeq;
    const seq = ++this.checkSeq;
    const isCurrent = (): boolean =>
      this.mounted &&
      this.detailOpen &&
      scopeSeq === this.scopeSeq &&
      seq === this.checkSeq &&
      this.detailName === name &&
      this.ownerStillOwns(owner, gen, scope);
    this.checkLoading = true;
    try {
      const machine = this.workspace.selectedMachine;
      const path = '/api/v1/launchers/' + encodeURIComponent(name) + '/check' +
        (machine ? '?machine=' + encodeURIComponent(machine) : '');
      const ok = await this.workspace.checkLauncher(this.workspace.capture(path), name);
      if (!isCurrent() || !ok) return;
      this.checkResult = parseLauncherCheck(this.workspace.healthResult);
    } finally {
      if (this.mounted && scopeSeq === this.scopeSeq && seq === this.checkSeq) {
        this.checkLoading = false;
      }
    }
  }

  private async restore(name: string): Promise<void> {
    if (this.actionBusy || !this.mounted) return;
    const owner = this.model;
    const gen = this.ownerGeneration(owner);
    const scope = this.ownerScope(owner);
    const scopeSeq = this.scopeSeq;
    const seq = ++this.actionSeq;
    const isCurrent = (): boolean =>
      this.mounted &&
      this.detailOpen &&
      scopeSeq === this.scopeSeq &&
      seq === this.actionSeq &&
      this.detailName === name &&
      this.ownerStillOwns(owner, gen, scope);
    this.actionBusy = true;
    try {
      const path = '/api/v1/launchers/' + encodeURIComponent(name) + '/restore';
      const ok = await this.workspace.restoreLauncher(this.workspace.capture(path), name);
      if (!isCurrent()) return;
      if (ok) {
        Haptics.success();
        toastCenter.success(tr('pw_dir_unhide'));
        this.detailOpen = false;
        this.onRefresh();
      } else {
        Haptics.error();
      }
    } finally {
      if (this.mounted && scopeSeq === this.scopeSeq && seq === this.actionSeq) {
        this.actionBusy = false;
      }
    }
  }

  private async deleteOrHide(l: LauncherView): Promise<void> {
    if (this.actionBusy || !this.mounted) return;
    const owner = this.model;
    const gen = this.ownerGeneration(owner);
    const scope = this.ownerScope(owner);
    const scopeSeq = this.scopeSeq;
    const seq = ++this.actionSeq;
    const targetName = l.name;
    const isCurrent = (): boolean =>
      this.mounted &&
      this.detailOpen &&
      scopeSeq === this.scopeSeq &&
      seq === this.actionSeq &&
      this.detailName === targetName &&
      this.ownerStillOwns(owner, gen, scope);
    this.actionBusy = true;
    try {
      const path = '/api/v1/launchers/' + encodeURIComponent(targetName);
      const ok = await this.workspace.deleteLauncher(this.workspace.capture(path), targetName);
      if (!isCurrent()) return;
      if (ok) {
        Haptics.success();
        this.detailOpen = false;
        this.onRefresh();
      } else {
        Haptics.error();
      }
    } finally {
      if (this.mounted && scopeSeq === this.scopeSeq && seq === this.actionSeq) {
        this.actionBusy = false;
      }
    }
  }

  @Builder private launcherRowCard(l: LauncherView) {
    Button({ type: ButtonType.Normal }) {
      Row({ space: Tokens.spaceM }) {
        Column({ space: Tokens.spaceXxs }) {
          Row({ space: Tokens.spaceS }) {
            Text(launcherTitle(l))
              .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
            if (isManagedLauncher(l)) {
              PersonaStatusPill({ tone: 'ai', label: 'Persona' })
            }
            if ((l.stale || []).length > 0) {
              PersonaStatusPill({ tone: 'needs', label: tr('pw_dir_not_updated') })
            }
          }.width('100%')

          if (l.model || extractUrlHost(l.base_url)) {
            Text([l.model || '', extractUrlHost(l.base_url)].filter((s: string): boolean => !!s).join(' · '))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
          }

          if ((l.machines || []).length > 0) {
            Text((l.machines || []).map((id: string): string => this.machineName(id)).join(', '))
              .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontColor(Colors.secondary)
              .maxLines(1)
          }
        }.alignItems(HorizontalAlign.Start).layoutWeight(1)

        if (l.hidden === true) {
          Button(tr('pw_dir_unhide'), { type: ButtonType.Capsule })
            .attributeModifier(ButtonStyles.secondary)
            .onClick(() => {
              Haptics.tap();
              this.restore(l.name).catch(() => undefined);
            })
        } else {
          SymbolGlyph(Symbols.expand).fontSize('14vp').fontColor([Colors.secondary])
        }
      }
      .width('100%')
      .constraintSize({ minHeight: Tokens.touch })
      .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceM })
    }
    .buttonStyle(ButtonStyleMode.TEXTUAL)
    .backgroundColor(Color.Transparent)
    .width('100%')
    .onClick(() => {
      Haptics.tap();
      this.openDetail(l);
    })
    .id('launcher.row.' + l.name)
  }

  @Builder private wizardSheetBuilder() {
    ProviderWizardSheet({
      model: this.model,
      workspace: this.workspace,
      existing: this.wizardExisting,
      initialStep: this.wizardExisting ? 'connect' : 'pick',
      onSaved: () => {
        this.onRefresh();
      },
      onClose: () => {
        this.wizardOpen = false;
        this.wizardExisting = undefined;
      }
    })
  }

  @Builder private quotaWindowRow(w: LauncherQuotaWindow) {
    Column({ space: 4 }) {
      Row({ space: Tokens.spaceS }) {
        Text(w.label).fontSize(Tokens.typeSize('caption', this.env.isCompactSlab)).fontColor(Colors.ink).layoutWeight(1)
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        Text(formatQuotaAmount(w))
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(w.exhausted === true ? Colors.danger : Colors.secondary)
      }.width('100%')
      if (w.used_ratio !== undefined) {
        Progress({ value: Math.min(Math.max(w.used_ratio * 100, 0), 100), total: 100, type: ProgressType.Linear })
          .color(w.exhausted === true || w.used_ratio >= 0.9 ? Colors.danger : w.used_ratio >= 0.7 ? Colors.needs : Colors.action)
          .width('100%')
      }
    }.width('100%')
  }

  @Builder private detailSheetBuilder() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: this.detailLauncher() ? launcherTitle(this.detailLauncher()!) : this.detailName,
        leadingMark: 'navigationClose',
        trailingLabel: this.detailLauncher() && isManagedLauncher(this.detailLauncher()!) ? tr('mp_edit') : '',
        trailingIdentity: 'launcher.detail.edit',
        showDivider: true,
        onClose: () => { this.detailOpen = false; },
        onTrailing: () => {
          const l = this.detailLauncher();
          if (!l || !isManagedLauncher(l)) return;
          this.detailOpen = false;
          this.wizardExisting = l;
          this.wizardOpen = true;
        }
      })

      if (this.detailLauncher()) {
        Scroll() {
          Column({ space: Tokens.spaceM }) {
            // Core info card
            Column({ space: Tokens.spaceS }) {
              Text(isManagedLauncher(this.detailLauncher()!) ? tr('pw_dir_managed') : this.detailLauncher()!.source)
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
              if (this.detailLauncher()!.base_url) {
                Text(this.detailLauncher()!.base_url!)
                  .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontFamily('monospace')
                  .fontColor(Colors.ink)
              }
              if (this.detailLauncher()!.model) {
                Text(tr('pw_default_model') + ': ' + this.detailLauncher()!.model!)
                  .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontFamily('monospace')
                  .fontColor(Colors.ink)
              }
              if ((this.detailLauncher()!.machines || []).length > 0) {
                Text(tr('pw_dir_computers') + ': ' + (this.detailLauncher()!.machines || []).map((id: string): string => this.machineName(id)).join(', '))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }
            }
            .width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.spaceL)
            .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)

            // Cursor permissions card
            if (this.detailLauncher()!.agent === 'cursor') {
              PersonaSectionLabel({ text: tr('cursor_default_permission_mode_title') })
              Column({ space: Tokens.spaceS }) {
                if (this.authoritativeCursorTier()) {
                  Row({ space: Tokens.spaceS }) {
                    Text(tr('cursor_default_permission_mode_title'))
                      .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('secondary'))
                      .maxFontScale(Tokens.typeMaxScale('secondary'))
                      .fontColor(Colors.secondary)
                      .layoutWeight(1)
                    Text(this.cursorModeLabel(this.detailLauncher()!.default_permission_mode || this.authoritativeCursorTier()))
                      .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('secondary'))
                      .maxFontScale(Tokens.typeMaxScale('secondary'))
                      .fontWeight(FontWeight.Medium)
                      .fontColor(Colors.ink)
                  }.width('100%')
                  Text(tr('unified_permission_cursor_hint'))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                    .width('100%')
                  Button(tr('unified_permission_open_settings'), { buttonStyle: ButtonStyleMode.TEXTUAL })
                    .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                    .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                    .fontColor(Colors.link)
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .onClick(() => this.openSettings())
                    .id('launcher.detail.cursor_permissions.open')
                } else {
                  Row({ space: Tokens.spaceS }) {
                    Text(tr('cursor_default_permission_mode_title'))
                      .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('secondary'))
                      .maxFontScale(Tokens.typeMaxScale('secondary'))
                      .fontColor(Colors.secondary)
                      .layoutWeight(1)
                    Select(cursorPermissionModes.map((m: string): SelectOption => ({ value: this.cursorModeLabel(m) } as SelectOption)))
                      .attributeModifier(SelectStyles.inline)
                      .value(this.cursorModeLabel(this.cursorModeOverride || this.detailLauncher()!.default_permission_mode || 'bypassPermissions'))
                      .enabled(!this.savingCursorMode && this.model.connected)
                      .onSelect((index: number) => {
                        const mode = cursorPermissionModes[index];
                        if (mode && this.detailLauncher()) {
                          void this.saveCursorDefaultMode(this.detailLauncher()!, mode);
                        }
                      })
                      .id('launcher.detail.cursor_permissions.select')
                  }.width('100%')
                  Text(tr('cursor_default_permission_mode_hint'))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                    .width('100%')
                  if (this.cursorModeError) {
                    Text(this.cursorModeError)
                      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(Colors.danger)
                      .width('100%')
                  }
                }
              }
              .width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.spaceL)
              .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
              .id('launcher.detail.cursor_permissions')
            }

            // Quota card
            if (this.detailLauncher()!.kind !== 'api' && !this.quotaAnswer?.unsupported) {
              PersonaSectionLabel({ text: this.quotaAnswer?.quota ? (tr('pw_dir_quota') + ' · ' + (this.quotaAnswer.quota.gateway_name || this.quotaAnswer.quota.gateway)) : tr('pw_dir_quota') })
              Column({ space: Tokens.spaceS }) {
                if (this.quotaLoading && !this.quotaAnswer) {
                  LoadingProgress().width(24).height(24)
                } else if (this.quotaAnswer?.quota) {
                  ForEach((this.quotaAnswer.quota.budget || []).slice(), (w: LauncherQuotaWindow) => {
                    this.quotaWindowRow(w)
                  }, (w: LauncherQuotaWindow) => w.label)
                  ForEach((this.quotaAnswer.quota.pools || []).slice(), (pool: LauncherQuotaPool) => {
                    Column({ space: Tokens.spaceXs }) {
                      Row({ space: Tokens.spaceS }) {
                        Text(pool.name).fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab)).fontWeight(FontWeight.Medium).fontColor(Colors.ink).layoutWeight(1)
                        .minFontScale(Tokens.typeMinScale('secondary'))
                        .maxFontScale(Tokens.typeMaxScale('secondary'))
                        if (pool.detail) {
                          Text(pool.detail).fontSize(Tokens.typeSize('caption', this.env.isCompactSlab)).fontColor(Colors.secondary)
                          .minFontScale(Tokens.typeMinScale('caption'))
                          .maxFontScale(Tokens.typeMaxScale('caption'))
                        }
                      }.width('100%')
                      ForEach((pool.windows || []).slice(), (w: LauncherQuotaWindow) => {
                        this.quotaWindowRow(w)
                      }, (w: LauncherQuotaWindow) => w.label)
                    }.width('100%')
                  }, (pool: LauncherQuotaPool) => pool.name)
                  ForEach((this.quotaAnswer.quota.usage || []).slice(), (u: LauncherQuotaUsage) => {
                    Text(u.label + ': ' + String(u.requests) + ' req · ' + String(u.tokens) + ' tokens' + (u.cost_usd !== undefined ? ' · $' + u.cost_usd.toFixed(2) : ''))
                      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(Colors.secondary)
                  }, (u: LauncherQuotaUsage) => u.label)
                } else if (this.quotaAnswer?.error) {
                  Text(this.quotaAnswer.error).fontSize(Tokens.typeSize('caption', this.env.isCompactSlab)).fontColor(Colors.secondary)
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                }
              }
              .width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.spaceL)
              .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
            }

            // Availability check
            if (this.detailLauncher()!.kind !== 'api') {
              Column({ space: Tokens.spaceS }) {
                Button(this.checkLoading ? '...' : tr('pw_dir_check'), { type: ButtonType.Capsule })
                  .attributeModifier(ButtonStyles.secondary)
                  .width('100%')
                  .enabled(!this.checkLoading)
                  .onClick(() => {
                    Haptics.tap();
                    this.runCheck(this.detailLauncher()!.name).catch(() => undefined);
                  })
                  .id('launcher.detail.check')

                if (this.checkResult) {
                  Text((this.checkResult.ok ? tr('pw_connected') : tr('pw_connection_failed')) +
                    (this.checkResult.model ? ' · ' + this.checkResult.model : '') +
                    (this.checkResult.error ? ' · ' + this.checkResult.error : ''))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(this.checkResult.ok ? Colors.positive : Colors.danger)
                }
              }
              .width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.spaceL)
              .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
            }

            // Masked source disclosure
            if (this.detailLauncher()!.definitions && Object.keys(this.detailLauncher()!.definitions!).length > 0) {
              Column({ space: Tokens.spaceS }) {
                Button(tr('pw_dir_source_disclosure'), { buttonStyle: ButtonStyleMode.TEXTUAL })
                  .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .width('100%')
                  .onClick(() => {
                    Haptics.tap();
                    this.showSourceDefinition = !this.showSourceDefinition;
                  })
                if (this.showSourceDefinition) {
                  ForEach(Object.keys(this.detailLauncher()!.definitions!).sort(), (machineId: string) => {
                    Column({ space: 4 }) {
                      Text(this.machineName(machineId))
                        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .fontWeight(FontWeight.Medium)
                        .fontColor(Colors.secondary)
                      Text(this.detailLauncher()!.definitions![machineId])
                        .fontSize(Tokens.typeSize('codeBlock', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('codeBlock'))
                        .maxFontScale(Tokens.typeMaxScale('codeBlock'))
                        .fontFamily('monospace')
                        .fontColor(Colors.ink)
                        .copyOption(CopyOptions.LocalDevice)
                    }.width('100%').alignItems(HorizontalAlign.Start)
                  }, (machineId: string) => machineId)
                  Text(tr('pw_dir_source_masked_hint'))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                }
              }
              .width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.spaceL)
              .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
            }

            // Restore / Hide / Delete
            Column({ space: Tokens.spaceS }) {
              if (this.detailLauncher()!.hidden === true) {
                Button(tr('pw_dir_unhide'), { type: ButtonType.Capsule })
                  .attributeModifier(ButtonStyles.primary)
                  .width('100%')
                  .onClick(() => {
                    Haptics.tap();
                    this.restore(this.detailLauncher()!.name).catch(() => undefined);
                  })
                  .id('launcher.detail.restore')
              } else if (this.detailLauncher()!.source !== 'builtin') {
                if (isManagedLauncher(this.detailLauncher()!) && this.confirmDelete) {
                  Text(tr('pw_dir_delete_confirm'))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.danger)
                  Row({ space: Tokens.spaceS }) {
                    Button(tr('pw_dir_delete'), { type: ButtonType.Capsule })
                      .attributeModifier(ButtonStyles.primary)
                      .backgroundColor(Colors.danger)
                      .layoutWeight(1)
                      .onClick(() => {
                        Haptics.tap();
                        this.confirmDelete = false;
                        this.deleteOrHide(this.detailLauncher()!).catch(() => undefined);
                      })
                    Button(tr('cancel'), { type: ButtonType.Capsule })
                      .attributeModifier(ButtonStyles.secondary)
                      .layoutWeight(1)
                      .onClick(() => {
                        Haptics.tap();
                        this.confirmDelete = false;
                      })
                  }.width('100%')
                } else {
                  Button(isManagedLauncher(this.detailLauncher()!) ? tr('pw_dir_delete') : tr('pw_dir_hide'), { type: ButtonType.Capsule })
                    .attributeModifier(ButtonStyles.secondary)
                    .fontColor(isManagedLauncher(this.detailLauncher()!) ? Colors.danger : Colors.ink)
                    .width('100%')
                    .onClick(() => {
                      Haptics.tap();
                      if (isManagedLauncher(this.detailLauncher()!)) {
                        this.confirmDelete = true;
                      } else {
                        this.deleteOrHide(this.detailLauncher()!).catch(() => undefined);
                      }
                    })
                    .id('launcher.detail.delete')
                }
              }
            }.width('100%')
          }.width('100%').padding(Tokens.spaceL)
        }.layoutWeight(1).width('100%')
      }
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .id('launcher.detail')
  }

  build() {
    Column() {
      Column({ space: Tokens.spaceM }) {
      // Search + Add Provider bar
      Row({ space: Tokens.spaceS }) {
        TextInput({ text: this.query, placeholder: tr('pw_dir_search_placeholder') })
          .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .backgroundColor(Colors.control)
          .borderRadius(Tokens.radiusControl)
          .constraintSize({ minHeight: Tokens.controlTouch })
          .layoutWeight(1)
          .onChange((v: string) => { this.query = v; })
          .id('launchers.search')

        Button({ type: ButtonType.Circle }) {
          SymbolGlyph(Symbols.plus).fontSize(Tokens.symbolFont).fontColor([Colors.onAction])
        }
        .attributeModifier(ButtonStyles.iconPrimary)
        .accessibilityText(tr('pw_add_provider'))
        .onClick(() => {
          Haptics.tap();
          this.wizardExisting = undefined;
          this.wizardOpen = true;
        })
        .id('launchers.add')
      }.width('100%')

      if (this.query.trim().length > 0 && this.grouped().totalMatched === 0) {
        Text(tr('pw_dir_no_matches'))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary)
          .padding(Tokens.spaceM)
      }

      // Managed by Persona
      if (this.query.trim().length === 0 || this.grouped().managed.length > 0) {
        PhoneSectionTitle({ text: tr('pw_dir_managed'), trailing: String(this.grouped().managed.length) })
        Column({ space: 0 }) {
          if (this.grouped().managed.length === 0) {
            Text(tr('pw_dir_managed_empty'))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.secondary)
              .padding(Tokens.spaceL)
          } else {
            ForEach(this.grouped().managed, (l: LauncherView, idx: number) => {
              this.launcherRowCard(l)
              if (idx < this.grouped().managed.length - 1) {
                Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
              }
            }, (l: LauncherView) => l.name)
          }
        }
        .width('100%').backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius).clip(true)
      }

      // From rc files (~/.zshrc, ~/.bashrc)
      ForEach(this.grouped().rcFiles, (group: RcFileLauncherGroup) => {
        Column({ space: Tokens.spaceXs }) {
          PhoneSectionTitle({ text: tr('pw_dir_from_file').replace('{file}', group.file), trailing: String(group.items.length) })
          Column({ space: 0 }) {
            ForEach(group.items, (l: LauncherView, idx: number) => {
              this.launcherRowCard(l)
              if (idx < group.items.length - 1) {
                Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
              }
            }, (l: LauncherView) => l.name)
          }
          .width('100%').backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius).clip(true)
        }.width('100%').alignItems(HorizontalAlign.Start)
      }, (group: RcFileLauncherGroup) => group.file)

      // From PATH
      if (this.grouped().onPath.length > 0) {
        PhoneSectionTitle({ text: tr('pw_dir_from_path'), trailing: String(this.grouped().onPath.length) })
        Column({ space: 0 }) {
          ForEach(this.grouped().onPath, (l: LauncherView, idx: number) => {
            this.launcherRowCard(l)
            if (idx < this.grouped().onPath.length - 1) {
              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
            }
          }, (l: LauncherView) => l.name)
        }
        .width('100%').backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius).clip(true)
      }

      // Built-in
      if (this.grouped().builtin.length > 0) {
        PhoneSectionTitle({ text: tr('pw_dir_builtin'), trailing: String(this.grouped().builtin.length) })
        Column({ space: 0 }) {
          ForEach(this.grouped().builtin, (l: LauncherView) => {
            ForEach((l.machines || []).slice(), (machineId: string, idx: number) => {
              Column({ space: 2 }) {
                Text('Built-in claude · ' + this.machineName(machineId))
                  .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.ink)
                if (l.versions && l.versions[machineId]) {
                  Text('Claude Code ' + l.versions[machineId])
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                }
              }
              .width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.spaceL)
              if (idx < (l.machines || []).length - 1) {
                Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
              }
            }, (machineId: string) => l.name + ':' + machineId)
          }, (l: LauncherView) => l.name)
        }
        .width('100%').backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius).clip(true)
      }

      // Hidden
      if (this.grouped().hidden.length > 0) {
        Button({ type: ButtonType.Normal }) {
          Row({ space: Tokens.spaceS }) {
            Text(tr('pw_dir_hidden') + ' (' + String(this.grouped().hidden.length) + ')')
              .fontSize(Tokens.typeSize('sectionHeader', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('sectionHeader'))
              .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
              .fontWeight(600)
              .fontColor(Colors.secondary)
              .layoutWeight(1)
            SymbolGlyph((this.showHidden || this.query.trim().length > 0) ? Symbols.down : Symbols.expand)
              .fontSize('14vp')
              .fontColor([Colors.secondary])
          }.width('100%').padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceS, bottom: Tokens.spaceS })
        }
        .buttonStyle(ButtonStyleMode.TEXTUAL)
        .backgroundColor(Color.Transparent)
        .width('100%')
        .enabled(this.query.trim().length === 0)
        .onClick(() => {
          Haptics.tap();
          this.showHidden = !this.showHidden;
        })
        .id('launchers.hidden.toggle')

        if (this.showHidden || this.query.trim().length > 0) {
          Column({ space: 0 }) {
            ForEach(this.grouped().hidden, (l: LauncherView, idx: number) => {
              this.launcherRowCard(l)
              if (idx < this.grouped().hidden.length - 1) {
                Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
              }
            }, (l: LauncherView) => l.name)
          }
          .width('100%').backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius).clip(true)
        }
      }

      // Computers sync status cards
      if (this.syncItems().length > 0 && this.query.trim().length === 0) {
        PhoneSectionTitle({ text: tr('pw_dir_computers'), trailing: String(this.syncItems().length) })
        Column({ space: 0 }) {
          ForEach(this.syncItems(), (s: LauncherSync, idx: number) => {
            Row({ space: Tokens.spaceM }) {
              SymbolGlyph(s.state === 'ok' ? $r('sys.symbol.checkmark_circle_fill') : $r('sys.symbol.exclamationmark_circle'))
                .fontSize('18vp')
                .fontColor([s.state === 'ok' ? Colors.positive : s.state === 'error' ? Colors.danger : Colors.needs])
              Column({ space: 2 }) {
                Text(s.name || this.machineName(s.machine))
                  .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontColor(Colors.ink)
                Text(this.syncSummary(s))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }.alignItems(HorizontalAlign.Start).layoutWeight(1)
            }
            .width('100%').padding(Tokens.spaceL)
            if (idx < this.syncItems().length - 1) {
              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
            }
          }, (s: LauncherSync) => s.machine)
        }
        .width('100%').backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius).clip(true)
      }
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .bindSheet($$this.detailOpen, this.detailSheetBuilder(), {
      height: SheetSize.LARGE,
      showClose: false,
      onWillDismiss: (dismiss: DismissSheetAction) => { dismiss.dismiss(); }
    })
    }
    .width('100%')
    .bindSheet($$this.wizardOpen, this.wizardSheetBuilder(), {
      height: SheetSize.LARGE,
      showClose: false,
      onWillDismiss: (dismiss: DismissSheetAction) => { dismiss.dismiss(); }
    })
  }
}
