// Hub wire keys are scoped to a socket, not to an ArkUI surface. A second viewer
// replaces the same fs_watch set, and a single terminal_unsubscribe ends every viewer.
interface FileInterest {
  paths: string[];
  git: boolean;
}

export interface TerminalSubscriptionSnapshot {
  epoch: string;
  seq: number;
  cols: number;
  rows: number;
  cursorColumn: number;
  cursorRow: number;
  savedCursorColumn: number;
  savedCursorRow: number;
  escape: number;
  csi: string;
  oscEscape: boolean;
  pending: Uint8Array;
  grid: string[][];
  text: string;
  fitted: boolean;
}

export class WorkspaceSubscriptions {
  private static readonly connections: WeakMap<Object, WorkspaceSubscriptions> = new WeakMap();
  private readonly files: Map<string, Map<Object, FileInterest>> = new Map();
  private readonly terminals: Map<string, Set<Object>> = new Map();
  private readonly control: Map<string, Object> = new Map();
  private readonly snapshots: Map<string, TerminalSubscriptionSnapshot> = new Map();

  static forSocket(socket: Object): WorkspaceSubscriptions {
    const existing = WorkspaceSubscriptions.connections.get(socket);
    if (existing) return existing;
    const created = new WorkspaceSubscriptions();
    WorkspaceSubscriptions.connections.set(socket, created);
    return created;
  }

  watch(view: Object, machine: string, cwd: string, paths: string[], git: boolean): FileInterest | undefined {
    const key = JSON.stringify([machine, cwd]);
    const viewers = this.files.get(key) || new Map<Object, FileInterest>();
    const before = this.combined(viewers);
    if (paths.length || git) viewers.set(view, { paths: paths, git: git });
    else viewers.delete(view);
    if (viewers.size) this.files.set(key, viewers);
    else this.files.delete(key);
    const after = this.combined(viewers);
    return before.git === after.git && before.paths.length === after.paths.length &&
      before.paths.every((path: string): boolean => after.paths.includes(path)) ? undefined : after;
  }

  private combined(viewers: Map<Object, FileInterest>): FileInterest {
    const paths = new Set<string>();
    let git = false;
    for (const interest of viewers.values()) {
      for (const path of interest.paths) paths.add(path);
      git = git || interest.git;
    }
    return { paths: Array.from(paths), git: git };
  }

  canControl(view: Object, machine: string, session: string): boolean {
    const driver = this.control.get(JSON.stringify([machine, session]));
    return !driver || driver === view;
  }

  hasController(machine: string, session: string): boolean {
    return this.control.has(JSON.stringify([machine, session]));
  }

  clearControl(view: Object, machine: string, session: string): void {
    const key = JSON.stringify([machine, session]);
    if (this.control.get(key) === view) this.control.delete(key);
  }

  publishTerminal(view: Object, machine: string, session: string, snapshot: TerminalSubscriptionSnapshot): void {
    const key = JSON.stringify([machine, session]);
    const viewers = this.terminals.get(key);
    if (!viewers || !viewers.has(view)) return;
    this.snapshots.set(key, {
      epoch: snapshot.epoch,
      seq: snapshot.seq,
      cols: snapshot.cols,
      rows: snapshot.rows,
      cursorColumn: snapshot.cursorColumn,
      cursorRow: snapshot.cursorRow,
      savedCursorColumn: snapshot.savedCursorColumn,
      savedCursorRow: snapshot.savedCursorRow,
      escape: snapshot.escape,
      csi: snapshot.csi,
      oscEscape: snapshot.oscEscape,
      pending: snapshot.pending.slice(),
      grid: snapshot.grid.map((row: string[]): string[] => row.slice()),
      text: snapshot.text,
      fitted: snapshot.fitted
    });
  }

  terminalSnapshot(machine: string, session: string): TerminalSubscriptionSnapshot | undefined {
    const snap = this.snapshots.get(JSON.stringify([machine, session]));
    if (!snap) return undefined;
    return {
      epoch: snap.epoch,
      seq: snap.seq,
      cols: snap.cols,
      rows: snap.rows,
      cursorColumn: snap.cursorColumn,
      cursorRow: snap.cursorRow,
      savedCursorColumn: snap.savedCursorColumn,
      savedCursorRow: snap.savedCursorRow,
      escape: snap.escape,
      csi: snap.csi,
      oscEscape: snap.oscEscape,
      pending: snap.pending.slice(),
      grid: snap.grid.map((row: string[]): string[] => row.slice()),
      text: snap.text,
      fitted: snap.fitted
    };
  }

  joinTerminal(view: Object, machine: string, session: string, drive: boolean): boolean {
    const key = JSON.stringify([machine, session]);
    const viewers = this.terminals.get(key) || new Set<Object>();
    viewers.add(view);
    this.terminals.set(key, viewers);
    // The Hub treats a subscribe without control from this socket as an explicit hand-back.
    if (!this.canControl(view, machine, session)) return false;
    if (drive) this.control.set(key, view);
    else this.control.delete(key);
    return true;
  }

  leaveTerminal(view: Object, machine: string, session: string): string {
    const key = JSON.stringify([machine, session]);
    const viewers = this.terminals.get(key);
    if (!viewers || !viewers.delete(view)) return '';
    const driving = this.control.get(key) === view;
    if (driving) this.control.delete(key);
    if (viewers.size) return driving ? 'terminal_subscribe' : '';
    this.terminals.delete(key);
    this.snapshots.delete(key);
    return 'terminal_unsubscribe';
  }
}
