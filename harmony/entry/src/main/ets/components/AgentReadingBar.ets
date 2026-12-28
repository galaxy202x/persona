import { AgentReadingHeader } from '../models/AgentReadingHeader';
import { Colors } from '../design/Colors';
import { Motion } from '../design/Motion';
import { PhoneStyle } from '../design/PhoneStyle';
import { Tokens } from '../design/Tokens';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct AgentReadingBar {
  @Require @Param state:AgentReadingHeader;
  @Require @Param owner:string;
  @Param capsule:boolean=false;
  @Event covered:() => boolean=():boolean=>false;
  @Event onHeightChange: (height: number) => void = () => {};
  @BuilderParam full:() => void;
  @BuilderParam slim:() => void;
  @Local private env: NativeEnvironment = nativeEnvironment;

  aboutToAppear():void { this.bindOwner(); }
  @Monitor('owner') bindOwner():void {
    const owner=this.owner;
    this.state.attach(owner,this.covered,(value:number):void => {
      if (!this.state.owns(owner)) return;
      if (this.env.reduceMotion) this.state.collapse=value;
      else this.getUIContext().animateTo(Motion.reveal(false),() => { this.state.collapse=value; });
    });
  }
  aboutToDisappear():void { this.state.detach(this.owner); }
  build() {
    Stack({alignContent:Alignment.Top}) {
      if (this.state.progress<0.5) Column() { this.full() }
        .width('100%').constraintSize({minHeight:this.state.collapse>0 ? this.state.height : undefined})
        .onAreaChange((_:Area,area:Area) => this.state.measure(this.owner,Number(area.height)))
        .translate({y:-this.state.collapse}).opacity(1-Math.min(1,this.state.progress*2))
        .hitTestBehavior(this.state.progress<0.5 ? HitTestMode.Default : HitTestMode.None)
        .accessibilityLevel(this.state.progress<0.5 ? 'auto' : 'no-hide-descendants')
        .transition(TransitionEffect.IDENTITY)
      if (this.state.progress>=0.5) Column() { this.slim() }.width('100%')
        .constraintSize({minHeight:AgentReadingHeader.slimHeight})
        .backgroundColor(this.capsule ? Color.Transparent : Colors.canvas)
        .opacity(Math.max(0,(this.state.progress-0.5)*2))
        .transition(TransitionEffect.IDENTITY)
    }.width('100%')
      .constraintSize({minHeight:this.state.collapse>0 ? AgentReadingHeader.slimHeight : undefined})
      .height(this.state.height>0 && this.state.collapse>0 && this.state.collapse<this.state.limit ? Math.max(AgentReadingHeader.slimHeight,this.state.height-this.state.collapse) : undefined)
      .clip(true)
      .backgroundColor(this.capsule ? (Colors.styleID === 'beautiful' ? Colors.beautifulSurface : PhoneStyle.usesBlurMaterial() ? Colors.elevatedGlass : Colors.surface) : Colors.canvas)
      .backgroundBlurStyle(this.capsule && PhoneStyle.usesBlurMaterial() ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
      .borderRadius(this.capsule ? Tokens.radiusCapsule : 0)
      .border(this.capsule ? { width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.floatingBorder(this.env.dark), radius: Tokens.radiusCapsule } : { width: 0 })
      .shadow(this.capsule ? PhoneStyle.floatingElevation(this.env.dark) : { radius: 0, color: Color.Transparent })
      .onAreaChange((_: Area, area: Area) => { const h = Number(area.height); if (h > 0) this.onHeightChange(h); })
      .onTouch((event:TouchEvent) => {
        if (event.type===TouchType.Down) this.state.overlay(this.owner,'header-touch',true);
        if (event.type===TouchType.Up || event.type===TouchType.Cancel) this.state.overlay(this.owner,'header-touch',false);
      })
  }
}
