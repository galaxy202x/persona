import { i18n } from '@kit.LocalizationKit';
import {
  buildRewindPointFactSpecs,
  primaryRewindTurnItemId,
  rewindTurnSourceStringKey,
} from '../../core/RewindPoints';
import type {
  RewindPointFactPart,
  RewindPointFactSpec,
  RewindPointPreview,
} from '../../core/RewindPoints';
import { formatWhen, isMeaningfulTime } from '../../core/TimeRule';
import { Colors } from '../../design/Colors';
import { ButtonStyles } from '../../design/Controls';
import { PersonaSheetHeader, PersonaStatusPill } from '../../design/NormalizedPrimitives';
import { PhoneStyle } from '../../design/PhoneStyle';
import { tr, trError } from '../../design/Strings';
import { Tokens } from '../../design/Tokens';
import { parseItemTimestampMs, RewindPointModel } from '../../models/RewindPointModel';
import type { RewindPointCut, RewindPointRow } from '../../models/RewindPointModel';
import { Haptics } from '../../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../../platform/NativeEnvironment';

function formatRewindTimestamp(atMs: number): string {
  if (!Number.isFinite(atMs) || atMs <= 0) return '';
  const nowMs = Date.now();
  if (!isMeaningfulTime(atMs, nowMs)) return '';
  try {
    return formatWhen(atMs, nowMs, i18n.System.getSystemLanguage());
  } catch (_) {
    return '';
  }
}

function formatFactSpec(spec: RewindPointFactSpec): string {
  if (spec.parts && spec.parts.length > 0) {
    return spec.parts
      .map((part: RewindPointFactPart): string => {
        const text = tr(part.key);
        return part.count !== undefined ? text.replace('{count}', String(part.count)) : text;
      })
      .join(' ');
  }
  let text = tr(spec.key);
  if (spec.count !== undefined) text = text.replace('{count}', String(spec.count));
  if (spec.name !== undefined) text = text.replace('{name}', spec.name);
  if (spec.appendKey) text = text + ' ' + tr(spec.appendKey);
  return text;
}

@ComponentV2
struct RewindPointLine {
  @Require @Param sourceLabel: string;
  @Param atMs: number = 0;
  @Param words: string = '';
  @Param dimmed: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;

  build() {
    Column({ space: Tokens.spaceXs }) {
      Row({ space: Tokens.spaceS }) {
        Text(this.sourceLabel)
          .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.secondary)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .layoutWeight(1)
        if (formatRewindTimestamp(this.atMs).length > 0) {
          Text(formatRewindTimestamp(this.atMs))
            .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(Colors.secondary)
            .maxLines(1)
        }
      }
      .width('100%')
      .alignItems(VerticalAlign.Center)

      Text(this.words.length > 0 ? this.words : tr('rewind_point_picture_or_file'))
        .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(this.dimmed ? Colors.secondary : Colors.ink)
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
        .width('100%')
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .accessibilityGroup(true)
    .accessibilityText(
      [this.sourceLabel, formatRewindTimestamp(this.atMs), this.words.length > 0 ? this.words : tr('rewind_point_picture_or_file')]
        .filter((part: string): boolean => part.length > 0)
        .join(', '),
    )
  }
}

@ComponentV2
export struct RewindPointSheet {
  @Require @Param model: RewindPointModel;
  @Param personaName: string = '';
  @Event onDone: (finished: RewindPointModel) => void = (_finished: RewindPointModel): void => {};
  @Event onBranch: (itemId: string) => void = (_itemId: string): void => {};
  @Event onClose: () => void = (): void => {};
  @Local private env: NativeEnvironment = nativeEnvironment;
  private lastListModel: RewindPointModel | undefined = undefined;
  private lastListMark: string = '';
  private lastListPointNull: boolean = false;

  aboutToAppear(): void {
    this.syncContent();
  }

  @Monitor('model', 'model.point', 'model.attempt', 'model.markVersion')
  private syncContent(): void {
    if (this.lastListModel !== this.model) {
      this.lastListModel = this.model;
      this.lastListPointNull = false;
      this.lastListMark = '';
    }
    if (this.model.point === null) {
      const mark = this.model.listMark;
      if (!this.lastListPointNull || mark !== this.lastListMark) {
        this.lastListPointNull = true;
        this.lastListMark = mark;
        void this.model.refresh();
      }
    } else {
      this.lastListPointNull = false;
      void this.model.runCheck();
    }
  }

  private displayName(): string {
    return this.personaName.length > 0 ? this.personaName : tr('persona');
  }

  private leadText(preview: RewindPointPreview): string {
    if (preview.moved === true) return tr('rewind_point_lead_moved');
    return this.model.cut?.reply === true ? tr('rewind_point_lead_reply') : tr('rewind_point_lead_message');
  }

  private cutSourceLabel(cut: RewindPointCut): string {
    if (cut.reply) return this.displayName();
    return cut.source ? tr(rewindTurnSourceStringKey(cut.source)) : '';
  }

  private async handleConfirm(): Promise<void> {
    Haptics.tap();
    const target = this.model;
    if (await target.confirm()) {
      this.onDone(target);
    }
  }

  private handleClose(): void {
    if (this.model.running) return;
    this.onClose();
  }

  @Builder noticeBanner(symbol: Resource, message: string, toneColor: ResourceColor, washColor: ResourceColor, identity: string) {
    Row({ space: Tokens.spaceS }) {
      SymbolGlyph(symbol)
        .fontSize(Tokens.cappedFontVp('secondary', this.env.fontScale, this.env.isCompactSlab))
        .fontColor([toneColor])
        .accessibilityLevel('no')
      Text(message)
        .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(toneColor)
        .layoutWeight(1)
    }
    .width('100%')
    .padding(Tokens.spaceM)
    .backgroundColor(washColor)
    .borderRadius(Tokens.radiusCard)
    .alignItems(VerticalAlign.Top)
    .id(identity)
  }

  @Builder confirmationView() {
    Column({ space: 0 }) {
      Scroll() {
        Column({ space: Tokens.spaceM }) {
          if (this.model.failureKey === 'not_stopped' && this.model.error.length > 0) {
            this.noticeBanner(
              $r('sys.symbol.exclamationmark_triangle'),
              tr('rewind_point_not_stopped'),
              Colors.working,
              Colors.workingWash,
              'chat.rewind_point.not_stopped',
            )
          } else if (this.model.isMismatchError) {
            this.noticeBanner(
              $r('sys.symbol.exclamationmark_circle'),
              tr('rewind_point_mismatch_hint'),
              Colors.danger,
              Colors.dangerWash,
              'chat.rewind_point.mismatch',
            )
          } else if (this.model.error.length > 0) {
            this.noticeBanner(
              $r('sys.symbol.exclamationmark_circle'),
              trError(this.model.error),
              Colors.danger,
              Colors.dangerWash,
              'chat.rewind_point.error',
            )
          }

          if ((this.model.running || this.model.done || this.model.ready || this.model.canRetryStop) && this.model.preview) {
            Column({ space: Tokens.spaceS }) {
              if (this.model.changed) {
                this.noticeBanner(
                  $r('sys.symbol.info_circle'),
                  tr('rewind_point_changed_rechecked'),
                  Colors.needs,
                  Colors.needsWash,
                  'chat.rewind_point.changed',
                )
              }

              Row({ space: Tokens.spaceS }) {
                Text(this.leadText(this.model.preview))
                  .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.ink)
                  .layoutWeight(1)
                  .id('chat.rewind_point.lead')
                if (this.model.stops) {
                  PersonaStatusPill({
                    tone: 'working',
                    label: tr('rewind_point_stop_badge'),
                    showDot: true,
                    identity: 'chat.rewind_point.stop_badge',
                  })
                }
              }
              .width('100%')
              .alignItems(VerticalAlign.Center)

              if (this.model.cut) {
                Column() {
                  RewindPointLine({
                    sourceLabel: this.cutSourceLabel(this.model.cut),
                    atMs: this.model.cut.atMs,
                    words: this.model.cut.words,
                  })
                }
                .width('100%')
                .padding(Tokens.spaceM)
                .backgroundColor(Colors.control)
                .borderRadius(Tokens.radiusCard)
                .id('chat.rewind_point.cut')
              }

              if (this.model.cut?.turn) {
                Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
                  Row({ space: Tokens.spaceS }) {
                    SymbolGlyph($r('sys.symbol.arrow_counterclockwise'))
                      .fontSize(Tokens.cappedFontVp('secondary', this.env.fontScale, this.env.isCompactSlab))
                      .fontColor([Colors.link])
                      .accessibilityLevel('no')
                    Text(
                      tr('rewind_point_whole_turn').replace(
                        '{source}',
                        tr(rewindTurnSourceStringKey(this.model.cut.turn.source)),
                      ),
                    )
                      .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('secondary'))
                      .maxFontScale(Tokens.typeMaxScale('secondary'))
                      .fontWeight(FontWeight.Medium)
                      .fontColor(Colors.link)
                      .layoutWeight(1)
                  }
                  .width('100%')
                  .alignItems(VerticalAlign.Center)
                }
                .width('100%')
                .constraintSize({ minHeight: Tokens.touch })
                .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
                .backgroundColor(Color.Transparent)
                .enabled(!this.model.running)
                .onClick(() => {
                  Haptics.tap();
                  if (this.model.cut?.turn) {
                    this.model.choose(primaryRewindTurnItemId(this.model.cut.turn.entry) || this.model.cut.turn.id);
                  }
                })
                .id('chat.rewind_point.whole_turn')
              }
            }
            .width('100%')
            .padding(Tokens.spaceL)
            .backgroundColor(Colors.sheetCard)
            .borderRadius(Tokens.radiusSheetCard)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusSheetCard })

            Column({ space: Tokens.spaceS }) {
              ForEach(
                buildRewindPointFactSpecs(this.model.preview, this.displayName()),
                (spec: RewindPointFactSpec, index: number) => {
                  Text(formatFactSpec(spec))
                    .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontColor(Colors.ink)
                    .width('100%')
                    .id('chat.rewind_point.fact.' + String(index))
                },
                (spec: RewindPointFactSpec, index: number) => String(index) + ':' + formatFactSpec(spec),
              )
            }
            .width('100%')
            .padding(Tokens.spaceL)
            .backgroundColor(Colors.sheetCard)
            .borderRadius(Tokens.radiusSheetCard)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusSheetCard })
            .id('chat.rewind_point.facts')
          } else if (this.model.error.length === 0) {
            Row({ space: Tokens.spaceS }) {
              LoadingProgress().width(18).height(18).color(Colors.secondary)
              Text(tr('rewind_point_checking'))
                .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.secondary)
            }
            .width('100%')
            .padding(Tokens.spaceL)
            .backgroundColor(Colors.sheetCard)
            .borderRadius(Tokens.radiusSheetCard)
            .id('chat.rewind_point.loading')
          }
        }
        .width('100%')
        .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceXl })
      }
      .layoutWeight(1)
      .width('100%')

      Column({ space: Tokens.spaceS }) {
        Button({ type: ButtonType.Capsule, buttonStyle: ButtonStyleMode.NORMAL }) {
          Text(tr('rewind_point_choose_another'))
            .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
        .width('100%')
        .constraintSize({ minHeight: Tokens.controlTouch })
        .backgroundColor(Colors.control)
        .enabled(!this.model.running)
        .onClick(() => {
          Haptics.tap();
          this.model.choose(null);
        })
        .id('chat.rewind_point.choose')

        if (this.model.error.length > 0) {
          Button({ type: ButtonType.Capsule, buttonStyle: ButtonStyleMode.EMPHASIZED }) {
            Text(tr('rewind_point_check_again'))
              .fontSize(Tokens.typeSize('buttonPrimary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonPrimary'))
              .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
              .fontWeight(600)
              .fontColor(Colors.onAction)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
          }
          .width('100%')
          .constraintSize({ minHeight: Tokens.controlTouch })
          .backgroundColor(Colors.action)
          .enabled(!this.model.running)
          .onClick(() => {
            Haptics.tap();
            this.model.checkAgain();
          })
          .id('chat.rewind_point.check_again')
        }

        if (this.model.error.length === 0 || this.model.canRetryStop) {
          Button({ type: ButtonType.Capsule, buttonStyle: ButtonStyleMode.EMPHASIZED }) {
            Row({ space: Tokens.spaceS }) {
              if (this.model.running) {
                LoadingProgress().width(16).height(16).color(Colors.onAction)
              }
              Text(tr(this.model.stops || this.model.canRetryStop ? 'rewind_point_stop_and_rewind' : 'rewind_point_action'))
                .fontSize(Tokens.typeSize('buttonPrimary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonPrimary'))
                .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
                .fontWeight(600)
                .fontColor(Colors.onAction)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
            }
            .justifyContent(FlexAlign.Center)
            .alignItems(VerticalAlign.Center)
          }
          .width('100%')
          .constraintSize({ minHeight: Tokens.controlTouch })
          .backgroundColor(Colors.danger)
          .enabled((this.model.ready || this.model.canRetryStop) && !this.model.running)
          .onClick(() => {
            void this.handleConfirm();
          })
          .id('chat.rewind_point.confirm')
        }
      }
      .width('100%')
      .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceL })
      .backgroundColor(Colors.elevatedGlass)
      .border({ width: { top: PhoneStyle.surfaceEdgeWidth(0.5) }, color: Colors.hairlineGlass })
      .id('chat.rewind_point.actions')
    }
    .layoutWeight(1)
    .width('100%')
  }

  @Builder turnListView() {
    List({ space: Tokens.spaceS }) {
      ListItem() {
        Text(tr('rewind_point_list_hint'))
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
          .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs, bottom: Tokens.spaceXs })
          .id('chat.rewind_point.list_hint')
      }

      ForEach(
        this.model.rows,
        (row: RewindPointRow) => {
          ListItem() {
            if (row.point.canRewind) {
              Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
                RewindPointLine({
                  sourceLabel: tr(rewindTurnSourceStringKey(row.turn.source)),
                  atMs: parseItemTimestampMs(row.turn.item),
                  words: row.turn.preview,
                })
              }
              .width('100%')
              .constraintSize({ minHeight: Tokens.controlTouch })
              .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceM })
              .backgroundColor(Colors.sheetCard)
              .borderRadius(Tokens.radiusCard)
              .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
              .onClick(() => {
                Haptics.tap();
                this.model.choose(primaryRewindTurnItemId(row.turn.entry) || row.id);
              })
              .id('chat.rewind_point.turn.' + row.id)
            } else {
              Column({ space: Tokens.spaceS }) {
                RewindPointLine({
                  sourceLabel: tr(rewindTurnSourceStringKey(row.turn.source)),
                  atMs: parseItemTimestampMs(row.turn.item),
                  words: row.turn.preview,
                  dimmed: true,
                })
                if (row.blockedKey.length > 0) {
                  Text(tr(row.blockedKey))
                    .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('label'))
                    .maxFontScale(Tokens.typeMaxScale('label'))
                    .fontColor(Colors.secondary)
                    .width('100%')
                }
                if (row.branch) {
                  Button({ type: ButtonType.Capsule, buttonStyle: ButtonStyleMode.NORMAL }) {
                    Row({ space: Tokens.spaceXs }) {
                      SymbolGlyph($r('sys.symbol.arrowshape_turn_up_left'))
                        .fontSize(Tokens.cappedFontVp('label', this.env.fontScale, this.env.isCompactSlab))
                        .fontColor([Colors.ink])
                        .accessibilityLevel('no')
                      Text(tr('rewind_point_branch_from_here'))
                        .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('label'))
                        .maxFontScale(Tokens.typeMaxScale('label'))
                        .fontColor(Colors.ink)
                        .maxLines(1)
                        .textOverflow({ overflow: TextOverflow.Ellipsis })
                    }
                  }
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .responseRegion(ButtonStyles.barTouchRegion(Tokens.controlBar))
                  .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                  .backgroundColor(Colors.control)
                  .onClick(() => {
                    Haptics.tap();
                    if (row.branch) this.onBranch(row.branch);
                  })
                  .id('chat.rewind_point.branch.' + row.id)
                }
              }
              .width('100%')
              .alignItems(HorizontalAlign.Start)
              .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceM })
              .backgroundColor(Colors.sheetCard)
              .borderRadius(Tokens.radiusCard)
              .opacity(0.85)
              .id('chat.rewind_point.blocked.' + row.id)
            }
          }
        },
        (row: RewindPointRow) => [
          row.id,
          String(row.point.canRewind),
          row.blockedKey,
          row.branch ?? '',
          row.turn.source,
          row.turn.preview,
          String(parseItemTimestampMs(row.turn.item)),
        ].join('|'),
      )

      ListItem() {
        Column() {
          if (this.model.listError.length > 0) {
            Column({ space: Tokens.spaceS }) {
              Text(tr('rewind_point_load_earlier_failed').replace('{error}', trError(this.model.listError)))
                .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.danger)
                .width('100%')
                .id('chat.rewind_point.list_error')
              Button({ type: ButtonType.Capsule, buttonStyle: ButtonStyleMode.NORMAL }) {
                Text(tr('rewind_point_load_earlier'))
                  .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .fontColor(Colors.ink)
              }
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
              .backgroundColor(Colors.control)
              .onClick(() => {
                Haptics.tap();
                void this.model.retryList();
              })
              .id('chat.rewind_point.load_earlier')
            }
            .width('100%')
            .alignItems(HorizontalAlign.Start)
            .padding(Tokens.spaceM)
          } else if (this.model.more) {
            ForEach(
              [this.model.pages],
              (_pageKey: number) => {
                Row({ space: Tokens.spaceS }) {
                  LoadingProgress().width(16).height(16).color(Colors.secondary)
                  Text(tr('rewind_point_loading_turns'))
                    .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontColor(Colors.secondary)
                }
                .width('100%')
                .justifyContent(FlexAlign.Center)
                .padding(Tokens.spaceM)
                .onAppear(() => {
                  void this.model.loadOlder();
                })
                .id('chat.rewind_point.list_loading')
              },
              (pageKey: number) => 'page:' + String(pageKey),
            )
          } else if (this.model.rows.length === 0) {
            Text(tr('rewind_point_empty'))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.secondary)
              .width('100%')
              .textAlign(TextAlign.Center)
              .padding(Tokens.spaceXl)
              .id('chat.rewind_point.list_empty')
          }
        }
        .width('100%')
      }
    }
    .layoutWeight(1)
    .width('100%')
    .cachedCount(6)
    .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceXl })
    .id('chat.rewind_point.list')
  }

  build() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: tr(this.model.point === null ? 'rewind_point_list_title' : 'rewind_point_confirm_title'),
        closeIdentity: 'chat.rewind_point.close',
        closeEnabled: !this.model.running,
        showDivider: true,
        onClose: () => this.handleClose(),
      })

      if (this.model.point === null) {
        this.turnListView()
      } else {
        this.confirmationView()
      }
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .id('chat.rewind_point.sheet')
  }
}
