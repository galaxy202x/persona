import { closeSync, openSync, readFileSync, readlinkSync, statSync } from "node:fs";
import { uptime } from "node:os";

// Antigravity keeps a conversation's status in its database, and nobody corrects it when the process that worked on it
// is killed. Persona knows the owner of the turns it drives (STALE_WORKING); of a subagent's or a terminal's conversation
// it knows none. What tells there is time: whoever wrote to the conversation last was there then, so it is gone when every
// agy that lives now, and does not say that it is at another one, started later. An open database tells nothing: agy
// closes it while a command runs.

/** How far the times of files and of processes may be apart: nearer than that, nobody can tell which came first. */
const CLOCKS_MS = 5000;
/** A command's process starts within this time of its step. */
const START_MS = 10_000;

/** When the host started, by the earliest clock it was read with: a clock set forward must not make what runs look newer. */
let hostStart = Infinity;
const hostStarted = () => hostStart = Math.min(hostStart, Number(/^btime (\d+)/m.exec(readFileSync("/proc/stat", "utf8"))?.[1]) * 1000);

/** When this computer, or the container the companion runs in, was started; NaN when that cannot be read. */
export function bootedAt(): number {
  if (process.platform !== "linux") return Date.now() - uptime() * 1000;
  try {
    const stat = readFileSync("/proc/1/stat", "utf8");
    return hostStarted() + Number(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[19]) * 10;
  } catch { return NaN; }
}

/** The first process namespace of a Linux host (PROC_PID_INIT_INO): whoever is in it sees every process, a container's too. */
const HOST_PIDS = "pid:[4026531836]";

/** File systems on a disk that one computer has alone. Lustre and others that are shared have disk numbers too. */
const LOCAL_DISK = /^(ext[234]|xfs|btrfs|zfs|f2fs|bcachefs|jfs|ntfs3|fuseblk|vfat|exfat)$/;

/** What onOwnDisk asks the system. */
interface Disks {
  platform: NodeJS.Platform;
  /** the number of the disk that a path is on, its links followed */
  disk(path: string): number;
  /** /proc/self/mountinfo, the number there of what a path is on, its links followed, and this process's namespace */
  mounts(): string;
  mount(path: string): string | undefined;
  pids(): string;
}
const disks: Disks = {
  platform: process.platform, disk: path => statSync(path).dev,
  mounts: () => readFileSync("/proc/self/mountinfo", "utf8"), pids: () => readlinkSync("/proc/self/ns/pid"),
  mount: path => {
    const fd = openSync(path, "r");
    try { return /^mnt_id:\s*(\d+)/m.exec(readFileSync(`/proc/self/fdinfo/${fd}`, "utf8"))?.[1]; } finally { closeSync(fd); }
  },
};

/**
 * Whether all paths are on this system's own disk. Another computer or container that shares Antigravity's data has an agy
 * that nobody here sees, and its conversations would look dead. In a container only its own file system is its own, and not
 * what is mounted into it. Of a Mac it is the disk with the homes. What cannot be told counts as shared. That a folder of
 * this disk is lent to a container or over the network does not show here.
 */
export function onOwnDisk(paths: string[], { platform, disk, mounts, mount, pids }: Disks = disks): boolean {
  try {
    if (platform === "darwin") return paths.every(path => disk(path) === disk("/private/var"));
    if (platform !== "linux") return false;
    const host = pids() === HOST_PIDS;
    const table = mounts().split("\n").map(line => line.split(" "));
    return paths.every(path => {
      const id = mount(path), fields = table.find(line => line[0] === id)!; // its fields: proc_pid_mountinfo(5)
      return host ? LOCAL_DISK.test(fields[fields.indexOf("-") + 1]!) : fields[4] === "/";
    });
  } catch { return false; }
}

interface Started { pid: number; at: number }

/** What runs of Antigravity, as Persona's node program reads it (server/internal/node/agentexec/agy/agyprocs). */
export interface Processes {
  /** the agy that runs longest, whoever runs it; null: none runs */
  oldest_agy: Started | null;
  /** the same without those that hold a conversation's presence lock, which say what they are at; absent: not known */
  oldest_unplaced?: Started | null;
  /** when the commands started that Antigravity left running, by conversation; null where that cannot be told; "": of whatever does not say whose it is */
  commands: Record<string, number[]> | null;
}

type ExecFile = (file: string, args: string[], options: object, done: (err: Error | null, stdout: string) => void) => unknown;

/**
 * What runs of Antigravity; undefined when that cannot be told. Each call starts a program, so it is asked only when a
 * conversation may have died at work.
 */
export async function agyProcesses(node: string, program: string, execFile: ExecFile): Promise<Processes | undefined> {
  try {
    const found = JSON.parse(await new Promise<string>((resolve, reject) => {
      execFile(node, ["node", "agy-processes", program], { windowsHide: true, timeout: 5000, maxBuffer: 1 << 20 }, (err, stdout) => { err ? reject(err) : resolve(stdout); });
    })) as Processes;
    if (process.platform !== "linux") return found; // Linux counts from the host's start
    const host = hostStarted();
    for (const agy of [found.oldest_agy, found.oldest_unplaced]) if (agy) agy.at += host;
    for (const [id, starts] of Object.entries(found.commands ?? {})) found.commands![id] = starts.map(at => at + host);
    return found;
  } catch {
    return undefined;
  }
}

/**
 * ask with one answer for all that wait for it. After a time that it could not tell it is left alone, for twice as long each
 * time and an hour at most: some systems can never tell, and each try starts a program.
 */
export function askSparingly(ask: () => Promise<Processes | undefined>, pauseMs = 60_000): () => Promise<Processes | undefined> {
  let asking: ReturnType<typeof ask> | undefined, pause = 0, until = 0;
  return async () => {
    if (performance.now() < until) return;
    return asking ??= ask().then(found => {
      pause = found ? 0 : Math.min(pause * 2 || pauseMs, 60 * pauseMs);
      until = performance.now() + pause - pauseMs / 2; // whoever asks comes once in pauseMs, and not to the millisecond
      return found;
    }).finally(() => { asking = undefined; });
  };
}

export type CommandLeft = "running" | "ended" | "unknown";

/**
 * What became of the commands that started at tasks, from the starts of what still runs for their conversation: one runs
 * when something runs that started when it did. Each service has one that started nearer to it. Something else may be a
 * part of a command that was left behind, and so may be what started with it and does not say whose it is (hidden).
 */
export function commandLeft(tasks: number[], services: number[], running: number[] | undefined, hidden: number[] = []): CommandLeft {
  if (!running) return "unknown";
  const far = (at: number | undefined, starts: number[]) => Math.min(...starts.map(start => Math.abs(at! - start)));
  const others = [...running];
  let doubt = false; // a service that ended at once leaves what started with it, which may be a command from about then
  for (const service of services) {
    others.sort((a, b) => far(a, [service]) - far(b, [service]));
    if (!(far(others[0], [service]) < Math.min(START_MS, far(others[0], tasks)))) continue;
    const own = others.shift()!; // Linux counts from a boot time in whole seconds: up to a second early
    doubt ||= tasks.some(at => own > at - 1000 && own < at + START_MS / 2);
  }
  const near = (at: number) => tasks.some(start => Math.abs(at - start) < START_MS);
  return others.some(near) ? "running" : doubt || others.length || hidden.some(near) ? "unknown" : "ended";
}

/**
 * What a cut turn left, from the starts of its commands: those it waited for, those of which its record does not say whether
 * it did (unsure), and the services. undefined: nothing that somebody has to know. A turn whose record is cut off may have
 * waited for a command, so one that may still run is said to, as unknown; one that is gone needs no word.
 */
export function cutTurnLeft(waited: number[], unsure: number[], services: number[], running: number[] | undefined, hidden: number[] = []): CommandLeft | undefined {
  const left = waited.length ? commandLeft(waited, services, running, hidden) : undefined;
  if (left && left !== "ended" || !unsure.length) return left;
  return commandLeft(unsure, services.concat(waited), running, hidden) === "ended" ? left : "unknown";
}

/**
 * What the row of a session says whose process ended while it waited for a background command. The manager says it in the
 * reader's language (server/internal/i18n/locales, agy_cut_running and the others, which it finds by these words).
 */
export const cutCommandText: Record<CommandLeft, string> = {
  running: "The session stopped, but its background command is still running. Do not start it again.",
  ended: "The session stopped, and its background command is gone from this computer. It may have work elsewhere (Docker, another computer): check first.",
  unknown: "The session stopped. Its background command may still be running: check before starting it again.",
};

/** A conversation whose status says that it works, and that nobody Persona knows of works on. */
export interface Suspect {
  id: string;
  /** its status is that of a turn that only waits for something it started */
  waits: boolean;
  steps: number;
  writtenAt: number;
  /** a terminal had it once, or that cannot be told: an agy that has another one open now may still be at work on it */
  terminal: boolean;
}

/**
 * The agy whose age decides on suspect. A terminal's agy locks each conversation it opens and leaves the lock's file behind,
 * so one that holds such a lock never worked on a conversation without that file, however long it has been running.
 */
const decides = (found: Processes, { terminal }: Suspect) =>
  terminal || found.oldest_unplaced === undefined ? found.oldest_agy : found.oldest_unplaced;

interface Ports {
  /** none once the companion stops */
  suspects(): Suspect[];
  /** it is dead, as it was seen twice */
  dead(suspect: Suspect): void;
  /** starts a program: not asked more than once a minute */
  processes(): Promise<Processes | undefined>;
  lives(pid: number): boolean;
  log(line: string): void;
}

/**
 * Finds conversations that died at work: every agy that may be at it started after the last write to it, and nothing
 * was written for a minute, in two looks ten seconds apart. What cannot be told stays as it is. Call what it returns when
 * something may be dead: it looks soon, unless a look is on its way.
 */
export function createDeadConversations(ports: Ports, { quietMs = 60_000, betweenMs = 10_000, restMs = 60_000 } = {}) {
  let seen = new Set<string>(), planned = false, found: Processes | undefined, foundAt = 0; // one look at a time, each at least a pause after the last
  const quiet = () => ports.suspects().filter(suspect => suspect.writtenAt < Date.now() - quietMs);
  function plan(ms = betweenMs) {
    if (!planned) setTimeout(look, ms).unref();
    planned = true;
  }
  async function look() {
    const before = seen;
    let next = 0;
    seen = new Set();
    try {
      if (ports.suspects().length) {
        next = restMs;
        // The agy that decides does so until it ends, so nothing is asked meanwhile, but for its number being given out
        // again. Nor is anything at the second look: whatever wrote since the answer is not quiet yet.
        const age = Date.now() - foundAt;
        const known = (suspect: Suspect) => {
          const agy = found && decides(found, suspect);
          return !!agy && age < 10 * restMs && ports.lives(agy.pid);
        };
        if (!(before.size && age < quietMs) && !quiet().every(known)) {
          found = await ports.processes();
          foundAt = Date.now();
        }
        for (const suspect of quiet()) { // as they are now: one may have been taken up, or written to
          const key = JSON.stringify(suspect);
          const agy = found && decides(found, suspect);
          if (agy === undefined || agy && !(suspect.writtenAt + CLOCKS_MS < agy.at)) continue;
          if (before.has(key)) ports.dead(suspect);
          else {
            seen.add(key);
            next = betweenMs;
          }
        }
      }
    } catch (err) {
      ports.log(`persona: agy dead conversations: ${err instanceof Error ? err.message : err}`);
    }
    planned = false;
    if (next) plan(next);
  }
  return () => plan();
}
