import { common } from '@kit.AbilityKit';
import { Colors } from '../../design/Colors';
import { PhoneStyle } from '../../design/PhoneStyle';
import { Tokens } from '../../design/Tokens';
import { tr } from '../../design/Strings';
import { HealthKitDailySummary, HealthKitSyncState, healthKitStatusStringKey } from '../../core/HealthKitBridge';
import { ClientModel } from '../../models/ClientModel';
import { Haptics } from '../../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../../platform/NativeEnvironment';
import { nativeHealthSync } from '../../platform/NativeHealthSync';

/**
 * Relocated Huawei Health Service Kit sync settings card (#41710).
 *
 * Mounted in Device / Health Settings (`PhoneSettingsDevicePages` and `DevicePage`) so
 * `NativeHealthSync`, `HealthKitBridge`, and BH device relay remain independent of legacy
 * `HealthWorkspacePage` retirement. Strictly local with no Hub HTTP calls.
 */
@ComponentV2
export struct HealthKitSyncCard {
  @Require @Param model: ClientModel;
  @Param waterMl: number = 0;
  @Param proteinGrams: number = 0;
  @Param embedded: boolean = false;
  @Local private environment: NativeEnvironment = nativeEnvironment;
  @Local private healthSyncEnabled: boolean = false;
  @Local private healthSyncState: HealthKitSyncState = 'unavailable';
  @Local private healthSyncSummary: HealthKitDailySummary | undefined = undefined;
  @Local private healthSyncBusy: boolean = false;
  private active: boolean = false;
  private scopeEpoch: number = 0;
  private refreshSeq: number = 0;
  private opSeq: number = 0;

  aboutToAppear(): void {
    this.active = true;
    this.scopeEpoch++;
    this.refreshSeq++;
    this.opSeq++;
    this.healthSyncBusy = false;
    this.refreshHealthKitSyncState().catch(() => {});
  }

  aboutToDisappear(): void {
    this.active = false;
    this.scopeEpoch++;
    this.refreshSeq++;
    this.opSeq++;
    this.healthSyncBusy = false;
  }

  @Monitor('model', 'model.profile')
  profileChanged(): void {
    this.scopeEpoch++;
    this.refreshSeq++;
    this.opSeq++;
    this.healthSyncEnabled = false;
    this.healthSyncState = 'unavailable';
    this.healthSyncSummary = undefined;
    this.healthSyncBusy = false;
    if (this.active) {
      this.refreshHealthKitSyncState().catch(() => {});
    }
  }

  @Monitor('model.connected')
  connectionChanged(): void {
    if (!this.active || this.healthSyncBusy) return;
    this.refreshHealthKitSyncState().catch(() => {});
  }

  private isDemoSession(): boolean {
    return this.model.demo || this.model.profile.id === 'demo';
  }

  private hostContext(): common.Context | undefined {
    try { return this.getUIContext().getHostContext(); }
    catch (_) { return undefined; }
  }

  private isRefreshCurrent(epoch: number, seq: number, owner: ClientModel, scope: string): boolean {
    return this.active && epoch === this.scopeEpoch && seq === this.refreshSeq &&
      this.model === owner && scope === owner.scope() && !this.isDemoSession();
  }

  private isOpCurrent(epoch: number, seq: number, owner: ClientModel, scope: string): boolean {
    return this.active && epoch === this.scopeEpoch && seq === this.opSeq &&
      this.model === owner && scope === owner.scope() && !this.isDemoSession();
  }

  private async refreshHealthKitSyncState(): Promise<void> {
    if (!this.active || this.healthSyncBusy) return;
    const epoch = this.scopeEpoch;
    const seq = ++this.refreshSeq;
    const owner = this.model;
    const scope = owner.scope();
    if (this.isDemoSession()) {
      this.healthSyncEnabled = false;
      this.healthSyncState = 'unavailable';
      this.healthSyncSummary = undefined;
      this.healthSyncBusy = false;
      return;
    }
    const host = this.hostContext();
    try {
      const optedIn = await nativeHealthSync.isOptedIn(host, scope);
      if (!this.isRefreshCurrent(epoch, seq, owner, scope)) return;
      this.healthSyncEnabled = optedIn;
      if (!optedIn) {
        this.healthSyncSummary = undefined;
      }
      const status = await nativeHealthSync.checkStatus(host);
      if (!this.isRefreshCurrent(epoch, seq, owner, scope)) return;
      this.healthSyncState = status;
    } catch (_) {
      if (this.isRefreshCurrent(epoch, seq, owner, scope)) {
        this.healthSyncState = 'error';
      }
    }
  }

  private async toggleHealthKitSync(enabled: boolean): Promise<void> {
    if (!this.active || this.isDemoSession() || this.healthSyncBusy) return;
    const epoch = this.scopeEpoch;
    const opSeq = ++this.opSeq;
    this.refreshSeq++;
    const owner = this.model;
    const scope = owner.scope();
    const host = this.hostContext() as common.UIAbilityContext | undefined;
    const previousEnabled = this.healthSyncEnabled;
    this.healthSyncEnabled = enabled;
    this.healthSyncBusy = true;
    try {
      try {
        await nativeHealthSync.setOptIn(host, scope, enabled);
      } catch (_) {
        if (this.isOpCurrent(epoch, opSeq, owner, scope)) {
          this.healthSyncEnabled = previousEnabled;
          this.healthSyncState = 'error';
        }
        return;
      }
      if (!this.isOpCurrent(epoch, opSeq, owner, scope)) return;
      if (enabled) {
        const authState = await nativeHealthSync.requestAuthorization(host);
        if (!this.isOpCurrent(epoch, opSeq, owner, scope) || !this.healthSyncEnabled) return;
        this.healthSyncState = authState;
        if (authState === 'ready') {
          await this.runHealthKitSyncNow(epoch, opSeq, owner, scope);
        }
      } else {
        this.healthSyncSummary = undefined;
        const status = await nativeHealthSync.checkStatus(host);
        if (!this.isOpCurrent(epoch, opSeq, owner, scope)) return;
        this.healthSyncState = status;
      }
    } catch (_) {
      if (this.isOpCurrent(epoch, opSeq, owner, scope)) {
        this.healthSyncState = 'error';
      }
    } finally {
      if (opSeq === this.opSeq) {
        this.healthSyncBusy = false;
      }
    }
  }

  private async runHealthKitSyncNow(epoch: number, opSeq: number, owner: ClientModel, scope: string): Promise<void> {
    if (!this.isOpCurrent(epoch, opSeq, owner, scope) || !this.healthSyncEnabled) return;
    this.healthSyncState = 'syncing';
    const host = this.hostContext() as common.UIAbilityContext | undefined;
    try {
      const result = await nativeHealthSync.syncDailySummary(host, this.waterMl, this.proteinGrams, this.isDemoSession());
      if (!this.isOpCurrent(epoch, opSeq, owner, scope) || !this.healthSyncEnabled) return;
      this.healthSyncState = result.state;
      if (result.summary) {
        this.healthSyncSummary = result.summary;
      }
    } catch (_) {
      if (this.isOpCurrent(epoch, opSeq, owner, scope)) {
        this.healthSyncState = 'error';
      }
    }
  }

  private async triggerHealthKitSyncNow(): Promise<void> {
    if (!this.active || this.isDemoSession() || !this.healthSyncEnabled || this.healthSyncBusy || this.healthSyncState === 'syncing') return;
    Haptics.tap();
    const epoch = this.scopeEpoch;
    const opSeq = ++this.opSeq;
    this.refreshSeq++;
    const owner = this.model;
    const scope = owner.scope();
    this.healthSyncBusy = true;
    try {
      await this.runHealthKitSyncNow(epoch, opSeq, owner, scope);
    } finally {
      if (opSeq === this.opSeq) {
        this.healthSyncBusy = false;
      }
    }
  }

  build() {
    if (!this.isDemoSession()) {
      Column({ space: Tokens.gap }) {
        Row({ space: Tokens.gap }) {
          SymbolGlyph($r('sys.symbol.heart'))
            .fontSize(Tokens.interfaceFontVp(17, this.environment.fontScale))
            .fontColor([Colors.healthRose])
            .accessibilityLevel('no')
          Text(tr('health_kit_sync_title'))
            .fontSize(Tokens.typeHeading)
            .minFontScale(Tokens.typeMinScale('navTitle'))
            .maxFontScale(Tokens.interfaceScaleFor(Tokens.typeHeading))
            .fontWeight(600)
            .fontColor(Colors.ink)
            .layoutWeight(1)
        }
        .width('100%')

        Row({ space: Tokens.inset }) {
          Column({ space: Tokens.spaceXxs }) {
            Text(tr('health_kit_sync_toggle'))
              .fontSize(Tokens.typeBody)
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.interfaceScaleFor(Tokens.typeBody))
              .fontColor(Colors.ink)
              .width('100%')
            Text(tr('health_kit_sync_desc'))
              .fontSize(Tokens.typeCaption)
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption))
              .fontColor(Colors.secondary)
              .width('100%')
          }
          .layoutWeight(1)
          .alignItems(HorizontalAlign.Start)

          Toggle({ type: ToggleType.Switch, isOn: this.healthSyncEnabled })
            .selectedColor(Colors.healthRose)
            .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
            .enabled(!this.healthSyncBusy)
            .onChange((isOn: boolean) => {
              if (!this.healthSyncBusy && isOn !== this.healthSyncEnabled) {
                this.toggleHealthKitSync(isOn).catch(() => {});
              }
            })
            .id('health.kit.sync.toggle')
        }
        .width('100%')
        .constraintSize({ minHeight: Tokens.touch })
        .alignItems(VerticalAlign.Center)

        Row({ space: Tokens.gap }) {
          Column({ space: Tokens.spaceXxs }) {
            Text(tr(healthKitStatusStringKey(this.healthSyncState)))
              .fontSize(Tokens.typeSecondary)
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.interfaceScaleFor(Tokens.typeSecondary))
              .fontColor(this.healthSyncState === 'error' ? Colors.danger : Colors.secondary)
              .id('health.kit.sync.status')
            if (this.healthSyncSummary) {
              Text(tr('health_kit_sync_summary')
                .replace('{steps}', String(this.healthSyncSummary.steps))
                .replace('{calories}', String(this.healthSyncSummary.calories)))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.secondary)
                .id('health.kit.sync.summary')
            }
          }
          .layoutWeight(1)
          .alignItems(HorizontalAlign.Start)

          Button(tr('health_kit_sync_now'), { type: ButtonType.Capsule, buttonStyle: ButtonStyleMode.NORMAL })
            .fontSize(Tokens.typeSecondary)
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.interfaceScaleFor(Tokens.typeSecondary))
            .fontColor(Colors.ink)
            .backgroundColor(Colors.control)
            .constraintSize({ minHeight: Tokens.controlBar })
            .enabled(this.healthSyncEnabled && !this.healthSyncBusy && this.healthSyncState !== 'syncing')
            .onClick(() => { this.triggerHealthKitSyncNow().catch(() => {}); })
            .id('health.kit.sync.now')
        }
        .width('100%')
        .constraintSize({ minHeight: Tokens.controlBar })
        .alignItems(VerticalAlign.Center)
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .padding({ left: 20, right: 20, top: 16, bottom: 16 })
      .backgroundColor(this.embedded ? Color.Transparent : Colors.surface)
      .borderRadius(this.embedded ? 0 : Tokens.radiusPanel)
      .border(this.embedded ? undefined : {
        width: PhoneStyle.surfaceEdgeWidth(0.5),
        color: PhoneStyle.cardBorder(this.environment.dark),
        radius: Tokens.radiusPanel
      })
      .shadow(this.embedded ? undefined : PhoneStyle.cardElevation(this.environment.dark))
      .id('health.kit.sync')
    }
  }
}
