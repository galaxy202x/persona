import type { ResourceRow } from './Wire';
import type { TodoDirectionNode, TodoWorkspaceItem } from './TodoWorkspace';

// Projection-local only. A new list, filter, or session change gets a new index.
export class TodoStatusIndex {
  private readonly items: TodoWorkspaceItem[];
  private readonly manager: string;
  private readonly resolve: (item: TodoWorkspaceItem) => string;
  private readonly states: Map<TodoWorkspaceItem, string> = new Map();
  private readonly children: Map<string, string> = new Map();
  private readonly allManagers: Map<string, string> = new Map();
  private indexed: boolean = false;

  constructor(items: TodoWorkspaceItem[], manager: string, resolve: (item: TodoWorkspaceItem) => string) {
    this.items = items;
    this.manager = manager;
    this.resolve = resolve;
  }

  own(item: TodoWorkspaceItem): string {
    const cached = this.states.get(item);
    if (cached !== undefined) return cached;
    const status = this.resolve(item);
    this.states.set(item, status);
    return status;
  }

  state(item: TodoWorkspaceItem): string {
    const own = this.own(item);
    if (own !== 'not_started' || item.isDone()) return own;
    return this.subtasks(item.id, item.manager || this.manager) || own;
  }

  private indexChildren(): void {
    this.indexed = true;
    for (const item of this.items) {
      const id = item.id.trim(), parent = item.partOf.trim();
      if (!id || !parent || id === parent || id.startsWith('todo_od_') || item.isDone()) continue;
      const working = this.own(item) === 'working';
      if (!working && !item.wait && item.hubView?.section !== 'waiting') continue;
      const status = working ? 'working' : 'waiting';
      const key = JSON.stringify([item.manager.trim(), parent]);
      if (working || !this.children.has(key)) this.children.set(key, status);
      if (working || !this.allManagers.has(parent)) this.allManagers.set(parent, status);
    }
  }

  subtasks(parentId: string, manager: string): string {
    const parent = parentId.trim(), scope = manager.trim();
    if (!parent) return '';
    if (!this.indexed) this.indexChildren();
    if (!scope) return this.allManagers.get(parent) || '';
    const exact = this.children.get(JSON.stringify([scope, parent]));
    const unscoped = this.children.get(JSON.stringify(['', parent]));
    return exact === 'working' || unscoped === 'working' ? 'working' : exact || unscoped || '';
  }
}

function relationKeys(todo: TodoWorkspaceItem): string[] {
  const done = todo.isDone();
  if (!done && todo.kind === 'concern') return [];
  const keys: string[] = [];
  if (todo.planId) keys.push('plan:' + todo.planId);
  const pr = todo.prUrl.trim().replace(/[#?].*$/, '').replace(/\/+$/, '').toLowerCase();
  if (pr) keys.push('pr:' + pr);
  const title = todo.title;
  const issue = title.match(/#([0-9]{2,7})\b/);
  if (issue) keys.push('issue:' + issue[1]);
  const normalized = title.toLowerCase().replace(/[\s\p{P}\p{S}]+/gu, '');
  if (normalized.length >= 6) keys.push('title:' + normalized);
  return keys.map((key: string) => JSON.stringify([todo.manager, done, key]));
}

// Each relation key is expanded once per connected component, even for a
// large plan where hundreds of tasks share a title, issue or pull request.
export class TodoRelationIndex {
  private readonly keys: Map<TodoWorkspaceItem, string[]> = new Map();
  private readonly rows: Map<string, TodoWorkspaceItem[]> = new Map();

  constructor(items: TodoWorkspaceItem[]) {
    for (const row of items) {
      const keys = relationKeys(row);
      this.keys.set(row, keys);
      for (const key of keys) {
        const bucket = this.rows.get(key);
        if (bucket) bucket.push(row);
        else this.rows.set(key, [row]);
      }
    }
  }

  members(first: TodoWorkspaceItem): TodoWorkspaceItem[] {
    const queue: TodoWorkspaceItem[] = [first];
    const ids = new Set<string>([first.id]);
    const expanded = new Set<string>();
    for (let next = 0; next < queue.length; next++) {
      const current = queue[next];
      const keys = this.keys.get(current) || relationKeys(current);
      for (const key of keys) {
        if (expanded.has(key)) continue;
        expanded.add(key);
        const bucket = this.rows.get(key);
        if (!bucket) continue;
        for (const row of bucket) {
          if (ids.has(row.id)) continue;
          ids.add(row.id);
          queue.push(row);
        }
      }
    }
    return queue;
  }

  // Supersession considers the complete list, including replacements outside
  // the search result. Display grouping only considers visible rows.
  static superseded(items: TodoWorkspaceItem[]): Set<TodoWorkspaceItem> {
    const result = new Set<TodoWorkspaceItem>();
    if (!items.some((item: TodoWorkspaceItem) => !!item.startError && item.isDone())) return result;
    const index = new TodoRelationIndex(items.filter((item: TodoWorkspaceItem) => item.isDone()));
    const seen = new Set<TodoWorkspaceItem>();
    for (const item of items) {
      if (!item.startError || !item.isDone() || seen.has(item)) continue;
      const members = index.members(item);
      const replaced = members.some((row: TodoWorkspaceItem) => !row.startError);
      for (const row of members) {
        seen.add(row);
        if (replaced && row.startError) result.add(row);
      }
    }
    return result;
  }
}

function namedRows(rows: ResourceRow[]): Map<string, ResourceRow> {
  const byId = new Map<string, ResourceRow>();
  for (const row of rows) {
    const id = row.id;
    if (!byId.has(id)) byId.set(id, row);
  }
  return byId;
}

// A filtered projection and its group titles share the same metadata snapshot.
// Preserve the old first-match semantics for duplicate directory IDs.
export class TodoDirectoryIndex {
  readonly projects: Map<string, ResourceRow>;
  readonly machines: Map<string, ResourceRow>;
  readonly conversations: Map<string, ResourceRow>;
  readonly directions: Map<string, TodoDirectionNode> = new Map();

  constructor(projects: ResourceRow[], machines: ResourceRow[], conversations: ResourceRow[], directions: TodoDirectionNode[]) {
    this.projects = namedRows(projects);
    this.machines = namedRows(machines);
    this.conversations = namedRows(conversations);
    for (const direction of directions) {
      const id = direction.id;
      if (!this.directions.has(id)) this.directions.set(id, direction);
    }
  }
}
