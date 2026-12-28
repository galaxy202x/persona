import type { LocalStore } from '../platform/LocalStore';
import { ResourceRow, Wire } from './Wire';
import { decodeSessionSnapshot } from '../core/SessionSnapshot';
import { packSessionSnapshot } from '../platform/SessionSnapshotWorker';

function plainRow(row: ResourceRow): Record<string, Object> {
  return Wire.payload(['id', 'title', 'detail', 'kind', 'state', 'manager', 'group', 'machine', 'session', 'path', 'raw'],
    [row.id, row.title, row.detail, row.kind, row.state, row.manager, row.group, row.machine, row.session, row.path, row.raw]);
}

export class ChatDraft {
  text: string = '';
  context: string = '';
  revision: string = '';
}
/** A prepared forwarded image is the same MIME + base64 pair as a normal picked image. */
export class DraftForwardImage {
  // One transfer also has to fit the detached launch recovery journal.
  static readonly maxPerTransfer: number = 4;
  id:string='';
  mime:string='';
  data:string='';
  item:string='';
  constructor(id: string = '', mime: string = '', data: string = '', item: string = '') {
    this.id = id;
    this.mime = mime;
    this.data = data;
    this.item = item;
  }
}
export class QueueTakeBack {
  text: string = '';
  images: DraftForwardImage[] = [];
}
class QueueTakeBackWrite {
  readonly epoch: number;
  readonly values: Map<string, string> = new Map();
  constructor(epoch: number) { this.epoch = epoch; }
}
const FORWARD_CHUNK=128*1024;
const TAKE_BACK_BYTES = 32 * 1024 * 1024;
const UUID_PATTERN: RegExp = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
function draftRows(raw:string):Record<string,Object>[] {
  if (!raw) return [];
  const doc=Wire.parse(raw), rows=Wire.rows(doc,'contexts');
  return rows.length ? rows : Wire.text(doc,'kind') ? [doc] : [];
}
export function draftForwardRows(raw:string):Record<string,Object>[] {
  return draftRows(raw).filter((r:Record<string,Object>)=>Wire.text(r,'kind')==='forward');
}
function savedForwardImages(raw:string):Record<string,Object>[] {
  const result:Record<string,Object>[]=[];
  for(const row of draftForwardRows(raw)) for(const file of Wire.rows(row,'local_images')) {
    if (UUID_PATTERN.test(Wire.text(file,'id')) && ['image/jpeg','image/png'].includes(Wire.text(file,'mime')) &&
      Number.isInteger(Wire.number(file,'chunks')) && Wire.number(file,'chunks')>0 && Wire.number(file,'chunks')<=32) result.push(file);
  }
  return result;
}
function imageKey(target:string,id:string,index:number):string { return 'draftmedia:'+target+':'+id+':'+index; }
// A structured chat target carries its own serialized Hub/manager tuple. It must agree
// with the journal or receipt owner, even when a stored row is stale or malformed.
function checkTargetScope(scope: string, target: string): void {
  if (target.startsWith('[') && !target.startsWith('[' + JSON.stringify(scope) + ',')) throw new Error('scope_retired');
}
function removedMedia(target:string,before:string,after:string):string[] {
  const remaining=new Set<string>(savedForwardImages(after).map((f:Record<string,Object>)=>Wire.text(f,'id')));
  const keys:string[]=[];
  for(const f of savedForwardImages(before)) if(!remaining.has(Wire.text(f,'id'))) {
    for(let i=0;i<Wire.number(f,'chunks');i++) keys.push(imageKey(target,Wire.text(f,'id'),i));
  }
  return keys;
}
export class ChatOutboxEntry {
  id: string = '';
  target: string = '';
  revision: string = '';
  text: string = '';
  context: string = '';
  imageCount: number = 0;
  attachmentSnapshot: string = '';
  // Rebound from the local store on read; never trust a persisted process epoch.
  localEpoch: number = 0;
  at: number = 0;
  acceptedAt: number = 0;
  afterSequence: number = 0;
  state: string = 'pending';
  confirmedPending: boolean = false;
  draft: string = '';
}

/** Serialize complete read/modify/write transactions across all handles on the same local database. */
export interface OutboxTargetIdPair {
  target: string;
  id: string;
}

export class ChatDraftStore {
  private static queues: WeakMap<Object, Map<string, Promise<void>>> = new WeakMap();
  private local: LocalStore;
  constructor(local: LocalStore) { this.local = local; }
  private async transaction<T>(key: string, action: (epoch: number) => Promise<T>): Promise<T> {
    const owner = this.local.storageOwner?.() || this.local;
    let queues = ChatDraftStore.queues.get(owner);
    if (!queues) { queues = new Map(); ChatDraftStore.queues.set(owner, queues); }
    const epoch = this.local.revision(key), previous = queues.get(key) || Promise.resolve();
    const work = previous.catch(() => {}).then(async (): Promise<T> => {
      if (!this.local.accepts(key, epoch)) throw new Error('scope_retired');
      const result = await action(epoch); if (!this.local.accepts(key, epoch)) throw new Error('scope_retired'); return result;
    }), tail = work.then(() => {}, () => {});
    queues.set(key, tail);
    try { return await work; } finally { if (queues.get(key) === tail) queues.delete(key); if (!queues.size) ChatDraftStore.queues.delete(owner); }
  }
  private decodeDraft(raw: string): ChatDraft {
    const data = raw ? Wire.record(JSON.parse(raw) as Object) : Wire.payload([], []), draft = new ChatDraft();
    draft.text = Wire.text(data, 'text'); draft.context = Wire.text(data, 'context'); draft.revision = Wire.text(data, 'revision'); return draft;
  }
  async readSessionSnapshot(scope: string): Promise<string> {
    const key = 'snapshot:' + scope; return this.transaction(key, (): Promise<string> => this.local.get(key));
  }
  async saveSessionSnapshot(scope: string, sessions: ResourceRow[], conversations: ResourceRow[], heldActions: Record<string, Object>[], current: () => boolean, sidebarConfig?: string): Promise<void> {
    const key = 'snapshot:' + scope, rows = sessions.map(plainRow), chats = conversations.map(plainRow);
    await this.transaction(key, async (epoch: number): Promise<void> => {
      if (!current()) return;
      const value = await packSessionSnapshot(rows, chats, heldActions, sidebarConfig);
      if (!current()) return;
      if (value) await this.local.put(key, value, epoch); else await this.local.remove(key, epoch);
    });
  }
  /** Serialize a deletion behind any older directory write, bypassing the refresh throttle. */
  async pruneSessionSnapshot(scope: string, prune: (snapshot: Record<string, Object>) => void): Promise<void> {
    const key = 'snapshot:' + scope;
    await this.transaction(key, async (epoch: number): Promise<void> => {
      try {
        const raw = await this.local.get(key);
        if (!raw) return;
        const snapshot = decodeSessionSnapshot(raw);
        if (!snapshot) { await this.local.remove(key, epoch); return; }
        prune(snapshot);
        await this.local.put(key, JSON.stringify(snapshot), epoch);
      } catch (error) {
        // A failed rewrite must not leave a readable pre-deletion roster.
        await this.local.remove(key, epoch);
        throw error as Error;
      }
    });
  }

  // Commit a definite held receipt before retiring its outbox copy, even if the owner switched chats or managers.
  async cacheHeldMessage(scope: string, target: string, owner: ResourceRow, id: string, held: Record<string, Object> | undefined, paired: () => boolean,
    action?: Record<string, Object>): Promise<void> {
    checkTargetScope(scope, target);
    const key = 'snapshot:' + scope, original = Wire.record(JSON.parse(JSON.stringify(owner)) as Object);
    await this.transaction(key, async (epoch: number): Promise<void> => {
      const snapshot = decodeSessionSnapshot(await this.local.get(key)) || Wire.payload([], []);
      if (!paired()) return;
      const actions = Wire.rows(snapshot, 'heldActions');
      const same = (item: Record<string, Object>): boolean => Wire.text(item, 'target') === target && Wire.text(item, 'id') === id;
      if (action) snapshot['heldActions'] = actions.filter((item: Record<string, Object>) => !same(item)).concat([action]);
      else if (actions.some((item: Record<string, Object>) => same(item) && Wire.bool(item, 'deleted'))) return;
      const listKey = owner.kind === 'conversation' ? 'conversations' : 'sessions';
      const rows = Wire.rows(snapshot, listKey);
      let saved = rows.find((row: Record<string, Object>) => Wire.text(row, 'machine') === owner.machine &&
        (Wire.text(row, 'session') || Wire.text(row, 'id')) === (owner.session || owner.id));
      if (!saved && (held || (action && !Wire.bool(action, 'deleted')))) { saved = original; rows.push(saved); }
      if (saved) {
        const data = Wire.parse(Wire.text(saved, 'raw', '{}')), entries = Wire.rows(data, 'undelivered');
        if (action && Wire.bool(action, 'deleted')) data['undelivered'] = entries.filter((item: Record<string, Object>) => Wire.text(item, 'id') !== id);
        else if (held && !entries.some((item: Record<string, Object>) => Wire.text(item, 'id') === id)) data['undelivered'] = entries.concat([held]);
        saved['raw'] = JSON.stringify(data);
      }
      snapshot[listKey] = rows;
      await this.local.put(key, JSON.stringify(snapshot), epoch);
    });
  }
  async read(target: string): Promise<ChatDraft> {
    const key = 'draft:' + target; return this.transaction(key, async (): Promise<ChatDraft> => this.decodeDraft(await this.local.get(key)));
  }
  // Read and append in the same per-target lane as ordinary draft saves.
  async editStoredDraft(target: string, change: (draft: ChatDraft) => boolean): Promise<boolean> {
    const key = 'draft:' + target;
    return this.transaction(key, async (epoch: number): Promise<boolean> => {
      const draft = this.decodeDraft(await this.local.get(key));
      if (!change(draft)) return false;
      await this.local.put(key, JSON.stringify(draft), epoch);
      return true;
    });
  }
  async save(target: string, draft: ChatDraft, prepare?: (snapshot: ChatDraft) => void, committed?: () => void): Promise<void> {
    const key = 'draft:' + target, captured = new ChatDraft();
    captured.text = draft.text; captured.context = draft.context; captured.revision = draft.revision;
    return this.transaction(key, async (epoch: number): Promise<void> => {
      // Rebase snapshots taken while a preceding edit was committing, before writing
      // this snapshot. A rejected edit must never escape through an autosave.
      prepare?.(captured);
      await this.local.put(key, JSON.stringify(captured), epoch);
      if (committed && this.local.accepts(key, epoch)) committed();
    });
  }
  /** Keep one recoverable take-back per target. The attachment database has a separate
   * transaction boundary, so replay each photo using its persisted receipt identity.
   * The journal lives under draftmedia for the same scope purge and pairing epoch as the draft. */
  private static queueFallbacks: WeakMap<Object, Map<string, QueueTakeBackWrite>> = new WeakMap();

  private pendingTakeBacks(): Map<string, QueueTakeBackWrite> {
    const owner = this.local.storageOwner?.() || this.local;
    let active = ChatDraftStore.queueFallbacks.get(owner);
    if (!active) {
      active = new Map<string, QueueTakeBackWrite>();
      ChatDraftStore.queueFallbacks.set(owner, active);
    }
    for (const pair of active) {
      if (!this.local.accepts(pair[0], pair[1].epoch)) active.delete(pair[0]);
    }
    return active;
  }

  private async flushTakeBack(key: string, entry: QueueTakeBackWrite): Promise<void> {
    const expected = new Map<string,string>();
    expected.set(key, '');
    const active = this.pendingTakeBacks();
    await this.local.updateRecords(key, entry.epoch, entry.values, [], (): boolean => active.get(key) === entry, expected);
    if (active.get(key) === entry) active.delete(key);
  }

  /** Cancel volatile receipts immediately. Never wait for an outstanding network withdrawal. */
  async retireDraftMedia(scope: string, target: string): Promise<void> {
    checkTargetScope(scope, target);
    const prefix = 'draftmedia:' + target + ':', key = prefix + 'takeback';
    const epoch = this.local.revision(key);
    this.pendingTakeBacks().delete(key);
    const keys = (await this.local.keys(prefix)).filter((candidate: string): boolean => candidate.startsWith(prefix));
    if (keys.length) await this.local.updateRecords(key, epoch, new Map<string, string>(), keys, (): boolean => true);
  }

  async takeBackQueued(scope: string, target: string, withdraw: () => Promise<QueueTakeBack>): Promise<void> {
    checkTargetScope(scope, target);
    const key = 'draftmedia:' + target + ':takeback';
    const active = this.pendingTakeBacks();
    // Record ownership before yielding, including time spent awaiting the receipt lane.
    if (active.has(key) || active.size >= 4) throw new Error('pending_action');
    const entry = new QueueTakeBackWrite(this.local.revision(key));
    active.set(key, entry);
    try {
      await this.transaction(key, async (epoch: number): Promise<void> => {
        if (await this.local.get(key)) throw new Error('pending_action');
        if (active.get(key) !== entry || epoch !== entry.epoch) throw new Error('scope_retired');
        const result = await withdraw();
        if (!this.local.accepts(key, epoch) || active.get(key) !== entry) throw new Error('scope_retired');
        const manifest: Record<string, Object>[] = [];
        const seenIds = new Set<string>();
        let remaining = TAKE_BACK_BYTES;
        for (const photo of result.images) {
          if (!UUID_PATTERN.test(photo.id) || seenIds.has(photo.id) ||
            (photo.mime !== 'image/png' && photo.mime !== 'image/jpeg') ||
            !photo.data || photo.data.length > remaining) {
            throw new Error('chat_attachment_storage_unavailable');
          }
          seenIds.add(photo.id);
          remaining -= photo.data.length;
          const chunks = Math.ceil(photo.data.length / FORWARD_CHUNK);
          for (let i = 0; i < chunks; i++) {
            entry.values.set(imageKey(target, photo.id, i), photo.data.slice(i * FORWARD_CHUNK, (i + 1) * FORWARD_CHUNK));
          }
          manifest.push(Wire.payload(['id','mime','chunks'], [photo.id, photo.mime, chunks]));
        }
        entry.values.set(key, JSON.stringify(Wire.payload(['text','images'], [result.text, manifest])));
        await this.flushTakeBack(key, entry);
      });
    } finally {
      // Keep a server receipt on storage failure, unless its owner has been deleted.
      if (!entry.values.has(key) && active.get(key) === entry) active.delete(key);
    }
  }

  // Rebind must read the durable text receipt before publishing recovered photos.
  // Do not join the write lane here: it may be awaiting the attachment database.
  async pendingTakeBackImageIds(scope: string, target: string): Promise<string[]> {
    checkTargetScope(scope, target);
    const key = 'draftmedia:' + target + ':takeback', epoch = this.local.revision(key);
    const raw = await this.local.get(key);
    if (!this.local.accepts(key, epoch)) throw new Error('scope_retired');
    if (!raw) return [];
    const manifest = Wire.parse(raw);
    if (!Array.isArray(manifest['images'])) throw new Error('chat_attachment_storage_unavailable');
    const ids: string[] = [];
    for (const photo of Wire.rows(manifest, 'images')) {
      const id = Wire.text(photo, 'id');
      if (!UUID_PATTERN.test(id)) throw new Error('chat_attachment_storage_unavailable');
      ids.push(id);
    }
    return ids;
  }

  async restoreTakeBack(scope: string, target: string, current: () => boolean,
    merge: (row: QueueTakeBack, save: (base: ChatDraft, next: ChatDraft, valid: () => boolean) => Promise<void>) => Promise<boolean>): Promise<boolean> {
    checkTargetScope(scope, target);
    const key = 'draftmedia:' + target + ':takeback', draftKey = 'draft:' + target;
    return this.transaction(key, async (epoch: number): Promise<boolean> => {
      if (!current()) return false;
      const fallback = this.pendingTakeBacks().get(key);
      if (fallback?.values.has(key)) await this.flushTakeBack(key, fallback);
      const raw = await this.local.get(key);
      if (!raw || !current()) return false;
      const manifest = Wire.parse(raw), row = new QueueTakeBack(), deletions = [key];
      row.text = Wire.text(manifest, 'text');
      let remaining = TAKE_BACK_BYTES;
      for (const photo of Wire.rows(manifest, 'images')) {
        const image = new DraftForwardImage(), chunks = Wire.number(photo, 'chunks');
        image.id = Wire.text(photo, 'id');
        image.mime = Wire.text(photo, 'mime');
        if (!UUID_PATTERN.test(image.id) || !Number.isInteger(chunks) || chunks < 1 ||
          chunks > Math.ceil(remaining / FORWARD_CHUNK)) throw new Error('chat_attachment_storage_unavailable');
        for (let i = 0; i < chunks; i++) {
          if (!current()) return false;
          const partKey = imageKey(target, image.id, i), part = await this.local.get(partKey);
          if (!part || part.length > FORWARD_CHUNK || part.length > remaining) {
            throw new Error('chat_attachment_storage_unavailable');
          }
          remaining -= part.length;
          image.data += part;
          deletions.push(partKey);
        }
        row.images.push(image);
      }
      // Do not hold the text lane across image I/O. The composer first flushes any edits
      // made while waiting for the Hub, then commits only if both snapshots still match.
      return merge(row, async (base: ChatDraft, next: ChatDraft, valid: () => boolean): Promise<void> => {
        await this.transaction(draftKey, async (draftEpoch: number): Promise<void> => {
          if (!valid() || epoch !== draftEpoch) throw new Error('request_updated');
          const savedRaw = await this.local.get(draftKey);
          if (!valid()) throw new Error('request_updated');
          const saved = this.decodeDraft(savedRaw);
          if (saved.text !== base.text || saved.context !== base.context || saved.revision !== base.revision) {
            throw new Error('request_updated');
          }
          const values = new Map<string, string>(), expected = new Map<string, string>();
          values.set(draftKey, JSON.stringify(next));
          expected.set(draftKey, savedRaw);
          expected.set(key, raw);
          await this.local.updateRecords(draftKey, epoch, values, deletions, valid, expected);
        });
      });
    });
  }

  // The extension has one outstanding WAL slot. Keep its last receipt outside the draft:
  // a crash between the two databases must not reinsert text after an edit, send or clear.
  async acceptedShare(scope: string, token: string): Promise<boolean> {
    return !!token && await this.local.get('share-receipt:' + scope) === token;
  }
  async saveShare(target: string, draft: ChatDraft, scope: string, token: string, until: number): Promise<void> {
    checkTargetScope(scope, target);
    // Legacy share callers supply a chat ID rather than a target tuple.
    if (!scope.startsWith('[')) throw new Error('scope_retired');
    const owned = target.startsWith('[') ? target : JSON.stringify([scope, 'conversation', '', target]);
    const key = 'draft:' + owned;
    const values = new Map<string, string>();
    values.set(key, JSON.stringify(draft));
    values.set('share-receipt:' + scope, token);
    await this.transaction(key, (epoch: number): Promise<void> =>
      this.local.updateRecords(key, epoch, values, [], (): boolean => Date.now() < until));
  }
  async appendForwards(target:string,references:Record<string,Object>[],images:DraftForwardImage[],revision:string,
    current:()=>boolean):Promise<ChatDraft> {
    const key='draft:'+target;
    return this.transaction(key,async(epoch:number):Promise<ChatDraft>=>{
      if (!current() || references.length<1 || references.length>30) throw new Error('request_updated');
      const result=this.decodeDraft(await this.local.get(key));
      const refs=draftRows(result.context);
      if(refs.some((r:Record<string,Object>)=>Wire.text(r,'local_transfer')===revision))return result;
      const values=new Map<string,string>();
      if (images.length > DraftForwardImage.maxPerTransfer) throw new Error('chat_attachment_limit_reached');
      const stagedIds = new Set<string>(savedForwardImages(result.context).map((f: Record<string,Object>) => Wire.text(f,'id')));
      const skippedForwardItems = new Set<string>();
      const matchedImageIndices = new Set<number>();
      let addedCount = 0;
      for (const original of references) {
        const item=Wire.text(original,'msg'),origin=Wire.text(original,'url');
        if(item && refs.some((ref:Record<string,Object>)=>Wire.text(ref,'kind')==='forward' && Wire.text(ref,'msg')===item && Wire.text(ref,'url')===origin)) {
          if (Wire.text(original, 'kind') === 'forward') skippedForwardItems.add(item);
          continue;
        }
        const entry=Wire.parse(JSON.stringify(original));entry['local_transfer']=revision;
        const photos:Record<string,Object>[]=[];
        for(let i = 0; i < images.length; i++) {
          const accepted = images[i];
          if (!item || accepted.item !== item || Wire.text(entry, 'kind') !== 'forward') continue;
          if (!accepted.data || stagedIds.has(accepted.id)) throw new Error('chat_attachment_selection_changed');
          stagedIds.add(accepted.id);
          matchedImageIndices.add(i);
          if(!UUID_PATTERN.test(accepted.id) || !['image/jpeg','image/png'].includes(accepted.mime) || accepted.data.length>4*1024*1024) throw new Error('chat_attachment_request_too_large');
          const chunks=Math.ceil(accepted.data.length/FORWARD_CHUNK);
          for(let c=0;c<chunks;c++) values.set(imageKey(target,accepted.id,c),accepted.data.slice(c*FORWARD_CHUNK,(c+1)*FORWARD_CHUNK));
          photos.push(Wire.payload(['id','mime','chunks'],[accepted.id,accepted.mime,chunks]));
        }
        if(photos.length)entry['local_images']=photos;
        refs.push(entry);
        addedCount++;
      }
      for (let i = 0; i < images.length; i++) {
        if (matchedImageIndices.has(i)) continue;
        const skipped = images[i];
        if (!skipped.item || !skippedForwardItems.has(skipped.item)) throw new Error('chat_attachment_selection_changed');
      }
      if (!addedCount) {
        if (!current()) throw new Error('request_updated');
        return result;
      }
      result.context=JSON.stringify(Wire.payload(['contexts'],[refs]));result.revision=revision;
      values.set(key,JSON.stringify(result));
      if(!current())throw new Error('request_updated');
      await this.local.updateRecords(key,epoch,values,[],current);
      return result;
    });
  }
  async forwardedImages(target:string,context:string,available:number,current:()=>boolean,
    imageBytes: number = Wire.maxBytes, requestRoom: number = Number.MAX_SAFE_INTEGER):Promise<Object[]> {
    const key = 'draft:' + target, epoch = this.local.revision(key);
    const admitted = (): boolean => current() && this.local.accepts(key, epoch);
    const result:Object[]=[];
    // Acknowledgement consumes the whole draft revision. Never deliver an incomplete selection.
    const files = savedForwardImages(context);
    let declared = 0;
    for (const ref of draftForwardRows(context)) {
      if (!Wire.has(ref, 'local_images')) continue;
      const manifest = ref['local_images'];
      if (!Array.isArray(manifest)) throw new Error('chat_attachment_storage_unavailable');
      declared += manifest.length;
    }
    if (declared !== files.length) throw new Error('chat_attachment_storage_unavailable');
    if (files.length > Math.max(0, available)) throw new Error('chat_attachment_limit_reached');
    let remaining = requestRoom;
    for(const file of files) {
      let data='';
      for(let i=0;i<Wire.number(file,'chunks');i++){
        if(!admitted())throw new Error('request_updated');
        const part=await this.local.get(imageKey(target,Wire.text(file,'id'),i));if(!part)throw new Error('chat_attachment_storage_unavailable');
        remaining -= part.length;
        if (remaining < 0) throw new Error('chat_attachment_request_too_large');
        data+=part;
      }
      if(!admitted())throw new Error('request_updated');
      const padding = data.endsWith('==') ? 2 : data.endsWith('=') ? 1 : 0;
      if (Math.floor(data.length * 3 / 4) - padding > imageBytes) throw new Error('chat_attachment_image_too_large');
      result.push(Wire.payload(['mime','data'],[Wire.text(file,'mime'),data]));
    }
    return result;
  }
  async discardForwardMedia(target:string,before:string,after:string):Promise<void> {
    const keys=removedMedia(target,before,after);if(!keys.length)return;
    const main='draft:'+target;
    await this.transaction(main,async(epoch:number):Promise<void>=>{
      const current=this.decodeDraft(await this.local.get(main));
      const safe=removedMedia(target,before,current.context).filter((k:string)=>keys.includes(k));
      if(safe.length) await this.local.updateRecords(main,epoch,new Map<string,string>(),safe,()=>true);
    });
  }

  async acknowledge(target: string, revision: string): Promise<boolean> {
    if (!revision) return false;
    const key = 'draft:' + target;
    return this.transaction(key, async (epoch: number): Promise<boolean> => {
      const current = this.decodeDraft(await this.local.get(key));
      if (current.revision !== revision) return false;
      const empty=JSON.stringify(new ChatDraft()), remove=removedMedia(target,current.context,'');
      if(remove.length) {
        const values=new Map<string,string>();values.set(key,empty);
        await this.local.updateRecords(key,epoch,values,remove,()=>true);
      } else await this.local.put(key,empty,epoch);
      return true;
    });
  }
  async removeForwardTransfer(target: string, transfer: string): Promise<ChatDraft | undefined> {
    if (!transfer) return undefined;
    const key = 'draft:' + target;
    return this.transaction(key, async (epoch: number): Promise<ChatDraft | undefined> => {
      const current = this.decodeDraft(await this.local.get(key));
      const refs = draftRows(current.context);
      const kept = refs.filter((ref: Record<string, Object>): boolean => Wire.text(ref, 'local_transfer') !== transfer);
      if (kept.length === refs.length) return undefined;
      const next = new ChatDraft();
      next.text = current.text;
      next.context = kept.length ? JSON.stringify(Wire.payload(['contexts'], [kept])) : '';
      next.revision = current.revision === transfer
        ? (next.text || next.context ? transfer + ':settled' : '')
        : current.revision;
      const serialized = JSON.stringify(next);
      const remove = removedMedia(target, current.context, next.context);
      if (remove.length) {
        const values = new Map<string, string>();
        values.set(key, serialized);
        await this.local.updateRecords(key, epoch, values, remove, (): boolean => true);
      } else {
        await this.local.put(key, serialized, epoch);
      }
      return next;
    });
  }
  private decodeEntry(data: Record<string, Object>): ChatOutboxEntry {
    const entry = new ChatOutboxEntry(); entry.id = Wire.text(data, 'id'); entry.target = Wire.text(data, 'target');
    entry.revision = Wire.text(data, 'revision'); entry.text = Wire.text(data, 'text'); entry.context = Wire.text(data, 'context');
    entry.draft = Wire.text(data, 'draft', entry.text); entry.confirmedPending = Wire.bool(data, 'confirmedPending');
    entry.attachmentSnapshot = Wire.text(data, 'attachmentSnapshot'); entry.imageCount = Wire.number(data, 'imageCount'); entry.at = Wire.number(data, 'at'); entry.state = Wire.text(data, 'state', 'unknown');
    entry.acceptedAt = Wire.number(data, 'acceptedAt'); entry.afterSequence = Wire.number(data, 'afterSequence'); return entry;
  }
  private async entries(key: string): Promise<ChatOutboxEntry[]> {
    const raw = await this.local.get(key), data = raw ? Wire.record(JSON.parse(raw) as Object) : Wire.payload([], []), entries: ChatOutboxEntry[] = [];
    for (const id of Wire.strings(data, 'ids')) {
      const value = await this.local.get(key + ':' + id);
      if (!value) throw new Error('storage_unavailable');
      const entry = this.decodeEntry(Wire.record(JSON.parse(value) as Object));
      if (entry.id !== id) throw new Error('storage_unavailable');
      checkTargetScope(key.slice('outbox:'.length), entry.target);
      entries.push(entry);
    }
    return entries;
  }
  private async index(key: string, entries: ChatOutboxEntry[], epoch: number): Promise<void> {
    await this.local.put(key, JSON.stringify(Wire.payload(['ids'], [entries.map((entry: ChatOutboxEntry) => entry.id)])), epoch);
  }
  async list(scope: string): Promise<ChatOutboxEntry[]> {
    const key = 'outbox:' + scope; return this.transaction(key, async (epoch: number): Promise<ChatOutboxEntry[]> => { const entries = await this.entries(key); entries.forEach((entry: ChatOutboxEntry) => entry.localEpoch = epoch); return entries; });
  }
  async stage(scope: string, entry: ChatOutboxEntry): Promise<void> {
    checkTargetScope(scope, entry.target);
    const key = 'outbox:' + scope, captured = this.decodeEntry(Wire.record(JSON.parse(JSON.stringify(entry)) as Object));
    return this.transaction(key, async (epoch: number): Promise<void> => {
      let entries = await this.entries(key);
      const existing = entries.find((old: ChatOutboxEntry) => old.id === captured.id);
      if (existing) {
        if (existing.target !== captured.target || existing.revision !== captured.revision || existing.text !== captured.text || existing.context !== captured.context || existing.imageCount !== captured.imageCount || existing.attachmentSnapshot !== captured.attachmentSnapshot) throw new Error('request_updated');
        if (existing.state === 'failed') {
          existing.state = captured.state; existing.confirmedPending = false;
          existing.at = captured.at; existing.afterSequence = captured.afterSequence;
          await this.local.put(key + ':' + existing.id, JSON.stringify(existing), epoch);
        }
        return;
      }
      if (entries.some((old: ChatOutboxEntry) => old.target === captured.target && ['pending', 'unknown'].includes(old.state))) throw new Error('pending_action');
      const active = entries.filter((old: ChatOutboxEntry) => ['pending', 'unknown'].includes(old.state));
      if (active.length >= 128) throw new Error('pending_action');
      const repairs = entries.filter((old: ChatOutboxEntry) => old.state === 'done' && !!old.attachmentSnapshot), terminal = entries.filter((old: ChatOutboxEntry) => !['pending', 'unknown'].includes(old.state) && !(old.state === 'done' && !!old.attachmentSnapshot)), removed = terminal.slice(0, Math.max(0, terminal.length - 32));
      entries = active.concat(repairs, terminal.slice(-32)); entries.push(captured);
      await this.local.put(key + ':' + captured.id, JSON.stringify(captured), epoch); await this.index(key, entries, epoch);
      for (const old of removed) { try { await this.local.remove(key + ':' + old.id, epoch); } catch (_) {} }
    });
  }
  async settle(scope: string, id: string, state: string, acceptedAt: number = 0): Promise<void> {
    if (!['pending', 'unknown', 'failed', 'done', 'checked'].includes(state)) throw new Error('unsupported');
    const key = 'outbox:' + scope;
    return this.transaction(key, async (epoch: number): Promise<void> => {
      const entries = await this.entries(key), entry = entries.find((value: ChatOutboxEntry) => value.id === id);
      if (!entry) return;
      // An acknowledged message cannot become retryable because a later read or cleanup failed.
      if (entry.state === 'done' && state !== 'done') return;
      entry.state = state === 'checked' ? 'failed' : state; entry.confirmedPending = state === 'pending';
      if (state === 'done' && acceptedAt > 0 && !entry.acceptedAt) entry.acceptedAt = acceptedAt;
      await this.local.put(key + ':' + entry.id, JSON.stringify(entry), epoch);
    });
  }
  async finishFeedback(scope: string, id: string): Promise<void> {
    const key = 'outbox:' + scope;
    return this.transaction(key, async (epoch: number): Promise<void> => {
      const raw = await this.local.get(key + ':' + id); if (!raw) return;
      const entry = this.decodeEntry(Wire.parse(raw)); entry.acceptedAt = -1;
      await this.local.put(key + ':' + id, JSON.stringify(entry), epoch);
    });
  }
  async attachmentsCommitted(scope: string, id: string): Promise<void> {
    const key = 'outbox:' + scope;
    return this.transaction(key, async (epoch: number): Promise<void> => {
      const entries = await this.entries(key), entry = entries.find((value: ChatOutboxEntry) => value.id === id);
      if (!entry || entry.state !== 'done') return;
      entry.attachmentSnapshot = ''; await this.local.put(key + ':' + id, JSON.stringify(entry), epoch);
    });
  }
  async discardEchoed(scope: string, ids: string[]): Promise<void> {
    if (!ids.length) return; const key = 'outbox:' + scope;
    return this.transaction(key, async (epoch: number): Promise<void> => {
      const entries = await this.entries(key), retained = entries.filter((entry: ChatOutboxEntry) => !ids.includes(entry.id));
      if (retained.length !== entries.length) { await this.index(key, retained, epoch); for (const entry of entries) if (ids.includes(entry.id)) { try { await this.local.remove(key + ':' + entry.id, epoch); } catch (_) {} } }
    });
  }

  /** Target-scoped durable removal for externally withdrawn queued IDs (#32591). */
  async discardEchoedForTargets(scope: string, pairs: readonly OutboxTargetIdPair[]): Promise<void> {
    if (!pairs.length) return;
    const key = 'outbox:' + scope;
    const dropKeys = new Set<string>();
    for (let i = 0; i < pairs.length; i++) {
      dropKeys.add(JSON.stringify([pairs[i].target, pairs[i].id.trim().toLowerCase()]));
    }
    return this.transaction(key, async (epoch: number): Promise<void> => {
      const entries = await this.entries(key);
      const retained = entries.filter((entry: ChatOutboxEntry) => !dropKeys.has(JSON.stringify([entry.target, entry.id.trim().toLowerCase()])));
      if (retained.length !== entries.length) {
        const survivingIds = new Set<string>(retained.map((entry: ChatOutboxEntry) => entry.id));
        await this.index(key, retained, epoch);
        for (let i = 0; i < entries.length; i++) {
          const entry = entries[i];
          if (dropKeys.has(JSON.stringify([entry.target, entry.id.trim().toLowerCase()])) && !survivingIds.has(entry.id)) {
            try { await this.local.remove(key + ':' + entry.id, epoch); } catch (_) {}
          }
        }
      }
    });
  }
}
