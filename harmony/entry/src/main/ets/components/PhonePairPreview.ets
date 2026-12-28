import { abilityAccessCtrl, common, Permissions } from '@kit.AbilityKit';
import { camera } from '@kit.CameraKit';
import { hilog } from '@kit.PerformanceAnalysisKit';
import { scanCore } from '@kit.ScanKit';
import { Colors } from '../design/Colors';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { phonePairScanner } from '../platform/PhonePairScanner';

type PairPreviewState = 'checking' | 'ready' | 'permission_denied' | 'unsupported' | 'error';

@ComponentV2
export struct PhonePairPreview {
  @Param active: boolean = true;
  @Event onCode: (value: string) => void = () => {};
  @Event onPermissionPrompt: (active: boolean) => void = () => {};
  @Local private environment: NativeEnvironment = nativeEnvironment;
  @Local private available: boolean = false;
  @Local private checked: boolean = false;
  @Local private previewState: PairPreviewState = 'checking';
  @Local private invalidHint: string = '';
  private controller: XComponentController = new XComponentController();
  private mounted: boolean = false;
  private lifetime: number = 0;
  private surfaceId: string = '';
  private widthVp: number = 0;
  private heightVp: number = 0;
  private visible: boolean = false;
  private owner: number = 0;
  private resizeTimer: number = -1;
  private hintTimer: number = -1;
  private lastForeground: boolean = nativeEnvironment.foreground;
  private openingSettings: boolean = false;
  private promptDepth: number = 0;

  private beginPermissionPrompt(): void {
    if (!this.mounted) return;
    if (++this.promptDepth === 1) {
      this.onPermissionPrompt(true);
    }
  }

  private endPermissionPrompt(): void {
    if (this.promptDepth <= 0) return;
    if (--this.promptDepth === 0) {
      this.onPermissionPrompt(false);
    }
  }

  aboutToAppear(): void {
    this.mounted = true;
    this.lastForeground = this.environment.foreground;
    this.recheckCamera();
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.lifetime++;
    this.openingSettings = false;
    this.surfaceId = '';
    this.clearTimers();
    this.stop();
    if (this.promptDepth > 0) {
      this.promptDepth = 0;
      this.onPermissionPrompt(false);
    }
  }

  private recheckCamera(): void {
    if (!this.mounted) return;
    const lifetime = ++this.lifetime;
    this.checkCamera(lifetime).catch(() => {
      if (this.mounted && this.lifetime === lifetime) {
        this.available = false;
        this.checked = true;
        this.previewState = 'error';
      }
    });
  }

  private clearTimers(): void {
    if (this.resizeTimer !== -1) { clearTimeout(this.resizeTimer); this.resizeTimer = -1; }
    if (this.hintTimer !== -1) { clearTimeout(this.hintTimer); this.hintTimer = -1; }
  }

  private async checkCamera(lifetime: number): Promise<void> {
    if (!this.mounted || this.lifetime !== lifetime) return;
    const context = this.getUIContext().getHostContext() as common.UIAbilityContext;
    if (!context || !canIUse('SystemCapability.Multimedia.Scan.ScanBarcode') ||
      !canIUse('SystemCapability.Multimedia.Scan.Core') || !scanCore.isCustomScanSupported()) {
      if (this.mounted && this.lifetime === lifetime) {
        this.available = false;
        this.checked = true;
        this.previewState = 'unsupported';
      }
      return;
    }
    const permission: Permissions = 'ohos.permission.CAMERA';
    const manager = abilityAccessCtrl.createAtManager();
    if (manager.getSelfPermissionStatus(permission) === abilityAccessCtrl.PermissionStatus.NOT_DETERMINED) {
      this.beginPermissionPrompt();
      try {
        await manager.requestPermissionsFromUser(context, [permission]);
      } finally {
        this.endPermissionPrompt();
      }
    }
    if (!this.mounted || this.lifetime !== lifetime) return;
    const granted = manager.getSelfPermissionStatus(permission) === abilityAccessCtrl.PermissionStatus.GRANTED;
    if (!granted) {
      this.available = false;
      this.checked = true;
      this.previewState = 'permission_denied';
      return;
    }
    let hasCamera = false;
    try {
      hasCamera = camera.getCameraManager(context).getSupportedCameras().length > 0;
    } catch (err) {
      const code = (err as Record<string, Object>)?.['code'];
      hilog.error(0x0000, 'PersonaPair', 'getSupportedCameras failed code=%{public}s', String(code ?? 'unknown'));
      hasCamera = false;
    }
    if (this.mounted && this.lifetime === lifetime) {
      this.available = hasCamera;
      this.checked = true;
      this.previewState = hasCamera ? 'ready' : 'unsupported';
      if (hasCamera) this.updateStream();
    }
  }

  private async openSettings(): Promise<void> {
    if (!this.mounted || this.openingSettings) return;
    const context = this.getUIContext().getHostContext() as common.UIAbilityContext;
    if (!context) return;
    const lifetime = this.lifetime;
    const permission: Permissions = 'ohos.permission.CAMERA';
    const manager = abilityAccessCtrl.createAtManager();
    this.openingSettings = true;
    this.beginPermissionPrompt();
    try {
      await manager.requestPermissionOnSetting(context, [permission]);
    } catch (err) {
      const code = (err as Record<string, Object>)?.['code'];
      hilog.error(0x0000, 'PersonaPair', 'requestPermissionOnSetting failed code=%{public}s', String(code ?? 'unknown'));
    } finally {
      this.openingSettings = false;
      this.endPermissionPrompt();
    }
    if (!this.mounted || this.lifetime !== lifetime) return;
    this.recheckCamera();
  }

  private stop(): void {
    if (this.owner) phonePairScanner.stop(this.owner);
    this.owner = 0;
  }

  private showInvalidHint(reasonKey: string): void {
    if (!this.mounted) return;
    const lifetime = this.lifetime;
    this.invalidHint = tr(reasonKey);
    if (this.hintTimer !== -1) clearTimeout(this.hintTimer);
    this.hintTimer = setTimeout((): void => {
      this.hintTimer = -1;
      if (this.mounted && this.lifetime === lifetime) {
        this.invalidHint = '';
      }
    }, 3500);
  }

  @Monitor('active', 'environment.foreground')
  private updateStream(): void {
    if (!this.mounted) {
      this.stop();
      return;
    }
    const becameForeground = this.environment.foreground && !this.lastForeground;
    this.lastForeground = this.environment.foreground;
    if (becameForeground && this.checked && (this.previewState === 'permission_denied' || this.previewState === 'error')) {
      this.recheckCamera();
      return;
    }
    if (!this.available || !this.active || !this.environment.foreground || !this.visible || !this.surfaceId || !this.widthVp || !this.heightVp) {
      this.stop();
      return;
    }
    if (!this.owner) {
      const lifetime = this.lifetime;
      let owner = 0;
      const isLiveStream = (): boolean =>
        this.mounted &&
        owner !== 0 &&
        this.owner === owner &&
        this.active &&
        this.environment.foreground;
      owner = phonePairScanner.start(
        { surfaceId: this.surfaceId, width: this.widthVp, height: this.heightVp },
        (value: string) => {
          if (!isLiveStream()) return;
          if (this.lifetime !== lifetime) return;
          if (this.owner === owner) this.owner = 0;
          this.invalidHint = '';
          this.onCode(value);
        },
        () => {
          if (!isLiveStream()) return;
          if (this.lifetime !== lifetime) return;
          if (this.owner === owner) this.owner = 0;
          this.available = false;
          this.checked = true;
          this.previewState = 'error';
        },
        (reasonKey: string) => {
          if (this.lifetime === lifetime && isLiveStream()) this.showInvalidHint(reasonKey);
        }
      );
      this.owner = owner;
    }
  }

  build() {
    Column() {
      if (this.available) {
        Stack({ alignContent: Alignment.Bottom }) {
          XComponent({ id: 'pairCamera', type: XComponentType.SURFACE, controller: this.controller })
            .width('100%').constraintSize({ minHeight: this.environment.isCompactSlab ? 240 : 280, maxHeight: 360 })
            .height(PhoneStyle.formSize(this.environment.isCompactSlab ? 240 : 280, 320, this.environment.fontScale))
            .borderRadius(20).clip(true).accessibilityText(tr('scan_qr')).id('pair.camera')
            .onLoad(() => { this.surfaceId = this.controller.getXComponentSurfaceId(); this.updateStream(); })
            .onDestroy(() => { this.surfaceId = ''; this.clearTimers(); this.stop(); })
            .onAreaChange((_previous: Area, next: Area) => {
              const width = Math.round(Number(next.width)), height = Math.round(Number(next.height));
              if (!width || !height || (Math.abs(width - this.widthVp) <= 1 && Math.abs(height - this.heightVp) <= 1)) return;
              const hadSize = this.widthVp > 0 && this.heightVp > 0;
              this.widthVp = width;
              this.heightVp = height;
              if (!hadSize) {
                this.updateStream();
                return;
              }
              if (this.resizeTimer !== -1) clearTimeout(this.resizeTimer);
              const resizeLifetime = this.lifetime;
              this.resizeTimer = setTimeout((): void => {
                this.resizeTimer = -1;
                if (!this.mounted || this.lifetime !== resizeLifetime || !this.available || !this.visible || !this.active || !this.environment.foreground || !this.surfaceId) return;
                this.stop();
                this.updateStream();
              }, 150);
            })
            .onVisibleAreaChange([0, 0.01], (visible: boolean, ratio: number) => {
              this.visible = visible && ratio > 0; this.updateStream();
            })
          if (this.invalidHint) {
            Text(this.invalidHint)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Color.White)
              .padding({ left: 12, right: 12, top: 6, bottom: 6 })
              .margin({ bottom: 12, left: 16, right: 16 })
              .borderRadius(14)
              .backgroundColor(Colors.mediaBadge)
              .maxLines(2)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .id('pair.camera.hint')
          }
        }.width('100%')
        Text(tr('phone_pair_scan_info'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .lineHeight(Tokens.typeLineHeightVp('caption', this.environment.fontScale, this.environment.isCompactSlab))
          .fontColor($r('app.color.project_card_secondary')).width('100%').padding({ left: 20, right: 20, top: 7, bottom: 7 })
      } else if (this.checked) {
        Row({ space: 12 }) {
          SymbolGlyph($r('sys.symbol.qrcode'))
            .fontSize('20vp')
            .fontColor([Colors.secondary])
            .accessibilityLevel('no')
          Text(tr(this.previewState === 'permission_denied' ? 'phone_pair_camera_denied' : 'phone_pair_camera_unavailable'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.environment.fontScale, this.environment.isCompactSlab))
            .fontColor($r('app.color.project_card_secondary'))
            .layoutWeight(1)
          if (this.previewState === 'permission_denied') {
            Button(tr('phone_pair_open_settings'), { type: ButtonType.Capsule })
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontWeight(600)
              .fontColor(Color.White)
              .backgroundColor(Colors.needsMark)
              .constraintSize({ minHeight: 32 })
              .padding({ left: 12, right: 12, top: 6, bottom: 6 })
              .flexShrink(0)
              .onClick(() => { void this.openSettings(); })
              .id('pair.camera.settings')
          }
        }
        .width('100%')
        .padding({ left: 16, right: 16, top: 14, bottom: 14 })
        .borderRadius(20)
        .backgroundColor(Colors.sheetCard)
        .alignItems(VerticalAlign.Center)
        .id(this.previewState === 'permission_denied' ? 'pair.camera.denied' : 'pair.camera.unavailable')
      }
    }.width('100%').margin({ top: this.available || this.checked ? 17.33 : 0 })
  }
}
