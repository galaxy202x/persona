import { i18n } from '@kit.LocalizationKit';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { Motion } from '../design/Motion';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import {
  ComposerFieldPress,
  TALK_FIELD_HOLD_DELAY_MS,
  TALK_PREVIEW_MAX_LINES,
  TalkCapsulePhase,
  TalkCapsuleStateMachine,
  TalkReleaseOutcome,
  TalkReleaseZone
} from '../core/TalkCapsuleState';
import { toastCenter } from '../models/ToastCenter';
import { Haptics } from '../platform/Haptics';
import { DictationListener, NativeDictation } from '../platform/NativeDictation';
import type { HubDictationSocket } from '../core/HubDictationSession';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct ComposerHoldHint {
  @Param queued: boolean = false;
  @Param pressed: boolean = false;
  @Param minHeight: number = Tokens.touch;

  build() {
    Row({ space: 4 }) {
      Text(tr(this.queued ? 'talk_hold_to_add_note' : 'talk_hold_to_transcribe'))
        .fontSize(Tokens.typeSize('secondary', nativeEnvironment.isCompactSlab))
        .minFontScale(0.75)
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.tertiary)
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
        .flexShrink(1)
    }
    .width('100%')
    .constraintSize({ minHeight: this.minHeight })
    .justifyContent(FlexAlign.Start)
    .alignItems(VerticalAlign.Center)
    .padding({ left: Tokens.gap, right: Tokens.gap })
    .borderRadius(Tokens.radiusCapsule)
    .backgroundColor(this.pressed ? Colors.pressOverlay : Color.Transparent)
    .hitTestBehavior(HitTestMode.None)
    .accessibilityLevel('no')
    .id('chat.composer.hold_hint')
  }
}

@ComponentV2
export struct ComposerTalkModeButton {
  @Param modeOn: boolean = false;
  @Param ink: ResourceColor = Colors.ink;
  @Param target: number = Tokens.controlBar;
  @Param symbolSize: number = 22;
  @Param active: boolean = true;
  @Event onToggle: () => void = () => {};

  build() {
    Button({ type: ButtonType.Circle }) {
      SymbolGlyph(this.modeOn ? $r('sys.symbol.keyboard') : $r('sys.symbol.waveform'))
        .fontSize(String(this.symbolSize) + 'vp')
        .fontWeight(FontWeight.Regular)
        .fontColor([this.ink])
    }
    .attributeModifier(ButtonStyles.quiet)
    .width(this.target)
    .height(this.target)
    .padding(0)
    .responseRegion(ButtonStyles.touchRegion(Math.max(Tokens.controlBar, this.target)))
    .accessibilityText(tr(this.modeOn ? 'talk_capsule_switch_keyboard' : 'talk_capsule_switch_hold'))
    .bindTips(tr(this.modeOn ? 'talk_capsule_switch_keyboard' : 'talk_capsule_switch_hold'))
    .enabled(this.active)
    .onClick(() => {
      Haptics.tap();
      this.onToggle();
    })
    .id('composer.talk.toggle')
  }
}

@ComponentV2
export struct ComposerTalkFloatingBubble {
  @Param visible: boolean = false;
  @Param phase: TalkCapsulePhase = 'idle';
  @Param zone: TalkReleaseZone = 'release-send';
  @Param heard: string = '';
  @Param transcribing: boolean = false;
  @Param pulseStep: number = 0;
  @Local private env: NativeEnvironment = nativeEnvironment;

  private readonly waveHeights: number[] = [8, 16, 22, 14, 10];

  private bubbleTint(): ResourceColor {
    if (this.zone === 'slide-up-cancel') return Colors.dangerWash;
    if (this.zone === 'slide-up-right-edit') return Colors.aiWash;
    return Colors.toastSurface;
  }

  private pillInk(target: TalkReleaseZone): ResourceColor {
    if (this.zone !== target) return Colors.secondary;
    return target === 'slide-up-cancel' ? Colors.danger : Colors.ai;
  }

  private pillFill(target: TalkReleaseZone): ResourceColor {
    if (this.zone !== target) return Colors.control;
    return target === 'slide-up-cancel' ? Colors.dangerWash : Colors.aiWash;
  }

  private pillBorder(target: TalkReleaseZone): ResourceColor {
    if (this.zone !== target) return Colors.hairlineGlass;
    return target === 'slide-up-cancel' ? Colors.danger : Colors.ai;
  }

  private waveBarHeight(index: number): number {
    const base = this.waveHeights[index % this.waveHeights.length];
    const delta = ((this.pulseStep + index) % 3) * 4;
    return this.phase === 'holding' ? Math.min(26, base + delta) : 6;
  }

  build() {
    if (this.visible) {
      Column({ space: Tokens.spaceS }) {
        Row({ space: Tokens.spaceM }) {
          Row({ space: Tokens.spaceXs }) {
            ForEach([0, 1, 2, 3, 4], (idx: number) => {
              Rect()
                .width(3)
                .height(this.waveBarHeight(idx))
                .borderRadius(Tokens.radiusCapsule)
                .fill(this.zone === 'slide-up-cancel' ? Colors.danger : this.zone === 'slide-up-right-edit' ? Colors.ai : Colors.link)
                .animation(nativeEnvironment.reduceMotion ? undefined : { duration: 180, curve: Curve.EaseInOut })
            }, (idx: number) => String(idx))
          }
          .height(26)
          .alignItems(VerticalAlign.Center)
          .accessibilityLevel('no')

          Text(this.heard.trim() ? this.heard.trim() : tr(this.transcribing ? 'talk_capsule_transcribing' : 'talk_capsule_speak_now'))
            .fontSize(Tokens.typeSize(this.heard.trim() ? 'bodyUi' : 'secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale(this.heard.trim() ? 'bodyUi' : 'secondary'))
            .maxFontScale(Tokens.typeMaxScale(this.heard.trim() ? 'bodyUi' : 'secondary'))
            .fontColor(this.heard.trim() ? Colors.ink : Colors.secondary)
            .maxLines(this.heard.trim() ? TALK_PREVIEW_MAX_LINES : 1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
            .id('composer.talk.preview')
        }
        .width('100%')
        .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceM })
        .backgroundColor(this.bubbleTint())
        .backgroundBlurStyle(BlurStyle.COMPONENT_THICK)
        .borderRadius(Tokens.radiusSheetCard)
        .border({
          width: PhoneStyle.surfaceEdgeWidth(0.75),
          color: PhoneStyle.floatingBorder(this.env.dark),
          radius: Tokens.radiusSheetCard
        })
        .shadow(PhoneStyle.heroElevation(this.env.dark))

        if (!this.transcribing) {
          Row({ space: Tokens.spaceM }) {
            Row({ space: Tokens.spaceXs }) {
              SymbolGlyph($r('sys.symbol.xmark'))
                .fontSize(Tokens.cappedFontVp('caption', this.env.fontScale, this.env.isCompactSlab))
                .fontColor([this.pillInk('slide-up-cancel')])
              Text(tr(this.zone === 'slide-up-cancel' ? 'talk_capsule_release_cancel' : 'talk_capsule_slide_cancel'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontWeight(FontWeight.Medium)
                .fontColor(this.pillInk('slide-up-cancel'))
                .maxLines(1)
            }
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
            .backgroundColor(this.pillFill('slide-up-cancel'))
            .borderRadius(Tokens.radiusCapsule)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.75), color: this.pillBorder('slide-up-cancel'), radius: Tokens.radiusCapsule })
            .scale({
              x: this.zone === 'slide-up-cancel' && !this.env.reduceMotion ? 1.06 : 1,
              y: this.zone === 'slide-up-cancel' && !this.env.reduceMotion ? 1.06 : 1
            })
            .animation(Motion.state(this.env.reduceMotion))
            .id('composer.talk.target.cancel')

            Blank().layoutWeight(1)

            Row({ space: Tokens.spaceXs }) {
              SymbolGlyph(Symbols.edit)
                .fontSize(Tokens.cappedFontVp('caption', this.env.fontScale, this.env.isCompactSlab))
                .fontColor([this.pillInk('slide-up-right-edit')])
              Text(tr(this.zone === 'slide-up-right-edit' ? 'talk_capsule_release_edit' : 'talk_capsule_slide_edit'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontWeight(FontWeight.Medium)
                .fontColor(this.pillInk('slide-up-right-edit'))
                .maxLines(1)
            }
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
            .backgroundColor(this.pillFill('slide-up-right-edit'))
            .borderRadius(Tokens.radiusCapsule)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.75), color: this.pillBorder('slide-up-right-edit'), radius: Tokens.radiusCapsule })
            .scale({
              x: this.zone === 'slide-up-right-edit' && !nativeEnvironment.reduceMotion ? 1.06 : 1,
              y: this.zone === 'slide-up-right-edit' && !nativeEnvironment.reduceMotion ? 1.06 : 1
            })
            .animation(Motion.state(nativeEnvironment.reduceMotion))
            .id('composer.talk.target.edit')
          }
          .width('100%')
          .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
        }
      }
      .width('100%')
      .hitTestBehavior(HitTestMode.None)
      .transition(Motion.fadeScale(nativeEnvironment.reduceMotion, 0.96))
      .id('composer.talk.floating')
    }
  }
}

@ComponentV2
export struct ComposerTalkCapsuleButton {
  @Require @Param owner: string;
  @Param draft: string = '';
  @Event draftRevision: () => string = () => '';
  @Event reviewOnRelease: () => boolean = () => true;
  @Param queued: boolean = false;
  @Param active: boolean = true;
  @Param demo: boolean = false;
  @Param language: string = 'default';
  @Param minHeight: number = Tokens.controlBar;
  @Event chooseLanguage: () => string = () => '';
  @Event onStateChange: (
    visible: boolean,
    phase: TalkCapsulePhase,
    zone: TalkReleaseZone,
    heard: string,
    transcribing: boolean,
    pulseStep: number
  ) => void = () => {};
  @Event onSendText: (text: string, owner: string) => void = () => {};
  @Event onEditText: (text: string, owner: string) => void = () => {};
  @Event onAbandonText: (text: string, owner: string) => void = () => {};
  @Event onSwitchKeyboard: () => void = () => {};
  @Event prepareHubDictation: () => (() => HubDictationSocket | undefined) = () => (): HubDictationSocket | undefined => undefined;

  @Local private phase: TalkCapsulePhase = 'idle';
  @Local private zone: TalkReleaseZone = 'release-send';
  @Local private transcribing: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;

  private readonly hold: ComposerFieldHoldCatcher = new ComposerFieldHoldCatcher();

  @Monitor('owner', 'active')
  ownerOrActiveChanged(): void {
    if (!this.active || !this.hold.owns(this.owner)) this.hold.cancel(this.callbacks());
  }

  aboutToDisappear(): void {
    this.hold.cancel(this.callbacks());
  }

  private callbacks(): ComposerFieldHoldCallbacks {
    return {
      owner: (): string => this.owner,
      draft: (): string => this.draft,
      draftRevision: (): string => this.draftRevision(),
      reviewOnRelease: (): boolean => this.reviewOnRelease(),
      active: (): boolean => this.active,
      demo: (): boolean => this.demo,
      language: (): string => this.language,
      chooseLanguage: (): string => this.chooseLanguage(),
      hostContext: (): Object | undefined => this.getUIContext().getHostContext(),
      onStateChange: (visible: boolean, phase: TalkCapsulePhase, zone: TalkReleaseZone, heard: string,
        transcribing: boolean, pulse: number): void => {
        this.phase = phase;
        this.zone = zone;
        this.transcribing = transcribing;
        this.onStateChange(visible, phase, zone, heard, transcribing, pulse);
      },
      onSendText: (text: string, owner: string): void => this.onSendText(text, owner),
      onEditText: (text: string, owner: string): void => this.onEditText(text, owner),
      onAbandonText: (text: string, owner: string): void => this.onAbandonText(text, owner),
      onSwitchKeyboard: (): void => this.onSwitchKeyboard(),
      prepareHubDictation: (): (() => HubDictationSocket | undefined) => {
        const hubFactory = this.prepareHubDictation();
        return hubFactory;
      }
    };
  }

  private hasHold(): boolean {
    return this.phase === 'holding' || this.phase === 'canceling' || this.phase === 'edit_on_release';
  }

  private capsuleTitle(): string {
    if (this.transcribing) return tr('talk_capsule_transcribing');
    if (this.hasHold()) {
      if (this.zone === 'slide-up-cancel') return tr('talk_capsule_release_cancel');
      if (this.zone === 'slide-up-right-edit') return tr('talk_capsule_release_edit');
      if (this.draft.length > 0 || this.reviewOnRelease()) return tr('talk_capsule_release_edit');
      return tr(this.queued ? 'talk_capsule_release_queue' : 'talk_capsule_release_send');
    }
    return tr(this.queued ? 'talk_capsule_hold_queue' : 'talk_capsule_hold_hint');
  }

  private capsuleFill(): ResourceColor {
    if (this.zone === 'slide-up-cancel' && this.hasHold()) return Colors.dangerWash;
    if (this.zone === 'slide-up-right-edit' && this.hasHold()) return Colors.aiWash;
    if (this.hasHold()) return this.queued ? Colors.control : Colors.selection;
    return Colors.control;
  }

  private capsuleInk(): ResourceColor {
    if (this.zone === 'slide-up-cancel' && this.hasHold()) return Colors.danger;
    if (this.zone === 'slide-up-right-edit' && this.hasHold()) return Colors.ai;
    return Colors.ink;
  }

  build() {
    Row({ space: Tokens.spaceXs }) {
      SymbolGlyph(this.zone === 'slide-up-cancel' && this.hasHold()
        ? $r('sys.symbol.xmark')
        : this.zone === 'slide-up-right-edit' && this.hasHold()
          ? Symbols.edit
          : $r('sys.symbol.mic'))
        .fontSize(this.env.isCompactSlab ? '16vp' : '17vp')
        .fontColor([this.capsuleInk()])
      Text(this.capsuleTitle())
        .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
        .minFontScale(0.75)
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontWeight(600)
        .fontColor(this.capsuleInk())
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
        .flexShrink(1)
        .textAlign(TextAlign.Center)
    }
    .width('100%')
    .constraintSize({ minWidth: 160, minHeight: Tokens.controlCompact })
    .margin({ top: 3, bottom: 3 })
    .responseRegion(ButtonStyles.barTouchRegion(Tokens.controlCompact))
    .justifyContent(FlexAlign.Center)
    .alignItems(VerticalAlign.Center)
    .padding({ left: Tokens.spaceS, right: Tokens.spaceS })
    .clip(true)
    .backgroundColor(this.capsuleFill())
    .borderRadius(Tokens.radiusCapsule)
    .border({
      width: this.hasHold() ? PhoneStyle.surfaceEdgeWidth(1) : 0,
      color: this.hasHold()
        ? (this.queued && this.zone === 'release-send' ? Colors.secondary : this.capsuleInk())
        : Color.Transparent,
      radius: Tokens.radiusCapsule
    })
    .accessibilityText(this.capsuleTitle())
    .accessibilityDescription(tr('talk_capsule_hold_hint'))
    .onTouch((event: TouchEvent) => {
      const cb = this.callbacks();
      if (!this.active || event.type === TouchType.Cancel || event.touches.length > 1) {
        this.hold.cancel(cb);
        return;
      }
      const t = event.changedTouches?.[0] ?? event.touches[0];
      if (!t || !Number.isFinite(t.windowX) || !Number.isFinite(t.windowY)) {
        this.hold.cancel(cb);
        return;
      }
      if (event.type === TouchType.Down) this.hold.begin(t.windowX, t.windowY, cb);
      else if (event.type === TouchType.Move) this.hold.move(t.windowX, t.windowY, cb);
      else if (event.type === TouchType.Up) this.hold.end(t.windowX, t.windowY, cb);
    })
    .id('composer.talk.capsule')
  }
}

export interface ComposerFieldHoldCallbacks {
  owner: () => string;
  draft: () => string;
  draftRevision: () => string;
  reviewOnRelease: () => boolean;
  active: () => boolean;
  demo: () => boolean;
  language: () => string;
  chooseLanguage: () => string;
  hostContext: () => Object | undefined;
  onStateChange: (
    visible: boolean,
    phase: TalkCapsulePhase,
    zone: TalkReleaseZone,
    heard: string,
    transcribing: boolean,
    pulseStep: number
  ) => void;
  onSendText: (text: string, owner: string) => void;
  onEditText: (text: string, owner: string) => void;
  onAbandonText: (text: string, owner: string) => void;
  onSwitchKeyboard: () => void;
  prepareHubDictation?: () => (() => HubDictationSocket | undefined);
}

/** One capture session shared by the explicit capsule and collapsed composer. */
export class ComposerFieldHoldCatcher {
  private readonly machine: TalkCapsuleStateMachine = new TalkCapsuleStateMachine();
  private dictation: NativeDictation | undefined = undefined;
  private pulseTimer: number = -1;
  private pulseStep: number = 0;
  private startX: number = 0;
  private startY: number = 0;
  private transcribing: boolean = false;
  private activeRunId: number = 0;
  private heldOwner: string = '';
  private heldRevision: string = '';
  private reviewOnReleaseLatched: boolean = false;

  isActive(): boolean { return this.activeRunId !== 0; }

  owns(owner: string): boolean { return this.isActive() && this.heldOwner === owner; }

  private current(cb: ComposerFieldHoldCallbacks): boolean {
    return this.owns(cb.owner()) && this.heldRevision === cb.draftRevision() && this.machine.draft === cb.draft();
  }

  // Release the resource owned by this run even if the target may no longer accept its result.
  private retire(): void {
    if (this.pulseTimer !== -1) clearInterval(this.pulseTimer);
    this.pulseTimer = -1;
    this.pulseStep = 0;
    this.activeRunId = 0;
    this.transcribing = false;
    this.dictation = undefined;
    this.heldOwner = '';
    this.heldRevision = '';
    this.reviewOnReleaseLatched = false;
  }

  private publish(cb: ComposerFieldHoldCallbacks): void {
    cb.onStateChange(this.isActive(), this.machine.phase, this.machine.zone, this.machine.heard, this.transcribing, this.pulseStep);
  }

  begin(x: number, y: number, cb: ComposerFieldHoldCallbacks): boolean {
    if (!cb.active() || this.isActive()) return false;
    if (cb.demo()) {
      Haptics.error();
      toastCenter.info(tr('talk_capsule_demo_unavailable'));
      return false;
    }
    const selectedLanguage = cb.chooseLanguage() || cb.language();
    if (selectedLanguage === 'keyboard') {
      toastCenter.info(tr('phone_dictation_keyboard_language'));
      cb.onSwitchKeyboard();
      return false;
    }
    const language = selectedLanguage === 'default' ? i18n.System.getSystemLanguage() : selectedLanguage;
    const context = cb.hostContext();
    if (!context) {
      toastCenter.info(tr('phone_dictation_unavailable'));
      return false;
    }
    if (!this.machine.beginHold(cb.draft(), true)) return false;

    this.startX = x;
    this.startY = y;
    this.reviewOnReleaseLatched = false;
    const hadDraft = this.machine.draft.length > 0 || cb.reviewOnRelease();
    const runId = this.machine.runId;
    this.activeRunId = runId;
    const owner = cb.owner();
    this.heldOwner = owner;
    this.heldRevision = cb.draftRevision();
    Haptics.tap();
    this.pulseTimer = setInterval(() => {
      if (this.activeRunId !== runId) return;
      if (!cb.active() || !this.current(cb)) {
        this.cancel(cb);
        return;
      }
      this.pulseStep = (this.pulseStep + 1) % 6;
      this.publish(cb);
    }, 220);
    this.publish(cb);

    const settle = (): boolean => {
      if (this.activeRunId !== runId) return false;
      const valid = cb.active() && this.current(cb);
      this.retire();
      if (!valid) {
        this.machine.cancelActive();
        this.publish(cb);
      }
      return valid;
    };
    const listener: DictationListener = {
      listening: (): void => {},
      preview: (text: string): void => {
        if (this.activeRunId !== runId || !cb.active() || !this.current(cb)) return;
        this.machine.updatePreview(text, runId);
        this.publish(cb);
      },
      completed: (text: string, reviewOnly?: boolean): void => {
        const released = this.transcribing;
        const reviewAtRelease = this.reviewOnReleaseLatched;
        if (!settle()) return;
        if (released) {
          // Recovered speech and existing text stay editable. Only a final transcript
          // for the original empty draft is eligible for release-to-send.
          const review = reviewOnly === true || hadDraft || reviewAtRelease || cb.reviewOnRelease() || !text.trim();
          const outcome = this.machine.releaseHold(text, Tokens.maxMessage, review);
          this.publish(cb);
          this.applyOutcome(outcome, owner, cb);
        } else {
          const preserved = this.machine.abandonHold(text, Tokens.maxMessage);
          this.publish(cb);
          if (preserved !== cb.draft()) cb.onAbandonText(preserved, owner);
        }
      },
      failed: (key: string): void => {
        if (!settle()) return;
        this.machine.failHold(key);
        this.publish(cb);
        toastCenter.error(tr(key || 'phone_dictation_unavailable'));
        this.machine.clearUnavailable();
      },
      cancelled: (): void => {
        if (this.activeRunId !== runId) return;
        this.retire();
        this.machine.cancelActive();
        this.publish(cb);
      }
    };
    const hubFactory = cb.prepareHubDictation ? cb.prepareHubDictation() : undefined;
    const run = new NativeDictation(listener, owner, hubFactory);
    this.dictation = run;
    run.start(context, language);
    return true;
  }

  move(x: number, y: number, cb: ComposerFieldHoldCallbacks): void {
    if (!this.isActive() || this.transcribing) return;
    const prevZone = this.machine.zone;
    const nextZone = this.machine.moveHold(x - this.startX, y - this.startY);
    if (nextZone !== prevZone) Haptics.selection();
    this.publish(cb);
  }

  end(x: number, y: number, cb: ComposerFieldHoldCallbacks): void {
    if (!this.isActive() || this.transcribing) return;
    // The final up event can cross either boundary without an intervening move.
    const zone = this.machine.moveHold(x - this.startX, y - this.startY);
    Haptics.tap();
    if (!this.dictation || !this.current(cb) || !cb.active() || zone === 'slide-up-cancel') {
      this.cancel(cb);
      return;
    }
    this.reviewOnReleaseLatched = this.reviewOnReleaseLatched || cb.reviewOnRelease();
    this.transcribing = true;
    this.publish(cb);
    this.dictation.finish();
  }

  cancel(cb?: ComposerFieldHoldCallbacks): void {
    if (!this.isActive()) return;
    const owner = this.heldOwner;
    const preserve = cb && cb.active() && this.current(cb);
    const run = this.dictation;
    this.retire();
    const preserved = this.machine.abandonHold(this.machine.heard, Tokens.maxMessage);
    run?.cancel();
    if (cb) {
      this.publish(cb);
      if (preserve && preserved !== cb.draft()) cb.onAbandonText(preserved, owner);
    }
  }

  private applyOutcome(outcome: TalkReleaseOutcome, owner: string, cb: ComposerFieldHoldCallbacks): void {
    if (outcome.tooLong) {
      toastCenter.error(tr('chat_attachment_text_too_large'));
      return;
    }
    if (outcome.empty) {
      toastCenter.info(tr('talk_capsule_hold_hint'));
      return;
    }
    if (outcome.action === 'cancel') return;
    if (outcome.action === 'edit') cb.onEditText(outcome.text, owner);
    else cb.onSendText(outcome.text, owner);
  }
}
/**
 * Coordinates the collapsed unfocused composer whole-field tap vs 220ms hold-to-transcribe gesture (`#25814`),
 * driving visual pressed feedback, slop detection, and delegation into `ComposerFieldHoldCatcher`.
 */
export class CollapsedFieldHoldController {
  readonly press: ComposerFieldPress = new ComposerFieldPress();
  private timer: number = -1;
  private touchX: number = 0;
  private touchY: number = 0;

  clearTimer(): void {
    if (this.timer !== -1) {
      clearTimeout(this.timer);
      this.timer = -1;
    }
  }

  cancel(setPressed: (pressed: boolean) => void, catcher: ComposerFieldHoldCatcher, callbacks: ComposerFieldHoldCallbacks, notifyCoordinator: boolean = true): void {
    this.clearTimer();
    setPressed(false);
    const outcome = this.press.cancel();
    if (notifyCoordinator && outcome.kind === 'abandon') {
      catcher.cancel(callbacks);
    }
  }

  handleTouch(
    event: TouchEvent,
    enabled: () => boolean,
    setPressed: (pressed: boolean) => void,
    onStopEditing: () => void,
    onTapFocus: () => void,
    catcher: ComposerFieldHoldCatcher,
    makeCallbacks: () => ComposerFieldHoldCallbacks
  ): void {
    const touch = event.changedTouches?.[0] ?? event.touches[0];
    if (event.type === TouchType.Cancel || event.touches.length > 1 || !touch ||
      !Number.isFinite(touch.windowX) || !Number.isFinite(touch.windowY)) {
      this.cancel(setPressed, catcher, makeCallbacks(), true);
      return;
    }
    const x = touch.windowX;
    const y = touch.windowY;
    if (event.type === TouchType.Down) {
      if (!enabled()) return;
      this.clearTimer();
      this.touchX = x;
      this.touchY = y;
      this.press.begin(x, y);
      setPressed(this.press.pressedLook);
      const initial = makeCallbacks();
      const owner = initial.owner(), revision = initial.draftRevision();
      this.timer = setTimeout(() => {
        this.timer = -1;
        const cb = makeCallbacks();
        if (!enabled() || cb.owner() !== owner || cb.draftRevision() !== revision) {
          setPressed(false);
          this.press.reset();
          return;
        }
        if (this.press.hold(this.touchX, this.touchY)) {
          setPressed(false);
          onStopEditing();
          catcher.begin(this.touchX, this.touchY, cb);
        } else {
          setPressed(this.press.pressedLook);
        }
      }, TALK_FIELD_HOLD_DELAY_MS);
      return;
    }
    if (event.type === TouchType.Move) {
      this.touchX = x;
      this.touchY = y;
      if (this.press.stage === 'holding') {
        catcher.move(x, y, makeCallbacks());
      } else {
        const drifted = this.press.move(x, y);
        if (drifted) this.clearTimer();
        setPressed(this.press.pressedLook);
      }
      return;
    }
    if (event.type === TouchType.Up) {
      this.clearTimer();
      setPressed(false);
      const outcome = this.press.up(x, y);
      if (outcome.kind === 'tap' && enabled()) {
        onTapFocus();
      } else if (outcome.kind === 'release') {
        catcher.end(x, y, makeCallbacks());
      }
      return;
    }
  }
}
