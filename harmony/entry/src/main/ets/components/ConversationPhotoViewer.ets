import { util } from '@kit.ArkTS';
import { common } from '@kit.AbilityKit';
import { image } from '@kit.ImageKit';
import { sameMessageImageSource } from '../core/MessageImageGallery';
import type { ConversationPhotoRequest, MessageImageGalleryEntry } from '../core/MessageImageGallery';
import { Tokens } from '../design/Tokens';
import { Colors } from '../design/Colors';
import { tr } from '../design/Strings';
import { ClientModel } from '../models/ClientModel';
import { loadMessageImage } from '../models/MessageImage';
import { readThumbnail, thumbnailCachePath } from '../platform/MessageThumbnailCache';
import { nativeEnvironment } from '../platform/NativeEnvironment';

/** A modal over the conversation. Only the selected original is decoded. */
@ComponentV2
export struct ConversationPhotoViewer {
  @Require @Param request: ConversationPhotoRequest;
  @Require @Param model: ClientModel;
  @Param active: boolean = true;
  @Param canAnnotate: boolean = true;
  @Event onClose: () => void = () => {};
  @Event onAnnotate: (data: ArrayBuffer, mime: string) => void = (_data: ArrayBuffer, _mime: string) => {};
  @Local index: number = 0;
  @Local pixels: image.PixelMap | undefined;
  @Local ratio: number = 1;
  @Local loading: boolean = false;
  @Local failed: boolean = false;
  @Local full: boolean = false;
  @Local animationSource: string = '';
  @Local loadedOriginal: ArrayBuffer | undefined;
  @Local loadedMime: string = '';
  @Local zoom: number = 1;
  @Local shiftX: number = 0;
  @Local shiftY: number = 0;
  @Local viewportWidth: number = 0;
  @Local viewportHeight: number = 0;
  private startZoom: number = 1;
  private startX: number = 0;
  private startY: number = 0;
  private ticket: number = 0;
  private mounted: boolean = false;
  private loadingGeneration: number = -1;

  aboutToAppear(): void {
    this.mounted = true;
    this.index = this.request.gallery.selectedIndex;
    void this.load();
  }
  aboutToDisappear(): void {
    this.mounted = false;
    this.ticket++;
    this.loading = false;
    this.failed = false;
    this.full = false;
    this.loadingGeneration = -1;
    this.animationSource = '';
    this.loadedOriginal = undefined;
    this.loadedMime = '';
    this.pixels?.release();
    this.pixels = undefined;
  }
  private owns(): boolean {
    return this.mounted && this.active && this.model.scope() === this.request.scope &&
      (this.model.profile.hubId || this.model.profile.id) === this.request.hub &&
      this.request.gallery.entries[this.index]?.target === this.model.target();
  }
  @Monitor('active','model','model.profile','model.selected') ownerChanged(): void {
    if (this.mounted && !this.owns()) this.onClose();
  }
  @Monitor('request') requestChanged(): void {
    if (!this.mounted) return;
    this.ticket++;
    this.loading = false;
    this.failed = false;
    this.full = false;
    this.loadingGeneration = -1;
    this.animationSource = '';
    this.loadedOriginal = undefined;
    this.loadedMime = '';
    this.pixels?.release();
    this.pixels = undefined;
    this.resetZoom();
    this.index = this.request.gallery.selectedIndex;
    if (!this.owns()) {
      this.onClose();
      return;
    }
    void this.load();
  }
  @Monitor('model.connected') connectionChanged(): void {
    if (this.owns() && this.model.connected && !this.full &&
      (!this.loading || this.loadingGeneration !== this.model.connectionGeneration())) {
      void this.load();
    }
  }
  private async cached(entry: MessageImageGalleryEntry): Promise<ArrayBuffer | undefined> {
    if (this.index === this.request.gallery.selectedIndex && this.request.thumbnail) return this.request.thumbnail;
    const host = this.getUIContext().getHostContext();
    if (!host) return undefined;
    try {
      return await readThumbnail(thumbnailCachePath(host as common.UIAbilityContext, this.request.hub,
        JSON.stringify([this.request.scope, entry.target, entry.key, entry.itemId, entry.remotePath])));
    } catch (_) { return undefined; }
  }
  private async renderBytes(data: ArrayBuffer, maxEdge: number, valid: () => boolean, mime: string = ''): Promise<void> {
    const source = image.createImageSource(data);
    let pixels: image.PixelMap | undefined;
    let committed: boolean = false;
    try {
      const info = await source.getImageInfo(), w = info.size.width, h = info.size.height;
      if (!valid()) return;
      if (!(w > 0 && h > 0) || w * h > 40000000) throw new Error('preview_unavailable');
      const factor = Math.min(1, maxEdge / Math.max(w,h));
      pixels = await source.createPixelMap({desiredSize:{width:Math.max(1,Math.round(w*factor)),height:Math.max(1,Math.round(h*factor))}});
      if (!valid()) return;
      const encoded = mime === 'image/gif' ? await new util.Base64Helper().encodeToString(new Uint8Array(data)) : '';
      if (!valid()) return;
      this.animationSource = encoded ? 'data:image/gif;base64,' + encoded : '';
      const old = this.pixels; this.ratio = w/h; this.pixels = pixels; committed = true; old?.release();
    } finally {
      if (pixels && !committed) {
        try { await pixels.release(); } catch (_) {}
      }
      await source.release();
    }
  }
  private async load(): Promise<void> {
    if (!this.owns()) return;
    const owner = this.model, req = this.request, gen = owner.connectionGeneration();
    const entry = req.gallery.entries[this.index];
    if (!entry) return;
    const ticket = ++this.ticket;
    const valid = (): boolean =>
      ticket === this.ticket && owner === this.model && req === this.request &&
      owner.connectionGeneration() === gen && this.owns();
    this.failed = false; this.loading = true; this.loadingGeneration = gen; this.loadedOriginal = undefined; this.loadedMime = '';
    try {
      const original = req.original;
      if (original && sameMessageImageSource(original.source, entry) && original.scope === req.scope &&
        original.hub === req.hub && original.generation === gen) {
        await this.renderBytes(original.data, 3072, valid, original.mime);
        if (valid()) { this.loadedOriginal = original.data; this.loadedMime = original.mime || 'image/png'; }
      } else {
        const saved = await this.cached(entry);
        if (!valid()) return;
        if (saved) { try { await this.renderBytes(saved, 480, valid); } catch (_) {} }
        if (!valid()) return;
        if (!owner.connected) { this.failed = !this.pixels; return; }
        const data = await loadMessageImage(owner, entry.itemId, entry.remotePath);
        if (!valid()) return;
        await this.renderBytes(data.data, 3072, valid, data.mime);
        if (valid()) { this.loadedOriginal = data.data; this.loadedMime = data.mime || 'image/png'; }
      }
      if (valid()) this.full = true;
    } catch (_) { if (valid()) this.failed = true; }
    finally {
      if (ticket === this.ticket) {
        this.loading = false;
        this.loadingGeneration = -1;
      }
    }
  }
  private resetZoom(): void { this.zoom = 1; this.shiftX = 0; this.shiftY = 0; }
  private select(index: number): void {
    if (!this.owns() || index < 0 || index >= this.request.gallery.entries.length || index === this.index) return;
    this.ticket++;
    this.loading = false;
    this.failed = false;
    this.loadingGeneration = -1;
    this.animationSource = '';
    this.loadedOriginal = undefined;
    this.loadedMime = '';
    this.index = index;
    this.resetZoom();
    this.pixels?.release();
    this.pixels = undefined;
    this.full = false;
    void this.load();
  }
  @Computed get fitWidth(): number { return Math.max(1, Math.min(this.viewportWidth, this.viewportHeight * this.ratio)); }
  private constrain(): void {
    const x = Math.max(0,(this.fitWidth * this.zoom - this.viewportWidth)/2);
    const y = Math.max(0,(this.fitWidth / this.ratio * this.zoom - this.viewportHeight)/2);
    this.shiftX = Math.min(x,Math.max(-x,this.shiftX)); this.shiftY = Math.min(y,Math.max(-y,this.shiftY));
  }
  @Builder stage() {
    Stack() {
      if (this.pixels) {
        Image(this.animationSource || this.pixels).width(this.fitWidth).height(this.fitWidth / this.ratio).objectFit(ImageFit.Contain)
          .scale({x:this.zoom,y:this.zoom}).translate({x:this.shiftX,y:this.shiftY})
          .onError(() => { if (this.animationSource) this.animationSource = ''; })
          .accessibilityText(tr('image')).id(this.animationSource ? 'chat.photo.animation' : this.full ? 'chat.photo.original' : 'chat.photo.preview')
      } else if (this.loading) { LoadingProgress().width(26).height(26).color(Color.White) }
    }.width('100%').layoutWeight(1).clip(true).id('chat.photo.stage')
      .onSizeChange((_old: SizeOptions, size: SizeOptions) => { this.viewportWidth = Number(size.width); this.viewportHeight = Number(size.height); this.constrain(); })
      .gesture(GestureGroup(GestureMode.Parallel,
        PinchGesture({fingers:2}).onActionStart(() => { this.startZoom = this.zoom; })
          .onActionUpdate((e: GestureEvent) => { this.zoom = Math.min(5,Math.max(1,this.startZoom * e.scale)); this.constrain(); }),
        PanGesture({fingers:1}).onActionStart(() => { this.startX = this.shiftX; this.startY = this.shiftY; })
          .onActionUpdate((e: GestureEvent) => {
            if (this.zoom > 1) { this.shiftX = this.startX + e.offsetX; this.shiftY = this.startY + e.offsetY; this.constrain(); }
          }).onActionEnd((e: GestureEvent) => {
            if (this.zoom === 1 && Math.abs(e.offsetX) > 48 && Math.abs(e.offsetX) > 1.4 * Math.abs(e.offsetY)) this.select(this.index + (e.offsetX < 0 ? 1 : -1));
          }),
        GestureGroup(GestureMode.Exclusive,
          TapGesture({count:2}).onAction(() => { if (this.zoom > 1) this.resetZoom(); else if (this.pixels) this.zoom = 2.5; }),
          TapGesture().onAction(() => this.onClose()))
      ))
  }
  @Builder icon(glyph: Resource, name: string, enabled: boolean, action: () => void) {
    Button({type:ButtonType.Circle}) { SymbolGlyph(glyph).fontSize('19vp').fontColor([Color.White]) }
      .width(44).height(44).padding(0).backgroundColor(Colors.photoViewerControl).enabled(enabled).opacity(enabled ? 1 : 0.36)
      .accessibilityText(tr(name)).onClick(action).id('chat.photo.' + name)
  }
  build() {
    Column() {
      Row({ space: Tokens.gap }) {
        Blank()
        if (this.canAnnotate) {
          this.icon($r('sys.symbol.paintbrush_pointed'), 'annotate', !!this.loadedOriginal && this.loadedMime !== 'image/gif', () => {
            if (this.owns() && this.loadedOriginal) this.onAnnotate(this.loadedOriginal, this.loadedMime || 'image/png');
          })
        }
        this.icon($r('sys.symbol.xmark'), 'close', true, () => this.onClose())
      }.width('100%').padding({left:Tokens.inset,right:Tokens.inset,top:Tokens.gap})
      this.stage()
      if (this.failed || (!this.model.connected && !this.full)) {
        if (this.model.connected) Button(tr('retry'), {buttonStyle:ButtonStyleMode.TEXTUAL}).fontSize(Tokens.typeSize('buttonSecondary', nativeEnvironment.isCompactSlab)).minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.typeMaxScale('buttonSecondary')).fontColor(Color.White).onClick(() => { void this.load(); })
        else Text(tr('chat_photo_offline')).fontSize(Tokens.typeSize('caption', nativeEnvironment.isCompactSlab)).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).lineHeight(Tokens.typeLineHeightVp('caption', nativeEnvironment.fontScale, nativeEnvironment.isCompactSlab)).fontColor(Color.White)
      }
      if (this.request.gallery.entries.length > 1) {
        Row({space:Tokens.page}) {
          this.icon($r('sys.symbol.chevron_left'), 'chat_photo_previous', this.index > 0, () => this.select(this.index - 1))
          Text(String(this.index + 1) + ' / ' + this.request.gallery.entries.length).fontSize(Tokens.typeSize('secondary', nativeEnvironment.isCompactSlab)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontFeature(Tokens.tabularNumerals).fontColor(Color.White)
          this.icon($r('sys.symbol.chevron_right'), 'chat_photo_next', this.index + 1 < this.request.gallery.entries.length, () => this.select(this.index + 1))
        }.justifyContent(FlexAlign.Center).width('100%')
      }
    }.width('100%').height('100%').padding({bottom:Tokens.inset}).backgroundColor(Colors.photoViewerBackdrop).id('chat.photo.viewer')
  }
}
