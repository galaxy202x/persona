import { common } from '@kit.AbilityKit';
import { uniformTypeDescriptor } from '@kit.ArkData';
import { SymbolGlyphModifier } from '@kit.ArkUI';
import { util } from '@kit.ArkTS';
import { pasteboard } from '@kit.BasicServicesKit';
import { systemShare } from '@kit.ShareKit';
import { Colors } from '../design/Colors';
import { Motion } from '../design/Motion';
import { PersonaSectionLabel, PersonaSheetHeader, PersonaStatusPill } from '../design/NormalizedPrimitives';
import { PhoneIconButton, PhoneStyle } from '../design/PhoneStyle';
import { Symbols } from '../design/Symbols';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { EditorRevision } from '../core/EditorRevision.ts';
import { PersonalAgentReply } from '../core/PersonalAgentReply.ts';
import { forwardTimestamp, makeForward } from '../core/ChatForwardWire';
import {
  PERSONAL_AGENT_ACCOUNTS_UI,
  PERSONAL_AGENT_PREFS_PATH,
  PersonalAgentAccount,
  PersonalAgentAttachment,
  PersonalAgentExtensionUIPage,
  PersonalAgentMessage,
  PersonalAgentPrefsState,
  PersonalAgentSession,
  PersonalAgentSourceStatus,
  filterPersonalAgentSessions,
  findPersonalAgentAccountsUIPage,
  isPersonalAgentPinned,
  isPersonalAgentPrefsUnsupportedStatus,
  parsePersonalAgentMessages,
  parsePersonalAgentPrefs,
  parsePersonalAgentSession,
  parsePersonalAgentSessionsPage,
  parsePersonalAgentSources,
  personalAgentAccountOf,
  personalAgentAccountState,
  personalAgentExtensionIdOf,
  personalAgentForwardLink,
  personalAgentPrefsLocalKey,
  personalAgentProviderLabel,
  personalAgentProviderMark,
  personalAgentSessionPath,
  personalAgentWebURL,
  sortPersonalAgentSessionsByPin,
  togglePersonalAgentPin
} from '../core/PersonalAgents';
import { agentBrand, agentBrandColor } from '../design/AgentBrand';
import { ExtensionPage } from './ExtensionPage';
import { PersonalAgentAttachmentView } from './PersonalAgentAttachmentView';
import { PhoneChatForwardPicker } from './PhoneChatForward';
import { ClientModel } from '../models/ClientModel';
import type { MutationRecord, MutationStore } from '../models/MutationStore';
import { PhoneChatForward } from '../models/PhoneChatForward';
import { toastCenter } from '../models/ToastCenter';
import { Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';
import { HttpFailure } from '../platform/HubTransport';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct PersonalAgentsSheet {
  @Require @Param model: ClientModel;
  @Param forwardState?: PhoneChatForward = undefined;
  @Event onForwardNewAgent: () => void = () => {};
  @Event onClose: () => void = () => {};
  @Event onChanged: () => void = () => {};
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private loading: boolean = true;
  @Local private loadError: string = '';
  @Local private query: string = '';
  @Local private sources: PersonalAgentSourceStatus[] = [];
  @Local private sessions: PersonalAgentSession[] = [];
  @Local private hiddenSessions: PersonalAgentSession[] = [];
  @Local private showHidden: boolean = false;
  @Local private activeSession: PersonalAgentSession | undefined = undefined;
  @Local private messages: PersonalAgentMessage[] = [];
  @Local private messagesLoading: boolean = false;
  @Local private replyDraft: string = '';
  @Local private sending: boolean = false;
  @Local private busySessionId: string = '';
  @Local private paneWidth: number = 0;
  @Local private localForward: PhoneChatForward = new PhoneChatForward();
  @Local private forwardPickerOpen: boolean = false;
  @Local private settingsOpen: boolean = false;
  @Local private settingsExtensionOpen: boolean = false;
  @Local private accountPage: PersonalAgentExtensionUIPage | undefined = undefined;
  @Local private prefs: PersonalAgentPrefsState = parsePersonalAgentPrefs(undefined);
  @Local private prefsHubBacked: boolean = true;
  @Local private pinSaving: boolean = false;
  @Local private removingFromList: boolean = false;
  private mounted: boolean = false;
  private lastOwner?: ClientModel;
  private lastScope: string = '';
  private loadSerial: number = 0;
  private detailSerial: number = 0;
  private sendSerial: number = 0;
  private replyScope: string = '';
  private replyOwner?: ClientModel;
  private replyAttempt?: PersonalAgentReply;
  private replyJournal?: MutationStore;
  private replyReceipt?: MutationRecord;
  private stopReplyReceipt?: () => void;
  private replyVisible: boolean = false;
  private readonly replyRevision: EditorRevision = new EditorRevision();
  private settingsSerial: number = 0;
  private prefsSerial: number = 0;
  private busySerial: number = 0;
  private pinSerial: number = 0;
  private removeSerial: number = 0;
  private pendingPinScope: string = '';
  private pendingPinPrevious: PersonalAgentPrefsState | undefined = undefined;

  @Computed get isCompact(): boolean { return this.env.isCompactSlab || Tokens.isCompactWidth(this.paneWidth); }

  @Monitor('localForward.choosing')
  syncLocalForwardPicker(): void {
    if (!this.localForward.choosing && this.forwardPickerOpen) {
      this.forwardPickerOpen = false;
    }
  }

  private rollbackPendingPin(targetScope?: string): void {
    if (!this.pendingPinScope || !this.pendingPinPrevious) return;
    if (targetScope === undefined || this.pendingPinScope === targetScope) {
      this.prefs = this.pendingPinPrevious;
      this.pendingPinScope = '';
      this.pendingPinPrevious = undefined;
    }
  }

  private resetOwnerState(scope: string): void {
    this.lastOwner = this.model;
    this.lastScope = scope;
    this.pendingPinScope = '';
    this.pendingPinPrevious = undefined;
    this.loadSerial++;
    this.detailSerial++;
    this.sendSerial++;
    this.settingsSerial++;
    this.prefsSerial++;
    this.busySerial++;
    this.pinSerial++;
    this.removeSerial++;
    this.loading = false;
    this.loadError = '';
    this.sources = [];
    this.sessions = [];
    this.hiddenSessions = [];
    this.releaseReply();
    this.replyOwner = undefined;
    this.replyScope = '';
    this.replyRevision.reset();
    this.activeSession = undefined;
    this.messages = [];
    this.messagesLoading = false;
    this.replyDraft = '';
    this.busySessionId = '';
    this.settingsOpen = false;
    this.settingsExtensionOpen = false;
    this.accountPage = undefined;
    this.prefs = parsePersonalAgentPrefs(undefined);
    this.prefsHubBacked = true;
    this.pinSaving = false;
    this.removingFromList = false;
  }

  aboutToAppear(): void {
    this.mounted = true;
    this.replyVisible = true;
    const scope = this.model.scope();
    const drifted = this.lastOwner !== undefined && (this.model !== this.lastOwner || scope !== this.lastScope);
    if (drifted) {
      this.resetOwnerState(scope);
    } else {
      this.lastOwner = this.model;
      this.lastScope = scope;
      this.loading = false;
      this.messagesLoading = false;
      this.busySessionId = '';
      this.pinSaving = false;
      this.removingFromList = false;
      this.pendingPinScope = '';
      this.pendingPinPrevious = undefined;
      this.loadSerial++;
      this.detailSerial++;
      this.sendSerial++;
      this.settingsSerial++;
      this.prefsSerial++;
      this.busySerial++;
      this.pinSerial++;
      this.removeSerial++;
      if (this.replyAttempt) {
        const receipt = this.replyReceipt;
        const journal = this.replyJournal;
        const evicted = !!receipt && (receipt.state === 'pending' || receipt.state === 'unknown') &&
          (!journal || journal.scopeRetired || journal.record(receipt.id) !== receipt);
        if (!this.ownsReply(this.replyAttempt) || evicted) {
          this.releaseReply();
        } else {
          this.sending = true;
          this.observeReply(this.replyAttempt);
        }
      } else {
        this.sending = false;
      }
    }
    this.loadAll().catch(() => undefined);
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.replyVisible = false;
    this.stopReplyReceipt?.();
    this.stopReplyReceipt = undefined;
    this.rollbackPendingPin(this.model.scope());
    this.loadSerial++;
    this.detailSerial++;
    this.sendSerial++;
    this.settingsSerial++;
    this.prefsSerial++;
    this.busySerial++;
    this.pinSerial++;
    this.removeSerial++;
    this.loading = false;
    this.messagesLoading = false;
    this.sending = false;
    this.busySessionId = '';
    this.pinSaving = false;
    this.removingFromList = false;
  }

  @Monitor('activeSession')
  replySessionChanged(): void {
    if (!this.activeSession) this.releaseReply();
  }

  @Monitor('model', 'model.profile', 'model.connected')
  onScopeChanged(): void {
    const scope = this.model.scope();
    if (this.model !== this.lastOwner || scope !== this.lastScope) {
      this.resetOwnerState(scope);
    } else if (this.model.connected === false && !this.model.demo) {
      this.rollbackPendingPin(scope);
      this.loadSerial++;
      this.detailSerial++;
      this.sendSerial++;
      this.settingsSerial++;
      this.busySerial++;
      this.pinSerial++;
      this.removeSerial++;
      this.loading = false;
      this.messagesLoading = false;
      this.busySessionId = '';
      this.pinSaving = false;
      this.removingFromList = false;
    }
    if (this.mounted) {
      this.loadAll().catch(() => undefined);
    }
  }

  private async loadLocalPrefs(owner: ClientModel): Promise<PersonalAgentPrefsState> {
    try {
      const raw = await owner.loadView(personalAgentPrefsLocalKey(owner.profile.id));
      if (raw) return parsePersonalAgentPrefs(JSON.parse(raw) as Object);
    } catch (_) {}
    return parsePersonalAgentPrefs(undefined);
  }

  private async saveLocalPrefs(owner: ClientModel, next: PersonalAgentPrefsState): Promise<void> {
    try {
      await owner.saveView(personalAgentPrefsLocalKey(owner.profile.id), JSON.stringify(next.raw));
    } catch (_) {}
  }

  private async loadAll(): Promise<void> {
    if (!this.mounted) return;
    const serial = ++this.loadSerial;
    const prefsToken = this.prefsSerial;
    const owner = this.model;
    const scope = owner.scope();
    const generation = owner.connectionGeneration();
    if (!owner.profile.id || (!owner.connected && !owner.demo)) {
      this.loading = false;
      this.loadError = 'offline';
      return;
    }
    const stillValid = (): boolean =>
      this.mounted && serial === this.loadSerial && owner === this.model && owner.owns(generation, scope);
    this.loading = true;
    this.loadError = '';
    let prefsErrStatus = 0;
    let prefsLoadedFromHub = false;
    try {
      const repo = owner.repo();
      const results = await Promise.all([
        repo.call('/api/v1/agents', 'GET', undefined, undefined, stillValid),
        repo.call('/api/v1/agents/sessions', 'GET', undefined, undefined, stillValid),
        repo.call('/api/v1/agents/hidden', 'GET', undefined, undefined, stillValid).catch((): Record<string, Object> => ({})),
        repo.call(PERSONAL_AGENT_PREFS_PATH, 'GET', undefined, undefined, stillValid).then((res: Record<string, Object>) => {
          prefsLoadedFromHub = true;
          return res;
        }).catch((err: Error): Record<string, Object> => {
          prefsErrStatus = err instanceof HttpFailure ? err.status : -1;
          return {};
        })
      ]);
      if (!stillValid()) return;
      this.sources = parsePersonalAgentSources(results[0]);
      this.sessions = parsePersonalAgentSessionsPage(results[1]).sessions;
      this.hiddenSessions = parsePersonalAgentSessionsPage(results[2]).sessions;
      if (prefsToken === this.prefsSerial && !this.pinSaving) {
        if (prefsLoadedFromHub) {
          this.prefsHubBacked = true;
          this.prefs = parsePersonalAgentPrefs(results[3]);
          await this.saveLocalPrefs(owner, this.prefs);
        } else if (isPersonalAgentPrefsUnsupportedStatus(prefsErrStatus)) {
          this.prefsHubBacked = false;
          const loaded = await this.loadLocalPrefs(owner);
          if (stillValid() && prefsToken === this.prefsSerial && !this.pinSaving) {
            this.prefs = loaded;
          }
        } else {
          const loaded = await this.loadLocalPrefs(owner);
          if (stillValid() && prefsToken === this.prefsSerial && !this.pinSaving) {
            this.prefs = loaded;
          }
        }
      }
    } catch (_) {
      if (!stillValid()) return;
      this.loadError = 'failed';
    } finally {
      if (serial === this.loadSerial) {
        this.loading = false;
      }
    }
  }

  private async openSession(session: PersonalAgentSession): Promise<void> {
    if (!this.mounted) return;
    Haptics.tap();
    this.releaseReply();
    this.activeSession = session;
    this.messages = [];
    this.replyOwner = this.model;
    this.replyScope = this.model.scope();
    this.replyRevision.reset();
    this.replyDraft = '';
    await this.loadMessages(session);
  }

  private async loadMessages(session: PersonalAgentSession): Promise<void> {
    this.messagesLoading = true;
    const serial = ++this.detailSerial;
    const owner = this.model;
    const scope = owner.scope();
    const generation = owner.connectionGeneration();
    const stillValid = (): boolean =>
      this.mounted && serial === this.detailSerial && owner === this.model && owner.owns(generation, scope);
    try {
      const repo = owner.repo();
      const path = personalAgentSessionPath(session.id);
      const raw = await repo.call(path + '/messages?limit=30', 'GET', undefined, undefined, stillValid);
      if (!stillValid()) return;
      const updatedSession = parsePersonalAgentSession(raw['session']);
      if (updatedSession && updatedSession.id === session.id) {
        this.activeSession = updatedSession;
      }
      this.messages = parsePersonalAgentMessages(raw);
      if (session.unreadCount > 0) {
        repo.call(path + '/read', 'POST', {}, undefined, stillValid).catch(() => undefined);
      }
    } catch (_) {
      if (!stillValid()) return;
    } finally {
      if (serial === this.detailSerial) {
        this.messagesLoading = false;
      }
    }
  }

  private editReply(value: string): void {
    if (this.replyDraft === value) return;
    this.replyRevision.edit();
    this.replyDraft = value;
  }

  private releaseReply(): void {
    this.stopReplyReceipt?.();
    this.stopReplyReceipt = undefined;
    this.replyJournal = undefined;
    this.replyReceipt = undefined;
    this.replyAttempt = undefined;
    this.sending = false;
  }

  private ownsReply(attempt: PersonalAgentReply): boolean {
    return this.replyAttempt === attempt && this.model === this.replyOwner &&
      this.replyScope === this.model.scope() && !this.replyJournal?.scopeRetired && attempt.targets(this.activeSession);
  }

  private settleReply(attempt: PersonalAgentReply, done: boolean): void {
    if (this.replyAttempt !== attempt) return;
    if (this.ownsReply(attempt)) {
      if (done && attempt.consume(this.replyRevision)) this.replyDraft = '';
      const journal = this.replyJournal;
      if (journal && !journal.scopeRetired && Array.isArray(this.model.unresolvedWrites)) {
        try {
          if (this.model.repo().mutations === journal) {
            this.model.unresolvedWrites = journal.blocked();
          }
        } catch (err) {
          console.warn('agents:sync_unresolved_writes_skipped', (err as Error)?.message || '');
        }
      }
    }
    this.releaseReply();
  }

  private observeReply(attempt: PersonalAgentReply): void {
    const journal = this.replyJournal, record = this.replyReceipt;
    if (!this.replyVisible || !journal || !record || this.stopReplyReceipt || !this.ownsReply(attempt)) return;
    // The captured record may already have left bounded terminal history while the sheet was hidden.
    if (['done', 'failed', 'checked'].includes(record.state)) {
      this.settleReply(attempt, record.state === 'done');
      return;
    }
    if (journal.scopeRetired || journal.record(record.id) !== record) {
      this.releaseReply();
      return;
    }
    this.stopReplyReceipt = journal.observeTerminal(record, (row: MutationRecord): void => {
      if (row === record && attempt.matchesReceipt(row.id, row.path, row.method, row.manager)) {
        this.settleReply(attempt, row.state === 'done');
      }
    });
  }

  private canSendReply(): boolean {
    const session = this.activeSession;
    return !!session?.canSend && !!this.replyDraft.trim() && !this.sending && this.replyVisible && this.mounted &&
      (this.model.connected !== false || this.model.demo) &&
      this.model === this.replyOwner && this.replyScope === this.model.scope() &&
      !this.model.operationBlocked?.(personalAgentSessionPath(session.id) + '/messages');
  }

  private async sendReply(): Promise<void> {
    const session = this.activeSession;
    const text = this.replyDraft.trim();
    if (!session || !this.canSendReply()) return;
    const owner = this.model;
    const scope = owner.scope();
    const generation = owner.connectionGeneration();
    const token = ++this.sendSerial;
    const attempt = new PersonalAgentReply(this.replyRevision, session, personalAgentSessionPath(session.id) + '/messages',
      owner.profile?.manager || '', (): string => util.generateRandomUUID());
    this.replyAttempt = attempt;
    this.sending = true;
    try {
      const repo = owner.repo();
      this.replyJournal = repo.mutations;
      const receipt = await repo.call(attempt.path, 'POST',
        Wire.payload(['clientId', 'text'], [attempt.clientId, text]), attempt.operation,
        (): boolean => this.replyVisible && this.mounted && token === this.sendSerial && this.ownsReply(attempt) &&
          !!this.activeSession?.canSend && owner.owns(generation, scope) && owner.repo() === repo, false,
        (result: Record<string, Object>): boolean => {
          const outcome = attempt.outcome(result, true);
          if (outcome === 'failed') throw new HttpFailure(0, 'request_failed', false);
          return outcome === 'done';
        });
      const done = attempt.outcome(receipt, !!repo.mutations) === 'done';
      const refresh = done && this.replyVisible && this.mounted && this.ownsReply(attempt) && owner.owns(generation, scope);
      this.settleReply(attempt, done);
      if (refresh) await this.loadMessages(session);
    } catch (error) {
      if (this.replyAttempt !== attempt) return;
      const current = this.ownsReply(attempt) && owner.owns(generation, scope);
      const record = this.replyJournal?.record(attempt.operation);
      if (record && attempt.matchesReceipt(record.id, record.path, record.method, record.manager)) {
        this.replyReceipt = record;
        this.observeReply(attempt);
      } else this.settleReply(attempt, false);
      if (current && this.replyVisible && this.mounted) owner.reportError?.(error as Error);
    }
  }

  private async hideSession(session: PersonalAgentSession): Promise<void> {
    const owner = this.model;
    const scope = owner.scope();
    const generation = owner.connectionGeneration();
    if (!this.mounted || this.busySessionId || !owner.owns(generation, scope) || (!owner.connected && !owner.demo)) return;
    const token = ++this.busySerial;
    const stillValid = (): boolean =>
      this.mounted && token === this.busySerial && owner === this.model && owner.owns(generation, scope);
    this.busySessionId = session.id;
    try {
      await owner.repo().call(personalAgentSessionPath(session.id) + '/hide', 'POST', {}, undefined, stillValid);
      if (!stillValid()) return;
      this.sessions = this.sessions.filter((item: PersonalAgentSession) => item.id !== session.id);
      this.hiddenSessions = [session].concat(this.hiddenSessions.filter((item: PersonalAgentSession) => item.id !== session.id));
      this.onChanged();
    } catch (_) {
      if (!stillValid()) return;
      // Reload to reconcile.
      await this.loadAll();
    } finally {
      if (token === this.busySerial && this.busySessionId === session.id) {
        this.busySessionId = '';
      }
    }
  }

  private async unhideSession(session: PersonalAgentSession): Promise<void> {
    const owner = this.model;
    const scope = owner.scope();
    const generation = owner.connectionGeneration();
    if (!this.mounted || this.busySessionId || !owner.owns(generation, scope) || (!owner.connected && !owner.demo)) return;
    const token = ++this.busySerial;
    const stillValid = (): boolean =>
      this.mounted && token === this.busySerial && owner === this.model && owner.owns(generation, scope);
    this.busySessionId = session.id;
    try {
      await owner.repo().call(personalAgentSessionPath(session.id) + '/unhide', 'POST', {}, undefined, stillValid);
      if (!stillValid()) return;
      this.hiddenSessions = this.hiddenSessions.filter((item: PersonalAgentSession) => item.id !== session.id);
      await this.loadAll();
      if (!stillValid()) return;
      this.onChanged();
    } catch (_) {
      if (!stillValid()) return;
      await this.loadAll();
    } finally {
      if (token === this.busySerial && this.busySessionId === session.id) {
        this.busySessionId = '';
      }
    }
  }

  private filteredSessions(): PersonalAgentSession[] {
    return sortPersonalAgentSessionsByPin(filterPersonalAgentSessions(this.sessions, this.query), this.prefs);
  }

  private sessionTitle(s: PersonalAgentSession): string {
    return s.title.trim() || s.sessionKey || s.id;
  }

  private forwardController(): PhoneChatForward {
    return this.forwardState || this.localForward;
  }

  private providerLabel(provider: string): string {
    return personalAgentProviderLabel(provider, tr('personal_agent_other_service'));
  }

  private copyMessageText(text: string): void {
    try {
      pasteboard.getSystemPasteboard().setDataSync(
        pasteboard.createData(pasteboard.MIMETYPE_TEXT_PLAIN, text)
      );
      Haptics.success();
      toastCenter.success(tr('copied'));
    } catch (_) {
      toastCenter.error(tr('failed'));
    }
  }

  private async shareMessageText(text: string): Promise<void> {
    const context = this.getUIContext().getHostContext() as common.UIAbilityContext | undefined;
    if (!context) {
      this.copyMessageText(text);
      return;
    }
    try {
      const record: systemShare.SharedRecord = {
        utd: uniformTypeDescriptor.UniformDataType.PLAIN_TEXT,
        content: text
      };
      await new systemShare.ShareController(new systemShare.SharedData(record)).show(context, {});
      Haptics.success();
    } catch (_) {
      this.copyMessageText(text);
    }
  }

  private startForwardMessage(session: PersonalAgentSession, msg: PersonalAgentMessage): void {
    if (!this.model.connected || !msg.plainText.trim()) return;
    const isUser = msg.role === 'user';
    const author = isUser ? tr('chat_forward_me') : this.providerLabel(session.provider);
    const titleText = this.sessionTitle(session);
    const heading = tr('chat_forward_from').replace('{1}', author) + (titleText ? ' · ' + titleText : '');
    const block = makeForward({
      machineID: 'agents',
      sessionID: session.id,
      item: msg.externalId,
      role: isUser ? 'user' : 'other',
      author,
      chat: titleText,
      project: '',
      machine: '',
      time: forwardTimestamp(msg.createTimeMs),
      url: personalAgentForwardLink(session.id)
    }, msg.plainText, heading);
    if (this.forwardState) {
      this.forwardState.startExternalForward(this.model, Wire.record(block as Object), msg.plainText);
      this.onClose();
      return;
    }
    this.localForward.startExternalForward(this.model, Wire.record(block as Object), msg.plainText);
    this.forwardPickerOpen = true;
  }

  private async openConversationSettings(session: PersonalAgentSession): Promise<void> {
    if (!this.mounted) return;
    Haptics.tap();
    this.settingsExtensionOpen = false;
    this.accountPage = undefined;
    this.removingFromList = false;
    this.settingsOpen = true;
    const serial = ++this.settingsSerial;
    const prefsToken = this.prefsSerial;
    const owner = this.model;
    const scope = owner.scope();
    const generation = owner.connectionGeneration();
    if (!owner.profile.id || (!owner.connected && !owner.demo)) return;
    const stillValid = (): boolean =>
      this.mounted && serial === this.settingsSerial && owner === this.model && owner.owns(generation, scope);
    try {
      const repo = owner.repo();
      const sourcesRes = await repo.call('/api/v1/agents', 'GET', undefined, undefined, stillValid).catch((): Record<string, Object> => ({}));
      let hubPrefsOk = false;
      let prefsStatus = 0;
      const prefsRes = await repo.call(PERSONAL_AGENT_PREFS_PATH, 'GET', undefined, undefined, stillValid).then((res: Record<string, Object>) => {
        hubPrefsOk = true;
        return res;
      }).catch((err: Error): Record<string, Object> => {
        prefsStatus = err instanceof HttpFailure ? err.status : -1;
        return {};
      });
      if (!stillValid()) return;
      const parsedSources = parsePersonalAgentSources(sourcesRes);
      if (parsedSources.length > 0) this.sources = parsedSources;
      if (prefsToken === this.prefsSerial && !this.pinSaving) {
        if (hubPrefsOk) {
          this.prefsHubBacked = true;
          this.prefs = parsePersonalAgentPrefs(prefsRes);
          await this.saveLocalPrefs(owner, this.prefs);
        } else if (isPersonalAgentPrefsUnsupportedStatus(prefsStatus)) {
          this.prefsHubBacked = false;
          const loaded = await this.loadLocalPrefs(owner);
          if (stillValid() && prefsToken === this.prefsSerial && !this.pinSaving) {
            this.prefs = loaded;
          }
        }
      }
      if (!stillValid()) return;
      const extId = personalAgentExtensionIdOf(session, this.sources);
      if (extId && session.accountId) {
        const uiPath = '/api/v1/' + (owner.features.includes('extensions') ? 'extensions' : 'plugins') + '/-/ui';
        const uiList = await repo.call(uiPath, 'GET', undefined, undefined, stillValid).catch((): Record<string, Object> => ({}));
        if (!stillValid()) return;
        this.accountPage = findPersonalAgentAccountsUIPage(uiList, extId);
      }
    } catch (_) {}
  }

  private async togglePin(session: PersonalAgentSession): Promise<void> {
    if (!this.mounted || this.pinSaving) return;
    const owner = this.model;
    const scope = owner.scope();
    const generation = owner.connectionGeneration();
    if (!owner.owns(generation, scope) || (!owner.connected && !owner.demo)) return;
    const token = ++this.pinSerial;
    this.prefsSerial++;
    const stillValid = (): boolean =>
      this.mounted && token === this.pinSerial && owner === this.model && owner.owns(generation, scope);
    const previous = this.prefs;
    const next = togglePersonalAgentPin(previous, session.id);
    this.pendingPinScope = scope;
    this.pendingPinPrevious = previous;
    this.prefs = next;
    this.pinSaving = true;
    try {
      await this.saveLocalPrefs(owner, next);
      if (!stillValid()) {
        if (owner === this.model && owner.scope() === scope) {
          this.rollbackPendingPin(scope);
          await this.saveLocalPrefs(owner, previous);
        }
        return;
      }
      if (!this.prefsHubBacked || owner.demo) {
        this.pendingPinScope = '';
        this.pendingPinPrevious = undefined;
        this.onChanged();
        return;
      }
      const saved = await owner.repo().call(PERSONAL_AGENT_PREFS_PATH, 'PUT', next.raw, undefined, stillValid);
      if (!stillValid()) {
        if (owner === this.model && owner.scope() === scope) {
          this.rollbackPendingPin(scope);
          await this.saveLocalPrefs(owner, previous);
        }
        return;
      }
      this.pendingPinScope = '';
      this.pendingPinPrevious = undefined;
      this.prefs = parsePersonalAgentPrefs(saved);
      await this.saveLocalPrefs(owner, this.prefs);
      if (stillValid()) this.onChanged();
    } catch (err) {
      if (!stillValid()) {
        if (owner === this.model && owner.scope() === scope) {
          this.rollbackPendingPin(scope);
          await this.saveLocalPrefs(owner, previous);
        }
        return;
      }
      this.pendingPinScope = '';
      this.pendingPinPrevious = undefined;
      if (err instanceof HttpFailure && isPersonalAgentPrefsUnsupportedStatus(err.status)) {
        this.prefsHubBacked = false;
        this.onChanged();
      } else {
        this.prefs = previous;
        await this.saveLocalPrefs(owner, previous);
        if (stillValid()) toastCenter.error(tr('failed'));
      }
    } finally {
      if (token === this.pinSerial) {
        if (owner === this.model && owner.scope() === scope) {
          this.rollbackPendingPin(scope);
        }
        this.pinSaving = false;
      }
    }
  }

  private openInBrowser(session: PersonalAgentSession): void {
    const address = personalAgentWebURL(this.model.profile.baseUrl, session.id);
    if (!address) return;
    const host = this.getUIContext().getHostContext() as common.UIAbilityContext | undefined;
    host?.openLink(address).catch(() => {});
  }

  private async removeFromSettings(session: PersonalAgentSession): Promise<void> {
    if (!this.mounted || this.removingFromList) return;
    const owner = this.model;
    const scope = owner.scope();
    const generation = owner.connectionGeneration();
    if (!owner.owns(generation, scope) || (!owner.connected && !owner.demo)) return;
    const token = ++this.removeSerial;
    const stillValid = (): boolean =>
      this.mounted && token === this.removeSerial && owner === this.model && owner.owns(generation, scope);
    this.removingFromList = true;
    try {
      await owner.repo().call(personalAgentSessionPath(session.id) + '/hide', 'POST', {}, undefined, stillValid);
      if (!stillValid()) return;
      this.sessions = this.sessions.filter((item: PersonalAgentSession) => item.id !== session.id);
      this.hiddenSessions = [session].concat(this.hiddenSessions.filter((item: PersonalAgentSession) => item.id !== session.id));
      toastCenter.success(tr('personal_agent_removed_toast').replace('{title}', this.sessionTitle(session)));
      if (this.activeSession?.id === session.id) {
        this.settingsExtensionOpen = false;
        this.settingsOpen = false;
        this.detailSerial++;
        this.releaseReply();
        this.activeSession = undefined;
        this.messages = [];
        this.replyDraft = '';
      }
      this.onChanged();
    } catch (_) {
      if (stillValid()) {
        toastCenter.error(tr('failed'));
      }
    } finally {
      if (token === this.removeSerial) {
        this.removingFromList = false;
      }
    }
  }

  private sessionAccount(session: PersonalAgentSession): PersonalAgentAccount | undefined {
    return personalAgentAccountOf(session, this.sources);
  }

  @Builder messageContextMenu(session: PersonalAgentSession, msg: PersonalAgentMessage) {
    Menu() {
      MenuItem({ content: tr('copy') })
        .onClick(() => {
          this.copyMessageText(msg.plainText);
        })
        .id('personal.agents.message.copy')
      MenuItem({
        content: tr('chat_forward_action'),
        symbolStartIcon: new SymbolGlyphModifier($r('sys.symbol.arrowshape_turn_up_right'))
      })
        .enabled(this.model.connected)
        .onClick(() => {
          this.startForwardMessage(session, msg);
        })
        .id('personal.agents.message.forward')
      MenuItem({ content: tr('personal_agent_msg_share') })
        .onClick(() => {
          this.shareMessageText(msg.plainText).catch(() => undefined);
        })
        .id('personal.agents.message.share')
    }
  }

  @Builder forwardPickerSheet() {
    Column() {
      PhoneChatForwardPicker({
        source: this.model,
        state: this.forwardController(),
        onTarget: (_row) => {
          this.forwardPickerOpen = false;
        },
        onNewAgent: () => {
          this.forwardPickerOpen = false;
          this.onForwardNewAgent();
        }
      })
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
  }

  @Builder settingsRowItem(label: string, value: string, identity: string) {
    Row({ space: Tokens.spaceS }) {
      Text(label)
        .fontSize(Tokens.typeSize('secondary', this.isCompact))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.ink)
      Blank().layoutWeight(1)
      Text(value)
        .fontSize(Tokens.typeSize('secondary', this.isCompact))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary)
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
        .constraintSize({ maxWidth: '60%' })
    }
    .width('100%')
    .constraintSize({ minHeight: Tokens.controlTouch })
    .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceS, bottom: Tokens.spaceS })
    .id(identity)
  }

  @Builder conversationSettingsSheet() {
    if (this.activeSession) {
      Column({ space: 0 }) {
        if (this.settingsExtensionOpen && this.accountPage && this.activeSession.accountId) {
          PersonaSheetHeader({
            title: this.accountPage.title || tr('personal_agent_settings_account_settings'),
            leadingMark: 'navigationBack',
            closeLabel: tr('back'),
            closeIdentity: 'personal.agents.settings.account.back',
            showDivider: true,
            onClose: () => {
              this.settingsExtensionOpen = false;
            }
          })
          ExtensionPage({
            model: this.model,
            extensionId: this.accountPage.extensionId,
            uiId: PERSONAL_AGENT_ACCOUNTS_UI,
            state: personalAgentAccountState(this.activeSession.accountId),
            active: true,
            onBack: () => {
              this.settingsExtensionOpen = false;
            }
          })
            .layoutWeight(1)
        } else {
          PersonaSheetHeader({
            title: tr('personal_agent_settings_title'),
            closeIdentity: 'personal.agents.settings.close',
            showDivider: true,
            onClose: () => {
              this.settingsOpen = false;
            }
          })

          Scroll() {
            Column({ space: Tokens.spaceM }) {
              Column() {
                Row({ space: Tokens.spaceM }) {
                  Stack({ alignContent: Alignment.Center }) {
                    Text(this.sessionTitle(this.activeSession).slice(0, 1).toUpperCase())
                      .fontSize('15vp')
                      .minFontScale(1)
                      .maxFontScale(1)
                      .fontWeight(FontWeight.Bold)
                      .fontColor(Colors.ai)
                  }
                  .width(40)
                  .height(40)
                  .borderRadius(20)
                  .backgroundColor(Colors.aiWash)
                  .flexShrink(0)
                  Column({ space: Tokens.spaceXxs }) {
                    Text(this.sessionTitle(this.activeSession))
                      .fontSize(Tokens.typeSize('cardTitle', this.isCompact))
                      .minFontScale(Tokens.typeMinScale('cardTitle'))
                      .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                      .fontWeight(FontWeight.Medium)
                      .fontColor(Colors.ink)
                      .maxLines(2)
                      .textOverflow({ overflow: TextOverflow.Ellipsis })
                    Text(this.providerLabel(this.activeSession.provider))
                      .fontSize(Tokens.typeSize('caption', this.isCompact))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(Colors.secondary)
                      .maxLines(1)
                  }
                  .layoutWeight(1)
                  .alignItems(HorizontalAlign.Start)
                }
                .width('100%')
                .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceM })

                Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })

                Row({ space: Tokens.spaceS }) {
                  SymbolGlyph($r('sys.symbol.pin')).fontSize(Tokens.interfaceFontVp(16, this.env.fontScale)).fontColor([Colors.link])
                  Text(tr('personal_agent_settings_pin'))
                    .fontSize(Tokens.typeSize('secondary', this.isCompact))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontColor(Colors.ink)
                    .layoutWeight(1)
                  Toggle({ type: ToggleType.Switch, isOn: isPersonalAgentPinned(this.prefs, this.activeSession.id) })
                    .enabled(!this.pinSaving)
                    .selectedColor(Colors.action)
                    .accessibilityText(tr('personal_agent_settings_pin'))
                    .onChange((value: boolean) => {
                      if (value !== isPersonalAgentPinned(this.prefs, this.activeSession!.id)) {
                        this.togglePin(this.activeSession!).catch(() => undefined);
                      }
                    })
                    .id('personal.agents.settings.pin')
                }
                .width('100%')
                .constraintSize({ minHeight: Tokens.controlTouch })
                .padding({ left: Tokens.spaceL, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
              }
              .width('100%')
              .backgroundColor(Colors.surface)
              .borderRadius(Tokens.radiusCard)
              .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })

              Column() {
                this.settingsRowItem(tr('personal_agent_settings_service'), this.providerLabel(this.activeSession.provider), 'personal.agents.settings.service')
                if (this.sessionAccount(this.activeSession)?.displayName) {
                  Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
                  this.settingsRowItem(tr('personal_agent_settings_account'), this.sessionAccount(this.activeSession)!.displayName, 'personal.agents.settings.account_name')
                }
                if (this.activeSession.model) {
                  Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
                  this.settingsRowItem(tr('personal_agent_settings_model'), this.activeSession.model, 'personal.agents.settings.model')
                }
                if (this.accountPage && this.activeSession.accountId) {
                  Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
                  Row({ space: Tokens.spaceS }) {
                    Column({ space: 2 }) {
                      Text(tr('personal_agent_settings_account_settings'))
                        .fontSize(Tokens.typeSize('secondary', this.isCompact))
                        .minFontScale(Tokens.typeMinScale('secondary'))
                        .maxFontScale(Tokens.typeMaxScale('secondary'))
                        .fontColor(Colors.ink)
                        .maxLines(1)
                      Text(tr('personal_agent_settings_account_detail'))
                        .fontSize(Tokens.typeSize('caption', this.isCompact))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .fontColor(Colors.secondary)
                        .maxLines(1)
                    }
                    .layoutWeight(1)
                    .alignItems(HorizontalAlign.Start)
                    SymbolGlyph(Symbols.expand).fontSize(Tokens.interfaceFontVp(12, this.env.fontScale)).fontColor([Colors.tertiary])
                  }
                  .width('100%')
                  .constraintSize({ minHeight: Tokens.controlTouch })
                  .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceS, bottom: Tokens.spaceS })
                  .accessibilityText(tr('personal_agent_settings_account_settings'))
                  .onClick(() => {
                    Haptics.tap();
                    this.settingsExtensionOpen = true;
                  })
                  .id('personal.agents.settings.account')
                }
              }
              .width('100%')
              .backgroundColor(Colors.surface)
              .borderRadius(Tokens.radiusCard)
              .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })

              if (this.sessionAccount(this.activeSession)?.lastError) {
                Text(this.sessionAccount(this.activeSession)!.lastError)
                  .fontSize(Tokens.typeSize('caption', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .width('100%')
                  .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
              }

              if (personalAgentWebURL(this.model.profile.baseUrl, this.activeSession.id)) {
                Column() {
                  Button(tr('personal_agent_settings_open_browser'), { type: ButtonType.Normal })
                    .buttonStyle(ButtonStyleMode.TEXTUAL)
                    .fontSize(Tokens.typeSize('bodyUi', this.isCompact))
                    .minFontScale(Tokens.typeMinScale('bodyUi'))
                    .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                    .fontColor(Colors.link)
                    .width('100%')
                    .constraintSize({ minHeight: Tokens.controlTouch })
                    .onClick(() => {
                      this.openInBrowser(this.activeSession!);
                    })
                    .id('personal.agents.settings.web')
                }
                .width('100%')
                .backgroundColor(Colors.surface)
                .borderRadius(Tokens.radiusCard)
                .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
              }

              Column({ space: Tokens.spaceXs }) {
                Column() {
                  Button(tr('personal_agent_settings_remove'), { type: ButtonType.Normal })
                    .buttonStyle(ButtonStyleMode.TEXTUAL)
                    .fontSize(Tokens.typeSize('bodyUi', this.isCompact))
                    .minFontScale(Tokens.typeMinScale('bodyUi'))
                    .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                    .fontColor(Colors.danger)
                    .enabled(!this.removingFromList)
                    .width('100%')
                    .constraintSize({ minHeight: Tokens.controlTouch })
                    .onClick(() => {
                      this.removeFromSettings(this.activeSession!).catch(() => undefined);
                    })
                    .id('personal.agents.settings.remove')
                }
                .width('100%')
                .backgroundColor(Colors.surface)
                .borderRadius(Tokens.radiusCard)
                .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
                Text(tr('personal_agent_settings_remove_hint'))
                  .fontSize(Tokens.typeSize('caption', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .width('100%')
                  .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
              }
              .width('100%')
            }
            .width('100%')
            .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceXl })
          }
          .layoutWeight(1)
        }
      }
      .width('100%')
      .height('100%')
      .backgroundColor(Colors.sheetBackground)
      .id('personal.agents.settings.sheet')
    }
  }

  @Builder sessionRow(session: PersonalAgentSession, hidden: boolean) {
    Row({ space: Tokens.spaceM }) {
      Stack({ alignContent: Alignment.Center }) {
        // Its product's mark when the provider is that product's own agent (Gemini for gemini_app, #31778).
        if (agentBrand(personalAgentProviderMark(session.provider))) {
          Image(agentBrand(personalAgentProviderMark(session.provider)))
            .width(20)
            .height(20)
            .objectFit(ImageFit.Contain)
            .fillColor(agentBrandColor(personalAgentProviderMark(session.provider)))
            .accessibilityText(this.providerLabel(session.provider))
        } else {
          Text(this.sessionTitle(session).slice(0, 1).toUpperCase())
            .fontSize('15vp')
            .minFontScale(1)
            .maxFontScale(1)
            .fontWeight(FontWeight.Bold)
            .fontColor(Colors.ai)
        }
      }
      .width(36)
      .height(36)
      .borderRadius(18)
      .backgroundColor(Colors.aiWash)
      .flexShrink(0)

      Column({ space: Tokens.spaceXxs }) {
        Row({ space: Tokens.spaceS }) {
          Text(this.sessionTitle(session))
            .fontSize(Tokens.typeSize('secondary', this.isCompact))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
          if (!hidden && isPersonalAgentPinned(this.prefs, session.id)) {
            SymbolGlyph($r('sys.symbol.pin'))
              .fontSize(Tokens.interfaceFontVp(12, this.env.fontScale))
              .fontColor([Colors.link])
          }
          if (session.provider) {
            PersonaStatusPill({ tone: 'neutral', label: this.providerLabel(session.provider) })
          }
        }
        .width('100%')

        if (session.previewText) {
          Text(session.previewText)
            .fontSize(Tokens.typeSize('caption', this.isCompact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
      }
      .layoutWeight(1)
      .alignItems(HorizontalAlign.Start)

      if (session.unreadCount > 0 && !hidden) {
        PersonaStatusPill({
          tone: 'unread',
          label: session.unreadCount > 99 ? '99+' : String(session.unreadCount)
        })
      }

      if (hidden) {
        Button(tr('personal_agents_restore'), { type: ButtonType.Capsule })
          .constraintSize({ minWidth: Tokens.controlBar, minHeight: 32 })
          .responseRegion({ x: 0, y: -6, width: '100%', height: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .backgroundColor(Colors.control)
          .fontColor(Colors.link)
          .fontSize(Tokens.typeSize('label', this.isCompact))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .enabled(!this.busySessionId)
          .onClick(() => {
            Haptics.tap();
            this.unhideSession(session).catch(() => undefined);
          })
          .id('personal.agents.restore.' + session.id)
      } else {
        Button(tr('personal_agents_hide'), { type: ButtonType.Normal })
          .buttonStyle(ButtonStyleMode.TEXTUAL)
          .fontSize(Tokens.typeSize('label', this.isCompact))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(Colors.secondary)
          .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceS, right: Tokens.spaceS })
          .enabled(!this.busySessionId)
          .onClick(() => {
            Haptics.tap();
            this.hideSession(session).catch(() => undefined);
          })
          .id('personal.agents.hide.' + session.id)
      }
    }
    .width('100%')
    .padding({ left: Tokens.spaceL, right: Tokens.spaceM, top: Tokens.spaceM, bottom: Tokens.spaceM })
    .alignItems(VerticalAlign.Center)
    .accessibilityText(
      hidden
        ? this.sessionTitle(session)
        : this.sessionTitle(session) + (isPersonalAgentPinned(this.prefs, session.id) ? ' · ' + tr('personal_agent_settings_pin') : '')
    )
    .onClick(() => {
      if (!hidden) {
        this.openSession(session).catch(() => undefined);
      }
    })
    .id('personal.agents.row.' + session.id)
  }

  @Builder sessionTranscript(session: PersonalAgentSession) {
    Column({ space: 0 }) {
      Column({ space: 0 }) {
        Row({ space: Tokens.spaceS }) {
          PhoneIconButton({
            symbol: 'navigationBack',
            label: tr('back'),
            identity: 'personal.agents.detail.back',
            controlDiameter: Tokens.controlBar,
            action: () => {
              this.detailSerial++;
              this.activeSession = undefined;
              this.messages = [];
            }
          })
          Column({ space: Tokens.spaceXxs }) {
            Text(this.sessionTitle(session))
              .fontSize(Tokens.typeSize('navTitle', this.isCompact))
              .minFontScale(Tokens.typeMinScale('navTitle'))
              .maxFontScale(Tokens.typeMaxScale('navTitle'))
              .fontWeight(600)
              .fontColor(Colors.ink)
              .textAlign(TextAlign.Center)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
            if (session.provider) {
              Text(this.providerLabel(session.provider))
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .textAlign(TextAlign.Center)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
            }
          }
          .layoutWeight(1)
          .alignItems(HorizontalAlign.Center)
          PhoneIconButton({
            symbol: Symbols.more,
            label: tr('personal_agent_settings_title'),
            identity: 'personal.agents.settings.open',
            controlDiameter: Tokens.controlBar,
            action: () => {
              this.openConversationSettings(session).catch(() => undefined);
            }
          })
        }
        .width('100%')
        .constraintSize({ minHeight: 56 })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
        .alignItems(VerticalAlign.Center)
        Divider().strokeWidth(Tokens.divider).color(Colors.divider)
      }
      .width('100%')

      if (this.messagesLoading) {
        Column() {
          LoadingProgress().width(Tokens.controlCompact).height(Tokens.controlCompact)
        }
        .width('100%')
        .layoutWeight(1)
        .justifyContent(FlexAlign.Center)
        .alignItems(HorizontalAlign.Center)
      } else {
        Scroll() {
          Column({ space: Tokens.spaceM }) {
            if (this.messages.length === 0) {
              Text(tr('empty'))
                .fontSize(Tokens.typeSize('secondary', this.isCompact))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.secondary)
                .width('100%')
                .textAlign(TextAlign.Center)
                .padding(Tokens.spaceXl)
            } else {
              ForEach(this.messages, (msg: PersonalAgentMessage) => {
                if (msg.plainText.trim().length > 0) {
                  Column({ space: Tokens.spaceXs }) {
                    Text(msg.role === 'user' ? tr('you') : this.sessionTitle(session))
                      .fontSize(Tokens.typeSize('label', this.isCompact))
                      .minFontScale(Tokens.typeMinScale('label'))
                      .maxFontScale(Tokens.typeMaxScale('label'))
                      .fontWeight(FontWeight.Medium)
                      .fontColor(Colors.secondary)
                    if (msg.plainText.length > 0) {
                      Text(msg.plainText)
                        .fontSize(Tokens.typeSize('secondary', this.isCompact))
                        .minFontScale(Tokens.typeMinScale('secondary'))
                        .maxFontScale(Tokens.typeMaxScale('secondary'))
                        .fontColor(Colors.ink)
                    }
                    ForEach(msg.attachments, (attachment: PersonalAgentAttachment) => {
                      PersonalAgentAttachmentView({ attachment: attachment, compact: this.isCompact })
                    }, (attachment: PersonalAgentAttachment, idx: number) => String(idx) + ':' + attachment.url + ':' + attachment.name)
                  }
                  .width('100%')
                  .alignItems(HorizontalAlign.Start)
                  .padding(Tokens.spaceM)
                  .backgroundColor(msg.role === 'user' ? Colors.selection : Colors.surface)
                  .borderRadius(Tokens.radiusCard)
                  .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
                  .bindContextMenu(this.messageContextMenu(session, msg), ResponseType.LongPress, { preview: MenuPreviewMode.IMAGE })
                } else {
                  Column({ space: Tokens.spaceXs }) {
                    Text(msg.role === 'user' ? tr('you') : this.sessionTitle(session))
                      .fontSize(Tokens.typeSize('label', this.isCompact))
                      .minFontScale(Tokens.typeMinScale('label'))
                      .maxFontScale(Tokens.typeMaxScale('label'))
                      .fontWeight(FontWeight.Medium)
                      .fontColor(Colors.secondary)
                    if (msg.plainText.length > 0) {
                      Text(msg.plainText)
                        .fontSize(Tokens.typeSize('secondary', this.isCompact))
                        .minFontScale(Tokens.typeMinScale('secondary'))
                        .maxFontScale(Tokens.typeMaxScale('secondary'))
                        .fontColor(Colors.ink)
                    }
                    ForEach(msg.attachments, (attachment: PersonalAgentAttachment) => {
                      PersonalAgentAttachmentView({ attachment: attachment, compact: this.isCompact })
                    }, (attachment: PersonalAgentAttachment, idx: number) => String(idx) + ':' + attachment.url + ':' + attachment.name)
                  }
                  .width('100%')
                  .alignItems(HorizontalAlign.Start)
                  .padding(Tokens.spaceM)
                  .backgroundColor(msg.role === 'user' ? Colors.selection : Colors.surface)
                  .borderRadius(Tokens.radiusCard)
                  .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
                }
              }, (msg: PersonalAgentMessage, idx: number) => msg.externalId || String(idx))
            }
          }
          .width('100%')
          .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceL })
        }
        .width('100%')
        .layoutWeight(1)
        .align(Alignment.TopStart)
      }

      if (session.canSend) {
        Row({ space: Tokens.spaceS }) {
          TextInput({ text: this.replyDraft, placeholder: tr('reply') })
            .layoutWeight(1)
            .constraintSize({ minHeight: Tokens.controlBar })
            .fontSize(Tokens.typeSize('secondary', this.isCompact))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .backgroundColor(Colors.surface)
            .borderRadius(Tokens.radiusCapsule)
            .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
            .onChange((v: string) => { this.editReply(v); })
            .onSubmit(() => { this.sendReply().catch(() => undefined); })
          Button({ type: ButtonType.Circle }) {
            SymbolGlyph(Symbols.send).fontSize(Tokens.interfaceFontVp(18, this.env.fontScale)).fontColor([Colors.onAction])
          }
          .width(Tokens.controlBar)
          .height(Tokens.controlBar)
          .backgroundColor(Colors.action)
          .accessibilityText(tr('send'))
          .enabled(this.canSendReply())
          .onClick(() => {
            Haptics.tap();
            this.sendReply().catch(() => undefined);
          })
          .id('personal.agents.send')
        }
        .width('100%')
        .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceS, bottom: Tokens.spaceL })
        .backgroundColor(Colors.sheetBackground)
      }
    }
    .width('100%')
    .height('100%')
  }

  build() {
    Column({ space: 0 }) {
      if (this.activeSession) {
        this.sessionTranscript(this.activeSession)
      } else {
        PersonaSheetHeader({
          title: tr('personal_agents'),
          closeIdentity: 'personal.agents.close',
          showDivider: true,
          onClose: () => this.onClose()
        })

        Row({ space: Tokens.spaceS }) {
          SymbolGlyph(Symbols.search)
            .fontSize(Tokens.interfaceFontVp(16, this.env.fontScale))
            .fontColor([Colors.secondary])
          TextInput({ text: this.query, placeholder: tr('search') })
            .layoutWeight(1)
            .constraintSize({ minHeight: Tokens.controlBar - Tokens.spaceSm })
            .fontSize(Tokens.typeSize('secondary', this.isCompact))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.ink)
            .backgroundColor(Color.Transparent)
            .padding({ left: 0, right: 0 })
            .onChange((v: string) => { this.query = v; })
            .id('personal.agents.search')
        }
        .width('calc(100% - 32vp)')
        .margin({ top: Tokens.spaceM, bottom: Tokens.spaceS })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
        .backgroundColor(Colors.surface)
        .borderRadius(Tokens.radiusSheetCard)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusSheetCard })

        if (this.loading && this.sessions.length === 0) {
          Column() {
            LoadingProgress().width(Tokens.controlCompact).height(Tokens.controlCompact)
          }
          .width('100%')
          .layoutWeight(1)
          .justifyContent(FlexAlign.Center)
          .alignItems(HorizontalAlign.Center)
        } else if (this.loadError && this.sessions.length === 0) {
          Column({ space: Tokens.spaceM }) {
            Text(tr(this.loadError))
              .fontSize(Tokens.typeSize('secondary', this.isCompact))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.secondary)
            Button(tr('retry'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .fontSize(Tokens.typeSize('buttonSecondary', this.isCompact))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
              .backgroundColor(Colors.action)
              .fontColor(Colors.onAction)
              .onClick(() => { this.loadAll().catch(() => undefined); })
          }
          .width('100%')
          .layoutWeight(1)
          .justifyContent(FlexAlign.Center)
          .alignItems(HorizontalAlign.Center)
        } else {
          Scroll() {
            Column({ space: Tokens.spaceL }) {
              if (this.filteredSessions().length === 0) {
                Text(tr(this.query.trim() ? 'no_results' : 'empty'))
                  .fontSize(Tokens.typeSize('secondary', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.secondary)
                  .width('100%')
                  .textAlign(TextAlign.Center)
                  .padding(Tokens.spaceXl)
              } else {
                Column() {
                  ForEach(this.filteredSessions(), (session: PersonalAgentSession, idx: number) => {
                    if (idx > 0) {
                      Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: 64 })
                    }
                    this.sessionRow(session, false)
                  }, (session: PersonalAgentSession) => session.id + ':' + (isPersonalAgentPinned(this.prefs, session.id) ? 'p' : 'n') + ':' + String(session.unreadCount) + ':' + session.previewText)
                }
                .width('100%')
                .backgroundColor(Colors.surface)
                .borderRadius(Tokens.radiusCard)
                .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
                .shadow(PhoneStyle.cardElevation(this.env.dark))
                .clip(true)
              }

              if (this.hiddenSessions.length > 0) {
                Column({ space: Tokens.spaceS }) {
                  Button({ type: ButtonType.Normal }) {
                    Row({ space: Tokens.spaceS }) {
                      Text(tr('personal_agents_removed').replace('{count}', String(this.hiddenSessions.length)))
                        .fontSize(Tokens.typeSize('sectionHeader', this.isCompact))
                        .minFontScale(Tokens.typeMinScale('sectionHeader'))
                        .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
                        .fontFeature(Tokens.tabularNumerals)
                        .fontWeight(600)
                        .fontColor(Colors.secondary)
                        .layoutWeight(1)
                      SymbolGlyph(this.showHidden ? Symbols.down : Symbols.expand)
                        .fontSize(Tokens.interfaceFontVp(12, this.env.fontScale))
                        .fontColor([Colors.secondary])
                    }
                    .width('100%')
                    .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
                  }
                  .width('100%')
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .backgroundColor(Color.Transparent)
                  .onClick(() => {
                    Haptics.tap();
                    Motion.run(this.getUIContext(), Motion.state(this.env.reduceMotion), () => {
                      this.showHidden = !this.showHidden;
                    });
                  })
                  .id('personal.agents.removed.toggle')

                  if (this.showHidden) {
                    Column() {
                      ForEach(this.hiddenSessions, (session: PersonalAgentSession, idx: number) => {
                        if (idx > 0) {
                          Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: 64 })
                        }
                        this.sessionRow(session, true)
                      }, (session: PersonalAgentSession) => 'hidden:' + session.id)
                    }
                    .width('100%')
                    .backgroundColor(Colors.surface)
                    .borderRadius(Tokens.radiusCard)
                    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
                    .clip(true)
                  }
                }
                .width('100%')
              }
            }
            .width('100%')
            .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceS, bottom: Tokens.spaceXl })
          }
          .width('100%')
          .layoutWeight(1)
          .align(Alignment.TopStart)
        }
      }
      Column().width(0).height(0)
        .bindSheet($$this.settingsOpen, this.conversationSettingsSheet(), {
          showClose: false,
          dragBar: false,
          backgroundColor: Colors.sheetBackground,
          onDisappear: () => {
            this.settingsOpen = false;
            this.settingsExtensionOpen = false;
          }
        })
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .onAreaChange((_old: Area, area: Area) => {
      const w = Number(area.width);
      if (Number.isFinite(w) && w > 0 && Math.abs(w - this.paneWidth) > 0.5) this.paneWidth = w;
    })
    .bindSheet($$this.forwardPickerOpen, this.forwardPickerSheet(), {
      showClose: false,
      dragBar: false,
      backgroundColor: Colors.sheetBackground,
      onDisappear: () => {
        this.forwardPickerOpen = false;
        if (this.localForward.isChoosing(this.model)) this.localForward.cancelPicker();
      }
    })
    .id('personal.agents.sheet')
  }
}
