// Lightweight chat-worker helpers shared by ChatView (first screen) and the lazy right-hand workspace
// (lib/workspace.ts, views/WorkspaceTabs.tsx) so opening ChatView never pulls the workspace/sidepanel graph
// onto the first screen (#38730).
import type { AgentPhase } from "./agent-view-wire";
import { stateOf } from "./format";
import { taskChatAgents } from "./handoff";
import { todoBelongsToConversation, type ConversationMembership } from "./task-cards";
import type { State } from "./store";
import { isCancelled, isClosedForHistory, type Todo } from "./todos";

/** The Agent a Persona chat's workspace follows (D12): its session once known, and the to-do it works on, if any. */
export interface WorkspaceSubject {
  mid?: string;
  sid?: string;
  todo?: string;
  manager?: string;
}

/** One of a Persona chat's Agents: an Agent working on one of its to-dos. */
export interface ChatAgent {
  key: string;
  todo: Todo;
  mid: string;
  sid: string;
  label: string;
  cwd?: string;
  state?: AgentPhase;
  /** The backing to-do's terminal state, known even when its archived session is absent from `sessions`.
   *  Undefined while the task is open. */
  closed?: ChatAgentClosed;
}

/** How a chat Agent's to-do ended: a finished task is history, a cancelled one stays out of the picker. */
export type ChatAgentClosed = "done" | "cancelled";

/** Finished tasks the picker keeps before the older history is truncated (#40267). The currently shown Agent is
 *  always retained, even past this cap. */
export const RECENT_DONE_AGENT_LIMIT = 5;

const CHAT_AGENT_RANK: Partial<Record<AgentPhase, number>> = { needs_you: 0, working: 1 };

/** The terminal state of a chat Agent's to-do, using the same closed/cancelled predicates as the task history
 *  (lib/todos.ts) so the picker never invents its own status. */
export function chatTodoClosed(todo: Todo): ChatAgentClosed | undefined {
  if (isCancelled(todo)) return "cancelled";
  return isClosedForHistory(todo) ? "done" : undefined;
}

/** A Persona chat's to-dos: the ones it opened, supervises, or owns as a direction, of its manager
 *  (`fallbackManager` stands for a to-do that names none). The membership predicate is the exact same one as the
 *  chat's Tasks panel (views/chat/ConversationTasksPanel.tsx conversationTasks → `todoBelongsToConversation`,
 *  #1617/#40157), kept here so neither ChatView nor the side panel loads that panel's chunk; a test holds the two equal. */
export function chatTasks<T extends ConversationMembership & { manager?: string }>(
  todos: readonly T[], sid: string, manager: string, fallbackManager: string,
): T[] {
  return todos.filter((todo) => (todo.manager ?? fallbackManager) === manager && todoBelongsToConversation(todo, sid));
}

/** A Persona chat's Agents, the most pressing first: open tasks before closed ones, waiting for you then working,
 *  then the rest, newest first within each group. */
export function chatAgents(todos: readonly Todo[], sessions: State["sessions"]): ChatAgent[] {
  const list = todos.flatMap((todo) => {
    const agents = taskChatAgents(todo);
    const closed = chatTodoClosed(todo);
    return agents.map((a): ChatAgent => {
      const session = (sessions[a.machine_id] ?? []).find((x) => x.session_id === a.session_id);
      const own = session?.title || a.title || a.agent || "";
      return {
        key: `${a.machine_id}/${a.session_id}`, todo, mid: a.machine_id, sid: a.session_id, cwd: session?.cwd?.trim() || a.cwd?.trim(),
        label: agents.length > 1 && own ? `${todo.title} · ${own}` : todo.title, state: session ? stateOf(session) : undefined, closed,
      };
    });
  });
  return list.sort((a, b) => {
    const aClosed = a.closed ? 1 : 0;
    const bClosed = b.closed ? 1 : 0;
    if (aClosed !== bClosed) return aClosed - bClosed;
    if (!a.closed) {
      const rank = (CHAT_AGENT_RANK[a.state!] ?? 2) - (CHAT_AGENT_RANK[b.state!] ?? 2);
      if (rank) return rank;
    } else if (a.closed !== b.closed) {
      // among closed history, a finished task is a better default than a cancelled one
      return a.closed === "done" ? -1 : 1;
    }
    return Date.parse(b.todo.updated_at) - Date.parse(a.todo.updated_at);
  });
}

/** One row of the SubjectPicker menu: the Agent plus whether a separator heads the finished-history section. */
export type PickerChatRow = { agent: ChatAgent; historyStart: boolean };

/** The SubjectPicker's ordered rows: the open Workers first, then the capped finished history. Cancelled Agents are
 *  dropped unless they are the explicitly shown subject (so an opened cancelled panel keeps its title and check);
 *  the shown finished Agent is kept even when it falls outside the recent cap. `historyStart` marks the first
 *  finished row so the view can draw a divider without adding a separate menu item. */
export function pickerChatAgents(agents: readonly ChatAgent[], shownKey?: string): { active: ChatAgent[]; history: ChatAgent[]; rows: PickerChatRow[] } {
  const active: ChatAgent[] = [];
  const done: ChatAgent[] = [];
  for (const a of agents) {
    if (a.closed === "cancelled") continue;
    if (a.closed === "done") done.push(a);
    else active.push(a);
  }
  // chatAgents already orders closed tasks newest first; slice before adding the pinned shown one.
  const history = done.slice(0, RECENT_DONE_AGENT_LIMIT);
  const kept = new Set(history.map((a) => a.key));
  if (shownKey) {
    const shown = agents.find((a) => a.key === shownKey);
    if (shown && !kept.has(shown.key)) {
      if (shown.closed === "done" || shown.closed === "cancelled") history.push(shown);
    }
  }
  const rows: PickerChatRow[] = [
    ...active.map((agent) => ({ agent, historyStart: false })),
    ...history.map((agent, i) => ({ agent, historyStart: i === 0 && active.length > 0 })),
  ];
  return { active, history, rows };
}

type SubjectReader = (page: { mid: string; sid: string; persona?: true }) => WorkspaceSubject | undefined;
let readSubject: SubjectReader | undefined;

/** Registered by lib/workspace.ts once loaded; before that, no workspace subject exists in memory. */
export function registerWorkspaceSubjectReader(reader: SubjectReader) {
  readSubject = reader;
}

/** The Agent currently followed by `page`'s workspace, without loading lib/workspace.ts onto the first screen. */
export function workspaceSubjectOf(page: { mid: string; sid: string; persona?: true }): WorkspaceSubject | undefined {
  return readSubject?.(page);
}
