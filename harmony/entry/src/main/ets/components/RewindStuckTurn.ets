import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct RewindStuckTurn {
  @Require @Param itemId: string;
  @Param enabledState: boolean = true;
  @Event onRecover: (itemId: string) => void = (_itemId: string): void => {};
  @Local private env: NativeEnvironment = nativeEnvironment;

  private recover(): void {
    if (!this.enabledState) return;
    Haptics.tap();
    this.onRecover(this.itemId);
  }

  build() {
    Row() {
      Button({ type: ButtonType.Capsule, buttonStyle: ButtonStyleMode.NORMAL }) {
        Row({ space: Tokens.spaceXs }) {
          SymbolGlyph($r('sys.symbol.arrow_counterclockwise'))
            .fontSize(Tokens.cappedFontVp('caption', this.env.fontScale, this.env.isCompactSlab))
            .fontColor([Colors.ink])
            .accessibilityLevel('no')
          Text(tr('rewind_point_stuck_turn'))
            .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
        .alignItems(VerticalAlign.Center)
      }
      .constraintSize({ minHeight: Tokens.touch })
      .responseRegion(ButtonStyles.touchRegion(Tokens.touch))
      .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
      .backgroundColor(Colors.control)
      .borderRadius(Tokens.radiusCapsule)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.divider, radius: Tokens.radiusCapsule })
      .accessibilityText(tr('rewind_point_stuck_turn'))
      .enabled(this.enabledState)
      .onClick(() => this.recover())
      .id('chat.rewind_stuck_turn')
    }
    .width('100%')
    .justifyContent(FlexAlign.Start)
    .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
  }
}
