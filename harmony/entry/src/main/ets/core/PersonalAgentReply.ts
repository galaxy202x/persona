import type { EditorRevision } from './EditorRevision';
import type { PersonalAgentSession } from './PersonalAgents';

type ReplyOutcome = 'done' | 'failed' | 'unknown';

/** The agents outbox deduplicates the payload by clientId. Each explicit
 * dispatch gets a separate local receipt, including retries after review. */
export class PersonalAgentReply {
  readonly operation: string;
  readonly clientId: string;
  readonly path: string;
  private readonly revision: number;
  private readonly session: string;
  private readonly account: string;
  private readonly manager: string;

  constructor(editor: EditorRevision, session: PersonalAgentSession, path: string, manager: string, uuid: () => string) {
    if (!editor.identity()) editor.edit(uuid());
    this.clientId = editor.identity();
    this.revision = editor.capture();
    this.operation = uuid();
    this.path = path;
    this.session = session.id;
    this.account = session.accountId || '';
    this.manager = manager;
  }

  targets(session: PersonalAgentSession | undefined): boolean {
    return !!session && session.id === this.session && (session.accountId || '') === this.account;
  }

  consume(editor: EditorRevision): boolean {
    return editor.identity() === this.clientId && editor.consume(this.revision);
  }

  outcome(response: Record<string, Object>, requireOutbox: boolean): ReplyOutcome {
    const entry = response['outbox'] as Record<string, Object> | undefined;
    if (!entry || typeof entry !== 'object' || Array.isArray(entry)) {
      return !requireOutbox && response['ok'] === true ? 'done' : 'unknown';
    }
    const id = entry['clientId'], session = entry['sessionId'];
    if (typeof id !== 'string' || id.toLowerCase() !== this.clientId.toLowerCase()) return 'unknown';
    if (typeof session !== 'string' || session !== this.session) return 'unknown';
    if (entry['status'] === 'failed') return 'failed';
    // A deleted outbox row also denotes a previous successful delivery.
    return entry['status'] === 'sent' || entry['status'] === 'deleted' ? 'done' : 'unknown';
  }

  matchesReceipt(id: string, path: string, method: string, manager: string): boolean {
    return id === this.operation && path === this.path && method === 'POST' && (!manager || manager === this.manager);
  }
}
