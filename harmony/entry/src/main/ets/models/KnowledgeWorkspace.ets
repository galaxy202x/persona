import { EditorRevision, EditorWrites } from '../core/EditorRevision.ts';
import type { ClientModel } from './ClientModel';
import type { ClientViewLease } from './ClientBootstrap';
import { ResourceRow, Wire } from './Wire';
import type { HubRepository } from './HubRepository';
import type {
  KBCorrectionPayload,
  KBRelationship,
  KBTrashEntry
} from '../core/KBCorrections';
import {
  ALL_KB_CORRECTION_KINDS,
  buildKBCorrectionWireBody,
  isKBAllowanceConfirmed,
  isKBRemovalConfirmed,
  kbAllowanceRelationship,
  kbAllowanceUpdate,
  kbDeleteProjectPath,
  kbEntryPath,
  kbRemovalRelationship,
  kbRemovalUpdate,
  kbTrashListPath,
  kbTrashRestorePath,
  parseKBTrashEntry,
  parseKBTrashList
} from '../core/KBCorrections';

const METADATA_FIELDS: string[] = ['importance', 'relevance', 'tags', 'project_kind', 'status'];
const KNOWLEDGE_KINDS: string[] = ['projects', 'topics', 'chats', 'people', 'docs', 'meetings', 'events', 'recordings'];

class KnowledgeOwner {
  root: ClientModel;
  rootGeneration: number;
  rootScope: string;
  rootManager: string;
  client: ClientModel;
  repository: HubRepository;
  generation: number;
  scope: string;
  manager: string;
  target: string;

  constructor(root: ClientModel, rootGeneration: number, rootScope: string, rootManager: string, client: ClientModel,
    repository: HubRepository, generation: number, scope: string, manager: string, target: string) {
    this.root = root; this.rootGeneration = rootGeneration; this.rootScope = rootScope; this.rootManager = rootManager;
    this.client = client; this.repository = repository; this.generation = generation; this.scope = scope;
    this.manager = manager; this.target = target;
  }
}

// The list encodes project duration and status as “short · active”; detail responses put those fields under meta.
export class KnowledgeListEntry {
  readonly priority: string;
  readonly relevance: number;
  readonly duration: string;
  readonly section: string;
  readonly tags: string[];
  readonly summary: string;
  readonly updated: string;

  constructor(row: ResourceRow) {
    const data = row.data(), meta = Wire.object(data, 'meta');
    const extra = Wire.text(data, 'extra').split('·').map((part: string) => part.trim());
    this.priority = Wire.text(data, 'importance') || Wire.text(meta, 'importance');
    this.relevance = Wire.number(data, 'relevance', Wire.number(meta, 'relevance'));
    this.tags = Wire.strings(data, 'tags').length ? Wire.strings(data, 'tags') : Wire.strings(meta, 'tags');
    this.summary = Wire.text(data, 'one_line') || row.detail;
    this.updated = Wire.text(data, 'updated') || Wire.text(data, 'started_at');
    this.duration = row.path === 'projects' ? extra[0] || Wire.text(meta, 'kind') : '';
    const status = extra[1] || Wire.text(meta, 'status') || row.state;
    this.section = row.path !== 'projects' ? 'all' : status === 'ignored' ? 'ignored' : status === 'done' ? 'done' :
      this.priority === 'P0' || this.priority === 'P1' ? 'focus' : 'active';
  }
}

export class KnowledgeSearchHit {
  entry: ResourceRow = new ResourceRow();
  count: number = 0;
  inName: boolean = false;
  hits: string[] = [];
}

export class KnowledgeDirectory {
  machine: string = '';
  path: string = '';
  label: string = '';
}

export interface KBTrashRestoreOutcome {
  restored?: KBTrashEntry;
  conflict: boolean;
  error: string;
}

function cleanTags(value: string): string[] {
  return value.split(/[\s,，]+/).map((tag: string) => tag.trim().replace(/^#/, '')).filter((tag: string) => !!tag);
}

function segment(value: string): string { return encodeURIComponent(value); }

function shortOperation(): string {
  return 'harmony-' + Date.now().toString(36) + '-' + Math.floor(Math.random() * 0x7fffffff).toString(36);
}

function objectPayload(keys: string[], values: Object[]): Record<string, Object> { return Wire.payload(keys, values); }

// Old editors saved the entire displayed form. A clean snapshot contributes no edits.
// Once field revisions exist they are the complete mask, including when the mask is empty.
function savedMetadata(data: Record<string, Object>, kind: string): Record<string, string> {
  const versions: Record<string, string> = {};
  const versioned = Wire.has(data, 'metadata_revisions');
  if (!Wire.bool(data, 'metadata_dirty', versioned || Wire.has(data, 'importance'))) return versions;
  const saved = Wire.object(data, 'metadata_revisions');
  for (const field of METADATA_FIELDS) {
    if (kind !== 'projects' && (field === 'project_kind' || field === 'status')) continue;
    if (typeof data[field] !== 'string') continue;
    // A dirty, unversioned record predates the mask. Keep the values the user can edit.
    const stamp = versioned ? Wire.text(saved, field).trim() : 'legacy';
    if (stamp) versions[field] = stamp;
  }
  return versions;
}

// Write only versioned fields. A later edit must never promote a clean value to a pending change.
function editorRecord(data: Record<string, Object>, versions: Record<string, string>): string {
  const fields = Object.keys(versions);
  const prompt = Wire.text(data, 'agent_prompt'), launcher = Wire.text(data, 'agent_launcher');
  if (!prompt && !launcher && fields.length === 0) return '';
  const record = objectPayload(['agent_prompt', 'agent_launcher', 'metadata_dirty'], [prompt, launcher, fields.length > 0]);
  if (fields.length > 0) record['metadata_revisions'] = versions;
  for (const field of fields) record[field] = data[field];
  return JSON.stringify(record);
}

function unsubmitted(dirty: Record<string, string>, acknowledged: Record<string, string>): Record<string, string> {
  const pending: Record<string, string> = {};
  for (const field of Object.keys(dirty)) {
    if (dirty[field] !== acknowledged[field]) pending[field] = dirty[field];
  }
  return pending;
}

// Serialize submissions per owner and entry, separately from local edits. A slow PUT must
// not block typing, but the next submit must see which revisions its predecessor consumed.
class KnowledgeMetadataWrites {
  private static readonly tails = new Map<string, Promise<void>>();

  // A confirmed PUT may be followed by a failed local CAS. Keep only its revision stamps,
  // scoped to this storage owner and epoch, so another save retries cleanup before sending.
  private static readonly receipts = new WeakMap<Object, Map<string, Record<string, string>>>();

  static async settle(owner: KnowledgeOwner, lease: ClientViewLease, key: string, kind: string,
    accepted?: Record<string, string>): Promise<Record<string, string>> {
    const storage = lease.storageOwner || owner.client;
    const address = JSON.stringify([owner.scope, key, lease.epoch]);
    let receipts = KnowledgeMetadataWrites.receipts.get(storage);
    if (accepted && !receipts) {
      receipts = new Map<string, Record<string, string>>();
      KnowledgeMetadataWrites.receipts.set(storage, receipts);
    }
    if (!receipts) return {};
    if (accepted) receipts.set(address, accepted);
    const confirmed = receipts.get(address);
    if (!confirmed) return {};
    await EditorWrites.patch(owner.scope, key, lease.valid, lease.read, lease.compareAndWrite, (raw: string): string => {
      const saved = Wire.parse(raw);
      return editorRecord(saved, unsubmitted(savedMetadata(saved, kind), confirmed));
    });
    receipts.delete(address);
    return confirmed;
  }

  static async run(scope: string, key: string, save: () => Promise<boolean>): Promise<boolean> {
    const address = JSON.stringify([scope, key]);
    const previous = KnowledgeMetadataWrites.tails.get(address) || Promise.resolve();
    const result = previous.then(save);
    const tail = result.then((): void => undefined, (): void => undefined);
    KnowledgeMetadataWrites.tails.set(address, tail);
    try {
      return await result;
    } finally {
      if (KnowledgeMetadataWrites.tails.get(address) === tail) KnowledgeMetadataWrites.tails.delete(address);
    }
  }
}

/** Native Knowledge list, search, detail and the existing user-owned actions. */
@ObservedV2
export class KnowledgeWorkspace {
  @Trace entries: ResourceRow[] = [];
  @Trace results: KnowledgeSearchHit[] = [];
  @Trace tags: string[] = [];
  @Trace kind: string = 'projects';
  @Trace tag: string = '';
  @Trace query: string = '';
  @Trace selected: ResourceRow = new ResourceRow();
  @Trace detail: Record<string, Object> = {};
  @Trace artifactsRaw: Record<string, Object> = {};
  @Trace artifactsLoaded: boolean = false;
  @Trace inboxItems: Record<string, Object>[] = [];
  @Trace matches: Record<string, Object>[] = [];
  @Trace supportsExpectedPinned:boolean = false;
  @Trace agents: ResourceRow[] = [];
  @Trace momentText: string = '';
  @Trace loading: boolean = false;
  @Trace busy: boolean = false;
  @Trace error: string = '';
  @Trace writeState: string = '';
  @Trace editOpen: boolean = false;
  @Trace editImportance: string = 'P2';
  @Trace editRelevance: string = '0';
  @Trace editTags: string = '';
  @Trace editProjectKind: string = 'short';
  @Trace editStatus: string = 'active';
  @Trace askDraft: string = '';
  @Trace agentDraft: string = '';
  @Trace agentLauncher: string = '';
  @Trace directoryTargets: KnowledgeDirectory[] = [];
  @Trace targetMachines: ResourceRow[] = [];
  @Trace selectedDirectory: number = 0;
  @Trace trashItems: KBTrashEntry[] = [];
  @Trace trashLoading: boolean = false;
  @Trace trashError: string = '';
  @Trace lastTrashedProject: KBTrashEntry | undefined = undefined;

  private client: ClientModel | undefined;
  private editorClient: ClientModel | undefined;
  private editorScope: string = '';
  private owner: string = '';
  private viewScope: string = '';
  private revision: number = 0;
  private readRevision: number = 0;
  private listRows: ResourceRow[] = [];
  private recordingPage: boolean = false;
  private transientMeetingList: boolean = false;
  private searchTimer: number = -1;
  private draftWrite: Promise<void> = Promise.resolve();
  private momentTarget: string = '';
  @Trace private editorDirty: boolean = false;
  private metadataRevisions: Record<string, string> = {};
  private persistedRevisions: Record<string, string> = {};
  private readonly metadataEdits: EditorRevision = new EditorRevision();
  private readonly promptEdits: EditorRevision = new EditorRevision();
  private readonly launcherEdits: EditorRevision = new EditorRevision();
  private detailInitialized: boolean = false;
  private artifactsKnownRev: number = -1;
  private artifactsReadSerial: number = 0;
  private trashSeq: number = 0;

  async open(client: ClientModel, row?: ResourceRow, seed: ResourceRow[] = [], initialKind: string = ''): Promise<void> {
    const revision = ++this.revision, readRevision = ++this.readRevision;
    if (this.searchTimer !== -1) clearTimeout(this.searchTimer);
    this.searchTimer = -1;
    this.client = client; this.editorClient = undefined; this.editorScope = ''; this.owner = row?.manager || client.profile.manager;
    this.viewScope = JSON.stringify([client.scope(), client.profile.manager, this.owner]);
    this.loading = true; this.busy = false; this.error = ''; this.writeState = ''; this.editOpen = false; this.editorDirty = false;
    this.metadataRevisions = {}; this.persistedRevisions = {};
    this.metadataEdits.reset(); this.promptEdits.reset(); this.launcherEdits.reset();
    this.detailInitialized = false;
    this.detail = {}; this.artifactsRaw = {}; this.artifactsLoaded = false; this.artifactsKnownRev = -1; this.artifactsReadSerial++;
    this.inboxItems = []; this.supportsExpectedPinned=false; this.matches = []; this.agents = []; this.momentText = ''; this.momentTarget = ''; this.results = []; this.entries = [];
    this.agentDraft = ''; this.agentLauncher = ''; this.directoryTargets = []; this.targetMachines = []; this.selectedDirectory = 0;
    this.tags = [];
    this.trashItems = []; this.trashLoading = false; this.trashError = ''; this.lastTrashedProject = undefined; this.trashSeq++;
    this.recordingPage = !row && initialKind === 'recordings';
    this.transientMeetingList = !row && initialKind === 'meetings';
    this.listRows = seed.slice();
    if (row) {
      this.selected = this.copyRow(row);
      this.kind = KNOWLEDGE_KINDS.includes(row.path) ? row.path : this.kind;
      const openedQuery = Wire.text(row.data(), 'opened_from_query');
      if (openedQuery) this.query = openedQuery;
    } else {
      this.selected = new ResourceRow();
    }
    let owner: KnowledgeOwner | undefined;
    try {
      owner = await this.capture(client, this.owner, row ? row.key() : 'list');
      if (!this.current(owner, revision) || !this.currentRead(revision, readRevision)) return;
      const saved = Wire.parse(await owner.client.loadView(this.recordingPage ? 'knowledge-recordings' : 'knowledge-workspace'));
      if (!this.current(owner, revision) || !this.currentRead(revision, readRevision)) return;
      if (!row) {
        if (KNOWLEDGE_KINDS.includes(initialKind)) { this.kind = initialKind; this.tag = ''; this.query = this.recordingPage ? Wire.text(saved, 'query') : ''; }
        else {
          this.kind = KNOWLEDGE_KINDS.includes(Wire.text(saved, 'kind')) ? Wire.text(saved, 'kind') : this.kind;
          if (this.kind === 'recordings' && !owner.client.demo) this.kind = 'meetings';
          this.tag = Wire.text(saved, 'tag'); this.query = Wire.text(saved, 'query');
        }
      }
      if (row) {
        await this.initializeDetail(owner, revision, row, readRevision);
        if (!this.current(owner, revision) || !this.currentRead(revision, readRevision)) return;
      } else {
        if (seed.length) this.entries = seed.map((item: ResourceRow) => this.copyRow(item));
        await this.load(owner, revision, readRevision);
      }
    } catch (failure) {
      if (this.currentRead(revision, readRevision) && (owner ? this.current(owner, revision) : this.currentRoot(client, revision))) this.error = this.errorCode(failure as Error);
    } finally {
      if (this.currentRead(revision, readRevision)) this.loading = false;
    }
  }

  hide(): void {
    this.revision++; this.readRevision++; this.client = undefined; this.editorClient = undefined; this.editorScope = ''; this.listRows = []; this.detail = {};
    this.artifactsRaw = {}; this.artifactsLoaded = false; this.artifactsKnownRev = -1; this.artifactsReadSerial++;
    this.inboxItems = []; this.supportsExpectedPinned=false; this.matches = []; this.agents = [];
    this.trashItems = []; this.trashLoading = false; this.trashError = ''; this.lastTrashedProject = undefined; this.trashSeq++;
    this.detailInitialized = false;
    if (this.searchTimer !== -1) clearTimeout(this.searchTimer);
    this.searchTimer = -1;
  }

  async refresh(): Promise<void> {
    const client = this.client;
    if (!client) return;
    const revision = this.revision, readRevision = ++this.readRevision, row = this.selected.id ? this.selected : undefined;
    this.loading = true;
    let owner: KnowledgeOwner | undefined;
    try {
      owner = await this.capture(client, row?.manager || this.owner, row ? row.key() : 'list');
      if (!this.current(owner, revision) || !this.currentRead(revision, readRevision)) return;
      if (row) {
        if (this.detailInitialized) await this.loadDetail(owner, revision, row, readRevision);
        else await this.initializeDetail(owner, revision, row, readRevision);
      } else await this.load(owner, revision, readRevision);
    } catch (failure) {
      if (this.currentRead(revision, readRevision) && (owner ? this.current(owner, revision) : this.currentRoot(client, revision))) this.error = this.errorCode(failure as Error);
    } finally { if (this.currentRead(revision, readRevision)) this.loading = false; }
  }

  setKind(kind: string): void {
    if (!KNOWLEDGE_KINDS.includes(kind) || kind === this.kind) return;
    this.invalidateListRead(); this.kind = kind; this.tag = ''; this.saveFilters(); this.refresh().catch(() => undefined);
  }

  setTag(tag: string): void {
    if (this.tag === tag) return;
    this.tag = tag;
    this.saveFilters();
    // Search spans all kinds and tags. Keep its in-flight results while remembering the list filter.
    if (!this.query.trim()) {
      this.invalidateListRead();
      this.refresh().catch(() => undefined);
    }
  }

  setQuery(query: string): void {
    this.invalidateListRead(); this.query = query;
    if (this.searchTimer !== -1) clearTimeout(this.searchTimer);
    this.saveFilters();
    this.searchTimer = setTimeout(() => { this.searchTimer = -1; this.refresh().catch(() => undefined); }, 280);
  }

  async openEntry(row: ResourceRow): Promise<ResourceRow> {
    const next = this.copyRow(row);
    if (this.query.trim()) { const data = next.data(); data['opened_from_query'] = this.query.trim(); next.raw = JSON.stringify(data); }
    return next;
  }

  beginEdit(): void {
    this.editOpen = true;
    if (this.editorDirty) return;
    this.loadMetadata({}, Wire.object(this.detail, 'meta'));
  }

  private metadataChanged(field: string): void {
    this.metadataEdits.edit();
    this.editorDirty = true;
    const patch: Record<string, string> = {};
    patch[field] = shortOperation();
    this.metadataRevisions[field] = patch[field];
    this.saveEditorLater('metadata', patch);
  }

  setEditImportance(value: string): void { if (['P0', 'P1', 'P2', 'P3'].includes(value)) { this.editImportance = value; this.metadataChanged('importance'); } }
  setEditRelevance(value: string): void { this.editRelevance = value; this.metadataChanged('relevance'); }
  setEditTags(value: string): void { this.editTags = value; this.metadataChanged('tags'); }
  setEditProjectKind(value: string): void {
    if (this.selected.path === 'projects' && ['short', 'long'].includes(value)) {
      this.editProjectKind = value; this.metadataChanged('project_kind');
    }
  }
  setEditStatus(value: string): void {
    if (this.selected.path === 'projects' && ['active', 'paused', 'done', 'ignored'].includes(value)) {
      this.editStatus = value; this.metadataChanged('status');
    }
  }
  setAgentDraft(value: string): void { this.promptEdits.edit(); this.agentDraft = value; this.saveEditorLater('prompt'); }
  setAgentLauncher(value: string): void { this.launcherEdits.edit(); this.agentLauncher = value; this.saveEditorLater('launcher'); }

  canSaveEdit(): boolean {
    const value = Number(this.editRelevance);
    return this.editorDirty && Number.isInteger(value) && value >= 0 && value <= 100 && ['P0', 'P1', 'P2', 'P3'].includes(this.editImportance) &&
      !this.busy && !['pending', 'unknown'].includes(this.writeState);
  }

  async saveEdit(): Promise<boolean> {
    const row = this.selected, client = this.client;
    if (!row.id || !client || !this.canSaveEdit()) return false;
    // kbwire.Update preserves omitted fields. Sending the entire form would
    // lock fields the owner never edited, including another window's changes.
    const fields = this.metadataRevisions;
    const body: Record<string, Object> = {};
    if (fields['importance']) body['importance'] = this.editImportance;
    if (fields['relevance']) body['relevance'] = Number(this.editRelevance);
    if (fields['tags']) body['tags'] = cleanTags(this.editTags);
    if (row.path === 'projects' && fields['status']) body['status'] = this.editStatus;
    if (row.path === 'projects' && fields['project_kind']) body['project_kind'] = this.editProjectKind;
    if (Object.keys(body).length === 0) return false;
    return this.updateEntry(body, true);
  }

  canEditFacts(): boolean {
    if (!this.selected.id || !this.client || this.busy || ['pending', 'unknown'].includes(this.writeState)) return false;
    if (this.selected.path === 'recordings') return this.supportsExpectedPinned;
    return ALL_KB_CORRECTION_KINDS.includes(this.selected.path) && Object.keys(this.detail).length > 0;
  }

  async saveFacts(value:string, expected:string):Promise<boolean> {
    if (!this.canEditFacts()) return false;
    const body = this.supportsExpectedPinned
      ? objectPayload(['pinned','expected_pinned'],[value.trim(),expected])
      : objectPayload(['pinned'],[value.trim()]);
    return this.updateEntry(body,false);
  }

  async applyCorrection(params: KBCorrectionPayload, targetKind: string = this.selected.path, targetId: string = this.selected.id): Promise<boolean> {
    if (!targetId || !ALL_KB_CORRECTION_KINDS.includes(targetKind) || !this.client || this.busy || ['pending', 'unknown'].includes(this.writeState)) {
      return false;
    }
    const body = buildKBCorrectionWireBody(params);
    if (Object.keys(body).length === 0) return false;
    if (targetKind === this.selected.path && targetId === this.selected.id) {
      return this.updateEntry(body, false);
    }
    const row = this.selected, client = this.client, revision = this.revision, targetKey = row.key();
    const path = kbEntryPath(targetKind, targetId);
    this.busy = true; this.error = ''; this.writeState = 'sending';
    let owner: KnowledgeOwner | undefined;
    try {
      owner = await this.capture(client, row.manager || this.owner, targetKey);
      if (!this.current(owner, revision) || this.selected.key() !== targetKey) return false;
      if (owner.client.operationBlocked(path)) { this.writeState = 'pending'; this.error = 'pending_action'; return false; }
      const admitted = owner;
      await owner.repository.call(path, 'PUT', body, shortOperation(), () => this.current(admitted, revision) && this.selected.key() === targetKey);
      if (!this.current(owner, revision) || this.selected.key() !== targetKey) return false;
      this.writeState = 'done';
      await this.reloadDetail(owner, revision, row);
      return true;
    } catch (failure) {
      if (this.revision === revision && this.client === client) {
        this.writeState = this.unknownWrite(failure as Error);
        this.error = this.errorCode(failure as Error);
      }
      return false;
    } finally { if (this.revision === revision && this.client === client) this.busy = false; }
  }

  relationshipForLink(linkedEntry: Record<string, Object>): KBRelationship | null {
    return kbRemovalRelationship(this.detail, this.selected.title || this.selected.id, linkedEntry);
  }

  async removeLink(rel: KBRelationship, lockLists: boolean = false): Promise<boolean> {
    const client = this.client, row = this.selected;
    if (!client || !row.id) return false;
    const saved = await this.applyCorrection(kbRemovalUpdate(rel, lockLists), rel.target.kind, rel.target.canonicalID);
    if (!saved) return false;
    try {
      const owner = await this.capture(client, row.manager || this.owner, row.key());
      if (!this.current(owner, this.revision)) return true;
      const otherRaw = await owner.repository.call(kbEntryPath(rel.second.kind, rel.second.canonicalID));
      const otherDetail = Wire.object(otherRaw, 'detail');
      const firstOk = rel.first.kind === this.selected.path && rel.first.canonicalID === this.selected.id ? this.detail : undefined;
      if (firstOk && Object.keys(otherDetail).length > 0 && !isKBRemovalConfirmed(rel, firstOk, otherDetail, lockLists)) {
        // Reload still completed; report only if the server itself kept provenance link.
        return true;
      }
    } catch (_) { /* Best-effort second-end check */ }
    return true;
  }

  async allowLink(removedEntry: Record<string, Object>): Promise<boolean> {
    const rel = kbAllowanceRelationship(this.detail, this.selected.title || this.selected.id, removedEntry);
    if (!rel) return false;
    return this.allowLinkRelationship(rel);
  }

  async allowLinkRelationship(rel: KBRelationship): Promise<boolean> {
    const saved = await this.applyCorrection(kbAllowanceUpdate(rel), rel.target.kind, rel.target.canonicalID);
    if (!saved) return false;
    return isKBAllowanceConfirmed(rel, this.detail);
  }

  async removeAliases(aliases: string[], lockEntry: boolean = false): Promise<boolean> {
    const cleaned = aliases.map((item: string) => item.trim()).filter((item: string) => !!item);
    if (!cleaned.length) return false;
    const params: KBCorrectionPayload = lockEntry
      ? { remove_aliases: cleaned, lock: true }
      : { remove_aliases: cleaned };
    return this.applyCorrection(params);
  }

  canDeleteProject(): boolean {
    return this.selected.path === 'projects' && !!this.selected.id && !this.busy && !['pending', 'unknown', 'deleted'].includes(this.writeState);
  }

  async deleteProject(): Promise<KBTrashEntry | undefined> {
    const row = this.selected, client = this.client;
    if (!client || !this.canDeleteProject()) return undefined;
    const revision = this.revision, targetKey = row.key(), path = kbDeleteProjectPath(row.id);
    this.busy = true; this.writeState = 'sending'; this.error = '';
    let owner: KnowledgeOwner | undefined;
    try {
      owner = await this.capture(client, row.manager || this.owner, targetKey);
      if (!this.current(owner, revision) || this.selected.key() !== targetKey) return undefined;
      if (owner.client.operationBlocked(path)) { this.writeState = 'pending'; this.error = 'pending_action'; return undefined; }
      const raw = await owner.repository.call(path, 'DELETE', {}, shortOperation());
      if (!this.current(owner, revision) || this.selected.key() !== targetKey) return undefined;
      this.readRevision++; this.loading = false;
      this.trashSeq++; this.trashLoading = false;
      this.writeState = 'deleted';
      this.entries = this.entries.filter((item: ResourceRow) => item.key() !== targetKey);
      const parsed = parseKBTrashEntry(raw);
      const trashed: KBTrashEntry | undefined = parsed ? parsed : undefined;
      this.lastTrashedProject = trashed;
      return trashed;
    } catch (failure) {
      if (!owner || !this.current(owner, revision) || this.selected.key() !== targetKey) {
        if (!owner && this.revision === revision && this.client === client) { this.writeState = 'failed'; this.error = this.errorCode(failure as Error); }
        return undefined;
      }
      this.writeState = this.unknownWrite(failure as Error); this.error = this.errorCode(failure as Error);
      return undefined;
    } finally { if (this.revision === revision && this.client === client) this.busy = false; }
  }

  async loadTrash(): Promise<KBTrashEntry[]> {
    const client = this.client;
    if (!client) return [];
    const revision = this.revision, trashSeq = ++this.trashSeq;
    this.trashLoading = true; this.trashError = '';
    let owner: KnowledgeOwner | undefined;
    try {
      owner = await this.capture(client, this.owner, 'trash');
      if (!this.current(owner, revision) || this.trashSeq !== trashSeq) return [];
      const raw = await owner.repository.call(kbTrashListPath(), 'GET');
      if (!this.current(owner, revision) || this.trashSeq !== trashSeq) return [];
      const items = parseKBTrashList(raw);
      this.trashItems = items;
      return items;
    } catch (failure) {
      if (this.revision === revision && this.client === client && this.trashSeq === trashSeq) this.trashError = this.errorCode(failure as Error);
      return [];
    } finally { if (this.revision === revision && this.client === client && this.trashSeq === trashSeq) this.trashLoading = false; }
  }

  async restoreTrashedProject(id: string): Promise<KBTrashRestoreOutcome> {
    const client = this.client;
    if (!client || !id.trim()) return { conflict: false, error: 'offline' };
    if (this.busy) return { conflict: false, error: 'pending_action' };
    const revision = this.revision, path = kbTrashRestorePath(id);
    this.busy = true; this.trashError = '';
    let owner: KnowledgeOwner | undefined;
    try {
      owner = await this.capture(client, this.owner, 'trash');
      if (!this.current(owner, revision)) return { conflict: false, error: 'request_updated' };
      const raw = await owner.repository.call(path, 'POST', {}, shortOperation());
      if (!this.current(owner, revision)) return { conflict: false, error: 'request_updated' };
      this.trashSeq++; this.trashLoading = false;
      const parsed = parseKBTrashEntry(raw);
      const restored: KBTrashEntry | undefined = parsed ? parsed : undefined;
      this.trashItems = this.trashItems.filter((item: KBTrashEntry) => item.id !== id);
      if (this.lastTrashedProject?.id === id) this.lastTrashedProject = undefined;
      if (!this.selected.id && this.kind === 'projects') {
        void this.refresh();
      }
      return { restored, conflict: false, error: '' };
    } catch (failure) {
      const status = Wire.number(failure as Object as Record<string, Object>, 'status');
      const code = this.errorCode(failure as Error);
      if (status === 409) {
        if (this.revision === revision && this.client === client) this.trashError = 'kb_project_restore_conflict';
        return { conflict: true, error: 'kb_project_restore_conflict' };
      }
      if (this.revision === revision && this.client === client) this.trashError = code;
      return { conflict: false, error: code };
    } finally { if (this.revision === revision && this.client === client) this.busy = false; }
  }

  private consumeMetadata(versions: Record<string, string>): void {
    this.metadataRevisions = unsubmitted(this.metadataRevisions, versions);
    this.persistedRevisions = unsubmitted(this.persistedRevisions, versions);
    this.editorDirty = Object.keys(this.metadataRevisions).length > 0;
  }

  private async commitMetadata(owner: KnowledgeOwner, revision: number, row: ResourceRow, path: string,
    body: Record<string, Object>, submitted: Record<string, string>): Promise<boolean> {
    const key = this.draftKey(row);
    const active = (): boolean => this.current(owner, revision) && this.selected.key() === row.key() &&
      this.editorScope === owner.scope;
    if (!active()) throw new Error('request_updated');
    const lease = owner.client.captureView(key);
    await this.draftWrite;
    const recovered = await KnowledgeMetadataWrites.settle(owner, lease, key, row.path);
    if (!active() || !lease.valid()) throw new Error('request_updated');
    this.consumeMetadata(recovered);
    const retry: Record<string, string> = {};
    for (const field of Object.keys(submitted)) {
      const version = submitted[field];
      if (this.metadataRevisions[field] === version && this.persistedRevisions[field] !== version) retry[field] = version;
    }
    if (Object.keys(retry).length) {
      this.saveEditorLater('metadata', retry, true);
      await this.draftWrite;
    }
    await EditorWrites.wait(owner.scope, key);
    const draft = Wire.parse(await lease.read());
    if (!active() || !lease.valid()) throw new Error('request_updated');

    const current = savedMetadata(draft, row.path), values = this.dirtyMetadata();
    const payload: Record<string, Object> = {}, obsolete: Record<string, string> = {};
    for (const field of Object.keys(submitted)) {
      const version = submitted[field];
      if (this.metadataRevisions[field] !== version) continue;
      if (current[field] === version && values[field] === draft[field]) {
        payload[field] = body[field];
      } else if (this.persistedRevisions[field] === version) {
        // A sibling consumed or replaced this revision. It has no claim on other fields.
        obsolete[field] = version;
      } else {
        // A failed local write is not proof that another window consumed this edit.
        throw new Error('storage_unavailable');
      }
    }
    this.consumeMetadata(obsolete);
    if (!Object.keys(payload).length) return Object.keys(submitted).some((field: string): boolean => recovered[field] === submitted[field]);
    if (owner.client.operationBlocked(path)) throw new Error('pending_action');
    const admit = (): boolean => active() && lease.valid();
    // A successful kb.update returns the entry ID, optionally with per-field rejections.
    // Keep the explicit legacy OK response, but never settle a missing or unrelated receipt.
    const receipt = (reply: Record<string, Object>): boolean => {
      if (Wire.has(reply, 'id') ? Wire.text(reply, 'id') !== row.id : reply['ok'] !== true) return false;
      if (Wire.has(reply, 'ignored') && !Array.isArray(reply['ignored'])) return false;
      return Wire.rows(reply, 'ignored').every((item: Record<string, Object>): boolean =>
        Wire.has(payload, Wire.text(item, 'field')));
    };
    const result = await owner.repository.call(path, 'PUT', payload, shortOperation(), admit, false, receipt);
    if (!lease.valid()) throw new Error('request_updated');
    if (Wire.has(result, 'ok') && result['ok'] !== true) throw new Error('knowledge_request_failed');
    if (!receipt(result)) throw new Error('result_unknown');
    const ignored = new Set<string>();
    for (const item of Wire.rows(result, 'ignored')) {
      ignored.add(Wire.text(item, 'field'));
    }
    const acknowledged: Record<string, string> = {};
    for (const field of Object.keys(payload)) {
      if (!ignored.has(field)) acknowledged[field] = submitted[field];
    }
    // Commit the receipt to the captured entry before any detail reload, even if the socket
    // reconnected while the PUT completed. Preserve a newer edit (including A -> B -> A)
    // and a prompt or launcher typed while the PUT was in flight.
    if (Object.keys(acknowledged).length) {
      await KnowledgeMetadataWrites.settle(owner, lease, key, row.path, acknowledged);
      if (active() || (this.revision === revision && this.client === owner.root &&
        this.selected.key() === row.key() && this.editorScope === owner.scope &&
        owner.client.scope() === owner.scope && lease.valid())) {
        this.consumeMetadata(acknowledged);
      }
    }
    if (!owner.client.owns(owner.generation, owner.scope)) throw new Error('request_updated');
    return Object.keys(acknowledged).length === Object.keys(payload).length;
  }

  private async updateEntry(body:Record<string,Object>, metadata:boolean):Promise<boolean> {
    const row=this.selected, client=this.client;
    if (!client || !row.id) return false;
    const editorRevision=this.metadataEdits.capture(), revision=this.revision, targetKey=row.key(), ownerName=row.manager || this.owner;
    const submitted: Record<string, string> = {};
    if (metadata) {
      for (const field of Object.keys(body)) submitted[field] = this.metadataRevisions[field];
    }
    const path = '/api/v1/kb/' + segment(row.path) + '/' + segment(row.id);
    this.busy = true; this.error = ''; this.writeState = 'sending';
    let owner: KnowledgeOwner | undefined;
    try {
      owner = await this.capture(client, ownerName, targetKey);
      if (!this.current(owner, revision) || this.selected.key() !== targetKey) return false;
      // A previous metadata save can still own the journal entry. Check it inside the queue.
      if (!metadata && owner.client.operationBlocked(path)) { this.writeState = 'pending'; this.error = 'pending_action'; return false; }
      const admitted = owner;
      let complete = true;
      if (metadata) {
        complete = await KnowledgeMetadataWrites.run(owner.scope, this.draftKey(row), (): Promise<boolean> =>
          this.commitMetadata(admitted, revision, row, path, body, submitted));
      } else {
        await owner.repository.call(path, 'PUT', body, shortOperation(), () => this.current(admitted,revision) && this.selected.key()===targetKey);
      }
      if (!this.current(owner, revision) || this.selected.key() !== targetKey) return false;
      this.writeState = complete ? 'done' : 'failed';
      if (metadata && !this.editorDirty && this.metadataEdits.consume(editorRevision)) this.editOpen = false;
      // An acknowledged save stays acknowledged if reading its new value back fails.
      await this.reloadDetail(owner, revision, row);
      if (!complete && this.current(owner, revision) && this.selected.key() === targetKey && !this.error) {
        this.error = this.editorDirty ? 'knowledge_request_failed' : 'request_updated';
      }
      return complete;
    } catch (failure) {
      if (!owner || !this.current(owner, revision) || this.selected.key() !== targetKey) {
        if (!owner && this.revision === revision && this.client === client) { this.writeState = 'failed'; this.error = this.errorCode(failure as Error); }
        return false;
      }
      if (!metadata && Wire.number(failure as Object as Record<string,Object>,'status')===409) {
        this.writeState='failed';
        await this.reloadDetail(owner,revision,row);
        if (this.current(owner,revision) && this.selected.key()===targetKey && !this.error) this.error='phone_facts_changed';
        return false;
      }
      this.error = this.errorCode(failure as Error);
      this.writeState = this.unknownWrite(failure as Error);
      if (metadata && this.writeState === 'failed') {
        if (this.error === 'pending_action') this.writeState = 'pending';
        if (this.error === 'result_unknown') this.writeState = 'unknown';
      }
      return false;
    } finally { if (this.revision === revision && this.client === client) this.busy = false; }
  }

  canDeleteRecording(): boolean { return this.selected.path === 'recordings' && !this.busy && !['pending', 'unknown', 'deleted'].includes(this.writeState); }

  async deleteRecording(): Promise<boolean> {
    const row = this.selected, client = this.client;
    if (!client || !this.canDeleteRecording()) return false;
    const revision = this.revision, targetKey = row.key(), path = '/api/v1/recordings/' + segment(row.id);
    this.busy = true; this.writeState = 'sending'; this.error = '';
    let owner: KnowledgeOwner | undefined;
    try {
      owner = await this.capture(client, row.manager || this.owner, targetKey);
      if (!this.current(owner, revision) || this.selected.key() !== targetKey) return false;
      if (owner.client.operationBlocked(path)) { this.writeState = 'pending'; this.error = 'pending_action'; return false; }
      await owner.repository.call(path, 'DELETE', {}, shortOperation());
      if (!this.current(owner, revision) || this.selected.key() !== targetKey) return false;
      this.readRevision++; this.loading = false;
      this.writeState = 'deleted'; this.entries = this.entries.filter((item: ResourceRow) => item.key() !== targetKey);
      return true;
    } catch (failure) {
      if (!owner || !this.current(owner, revision) || this.selected.key() !== targetKey) {
        if (!owner && this.revision === revision && this.client === client) { this.writeState = 'failed'; this.error = this.errorCode(failure as Error); }
        return false;
      }
      this.writeState = this.unknownWrite(failure as Error); this.error = this.errorCode(failure as Error); return false;
    } finally { if (this.revision === revision && this.client === client) this.busy = false; }
  }

  async makeMinutes(): Promise<boolean> { return this.recordingWrite('minutes', objectPayload([], [])); }

  minutesState(): string {
    return Wire.text(Wire.object(this.detail, 'meta'), 'minutes_state');
  }

  minutesFailReason(): string {
    const raw = Wire.text(Wire.object(this.detail, 'meta'), 'minutes_fail_reason').trim().toLowerCase();
    if (!raw) return '';
    if (raw === 'truncated' || raw === 'timeout' || raw === 'refused' || raw === 'unusable') return raw;
    return 'unknown';
  }

  minutesMaterialsTruncated(): boolean {
    return Wire.bool(Wire.object(this.detail, 'minutes'), 'materials_truncated');
  }

  async addMinutesTodos(actionIds: string[]): Promise<boolean> {
    const minutes = Wire.object(this.detail, 'minutes'), version = Wire.number(minutes, 'version');
    if (version <= 0 || !actionIds.length) return false;
    return this.recordingWrite('minutes/todos', objectPayload(['version', 'actions'], [version, actionIds]));
  }

  askPersona(): Promise<ResourceRow | undefined> { return this.handoff('knowledge'); }

  async openMoment(id: string): Promise<string> {
    const client = this.client, row = this.selected;
    if (!client || !row.id || !id) throw new Error('request_updated');
    const revision = this.revision, owner = await this.capture(client, row.manager || this.owner, row.key());
    if (!this.current(owner, revision) || this.selected.key() !== row.key()) throw new Error('request_updated');
    this.momentTarget = id; this.momentText = '';
    const result = await owner.repository.call('/api/v1/kb/moments/' + segment(id));
    if (!this.current(owner, revision) || this.selected.key() !== row.key() || this.momentTarget !== id) throw new Error('request_updated');
    this.momentText = Wire.text(result, 'markdown');
    return this.momentText;
  }

  dispatchAgent(machine: ResourceRow, prompt: string, launcher: string): Promise<ResourceRow | undefined> {
    const row = this.selected, client = this.client, directory = this.directoryTargets[this.selectedDirectory];
    if (!client || row.path !== 'projects' || !directory || !this.canUseMachine(machine, row.manager || this.owner) || !prompt.trim()) return Promise.resolve(undefined);
    const revision = this.revision, targetKey = row.key(); this.busy = true; this.error = '';
    const context = this.structuredContext(row, 'knowledge');
    const message = context + '\n\n' + prompt.trim();
    const ownerName = row.manager || this.owner;
    return this.dispatchAgentOnOwner(client, ownerName, revision, targetKey, machine, directory.path, message, launcher);
  }

  prepareAgentTargets(machines: ResourceRow[]): void {
    const meta = Wire.object(this.detail, 'meta'), dirs = Wire.strings(meta, 'dirs'), choices: KnowledgeDirectory[] = [];
    dirs.forEach((raw: string) => {
      const colon = raw.indexOf(':');
      if (colon < 1 || colon === raw.length - 1) return;
      const machine = raw.slice(0, colon), path = raw.slice(colon + 1);
      if (!machines.some((row: ResourceRow) => row.id === machine && this.canUseMachine(row, this.owner))) return;
      const target = new KnowledgeDirectory(); target.machine = machine; target.path = path; target.label = machine + ' · ' + path;
      if (!choices.some((item: KnowledgeDirectory) => item.machine === machine && item.path === path)) choices.push(target);
    });
    this.directoryTargets = choices; this.selectedDirectory = 0;
  }

  machineForDirectory(machines: ResourceRow[]): ResourceRow | undefined {
    const selected = this.directoryTargets[this.selectedDirectory];
    return selected ? machines.find((row: ResourceRow) => row.id === selected.machine && this.canUseMachine(row, this.owner)) : undefined;
  }

  canUseMachine(machine: ResourceRow, manager: string = this.owner): boolean {
    const data = machine.data(), trust = Wire.text(data, 'trust');
    return machine.kind === 'machine' && machine.id.length > 0 && (!machine.manager || machine.manager === manager) &&
      Wire.bool(data, 'online') && ['personal', 'work'].includes(trust) && !Wire.bool(data, 'pending') && !Wire.bool(data, 'pending_confirm');
  }

  private async recordingWrite(action: string, body: Record<string, Object>): Promise<boolean> {
    const row = this.selected, client = this.client;
    if (!client || row.path !== 'recordings' || this.busy || ['pending', 'unknown', 'deleted'].includes(this.writeState)) return false;
    const revision = this.revision, key = row.key(), path = '/api/v1/recordings/' + segment(row.id) + '/' + action;
    this.busy = true; this.writeState = 'sending'; this.error = '';
    let owner: KnowledgeOwner | undefined;
    try {
      owner = await this.capture(client, row.manager || this.owner, key);
      if (!this.current(owner, revision) || this.selected.key() !== key) return false;
      if (owner.client.operationBlocked(path)) { this.writeState = 'pending'; this.error = 'pending_action'; return false; }
      await owner.repository.call(path, 'POST', body, shortOperation());
      if (!this.current(owner, revision) || this.selected.key() !== key) return false;
      this.writeState = 'done';
      await this.reloadDetail(owner, revision, row);
      return true;
    } catch (failure) {
      if (!owner || !this.current(owner, revision) || this.selected.key() !== key) {
        if (!owner && this.revision === revision && this.client === client) { this.writeState = 'failed'; this.error = this.errorCode(failure as Error); }
        return false;
      }
      this.writeState = this.unknownWrite(failure as Error); this.error = this.errorCode(failure as Error); return false;
    } finally { if (this.revision === revision && this.client === client) this.busy = false; }
  }

  private async handoff(kind: string): Promise<ResourceRow | undefined> {
    const client = this.client, row = this.selected;
    if (!client || !row.id || this.busy) return undefined;
    const revision = this.revision, targetKey = row.key();
    this.busy = true; this.error = '';
    let owner: KnowledgeOwner | undefined;
    try {
      owner = await this.capture(client, row.manager || this.owner, targetKey);
      if (!this.current(owner, revision) || this.selected.key() !== targetKey) return undefined;
      const target = await owner.client.handoff(row);
      if (!this.current(owner, revision) || this.selected.key() !== targetKey) return undefined;
      // `handoff` stores the structured entry reference on that manager's main-chat draft; no message is sent here.
      return target;
    } catch (failure) {
      if (owner && this.current(owner, revision)) this.error = this.errorCode(failure as Error);
      else if (!owner && this.revision === revision && this.client === client) this.error = this.errorCode(failure as Error);
      return undefined;
    } finally { if (this.revision === revision && this.client === client) this.busy = false; }
  }

  private async dispatchAgentOnOwner(client: ClientModel, manager: string, revision: number, targetKey: string, machine: ResourceRow,
    directory: string, prompt: string, launcher: string): Promise<ResourceRow | undefined> {
    let owner: KnowledgeOwner | undefined;
    try {
      owner = await this.capture(client, manager, targetKey);
      if (!this.current(owner, revision) || this.selected.key() !== targetKey || !this.canUseMachine(machine, manager)) return undefined;
      const created = await owner.client.createAgent(prompt, machine, directory, launcher.trim());
      if (!this.current(owner, revision) || this.selected.key() !== targetKey) return undefined;
      this.busy = false; return created;
    } catch (failure) {
      if (owner && this.current(owner, revision)) this.error = this.errorCode(failure as Error);
      if (this.revision === revision && this.client === client) this.busy = false;
      return undefined;
    }
  }

  private async load(owner: KnowledgeOwner, revision: number, readRevision: number): Promise<void> {
    const kind = this.kind, tag = this.tag, query = this.query.trim();
    if (query) {
      await this.loadSearch(owner, revision, readRevision, query); return;
    }
    const suffix = tag ? '?tag=' + segment(tag) : '';
    if (kind === 'meetings' || this.recordingPage) {
      const both = await Promise.all([owner.repository.call('/api/v1/kb/meetings' + suffix),
        owner.repository.call('/api/v1/kb/recordings' + suffix)]);
      if (!this.current(owner, revision) || !this.currentRead(revision, readRevision)) return;
      const imported = Wire.rows(both[0], 'items').map((item: Record<string,Object>) => this.entryRow(item,owner.manager,'meetings'));
      const recordings = Wire.rows(both[1], 'items').map((item: Record<string,Object>) => this.entryRow(item,owner.manager,'recordings'));
      const replaced = new Set<string>(), byMeeting = new Map<string,ResourceRow>();
      for (const row of imported) {
        const key = JSON.stringify([row.manager,row.id]);
        if (!byMeeting.has(key)) byMeeting.set(key,row);
      }
      for (const row of recordings) {
        const entry = row.data(), meetingId = Wire.text(entry,'meeting_id');
        const key = JSON.stringify([row.manager,meetingId]), original = meetingId ? byMeeting.get(key) : undefined;
        if (!original) continue;
        replaced.add(key);
        entry['imported_meeting'] = original.data();
        row.raw = JSON.stringify(entry);
      }
      const merged = imported.filter((row:ResourceRow) => !replaced.has(JSON.stringify([row.manager,row.id]))).concat(recordings);
      const when = new Map<ResourceRow,number>();
      for (const row of merged) {
        const stamp = Date.parse(Wire.text(row.data(),'updated'));
        when.set(row,Number.isFinite(stamp) ? stamp : 0);
      }
      this.entries = merged.sort((a:ResourceRow,b:ResourceRow) => (when.get(b) || 0) - (when.get(a) || 0));
      this.tags = Array.from(new Set<string>(Wire.strings(both[0],'tags').concat(Wire.strings(both[1],'tags'))));
    } else {
      const result = await owner.repository.call('/api/v1/kb/' + segment(kind) + suffix);
      if (!this.current(owner, revision) || !this.currentRead(revision, readRevision)) return;
      this.entries = Wire.rows(result,'items').map((data:Record<string,Object>) => this.entryRow(data,owner.manager,kind));
      this.tags = Wire.strings(result,'tags');
    }
    this.error = '';
  }

  private async loadSearch(owner: KnowledgeOwner, revision: number, readRevision: number, query: string): Promise<void> {
    const result = await owner.repository.call('/api/v1/kb-search?q=' + segment(query) + '&results=1');
    if (!this.current(owner, revision) || !this.currentRead(revision, readRevision)) return;
    const hits = Wire.rows(result, 'results').map((data: Record<string, Object>) => {
      const hit = new KnowledgeSearchHit(), entry = Wire.object(data, 'entry');
      hit.entry = this.entryRow(entry, owner.manager, Wire.text(entry, 'kind'));
      hit.count = Wire.number(data, 'count'); hit.inName = Wire.bool(data, 'in_name');
      hit.hits = Wire.rows(data, 'hits').map((item: Record<string, Object>) => Wire.text(item, 'line'));
      return hit;
    });
    this.results = this.recordingPage ? hits.filter((hit:KnowledgeSearchHit) => ['meetings','recordings'].includes(hit.entry.path)) : hits; this.error = '';
  }

  private async initializeDetail(owner: KnowledgeOwner, revision: number, row: ResourceRow, readRevision: number): Promise<void> {
    // Restore the local editor before the network fetch. Each field may have
    // received input while resolving the manager or reading the local record.
    if (!this.editorClient) {
      const key = this.draftKey(row);
      await EditorWrites.wait(owner.scope, key);
      if (!this.current(owner, revision) || !this.currentRead(revision, readRevision)) return;
      const draft = Wire.parse(await owner.client.loadView(key));
      if (!this.current(owner, revision) || !this.currentRead(revision, readRevision) || this.selected.key() !== row.key()) return;
      this.editorClient = owner.client; this.editorScope = owner.scope;
      const edits = this.metadataRevisions;
      if (this.metadataEdits.edited()) this.saveEditorLater('metadata', edits);
      const current = this.dirtyMetadata();
      const saved = savedMetadata(draft, row.path);
      for (const field of Object.keys(saved)) {
        this.persistedRevisions[field] = saved[field];
        if (!edits[field]) current[field] = draft[field];
      }
      for (const field of Object.keys(edits)) saved[field] = edits[field];
      this.metadataRevisions = saved;
      this.editorDirty = Object.keys(saved).length > 0;
      this.loadMetadata(current, Wire.object(this.detail, 'meta'));
      if (this.promptEdits.edited()) this.saveEditorLater('prompt');
      else this.agentDraft = Wire.text(draft, 'agent_prompt');
      if (this.launcherEdits.edited()) this.saveEditorLater('launcher');
      else this.agentLauncher = Wire.text(draft, 'agent_launcher');
    } else {
      if (owner.scope !== this.editorScope) throw new Error('request_updated');
      this.editorClient = owner.client;
    }
    await this.loadDetail(owner, revision, row, readRevision);
    if (!this.current(owner, revision) || !this.currentRead(revision, readRevision) || this.selected.key() !== row.key()) return;
    this.targetMachines = owner.client.machines.filter((machine: ResourceRow) => this.canUseMachine(machine, owner.manager));
    if (row.path === 'projects') this.prepareAgentTargets(this.targetMachines);
    this.detailInitialized = true;
  }

  private async loadDetail(owner: KnowledgeOwner, revision: number, row: ResourceRow, readRevision: number): Promise<void> {
    const q = Wire.text(row.data(), 'opened_from_query'), path = '/api/v1/kb/' + segment(row.path) + '/' + segment(row.id) +
      (q ? '?q=' + segment(q) : '');
    const result = await owner.repository.call(path);
    if (!this.current(owner, revision) || !this.currentRead(revision, readRevision) || this.selected.key() !== row.key()) return;
    const detail = Wire.object(result, 'detail');
    if (Wire.text(detail, 'id') !== row.id || Wire.text(detail, 'kind') !== row.path) throw new Error('request_updated');
    this.detail = detail;
    this.inboxItems = row.path === 'chats' ? Wire.rows(result, 'inbox') : [];
    this.supportsExpectedPinned = ALL_KB_CORRECTION_KINDS.includes(row.path) && Wire.bool(result, 'supports_expected_pinned');
    this.matches = Wire.rows(result, 'matches');
    this.agents = Wire.rows(result, 'agents').map((data: Record<string, Object>) => {
      const agent = ResourceRow.from(data, 'session'); agent.manager = owner.manager; return agent;
    });
    this.loadMetadata(this.dirtyMetadata(), Wire.object(detail, 'meta'));
    this.error = '';
    if (row.path === 'recordings') {
      await this.fetchRecordingArtifactsOnOwner(owner, revision, row, readRevision);
    } else {
      this.artifactsRaw = {};
      this.artifactsLoaded = false;
      this.artifactsKnownRev = -1;
    }
  }

  hasKnownArtifactsRevision(rev: number | undefined): boolean {
    return typeof rev === 'number' && Number.isFinite(rev) && rev >= 0 && this.artifactsKnownRev >= 0 && rev <= this.artifactsKnownRev;
  }

  async refreshRecordingArtifacts(recordingId: string = this.selected.id, nextRev?: number): Promise<boolean> {
    const client = this.client, row = this.selected;
    if (!client || row.path !== 'recordings' || !row.id) return false;
    const targetId = recordingId.trim();
    if (targetId && row.id.toLowerCase() !== targetId.toLowerCase()) return false;
    if (this.hasKnownArtifactsRevision(nextRev)) return false;
    const revision = this.revision, targetKey = row.key();
    let owner: KnowledgeOwner | undefined;
    try {
      owner = await this.capture(client, row.manager || this.owner, targetKey);
      if (!this.current(owner, revision) || this.selected.key() !== targetKey) return false;
      return await this.fetchRecordingArtifactsOnOwner(owner, revision, row, undefined, nextRev);
    } catch (_) {
      return false;
    }
  }

  async fetchRecordingArtifactImageBytes(recordingId: string, n: number): Promise<ArrayBuffer | undefined> {
    const client = this.client, row = this.selected;
    const cleanId = recordingId.trim();
    if (!client || !cleanId || !Number.isInteger(n) || n < 1) return undefined;
    if (row.path !== 'recordings' || row.id.toLowerCase() !== cleanId.toLowerCase()) return undefined;
    const revision = this.revision, targetKey = row.key();
    try {
      const owner = await this.capture(client, row.manager || this.owner, targetKey);
      if (!this.current(owner, revision) || this.selected.key() !== targetKey) return undefined;
      const transport = owner.repository?.transport;
      if (!transport) return undefined;
      const response = await transport.requestBytes('/api/v1/recordings/' + segment(cleanId) + '/artifacts/' + String(n));
      if (!this.current(owner, revision) || this.selected.key() !== targetKey) return undefined;
      return response && response.data && response.data.byteLength > 0 ? response.data : undefined;
    } catch (_) {
      return undefined;
    }
  }

  private async fetchRecordingArtifactsOnOwner(
    owner: KnowledgeOwner,
    revision: number,
    row: ResourceRow,
    readRevision?: number,
    nextRev?: number
  ): Promise<boolean> {
    const serial = ++this.artifactsReadSerial;
    const path = '/api/v1/recordings/' + segment(row.id) + '/artifacts';
    try {
      const result = await owner.repository.call(path);
      if (!this.current(owner, revision) || (readRevision !== undefined && !this.currentRead(revision, readRevision)) ||
        this.selected.key() !== row.key() || serial !== this.artifactsReadSerial) {
        return false;
      }
      this.artifactsRaw = Wire.has(result, 'artifacts') ? result : objectPayload(['artifacts'], [[]]);
      this.artifactsLoaded = true;
      if (typeof nextRev === 'number' && Number.isFinite(nextRev) && nextRev >= 0) {
        this.artifactsKnownRev = Math.max(this.artifactsKnownRev, nextRev);
      }
      return true;
    } catch (failure) {
      if (!this.current(owner, revision) || (readRevision !== undefined && !this.currentRead(revision, readRevision)) ||
        this.selected.key() !== row.key() || serial !== this.artifactsReadSerial) {
        return false;
      }
      const err = failure as Error;
      const errRec = err as Object as Record<string, Object>;
      const status = Wire.number(errRec, 'status');
      const code = Wire.text(errRec, 'code') || (err.message || '');
      const goneOrUnsupported = status === 404 || status === 410 || status === 405 || status === 501 ||
        code === 'recording_not_found' || code === 'recording_deleted' || code === 'demo_unsupported';
      if (goneOrUnsupported) {
        this.artifactsRaw = objectPayload(['artifacts'], [[]]);
        this.artifactsLoaded = true;
        if (typeof nextRev === 'number' && Number.isFinite(nextRev) && nextRev >= 0) {
          this.artifactsKnownRev = Math.max(this.artifactsKnownRev, nextRev);
        }
        return true;
      }
      if (!this.artifactsLoaded) {
        this.artifactsRaw = objectPayload(['artifacts'], [[]]);
        this.artifactsLoaded = true;
      }
      return false;
    }
  }

  private async reloadDetail(owner: KnowledgeOwner, revision: number, row: ResourceRow): Promise<void> {
    const readRevision = ++this.readRevision;
    this.loading = true;
    try { await this.loadDetail(owner, revision, row, readRevision); }
    catch (failure) {
      if (this.current(owner, revision) && this.currentRead(revision, readRevision) && this.selected.key() === row.key()) this.error = this.errorCode(failure as Error);
    } finally { if (this.currentRead(revision, readRevision)) this.loading = false; }
  }

  private async capture(client: ClientModel, manager: string, target: string): Promise<KnowledgeOwner> {
    const rootGeneration = client.connectionGeneration(), rootScope = client.scope(), rootManager = client.profile.manager;
    if (!client.connected || !client.profile.id) throw new Error('offline');
    let view = client;
    if (manager && manager !== client.profile.manager) {
      const ref = new ResourceRow('owner', '', 'manager'); ref.manager = manager;
      view = await client.viewFor(ref);
      if (!client.owns(rootGeneration, rootScope) || view.profile.manager !== manager || !view.connected) throw new Error('request_updated');
    }
    const generation = view.connectionGeneration(), scope = view.scope(), repository = view.repo();
    return new KnowledgeOwner(client, rootGeneration, rootScope, rootManager, view, repository, generation, scope, view.profile.manager, target);
  }

  private current(owner: KnowledgeOwner, revision: number): boolean {
    if (!this.currentRoot(owner.root, revision) || !owner.root.connected || !owner.root.owns(owner.rootGeneration, owner.rootScope) ||
      owner.root.profile.manager !== owner.rootManager || !owner.client.owns(owner.generation, owner.scope) ||
      owner.client.profile.manager !== owner.manager || !owner.client.connected) return false;
    try { return owner.client.repo() === owner.repository; } catch (_) { return false; }
  }

  private currentRoot(client: ClientModel, revision: number): boolean {
    return this.revision === revision && this.client === client &&
      this.viewScope === JSON.stringify([client.scope(), client.profile.manager, this.owner]);
  }

  private currentRead(revision: number, readRevision: number): boolean {
    return this.revision === revision && this.readRevision === readRevision;
  }

  private invalidateListRead(): void {
    this.readRevision++;
    if (!this.selected.id) { this.loading = false; this.error = ''; }
  }

  private async saveFilters(): Promise<void> {
    const client = this.client, revision = this.revision;
    if (!client || this.transientMeetingList) return;
    const scope = this.viewScope;
    try {
      await client.saveView(this.recordingPage ? 'knowledge-recordings' : 'knowledge-workspace', JSON.stringify(objectPayload(['kind', 'tag', 'query'], [this.kind, this.tag, this.query])));
      if (this.revision !== revision || this.viewScope !== scope || this.client !== client) return;
    } catch (_) { if (this.revision === revision) this.error = 'knowledge_storage_unavailable'; }
  }

  private draftKey(row: ResourceRow): string { return 'knowledge-draft:' + JSON.stringify([row.manager || this.owner, row.path, row.id]); }

  private loadMetadata(draft: Record<string, Object>, meta: Record<string, Object>): void {
    this.editImportance = Wire.text(draft, 'importance', Wire.text(meta, 'importance', 'P2'));
    this.editRelevance = Wire.text(draft, 'relevance', String(Math.max(0, Math.min(100, Math.round(Wire.number(meta, 'relevance'))))));
    this.editTags = Wire.text(draft, 'tags', Wire.strings(meta, 'tags').join(' '));
    this.editProjectKind = Wire.text(draft, 'project_kind', Wire.text(meta, 'kind', 'short'));
    this.editStatus = Wire.text(draft, 'status', Wire.text(meta, 'status', 'active'));
  }

  private dirtyMetadata(): Record<string, Object> {
    const values = objectPayload(METADATA_FIELDS,
      [this.editImportance, this.editRelevance, this.editTags, this.editProjectKind, this.editStatus]);
    const patch: Record<string, Object> = {};
    for (const field of Object.keys(this.metadataRevisions)) patch[field] = values[field];
    return patch;
  }

  private saveEditorLater(part: 'metadata' | 'prompt' | 'launcher', revisions: Record<string, string> = {},
    retry: boolean = false): void {
    const owner = this.editorClient, revision = this.revision, row = this.selected;
    if (!owner || !row.id) return;
    if (!this.client || !this.currentRoot(this.client, revision) || owner.scope() !== this.editorScope ||
      owner.profile.manager !== this.owner) { this.error = 'request_updated'; return; }
    const key = this.draftKey(row), lease = owner.captureView(key);
    const metadata = this.dirtyMetadata(), prompt = this.agentDraft, launcher = this.agentLauncher;
    const active = (): boolean => this.revision === revision && this.editorClient === owner && this.selected.key() === row.key();
    this.draftWrite = EditorWrites.patch(owner.scope(), key, lease.valid, lease.read, lease.compareAndWrite, (raw: string): string => {
      const data = Wire.parse(raw), dirty = savedMetadata(data, row.path);
      if (part === 'metadata') {
        for (const field of Object.keys(revisions)) {
          if (retry && (!active() || this.metadataRevisions[field] !== revisions[field] ||
            dirty[field] !== this.persistedRevisions[field])) throw new Error('request_updated');
          data[field] = metadata[field];
          dirty[field] = revisions[field];
        }
      } else if (part === 'prompt') data['agent_prompt'] = prompt;
      else data['agent_launcher'] = launcher;
      return editorRecord(data, dirty);
    }).then((): void => {
      if (!active()) return;
      for (const field of Object.keys(revisions)) this.persistedRevisions[field] = revisions[field];
    }).catch((failure: Error): void => {
      if (active()) this.error = this.errorCode(failure);
    });
  }

  private entryRow(data: Record<string, Object>, manager: string, kind: string): ResourceRow {
    const row = ResourceRow.from(data, 'knowledge');
    row.path = Wire.text(data, 'kind', kind); row.manager = Wire.text(data, 'manager', manager);
    return row;
  }

  private copyRow(row: ResourceRow): ResourceRow {
    const copy = new ResourceRow(row.id, row.title, row.kind);
    copy.detail = row.detail; copy.state = row.state; copy.group = row.group; copy.manager = row.manager; copy.machine = row.machine;
    copy.session = row.session; copy.path = row.path; copy.raw = row.raw;
    return copy;
  }

  private structuredContext(row: ResourceRow, kind: string): string {
    const name = Wire.text(Wire.object(this.detail, 'meta'), 'name', row.title || row.id);
    const summary = Wire.text(this.detail, 'summary', row.detail);
    const log = Wire.strings(this.detail, 'log').slice(-10).join('\n');
    const dirs = Wire.strings(Wire.object(this.detail, 'meta'), 'dirs').join('\n');
    const payload = objectPayload(['kind', 'owner', 'entry_kind', 'entry_id', 'title', 'summary', 'timeline', 'directories'],
      [kind, row.manager || this.owner, row.path, row.id, name, summary, log, dirs]);
    return '<persona-context>' + JSON.stringify(payload) + '</persona-context>';
  }

  private unknownWrite(error: Error): string {
    const data = error as Object as Record<string, Object>;
    return Wire.bool(data, 'resultPending') ? 'pending' : Wire.bool(data, 'resultUnknown') ? 'unknown' : 'failed';
  }

  private errorCode(error: Error): string {
    const known = ['offline', 'request_updated', 'permission_denied', 'result_unknown', 'pending_action', 'storage_unavailable'];
    const data = error as Object as Record<string, Object>;
    const status = Wire.number(data, 'status');
    return known.includes(error.message) ? error.message : status === 401 || status === 403 ? 'permission_denied' :
      Wire.bool(data, 'resultPending') ? 'pending' :
      Wire.bool(data, 'resultUnknown') ? 'result_unknown' : 'knowledge_request_failed';
  }
}

/** The open recording editor owns edits made while a previous fact save is waiting for the Hub. */
@ObservedV2
export class RecordingFactsDraft {
  @Trace open: boolean = false;
  @Trace text: string = '';
  @Trace conflict: boolean = false;
  @Trace baseline: string = '';
  private lease: number = 0;
  private revision: number = 0;

  begin(value: string): void {
    this.lease++; this.revision++; this.conflict=false; this.baseline=value; this.text=value; this.open=true;
  }
  edit(value: string): void { this.revision++; this.text=value; }
  close(): void { this.lease++; this.revision++; this.conflict=false; this.open=false; this.text=''; this.baseline=''; }

  async save(workspace: KnowledgeWorkspace): Promise<void> {
    if (!this.open || workspace.busy || !workspace.canEditFacts()) return;
    const lease=this.lease, revision=this.revision, target=workspace.selected.key(), kind=workspace.selected.path, sent=this.text.trim();
    const saved=await workspace.saveFacts(sent,this.baseline);
    if (lease!==this.lease || workspace.selected.key()!==target || workspace.selected.path!==kind) return;
    if (saved) {
      this.baseline=sent; this.conflict=false;
      if (this.revision===revision) this.close();
    } else if (workspace.error==='phone_facts_changed') {
      this.baseline=Wire.text(Wire.object(workspace.detail,'meta'),'pinned'); this.conflict=true;
    }
  }
}
