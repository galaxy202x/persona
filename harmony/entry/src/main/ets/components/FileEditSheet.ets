import { LengthMetrics } from '@kit.ArkUI';
import type { FileConflictDetail, NormalizedEditText } from '../core/RemoteFileEdit';
import {
  FILE_EDIT_MAX_BYTES,
  normalizeEditText,
  parseFileConflictDetail,
  restoreEditText,
  sha256HexUtf8,
  utf8ByteLength,
  validEntryFileName
} from '../core/RemoteFileEdit';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { PersonaSectionLabel, PersonaSheetHeader } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { SessionWorkspace } from '../models/SessionWorkspace';
import { toastCenter } from '../models/ToastCenter';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

/** The native dismissal request and the header close button share one live editor. */
export class FileEditDismissal {
  private ticket: number = 0;
  private requestClose?: (dismiss: () => void) => void;

  attach(request: (dismiss: () => void) => void): number {
    this.requestClose = request;
    return ++this.ticket;
  }

  owns(ticket: number): boolean { return this.ticket === ticket && this.requestClose !== undefined; }

  detach(ticket: number): void {
    if (this.owns(ticket)) this.requestClose = undefined;
  }

  request(dismiss: () => void): void { this.requestClose?.(dismiss); }
}

class FileEditBinding {
  readonly workspace: SessionWorkspace;
  readonly target: string;
  readonly revision: number;
  readonly selection: number;
  readonly folderRev: number;
  readonly source: string;
  readonly folder: string;
  readonly explicitFolder: boolean;
  readonly directory: string;
  readonly mode: string;
  readonly ticket: number;

  constructor(workspace: SessionWorkspace, folder: string, explicitFolder: boolean, mode: string, ticket: number) {
    this.workspace = workspace;
    this.target = workspace.currentTarget();
    this.revision = workspace.currentRevision();
    this.selection = workspace.fileSelectionRevision();
    this.folderRev = workspace.folderSelectionRevision();
    this.source = workspace.selectedFile;
    this.folder = folder;
    this.explicitFolder = explicitFolder;
    this.directory = workspace.currentPath || workspace.cwd;
    this.mode = mode;
    this.ticket = ticket;
  }
}

interface SubmittedFile {
  readonly binding: FileEditBinding;
  readonly version: number;
  readonly path: string;
  readonly name: string;
  readonly text: string;
  readonly ending: 'lf' | 'crlf';
  readonly bom: boolean;
}

/**
 * Remote File Editor supporting Quick Edit (`POST /files/write`), New File creation,
 * Machine File CAS Save (`PUT /files/content`), 412 sensitive confirmation, and
 * 4-way 409 `file_changed` recovery.
 */
@ComponentV2
export struct FileEditSheet {
  @Require @Param workspace: SessionWorkspace;
  @Require @Param dismissal: FileEditDismissal;
  @Param mode: 'edit' | 'create' | 'cas' = 'edit';
  @Param folderPath: string = '';
  @Event onSaved: (savedPath: string) => void = (_path: string) => {};
  @Event onClose: () => void = () => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private paneWidth: number = 0;
  @Local private fileNameDraft: string = '';
  @Local private draftText: string = '';
  @Local private baselineBody: string = '';
  @Local private lineMeta: NormalizedEditText = { body: '', crlf: false, bom: false };
  @Local private casMtime: string = '';
  @Local private casSha256: string = '';
  @Local private casRevision: string = '';
  @Local private loadingCas: boolean = false;
  @Local private remoteConflictText: string = '';
  @Local private conflictDetail: FileConflictDetail | undefined = undefined;
  @Local private sensitiveReason: string = '';
  @Local private sensitivePending: boolean = false;
  @Local private errorText: string = '';
  @Local private saving: boolean = false;
  @Local private savedPath: string = '';
  @Local private savedName: string = '';
  @Local private unresolvedConflict: boolean = false;
  private binding?: FileEditBinding;
  private version: number = 0;
  private mounted: boolean = true;
  private casLoadSeq: number = 0;
  private previewSeq: number = 0;
  private opSeq: number = 0;
  private casBaselineLoaded: boolean = false;
  private seedRawText: string = '';
  private seedRevision: string = '';
  private seedSha256: string = '';
  private seedMtime: string = '';

  @Computed get isCompact(): boolean { return this.env.isCompactSlab || Tokens.isCompactWidth(this.paneWidth); }
  @Computed get isDirty(): boolean {
    if (this.mode === 'create') {
      if (!this.savedPath) return this.fileNameDraft.trim().length > 0 || this.draftText.length > 0;
      if (this.fileNameDraft.trim() !== this.savedName) return true;
    }
    return this.draftText !== this.baselineBody;
  }
  @Computed get estimatedBytes(): number {
    return utf8ByteLength(restoreEditText(this.draftText, this.lineMeta));
  }

  aboutToAppear(): void {
    this.mounted = true;
    const ticket = this.dismissal.attach((dismiss: () => void): void => this.confirmClose(dismiss));
    const currentDir = this.workspace.currentPath || this.workspace.cwd;
    const explicitFolder = !!this.folderPath && this.folderPath !== currentDir;
    this.binding = new FileEditBinding(this.workspace, this.folder(), explicitFolder, this.mode, ticket);
    this.saving = false;
    this.loadingCas = false;
    this.casLoadSeq++;
    this.previewSeq++;
    this.opSeq++;
    this.version = 0;
    this.savedPath = '';
    this.savedName = '';
    this.errorText = '';
    this.conflictDetail = undefined;
    this.unresolvedConflict = false;
    this.remoteConflictText = '';
    this.sensitivePending = false;
    this.sensitiveReason = '';
    this.casMtime = '';
    this.casSha256 = '';
    this.casRevision = '';
    this.casBaselineLoaded = false;
    if (this.mode === 'create') {
      this.fileNameDraft = '';
      this.lineMeta = { body: '', crlf: false, bom: false };
      this.seedRawText = '';
      this.seedRevision = '';
      this.seedSha256 = '';
      this.seedMtime = '';
      this.baselineBody = '';
      this.draftText = '';
    } else {
      const rawText = this.workspace.selectedFileText || '';
      const normalized = normalizeEditText(rawText);
      this.seedRawText = rawText;
      this.seedRevision = this.workspace.selectedFileRevision || '';
      this.seedSha256 = this.workspace.selectedFileSha256 || '';
      this.seedMtime = this.workspace.selectedFileMtime || '';
      this.lineMeta = normalized;
      this.baselineBody = normalized.body;
      this.draftText = normalized.body;
      this.fileNameDraft = this.workspace.selectedFileName || this.workspace.selectedFile.split('/').pop() || '';
      if (this.mode === 'cas') {
        void this.loadCasBaseline();
      } else {
        this.casRevision = this.workspace.selectedFileRevision;
        this.casSha256 = this.workspace.selectedFileSha256;
        this.casMtime = this.workspace.selectedFileMtime;
      }
    }
  }

  aboutToDisappear(): void {
    if (this.binding) this.dismissal.detach(this.binding.ticket);
    this.binding = undefined;
    this.mounted = false;
    this.saving = false;
    this.loadingCas = false;
    this.casLoadSeq++;
    this.previewSeq++;
    this.opSeq++;
  }

  private folder(): string { return this.folderPath || this.workspace.currentPath || this.workspace.cwd; }

  private presented(owner: FileEditBinding): boolean {
    return this.mounted && this.binding === owner && this.dismissal.owns(owner.ticket);
  }

  private current(owner: FileEditBinding): boolean {
    const workspace = this.workspace;
    return this.presented(owner) && workspace === owner.workspace && this.mode === owner.mode && workspace.isCurrent() &&
      workspace.currentTarget() === owner.target &&
      workspace.fileSelectionRevision() === owner.selection &&
      (this.mode === 'create'
        ? (!owner.explicitFolder || this.folderPath === owner.folder) && workspace.folderSelectionRevision() === owner.folderRev
        : workspace.selectedFile === owner.source);
  }

  private changeText(value: string): void {
    if (value === this.draftText) return;
    this.version++;
    this.draftText = value;
    this.sensitivePending = false;
  }

  private changeName(value: string): void {
    if (value === this.fileNameDraft) return;
    this.version++;
    this.fileNameDraft = value;
    this.conflictDetail = undefined;
  }

  private async loadCasBaseline(): Promise<boolean> {
    const owner = this.binding, path = this.targetPath(), version = this.version;
    if (!owner || !this.current(owner) || !path) return false;
    const seq = ++this.casLoadSeq;
    this.loadingCas = true;
    this.errorText = '';
    try {
      const res = await owner.workspace.loadMachineFilePreview(path, '', false);
      if (!this.current(owner) || seq !== this.casLoadSeq || this.targetPath() !== path) return false;
      if (!res.ok || !res.preview) {
        this.errorText = trError(res.error || 'failed');
        return false;
      }
      const preview = res.preview;
      if (preview.binary) {
        this.errorText = tr('file_edit_not_text');
        return false;
      }
      if (preview.truncated) {
        this.errorText = tr('file_edit_partial');
        return false;
      }
      if (!preview.editable || !preview.mtime || !preview.sha256) {
        this.errorText = tr(preview.size > FILE_EDIT_MAX_BYTES ? 'file_edit_too_large' : 'file_edit_not_text');
        return false;
      }
      const rawText = preview.text || '';
      const normalized = normalizeEditText(rawText);
      const matchesKnownSnapshot = this.casBaselineLoaded
        ? this.seedRawText === rawText && this.baselineBody === normalized.body &&
          this.casRevision === preview.revision && this.casSha256 === preview.sha256 && this.casMtime === preview.mtime
        : this.seedRawText === rawText && this.baselineBody === normalized.body &&
          !!this.seedRevision && this.seedRevision === preview.revision &&
          !!this.seedSha256 && this.seedSha256 === preview.sha256 &&
          !!this.seedMtime && this.seedMtime === preview.mtime;
      const diverged = this.version !== version && !matchesKnownSnapshot;
      if (diverged) {
        this.unresolvedConflict = true;
        this.conflictDetail = parseFileConflictDetail(409, 'file_changed', {});
        this.remoteConflictText = preview.text;
      } else {
        this.seedRawText = rawText;
        this.seedRevision = preview.revision;
        this.seedSha256 = preview.sha256;
        this.seedMtime = preview.mtime;
        this.lineMeta = normalized;
        this.baselineBody = normalized.body;
        if (this.version === version) this.draftText = normalized.body;
        this.casMtime = preview.mtime;
        this.casSha256 = preview.sha256;
        this.casRevision = preview.revision;
        this.casBaselineLoaded = true;
        this.unresolvedConflict = false;
        this.conflictDetail = undefined;
        this.remoteConflictText = '';
      }
      this.sensitivePending = false;
      if (preview.name && this.mode !== 'create') this.fileNameDraft = preview.name;
      return true;
    } catch (err) {
      if (this.current(owner) && seq === this.casLoadSeq) {
        this.errorText = trError(err instanceof Error ? err.message : 'failed');
      }
      return false;
    } finally {
      if (seq === this.casLoadSeq) this.loadingCas = false;
    }
  }

  private async inspectCasRemoteVersion(path: string): Promise<void> {
    const owner = this.binding, conflict = this.conflictDetail;
    if (!owner || !this.current(owner) || !path) return;
    const seq = ++this.previewSeq;
    try {
      const res = await owner.workspace.loadMachineFilePreview(path, '', false);
      if (!this.current(owner) || seq !== this.previewSeq || this.conflictDetail !== conflict || path !== this.targetPath()) return;
      if (res.ok && res.preview && !res.preview.binary) {
        this.remoteConflictText = res.preview.text;
      }
    } catch (_) {
      // Best-effort remote conflict preview; keep the conflict panel open.
    }
  }

  private creating(): boolean {
    return this.mode === 'create' && (!this.savedPath || this.savedName !== this.fileNameDraft.trim());
  }

  private targetPath(): string {
    if (this.creating()) {
      const base = (this.folderPath || this.workspace.currentPath || this.workspace.cwd).replace(/[\\/]+$/, '');
      const sep = base.includes('\\') && !base.includes('/') ? '\\' : '/';
      return base + sep + this.fileNameDraft.trim();
    }
    return this.savedPath || this.binding?.source || '';
  }

  private canSubmit(): boolean {
    if (!this.binding || !this.current(this.binding) || this.saving || this.loadingCas || !this.workspace.canWriteTextFiles()) return false;
    if (this.estimatedBytes > FILE_EDIT_MAX_BYTES) return false;
    if (this.creating()) return validEntryFileName(this.fileNameDraft);
    if (this.mode === 'cas') {
      return (this.isDirty || this.unresolvedConflict) && !!this.targetPath() &&
        ((!!this.casMtime && !!this.casSha256) || this.unresolvedConflict) && !this.conflictDetail;
    }
    return (this.isDirty || this.unresolvedConflict) && !!this.targetPath() && !this.conflictDetail &&
      (this.targetPath() !== this.workspace.selectedFile || this.workspace.fileEditEligibility().editable);
  }

  private captureSave(): SubmittedFile | undefined {
    const binding = this.binding, path = this.targetPath();
    if (!binding || !this.current(binding) || this.saving || this.loadingCas || !this.workspace.canWriteTextFiles() ||
      !path || this.estimatedBytes > FILE_EDIT_MAX_BYTES || (this.creating() && !validEntryFileName(this.fileNameDraft))) return undefined;
    return { binding, version: this.version, path, name: this.fileNameDraft.trim(), text: this.draftText,
      ending: this.lineMeta.crlf ? 'crlf' : 'lf', bom: this.lineMeta.bom };
  }

  /** Only the submitted bytes were written. Newer input stays attached to the
   * resulting file, including the first successful create or save-as-copy. */
  private acceptSave(sent: SubmittedFile, path: string, revision: string, mtime: string, sha: string, copy: boolean): void {
    if (!this.current(sent.binding)) return;
    const leaf = path.split(/[\\/]/).pop() || path;
    this.casLoadSeq++;
    this.previewSeq++;
    this.conflictDetail = undefined;
    this.unresolvedConflict = false;
    this.remoteConflictText = '';
    this.sensitivePending = false;
    this.baselineBody = sent.text;
    this.casRevision = revision;
    this.casMtime = mtime;
    const stored = sent.binding.workspace;
    const wire = restoreEditText(sent.text, { body: sent.text, crlf: sent.ending === 'crlf', bom: sent.bom });
    const digest = stored.selectedFile === path && stored.selectedFileText === wire ? stored.selectedFileSha256 : '';
    this.casSha256 = sha || digest || sha256HexUtf8(wire);
    this.casBaselineLoaded = true;
    this.seedRawText = wire;
    this.seedRevision = revision;
    this.seedSha256 = this.casSha256;
    this.seedMtime = mtime;
    if (copy || this.mode === 'create') {
      this.savedPath = path;
      this.savedName = copy ? leaf : sent.name;
      if (copy && this.fileNameDraft.trim() === sent.name) this.fileNameDraft = leaf;
    }
    Haptics.success();
    toastCenter.success(copy ? tr('file_edit_saved_as').replace('{name}', leaf) : tr('file_edit_saved'));
    // Both parent callbacks close the sheet, even when only one is invoked.
    if (this.version !== sent.version || this.isDirty) return;
    this.onSaved(path);
    if (this.presented(sent.binding)) this.onClose();
  }

  private async save(forceOverwrite: boolean = false, confirmSensitive: boolean = false): Promise<void> {
    if (confirmSensitive && !this.sensitivePending) return;
    if (forceOverwrite ? !this.conflictDetail || this.mode === 'cas' : !this.canSubmit()) return;
    const sent = this.captureSave();
    if (!sent) return;
    if (this.unresolvedConflict && !forceOverwrite) {
      // User dismissed the conflict banner with Keep Editing; re-surface resolution instead of overwriting blindly.
      this.conflictDetail = parseFileConflictDetail(409, 'file_changed', {});
      this.remoteConflictText = '';
      if (this.mode === 'cas') void this.inspectCasRemoteVersion(sent.path);
      return;
    }
    const creating = this.creating();
    const seq = ++this.opSeq;
    this.saving = true;
    this.errorText = '';
    this.sensitivePending = false;
    try {
      if (this.mode === 'cas') {
        const res = await sent.binding.workspace.saveMachineFileContent(sent.path, sent.text, this.casMtime,
          this.casSha256, this.casRevision, confirmSensitive, '', sent.ending, sent.bom, (): boolean => this.current(sent.binding));
        if (!this.current(sent.binding) || seq !== this.opSeq) return;
        if (res.ok) {
          this.acceptSave(sent, sent.path, res.revision, res.mtime, res.sha256, false);
        } else if (res.sensitiveConfirmationRequired) {
          if (this.version === sent.version) {
            this.sensitivePending = true;
            this.sensitiveReason = res.sensitiveReason;
          }
        } else if (res.status === 409 && res.conflict) {
          this.conflictDetail = res.conflict;
          this.remoteConflictText = '';
          void this.inspectCasRemoteVersion(sent.path);
        } else this.errorText = tr('file_edit_save_failed').replace('{error}', trError(res.error || 'failed'));
        return;
      }
      const res = await sent.binding.workspace.writeQuickFile(sent.path, sent.text, creating,
        creating ? '' : this.casRevision, creating ? '' : this.casSha256, forceOverwrite, sent.ending, sent.bom,
        (): boolean => this.current(sent.binding));
      if (!this.current(sent.binding) || seq !== this.opSeq) return;
      if (res.ok) this.acceptSave(sent, creating ? (res.path || sent.path) : sent.path, res.revision, res.mtime, '', false);
      else if (this.targetPath() === sent.path) {
        if (res.status === 409 && res.conflict) this.conflictDetail = res.conflict;
        else this.errorText = tr('file_edit_save_failed').replace('{error}', trError(res.error || 'failed'));
      }
    } catch (err) {
      if (this.current(sent.binding) && seq === this.opSeq) {
        this.errorText = tr('file_edit_save_failed').replace('{error}', trError(err instanceof Error ? err.message : 'failed'));
      }
    } finally {
      if (seq === this.opSeq) this.saving = false;
    }
  }

  private async saveAsCopy(): Promise<void> {
    if (this.savedPath && !this.conflictDetail && !this.unresolvedConflict) return;
    const sent = this.captureSave();
    if (!sent) return;
    const seq = ++this.opSeq;
    this.saving = true;
    this.errorText = '';
    try {
      const outcome = await sent.binding.workspace.saveSelectedAsCopy(sent.text, sent.ending, sent.bom, sent.path,
        (): boolean => this.current(sent.binding));
      if (!this.current(sent.binding) || seq !== this.opSeq) return;
      if (outcome.ok) this.acceptSave(sent, outcome.path, outcome.revision, outcome.mtime, '', true);
      else this.errorText = tr('file_edit_save_failed').replace('{error}', trError(outcome.error || 'failed'));
    } catch (err) {
      if (this.current(sent.binding) && seq === this.opSeq) {
        this.errorText = tr('file_edit_save_failed').replace('{error}', trError(err instanceof Error ? err.message : 'failed'));
      }
    } finally {
      if (seq === this.opSeq) this.saving = false;
    }
  }

  private async reloadRemote(): Promise<void> {
    const owner = this.binding, version = this.version, path = this.targetPath();
    if (!owner || !this.current(owner) || this.saving || this.loadingCas) return;
    const seq = ++this.opSeq;
    this.saving = true;
    this.errorText = '';
    try {
      if (this.mode === 'cas' || path !== this.workspace.selectedFile) {
        const ok = await this.loadCasBaseline();
        if (ok && this.current(owner) && seq === this.opSeq) Haptics.selection();
        return;
      }
      const ok = await owner.workspace.reloadSelectedFile();
      if (!this.current(owner) || seq !== this.opSeq || this.targetPath() !== path) return;
      if (!ok || !owner.workspace.fileEditEligibility().editable) {
        this.errorText = trError(owner.workspace.fileError || 'file_edit_partial');
        return;
      }
      const rawText = owner.workspace.selectedFileText || '';
      const normalized = normalizeEditText(rawText);
      const remoteChanged = this.seedRawText !== rawText || this.baselineBody !== normalized.body ||
        (!!this.casRevision && this.casRevision !== owner.workspace.selectedFileRevision) ||
        (!!this.casSha256 && this.casSha256 !== owner.workspace.selectedFileSha256) ||
        (!!this.casMtime && this.casMtime !== owner.workspace.selectedFileMtime);
      const diverged = this.version !== version && remoteChanged;
      if (diverged) {
        // Concurrent edits during reload must not silently adopt the unseen remote revision.
        this.unresolvedConflict = true;
        this.conflictDetail = parseFileConflictDetail(409, 'file_changed', {});
        this.remoteConflictText = rawText;
      } else {
        this.seedRawText = rawText;
        this.seedRevision = owner.workspace.selectedFileRevision;
        this.seedSha256 = owner.workspace.selectedFileSha256;
        this.seedMtime = owner.workspace.selectedFileMtime;
        this.lineMeta = normalized;
        this.baselineBody = normalized.body;
        if (version === this.version) this.draftText = normalized.body;
        this.casRevision = owner.workspace.selectedFileRevision;
        this.casSha256 = owner.workspace.selectedFileSha256;
        this.casMtime = owner.workspace.selectedFileMtime;
        this.unresolvedConflict = false;
        this.conflictDetail = undefined;
        this.remoteConflictText = '';
      }
      Haptics.selection();
    } catch (err) {
      if (this.current(owner) && seq === this.opSeq) {
        this.errorText = trError(err instanceof Error ? err.message : 'failed');
      }
    } finally {
      if (seq === this.opSeq) this.saving = false;
    }
  }

  private confirmClose(dismiss?: () => void): void {
    const owner = this.binding, version = this.version;
    if (!owner || !this.presented(owner) || this.saving) return;
    const accept = (): void => {
      if (!this.presented(owner) || version !== this.version || this.saving) return;
      if (dismiss) dismiss();
      else this.onClose();
    };
    if (!this.isDirty) {
      accept();
      return;
    }
    this.getUIContext().showAlertDialog({
      title: tr('file_edit_discard_title'),
      message: tr('file_edit_discard_message'),
      primaryButton: { value: tr('file_edit_keep_editing'), action: () => {} },
      secondaryButton: { value: tr('file_edit_discard_confirm'), action: accept }
    });
  }

  build() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: tr(this.mode === 'create' ? 'file_edit_new_file' : 'file_edit'),
        subtitle: this.mode === 'create' ? (this.folderPath || this.workspace.currentPath) : (this.fileNameDraft + (this.isDirty ? ' · ' + tr('file_edit_edited') : '')),
        closeIdentity: 'files.edit.close',
        trailingLabel: this.saving ? tr('sending') : tr('save'),
        trailingIdentity: 'files.edit.save',
        showDivider: true,
        onClose: () => this.confirmClose(),
        onTrailing: () => {
          if (this.canSubmit()) void this.save(false, false);
        }
      })

      Scroll() {
        Column({ space: Tokens.spaceM }) {
          if (this.mode === 'create') {
            Column({ space: Tokens.spaceXs }) {
              PersonaSectionLabel({ text: tr('name') })
              TextInput({ text: this.fileNameDraft, placeholder: tr('file_edit_new_file_placeholder') })
                .fontSize(Tokens.typeSize('bodyUi', this.isCompact))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink)
                .backgroundColor(Colors.sheetCard)
                .borderRadius(Tokens.radiusControl)
                .constraintSize({ minHeight: Tokens.controlTouch })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .onChange((val: string) => { this.changeName(val); })
                .id('files.edit.filename')
            }.width('100%').alignItems(HorizontalAlign.Start)
          }

          if (this.sensitivePending) {
            Column({ space: Tokens.spaceS }) {
              Text(tr('file_edit_sensitive_title'))
                .fontSize(Tokens.typeSize('cardTitle', this.isCompact))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontWeight(FontWeight.Bold)
                .fontColor(Colors.danger)
              Text(tr('file_edit_sensitive_message')
                .replace('{name}', this.fileNameDraft)
                .replace('{reason}', this.sensitiveReason || 'sensitive'))
                .fontSize(Tokens.typeSize('secondary', this.isCompact))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.ink)
              Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) } }) {
                Button(tr('cancel')).attributeModifier(ButtonStyles.secondary)
                  .onClick(() => { this.sensitivePending = false; })
                Button(tr('file_edit_sensitive_confirm')).attributeModifier(ButtonStyles.primary)
                  .onClick(() => { void this.save(false, true); })
                  .id('files.edit.sensitive.confirm')
              }.width('100%')
            }
            .width('100%')
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.dangerWash)
            .borderRadius(Tokens.radiusCard)
            .id('files.edit.sensitive_panel')
          }

          if (this.conflictDetail) {
            Column({ space: Tokens.spaceS }) {
              Text(tr('file_edit_changed_title').replace('{name}', this.fileNameDraft))
                .fontSize(Tokens.typeSize('cardTitle', this.isCompact))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontWeight(FontWeight.Bold)
                .fontColor(Colors.needs)
              Text(tr('file_edit_changed_message'))
                .fontSize(Tokens.typeSize('secondary', this.isCompact))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.ink)
              if (this.mode === 'cas' && this.remoteConflictText) {
                Scroll() {
                  Text(this.remoteConflictText)
                    .fontFamily('monospace')
                    .fontSize(Tokens.typeSize('caption', this.isCompact))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.ink)
                    .copyOption(CopyOptions.LocalDevice)
                    .width('100%')
                    .id('files.edit.conflict.remote_preview')
                }
                .width('100%')
                .constraintSize({ maxHeight: 160 })
                .padding(Tokens.spaceS)
                .backgroundColor(Colors.sheetCard)
                .borderRadius(Tokens.radiusControl)
              }
              Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) } }) {
                Button(tr('file_edit_save_copy')).attributeModifier(ButtonStyles.secondary)
                  .onClick(() => { void this.saveAsCopy(); })
                  .id('files.edit.conflict.copy')
                Button(tr('file_edit_reload_new')).attributeModifier(this.mode === 'cas' ? ButtonStyles.primary : ButtonStyles.secondary)
                  .onClick(() => { void this.reloadRemote(); })
                  .id('files.edit.conflict.reload')
                if (this.mode !== 'cas') {
                  Button(tr('file_edit_overwrite_anyway')).attributeModifier(ButtonStyles.primary)
                    .onClick(() => { void this.save(true, false); })
                    .id('files.edit.conflict.overwrite')
                }
                Button(tr('file_edit_keep_editing')).attributeModifier(ButtonStyles.quiet)
                  .onClick(() => { this.conflictDetail = undefined; this.remoteConflictText = ''; })
                  .id('files.edit.conflict.keep')
              }.width('100%')
            }
            .width('100%')
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.workingWash)
            .borderRadius(Tokens.radiusCard)
            .id('files.edit.conflict_panel')
          }

          if (this.errorText) {
            Text(this.errorText)
              .fontSize(Tokens.typeSize('secondary', this.isCompact))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.danger)
              .width('100%')
              .id('files.edit.error')
          }

          TextArea({ text: this.draftText, placeholder: '' })
            .fontFamily('monospace')
            .fontSize(Tokens.typeSize('codeBlock', this.isCompact))
            .minFontScale(Tokens.typeMinScale('codeBlock'))
            .maxFontScale(Tokens.typeMaxScale('codeBlock'))
            .fontColor(Colors.ink)
            .backgroundColor(Colors.sheetCard)
            .borderRadius(Tokens.radiusCard)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusCard })
            .padding(Tokens.spaceM)
            .width('100%')
            .constraintSize({ minHeight: 280 })
            .onChange((val: string) => { this.changeText(val); })
            .id('files.edit.textarea')

          if (this.saving || this.loadingCas) {
            LoadingProgress().width(Tokens.controlBar).height(Tokens.controlBar)
          }
        }
        .width('100%')
        .padding(Tokens.spaceL)
        .alignItems(HorizontalAlign.Start)
      }
      .layoutWeight(1)
      .width('100%')
      .align(Alignment.TopStart)
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .onAreaChange((_old: Area, area: Area) => {
      const w = Number(area.width);
      if (Number.isFinite(w) && w > 0 && Math.abs(w - this.paneWidth) > 0.5) this.paneWidth = w;
    })
    .id('files.edit.sheet')
  }
}
