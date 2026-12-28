import { util } from '@kit.ArkTS';
import { FolderCrumb, folderCrumbs, parentFolder, joinedFilePath, isWithinFolderPath, duplicateTargetName } from './WorkspaceBrowser';
import { ClientModel } from './ClientModel';
import { ResourceRow, Wire } from './Wire';
import { segment } from './HubRepository';
import { HubTransport, HttpFailure } from '../platform/HubTransport';
import { FileTransfer, transferMachineTrustedOnline } from './FileTransfer';
import type { TerminalSubscriptionSnapshot } from './WorkspaceSubscriptions';
import { WorkspaceSubscriptions } from './WorkspaceSubscriptions';
import type { FileInfoData } from '../core/FilePermissions';
import { parseFileInfoResponse } from '../core/FilePermissions';
import type { TerminalControlState } from '../core/TerminalFit';
import {
  buildTerminalSubscribePayload,
  canSendTerminalKeysFallback
} from '../core/TerminalFit';
import type {
  FileConflictDetail,
  FileEditEligibility,
  FileOperationStatus,
  FileZipResult,
  MachineFilePreviewResult,
  NormalizedEditText,
  ResolvedMachineFilePath
} from '../core/RemoteFileEdit';
import {
  FILE_EDIT_MAX_BYTES,
  TextFilePage,
  MACHINE_FILE_SENSITIVE_CONFIRM_CODE,
  buildFileMkdirPayload,
  checkFileEditEligibility,
  copyFileName,
  normalizeEditText,
  parseFileConflictDetail,
  parseFileOperationStatus,
  parseFileZipResponse,
  parseMachineFilePreviewResponse,
  resolveMachineFilePath,
  restoreEditText,
  sha256HexUtf8,
  splitMkdirTarget
} from '../core/RemoteFileEdit';
import type { ArchiveListing } from '../core/FileArchive';
import {
  FILE_ARCHIVE_FEATURE,
  buildArchiveEntryPath,
  buildArchiveListPath,
  demoArchiveEntryData,
  demoArchiveListing,
  isArchiveFile,
  parseArchiveListResponse
} from '../core/FileArchive';
import { TerminalRenderPauseController } from '../core/WorkerWorkspaceSync';
import { OperationSlot, OperationTicket } from '../core/OperationSlot';

const TRANSFER_LIMIT: number = 32 * 1024 * 1024;
const PREVIEW_START_LIMIT_MS: number = 90000;
const TERMINAL_COLS_MIN: number = 10;
const TERMINAL_COLS_MAX: number = 240;
const TERMINAL_ROWS_MIN: number = 4;
const TERMINAL_ROWS_MAX: number = 100;

function decodeBase64ToBytes(raw: string): Uint8Array {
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

function encodeUtf8String(text: string): Uint8Array {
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

function needsBinaryPreviewBytes(name: string, mime: string): boolean {
  const lowerMime = mime.split(';')[0].trim().toLowerCase();
  if (lowerMime.startsWith('audio/') || (lowerMime.startsWith('image/') && lowerMime !== 'image/svg+xml')) return true;
  return /\.(mp3|m4a|aac|wav|flac|aif|aiff|caf|m4b|oga|ogg|opus|png|jpe?g|gif|webp|bmp)$/i.test(name);
}

export class WorkspaceEntry {
  name: string = '';
  path: string = '';
  directory: boolean = false;
  symlink: boolean = false;
  linkTarget: string = '';
  linkBroken: boolean = false;
  size: number = 0;
  mtime: string = '';
  ignored: boolean = false;
}

export class WorkspaceGitFile {
  path: string = '';
  originalPath: string = '';
  index: string = '.';
  worktree: string = '.';
  added: number = 0;
  deleted: number = 0;
  binary: boolean = false;
  get staged(): boolean { return this.index !== '.' && this.index !== '?'; }
  get unstaged(): boolean { return this.worktree !== '.' && this.index !== '?'; }
  get untracked(): boolean { return this.index === '?'; }
  get mark(): string {
    if (this.untracked) return 'U';
    if (this.index === 'U' || this.worktree === 'U') return '!';
    return this.index !== '.' ? this.index : this.worktree;
  }
}

export class WorkspaceBranch {
  name: string = '';
  remote: boolean = false;
  current: boolean = false;
  upstream: string = '';
  hash: string = '';
  subject: string = '';
  date: string = '';
}

export class WorkspaceTrashItem {
  path: string = '';
  trashId: string = '';
}

export class WorkspacePreviewServer {
  name: string = '';
  port: number = 0;
  url: string = '';
  command: string[] = [];
  env: Record<string, Object> = {};
  cwd: string = '';
  listening: boolean = false;
  title: string = '';
  problem: string = '';
}

export class WorkspacePreviewFrame {
  seq: number = 0;
  width: number = 0;
  height: number = 0;
  data: ArrayBuffer = new ArrayBuffer(0);
}

interface DecodedCodePoint {
  text: string;
  count: number;
}

export interface DownloadedWorkspaceFile {
  data: ArrayBuffer;
  name: string;
  contentType: string;
}

export interface QuickFileWriteOutcome {
  ok: boolean;
  status: number;
  conflict?: FileConflictDetail;
  path: string;
  revision: string;
  mtime: string;
  error: string;
}

export interface MachineFileSaveOutcome {
  ok: boolean;
  status: number;
  sensitiveConfirmationRequired: boolean;
  sensitiveReason: string;
  conflict?: FileConflictDetail;
  revision: string;
  mtime: string;
  sha256: string;
  error: string;
}

export interface MachineFilePreviewOutcome {
  ok: boolean;
  preview?: MachineFilePreviewResult;
  error: string;
}

function query(parts: string[]): string { return parts.join('&'); }

function blankGrid(cols: number, rows: number): string[][] {
  const grid: string[][] = [];
  for (let row = 0; row < rows; row++) {
    const cells: string[] = [];
    for (let col = 0; col < cols; col++) cells.push(' ');
    grid.push(cells);
  }
  return grid;
}

function decodedBase64(value: string): Uint8Array | undefined {
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/';
  const clean = value.replace(/\s/g, '');
  if (clean.length % 4 !== 0 || /[^A-Za-z0-9+/=]/.test(clean)) return undefined;
  const out: number[] = [];
  for (let i = 0; i < clean.length; i += 4) {
    const a = alphabet.indexOf(clean[i]);
    const b = alphabet.indexOf(clean[i + 1]);
    const c = clean[i + 2] === '=' ? 0 : alphabet.indexOf(clean[i + 2]);
    const d = clean[i + 3] === '=' ? 0 : alphabet.indexOf(clean[i + 3]);
    if (a < 0 || b < 0 || c < 0 || d < 0) return undefined;
    const word = (a << 18) | (b << 12) | (c << 6) | d;
    out.push((word >> 16) & 0xff);
    if (clean[i + 2] !== '=') out.push((word >> 8) & 0xff);
    if (clean[i + 3] !== '=') out.push(word & 0xff);
  }
  return new Uint8Array(out);
}

function codePointAt(bytes: Uint8Array, index: number): DecodedCodePoint {
  const first = bytes[index];
  if (first < 0x80) return { text: String.fromCharCode(first), count: 1 };
  let count = first >= 0xf0 && first <= 0xf4 ? 4 : first >= 0xe0 && first <= 0xef ? 3 : first >= 0xc2 && first <= 0xdf ? 2 : 1;
  if (count === 1) return { text: '\ufffd', count: 1 };
  if (index + count > bytes.length) return { text: '', count: 0 };
  let point = first & (count === 2 ? 0x1f : count === 3 ? 0x0f : 0x07);
  for (let i = 1; i < count; i++) {
    const next = bytes[index + i];
    if ((next & 0xc0) !== 0x80) return { text: '\ufffd', count: 1 };
    point = (point << 6) | (next & 0x3f);
  }
  if ((count === 2 && point < 0x80) || (count === 3 && point < 0x800) || (count === 4 && point < 0x10000) || point > 0x10ffff)
    return { text: '\ufffd', count: 1 };
  if (point <= 0xffff) return { text: String.fromCharCode(point), count: count };
  const value = point - 0x10000;
  return { text: String.fromCharCode(0xd800 + (value >> 10), 0xdc00 + (value & 0x3ff)), count: count };
}

@ObservedV2
export class SessionWorkspace {
  @Trace fileTransfer: FileTransfer = new FileTransfer();
  @Trace tab: number = 0;
  @Trace cwd: string = '';
  @Trace currentPath: string = '';
  @Trace entries: WorkspaceEntry[] = [];
  @Trace folderBack: string[] = [];
  @Trace folderForward: string[] = [];
  @Trace findNames: string[] = [];
  @Trace findRoot: string = '';
  @Trace findBusy: boolean = false;
  @Trace findError: string = '';
  @Trace findTruncated: boolean = false;
  private findEpoch: number = 0;
  @Trace fileBusy: boolean = false;
  @Trace fileReadBusy: boolean = false;
  @Trace fileError: string = '';
  @Trace fileTruncated: boolean = false;
  @Trace private textPage: TextFilePage | undefined = undefined;
  @Trace fileSheetOpen: boolean = false;
  @Trace selectedFile: string = '';
  @Trace selectedFileName: string = '';
  @Trace selectedFileSize: number = 0;
  @Trace selectedFileMime: string = '';
  @Trace selectedFileText: string = '';
  @Trace selectedFileIsText: boolean = false;
  @Trace selectedFileBase64: string = '';
  @Trace selectedFileBytes: ArrayBuffer | undefined = undefined;
  @Trace selectedFileBytesBusy: boolean = false;
  @Trace fileOffset: number = 0;
  @Trace fileNext: number = 0;
  @Trace fileHasMore: boolean = false;
  @Trace selectedFileRevision: string = '';
  @Trace selectedFileMtime: string = '';
  @Trace selectedFileSha256: string = '';
  @Trace fileOperation: FileOperationStatus | undefined = undefined;
  @Trace fileOperationBusy: boolean = false;
  private readonly zipSlot: OperationSlot = new OperationSlot((busy: boolean) => { this.fileOperationBusy = busy; });
  @Trace filePickerBusy: boolean = false;
  private readonly filePicker: OperationSlot = new OperationSlot((busy: boolean) => { this.filePickerBusy = busy; });
  private pickerForSelection: boolean = false;
  private folderRevision: number = 0;
  private selectionRevision: number = 0;
  private zipPollTimer: number = -1;
  @Trace lastZipResult: FileZipResult | undefined = undefined;
  @Trace gitBusy: boolean = false;
  @Trace gitError: string = '';
  @Trace gitStatus: Record<string, Object> = {};
  @Trace gitPrAnswer: Record<string,Object> = {};
  @Trace gitPrError: string = '';
  @Trace gitPrBusy: boolean = false;
  private gitPrKey: string = '';
  private gitPrEpoch: number = 0;
  @Trace gitStashBusy: boolean = false;
  @Trace gitStashError: string = '';
  private gitStashEpoch: number = 0;
  @Trace private fileGitMarks: Map<string,string> = new Map<string,string>();
  private fileGitEpoch: number = 0;
  @Trace gitFiles: WorkspaceGitFile[] = [];
  @Trace gitCommits: Record<string,Object>[] = [];
  @Trace gitMoreCommits: boolean = false;
  @Trace gitHistoryBusy: boolean = false;
  @Trace gitHistoryError: string = '';
  @Trace gitCommitHash: string = '';
  @Trace gitShow: Record<string,Object> = {};
  @Trace gitShowBusy: boolean = false;
  @Trace gitShowError: string = '';
  private gitFirst: string = '';
  private gitSkip: number = 0;
  private gitStatusEpoch: number = 0;
  private gitHistoryEpoch: number = 0;
  private gitShowEpoch: number = 0;
  private gitDiffEpoch: number = 0;
  @Trace gitDiff: string = '';
  @Trace gitDiffError: string = '';
  @Trace gitDiffBusy: boolean = false;
  @Trace gitDiffPath: string = '';
  @Trace gitDiffStaged: boolean = false;
  @Trace gitDiffTruncated: boolean = false;
  @Trace gitWriteBusy: boolean = false;
  @Trace gitWriteState: string = 'idle';
  @Trace gitPullState: string = '';
  @Trace gitWriteError: string = '';
  @Trace gitBranches: WorkspaceBranch[] = [];
  @Trace gitStashes: Record<string, Object>[] = [];
  @Trace gitCommitMessage: string = '';
  @Trace fileWriteBusy: boolean = false;
  @Trace fileWriteState: string = 'idle';
  @Trace fileWriteError: string = '';
  @Trace fileConflictName: string = '';
  @Trace trashUndo: WorkspaceTrashItem[] = [];
  @Trace terminalTextMode: boolean = false;
  @Trace textKeyBusy: boolean = false;
  private readonly screenPoll: OperationSlot = new OperationSlot();
  private textControlLease: number = 0;
  @Trace previewServers: WorkspacePreviewServer[] = [];
  @Trace previewError: string = '';
  @Trace previewState: string = 'idle';
  @Trace previewFrame: WorkspacePreviewFrame | undefined = undefined;
  @Trace previewMessage: string = '';
  @Trace previewExternalUrl: string = '';
  @Trace previewPort: number = 0;
  @Trace previewPath: string = '/';
  @Trace previewName: string = '';
  @Trace previewStartingName: string = '';
  @Trace terminalText: string = '';
  @Trace terminalError: string = '';
  private terminalRenderPause: TerminalRenderPauseController<string> = new TerminalRenderPauseController<string>(true);
  @Trace terminalControlState: string = 'off';
  @Trace terminalControlRequested: boolean = false;
  @Trace terminalFitted: boolean = false;
  @Trace terminalFittable: boolean = false;
  @Trace terminalFitCols: number = 0;
  @Trace terminalFitRows: number = 0;
  @Trace terminalTakenBack: boolean = false;
  @Trace terminalCols: number = 80;
  @Trace terminalRows: number = 24;
  @Trace terminalGridCols: number = 80;
  @Trace terminalGridRows: number = 24;
  @Trace hasMoreEntries: boolean = false;

  private model: ClientModel | undefined;
  private detachedRow?: ResourceRow;
  private detachedScope: string = '';
  private ownerScope: string = '';
  private ownerRowKey: string = '';
  private ownerTarget: string = '';
  private ownerGeneration: number = 0;
  private ownerFeatures: string[] = [];
  private machineId: string = '';
  private sessionId: string = '';
  private fsWatchPath: string = '';
  private fsWatchGit: boolean = false;
  private fileSocket?: HubTransport;
  private terminalSocket?: HubTransport;
  private fileListEpoch: number = 0;
  private fileReadEpoch: number = 0;
  private visible: boolean = false;
  private connectionReady: boolean = false;
  private terminalSubscribed: boolean = false;
  private terminalAskedFit: boolean = false;
  private terminalEpoch: string = '';
  private terminalSeq: number = 0;
  private terminalGrid: string[][] = blankGrid(80, 24);
  private terminalCursorColumn: number = 0;
  private terminalCursorRow: number = 0;
  private terminalEscape: number = 0;
  private terminalCsi: string = '';
  private terminalOscEscape: boolean = false;
  private terminalPending: Uint8Array = new Uint8Array(0);
  private terminalPollTimer: number = -1;
  private readonly previewOperation: OperationSlot = new OperationSlot();
  private readonly previewRead: OperationSlot = new OperationSlot();
  private previewStartup?: OperationTicket;
  private previewDeadlineTimer: number = -1;
  private previewPollTimer: number = -1;
  private fsRefreshTimer: number = -1;
  private revision: number = 0;
  private previewTransport: HubTransport | undefined;
  private previewSeq: number = 0;
  private previewStartedAt: number = 0;

  bind(model: ClientModel, detachedRow?: ResourceRow, detachedScope: string = ''): void {
    const row = detachedRow || (detachedScope ? new ResourceRow() : model.selected);
    const cwd = row.path || Wire.text(row.data(), 'cwd');
    const machine = row.machine || Wire.text(row.data(), 'machine_id');
    const session = row.session || row.id;
    const scope = model.scope(), target = model.target(row), generation = model.connectionGeneration();
    const key = JSON.stringify([scope, row.key(), target, generation, cwd, machine, session]);
    if (this.model === model && this.detachedScope === detachedScope &&
      key === JSON.stringify([this.ownerScope, this.ownerRowKey, this.ownerTarget, this.ownerGeneration, this.cwd, this.machineId, this.sessionId])) return;
    const previousOwner = this.terminalInputOwner();
    const previousCwd = this.cwd;
    this.hide();
    this.revision++;
    this.model = model;
    this.detachedScope = detachedScope;
    this.detachedRow = detachedScope ? row.copy() : undefined;
    this.ownerScope = scope;
    this.ownerRowKey = row.key();
    this.ownerTarget = target;
    this.ownerGeneration = generation;
    this.ownerFeatures = model.features.slice();
    this.machineId = machine;
    this.sessionId = session;
    if (previousOwner && (previousOwner !== this.terminalInputOwner() || previousCwd !== cwd)) {
      this.selectionRevision++;
      this.folderRevision++;
    } else if (previousOwner && this.currentPath && this.currentPath !== cwd) {
      this.folderRevision++;
    }
    const manager = row.manager || model.profile.manager;
    this.fileTransfer.bind(model, machine, manager, this.detachedRow);
    this.cwd = cwd;
    this.currentPath = cwd; this.folderBack = []; this.folderForward = []; this.resetFileFind();
    this.entries = [];
    this.fileBusy = false; this.fileReadBusy = false;
    this.gitPrKey=''; this.gitPrEpoch++; this.gitPrAnswer={}; this.gitPrError=''; this.gitPrBusy=false;
    this.gitStashEpoch++; this.gitStashError=''; this.gitStashBusy=false; this.fileGitEpoch++; this.fileGitMarks=new Map<string,string>();
    this.gitStatus = {}; this.gitFirst = ''; this.gitSkip = 0; this.gitCommits = []; this.gitMoreCommits = false;
    this.gitHistoryError = ''; this.gitHistoryBusy = false; this.gitHistoryEpoch++; this.closeGitShow(); this.closeGitDiff();
    this.gitFiles = [];
    this.gitBusy = false; this.gitDiffBusy = false;
    this.gitBranches = [];
    this.gitStashes = [];
    this.gitWriteBusy = false; this.gitWriteState = 'idle'; this.gitWriteError = ''; this.gitPullState = '';
    this.fileWriteBusy = false; this.fileWriteState = 'idle'; this.fileWriteError = ''; this.fileConflictName = ''; this.trashUndo = [];
    this.selectedFileRevision = ''; this.selectedFileMtime = ''; this.selectedFileSha256 = '';
    this.fileOperation = undefined; this.lastZipResult = undefined;
    this.fileError = '';
    this.gitError = '';
    this.previewServers = []; this.previewError = ''; this.previewState = 'idle'; this.previewFrame = undefined;
    this.previewMessage = ''; this.previewPort = 0; this.previewPath = '/'; this.previewName = '';
    this.previewExternalUrl = '';
    this.terminalText = '';
    this.terminalRenderPause.reset();
    this.terminalError = '';
    this.terminalControlState = 'off';
    this.terminalControlRequested = false;
    this.terminalEpoch = '';
    this.terminalSeq = 0;
    this.terminalCols = 80; this.terminalRows = 24;
    this.resetTerminalGrid(80, 24);
  }

  private accessRow(): ResourceRow | undefined {
    const model = this.model, row = this.detachedRow;
    if (!model || !row) return model?.selected;
    // Fail closed if the detached session is no longer present in the live session roster.
    return model.sessions.find((candidate: ResourceRow): boolean => candidate.id === row.id &&
      candidate.machine === row.machine && (candidate.session || candidate.id) === this.sessionId &&
      (!candidate.group || candidate.group === model.profile.id) &&
      (!candidate.manager || candidate.manager === model.profile.manager));
  }

  private current(): boolean {
    const model = this.model;
    if (!model || !this.machineId || !this.sessionId || !this.cwd) return false;
    const row = this.detachedRow ? this.accessRow() : model.selected;
    if (!row) return false;
    if (this.detachedRow && (this.detachedScope !== model.scope() || row.kind !== 'session' ||
      (!!row.manager && row.manager !== model.profile.manager) || (!!row.group && row.group !== model.profile.id))) return false;
    return model.owns(this.ownerGeneration, this.ownerScope) && model.target(row) === this.ownerTarget && row.key() === this.ownerRowKey &&
      this.machineId === (row.machine || Wire.text(row.data(), 'machine_id')) && this.sessionId === (row.session || row.id);
  }

  private activeRevision(revision: number, target: string, tab: number): boolean {
    return revision === this.revision && target === this.ownerTarget && this.current() && this.visible && this.tab === tab;
  }

  private sameOwner(target: string, generation: number): boolean {
    return target === this.ownerTarget && generation === this.ownerGeneration && this.current();
  }

  currentTarget(): string { return this.ownerTarget; }
  // A reconnect preserves an unsent draft. A stable resource id can still point at a new terminal.
  terminalInputOwner(): string {
    return JSON.stringify([this.ownerScope, this.ownerRowKey, this.ownerTarget, this.machineId, this.sessionId]);
  }
  currentRevision(): number { return this.revision; }
  isCurrent(): boolean { return this.current(); }
  currentMachineId(): string { return this.machineId; }
  boundRow(): ResourceRow | undefined { return this.accessRow(); }

  private feature(name: string): boolean {
    return this.ownerFeatures.includes(name) && (this.model?.features.includes(name) === true);
  }

  private machineTrustedOnline(): boolean {
    const model = this.model;
    if (!model || !this.current()) return false;
    const manager = (this.detachedRow || model.selected).manager || model.profile.manager;
    return transferMachineTrustedOnline(model, this.machineId, manager);
  }

  canSendFile(entry: WorkspaceEntry): boolean {
    return this.current() && this.visible && this.tab === 0 && this.model?.features.includes('file_transfer') === true &&
      !entry.directory && !entry.symlink && !!entry.path && !!entry.name && this.machineTrustedOnline();
  }

  async openFileTransfer(entry: WorkspaceEntry): Promise<void> {
    if (!this.canSendFile(entry)) throw new Error('transfer_unavailable');
    await this.fileTransfer.openSource(entry.path, entry.name, this.cwd);
  }

  private sessionWritable(): boolean {
    const model = this.model;
    const row = this.accessRow();
    const data = row?.data();
    if (!data) return false;
    const sourceKind = Wire.text(data, 'source_kind');
    const capabilities = Wire.object(data, 'capabilities');
    if (model?.demo || Wire.bool(data, 'read_only', Wire.bool(data, 'readonly')) || Wire.text(data, 'read_only_reason') ||
      (sourceKind !== '' && Wire.has(capabilities, 'send') && !Wire.bool(capabilities, 'send')) ||
      ['identity_conflict', 'codex_history'].includes(sourceKind) ||
      (row?.manager && model?.profile.manager && row.manager !== model.profile.manager)) return false;
    return true;
  }

  canUploadFiles(): boolean {
    return this.current() && this.visible && this.tab === 0 && this.feature('upload_dir') &&
      this.machineTrustedOnline() && this.sessionWritable() && !this.hasPendingUpload();
  }

  private canDispatchFileEdit(): boolean {
    return this.current() && this.visible && this.tab === 0 && !!this.accessRow() && (this.model?.demo === true ||
      this.feature('file_edit') && this.machineTrustedOnline() && this.sessionWritable());
  }

  canEditFiles(): boolean {
    return this.canDispatchFileEdit() && !this.fileWriteBusy && !this.hasPendingFilesEdit();
  }

  private canDispatchTextWrite(): boolean {
    return this.current() && this.visible && (this.tab === 0 || this.fileSheetOpen) && !!this.accessRow() &&
      (this.model?.demo === true || this.feature('file_write') && this.machineTrustedOnline() && this.sessionWritable());
  }

  canWriteTextFiles(): boolean {
    return this.canDispatchTextWrite() && !this.fileWriteBusy && !this.hasPendingFilesEdit();
  }

  private canDispatchChmod(): boolean {
    if (!this.current() || !this.visible || !this.model?.connected) return false;
    const data = this.accessRow()?.data();
    if (!data) return false;
    if (Wire.bool(data, 'read_only', Wire.bool(data, 'readonly')) || Wire.text(data, 'read_only_reason')) return false;
    if (this.model.demo) return true;
    const features = this.model.features;
    return this.sessionWritable() && this.machineTrustedOnline() && (features.length === 0 || this.feature('file_chmod'));
  }

  canChmodFiles(): boolean {
    return this.canDispatchChmod() && !this.hasPendingFilesEdit();
  }

  canMkdirFiles(): boolean {
    return this.current() && this.visible && this.tab === 0 &&
      (this.model?.demo === true || (this.feature('file_mkdir') || this.feature('file_write') || this.feature('file_edit')) &&
        this.machineTrustedOnline() && this.sessionWritable()) && !this.fileWriteBusy && !this.hasPendingFilesEdit();
  }

  canCopyFiles(): boolean {
    return this.current() && this.visible && this.tab === 0 &&
      (this.model?.demo === true || (this.feature('file_copy') || this.feature('file_write') || this.feature('file_edit')) &&
        this.machineTrustedOnline() && this.sessionWritable()) && !this.fileWriteBusy && !this.hasPendingFilesEdit();
  }

  canZipFiles(): boolean {
    return this.current() && this.visible && this.tab === 0 &&
      (this.model?.demo === true || this.connectionReady && this.model?.connected === true &&
        this.feature('file_zip') && this.machineTrustedOnline() && !this.hasPending(this.requestPath('/files/zip'))) &&
      !this.fileOperationBusy;
  }

  canPreviewArchives(): boolean {
    return this.current() && (this.model?.demo === true || this.feature(FILE_ARCHIVE_FEATURE));
  }

  isSelectedFileArchive(): boolean {
    return !!this.selectedFile && isArchiveFile(this.selectedFileName || this.selectedFile);
  }

  fileEditEligibility(): FileEditEligibility {
    return checkFileEditEligibility(
      this.selectedFileIsText ? this.selectedFileText : undefined,
      this.selectedFileSize,
      this.fileReadBusy || this.fileTruncated || this.textPage?.readOnly === true,
      this.fileNext
    );
  }

  private writableGitTarget(): boolean {
    return this.current() && this.visible && this.tab===1 && this.machineTrustedOnline() && this.sessionWritable() &&
      Wire.bool(this.gitStatus,'is_repo') && !this.gitWriteBusy && !this.hasPendingGitWrite();
  }

  canWriteGit(): boolean { return this.writableGitTarget() && this.feature('git_write'); }

  canPullGit(): boolean {
    return this.writableGitTarget() && !this.gitHistoryBusy && !!Wire.text(this.gitStatus,'branch') &&
      !!Wire.text(this.gitStatus,'upstream') && !Wire.bool(this.gitStatus,'gone');
  }

  hasGitPullIssue(): boolean {
    return this.gitPullState==='failed' || this.gitPullState==='pending' || this.gitPullState==='unknown';
  }

  canUsePreview(): boolean {
    return this.current() && this.visible && this.tab === 4 && this.connectionReady && this.model?.connected === true &&
      this.feature('preview') && this.machineTrustedOnline();
  }

  canStartPreview(): boolean {
    return this.canUsePreview() && this.sessionWritable() && !this.hasPending(this.requestPath('/preview/start'));
  }

  private hasPending(path: string): boolean {
    const records = this.model?.repo().mutations?.blocked() || [];
    return records.some((record) => record.path === path && record.method === 'POST');
  }

  private screenKeysPath(): string {
    return '/api/v1/sessions/' + segment(this.machineId) + '/' + segment(this.sessionId) + '/keys';
  }

  private hasPendingFilesEdit(): boolean {
    const prefix = this.requestPath('/files/');
    const records = this.model?.repo().mutations?.blocked() || [];
    return records.some((record) => ['POST', 'PUT'].includes(record.method) && record.path.startsWith(prefix));
  }

  private hasPendingUpload(): boolean {
    const prefix = this.requestPath('/files?');
    const records = this.model?.repo().mutations?.blocked() || [];
    return records.some((record) => record.method === 'POST' && record.path.startsWith(prefix));
  }

  private hasPendingGitWrite(): boolean {
    const prefix = this.requestPath('/git/');
    const records = this.model?.repo().mutations?.blocked() || [];
    return records.some((record) => record.method === 'POST' && record.path.startsWith(prefix));
  }

  private async request(path: string, method: string = 'GET', body: Record<string, Object> = {},
    extraAdmission?: () => boolean, acknowledged?: (value:Record<string,Object>) => boolean): Promise<Record<string, Object>> {
    if (!this.current()) throw new Error('scope_changed');
    const model = this.model;
    if (!model || !model.connected || !this.connectionReady) throw new Error('offline');
    const revision = this.revision, target = this.ownerTarget, tab = this.tab;
    const admit = (): boolean => revision === this.revision && target === this.ownerTarget && tab === this.tab &&
      this.visible && this.connectionReady && this.current() && model.connected && (!extraAdmission || extraAdmission());
    return model.repo().call(path,method,body,'',admit,false,acknowledged);
  }

  private requestPath(suffix: string): string { return '/api/v1/machines/' + segment(this.machineId) + suffix; }

  show(): void {
    this.visible = true;
    this.connectionReady = this.model?.connected === true;
    this.ownerFeatures = this.model?.features.slice() || [];
    if (!this.current()) return;
    this.fileTransfer.show().catch(() => {});
    this.activateTab(this.tab);
  }

  selectTab(value: number): void {
    // Restored links to the former terminal snapshot tab now open the unified terminal.
    const next = value === 3 ? 2 : Math.max(0, Math.min(4, value));
    if (next === this.tab && this.visible) return;
    if (next !== this.tab) {
      this.revision++;
      this.retireFileOperations();
      this.gitStashEpoch++; this.gitStashBusy=false; this.gitPrEpoch++; if (this.gitPrBusy) this.gitPrKey=''; this.gitPrBusy=false;
      this.fileListEpoch++; if (this.findBusy) this.resetFileFind();
      this.gitStatusEpoch++; this.gitHistoryEpoch++; this.gitHistoryBusy=false; this.closeGitShow(); this.closeGitDiff();
      this.fileBusy = false; this.fileReadBusy = false; this.gitBusy = false; this.gitDiffBusy = false;
      this.fileWriteBusy = false; this.gitWriteBusy = false;
    }
    if (this.tab === 2 && next !== 2) this.releaseTerminal(true);
    if (this.tab === 4 && next !== 4) this.closePreview();
    this.tab = next;
    if (this.visible) this.activateTab(next);
  }

  private activateTab(value: number): void {
    if (!this.current()) return;
    if (value === 0) {
      this.releaseTerminal(true);
      this.closePreview();
      this.sendFsWatch([this.currentPath || this.cwd], false);
      this.loadFiles();
      this.loadFileGitMarks();
    } else if (value === 1) {
      this.releaseTerminal(true);
      this.closePreview();
      this.sendFsWatch([], true);
      this.loadGit();
    } else if (value === 2) {
      this.closePreview();
      this.sendFsWatch([], false);
      this.startTerminal(false);
    } else {
      this.releaseTerminal(true); this.sendFsWatch([], false);
      this.loadPreviewServers();
    }
  }

  private resetFileFind():void {
    this.findEpoch++; this.findNames=[]; this.findRoot=''; this.findBusy=false; this.findTruncated=false; this.findError='';
  }

  private async browse(path:string):Promise<void> {
    if (path !== this.currentPath) {
      // A listing can canonicalize the displayed path. Only navigation changes the destination.
      this.folderRevision++;
      this.retireFileOperations();
      this.entries=[]; this.hasMoreEntries=false; this.fileError=''; this.resetFileFind(); this.sendFsWatch([],false);
    }
    this.currentPath=path;
    await this.loadFiles();
  }

  async openPath(path: string): Promise<void> {
    const value=path.trim();
    if (!value || !this.current() || !this.visible || this.tab !== 0) return;
    if (value !== this.currentPath) {
      this.folderBack=this.folderBack.concat([this.currentPath]).slice(-50); this.folderForward=[];
    }
    await this.browse(value);
  }

  async historyFolder(forward:boolean):Promise<void> {
    if (!this.current() || !this.visible || this.tab !== 0) return;
    const stack=forward ? this.folderForward : this.folderBack;
    if (!stack.length) return;
    const next=stack[stack.length-1];
    if (forward) { this.folderForward=stack.slice(0,-1); this.folderBack=this.folderBack.concat([this.currentPath]).slice(-50); }
    else { this.folderBack=stack.slice(0,-1); this.folderForward=this.folderForward.concat([this.currentPath]).slice(-50); }
    await this.browse(next);
  }

  crumbs(): FolderCrumb[] {
    const machine=this.model?.machines.find((row:ResourceRow) => row.id === this.machineId);
    return folderCrumbs(this.currentPath,machine ? Wire.text(machine.data(),'home') : '',this.cwd);
  }

  fileGitMark(entry:WorkspaceEntry):string {
    return this.fileGitMarks.get(entry.path.replace(/\\/g,'/')) || '';
  }

  async loadFileGitMarks():Promise<void> {
    if (!this.current() || !this.visible || this.tab!==0 || !this.connectionReady) return;
    const rev=this.revision, target=this.ownerTarget, epoch=++this.fileGitEpoch;
    const live=():boolean => epoch===this.fileGitEpoch && this.activeRevision(rev,target,0);
    try {
      const state=await this.request(this.requestPath('/git/status?cwd='+segment(this.cwd)));
      if (!live()) return;
      const marks=new Map<string,string>(), root=Wire.text(state,'root').replace(/\\/g,'/').replace(/\/+$/,'');
      if (root && Wire.bool(state,'is_repo')) {
        for (const item of Wire.rows(state,'files')) {
          const file=this.gitFile(item);
          const components=file.path.replace(/\\/g,'/').split('/').filter((name:string) => !!name);
          let current=root;
          for (const name of components) {
            current+='/'+name;
            if (!marks.has(current)) marks.set(current,file.mark);
          }
        }
      }
      this.fileGitMarks=marks;
    } catch (_) {
      if (live()) this.fileGitMarks=new Map<string,string>();
    }
  }

  async loadFileIndex(force:boolean=false):Promise<void> {
    if (!this.current() || !this.visible || this.tab !== 0) return;
    const path=this.currentPath || this.cwd, revision=this.revision;
    if (!force && this.findRoot===path) return;
    const epoch=++this.findEpoch; this.findRoot=path; this.findNames=[]; this.findTruncated=false; this.findBusy=true; this.findError='';
    const live=():boolean => epoch===this.findEpoch && this.activeRevision(revision,this.ownerTarget,0) && path===this.currentPath;
    try {
      const reply=await this.request(this.requestPath('/fs/find?cwd='+segment(path)));
      if (!live()) return;
      if (!Array.isArray(reply['files'])) throw new Error('session_find_unavailable');
      this.findNames=Wire.strings(reply,'files'); this.findTruncated=Wire.bool(reply,'truncated');
    } catch (error) { if (live()) this.findError=this.message(error as Error); }
    finally { if (epoch===this.findEpoch) this.findBusy=false; }
  }

  hide(): void {
    this.visible = false;
    this.revision++;
    this.fileTransfer.hide();
    this.resetBusyState();
    if (this.fsRefreshTimer !== -1) clearTimeout(this.fsRefreshTimer);
    this.fsRefreshTimer = -1;
    this.sendFsWatch([], false, true);
    this.releaseTerminal(true);
    this.closePreview();
    this.connectionReady = false;
  }

  onConnected(): void {
    if (!this.visible) return;
    if (!this.current()) { const model = this.model; if (model) { this.bind(model, this.detachedRow, this.detachedScope); this.show(); } return; }
    const socket = this.workspaceSocket();
    const fileSocketChanged = this.connectionReady && !!socket && (this.tab === 0 || this.tab === 1) && this.fileSocket !== socket;
    const terminalSocketChanged = this.connectionReady && !!socket && this.tab === 2 && this.terminalSocket !== socket;
    if (this.connectionReady && !fileSocketChanged && !terminalSocketChanged) {
      this.fileTransfer.onConnected();
      return;
    }
    this.connectionReady = true;
    this.ownerFeatures = this.model?.features.slice() || [];
    this.fileTransfer.onConnected();
    if (terminalSocketChanged) {
      this.releaseTerminal(false);
    }
    if (fileSocketChanged) {
      this.dropFileWatch();
    }
    if (this.tab === 2) {
      this.sendFsWatch([], false);
      this.startTerminal(!terminalSocketChanged && this.terminalEpoch.length > 0);
    } else this.activateTab(this.tab);
  }

  onDisconnected(): void {
    this.revision++;
    this.fileTransfer.onDisconnected();
    this.resetBusyState();
    this.connectionReady = false;
    this.dropFileWatch();
    this.terminalSubscribed = false;
    this.fsWatchPath = '';
    this.fsWatchGit = false;
    if (this.fsRefreshTimer !== -1) clearTimeout(this.fsRefreshTimer);
    this.fsRefreshTimer = -1;
    this.releaseTerminal(false);
    this.closePreview();
  }

  onBinary(_payload: ArrayBuffer): void {
    // The hub protocol sends terminal VT frames as base64 in `terminal` envelopes. File bytes use HTTP.
  }

  onEvent(raw: string | Record<string, Object>): void {
    if (!this.visible || !this.current()) return;
    let event: Record<string, Object>;
    try { event = typeof raw === 'string' ? Wire.parse(raw) : raw; } catch (_) { return; }
    const type = Wire.text(event, 'type');
    if (type === 'terminal' || type === 'terminal_control' || type === 'terminal.end') {
      if (!this.terminalSubscribed || this.terminalTextMode) return;
      if (Wire.text(event, 'machine_id') !== this.machineId || Wire.text(event, 'session_id') !== this.sessionId || this.tab !== 2) return;
      const socket = this.workspaceSocket();
      if (!socket || this.terminalSocket !== socket) return;
      const channel = WorkspaceSubscriptions.forSocket(socket);
      if (type === 'terminal.end') {
        const reason = Wire.text(event, 'reason');
        if (reason === 'taken_back' || reason === 'taken') {
          channel?.clearControl(this, this.machineId, this.sessionId);
          this.retireTerminalInput();
          this.terminalTakenBack = true;
          this.terminalControlState = 'off';
          this.terminalControlRequested = false;
          this.terminalFitted = false;
          this.terminalFitCols = 0;
          this.terminalFitRows = 0;
          this.terminalError = Wire.text(event, 'error') || 'terminal_taken_back';
        }
        return;
      }
      if (type === 'terminal_control') {
        if (channel && !channel.canControl(this, this.machineId, this.sessionId)) return;
        const nextState = Wire.text(event, 'state', 'off');
        if (nextState !== this.terminalControlState) this.retireTerminalInput();
        if (nextState === 'fitted') {
          if (this.terminalControlRequested) {
            this.terminalControlState = 'fitted';
            this.terminalFitted = true;
            this.terminalFittable = true;
            this.terminalTakenBack = false;
            this.terminalFitCols = Wire.number(event, 'cols', this.terminalCols);
            this.terminalFitRows = Wire.number(event, 'rows', this.terminalRows);
            this.terminalError = '';
            this.pollTerminal();
          } else {
            this.terminalControlState = 'off';
            this.terminalFitted = false;
            this.sendTerminalSubscribe(false, false);
          }
          return;
        }
        if (nextState === 'active') {
          this.terminalControlState = 'active';
          this.terminalFitted = false;
          this.terminalTakenBack = false;
          this.terminalError = '';
          return;
        }
        if (nextState === 'taken' || nextState === 'taken_back') {
          channel?.clearControl(this, this.machineId, this.sessionId);
          this.terminalControlState = nextState;
          this.terminalControlRequested = false;
          this.terminalFitted = false;
          this.terminalFitCols = 0;
          this.terminalFitRows = 0;
          this.terminalTakenBack = true;
          this.terminalError = Wire.text(event, 'error') || 'terminal_taken_back';
          return;
        }
        this.terminalControlState = nextState;
        this.terminalFitted = false;
        return;
      }
      this.receiveTerminal(event);
      return;
    }
    if (type === 'fs_changed' && Wire.text(event, 'machine_id') === this.machineId && Wire.text(event, 'cwd') === this.cwd) {
      const dirs = Wire.strings(event, 'dirs');
      const gitChanged = Wire.bool(event, 'git');
      if ((this.tab === 0 && dirs.includes(this.currentPath)) || (this.tab === 1 && gitChanged)) this.scheduleFsRefresh();
    }
  }

  private workspaceSocket(): HubTransport | undefined {
    const owner = this.model;
    if (!owner?.connected || !this.connectionReady || !owner.owns(this.ownerGeneration, this.ownerScope)) return undefined;
    // A route change may retire the repository before lifecycle listeners run.
    try { return owner.repo().transport; } catch (_) { return undefined; }
  }

  private dropFileWatch(): void {
    if (this.fileSocket) WorkspaceSubscriptions.forSocket(this.fileSocket).watch(this, this.machineId, this.cwd, [], false);
    this.fileSocket = undefined;
    this.fsWatchPath = ''; this.fsWatchGit = false;
  }

  private sendFsWatch(paths: string[], git: boolean, releaseStale: boolean = false): void {
    const socket = this.workspaceSocket();
    if (!socket) {
      this.dropFileWatch();
      return;
    }
    if (!releaseStale && !this.current()) return;
    if (this.fileSocket && this.fileSocket !== socket) this.dropFileWatch();
    const samePaths = paths.length === 1 && this.fsWatchPath === paths[0];
    if ((git === this.fsWatchGit && (paths.length === 0 ? this.fsWatchPath === '' : samePaths))) return;
    const watch = WorkspaceSubscriptions.forSocket(socket).watch(this, this.machineId, this.cwd, paths, git);
    this.fileSocket = paths.length || git ? socket : undefined;
    this.fsWatchPath = paths.length === 1 ? paths[0] : '';
    this.fsWatchGit = git;
    if (!watch) return;
    const body = Wire.payload(['type', 'machine_id', 'cwd', 'paths', 'git'], ['fs_watch', this.machineId, this.cwd, watch.paths as Object, watch.git]);
    try { socket.send(JSON.stringify(body)); }
    catch (error) { this.dropFileWatch(); if (this.visible) this.fileError = this.message(error as Error); }
  }

  private scheduleFsRefresh(): void {
    if (this.fsRefreshTimer !== -1) clearTimeout(this.fsRefreshTimer);
    this.fsRefreshTimer = setTimeout(() => {
      this.fsRefreshTimer = -1;
      if (!this.visible || !this.current()) return;
      if (this.tab === 0) this.loadFiles();
      if (this.tab === 1) this.loadGit();
    }, 200);
  }

  async loadFiles(): Promise<void> {
    if (!this.current() || !this.visible || this.tab !== 0) return;
    const revision = this.revision, path = this.currentPath || this.cwd, epoch = ++this.fileListEpoch;
    this.fileBusy = true;
    this.fileError = '';
    try {
      const result = await this.request(this.requestPath('/fs?' + query(['path=' + segment(path), 'cwd=' + segment(this.cwd)])));
      if (epoch !== this.fileListEpoch || revision !== this.revision || !this.current() || (this.currentPath || this.cwd) !== path) return;
      const serverPath = Wire.text(result, 'path', path);
      this.currentPath = serverPath;
      this.hasMoreEntries = Wire.bool(result, 'truncated');
      this.entries = Wire.rows(result, 'entries').map((item: Record<string, Object>) => {
        const row = new WorkspaceEntry();
        row.name = Wire.text(item, 'name'); row.path = this.joinPath(serverPath, row.name);
        row.directory = Wire.bool(item, 'dir'); row.symlink = Wire.bool(item, 'symlink');
        row.linkTarget = Wire.text(item,'link_target'); row.linkBroken = Wire.bool(item,'link_broken');
        row.size = Wire.number(item, 'size'); row.mtime = Wire.text(item, 'mtime'); row.ignored = Wire.bool(item, 'ignored');
        return row;
      });
      this.sendFsWatch([serverPath], false);
    } catch (error) {
      if (epoch === this.fileListEpoch && revision === this.revision && this.current() && (this.currentPath || this.cwd) === path)
        this.fileError = this.message(error as Error);
    } finally {
      if (epoch === this.fileListEpoch && revision === this.revision) this.fileBusy = false;
    }
  }

  private joinPath(parent: string, name: string): string {
    if (parent.endsWith('/')) return parent + name;
    return joinedFilePath(parent,name);
  }

  async openEntry(entry: WorkspaceEntry): Promise<void> {
    if (entry.directory) await this.openPath(entry.path);
    else await this.openFile(entry.path,entry.name);
  }

  openParent(): void {
    const parent=parentFolder(this.currentPath);
    if (parent) this.openPath(parent);
  }

  fileSelectionRevision(): number { return this.selectionRevision; }
  folderSelectionRevision(): number { return this.folderRevision; }

  private changeFileSelection(): void {
    this.selectionRevision++;
    if (this.pickerForSelection) {
      this.filePicker.invalidate();
      this.pickerForSelection = false;
    }
  }

  async openFile(path: string, name: string): Promise<void> {
    if (!this.current() || !this.visible) return;
    this.changeFileSelection();
    const revision = this.revision, selected = path;
    this.fileError = '';
    this.selectedFile = path;
    this.selectedFileName = name;
    this.selectedFileSize = 0; this.selectedFileMime = '';
    this.selectedFileText = ''; this.selectedFileIsText = false;
    this.selectedFileRevision = ''; this.selectedFileMtime = ''; this.selectedFileSha256 = '';
    this.selectedFileBase64 = ''; this.selectedFileBytes = undefined; this.selectedFileBytesBusy = false;
    this.fileOffset = 0; this.fileNext = 0; this.fileHasMore = false;
    this.textPage = undefined; this.fileTruncated = false;
    this.fileSheetOpen = true;
    if (isArchiveFile(name || path)) {
      this.fileReadEpoch++;
      this.fileReadBusy = false;
      return;
    }
    await this.readFilePage(selected, 0, revision, false);
  }

  private async readFilePage(path: string, offset: number, revision: number, append: boolean): Promise<boolean> {
    const epoch = ++this.fileReadEpoch;
    this.fileReadBusy = true;
    try {
      const result = await this.request(this.requestPath('/file?' + query([
        'path=' + segment(path), 'cwd=' + segment(this.cwd), 'offset=' + String(offset),
        'stream=' + (this.model?.features.includes('file_stream') ? '1' : '')
      ])));
      if (epoch !== this.fileReadEpoch || revision !== this.revision || !this.current() || !this.fileSheetOpen || this.selectedFile !== path) return false;
      // Go omits the empty text string, as it does for binary and directory responses.
      const emptyText = !append && result['text'] === undefined && result['size'] === 0 &&
        !Wire.bool(result, 'is_dir') && !Wire.bool(result, 'stream') && !Wire.has(result, 'data') &&
        !Wire.bool(result, 'truncated') && Wire.text(result, 'mime').startsWith('text/');
      const textValue = emptyText ? '' : result['text'];
      if (append && (typeof textValue !== 'string' || !this.textPage ||
        this.textPage.revision !== this.selectedFileRevision || this.textPage.size !== this.selectedFileSize)) {
        throw new Error('file_changed');
      }
      const page = typeof textValue === 'string' ?
        new TextFilePage(result, textValue, path, offset, append ? this.textPage : undefined) : undefined;
      this.textPage = page;
      this.selectedFileName = Wire.text(result, 'name', this.selectedFileName);
      this.selectedFileSize = page ? page.size : Wire.number(result, 'size');
      this.selectedFileMime = Wire.text(result, 'mime');
      this.selectedFileRevision = Wire.text(result, 'revision');
      this.selectedFileMtime = Wire.text(result, 'mtime');
      this.selectedFileIsText = typeof textValue === 'string';
      this.selectedFileText = typeof textValue === 'string' ? (append ? this.selectedFileText + textValue : textValue) : '';
      this.selectedFileSha256 = page?.digest || '';
      if (page && !page.next && !page.readOnly && !page.digest && page.size <= FILE_EDIT_MAX_BYTES) {
        this.selectedFileSha256 = sha256HexUtf8(this.selectedFileText);
      }
      this.fileOffset = offset;
      this.fileNext = page?.next || 0;
      this.fileHasMore = this.fileNext > 0;
      this.fileTruncated = this.fileHasMore || Wire.bool(result, 'truncated');
      this.fileError = '';
      const dataValue = result['data'];
      if (!this.selectedFileIsText && typeof dataValue === 'string' && dataValue.length > 0) {
        this.selectedFileBase64 = dataValue as string;
        const decoded = decodeBase64ToBytes(this.selectedFileBase64);
        if (decoded.byteLength > 0) {
          this.selectedFileBytes = decoded.buffer.slice(decoded.byteOffset, decoded.byteOffset + decoded.byteLength) as ArrayBuffer;
        }
      }
      if (!this.selectedFileIsText && !this.selectedFileBytes && needsBinaryPreviewBytes(this.selectedFileName, this.selectedFileMime)) {
        void this.loadSelectedFileBytes(path, epoch, revision);
      }
      return true;
    } catch (error) {
      if (epoch === this.fileReadEpoch && revision === this.revision && this.current() &&
        this.fileSheetOpen && this.selectedFile === path) {
        this.fileError = this.message(error as Error);
        if (this.fileError === 'file_changed') {
          this.fileTruncated = true;
          this.fileNext = 0;
          this.fileHasMore = false;
        } else if (append && this.fileNext === offset) {
          this.fileHasMore = true;
        }
      }
      return false;
    } finally {
      if (epoch === this.fileReadEpoch && revision === this.revision) this.fileReadBusy = false;
    }
  }

  private async loadSelectedFileBytes(path: string, epoch: number, revision: number): Promise<void> {
    this.selectedFileBytesBusy = true;
    try {
      const bytes = await this.fetchFileBytesForPath(path);
      if (epoch !== this.fileReadEpoch || revision !== this.revision || !this.current() || !this.fileSheetOpen || this.selectedFile !== path) return;
      if (bytes && bytes.byteLength > 0) {
        this.selectedFileBytes = bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength) as ArrayBuffer;
      }
    } catch (_) {
      // Leave bytes undefined so binary fallback or error state displays cleanly.
    } finally {
      if (epoch === this.fileReadEpoch && revision === this.revision) this.selectedFileBytesBusy = false;
    }
  }

  async fetchFileBytesForPath(path: string): Promise<Uint8Array | undefined> {
    if (!this.current() || !path) return undefined;
    const target = this.ownerTarget, generation = this.ownerGeneration, model = this.model;
    if (!model) return undefined;
    if (model.demo) {
      const result = await this.request(this.requestPath('/file?' + query([
        'path=' + segment(path), 'cwd=' + segment(this.cwd)
      ])));
      if (!this.sameOwner(target, generation)) return undefined;
      if (typeof result['data'] === 'string' && (result['data'] as string).length > 0) {
        const decoded = decodeBase64ToBytes(result['data'] as string);
        return decoded.byteLength > 0 ? decoded : undefined;
      }
      if (typeof result['text'] === 'string') {
        return encodeUtf8String(result['text'] as string);
      }
      return undefined;
    }
    if (this.feature('file_download')) {
      const response = await model.repo().transport.requestBytes(this.requestPath('/file/download?' + query([
        'path=' + segment(path), 'cwd=' + segment(this.cwd)
      ])), 'GET');
      if (!this.sameOwner(target, generation) || response.data.byteLength > TRANSFER_LIMIT) return undefined;
      return new Uint8Array(response.data);
    }
    const result = await this.request(this.requestPath('/file?' + query([
      'path=' + segment(path), 'cwd=' + segment(this.cwd)
    ])));
    if (!this.sameOwner(target, generation)) return undefined;
    if (typeof result['data'] === 'string' && (result['data'] as string).length > 0) {
      const decoded = decodeBase64ToBytes(result['data'] as string);
      return decoded.byteLength > 0 ? decoded : undefined;
    }
    if (typeof result['text'] === 'string') {
      return encodeUtf8String(result['text'] as string);
    }
    return undefined;
  }

  loadMoreText(): void {
    if (!this.fileSheetOpen || this.fileReadBusy || !this.selectedFile || !this.fileHasMore || this.fileNext <= 0) return;
    const path = this.selectedFile, offset = this.fileNext, revision = this.revision;
    this.fileHasMore = false;
    void this.readFilePage(path, offset, revision, true);
  }

  closeFile(): void {
    this.changeFileSelection();
    this.fileSheetOpen = false; this.fileReadEpoch++; this.fileReadBusy = false;
    this.selectedFileBase64 = ''; this.selectedFileBytes = undefined; this.selectedFileBytesBusy = false;
  }

  async uploadFile(name: string, bytes: ArrayBuffer, ticket?: OperationTicket): Promise<void> {
    if (!this.canUploadFiles()) throw new Error('write_unavailable');
    if (bytes.byteLength <= 0 || bytes.byteLength > TRANSFER_LIMIT) throw new Error('transfer_limit');
    const revision = this.revision, folder = this.folderRevision, path = this.currentPath || this.cwd;
    const url = this.requestPath('/files?' + query([
      'name=' + segment(name), 'dest=dir', 'dir=' + segment(path), 'cwd=' + segment(this.cwd)
    ]));
    const model = this.model;
    if (!model) throw new Error('offline');
    const target = this.ownerTarget;
    // The repository rechecks this after journaling its own pending upload.
    const admit = (): boolean => this.activeRevision(revision, target, 0) && folder === this.folderRevision &&
      this.connectionReady && model.connected && this.feature('upload_dir') && this.machineTrustedOnline() &&
      this.sessionWritable() && (!ticket || this.ownsFilePicker(ticket));
    if (!admit()) throw new Error('request_updated');
    await model.repo().upload(url, bytes, admit);
    if (!admit()) return;
    await this.loadFiles();
  }

  async renameFile(path: string, name: string): Promise<boolean> {
    const nextName = name.trim();
    if (!nextName || nextName === '.' || nextName === '..' || /[\/\u0000]/.test(nextName)) throw new Error('invalid_name');
    if (!this.canEditFiles() || !path) throw new Error('write_unavailable');
    const revision = this.revision, target = this.ownerTarget, generation = this.ownerGeneration, url = this.requestPath('/files/rename');
    const admit = (): boolean => this.canDispatchFileEdit();
    this.fileWriteBusy = true; this.fileWriteState = 'busy'; this.fileWriteError = '';
    try {
      await this.request(url, 'POST', Wire.payload(['path', 'cwd', 'name'], [path, this.cwd, nextName]), admit);
      if (this.sameOwner(target, generation) && !!this.accessRow()) { this.fileWriteState = 'acknowledged'; this.fileWriteError = ''; }
      this.loadFiles().catch(() => {});
      return true;
    } catch (error) {
      if (this.sameOwner(target, generation)) {
        const failure = error as HttpFailure;
        this.fileWriteState = failure instanceof HttpFailure && failure.resultUnknown ? (failure.resultPending ? 'pending' : 'unknown') : 'failed';
        this.fileWriteError = this.message(error as Error);
      }
      return false;
    } finally { if (revision === this.revision) this.fileWriteBusy = false; }
  }

  async moveFiles(paths: string[], directory: string, conflict: string = ''): Promise<boolean> {
    const target = directory.trim();
    if (!this.canEditFiles() || !paths.length || !target) throw new Error('write_unavailable');
    if (conflict && !['keep', 'replace'].includes(conflict)) throw new Error('invalid_conflict');
    const revision = this.revision, targetSnapshot = this.ownerTarget, generation = this.ownerGeneration, url = this.requestPath('/files/move');
    const admit = (): boolean => this.canDispatchFileEdit();
    const fields = ['paths', 'cwd', 'dir'];
    const values: Object[] = [paths as Object, this.cwd, target];
    if (conflict) { fields.push('conflict'); values.push(conflict); }
    this.fileWriteBusy = true; this.fileWriteState = 'busy'; this.fileWriteError = ''; this.fileConflictName = '';
    try {
      await this.request(url, 'POST', Wire.payload(fields, values), admit);
      if (this.sameOwner(targetSnapshot, generation) && !!this.accessRow()) { this.fileWriteState = 'acknowledged'; this.fileWriteError = ''; }
      this.loadFiles().catch(() => {});
      return true;
    } catch (error) {
      if (this.sameOwner(targetSnapshot, generation)) {
        const failure = error as HttpFailure;
        if (failure instanceof HttpFailure && failure.status === 409 && failure.code === 'exists' && !conflict) {
          this.fileConflictName = paths[0].split('/').pop() || paths[0];
          this.fileWriteState = 'conflict';
        } else {
          this.fileWriteState = failure instanceof HttpFailure && failure.resultUnknown ? (failure.resultPending ? 'pending' : 'unknown') : 'failed';
          this.fileWriteError = this.message(error as Error);
        }
      }
      return false;
    } finally { if (revision === this.revision) this.fileWriteBusy = false; }
  }

  async trashFiles(paths: string[]): Promise<boolean> {
    if (!this.canEditFiles() || !paths.length) throw new Error('write_unavailable');
    const revision = this.revision, target = this.ownerTarget, generation = this.ownerGeneration, url = this.requestPath('/files/trash');
    const admit = (): boolean => this.canDispatchFileEdit();
    this.fileWriteBusy = true; this.fileWriteState = 'busy'; this.fileWriteError = ''; this.fileConflictName = '';
    try {
      const result = await this.request(url, 'POST', Wire.payload(['paths', 'cwd'], [paths as Object, this.cwd]), admit);
      if (this.sameOwner(target, generation) && !!this.accessRow()) {
        this.trashUndo = Wire.rows(result, 'trashed').map((item: Record<string, Object>) => {
          const row = new WorkspaceTrashItem(); row.path = Wire.text(item, 'path'); row.trashId = Wire.text(item, 'trash_id'); return row;
        });
        this.fileWriteState = 'acknowledged'; this.fileWriteError = '';
      }
      this.loadFiles().catch(() => {});
      return true;
    } catch (error) {
      if (this.sameOwner(target, generation)) {
        const failure = error as HttpFailure;
        this.fileWriteState = failure instanceof HttpFailure && failure.resultUnknown ? (failure.resultPending ? 'pending' : 'unknown') : 'failed';
        this.fileWriteError = this.message(error as Error);
      }
      return false;
    } finally { if (revision === this.revision) this.fileWriteBusy = false; }
  }

  async restoreTrash(): Promise<boolean> {
    const ids = this.trashUndo.map((item: WorkspaceTrashItem) => item.trashId).filter((value: string) => !!value);
    if (!this.canEditFiles() || !ids.length) return false;
    const revision = this.revision, target = this.ownerTarget, generation = this.ownerGeneration, url = this.requestPath('/files/restore');
    const admit = (): boolean => this.canDispatchFileEdit();
    this.fileWriteBusy = true; this.fileWriteState = 'busy'; this.fileWriteError = '';
    try {
      await this.request(url, 'POST', Wire.payload(['trash_ids'], [ids as Object]), admit);
      if (this.sameOwner(target, generation) && !!this.accessRow()) {
        this.trashUndo = []; this.fileWriteState = 'acknowledged'; this.fileWriteError = '';
      }
      this.loadFiles().catch(() => {});
      return true;
    } catch (error) {
      if (this.sameOwner(target, generation)) {
        const failure = error as HttpFailure;
        this.fileWriteState = failure instanceof HttpFailure && failure.resultUnknown ? (failure.resultPending ? 'pending' : 'unknown') : 'failed';
        this.fileWriteError = this.message(error as Error);
      }
      return false;
    } finally { if (revision === this.revision) this.fileWriteBusy = false; }
  }

  async downloadFile(): Promise<DownloadedWorkspaceFile> {
    if (!this.current() || !this.selectedFile) throw new Error('file_not_selected');
    if (!this.feature('file_download')) throw new Error('preview_unavailable');
    const path = this.selectedFile, revision = this.revision, selection = this.selectionRevision;
    const model = this.model;
    if (!model) throw new Error('offline');
    const result = await model.repo().transport.requestBytes(this.requestPath('/file/download?' + query([
      'path=' + segment(path), 'cwd=' + segment(this.cwd)
    ])), 'GET');
    if (revision !== this.revision || selection !== this.selectionRevision || !this.current() ||
      this.selectedFile !== path) throw new Error('scope_changed');
    if (result.data.byteLength > TRANSFER_LIMIT) throw new Error('transfer_limit');
    return { data: result.data, name: this.selectedFileName || path.split('/').pop() || 'download', contentType: result.contentType };
  }

  async loadArchiveListing(path: string): Promise<ArchiveListing> {
    if (!this.current() || !path) throw new Error('offline');
    if (this.model?.demo) return demoArchiveListing(path, this.selectedFileName);
    if (!this.machineId) throw new Error('offline');
    const target = this.ownerTarget, generation = this.ownerGeneration;
    const url = buildArchiveListPath(this.machineId, path, this.cwd);
    const result = await this.request(url);
    if (!this.sameOwner(target, generation)) throw new Error('scope_changed');
    return parseArchiveListResponse(result);
  }

  async downloadArchiveEntry(
    path: string,
    entryPath: string,
    revision: string,
    inline: boolean = false
  ): Promise<DownloadedWorkspaceFile> {
    if (!this.current() || !path || !entryPath) throw new Error('offline');
    if (this.model?.demo) return demoArchiveEntryData(entryPath);
    if (!this.machineId) throw new Error('offline');
    const model = this.model;
    if (!model) throw new Error('offline');
    const target = this.ownerTarget, generation = this.ownerGeneration;
    const url = buildArchiveEntryPath(this.machineId, path, entryPath, this.cwd, revision, inline);
    const result = await model.repo().transport.requestBytes(url, 'GET');
    if (!this.sameOwner(target, generation)) throw new Error('scope_changed');
    if (result.data.byteLength > TRANSFER_LIMIT) throw new Error('transfer_limit');
    return {
      data: result.data,
      name: entryPath.split('/').pop() || 'entry',
      contentType: result.contentType
    };
  }

  async statFileInfo(path: string): Promise<FileInfoData | undefined> {
    if (!this.current() || !path) throw new Error('offline');
    const target = this.ownerTarget, generation = this.ownerGeneration;
    const url = this.requestPath('/stat?' + query(['path=' + segment(path), 'cwd=' + segment(this.cwd), 'detail=1']));
    const result = await this.request(url);
    if (!this.sameOwner(target, generation)) throw new Error('scope_changed');
    return parseFileInfoResponse(result);
  }

  async chmodFile(path: string, mode: number): Promise<number> {
    if (!this.current() || !path || !this.canChmodFiles()) throw new Error('write_unavailable');
    const target = this.ownerTarget, generation = this.ownerGeneration;
    const cleanMode = mode & 0o777;
    const admit = (): boolean => this.sameOwner(target, generation) && this.canDispatchChmod();
    const result = await this.request(this.requestPath('/files/chmod'), 'POST', Wire.payload(['path', 'cwd', 'mode'], [path, this.cwd, cleanMode]), admit);
    if (!this.sameOwner(target, generation)) throw new Error('scope_changed');
    return Wire.number(result, 'mode', cleanMode);
  }

  async reloadSelectedFile(): Promise<boolean> {
    if (!this.current() || !this.selectedFile) return false;
    const path = this.selectedFile, revision = this.revision;
    this.fileError = '';
    this.fileSheetOpen = true;
    return this.readFilePage(path, 0, revision, false);
  }

  private errorDetailRecord(error: Error): Record<string, Object> {
    if (error instanceof HttpFailure && error.rawBody) {
      const parsed = Wire.parse(error.rawBody);
      if (Object.keys(parsed).length > 0) return parsed;
    }
    const obj = error as Object as Record<string, Object>;
    return obj && typeof obj === 'object' ? obj : {};
  }

  private matchesSubmittedPath(returned: string, submitted: string, resolved: string): boolean {
    const out = returned.trim();
    if (!out) return false;
    const norm = (value: string): string => value.trim().replace(/\\/g, '/').replace(/\/+/g, '/');
    const outNorm = norm(out);
    if (outNorm === norm(submitted) || (!!resolved && outNorm === norm(resolved))) return true;
    const trimmed = submitted.trim();
    if (this.cwd && trimmed && !trimmed.startsWith('/') && !/^[A-Za-z]:[\\/]/.test(trimmed)) {
      if (outNorm === norm(this.joinPath(this.cwd, trimmed))) return true;
    }
    return false;
  }

  private fileWriteReceipt(result: Record<string, Object>, machine: boolean, submittedPath: string, resolvedPath: string = ''): boolean {
    // An operation receipt without a consistent matching destination and new guards is not a usable file result.
    const outPath = Wire.text(result, 'path').trim();
    const canonicalPath = Wire.text(result, 'canonical_path').trim();
    if (!outPath || !this.matchesSubmittedPath(outPath, submittedPath, resolvedPath)) return false;
    if (machine && !canonicalPath) return false;
    if (canonicalPath && !this.matchesSubmittedPath(canonicalPath, submittedPath, resolvedPath)) return false;
    return !!Wire.text(result, 'revision').trim() &&
      !!Wire.text(result, 'mtime').trim() && (!machine || !!Wire.text(result, 'sha256').trim());
  }

  async writeQuickFile(
    path: string,
    text: string,
    create: boolean = false,
    revisionGuard: string = '',
    sha256Guard: string = '',
    force: boolean = false,
    lineEnding: 'lf' | 'crlf' = 'lf',
    hasBom: boolean = false,
    admit?: () => boolean
  ): Promise<QuickFileWriteOutcome> {
    const trimmedPath = path.trim();
    const selection = this.selectionRevision;
    const allowed = (): boolean => selection === this.selectionRevision && this.canDispatchTextWrite() &&
      (!admit || admit()) && (create || !this.matchesSelectedFile(path, trimmedPath, trimmedPath) || this.fileEditEligibility().editable);
    if (!this.canWriteTextFiles() || !trimmedPath || !allowed()) {
      return { ok: false, status: 0, path, revision: '', mtime: '', error: 'write_unavailable' };
    }
    const rev = this.revision, readEpoch = this.fileReadEpoch, target = this.ownerTarget, generation = this.ownerGeneration;
    const url = this.requestPath('/files/write');
    const wireText = restoreEditText(text, { body: text, crlf: lineEnding === 'crlf', bom: hasBom });
    const body = Wire.payload(['path', 'cwd', 'text'], [path, this.cwd, wireText]);
    if (create) body['create'] = true;
    if (revisionGuard) body['revision'] = revisionGuard;
    if (sha256Guard) body['sha256'] = sha256Guard;
    if (force) body['force'] = true;
    this.fileWriteBusy = true; this.fileWriteState = 'busy'; this.fileWriteError = '';
    try {
      const accepted = (result: Record<string, Object>): boolean => this.fileWriteReceipt(result, false, path);
      const res = await this.request(url, 'POST', body, allowed, accepted);
      if (!accepted(res)) throw new HttpFailure(0, 'result_unknown', true);
      if (!this.sameOwner(target, generation) || rev !== this.revision || selection !== this.selectionRevision) {
        return { ok: false, status: 0, path, revision: '', mtime: '', error: 'request_updated' };
      }
      const outPath = Wire.text(res, 'path', path);
      const nextRev = Wire.text(res, 'revision');
      const nextMtime = Wire.text(res, 'mtime');
      const nextSize = Wire.number(res, 'size', wireText.length);
      this.fileWriteState = 'acknowledged';
      this.fileWriteError = '';
      if (this.revision === rev && this.fileReadEpoch === readEpoch && this.selectedFile === outPath) {
        this.machinePreviewEpoch++;
        this.selectedFileText = wireText;
        this.selectedFileIsText = true;
        this.selectedFileSize = nextSize;
        if (nextRev) this.selectedFileRevision = nextRev;
        if (nextMtime) this.selectedFileMtime = nextMtime;
        this.selectedFileSha256 = sha256HexUtf8(wireText);
        this.fileTruncated = false;
        this.fileHasMore = false;
        this.fileNext = 0;
        this.textPage = undefined;
      }
      this.loadFiles().catch(() => {});
      return { ok: true, status: 200, path: outPath, revision: nextRev, mtime: nextMtime, error: '' };
    } catch (error) {
      const failure = error as HttpFailure;
      const status = failure instanceof HttpFailure ? failure.status : Wire.number(error as Object as Record<string, Object>, 'status', 0);
      const detail = this.errorDetailRecord(error as Error);
      const code = failure instanceof HttpFailure ? failure.code : this.message(error as Error);
      if (this.sameOwner(target, generation) && rev === this.revision && selection === this.selectionRevision) {
        if (status === 409) {
          this.fileWriteState = 'conflict';
          this.fileWriteError = code || 'file_changed';
          const parsed = parseFileConflictDetail(409, code || 'file_changed', detail);
          return { ok: false, status: 409, conflict: parsed, path, revision: parsed.revision, mtime: parsed.mtime, error: this.fileWriteError };
        }
        this.fileWriteState = failure instanceof HttpFailure && failure.resultUnknown ? (failure.resultPending ? 'pending' : 'unknown') : 'failed';
        this.fileWriteError = this.message(error as Error);
      }
      return { ok: false, status, path, revision: '', mtime: '', error: code || 'failed' };
    } finally {
      if (rev === this.revision) this.fileWriteBusy = false;
    }
  }

  private machinePreviewEpoch: number = 0;

  async loadMachineFilePreview(
    path: string,
    root: string = '',
    applyToSelected: boolean = true
  ): Promise<MachineFilePreviewOutcome> {
    if (!this.current() || !path.trim()) {
      return { ok: false, error: 'offline' };
    }
    const target = this.ownerTarget, generation = this.ownerGeneration, rev = this.revision;
    const selection = this.selectionRevision, previewEpoch = applyToSelected ? ++this.machinePreviewEpoch : this.machinePreviewEpoch;
    const resolved: ResolvedMachineFilePath = root ? { path: path.trim(), root: root.trim() } : resolveMachineFilePath(path, this.cwd);
    const params: string[] = ['path=' + segment(resolved.path), 'max_bytes=' + String(FILE_EDIT_MAX_BYTES)];
    if (resolved.root) params.push('root=' + segment(resolved.root));
    try {
      const res = await this.request(this.requestPath('/files/preview?' + query(params)));
      if (!this.sameOwner(target, generation) || rev !== this.revision || selection !== this.selectionRevision ||
        (applyToSelected && previewEpoch !== this.machinePreviewEpoch)) {
        return { ok: false, error: 'request_updated' };
      }
      const preview = parseMachineFilePreviewResponse(res);
      if (applyToSelected && this.selectedFile === path) {
        if (preview.name) this.selectedFileName = preview.name;
        this.selectedFileSize = preview.size;
        if (preview.mime) this.selectedFileMime = preview.mime;
        if (preview.revision) this.selectedFileRevision = preview.revision;
        if (preview.mtime) this.selectedFileMtime = preview.mtime;
        if (preview.sha256) this.selectedFileSha256 = preview.sha256;
        if (!preview.binary && !preview.truncated) {
          this.selectedFileText = preview.text;
          this.selectedFileIsText = true;
        }
      }
      return { ok: true, preview, error: '' };
    } catch (error) {
      return { ok: false, error: this.message(error as Error) };
    }
  }

  private matchesSelectedFile(path: string, trimmedPath: string, resolvedPath: string): boolean {
    return !!trimmedPath && !!this.selectedFile && (
      path === this.selectedFile ||
      trimmedPath === this.selectedFile ||
      resolvedPath === this.selectedFile
    );
  }

  async saveMachineFileContent(
    path: string,
    text: string,
    expectedMtime: string,
    expectedSha256: string,
    expectedRevision: string = '',
    confirmSensitive: boolean = false,
    root: string = '',
    lineEnding: 'lf' | 'crlf' = 'lf',
    hasBom: boolean = false,
    admit?: () => boolean
  ): Promise<MachineFileSaveOutcome> {
    const trimmedPath = path.trim();
    const resolved: ResolvedMachineFilePath = trimmedPath
      ? (root ? { path: trimmedPath, root: root.trim() } : resolveMachineFilePath(path, this.cwd))
      : { path: '', root: '' };
    const selectedBefore = this.matchesSelectedFile(path, trimmedPath, resolved.path);
    const selection = this.selectionRevision;
    const allowed = (): boolean => selection === this.selectionRevision && this.canDispatchTextWrite() &&
      (!admit || admit()) && (!selectedBefore || !this.matchesSelectedFile(path, trimmedPath, resolved.path) || this.fileEditEligibility().editable);
    if (!this.canWriteTextFiles() || !trimmedPath || (selectedBefore && !this.fileEditEligibility().editable) || !allowed()) {
      return {
        ok: false, status: 0, sensitiveConfirmationRequired: false, sensitiveReason: '',
        revision: '', mtime: '', sha256: '', error: 'write_unavailable'
      };
    }
    if (!expectedMtime.trim() || !expectedSha256.trim()) {
      return {
        ok: false, status: 400, sensitiveConfirmationRequired: false, sensitiveReason: '',
        revision: '', mtime: '', sha256: '', error: 'invalid_request'
      };
    }
    const rev = this.revision, readEpoch = this.fileReadEpoch, target = this.ownerTarget, generation = this.ownerGeneration;
    const url = this.requestPath('/files/content');
    const wireText = restoreEditText(text, { body: text, crlf: lineEnding === 'crlf', bom: hasBom });
    const body = Wire.payload(
      ['path', 'text', 'expected_mtime', 'expected_sha256'],
      [resolved.path, wireText, expectedMtime, expectedSha256]
    );
    if (resolved.root) body['root'] = resolved.root;
    if (expectedRevision) body['expected_revision'] = expectedRevision;
    if (confirmSensitive) body['confirm_sensitive'] = true;
    this.fileWriteBusy = true; this.fileWriteState = 'busy'; this.fileWriteError = '';
    try {
      const accepted = (result: Record<string, Object>): boolean => this.fileWriteReceipt(result, true, path, resolved.path);
      const res = await this.request(url, 'PUT', body, allowed, accepted);
      if (!accepted(res)) throw new HttpFailure(0, 'result_unknown', true);
      if (!this.sameOwner(target, generation) || rev !== this.revision || selection !== this.selectionRevision) {
        return {
          ok: false, status: 0, sensitiveConfirmationRequired: false, sensitiveReason: '',
          revision: '', mtime: '', sha256: '', error: 'request_updated'
        };
      }
      const nextRev = Wire.text(res, 'revision');
      const nextMtime = Wire.text(res, 'mtime');
      const nextSha = Wire.text(res, 'sha256', sha256HexUtf8(wireText));
      const nextSize = Wire.number(res, 'size', wireText.length);
      this.fileWriteState = 'acknowledged';
      this.fileWriteError = '';
      if (this.revision === rev && this.fileReadEpoch === readEpoch && selection === this.selectionRevision &&
        this.matchesSelectedFile(path, trimmedPath, resolved.path)) {
        this.machinePreviewEpoch++;
        this.selectedFileText = wireText;
        this.selectedFileIsText = true;
        this.selectedFileSize = nextSize;
        if (nextRev) this.selectedFileRevision = nextRev;
        if (nextMtime) this.selectedFileMtime = nextMtime;
        this.selectedFileSha256 = nextSha;
        this.fileTruncated = false;
        this.fileHasMore = false;
        this.fileNext = 0;
        this.textPage = undefined;
      }
      this.loadFiles().catch(() => {});
      return {
        ok: true, status: 200, sensitiveConfirmationRequired: false, sensitiveReason: '',
        revision: nextRev, mtime: nextMtime, sha256: nextSha, error: ''
      };
    } catch (error) {
      const failure = error as HttpFailure;
      const status = failure instanceof HttpFailure ? failure.status : Wire.number(error as Object as Record<string, Object>, 'status', 0);
      const detail = this.errorDetailRecord(error as Error);
      const code = failure instanceof HttpFailure ? failure.code : this.message(error as Error);
      const conflict = parseFileConflictDetail(status, code || '', detail);
      if (this.sameOwner(target, generation) && rev === this.revision && selection === this.selectionRevision) {
        if (status === 412 || code === MACHINE_FILE_SENSITIVE_CONFIRM_CODE) {
          this.fileWriteState = 'idle';
          this.fileWriteError = '';
          return {
            ok: false, status: 412, sensitiveConfirmationRequired: true,
            sensitiveReason: conflict.sensitive_reason || code || 'sensitive_file',
            revision: '', mtime: '', sha256: '', error: ''
          };
        }
        if (status === 409) {
          this.fileWriteState = 'conflict';
          this.fileWriteError = code || 'file_changed';
          return {
            ok: false, status: 409, sensitiveConfirmationRequired: false, sensitiveReason: '',
            conflict, revision: conflict.revision, mtime: conflict.mtime, sha256: conflict.sha256,
            error: this.fileWriteError
          };
        }
        this.fileWriteState = failure instanceof HttpFailure && failure.resultUnknown ? (failure.resultPending ? 'pending' : 'unknown') : 'failed';
        this.fileWriteError = this.message(error as Error);
      }
      return {
        ok: false, status, sensitiveConfirmationRequired: false, sensitiveReason: '',
        revision: '', mtime: '', sha256: '', error: code || 'failed'
      };
    } finally {
      if (rev === this.revision) this.fileWriteBusy = false;
    }
  }

  async saveSelectedAsCopy(text: string, lineEnding: 'lf' | 'crlf' = 'lf', hasBom: boolean = false,
    source: string = this.selectedFile, admit?: () => boolean): Promise<QuickFileWriteOutcome> {
    if (!source) {
      return { ok: false, status: 0, path: '', revision: '', mtime: '', error: 'file_not_selected' };
    }
    const existing = new Set<string>(this.entries.map((entry: WorkspaceEntry) => entry.name));
    const parent = parentFolder(source) || this.currentPath || this.cwd;
    const baseName = (source === this.selectedFile ? this.selectedFileName : '') || source.split(/[\\/]/).pop() || 'file';
    let copyIdx = 1;
    let targetName = copyFileName(baseName, copyIdx);
    while (existing.has(targetName) && copyIdx < 500) {
      copyIdx++;
      targetName = copyFileName(baseName, copyIdx);
    }
    const targetPath = this.joinPath(parent, targetName);
    return this.writeQuickFile(targetPath, text, true, '', '', false, lineEnding, hasBom, admit);
  }

  async makeFolder(nameOrPath: string): Promise<boolean> {
    const split = splitMkdirTarget(nameOrPath, this.currentPath || this.cwd);
    if (!this.canMkdirFiles() || !split) {
      this.fileWriteError = 'invalid_name';
      return false;
    }
    const rev = this.revision, target = this.ownerTarget, generation = this.ownerGeneration;
    this.fileWriteBusy = true; this.fileWriteState = 'busy'; this.fileWriteError = '';
    try {
      await this.request(
        this.requestPath('/files/mkdir'),
        'POST',
        buildFileMkdirPayload(split.dir, split.name, this.cwd)
      );
      if (this.sameOwner(target, generation)) {
        this.fileWriteState = 'acknowledged';
        this.fileWriteError = '';
      }
      this.loadFiles().catch(() => {});
      return true;
    } catch (error) {
      if (this.sameOwner(target, generation)) {
        const failure = error as HttpFailure;
        this.fileWriteState = failure instanceof HttpFailure && failure.resultUnknown ? (failure.resultPending ? 'pending' : 'unknown') : 'failed';
        this.fileWriteError = this.message(error as Error);
      }
      return false;
    } finally {
      if (rev === this.revision) this.fileWriteBusy = false;
    }
  }

  async copyFiles(paths: string[], directory: string, conflict: string = '', name: string = ''): Promise<boolean> {
    const targetDir = directory.trim();
    if (!this.canCopyFiles() || !paths.length || !targetDir) throw new Error('write_unavailable');
    if (conflict && !['keep', 'replace'].includes(conflict)) throw new Error('invalid_conflict');
    for (const p of paths) {
      if (isWithinFolderPath(p, targetDir)) {
        this.fileWriteState = 'failed';
        this.fileWriteError = 'session_tools_copy_into_self';
        return false;
      }
    }
    const rev = this.revision, target = this.ownerTarget, generation = this.ownerGeneration;
    const body: Record<string, Object> = Wire.payload(['paths', 'cwd', 'dir'], [paths as Object, this.cwd, targetDir]);
    if (conflict) body['conflict'] = conflict;
    if (name.trim()) body['name'] = name.trim();
    this.fileWriteBusy = true; this.fileWriteState = 'busy'; this.fileWriteError = ''; this.fileConflictName = '';
    try {
      await this.request(this.requestPath('/files/copy'), 'POST', body);
      if (this.sameOwner(target, generation)) {
        this.fileWriteState = 'acknowledged';
        this.fileWriteError = '';
      }
      this.loadFiles().catch(() => {});
      return true;
    } catch (error) {
      if (this.sameOwner(target, generation)) {
        const failure = error as HttpFailure;
        if (failure instanceof HttpFailure && failure.status === 409 && failure.code === 'exists' && !conflict) {
          this.fileConflictName = paths[0].split('/').pop() || paths[0];
          this.fileWriteState = 'conflict';
        } else {
          this.fileWriteState = failure instanceof HttpFailure && failure.resultUnknown ? (failure.resultPending ? 'pending' : 'unknown') : 'failed';
          this.fileWriteError = this.message(error as Error);
        }
      }
      return false;
    } finally {
      if (rev === this.revision) this.fileWriteBusy = false;
    }
  }

  async duplicateEntry(entry: WorkspaceEntry): Promise<boolean> {
    if (!entry.path || !entry.name || !this.canCopyFiles()) return false;
    const dir = parentFolder(entry.path) || this.currentPath || this.cwd;
    const existing = this.entries.map((item: WorkspaceEntry) => item.name);
    let attempt = 2;
    let nextName = duplicateTargetName(entry.name, attempt);
    while (existing.includes(nextName) && attempt < 50) {
      attempt++;
      nextName = duplicateTargetName(entry.name, attempt);
    }
    return this.copyFiles([entry.path], dir, 'keep', nextName);
  }

  private stopZipPoll(): void {
    if (this.zipPollTimer !== -1) clearTimeout(this.zipPollTimer);
    this.zipPollTimer = -1;
  }

  private retireFileOperations(): void {
    this.stopZipPoll();
    if (this.zipSlot.busy) this.fileOperation = undefined;
    this.zipSlot.invalidate();
    this.filePicker.invalidate();
    this.pickerForSelection = false;
  }

  private scheduleZipPoll(operationId: string, current: () => boolean): void {
    if (!current()) return;
    this.zipPollTimer = setTimeout(() => {
      if (!current()) return;
      this.zipPollTimer = -1;
      void this.pollFileOperation(operationId, current);
    }, 650);
  }

  private async pollFileOperation(operationId: string, current: () => boolean): Promise<void> {
    try {
      const raw = await this.request(this.requestPath('/files/operations/' + segment(operationId)), 'GET', {}, current);
      if (!current()) return;
      const parsed = parseFileOperationStatus(raw);
      if (parsed.id !== operationId) return;
      this.fileOperation = parsed;
      if (parsed.state !== 'running' && parsed.state !== 'pending') return;
    } catch (error) {
      // Progress is advisory. Only the POST settles the archive; never replay it on a poll failure.
      if (error instanceof HttpFailure && (error.status === 403 || error.status === 404)) return;
    }
    this.scheduleZipPoll(operationId, current);
  }

  async zipFiles(paths: string[], dir: string = '', name: string = ''): Promise<FileZipResult | undefined> {
    if (!this.canZipFiles() || !paths.length || paths.length > 1000) return undefined;
    const rev = this.revision, target = this.ownerTarget;
    const refreshFolder = !!dir.trim() && dir === this.currentPath;
    const operationId = util.generateRandomUUID();
    const body: Record<string, Object> = Wire.payload(['paths', 'cwd'], [paths as Object, this.cwd]);
    if (dir.trim()) body['dir'] = dir.trim();
    if (name.trim()) body['name'] = name.trim();
    body['operation_id'] = operationId;
    const ticket = this.zipSlot.begin();
    const current = (): boolean => this.zipSlot.owns(ticket) && this.activeRevision(rev, target, 0);
    this.fileWriteError = '';
    this.lastZipResult = undefined;
    this.fileOperation = {
      id: operationId, kind: 'zip', state: 'running',
      files_done: 0, files_total: paths.length, bytes_done: 0, bytes_total: 0
    };
    this.scheduleZipPoll(operationId, current);
    try {
      const raw = await this.request(this.requestPath('/files/zip'), 'POST', body, current);
      if (!current()) return undefined;
      const result = parseFileZipResponse(raw);
      this.lastZipResult = result;
      this.fileOperation = {
        id: operationId, kind: 'zip', state: 'done',
        files_done: result.files, files_total: result.files,
        bytes_done: result.size, bytes_total: result.size
      };
      if (refreshFolder) void this.loadFiles();
      return result;
    } catch (error) {
      if (current()) {
        const msg = this.message(error as Error);
        this.fileWriteError = msg;
        this.fileOperation = {
          id: operationId, kind: 'zip', state: 'failed',
          files_done: 0, files_total: paths.length, bytes_done: 0, bytes_total: 0
        };
      }
      return undefined;
    } finally {
      if (this.zipSlot.finish(ticket)) this.stopZipPoll();
    }
  }

  // The system picker can outlive a download, the file tab or its entire workspace.
  beginFilePicker(forSelection: boolean = false): OperationTicket | undefined {
    if (!this.current() || !this.visible || this.tab !== 0 || !this.connectionReady || this.filePicker.busy) return undefined;
    this.pickerForSelection = forSelection;
    return this.filePicker.begin();
  }

  ownsFilePicker(ticket: OperationTicket): boolean {
    return this.filePicker.owns(ticket) && this.current() && this.visible && this.tab === 0 && this.connectionReady;
  }

  finishFilePicker(ticket: OperationTicket): void {
    if (this.filePicker.finish(ticket)) this.pickerForSelection = false;
  }

  async downloadZipArchive(paths: string[], archiveName: string = 'archive.zip', ticket?: OperationTicket): Promise<DownloadedWorkspaceFile> {
    const model = this.model;
    if (!model || !this.current() || !paths.length) throw new Error('file_not_selected');
    const revision = this.revision, target = this.ownerTarget;
    const zipped = await this.zipFiles(paths, '', archiveName);
    if (!this.activeRevision(revision, target, 0) || (ticket && !this.ownsFilePicker(ticket))) throw new Error('scope_changed');
    if (!zipped || !zipped.path) throw new Error(this.fileWriteError || 'zip_failed');
    if (zipped.size > TRANSFER_LIMIT) throw new Error('transfer_limit');
    const response = await model.repo().transport.requestBytes(this.requestPath('/file/download?' + query([
      'path=' + segment(zipped.path), 'cwd=' + segment(this.cwd)
    ])), 'GET');
    if (!this.activeRevision(revision, target, 0) || (ticket && !this.ownsFilePicker(ticket))) throw new Error('scope_changed');
    if (response.data.byteLength > TRANSFER_LIMIT) throw new Error('transfer_limit');
    return { data: response.data, name: zipped.name || archiveName, contentType: response.contentType || 'application/zip' };
  }

  private applyGitStatus(result:Record<string,Object>, forcePr:boolean):void {
    if (Wire.text(this.gitStatus,'branch')!==Wire.text(result,'branch') ||
        Wire.text(this.gitStatus,'root')!==Wire.text(result,'root') ||
        Wire.text(this.gitStatus,'upstream')!==Wire.text(result,'upstream') || Wire.bool(result,'gone')) {
      if (this.gitPullState==='failed') this.gitWriteError='';
      this.gitPullState='';
    }
    const first=Wire.rows(result,'commits'), head=Wire.text(Wire.object(result,'head'),'hash') || (first.length ? Wire.text(first[0],'hash') : '');
    const identity=JSON.stringify([Wire.text(result,'branch'),head,first.map((c:Record<string,Object>) => Wire.text(c,'hash'))]);
    if (identity !== this.gitFirst) {
      this.gitFirst=identity; this.gitHistoryEpoch++; this.gitHistoryBusy=false; this.gitHistoryError='';
      this.gitCommits=first; this.gitSkip=first.length; this.gitMoreCommits=first.length>=30;
    } else this.gitCommits=first.concat(this.gitCommits.slice(first.length));
    this.gitStatus = result;
    this.gitFiles=Wire.rows(result,'files').map((item:Record<string,Object>) => this.gitFile(item));
    if (Array.isArray(result['stashes'])) this.gitStashes=Wire.rows(result,'stashes');
    else if (!Wire.number(result,'stashes')) this.gitStashes=[];
    this.loadGitPullRequest(forcePr);
    this.sendFsWatch([], true);
  }

  async loadGit(forcePr:boolean=false): Promise<void> {
    if (!this.current() || !this.visible || this.tab !== 1) return;
    const revision = this.revision, epoch=++this.gitStatusEpoch;
    const current=():boolean => this.activeRevision(revision,this.ownerTarget,1) && epoch===this.gitStatusEpoch;
    this.gitBusy = true;
    this.gitError = '';
    try {
      const result = await this.request(this.requestPath('/git/status?cwd=' + segment(this.cwd)));
      if (!current()) return;
      this.applyGitStatus(result,forcePr);
    } catch (error) {
      if (current()) this.gitError = this.message(error as Error);
    } finally { if (current()) this.gitBusy = false; }
  }

  private gitFile(item:Record<string,Object>):WorkspaceGitFile {
    const file=new WorkspaceGitFile();
    file.path=Wire.text(item,'path'); file.originalPath=Wire.text(item,'orig_path');
    file.index=Wire.text(item,'index','.'); file.worktree=Wire.text(item,'worktree','.');
    file.added=Wire.number(item,'added'); file.deleted=Wire.number(item,'deleted'); file.binary=Wire.bool(item,'binary');
    return file;
  }

  gitStashCount():number {
    return typeof this.gitStatus['stashes']==='number' ? Wire.number(this.gitStatus,'stashes') : this.gitStashes.length;
  }

  async loadGitStashes():Promise<void> {
    const model=this.model;
    if (!model || !this.canWriteGit()) return;
    const rev=this.revision, target=this.ownerTarget, epoch=++this.gitStashEpoch;
    const live=():boolean => epoch===this.gitStashEpoch && this.activeRevision(rev,target,1);
    this.gitStashBusy=true; this.gitStashError='';
    try {
      // Stash enumeration is a read-only POST. A read timeout must never block later writes in the journal.
      const data=Wire.parse(await model.repo().transport.request(this.requestPath('/git/stash'),'POST',
        JSON.stringify(Wire.payload(['cwd','op'],[this.cwd,'list']))));
      if (live()) this.gitStashes=Wire.rows(data,'stashes');
    } catch (error) { if (live()) this.gitStashError=this.message(error as Error); }
    finally { if (live()) this.gitStashBusy=false; }
  }

  branchPushedForPr():boolean {
    return !!Wire.text(this.gitStatus,'branch') && !!Wire.text(this.gitStatus,'upstream') &&
      !Wire.bool(this.gitStatus,'gone') && Wire.number(this.gitStatus,'ahead')===0;
  }

  async loadGitPullRequest(force:boolean=false):Promise<void> {
    const branch=Wire.text(this.gitStatus,'branch');
    if (!this.current() || !this.visible || this.tab!==1 || !this.feature('git_write') || !Wire.bool(this.gitStatus,'is_repo') || !branch) {
      this.gitPrEpoch++; this.gitPrKey=''; this.gitPrAnswer={}; this.gitPrError=''; this.gitPrBusy=false; return;
    }
    const key=JSON.stringify([branch,Wire.text(this.gitStatus,'upstream'),Wire.bool(this.gitStatus,'gone'),
      Wire.number(this.gitStatus,'ahead'),Wire.text(Wire.object(this.gitStatus,'head'),'hash')]);
    if (this.gitPrKey===key && !force) return;
    if (this.gitPrKey!==key) this.gitPrAnswer={};
    const rev=this.revision, target=this.ownerTarget, epoch=++this.gitPrEpoch;
    const live=():boolean => this.activeRevision(rev,target,1) && epoch===this.gitPrEpoch && this.gitPrKey===key;
    this.gitPrKey=key; this.gitPrBusy=true; this.gitPrError='';
    try {
      const answer=await this.request(this.requestPath('/git/pr?cwd='+segment(this.cwd)));
      if (!live()) return;
      if (Wire.text(answer,'branch')!==branch) { this.gitPrKey=''; this.gitPrError='session_git_pr_read_failed'; }
      else this.gitPrAnswer=answer;
    } catch (error) { if (live()) this.gitPrError=this.message(error as Error); }
    finally { if (live()) this.gitPrBusy=false; }
  }

  createPullRequest(branch:string,title:string,description:string,base:string,draft:boolean):Promise<boolean> {
    if (!title.trim() || branch!==Wire.text(this.gitStatus,'branch') || !this.branchPushedForPr() ||
      Wire.text(this.gitPrAnswer,'branch')!==branch || Wire.number(Wire.object(this.gitPrAnswer,'pr'),'number')>0) return Promise.resolve(false);
    const body=Wire.payload(['cwd','title','body','draft'],[this.cwd,title.trim(),description,draft]);
    if (base.trim()) body['base']=base.trim();
    return this.gitMutation('pr',body);
  }

  async olderGitCommits():Promise<void> {
    if (!this.current() || !this.visible || this.tab!==1 || !this.gitMoreCommits || this.gitHistoryBusy) return;
    const revision=this.revision, target=this.ownerTarget, first=this.gitFirst, skip=this.gitSkip, epoch=++this.gitHistoryEpoch;
    const live=():boolean => this.activeRevision(revision,target,1) && first===this.gitFirst && epoch===this.gitHistoryEpoch;
    this.gitHistoryBusy=true; this.gitHistoryError='';
    try {
      const result=await this.request(this.requestPath('/git/log?cwd='+segment(this.cwd)+'&skip='+skip+'&limit=50'));
      if (!live()) return;
      if (!Array.isArray(result['commits'])) throw new Error('session_git_history_error');
      const page=Wire.rows(result,'commits'), seen=new Set<string>(this.gitCommits.map((c:Record<string,Object>) => Wire.text(c,'hash')));
      const distinct=page.filter((c:Record<string,Object>) => { const hash=Wire.text(c,'hash'); if (!hash || seen.has(hash)) return false; seen.add(hash); return true; });
      this.gitCommits=this.gitCommits.concat(distinct); this.gitSkip=skip+page.length;
      this.gitMoreCommits=page.length>0 && Wire.bool(result,'has_more',page.length===50);
    } catch (error) { if (live()) this.gitHistoryError=this.message(error as Error); }
    finally { if (live()) this.gitHistoryBusy=false; }
  }

  async showGitCommit(hash:string):Promise<void> {
    if (!this.current() || !this.visible || this.tab!==1 || !/^[0-9a-f]{7,64}$/i.test(hash) ||
      !this.gitCommits.some((c:Record<string,Object>) => Wire.text(c,'hash')===hash)) return;
    const rev=this.revision, target=this.ownerTarget, epoch=++this.gitShowEpoch;
    const live=():boolean => this.activeRevision(rev,target,1) && this.gitCommitHash===hash && epoch===this.gitShowEpoch;
    this.gitCommitHash=hash; this.gitShow={}; this.gitShowError=''; this.gitShowBusy=true;
    try {
      const result=await this.request(this.requestPath('/git/show?cwd='+segment(this.cwd)+'&hash='+segment(hash)));
      if (!live()) return;
      if (Wire.text(Wire.object(result,'commit'),'hash')!==hash) throw new Error('session_git_history_error');
      this.gitShow=result;
    } catch (error) { if (live()) this.gitShowError=this.message(error as Error); }
    finally { if (live()) this.gitShowBusy=false; }
  }
  closeGitShow():void {
    this.gitShowEpoch++; this.gitCommitHash=''; this.gitShow={}; this.gitShowBusy=false; this.gitShowError='';
  }

  async loadGitBranches(): Promise<void> {
    if (!this.current() || !this.visible || this.tab !== 1 || !this.feature('git_write')) return;
    const revision = this.revision;
    try {
      const result = await this.request(this.requestPath('/git/branches?cwd=' + segment(this.cwd)));
      if (revision !== this.revision || !this.current()) return;
      this.gitBranches = Wire.rows(result, 'branches').map((item: Record<string, Object>) => {
        const branch = new WorkspaceBranch(); branch.name = Wire.text(item, 'name'); branch.remote = Wire.bool(item, 'remote');
        branch.current = Wire.bool(item, 'current'); branch.upstream = Wire.text(item, 'upstream');
        branch.hash = Wire.text(item, 'hash'); branch.subject = Wire.text(item, 'subject'); branch.date = Wire.text(item, 'date');
        return branch;
      });
    } catch (error) {
      if (revision === this.revision && this.current()) {
        if (this.hasGitPullIssue()) this.gitPullState='';
        this.gitWriteError = this.message(error as Error);
      }
    }
  }

  private async gitMutation(operation: string, body: Record<string, Object>): Promise<boolean> {
    if (!['stage','commit','push','switch','stash','pr','pull'].includes(operation)) return false;
    if (!(operation==='pull' ? this.canPullGit() : this.canWriteGit())) return false;
    const revision=this.revision, target=this.ownerTarget, generation=this.ownerGeneration;
    const path=this.requestPath('/git/'+operation), branch=Wire.text(this.gitStatus,'branch');
    const upstream=Wire.text(this.gitStatus,'upstream'), root=Wire.text(this.gitStatus,'root');
    const samePullTarget=():boolean => branch===Wire.text(this.gitStatus,'branch') && root===Wire.text(this.gitStatus,'root') &&
      upstream===Wire.text(this.gitStatus,'upstream') && !Wire.bool(this.gitStatus,'gone');
    this.gitWriteBusy=true; this.gitWriteState='busy'; this.gitWriteError='';
    this.gitPullState=operation==='pull' ? 'pulling' : '';
    try {
      let result:Record<string,Object>;
      if (operation==='pull') {
        // A dirty snapshot may already be stale after the user cleans the checkout on the host.
        // Re-read it before sending the write, preserving the current branch and session.
        if (this.gitFiles.length>0) {
          const status=await this.request(this.requestPath('/git/status?cwd='+segment(this.cwd)));
          if (!this.activeRevision(revision,target,1) || !samePullTarget()) throw new Error('request_updated');
          this.gitStatusEpoch++; this.gitBusy=false;
          this.applyGitStatus(status,false);
          if (!samePullTarget()) throw new Error('request_updated');
          if (this.gitFiles.length>0) {
            this.gitPullState='failed'; this.gitWriteState='failed'; this.gitWriteError='session_git_pull_uncommitted_changes';
            return false;
          }
        }
        result=await this.request(path,'POST',body,() => samePullTarget() && this.machineTrustedOnline() && this.sessionWritable(),
          (value:Record<string,Object>) => {
            const status=Wire.object(value,'status');
            return typeof value['updated']==='boolean' && Wire.bool(status,'is_repo') && Wire.text(status,'branch')===branch &&
              (!root || Wire.text(status,'root')===root);
          });
      } else if (operation==='pr') {
        result=await this.request(path,'POST',body,() => this.branchPushedForPr() && Wire.text(this.gitStatus,'branch')===branch,
          (value:Record<string,Object>) => Wire.text(value,'branch')===branch && Wire.number(Wire.object(value,'pr'),'number')>0);
      } else {
        result=await this.request(path,'POST',body);
      }
      const returned=Wire.object(result,'status');
      if (operation==='pull' && this.activeRevision(revision,target,1) && samePullTarget()) {
        this.gitStatusEpoch++; this.gitBusy=false; this.gitError='';
        this.applyGitStatus(returned,true);
        this.gitPullState=Wire.bool(result,'updated') ? 'updated' : 'current';
      }
      if (operation==='stage' && this.activeRevision(revision,target,1) && Wire.bool(returned,'is_repo') && Array.isArray(returned['files'])) {
        this.gitFiles=Wire.rows(returned,'files').map((file:Record<string,Object>) => this.gitFile(file));
      }
      if (operation==='pr' && this.sameOwner(target,generation) && Wire.text(result,'branch')===Wire.text(this.gitStatus,'branch')) {
        this.gitPrEpoch++; this.gitPrKey=''; this.gitPrBusy=false; this.gitPrAnswer=result;
      }
      if (this.sameOwner(target, generation)) { this.gitWriteState = 'acknowledged'; this.gitWriteError = ''; }
      // The POST is durably acknowledged before this best-effort read; a read failure cannot make the write retryable.
      if (operation!=='pull') this.loadGit().catch(() => {});
      return true;
    } catch (error) {
      if (this.sameOwner(target, generation)) {
        this.gitPullState='';
        const failure = error as HttpFailure;
        this.gitWriteState = failure instanceof HttpFailure && failure.resultUnknown ? (failure.resultPending ? 'pending' : 'unknown') : 'failed';
        const code=failure instanceof HttpFailure ? failure.code : '';
        const refusal=operation==='pull' && ['no_directory','not_a_repository','detached_head','no_upstream','uncommitted_changes','not_fast_forward'].includes(code);
        this.gitWriteError=refusal ? 'session_git_pull_'+code : this.message(error as Error);
        if (operation==='pull') {
          if (this.activeRevision(revision,target,1) && samePullTarget()) this.gitPullState=this.gitWriteState;
          else if (this.gitWriteState==='failed') this.gitWriteError='';
        }
      }
      return false;
    } finally {
      if (revision===this.revision) {
        this.gitWriteBusy=false;
        if (this.gitPullState==='pulling') this.gitPullState='';
      }
    }
  }

  pullGit():Promise<boolean> { return this.gitMutation('pull',Wire.payload(['cwd'],[this.cwd])); }

  stageGitFile(file: WorkspaceGitFile, unstage: boolean = false): Promise<boolean> {
    if (!file.path) return Promise.resolve(false);
    const body = Wire.payload(['cwd', 'paths'], [this.cwd, [file.path] as Object]);
    if (unstage) body['unstage'] = true;
    return this.gitMutation('stage', body);
  }

  allFilesStaged():boolean {
    return this.gitFiles.length>0 && this.gitFiles.every((file:WorkspaceGitFile) => file.staged && !file.unstaged);
  }

  toggleAllGitFiles():Promise<boolean> {
    const paths=this.gitFiles.map((file:WorkspaceGitFile) => file.path).filter((path:string) => !!path);
    if (!paths.length || paths.length!==this.gitFiles.length) return Promise.resolve(false);
    const body=Wire.payload(['cwd','paths'],[this.cwd,paths as Object]);
    if (this.allFilesStaged()) body['unstage']=true;
    return this.gitMutation('stage',body);
  }

  commitGit(message: string): Promise<boolean> {
    const value = message.trim(); if (!value) return Promise.resolve(false);
    return this.gitMutation('commit', Wire.payload(['cwd', 'message'], [this.cwd, value]));
  }

  pushGit(setUpstream: boolean = false): Promise<boolean> {
    const body = Wire.payload(['cwd'], [this.cwd]); if (setUpstream) body['set_upstream'] = true;
    return this.gitMutation('push', body);
  }

  switchGit(branch: string, create: boolean = false, from: string = ''): Promise<boolean> {
    if (!branch.trim()) return Promise.resolve(false);
    const fields = ['cwd', 'branch'], values: Object[] = [this.cwd, branch.trim()];
    if (create) { fields.push('create'); values.push(true); }
    if (from) { fields.push('from'); values.push(from); }
    return this.gitMutation('switch', Wire.payload(fields, values));
  }

  stashGit(operation: string, oid: string = '', message: string = '', untracked: boolean = false): Promise<boolean> {
    if (!['push', 'list', 'apply', 'pop', 'drop'].includes(operation)) return Promise.resolve(false);
    if (['apply', 'pop', 'drop'].includes(operation) && !/^(?:[0-9a-f]{40}|[0-9a-f]{64})$/.test(oid)) return Promise.resolve(false);
    const fields = ['cwd', 'op'], values: Object[] = [this.cwd, operation];
    if (oid) { fields.push('oid'); values.push(oid); }
    if (message) { fields.push('message'); values.push(message); }
    if (untracked) { fields.push('untracked'); values.push(true); }
    return this.gitMutation('stash', Wire.payload(fields, values));
  }

  async openGitDiff(file:WorkspaceGitFile, staged?:boolean):Promise<void> {
    this.gitDiffPath=file.path;
    this.gitDiffStaged=staged === undefined ? file.staged && !file.unstaged : staged && file.staged;
    await this.loadGitDiff();
  }

  async loadGitDiff():Promise<void> {
    if (!this.gitDiffPath || !this.current() || !this.visible || this.tab!==1) return;
    const revision=this.revision, target=this.ownerTarget, path=this.gitDiffPath, staged=this.gitDiffStaged, epoch=++this.gitDiffEpoch;
    const live=():boolean => this.activeRevision(revision,target,1) && this.gitDiffPath===path && this.gitDiffStaged===staged && this.gitDiffEpoch===epoch;
    this.gitDiffError=''; this.gitDiff=''; this.gitDiffTruncated=false; this.gitDiffBusy=true;
    try {
      const result=await this.request(this.requestPath('/git/diff?'+query(['cwd='+segment(this.cwd),'path='+segment(path),'staged='+(staged?'1':'0')])));
      if (!live()) return;
      this.gitDiff=Wire.text(result,'diff'); this.gitDiffTruncated=Wire.bool(result,'truncated');
    } catch (error) { if (live()) this.gitDiffError=this.message(error as Error); }
    finally { if (live()) this.gitDiffBusy=false; }
  }

  closeGitDiff():void { this.gitDiffEpoch++; this.gitDiffPath=''; this.gitDiff=''; this.gitDiffTruncated=false; this.gitDiffError=''; this.gitDiffBusy=false; }

  async loadPreviewServers(): Promise<void> {
    if (!this.current() || !this.visible || this.tab !== 4) return;
    if (!this.feature('preview')) {
      this.closePreview(); this.previewState = 'unsupported'; this.previewError = 'preview_unavailable'; return;
    }
    const revision = this.revision, target = this.ownerTarget;
    const read = this.previewRead.begin(), startup = this.previewStartup;
    const current = (): boolean => this.previewRead.owns(read) && this.activeRevision(revision, target, 4);
    this.clearPreviewPoll();
    try {
      const result = await this.request(this.requestPath('/preview/servers?cwd=' + segment(this.cwd)), 'GET', {}, current);
      if (!current()) return;
      if (startup && this.previewExpired(startup)) return;
      this.previewServers = Wire.rows(result, 'servers').map((item: Record<string, Object>) => {
        const server = new WorkspacePreviewServer(); server.name = Wire.text(item, 'name'); server.port = Wire.number(item, 'port');
        server.url = Wire.text(item, 'url'); server.command = Wire.strings(item, 'command'); server.env = Wire.object(item, 'env');
        server.cwd = Wire.text(item, 'cwd'); server.listening = Wire.bool(item, 'listening');
        server.title = Wire.text(item, 'title'); server.problem = Wire.text(item, 'problem'); return server;
      });
      this.previewError = Wire.text(result, 'error');
      if (startup) {
        const started = this.previewServers.find((server: WorkspacePreviewServer) => server.name === this.previewStartingName);
        if (started?.listening && Number.isInteger(started.port) && started.port > 0 && started.port <= 65535 && this.canUsePreview()) {
          await this.openPreview(started.port, this.pathInPreviewUrl(started.url), started.name);
          return;
        }
      }
    } catch (error) {
      if (current()) this.previewError = this.message(error as Error);
    } finally {
      if (this.previewRead.finish(read) && startup && this.activeRevision(revision, target, 4)) {
        this.schedulePreviewPoll(startup, revision, target);
      }
    }
  }

  private clearPreviewPoll(): void {
    if (this.previewPollTimer !== -1) clearTimeout(this.previewPollTimer);
    this.previewPollTimer = -1;
  }

  private stopPreviewStartup(): void {
    this.previewRead.invalidate();
    this.clearPreviewPoll();
    if (this.previewDeadlineTimer !== -1) clearTimeout(this.previewDeadlineTimer);
    this.previewDeadlineTimer = -1;
    this.previewStartingName = '';
    this.previewStartup = undefined;
  }

  private expirePreview(ticket: OperationTicket): void {
    if (!this.previewOperation.finish(ticket)) return;
    this.stopPreviewStartup();
    this.previewState = 'failed';
    this.previewError = 'preview_start_slow';
  }

  private previewExpired(ticket: OperationTicket): boolean {
    if (!this.previewOperation.owns(ticket)) return true;
    if (Date.now() - this.previewStartedAt < PREVIEW_START_LIMIT_MS) return false;
    this.expirePreview(ticket);
    return true;
  }

  private schedulePreviewPoll(ticket: OperationTicket, revision: number, target: string): void {
    if (this.previewExpired(ticket)) return;
    this.clearPreviewPoll();
    const timer: number = setTimeout(() => {
      if (this.previewPollTimer !== timer || !this.activeRevision(revision, target, 4) || this.previewExpired(ticket)) return;
      this.previewPollTimer = -1;
      void this.loadPreviewServers();
    }, 1500);
    this.previewPollTimer = timer;
  }

  private pathInPreviewUrl(value: string): string {
    if (!value) return '/';
    const marker = value.indexOf('://');
    const slash = marker >= 0 ? value.indexOf('/', marker + 3) : value.indexOf('/');
    const path = slash >= 0 ? value.slice(slash) : '/';
    return path.startsWith('/') && !/[\\\r\n]/.test(path) ? path : '/';
  }

  async startPreview(name: string): Promise<boolean> {
    if (!this.canStartPreview() || !this.feature('preview')) return false;
    const server = this.previewServers.find((item: WorkspacePreviewServer) => item.name === name);
    const data = this.accessRow()?.data();
    const workspace = data ? Wire.text(data, 'workspace_id') : '';
    if (!server || !server.command.length || !workspace) { this.previewError = 'preview_unavailable'; return false; }
    this.closePreview();
    const revision = this.revision, target = this.ownerTarget;
    const ticket = this.previewOperation.begin();
    const current = (): boolean => this.previewOperation.owns(ticket) && this.activeRevision(revision, target, 4);
    this.previewState = 'starting'; this.previewStartingName = name; this.previewStartedAt = Date.now(); this.previewError = '';
    // A hung /servers request must not keep the spinner alive beyond the deadline.
    this.previewDeadlineTimer = setTimeout(() => {
      if (current()) this.expirePreview(ticket);
    }, PREVIEW_START_LIMIT_MS);
    const body = Wire.payload(['cwd', 'name', 'workspace', 'kind'], [this.cwd, name, workspace,
      data ? Wire.text(data, 'space_kind', Wire.text(data, 'host')) : '']);
    try {
      await this.request(this.requestPath('/preview/start'), 'POST', body,
        () => current() && this.canUsePreview() && this.sessionWritable());
      if (!current() || this.previewExpired(ticket)) return false;
      this.previewRead.invalidate();
      this.previewStartup = ticket;
      this.schedulePreviewPoll(ticket, revision, target);
      return true;
    } catch (error) {
      if (current()) {
        this.previewOperation.finish(ticket);
        this.stopPreviewStartup();
        const failure = error as HttpFailure;
        this.previewState = failure instanceof HttpFailure && failure.resultUnknown ? (failure.resultPending ? 'pending' : 'unknown') : 'failed';
        this.previewError = this.message(error as Error);
      }
      return false;
    }
  }

  async openPreview(port: number, path: string, name: string): Promise<boolean> {
    if (!this.canUsePreview()) return false;
    if (!Number.isInteger(port) || port < 1 || port > 65535) { this.previewError = 'preview_unavailable'; return false; }
    this.closePreview();
    const revision = this.revision, target = this.ownerTarget;
    const ticket = this.previewOperation.begin();
    const current = (): boolean => this.previewOperation.owns(ticket) && this.activeRevision(revision, target, 4);
    const route = path.startsWith('/') && !/[\\\r\n]/.test(path) ? path : '/';
    this.previewPort = port; this.previewPath = route; this.previewName = name; this.previewSeq = 0;
    this.previewState = 'opening'; this.previewError = ''; this.previewMessage = '';
    try {
      await this.request(this.requestPath('/ports/' + String(port) + '/open'), 'POST', {},
        () => current() && this.canUsePreview());
      if (!current()) return false;
      if (!this.canUsePreview()) throw new Error('preview_unavailable');
      const streamPath = this.requestPath('/preview/connect?port=' + String(port) + '&path=' + segment(route) + '&w=390&h=844&dpr=1&mobile=1');
      const model = this.model;
      if (!model) throw new Error('offline');
      const child = model.repo().transport.stream(streamPath);
      this.previewTransport = child;
      const ownsStream = (): boolean => current() && this.previewTransport === child;
      this.previewState = 'connecting';
      await child.connect((payload: string) => {
        if (ownsStream()) this.receivePreviewMessage(payload);
      }, (state: string) => {
        if (!ownsStream()) return;
        if (state === 'ready') this.previewState = 'live';
        else if (state === 'offline' || state === 'closed') this.previewState = 'lost';
      }, (payload: ArrayBuffer) => {
        if (ownsStream()) this.receivePreviewFrame(payload);
      });
      if (!ownsStream()) return false;
      if (this.previewState === 'connecting') this.previewState = 'live';
      return this.previewState === 'live';
    } catch (error) {
      if (current()) {
        this.closePreview();
        this.previewState = 'failed'; this.previewError = this.message(error as Error);
      }
      return false;
    }
  }

  private receivePreviewMessage(raw: string): void {
    let event: Record<string, Object>;
    try { event = Wire.parse(raw); } catch (_) { return; }
    const type = Wire.text(event, 't');
    if (type === 'ready') { this.previewState = 'live'; this.previewMessage = Wire.text(event, 'browser'); }
    else if (type === 'page') {
      this.previewMessage = Wire.text(event, 'title', this.previewName);
      this.previewPath = this.pathInPreviewUrl(Wire.text(event, 'url'));
    }
    else if (type === 'external') this.previewExternalUrl = Wire.text(event, 'url');
    else if (type === 'error' || type === 'failed' || type === 'crashed' || type === 'closed') {
      this.previewState = type === 'closed' ? 'closed' : 'failed';
      this.previewError = Wire.text(event, 'error', Wire.text(event, 'code', type));
    }
  }

  private receivePreviewFrame(buffer: ArrayBuffer): void {
    if (buffer.byteLength < 9 || buffer.byteLength > 16 * 1024 * 1024) return;
    const view = new DataView(buffer);
    if (view.getUint8(0) !== 102) return;
    const seq = view.getUint32(1), width = view.getUint16(5), height = view.getUint16(7);
    if (!seq || seq <= this.previewSeq || width <= 0 || height <= 0 || width * height > 40000000) return;
    const frame = new WorkspacePreviewFrame(); frame.seq = seq; frame.width = width; frame.height = height; frame.data = buffer.slice(9);
    this.previewSeq = seq; this.previewFrame = frame; this.previewState = 'live';
  }

  acknowledgePreviewFrame(seq: number): void {
    if (!this.canUsePreview() || this.previewState !== 'live' || seq !== this.previewSeq || !this.previewTransport) return;
    const body = Wire.payload(['t', 'seq'], ['ack', seq]);
    this.previewTransport.send(JSON.stringify(body));
  }

  sendPreviewAction(body: Record<string, Object>, revision: number, target: string): boolean {
    if (!this.activeRevision(revision, target, 4) || !this.canUsePreview() || this.previewState !== 'live' || !this.previewTransport) return false;
    return this.previewTransport.send(JSON.stringify(body));
  }

  sendPreviewFrameAction(body: Record<string, Object>, seq: number, revision: number, target: string): boolean {
    if (!seq || seq !== this.previewSeq || !this.previewFrame || this.previewFrame.seq !== seq) return false;
    return this.sendPreviewAction(body, revision, target);
  }

  private closePreviewStream(): void {
    const stream = this.previewTransport; this.previewTransport = undefined;
    if (stream) stream.close();
  }

  closePreview(): void {
    this.previewOperation.invalidate();
    this.stopPreviewStartup();
    this.closePreviewStream(); this.previewFrame = undefined; this.previewExternalUrl = '';
    this.previewMessage = '';
    if (this.previewState !== 'unsupported') this.previewState = 'idle';
  }

  private canReadTerminal(): boolean {
    if (!this.visible || this.tab !== 2 || !this.connectionReady || !this.current() || !this.model?.connected) return false;
    const data = this.accessRow()?.data();
    if (!data) return false;
    return !Wire.text(data, 'source_kind') || Wire.bool(Wire.object(data, 'capabilities'), 'terminal');
  }

  private ownsTerminalSocket(requireControl: boolean = false): boolean {
    const socket = this.workspaceSocket();
    if (!socket) return false;
    if (this.terminalSocket !== socket) return false;
    if (requireControl && !WorkspaceSubscriptions.forSocket(socket).canControl(this, this.machineId, this.sessionId)) return false;
    return true;
  }

  canControlTerminal(): boolean {
    const socket = this.workspaceSocket();
    if (!socket) return false;
    if ((this.terminalSubscribed || this.terminalTextMode) && this.terminalSocket !== socket) return false;
    if (!WorkspaceSubscriptions.forSocket(socket).canControl(this, this.machineId, this.sessionId)) return false;
    return this.canReadTerminal() && this.machineTrustedOnline() && this.sessionWritable() &&
      (this.terminalTextMode || this.feature('terminal_control')) && !this.hasPending(this.screenKeysPath());
  }

  private startTerminal(continuing: boolean): void {
    if (!this.current() || !this.visible || this.tab !== 2) return;
    this.terminalError = '';
    if (!this.model?.connected) return;
    if (!this.model.features.includes('terminal_stream')) { this.beginTerminalPoll(); return; }
    this.sendTerminalSubscribe(continuing, false);
  }

  setTerminalControl(on: boolean): void {
    if (!this.current() || !this.visible || this.tab !== 2) return;
    if (on && !this.canControlTerminal()) return;
    this.retireTerminalInput();
    this.terminalControlRequested = on;
    if (this.terminalTextMode) {
      this.terminalControlState = on ? 'active' : 'off';
      return;
    }
    this.terminalTakenBack = false;
    this.terminalError = '';
    if (on) {
      this.terminalControlState = 'starting';
      this.sendTerminalSubscribe(false, false);
    } else {
      this.terminalControlState = 'off';
      this.terminalFitted = false;
      this.terminalFitCols = 0;
      this.terminalFitRows = 0;
      this.sendTerminalSubscribe(false, false);
    }
  }

  takeOverTerminal(): void {
    if (this.terminalTextMode || !this.canControlTerminal()) return;
    this.retireTerminalInput();
    this.terminalControlRequested = true;
    this.terminalTakenBack = false;
    this.terminalControlState = 'starting';
    this.terminalError = '';
    this.sendTerminalSubscribe(false, true);
  }

  private retireTerminalInput(): void {
    this.textControlLease++;
    this.textKeyBusy = false;
    // Fitted snapshots belong to the control grant. Read-only text mode continues
    // polling when the user merely turns keyboard permission on or off.
    if (!this.terminalTextMode) {
      this.screenPoll.invalidate();
      this.clearTerminalPollTimer();
    }
  }

  canUseFallbackKeys(): boolean {
    return this.canReadTerminal() && this.machineTrustedOnline() && this.sessionWritable() &&
      this.ownsTerminalSocket(true) &&
      canSendTerminalKeysFallback(this.terminalControlState as TerminalControlState, this.terminalControlRequested);
  }

  async sendTerminalFallbackKeys(keys: string[], text: string): Promise<boolean> {
    if (!this.canUseFallbackKeys() || this.hasPending(this.screenKeysPath()) || (!keys.length && !text)) return false;
    const safeKeys = keys.filter((key: string) => ['enter', 'esc', 'tab', 'backspace', 'up', 'down', 'left', 'right', 'ctrl+c', 'ctrl+d'].includes(key));
    if (keys.length && safeKeys.length !== keys.length) return false;
    const revision = this.revision, lease = this.textControlLease;
    const admitted = (): boolean => this.revision === revision && this.textControlLease === lease && this.canUseFallbackKeys();
    try {
      await this.request(this.screenKeysPath(), 'POST', Wire.payload(['keys', 'text'], [safeKeys as Object, text]), admitted);
      if (revision === this.revision && lease === this.textControlLease && this.canUseFallbackKeys()) {
        this.pollTerminal();
      }
      return true;
    } catch (error) {
      if (revision === this.revision && this.current()) {
        this.terminalError = this.message(error as Error);
        if (this.hasPending(this.screenKeysPath())) this.setTerminalControl(false);
      }
      return false;
    }
  }

  resizeTerminal(cols: number, rows: number): void {
    if (!Number.isFinite(cols) || !Number.isFinite(rows)) return;
    const nextCols = Math.max(TERMINAL_COLS_MIN, Math.min(TERMINAL_COLS_MAX, Math.floor(cols)));
    const nextRows = Math.max(TERMINAL_ROWS_MIN, Math.min(TERMINAL_ROWS_MAX, Math.floor(rows)));
    if (nextCols === this.terminalCols && nextRows === this.terminalRows) return;
    this.terminalCols = nextCols; this.terminalRows = nextRows;
    if (!this.terminalTextMode && this.terminalControlRequested && ['active', 'starting'].includes(this.terminalControlState) &&
      this.canControlTerminal() && this.ownsTerminalSocket(true)) {
      const control = Wire.payload(['cols', 'rows'], [nextCols, nextRows]);
      const body = Wire.payload(['type', 'machine_id', 'session_id', 'control'], ['terminal_input', this.machineId, this.sessionId, control]);
      this.sendSocket(body, this.terminalSocket);
    }
  }

  async submitTerminalInput(text: string): Promise<boolean> {
    if (!text || !this.terminalControlRequested || this.terminalControlState !== 'active' || !this.canControlTerminal()) return false;
    if (this.terminalTextMode) return this.sendTextModeKeys(['enter'], text);
    this.sendTerminalText(text);
    this.sendTerminalKey('enter');
    return true;
  }

  private async sendTextModeKeys(keys: string[], text: string): Promise<boolean> {
    const revision = this.revision, lease = this.textControlLease;
    // Check outstanding writes before the repository journals this request as pending.
    if (!this.terminalTextMode || this.textKeyBusy || !this.terminalControlRequested || !this.canControlTerminal()) return false;
    const admitted = (): boolean => this.revision === revision && this.textControlLease === lease && this.terminalTextMode &&
      this.terminalControlRequested && this.ownsTerminalSocket(true) && this.canReadTerminal() &&
      this.machineTrustedOnline() && this.sessionWritable();
    this.textKeyBusy = true;
    try {
      await this.request(this.screenKeysPath(), 'POST', Wire.payload(['keys', 'text'], [keys as Object, text]), admitted);
      return true;
    } catch (error) {
      if (revision === this.revision && this.current()) {
        this.terminalError = this.message(error as Error);
        if (this.hasPending(this.screenKeysPath())) this.setTerminalControl(false);
      }
      return false;
    } finally { if (revision === this.revision) this.textKeyBusy = false; }
  }

  sendTerminalText(text: string): void {
    if (!text || !this.current() || !this.visible || this.tab !== 2) return;
    if (this.terminalControlState === 'fitted') {
      void this.sendTerminalFallbackKeys(['enter'], text);
      return;
    }
    if (this.terminalTextMode || this.terminalControlState !== 'active' || !this.terminalControlRequested ||
      !this.model?.connected || !this.connectionReady) return;
    let terminalBytes = text;
    if (/\n/.test(text)) terminalBytes = '\u001b[200~' + text.replace(/\r\n/g, '\n').replace(/\n/g, '\r') + '\u001b[201~';
    this.sendTerminalBytes(terminalBytes);
  }

  private sendTerminalBytes(text: string): void {
    if (this.terminalTextMode || this.terminalControlState !== 'active' || !this.terminalControlRequested || !text ||
      !this.canControlTerminal() || !this.ownsTerminalSocket(true)) return;
    const body = Wire.payload(['type', 'machine_id', 'session_id', 'text'], ['terminal_input', this.machineId, this.sessionId, text]);
    this.sendSocket(body, this.terminalSocket);
  }

  sendTerminalKey(key: string): void {
    if (this.terminalTextMode) {
      const snapshotKey = key === 'escape' ? 'esc' : key.replace('ctrl_', 'ctrl+');
      if (['enter', 'tab', 'esc', 'backspace', 'up', 'down', 'left', 'right', 'ctrl+c', 'ctrl+d'].includes(snapshotKey))
        this.sendTextModeKeys([snapshotKey], '');
      return;
    }
    if (this.terminalControlState === 'fitted') {
      const mapped = key === 'escape' ? 'esc' : key === 'ctrl_c' ? 'ctrl+c' : key === 'ctrl_d' ? 'ctrl+d' : key;
      void this.sendTerminalFallbackKeys([mapped], '');
      return;
    }
    let text: string = '';
    switch (key) {
      case 'enter': text = '\r'; break;
      case 'tab': text = '\t'; break;
      case 'escape': text = '\u001b'; break;
      case 'backspace': text = '\u007f'; break;
      case 'up': text = '\u001b[A'; break;
      case 'down': text = '\u001b[B'; break;
      case 'right': text = '\u001b[C'; break;
      case 'left': text = '\u001b[D'; break;
      case 'ctrl_c': text = '\u0003'; break;
      case 'ctrl_d': text = '\u0004'; break;
      default: break;
    }
    if (text) this.sendTerminalBytes(text);
  }

  private applyTerminalSnapshot(snapshot: TerminalSubscriptionSnapshot): void {
    if (snapshot.cols > 0 && snapshot.rows > 0 && snapshot.grid.length > 0) {
      this.terminalGridCols = Math.max(1, Math.min(TERMINAL_COLS_MAX, snapshot.cols));
      this.terminalGridRows = Math.max(1, Math.min(TERMINAL_ROWS_MAX, snapshot.rows));
      this.terminalGrid = snapshot.grid;
      this.terminalCursorColumn = snapshot.cursorColumn;
      this.terminalCursorRow = snapshot.cursorRow;
      this.savedCursorColumn = snapshot.savedCursorColumn;
      this.savedCursorRow = snapshot.savedCursorRow;
      this.terminalEscape = snapshot.escape;
      this.terminalCsi = snapshot.csi;
      this.terminalOscEscape = snapshot.oscEscape;
      this.terminalPending = snapshot.pending.slice();
    }
    this.terminalEpoch = snapshot.epoch;
    this.terminalSeq = snapshot.seq;
    const text = snapshot.text || (snapshot.grid.length > 0 ? this.renderTerminal() : '');
    if (text) {
      this.publishTerminalText(text);
      this.terminalError = '';
    }
  }

  private publishSharedTerminal(text: string): void {
    const socket = this.terminalSocket;
    if (!socket || this.workspaceSocket() !== socket) return;
    WorkspaceSubscriptions.forSocket(socket).publishTerminal(this, this.machineId, this.sessionId, {
      epoch: this.terminalEpoch,
      seq: this.terminalSeq,
      cols: this.terminalGridCols,
      rows: this.terminalGridRows,
      cursorColumn: this.terminalCursorColumn,
      cursorRow: this.terminalCursorRow,
      savedCursorColumn: this.savedCursorColumn,
      savedCursorRow: this.savedCursorRow,
      escape: this.terminalEscape,
      csi: this.terminalCsi,
      oscEscape: this.terminalOscEscape,
      pending: this.terminalPending,
      grid: this.terminalGrid,
      text: text,
      fitted: this.terminalControlState === 'fitted'
    });
  }

  private async refreshSharedTerminalScreen(keepPollingWhileFitted: boolean = false): Promise<void> {
    if (!this.visible || this.tab !== 2 || !this.current() || !this.connectionReady || !this.canReadTerminal() || this.screenPoll.busy) return;
    const revision = this.revision, target = this.ownerTarget, socket = this.terminalSocket;
    if (!socket || this.workspaceSocket() !== socket) return;
    const ticket = this.screenPoll.begin();
    const current = (): boolean => this.screenPoll.owns(ticket) && this.activeRevision(revision, target, 2) &&
      this.canReadTerminal() && this.terminalSocket === socket && this.workspaceSocket() === socket;
    try {
      const result = await this.request('/api/v1/sessions/' + segment(this.machineId) + '/' + segment(this.sessionId) +
        '/screen?lines=60&source=visible', 'GET', {}, current);
      if (current()) {
        this.publishTerminalText(Wire.text(result, 'text'));
        if (!this.terminalTakenBack) this.terminalError = '';
      }
    } catch (error) {
      if (current()) this.terminalError = this.message(error as Error);
    } finally {
      const again = current() && keepPollingWhileFitted &&
        WorkspaceSubscriptions.forSocket(socket).terminalSnapshot(this.machineId, this.sessionId)?.fitted === true &&
        !WorkspaceSubscriptions.forSocket(socket).canControl(this, this.machineId, this.sessionId);
      if (this.screenPoll.finish(ticket) && again) {
        const timer: number = setTimeout(() => {
          if (this.terminalPollTimer !== timer) return;
          this.terminalPollTimer = -1;
          void this.refreshSharedTerminalScreen(true);
        }, 1000);
        this.terminalPollTimer = timer;
      }
    }
  }

  private sendTerminalSubscribe(continuing: boolean, takeover: boolean): void {
    if (!this.current() || !this.visible || this.tab !== 2 || !this.model?.connected || !this.connectionReady) return;
    const socket = this.workspaceSocket();
    if (!socket) { this.terminalError = 'offline'; return; }
    const channel = WorkspaceSubscriptions.forSocket(socket);
    if (this.terminalSocket && this.terminalSocket !== socket) {
      WorkspaceSubscriptions.forSocket(this.terminalSocket).leaveTerminal(this, this.machineId, this.sessionId);
      if (!channel.canControl(this, this.machineId, this.sessionId)) {
        this.retireTerminalInput();
        this.terminalControlRequested = false;
        this.terminalControlState = 'off';
        this.terminalFitted = false;
        this.terminalFitCols = 0;
        this.terminalFitRows = 0;
      }
    }
    const features = this.model.features || [];
    this.terminalAskedFit = this.terminalControlRequested && features.includes('terminal_control') && features.includes('terminal_fit');
    const payload = buildTerminalSubscribePayload({
      machineId: this.machineId,
      sessionId: this.sessionId,
      controlRequested: this.terminalControlRequested,
      cols: this.terminalCols,
      rows: this.terminalRows,
      takeover,
      continuing,
      epoch: this.terminalEpoch,
      seq: this.terminalSeq,
      features
    });
    this.terminalSocket = socket;
    this.terminalSubscribed = true;
    if (channel.joinTerminal(this, this.machineId, this.sessionId, this.terminalControlRequested)) {
      this.sendSocket(payload, socket);
      return;
    }
    // A second viewer cannot send read-only subscribe without relinquishing the controller's grant.
    const snapshot = channel.terminalSnapshot(this.machineId, this.sessionId);
    if (snapshot) this.applyTerminalSnapshot(snapshot);
    if (!snapshot || (!snapshot.text && !snapshot.grid.length) || snapshot.fitted) {
      void this.refreshSharedTerminalScreen(snapshot?.fitted === true);
    }
  }

  private sendSocket(body: Record<string, Object>, expectedSocket?: HubTransport): void {
    const socket = this.workspaceSocket();
    if (!this.current() || !socket || (expectedSocket && socket !== expectedSocket)) { this.terminalError = 'offline'; return; }
    try { socket.send(JSON.stringify(body)); }
    catch (error) { this.terminalError = this.message(error as Error); }
  }

  private clearTerminalPollTimer(): void {
    if (this.terminalPollTimer !== -1) clearTimeout(this.terminalPollTimer);
    this.terminalPollTimer = -1;
  }

  private releaseTerminal(send: boolean): void {
    const socket = this.terminalSocket;
    this.terminalSocket = undefined;
    const action = socket ? WorkspaceSubscriptions.forSocket(socket).leaveTerminal(this, this.machineId, this.sessionId) : '';
    if (action && socket && send && this.terminalSubscribed && this.workspaceSocket() === socket) {
      const body = Wire.payload(['type', 'machine_id', 'session_id'], [action, this.machineId, this.sessionId]);
      try { socket.send(JSON.stringify(body)); }
      catch (error) { this.terminalError = this.message(error as Error); }
    }
    this.terminalTextMode = false;
    this.retireTerminalInput();
    this.terminalSubscribed = false;
    this.terminalAskedFit = false;
    this.terminalControlRequested = false;
    this.terminalControlState = 'off';
    this.terminalFitted = false;
    this.terminalFitCols = 0;
    this.terminalFitRows = 0;
    this.terminalTakenBack = false;
  }

  private beginTerminalPoll(): void {
    if (this.terminalTextMode || this.terminalControlState === 'fitted') return;
    this.retireTerminalInput();
    this.terminalSocket = this.workspaceSocket();
    this.terminalTextMode = true;
    this.terminalControlRequested = false;
    this.terminalControlState = 'off';
    this.terminalEpoch = '';
    this.terminalSeq = 0;
    this.pollTerminal();
  }

  setTerminalRenderVisible(shown: boolean): void {
    const result = this.terminalRenderPause.setVisible(shown);
    if (result.dirty) {
      this.terminalText = this.renderTerminal();
    } else if (result.flushed && result.frame !== undefined) {
      this.terminalText = result.frame;
    }
  }

  private publishTerminalText(text: string): void {
    if (this.terminalRenderPause.pushFrame(text)) {
      this.terminalText = text;
    }
  }

  // Text mode and a terminal fitted to the phone both read the visible screen instead of the stream.
  private snapshotTerminal(): boolean { return this.terminalTextMode || this.terminalControlState === 'fitted'; }

  private async pollTerminal(): Promise<void> {
    if (!this.snapshotTerminal() || this.screenPoll.busy || !this.visible || this.tab !== 2 || !this.current() || !this.connectionReady) return;
    const revision = this.revision, target = this.ownerTarget;
    if (!this.canReadTerminal()) { this.terminalError = 'session_tools_terminal_unavailable'; return; }
    this.clearTerminalPollTimer();
    const ticket = this.screenPoll.begin();
    const current = (): boolean => this.screenPoll.owns(ticket) && this.snapshotTerminal() &&
      this.activeRevision(revision, target, 2) && this.canReadTerminal();
    try {
      const result = await this.request('/api/v1/sessions/' + segment(this.machineId) + '/' + segment(this.sessionId) +
        '/screen?lines=60&source=visible', 'GET', {}, current);
      if (current()) {
        const text = Wire.text(result, 'text');
        this.publishTerminalText(text);
        this.publishSharedTerminal(text);
        if (!this.terminalTakenBack) this.terminalError = '';
      }
    } catch (error) {
      if (current()) this.terminalError = this.message(error as Error);
    } finally {
      const again = current();
      if (this.screenPoll.finish(ticket) && again) {
        const timer: number = setTimeout(() => {
          if (this.terminalPollTimer !== timer) return;
          this.terminalPollTimer = -1;
          void this.pollTerminal();
        }, 1000);
        this.terminalPollTimer = timer;
      }
    }
  }

  private receiveTerminal(event: Record<string, Object>): void {
    const error = Wire.text(event, 'error');
    if (error) {
      if (Wire.bool(event, 'unsupported')) {
        if (this.terminalAskedFit && this.terminalControlState === 'busy') {
          this.terminalFittable = true;
        }
        if (this.terminalControlState === 'fitted' || this.terminalFittable) {
          this.terminalFittable = true;
          this.pollTerminal();
          return;
        }
        this.beginTerminalPoll();
      } else {
        this.terminalError = error;
      }
      return;
    }
    const epoch = Wire.text(event, 'epoch'), seq = Wire.number(event, 'seq'), data = Wire.text(event, 'data');
    const full = Wire.bool(event, 'full');
    const cols = Wire.number(event, 'cols', this.terminalGridCols), rows = Wire.number(event, 'rows', this.terminalGridRows);
    if (!epoch || seq <= 0 || typeof event['data'] !== 'string') return;
    if (!full && epoch === this.terminalEpoch && seq <= this.terminalSeq) return;
    if (!full && (epoch !== this.terminalEpoch || seq !== this.terminalSeq + 1)) {
      this.terminalEpoch = ''; this.terminalSeq = 0;
      const socket = this.terminalSocket;
      if (socket && !WorkspaceSubscriptions.forSocket(socket).canControl(this, this.machineId, this.sessionId)) {
        const snapshot = WorkspaceSubscriptions.forSocket(socket).terminalSnapshot(this.machineId, this.sessionId);
        if (snapshot && snapshot.epoch === epoch && snapshot.seq === seq) {
          this.applyTerminalSnapshot(snapshot);
        } else {
          void this.refreshSharedTerminalScreen(snapshot?.fitted === true);
        }
        return;
      }
      this.sendTerminalSubscribe(false, false);
      return;
    }
    const bytes = decodedBase64(data);
    if (!bytes) { this.terminalError = 'invalid_terminal_frame'; return; }
    if (full || cols !== this.terminalGridCols || rows !== this.terminalGridRows) this.resetTerminalGrid(cols, rows);
    this.applyTerminalBytes(bytes);
    this.terminalEpoch = epoch; this.terminalSeq = seq;
    let rendered = '';
    if (this.terminalRenderPause.markDirty()) {
      rendered = this.renderTerminal();
      this.terminalText = rendered;
    }
    this.publishSharedTerminal(rendered);
    this.terminalError = '';
  }

  private resetTerminalGrid(cols: number, rows: number): void {
    this.terminalGridCols = Math.max(1, Math.min(TERMINAL_COLS_MAX, cols));
    this.terminalGridRows = Math.max(1, Math.min(TERMINAL_ROWS_MAX, rows));
    this.terminalGrid = blankGrid(this.terminalGridCols, this.terminalGridRows);
    this.terminalCursorColumn = 0; this.terminalCursorRow = 0;
    this.terminalEscape = 0; this.terminalCsi = ''; this.terminalOscEscape = false;
    this.terminalPending = new Uint8Array(0);
  }

  private applyTerminalBytes(bytes: Uint8Array): void {
    let joined = new Uint8Array(this.terminalPending.length + bytes.length);
    joined.set(this.terminalPending); joined.set(bytes, this.terminalPending.length);
    this.terminalPending = new Uint8Array(0);
    let text = '';
    for (let index = 0; index < joined.length;) {
      const point = codePointAt(joined, index);
      if (point.count === 0) { this.terminalPending = joined.slice(index); break; }
      text += point.text; index += point.count;
    }
    for (const char of text) this.consumeTerminalChar(char);
  }

  private consumeTerminalChar(char: string): void {
    const code = char.charCodeAt(0);
    if (this.terminalEscape === 3) {
      if (code === 7 || (this.terminalOscEscape && char === '\\')) { this.terminalEscape = 0; this.terminalOscEscape = false; }
      else this.terminalOscEscape = char === '\u001b';
      return;
    }
    if (this.terminalEscape === 1) {
      if (char === '[') { this.terminalEscape = 2; this.terminalCsi = ''; }
      else if (char === ']') { this.terminalEscape = 3; this.terminalOscEscape = false; }
      else this.terminalEscape = 0;
      return;
    }
    if (this.terminalEscape === 2) {
      if (code >= 0x40 && code <= 0x7e) {
        this.applyCsi(this.terminalCsi, char);
        this.terminalCsi = '';
        this.terminalEscape = 0;
      } else {
        this.terminalCsi += char;
      }
      return;
    }
    if (code === 0x1b) { this.terminalEscape = 1; return; }
    if (code === 13) { this.terminalCursorColumn = 0; return; }
    if (code === 10) { this.lineFeed(); return; }
    if (code === 8) { this.terminalCursorColumn = Math.max(0, this.terminalCursorColumn - 1); return; }
    if (code === 9) { this.terminalCursorColumn = Math.min(this.terminalGridCols - 1, (Math.floor(this.terminalCursorColumn / 8) + 1) * 8); return; }
    if (code < 32 || code === 127) return;
    if (this.terminalCursorRow < 0 || this.terminalCursorRow >= this.terminalGridRows) this.terminalCursorRow = Math.max(0, Math.min(this.terminalGridRows - 1, this.terminalCursorRow));
    if (this.terminalCursorColumn >= this.terminalGridCols) { this.terminalCursorColumn = 0; this.lineFeed(); }
    const cells = this.terminalGrid[this.terminalCursorRow];
    if (cells) cells[this.terminalCursorColumn] = char;
    this.terminalCursorColumn = Math.min(this.terminalGridCols, this.terminalCursorColumn + 1);
  }

  private applyCsi(parameters: string, final: string): void {
    if (final === 'm' || final === 'h' || final === 'l' || final === 'n' || final === 'c') return;
    if (!/^[0-9;]*$/.test(parameters)) return;
    const nums = parameters.split(';');
    const first = Number(nums[0]) || (final === 'J' || final === 'K' ? 0 : 1);
    const second = Number(nums[1]) || 1;
    if (final === 'J') {
      if (first === 2 || first === 3) this.terminalGrid = blankGrid(this.terminalGridCols, this.terminalGridRows);
      else if (first === 0) for (let row = this.terminalCursorRow; row < this.terminalGridRows; row++) {
        const start = row === this.terminalCursorRow ? this.terminalCursorColumn : 0;
        for (let col = start; col < this.terminalGridCols; col++) this.terminalGrid[row][col] = ' ';
      }
      return;
    }
    if (final === 'K') {
      const cells = this.terminalGrid[this.terminalCursorRow];
      if (!cells) return;
      const start = first === 1 ? 0 : first === 2 ? 0 : this.terminalCursorColumn;
      const end = first === 1 ? this.terminalCursorColumn : this.terminalGridCols - 1;
      for (let col = start; col <= end; col++) cells[col] = ' ';
      return;
    }
    if (final === 'H' || final === 'f') {
      this.terminalCursorRow = Math.max(0, Math.min(this.terminalGridRows - 1, first - 1));
      this.terminalCursorColumn = Math.max(0, Math.min(this.terminalGridCols - 1, second - 1));
      return;
    }
    if (final === 'A') this.terminalCursorRow = Math.max(0, this.terminalCursorRow - first);
    else if (final === 'B') this.terminalCursorRow = Math.min(this.terminalGridRows - 1, this.terminalCursorRow + first);
    else if (final === 'C') this.terminalCursorColumn = Math.min(this.terminalGridCols - 1, this.terminalCursorColumn + first);
    else if (final === 'D') this.terminalCursorColumn = Math.max(0, this.terminalCursorColumn - first);
    else if (final === 'G') this.terminalCursorColumn = Math.max(0, Math.min(this.terminalGridCols - 1, first - 1));
    else if (final === 'd') this.terminalCursorRow = Math.max(0, Math.min(this.terminalGridRows - 1, first - 1));
    else if (final === 's') { this.savedCursorColumn = this.terminalCursorColumn; this.savedCursorRow = this.terminalCursorRow; }
    else if (final === 'u') { this.terminalCursorColumn = this.savedCursorColumn; this.terminalCursorRow = this.savedCursorRow; }
  }

  private savedCursorColumn: number = 0;
  private savedCursorRow: number = 0;

  private lineFeed(): void {
    this.terminalCursorRow++;
    if (this.terminalCursorRow >= this.terminalGridRows) {
      this.terminalGrid.shift();
      const cells: string[] = [];
      for (let col = 0; col < this.terminalGridCols; col++) cells.push(' ');
      this.terminalGrid.push(cells);
      this.terminalCursorRow = this.terminalGridRows - 1;
    }
  }

  private renderTerminal(): string { return this.terminalGrid.map((row: string[]) => row.join('').replace(/ +$/, '')).join('\n'); }

  private message(error: Error): string {
    if (error instanceof HttpFailure && error.userMessage) return error.userMessage;
    const text = error.message || 'failed';
    return text === 'scope_changed' ? 'request_updated' : text;
  }

  private resetBusyState(): void {
    this.retireFileOperations();
    this.fileListEpoch++; this.fileReadEpoch++; this.fileGitEpoch++; this.resetFileFind();
    this.gitStashEpoch++; this.gitStashBusy=false; this.gitPrEpoch++; if (this.gitPrBusy) this.gitPrKey=''; this.gitPrBusy=false;
    this.gitStatusEpoch++; this.gitHistoryEpoch++; this.gitHistoryBusy=false; this.closeGitShow(); this.closeGitDiff();
    this.fileBusy = false; this.fileReadBusy = false; this.fileWriteBusy = false;
    this.gitBusy = false; this.gitDiffBusy = false; this.gitWriteBusy = false;
  }
}
