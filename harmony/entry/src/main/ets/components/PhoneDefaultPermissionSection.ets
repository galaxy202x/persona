import { PhoneStyle } from '../design/PhoneStyle';
import { PhoneOutlineIcon } from '../design/PhoneOutlineIcon';
import { Colors } from '../design/Colors';
import { ButtonStyles, SelectStyles } from '../design/Controls';
import { PersonaSheetHeader } from '../design/NormalizedPrimitives';
import { Tokens } from '../design/Tokens';
import { tr } from '../design/Strings';
import {
  isStricterThanDefault,
  permissionDescriptionKey,
  permissionModeKey,
  STANDARD_AGENT_PERMISSION_MODES,
  SUPERVISION_SCOPES,
  supervisionScopeKey,
  supervisionScopeOf
} from '../core/ExecutionPermission';
import { conversationPermissionModes } from '../core/PhoneSettingsPermissions';
import {
  requiresFullAccessConfirmation,
  shouldWritePermissionTier,
  type UnifiedPermissionTier,
  type UnifiedPermissionTierState,
  unifiedPermissionTierDetailKey,
  unifiedPermissionTierTitleKey
} from '../core/UnifiedPermissionTier';
import { ClientModel } from '../models/ClientModel';
import { PhoneAgentSettings } from '../models/PhoneAgentSettings';
import { settingsV2StateStore } from '../models/SettingsV2State';
import { toastCenter } from '../models/ToastCenter';
import { Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct PhoneDefaultPermissionSection {
  @Require @Param model:ClientModel;
  @Param elevated:boolean=false;
  @Param emptyInset:number=0;
  @Local private environment:NativeEnvironment=nativeEnvironment;
  @Local form:PhoneAgentSettings=new PhoneAgentSettings();
  @Local personaExpanded:boolean=false;
  @Local private fullAccessConfirmOpen:boolean=false;
  @Local private radioEpoch:number=0;
  @Local private mounted:boolean=false;

  aboutToAppear():void { this.mounted = true; this.open(); }
  aboutToDisappear():void { this.mounted = false; this.fullAccessConfirmOpen = false; this.form.close(); }
  @Monitor('model.profile','model.connected') ownerChanged():void { this.open(); }
  private open():void {
    this.fullAccessConfirmOpen = false;
    this.form.open(this.model,'phone_default_permissions').then(()=>{
      if (this.mounted && Object.keys(this.form.data).length > 0) {
        settingsV2StateStore.ingestAssistantRecord(this.model, this.form.data);
      }
      this.form.loadAgentPermissions().catch(()=>undefined);
    }).catch(()=>undefined);
  }

  @Computed get unifiedState():UnifiedPermissionTierState {
    return this.form.unifiedPermissionTierState();
  }
  @Computed get unifiedTierSupported():boolean { return this.unifiedState.supported; }
  @Computed get unifiedTier():UnifiedPermissionTier { return this.unifiedState.tier; }
  @Computed get unifiedTierExplicit():boolean { return this.unifiedState.explicit; }
  @Computed get unifiedTiers():UnifiedPermissionTier[] { return this.unifiedState.tiers; }
  @Computed get canEditUnifiedTier():boolean {
    return !this.form.saving && !this.form.loading && this.model.connected && !Wire.bool(this.form.data,'read_only');
  }

  @Computed get mode():string { return this.unifiedTierSupported ? '' : Wire.text(this.form.data,'default_permission_mode'); }
  @Computed get hasPersonaConfig():boolean { return !this.unifiedTierSupported && Wire.has(this.form.data,'permission_defaults'); }
  @Computed get personaUnset():boolean { return this.hasPersonaConfig && !this.mode; }
  @Computed get agentDefaultMode():string {
    const ep = Wire.object(this.form.agentDefaultPurpose,'effective_permission');
    const override = Wire.object(this.form.agentDefaultPurpose,'override');
    const eff = Wire.object(this.form.agentDefaultPurpose,'effective');
    return Wire.text(ep,'mode') || Wire.text(override,'permission_mode') || Wire.text(eff,'permission_mode') || 'default';
  }
  @Computed get supportsAgentDefault():boolean {
    return !this.unifiedTierSupported && Wire.text(this.form.agentDefaultPurpose,'id') === 'agent.new';
  }
  @Computed get supervisionScope():string { return supervisionScopeOf(this.form.data); }
  @Computed get workerRoles():string[] {
    if (this.unifiedTierSupported) return [];
    const rolesMap = Wire.object(this.form.modelRolesView,'roles');
    return Object.keys(rolesMap).filter((id:string) => {
      const r = Wire.object(rolesMap, id);
      return Wire.text(r,'role_kind') !== 'system' && !Wire.bool(r,'built_in') && id !== 'supervise';
    }).sort();
  }
  @Computed get iconScale():number { return Math.min(this.environment.fontScale,Tokens.interfaceFontMaxScale); }
  @Computed get selectionTint():ResourceColor { return Colors.systemControls && Colors.styleID==='glass' ? Colors.iconAccent : Colors.link; }
  private modeLabel(value:string):string {
    const key = permissionModeKey(value);
    return key ? tr(key) : value;
  }
  private modeDesc(value:string):string {
    const key = permissionDescriptionKey(value);
    return key ? tr(key) : '';
  }
  private tierTitle(value:string):string { return tr(unifiedPermissionTierTitleKey(value)); }
  private name(value:string):string { return conversationPermissionModes.includes(value) ? tr('assistant_feed_permission_'+value) : value; }
  private roleObj(id:string):Record<string,Object> {
    return Wire.object(Wire.object(this.form.modelRolesView,'roles'), id);
  }

  private chooseUnifiedTier(next:UnifiedPermissionTier):void {
    if (!this.canEditUnifiedTier) return;
    if (!shouldWritePermissionTier(this.unifiedTier, this.unifiedTierExplicit, next)) return;
    Haptics.tap();
    if (requiresFullAccessConfirmation(next)) {
      this.fullAccessConfirmOpen = true;
      return;
    }
    void this.saveUnifiedTier(next, false);
  }

  private onCancel():void {
    if (this.form.saving) return;
    Haptics.tap();
    this.fullAccessConfirmOpen = false;
    this.radioEpoch++;
  }

  private onConfirm():void {
    if (!this.canEditUnifiedTier) return;
    Haptics.tap();
    if (this.fullAccessConfirmOpen) {
      void this.saveUnifiedTier('bypassPermissions', true);
      return;
    }
    this.chooseUnifiedTier(this.unifiedTier);
  }

  private async saveUnifiedTier(next:UnifiedPermissionTier, confirmFullAccess:boolean):Promise<void> {
    const ok = await this.form.setPermissionTier(next, confirmFullAccess);
    if (!this.mounted) return;
    if (ok) {
      this.fullAccessConfirmOpen = false;
      settingsV2StateStore.ingestAssistantRecord(this.model, this.form.data);
      toastCenter.success(tr('unified_permission_saved'));
      this.form.loadAgentPermissions().catch(()=>undefined);
    } else if (this.form.fullAccessConfirmationRequired) {
      this.fullAccessConfirmOpen = true;
    } else {
      this.radioEpoch++;
    }
  }

  @Builder private fullAccessConfirmSheetBuilder() {
    Column({ space: Tokens.spaceM }) {
      PersonaSheetHeader({
        title: tr('unified_permission_full_confirm_title'),
        closeIdentity: 'settings.unified_permission.full_confirm.close',
        onClose: () => this.onCancel()
      })

      Column({ space: Tokens.spaceM }) {
        if (this.form.notice) {
          Text(tr(this.form.notice))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger)
            .padding(Tokens.spaceM)
            .width('100%')
            .backgroundColor(Colors.dangerWash)
            .borderRadius(Tokens.radiusCard)
        }

        Text(tr('unified_permission_full_confirm_intro'))
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink)
          .width('100%')

        Column({ space: Tokens.spaceS }) {
          Text('• ' + tr('unified_permission_full_confirm_boundary_secrets'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .width('100%')
          Text('• ' + tr('unified_permission_full_confirm_boundary_readonly'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .width('100%')
          Text('• ' + tr('unified_permission_full_confirm_boundary_downgrade'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .width('100%')
        }
        .width('100%')
        .padding(Tokens.spaceM)
        .backgroundColor(Colors.card(true))
        .borderRadius(Tokens.radiusCard)

        Row({ space: Tokens.spaceS }) {
          Button(tr('cancel'), { type: ButtonType.Capsule })
            .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
            .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .layoutWeight(1)
            .constraintSize({ minHeight: Tokens.controlBar })
            .enabled(!this.form.saving)
            .onClick(() => this.onCancel())
            .id('settings.unified_permission.full_confirm.cancel')
          Button(this.form.saving ? tr('saving') : tr('unified_permission_full_confirm_action'), { type: ButtonType.Capsule })
            .attributeModifier(ButtonStyles.primaryFor(this.environment.isCompactSlab))
            .fontSize(Tokens.typeSize('buttonPrimary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonPrimary'))
            .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
            .layoutWeight(1)
            .constraintSize({ minHeight: Tokens.controlBar })
            .enabled(!this.form.saving)
            .accessibilityText(tr('unified_permission_full_confirm_action'))
            .onClick(() => this.onConfirm())
            .id('settings.unified_permission.full_confirm.submit')
        }
        .width('100%')
      }
      .width('100%')
      .padding({ left: PhoneStyle.page, right: PhoneStyle.page, bottom: Tokens.spaceXl })
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .id('settings.unified_permission.full_confirm')
  }

  @Builder agentDefaultMenu() {
    Menu() {
      ForEach(STANDARD_AGENT_PERMISSION_MODES, (value:string) => {
        MenuItem({content:this.modeLabel(value)}).selectIcon(true).selected(this.agentDefaultMode===value)
          .onClick(()=>{ this.form.setAgentDefaultPermission(value).catch(()=>undefined); }).id('settings.agent_default_permission.'+value)
      }, (value:string)=>value)
    }
  }
  @Builder supervisionMenu() {
    Menu() {
      ForEach(Wire.has(this.form.data,'agent_card_supervision') ? SUPERVISION_SCOPES : ['main_only','off'], (scope:string) => {
        MenuItem({content:tr(supervisionScopeKey(scope))}).selectIcon(true).selected(this.supervisionScope===scope)
          .onClick(()=>{ this.form.setAgentCardSupervision(scope).catch(()=>undefined); }).id('settings.supervision_scope.'+scope)
      }, (scope:string)=>scope)
    }
  }
  @Builder roleMenu(roleId:string) {
    Menu() {
      MenuItem({content:tr('perm_settings_role_follow_default')}).selectIcon(true).selected(!Wire.text(this.roleObj(roleId),'permission_mode'))
        .onClick(()=>{ this.form.setRolePermission(roleId,'').catch(()=>undefined); }).id('settings.role_perm.'+roleId+'.default_inherit')
      ForEach(STANDARD_AGENT_PERMISSION_MODES, (value:string) => {
        MenuItem({content:this.modeLabel(value)}).selectIcon(true).selected(Wire.text(this.roleObj(roleId),'permission_mode')===value)
          .onClick(()=>{ this.form.setRolePermission(roleId,value).catch(()=>undefined); }).id('settings.role_perm.'+roleId+'.'+value)
      }, (value:string)=>value)
    }
  }
  @Builder modeMenu() {
    Menu() {
      ForEach(conversationPermissionModes.includes(this.mode) ? conversationPermissionModes : conversationPermissionModes.concat([this.mode]),(value:string) => {
        MenuItem({content:this.name(value)}).selectIcon(true).selected(this.mode===value)
          .onClick(()=>{ this.form.setConversationPermission(value).catch(()=>undefined); }).id('settings.default_permission.'+value)
      },(value:string)=>value)
    }
  }

  build() {
    ListItemGroup() {
    if (this.unifiedTierSupported) {
      ListItem() {
        Column() {
          Text(tr('unified_permission_title'))
            .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontWeight(600).fontColor(PhoneStyle.settingsSecondary).width('100%').textAlign(TextAlign.Start)
            .padding({left:20,right:20,top:6,bottom:6}).id('settings.unified_permission_heading')
          Column({space:Tokens.spaceS}) {
            Text(tr('unified_permission_scope'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(PhoneStyle.settingsSecondary)
              .width('100%')
              .padding({left:20,right:20,top:12})

            if (!this.unifiedTierExplicit) {
              Column({space:Tokens.spaceXs}) {
                Text(tr('unified_permission_unpersisted_hint'))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(PhoneStyle.settingsSecondary)
                  .width('100%')
                Button(tr('unified_permission_unpersisted_action').replace('{mode}', this.tierTitle(this.unifiedTier)), { type: ButtonType.Capsule })
                  .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
                  .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .enabled(this.canEditUnifiedTier)
                  .onClick(() => this.onConfirm())
                  .id('settings.unified_permission.apply_default')
              }
              .width('100%')
              .alignItems(HorizontalAlign.Start)
              .padding(Tokens.spaceM)
              .margin({left:16,right:16})
              .backgroundColor(Colors.control)
              .borderRadius(Tokens.radiusControl)
              .id('settings.unified_permission.unpersisted')
            }

            Row({space:Tokens.spaceS}) {
              Text(tr('unified_permission_title'))
                .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontColor(PhoneStyle.settingsLabel)
                .layoutWeight(1)
              Select(this.unifiedTiers.map((option:UnifiedPermissionTier):SelectOption => ({
                value: this.tierTitle(option)
              } as SelectOption)))
                .attributeModifier(SelectStyles.inline)
                .selected(Math.max(0, this.unifiedTiers.indexOf(this.unifiedTier)))
                .value(this.tierTitle(this.unifiedTier))
                .enabled(this.canEditUnifiedTier)
                .accessibilityText(tr('unified_permission_title') + ' · ' + this.tierTitle(this.unifiedTier))
                .onSelect((index:number) => {
                  const chosen = this.unifiedTiers[index];
                  if (chosen) this.chooseUnifiedTier(chosen);
                })
                .id('settings.unified_permission.select')
            }.width('100%').constraintSize({minHeight:PhoneStyle.groupedRowHeight(this.environment.fontScale)})
              .padding({left:20,right:20,top:6,bottom:6})

            Divider().strokeWidth(Tokens.divider).color(PhoneStyle.settingsSeparator).margin({left:20,right:20})

            Column({space:0}) {
              ForEach(this.unifiedTiers, (option:UnifiedPermissionTier, ix:number) => {
                Row({space:Tokens.spaceS}) {
                  Radio({ value: option, group: 'persona-unified-permission-tier' })
                    .checked(this.unifiedTier === option)
                    .enabled(this.canEditUnifiedTier)
                    .onChange((isChecked:boolean) => {
                      if (isChecked) this.chooseUnifiedTier(option);
                    })
                    .accessibilityText(this.tierTitle(option))
                    .id('settings.unified_permission.' + option)
                  Column({space:Tokens.spaceXxs}) {
                    Text(this.tierTitle(option))
                      .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('cardTitle'))
                      .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                      .fontWeight(this.unifiedTier === option ? FontWeight.Medium : FontWeight.Normal)
                      .fontColor(PhoneStyle.settingsLabel)
                      .width('100%').textAlign(TextAlign.Start)
                    Text(tr(unifiedPermissionTierDetailKey(option)))
                      .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(PhoneStyle.settingsSecondary)
                      .width('100%').textAlign(TextAlign.Start)
                  }.layoutWeight(1).alignItems(HorizontalAlign.Start)
                }.width('100%').constraintSize({minHeight:PhoneStyle.groupedRowHeight(this.environment.fontScale)})
                  .padding({left:20,right:20,top:10,bottom:10}).alignItems(VerticalAlign.Top)
                  .accessibilitySelected(this.unifiedTier === option)
                if (ix < this.unifiedTiers.length - 1) {
                  Divider().strokeWidth(Tokens.divider).color(PhoneStyle.settingsSeparator).margin({left:20,right:20})
                }
              }, (option:UnifiedPermissionTier) => option + ':' + String(this.radioEpoch))
            }.width('100%')

            if (this.unifiedTier === 'bypassPermissions') {
              Text(tr('header_permission_full_detail'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.danger)
                .width('100%')
                .padding({left:20,right:20,bottom:10})
                .id('settings.unified_permission.full_warning')
            }

            if (this.form.notice) {
              Text(tr(this.form.notice))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.danger)
                .width('100%').padding({left:20,right:20,bottom:10})
                .id('settings.default_permission_error')
            }
          }.width('100%').clip(true).alignItems(HorizontalAlign.Start).backgroundColor(Colors.card(this.elevated))
            .borderRadius(PhoneStyle.settingsGroupRadius)
            .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:PhoneStyle.settingsGroupRadius})
            .shadow(PhoneStyle.cardElevation(this.environment.dark))
            .id('settings.unified_permission_tier')
          Column().width(0).height(0).bindSheet($$this.fullAccessConfirmOpen, this.fullAccessConfirmSheetBuilder(), {
            height: SheetSize.MEDIUM,
            showClose: false,
            dragBar: true,
            backgroundColor: Colors.sheetBackground,
            onDisappear: () => {
              this.fullAccessConfirmOpen = false;
              this.radioEpoch++;
            }
          })
        }.width('100%').alignItems(HorizontalAlign.Start).margin({bottom:Tokens.spaceM})
      }
    }
    if (this.supportsAgentDefault) {
      ListItem() {
        Column() {
          Text(tr('perm_settings_agent_default_header'))
            .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontWeight(600).fontColor(PhoneStyle.settingsSecondary).width('100%').textAlign(TextAlign.Start)
            .padding({left:20,right:20,top:6,bottom:6}).id('settings.agent_default_permission_heading')
          Column() {
            Button({type:ButtonType.Normal}) {
              Row({space:Tokens.spaceS}) {
                Text(tr('perm_settings_agent_default_row'))
                  .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('cardTitle'))
                  .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .fontColor(PhoneStyle.settingsLabel).layoutWeight(1)
                Text(this.modeLabel(this.agentDefaultMode))
                  .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('cardTitle'))
                  .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .fontColor(this.selectionTint)
              }.width('100%').constraintSize({minHeight:PhoneStyle.groupedRowHeight(this.environment.fontScale)})
                .padding({left:20,right:20,top:8,bottom:8})
            }.width('100%').padding(0).backgroundColor(Color.Transparent)
              .enabled(!this.form.savingAgentPermissions && this.model.connected)
              .bindMenu(this.agentDefaultMenu).id('settings.agent_default_permission')
            Divider().strokeWidth(Tokens.divider).color(PhoneStyle.settingsSeparator).margin({left:20,right:20})
            Text(this.modeDesc(this.agentDefaultMode) + ' ' + tr('perm_settings_agent_default_caption'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(PhoneStyle.settingsSecondary).width('100%').padding({left:20,right:20,top:8,bottom:8})
          }.width('100%').backgroundColor(Colors.card(this.elevated)).borderRadius(PhoneStyle.settingsGroupRadius)
            .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:PhoneStyle.settingsGroupRadius})
            .shadow(PhoneStyle.cardElevation(this.environment.dark))
        }.width('100%').alignItems(HorizontalAlign.Start).margin({bottom:Tokens.spaceM})
      }
    }
    if (this.supervisionScope) {
      ListItem() {
        Column() {
          Text(tr('perm_settings_supervision_header'))
            .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontWeight(600).fontColor(PhoneStyle.settingsSecondary).width('100%').textAlign(TextAlign.Start)
            .padding({left:20,right:20,top:6,bottom:6}).id('settings.supervision_heading')
          Column() {
            Button({type:ButtonType.Normal}) {
              Row({space:Tokens.spaceS}) {
                Column({space:Tokens.spaceXxs}) {
                  Text(tr('perm_settings_supervision_row'))
                    .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('cardTitle'))
                    .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                    .fontColor(PhoneStyle.settingsLabel).width('100%').textAlign(TextAlign.Start)
                  Text(tr(supervisionScopeKey(this.supervisionScope)))
                    .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(PhoneStyle.settingsSecondary).width('100%').textAlign(TextAlign.Start)
                }.layoutWeight(1)
              }.width('100%').constraintSize({minHeight:PhoneStyle.groupedRowHeight(this.environment.fontScale)})
                .padding({left:20,right:20,top:8,bottom:8})
            }.width('100%').padding(0).backgroundColor(Color.Transparent)
              .enabled(!this.form.savingAgentPermissions && this.model.connected)
              .bindMenu(this.supervisionMenu).id('settings.supervision_scope')
          }.width('100%').backgroundColor(Colors.card(this.elevated)).borderRadius(PhoneStyle.settingsGroupRadius)
            .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:PhoneStyle.settingsGroupRadius})
            .shadow(PhoneStyle.cardElevation(this.environment.dark))
        }.width('100%').alignItems(HorizontalAlign.Start).margin({bottom:Tokens.spaceM})
      }
    }
    if (this.workerRoles.length > 0) {
      ListItem() {
        Column() {
          Text(tr('perm_settings_roles_header'))
            .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontWeight(600).fontColor(PhoneStyle.settingsSecondary).width('100%').textAlign(TextAlign.Start)
            .padding({left:20,right:20,top:6,bottom:6}).id('settings.role_permissions_heading')
          Column() {
            ForEach(this.workerRoles, (roleId:string, ix:number) => {
              Column({space:Tokens.spaceXxs}) {
                Button({type:ButtonType.Normal}) {
                  Row({space:Tokens.spaceS}) {
                    Column({space:Tokens.spaceXxs}) {
                      Text(Wire.text(this.roleObj(roleId),'display_name') || roleId)
                        .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('cardTitle'))
                        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                        .fontColor(PhoneStyle.settingsLabel).width('100%').textAlign(TextAlign.Start)
                      Text(
                        Wire.bool(this.roleObj(roleId),'readonly')
                          ? tr('perm_settings_role_readonly')
                          : !Wire.text(this.roleObj(roleId),'permission_mode')
                            ? tr('perm_settings_role_follows').replace('{mode}', this.modeLabel(this.agentDefaultMode))
                            : isStricterThanDefault(Wire.text(this.roleObj(roleId),'permission_mode'), this.agentDefaultMode)
                              ? tr('perm_settings_role_stricter')
                              : this.modeDesc(Wire.text(this.roleObj(roleId),'permission_mode'))
                      )
                        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .fontColor(PhoneStyle.settingsSecondary).width('100%').textAlign(TextAlign.Start)
                    }.layoutWeight(1)
                    Text(this.modeLabel(Wire.text(this.roleObj(roleId),'permission_mode') || this.agentDefaultMode))
                      .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('secondary'))
                      .maxFontScale(Tokens.typeMaxScale('secondary'))
                      .fontColor(this.selectionTint)
                  }.width('100%').padding({left:20,right:20,top:8,bottom:8})
                }.width('100%').padding(0).backgroundColor(Color.Transparent)
                  .enabled(!Wire.bool(this.roleObj(roleId),'readonly') && !this.form.savingAgentPermissions && this.model.connected)
                  .bindMenu(this.roleMenu(roleId)).id('settings.role_perm.'+roleId)
                if (!Wire.bool(this.roleObj(roleId),'readonly') && Wire.text(this.roleObj(roleId),'permission_mode') &&
                  Wire.text(this.roleObj(roleId),'permission_mode') !== this.agentDefaultMode) {
                  Row({space:Tokens.spaceS}) {
                    Text(tr('perm_settings_role_exception'))
                      .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(isStricterThanDefault(Wire.text(this.roleObj(roleId),'permission_mode'), this.agentDefaultMode) ? Colors.secondary : Colors.needs)
                    Button(tr('perm_settings_role_follow_default'), { buttonStyle: ButtonStyleMode.TEXTUAL })
                      .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(Colors.link)
                      .onClick(()=>{ this.form.setRolePermission(roleId,'').catch(()=>undefined); })
                      .id('settings.role_perm_reset.'+roleId)
                  }.width('100%').padding({left:20,right:20,bottom:8})
                }
                if (ix < this.workerRoles.length - 1) Divider().strokeWidth(Tokens.divider).color(PhoneStyle.settingsSeparator).margin({left:20,right:20})
              }.width('100%')
            }, (roleId:string)=>roleId)
          }.width('100%').backgroundColor(Colors.card(this.elevated)).borderRadius(PhoneStyle.settingsGroupRadius)
            .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:PhoneStyle.settingsGroupRadius})
            .shadow(PhoneStyle.cardElevation(this.environment.dark))
        }.width('100%').alignItems(HorizontalAlign.Start).margin({bottom:Tokens.spaceM})
      }
    }
    if (this.form.agentPermissionsNotice) {
      ListItem() {
        Text(tr(this.form.agentPermissionsNotice))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.danger).width('100%').padding({left:20,right:20,bottom:8})
          .id('settings.agent_permissions_notice')
      }
    }
    if (this.mode || this.personaUnset) { ListItem() {
      Column() {
        Text(tr(this.supportsAgentDefault ? 'perm_settings_persona_header' : 'phone_default_permissions'))
          .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('cardTitle'))
          .maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .fontWeight(600).fontColor(PhoneStyle.settingsSecondary).width('100%').textAlign(TextAlign.Start)
          .constraintSize({minHeight:PhoneStyle.formSize(40.33,47.67,this.environment.fontScale)})
          .padding({left:20,right:20,top:6,bottom:6}).id('settings.default_permission_heading')
        Column() {
          Button({type:ButtonType.Normal}) {
            Row({space:PhoneStyle.formSize(8,5,this.environment.fontScale)}) {
              Image($r('app.media.phone_settings_permission')).supportSvg2(true).colorFilter(Colors.iconAccent)
                .width(40*this.iconScale).height(28*this.iconScale).objectFit(ImageFit.Contain).accessibilityLevel('no')
              Text(tr('phone_new_conversation_permissions'))
                .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontColor(PhoneStyle.settingsLabel).layoutWeight(1).maxLines(2).textOverflow({overflow:TextOverflow.Ellipsis})
              Row({space:PhoneStyle.formSize(5,7,this.environment.fontScale)}) {
                Text(this.mode ? this.name(this.mode) : tr('perm_settings_persona_unset'))
                  .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('cardTitle'))
                  .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .fontColor(this.selectionTint).maxLines(2).textOverflow({overflow:TextOverflow.Ellipsis}).textAlign(TextAlign.End).flexShrink(1)
                Stack() {
                  PhoneOutlineIcon({name:'choices',color:this.selectionTint}).scale({x:this.iconScale,y:this.iconScale})
                }.width(11*this.iconScale).height(15*this.iconScale).accessibilityLevel('no')
              }.constraintSize({maxWidth:'48%'}).alignItems(VerticalAlign.Center)
            }.width('100%').constraintSize({minHeight:PhoneStyle.groupedRowHeight(this.environment.fontScale)})
              .padding({left:PhoneStyle.formSize(12,9,this.environment.fontScale),right:20,top:5,bottom:5})
          }.width('100%').constraintSize({minHeight:PhoneStyle.groupedRowHeight(this.environment.fontScale)}).padding(0).backgroundColor(Color.Transparent)
            .accessibilityText(tr('phone_new_conversation_permissions')+' · '+(this.mode ? this.name(this.mode) : tr('perm_settings_persona_unset')))
            .enabled(!this.form.saving && this.model.connected && !Wire.bool(this.form.data,'read_only'))
            .bindMenu(this.modeMenu).id('settings.default_permission_mode')
          if (this.personaUnset) {
            Divider().strokeWidth(Tokens.divider).color(PhoneStyle.settingsSeparator)
              .margin({left:PhoneStyle.formSize(60,68,this.environment.fontScale),right:20})
            Text(tr('perm_settings_persona_unset_warning'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.needs).width('100%').padding({left:20,right:20,top:8,bottom:8})
              .id('settings.persona_permission_unset_warning')
          } else if (conversationPermissionModes.includes(this.mode)) {
            Divider().strokeWidth(Tokens.divider).color(PhoneStyle.settingsSeparator)
              .margin({left:PhoneStyle.formSize(60,68,this.environment.fontScale),right:20})
            Row() {
              Text(tr(this.mode==='bypassPermissions' ? 'header_permission_full_detail' : 'header_permission_detail_'+this.mode))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(this.mode==='bypassPermissions' ? Colors.danger : PhoneStyle.settingsSecondary)
            }.width('100%').constraintSize({minHeight:PhoneStyle.formSize(52.33,59.33,this.environment.fontScale)})
              .padding({left:20,right:20,top:8,bottom:8}).id('settings.default_permission_hint')
          }
          if (this.form.notice) Text(tr(this.form.notice))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger)
            .width('100%').padding({left:20,right:20,bottom:8}).id('settings.default_permission_error')
        }.width('100%').clip(true).alignItems(HorizontalAlign.Start).backgroundColor(Colors.card(this.elevated)).borderRadius(PhoneStyle.settingsGroupRadius)
          .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:PhoneStyle.settingsGroupRadius})
          .shadow(PhoneStyle.cardElevation(this.environment.dark))
        Text(tr('phone_default_permission_footer'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .lineHeight(Tokens.typeLineHeightVp('caption', this.environment.fontScale, this.environment.isCompactSlab))
          .fontColor(PhoneStyle.settingsSecondary)
          .width('100%').padding({left:20,right:20,top:9,bottom:5}).id('settings.default_permission_footer')
      }.width('100%').alignItems(HorizontalAlign.Start)
    } } else if (this.form.loading || this.form.error) { ListItem() {
      if (this.form.loading) LoadingProgress().height(24).width(24)
      else Column({space:6}) {
        Text(tr(this.form.error))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.danger)
        Button(tr('retry'),{buttonStyle:ButtonStyleMode.TEXTUAL})
          .constraintSize({minHeight:Tokens.controlBar})
          .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .onClick(()=>{ this.form.read().catch(()=>undefined); })
      }.width('100%')
    } } else if (this.emptyInset>0) { ListItem() { Row().width('100%').height(this.emptyInset).accessibilityLevel('no') } }
    }
  }
}
