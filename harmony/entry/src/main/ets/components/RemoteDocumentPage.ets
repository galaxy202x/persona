import { secondaryPlacementLayout } from '../core/SecondaryPlacements';
import type { UIPlacementFormFactor } from '../core/UIPlacementProjection';
import { common } from '@kit.AbilityKit';
import { fileIo, picker } from '@kit.CoreFileKit';
import { IconActions } from '../design/IconActions';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { ClientModel } from '../models/ClientModel';
import { segment } from '../models/HubRepository';
import { matchReviewSnapshotForFile } from '../core/ReviewShares';
import type { ReviewShareDraft, ReviewSnapshotSummary } from '../core/ReviewShares';
import { RemoteDocument, isShareableReviewDocument, loadRemoteDocument, remoteDocumentShareTitle } from '../models/RemoteDocument';
import { ReviewCenterStore, reviewCenterStore } from '../models/ReviewCenterStore';
import { ResourceRow, Wire } from '../models/Wire';
import { previewDocument } from '../platform/NativePreview';
import { Tokens } from '../design/Tokens';
import { tr } from '../design/Strings';
import { nativeEnvironment } from '../platform/NativeEnvironment';
import { archiveBaseName, isArchiveFile } from '../core/FileArchive';
import { ArchivePreviewView } from './ArchivePreviewView';
import { ReviewCenterPage } from './ReviewCenterPage';
import { ReviewShareSheet } from './ReviewShareSheet';
import { RichFileContentView } from './RichFileContentView';

function decodeBase64ForResource(raw: string): Uint8Array {
  const clean = raw.replace(/[\r\n\s]+/g, '');
  if (!clean) return new Uint8Array(0);
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/';
  const lookup = new Int16Array(128).fill(-1);
  for (let i = 0; i < alphabet.length; i++) lookup[alphabet.charCodeAt(i)] = i;
  let padding = 0;
  if (clean.endsWith('==')) padding = 2;
  else if (clean.endsWith('=')) padding = 1;
  const outLen = Math.max(0, Math.floor((clean.length * 3) / 4) - padding);
  const out = new Uint8Array(outLen);
  let pos = 0;
  for (let i = 0; i + 3 < clean.length; i += 4) {
    const c0 = clean.charCodeAt(i);
    const c1 = clean.charCodeAt(i + 1);
    const c2 = clean.charCodeAt(i + 2);
    const c3 = clean.charCodeAt(i + 3);
    const v0 = c0 < 128 ? lookup[c0] : -1;
    const v1 = c1 < 128 ? lookup[c1] : -1;
    const v2 = c2 === 61 ? 0 : c2 < 128 ? lookup[c2] : -1;
    const v3 = c3 === 61 ? 0 : c3 < 128 ? lookup[c3] : -1;
    if (v0 < 0 || v1 < 0 || v2 < 0 || v3 < 0) return new Uint8Array(0);
    const triplet = (v0 << 18) | (v1 << 12) | (v2 << 6) | v3;
    if (pos < outLen) out[pos++] = (triplet >> 16) & 0xff;
    if (pos < outLen) out[pos++] = (triplet >> 8) & 0xff;
    if (pos < outLen) out[pos++] = triplet & 0xff;
  }
  return out;
}

function encodeUtf8ForResource(text: string): Uint8Array {
  const bytes: number[] = [];
  for (let i = 0; i < text.length; i++) {
    let cp = text.charCodeAt(i);
    if (cp >= 0xd800 && cp <= 0xdbff && i + 1 < text.length) {
      const next = text.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) {
        cp = 0x10000 + ((cp - 0xd800) << 10) + (next - 0xdc00);
        i++;
      }
    }
    if (cp < 0x80) bytes.push(cp);
    else if (cp < 0x800) { bytes.push(0xc0 | (cp >> 6), 0x80 | (cp & 0x3f)); }
    else if (cp < 0x10000) { bytes.push(0xe0 | (cp >> 12), 0x80 | ((cp >> 6) & 0x3f), 0x80 | (cp & 0x3f)); }
    else { bytes.push(0xf0 | (cp >> 18), 0x80 | ((cp >> 12) & 0x3f), 0x80 | ((cp >> 6) & 0x3f), 0x80 | (cp & 0x3f)); }
  }
  return new Uint8Array(bytes);
}

@ComponentV2
export struct RemoteDocumentPage {
  @Require @Param model: ClientModel;
  @Param placementFormFactor: UIPlacementFormFactor = 'compact';
  @Require @Param row: ResourceRow;
  @Param active: boolean = true;
  @Event onLink: (address: string) => void = () => {};
  @Local document: RemoteDocument | undefined = undefined;
  @Local loading: boolean = true;
  @Local error: string = '';
  @Local opening: boolean = false;
  @Local archiveDownloading: boolean = false;
  @Local archiveDownloadError: string = '';
  @Local private reviewStore: ReviewCenterStore = reviewCenterStore;
  @Local private shareSheetOpen: boolean = false;
  @Local private reviewCenterOpen: boolean = false;
  @Local private targetReviewId: string = '';
  private revision: number = 0;
  private visible: boolean = false;
  private loadedTargetKey: string = '';
  private loadedModel: ClientModel | undefined = undefined;
  private releaseReviewStore: (() => void) | undefined = undefined;

  private targetKey(): string {
    const scope = typeof this.model.scope === 'function' ? this.model.scope() : (this.model.profile?.id || '');
    return this.row.key() + '|' + scope + '|' + String(this.model.demo);
  }

  private resetForTargetChange(): void {
    this.revision++;
    this.document = undefined;
    this.error = '';
    this.archiveDownloadError = '';
    this.opening = false;
    this.archiveDownloading = false;
    this.shareSheetOpen = false;
    this.reviewCenterOpen = false;
    this.targetReviewId = '';
  }

  aboutToAppear(): void {
    this.visible = true;
    this.loadedModel = this.model;
    this.loadedTargetKey = this.targetKey();
    this.releaseReviewStore = this.reviewStore.attach(this.model);
    if (this.active) void this.load();
    else this.loading = false;
  }
  aboutToDisappear(): void {
    this.visible = false;
    this.resetForTargetChange();
    this.loading = false;
    if (this.releaseReviewStore) {
      this.releaseReviewStore();
      this.releaseReviewStore = undefined;
    }
  }
  @Monitor('model', 'model.connected', 'model.profile', 'active', 'row') changed(): void {
    this.reviewStore.configure(this.model);
    const nextKey = this.targetKey();
    const targetChanged = nextKey !== this.loadedTargetKey || this.model !== this.loadedModel;
    if (targetChanged) {
      this.loadedTargetKey = nextKey;
      this.loadedModel = this.model;
      this.resetForTargetChange();
      if (this.active && this.visible) void this.load();
      else this.loading = false;
      return;
    }
    if (this.active && this.visible && (!this.document || this.isArchiveTarget())) void this.load();
  }

  private matchedReview(): ReviewSnapshotSummary | undefined {
    if (!this.model.isExternalReviewModuleAllowed()) return undefined;
    return matchReviewSnapshotForFile(
      this.reviewStore.reviews,
      this.row.path || '',
      this.row.machine || '',
      this.row.session || ''
    );
  }

  private shareVisibility(): Visibility {
    return this.model.isExternalReviewModuleAllowed() ? Visibility.Visible : Visibility.None;
  }

  private shareDraft(): ReviewShareDraft {
    const matched = this.matchedReview();
    return {
      title: remoteDocumentShareTitle(this.document, this.row),
      markdown: this.document?.text || '',
      source_machine: this.row.machine || undefined,
      source_session: this.row.session || undefined,
      source_item_id: this.row.path || undefined,
      supersedes_snapshot_id: matched?.id || undefined
    };
  }

  @Builder shareReviewSheetBuilder() {
    ReviewShareSheet({
      model: this.model,
      store: this.reviewStore,
      draft: this.shareDraft(),
      existingReviewId: this.matchedReview()?.id || '',
      onClose: () => {
        this.shareSheetOpen = false;
      },
      onOpenReviewCenter: (snapshotId: string) => {
        this.targetReviewId = snapshotId;
        this.reviewCenterOpen = true;
      }
    })
  }

  @Builder reviewCenterSheetBuilder() {
    ReviewCenterPage({
      model: this.model,
      store: this.reviewStore,
      initialSnapshotId: this.targetReviewId,
      onClose: () => {
        this.reviewCenterOpen = false;
      }
    })
  }

  private isArchiveTarget(): boolean {
    return isArchiveFile(this.row.path || this.row.title);
  }

  private async load(): Promise<void> {
    const owner = this.model, row = this.row;
    const revision = ++this.revision, key = row.key(), generation = owner.connectionGeneration(), scope = owner.scope();
    this.loadedModel = owner;
    this.loadedTargetKey = this.targetKey();
    this.error = '';
    this.archiveDownloadError = '';
    if (this.isArchiveTarget()) {
      this.document = undefined;
      this.loading = false;
      return;
    }
    this.loading = true;
    const valid = (): boolean => this.visible && this.active && revision === this.revision && this.model === owner && this.row.key() === key && owner.owns(generation, scope);
    try {
      const document = await loadRemoteDocument(owner, row, valid);
      if (valid()) this.document = document;
    } catch (error) {
      if (valid()) this.error = error instanceof Error && error.message === 'request_updated' ? 'request_updated' : 'preview_unavailable';
    } finally {
      if (revision === this.revision) this.loading = false;
    }
  }

  private async fetchSiblingResource(path: string): Promise<Uint8Array | undefined> {
    const owner = this.model, row = this.row;
    if (!row.machine || row.manager !== owner.profile.manager) return undefined;
    const revision = this.revision, key = row.key(), generation = owner.connectionGeneration(), scope = owner.scope(), repo = owner.repo();
    const valid = (): boolean =>
      this.visible && this.active && revision === this.revision && this.model === owner && this.row.key() === key && owner.owns(generation, scope) && owner.repo() === repo;
    try {
      if (owner.demo) {
        const result = await repo.call('/api/v1/machines/' + segment(row.machine) + '/file?path=' + segment(path));
        if (!valid()) return undefined;
        if (typeof result['data'] === 'string' && (result['data'] as string).length > 0) {
          return decodeBase64ForResource(result['data'] as string);
        }
        const text = Wire.text(result, 'text');
        return text ? encodeUtf8ForResource(text) : undefined;
      }
      const response = await repo.transport.requestBytes('/api/v1/machines/' + segment(row.machine) + '/file/download?path=' + segment(path));
      if (!valid()) return undefined;
      return new Uint8Array(response.data);
    } catch (_) {
      return undefined;
    }
  }

  private async preview(): Promise<void> {
    const document = this.document, host = this.getUIContext().getHostContext();
    if (!document || !host || this.opening) return;
    const owner = this.model, key = this.row.key();
    const revision = this.revision, generation = owner.connectionGeneration(), scope = owner.scope();
    const valid = (): boolean =>
      this.visible && this.active && revision === this.revision && this.model === owner && this.row.key() === key && owner.owns(generation, scope);
    this.opening = true;
    try {
      await previewDocument(host as common.UIAbilityContext, owner.profile.hubId || owner.profile.id, document.data, document.name, document.mime, valid);
    } catch (_) {
      if (this.visible && revision === this.revision && this.model === owner && this.row.key() === key) this.error = 'preview_unavailable';
    } finally {
      if (revision === this.revision) this.opening = false;
    }
  }

  private async downloadWholeArchive(): Promise<void> {
    const owner = this.model, row = this.row;
    if (!row.machine || !row.path || this.archiveDownloading) return;
    const host = this.getUIContext().getHostContext() as common.UIAbilityContext | undefined;
    if (!host) return;
    const revision = this.revision, key = row.key(), generation = owner.connectionGeneration(), scope = owner.scope(), repo = owner.repo();
    const targetName = archiveBaseName(row.path || row.title) || 'archive';
    const valid = (): boolean => this.visible && this.active && revision === this.revision && this.model === owner && this.row.key() === key && owner.owns(generation, scope);
    this.archiveDownloading = true;
    this.archiveDownloadError = '';
    try {
      let bytes: ArrayBuffer;
      if (owner.demo) {
        const doc = await loadRemoteDocument(owner, row, valid);
        bytes = doc.data;
      } else {
        if (!owner.features.includes('file_download')) throw new Error('preview_unavailable');
        const response = await repo.transport.requestBytes(
          '/api/v1/machines/' + segment(row.machine) + '/file/download?path=' + segment(row.path),
          'GET'
        );
        if (!valid() || owner.repo() !== repo) throw new Error('request_updated');
        bytes = response.data;
      }
      const options = new picker.DocumentSaveOptions();
      options.newFileNames = [targetName];
      const viewPicker = new picker.DocumentViewPicker(host);
      const uris = await viewPicker.save(options);
      if (!uris || uris.length === 0) return;
      if (!valid()) throw new Error('request_updated');
      const output = await fileIo.open(uris[0], fileIo.OpenMode.READ_WRITE);
      try {
        if (!valid()) throw new Error('request_updated');
        const written = await fileIo.write(output.fd, bytes);
        if (written !== bytes.byteLength) throw new Error('file_write_failed');
      } finally {
        try { await fileIo.close(output.fd); } catch (err) {
          const code = err ? (err as Object as Record<string, Object>)['code'] : undefined;
          console.warn('cleanup:remote_doc_close', typeof code === 'number' ? code : 0);
        }
      }
    } catch (error) {
      if (this.visible && revision === this.revision && this.model === owner && this.row.key() === key) {
        this.archiveDownloadError = error instanceof Error && error.message === 'request_updated' ? 'request_updated' : 'preview_unavailable';
      }
    } finally {
      if (revision === this.revision) this.archiveDownloading = false;
    }
  }

  build() {
    Column({ space: Tokens.gap }) {
      if (this.isArchiveTarget()) {
        if (this.archiveDownloadError) {
          Text(tr(this.archiveDownloadError))
            .fontSize(Tokens.typeSize('secondary', nativeEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .lineHeight(Tokens.typeLineHeightVp('secondary', nativeEnvironment.fontScale, nativeEnvironment.isCompactSlab))
            .fontColor(Colors.danger)
            .width('100%')
        }
        ArchivePreviewView({
          model: this.model,
          machineId: this.row.machine,
          filePath: this.row.path,
          fileName: this.row.title || archiveBaseName(this.row.path),
          cwd: '',
          active: this.active, placementFormFactor: this.placementFormFactor,
          isCompact: nativeEnvironment.isCompactSlab,
          downloadingWhole: this.archiveDownloading,
          onDownloadWhole: (): void => { void this.downloadWholeArchive(); },
          onOpenLink: (address: string): void => this.onLink(address)
        })
      } else {
      if (this.loading) LoadingProgress().width(Tokens.touch).height(Tokens.touch)
      if (this.error) {
        Text(tr(this.error))
          .fontSize(Tokens.typeSize('secondary', nativeEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
        Button({ type: ButtonType.Circle }) {
          SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)])
        }
        .attributeModifier(ButtonStyles.icon)
        .accessibilityText(tr('retry'))
        .bindTips(tr('retry'))
        .onClick(() => { void this.load(); })
      }
      if (this.document) {
        RichFileContentView({
          fileName: this.document.name,
          filePath: this.row.path,
          modePlacement: secondaryPlacementLayout(this.model.publicPlacementRead, this.placementFormFactor, 'filePreview')
            .visibility.get('core/files.view-mode') ?? 'pinned',
          mime: this.document.mime,
          text: this.document.text,
          isText: !!this.document.text,
          bytes: this.document.data,
          renderMarkdownForMd: true,
          fetchResource: (path: string): Promise<Uint8Array | undefined> => this.fetchSiblingResource(path),
          onOpenLink: (address: string): void => this.onLink(address)
        })
        Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
          Button({ type: ButtonType.Circle }) {
            SymbolGlyph(IconActions.symbol('session_tools_preview_file')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('session_tools_preview_file', false)])
          }
          .attributeModifier(ButtonStyles.icon)
          .accessibilityText(tr('session_tools_preview_file'))
          .bindTips(tr('session_tools_preview_file'))
          .enabled(!this.opening)
          .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
          .onClick(() => { void this.preview(); })
          .id('document.preview')

          if (isShareableReviewDocument(this.document) && !this.model.demo) {
            Button({ type: ButtonType.Capsule }) {
              Row({ space: Tokens.spaceXs }) {
                SymbolGlyph($r('sys.symbol.share')).fontSize('15vp').fontColor([Colors.onAction]).accessibilityLevel('no')
                Text(tr('review_center_action_share'))
                  .fontSize(Tokens.typeSize('buttonSecondary', nativeEnvironment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.onAction)
              }
            }
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.action)
            .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
            .accessibilityText(tr('review_center_action_share'))
            .visibility(this.shareVisibility())
            .onClick(() => {
              this.shareSheetOpen = true;
            })
            .id('document.share_review')
          }

          if (this.matchedReview()) {
            Button({ type: ButtonType.Capsule }) {
              Row({ space: Tokens.spaceXs }) {
                SymbolGlyph($r('sys.symbol.text_bubble_left_2')).fontSize('15vp').fontColor([Colors.link]).accessibilityLevel('no')
                Text(
                  this.matchedReview()!.unread_comment_count > 0
                    ? tr('review_center_manage_reviews') + ' (' + String(this.matchedReview()!.unread_comment_count) + ')'
                    : tr('review_center_manage_reviews')
                )
                  .fontSize(Tokens.typeSize('buttonSecondary', nativeEnvironment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.link)
              }
            }
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.control)
            .margin({ bottom: Tokens.spaceXs })
            .accessibilityText(tr('review_center_manage_reviews'))
            .onClick(() => {
              this.targetReviewId = this.matchedReview()?.id || '';
              this.reviewCenterOpen = true;
            })
            .id('document.manage_review')
          }
        }.width('100%')
      }
      }
      Column().width(0).height(0).bindSheet($$this.shareSheetOpen, this.shareReviewSheetBuilder(), {
        height: SheetSize.LARGE,
        showClose: false,
        dragBar: true,
        backgroundColor: Colors.sheetBackground,
        onDisappear: () => {
          this.shareSheetOpen = false;
        }
      })
      Column().width(0).height(0).bindSheet($$this.reviewCenterOpen, this.reviewCenterSheetBuilder(), {
        height: SheetSize.LARGE,
        showClose: false,
        dragBar: true,
        backgroundColor: Colors.sheetBackground,
        onDisappear: () => {
          this.reviewCenterOpen = false;
        }
      })
    }.padding(Tokens.page).width('100%').height('100%')
  }
}
