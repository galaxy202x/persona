/**
 * One clock per independently editable value. Capture a revision before an async
 * operation and consume only that revision on success, even after an A→B→A edit.
 * Owner and resource checks belong to the caller.
 */
export class EditorRevision {
  private version: number = 0;
  private modified: boolean = false;
  private stamp: string = '';

  identity(): string { return this.stamp; }
  capture(): number { return this.version; }
  current(ticket: number): boolean { return ticket === this.version; }
  edited(): boolean { return this.modified; }

  edit(stamp: string = ''): void {
    this.stamp = stamp;
    this.modified = true;
    this.version++;
  }

  reset(stamp: string = ''): void {
    this.stamp = stamp;
    this.modified = false;
    this.version++;
  }

  consume(ticket: number): boolean {
    if (!this.current(ticket)) return false;
    this.reset();
    return true;
  }
}

/**
 * Views of the same record share a write queue. Capture data and storage scope
 * before enqueueing. The caller still checks the storage epoch at commit time.
 */
export class EditorWrites {
  private static tails: Map<string, Promise<void>> = new Map();

  static wait(scope: string, key: string): Promise<void> {
    return EditorWrites.tails.get(JSON.stringify([scope, key])) || Promise.resolve();
  }

  /** Reapply only the captured fields if a writer in another process moved the record. */
  static patch(scope: string, key: string, valid: () => boolean, read: () => Promise<string>,
    compareAndWrite: ((expected: string, value: string) => Promise<void>) | undefined,
    change: (saved: string) => string | undefined): Promise<void> {
    return EditorWrites.run(scope, key, async (): Promise<void> => {
      if (!compareAndWrite) throw new Error('storage_unavailable');
      for (let attempt = 0; attempt < 3; attempt++) {
        if (!valid()) throw new Error('request_updated');
        const saved = await read();
        if (!valid()) throw new Error('request_updated');
        const next = change(saved);
        if (next === undefined || next === saved) return;
        try {
          await compareAndWrite(saved, next);
          return;
        } catch (failure) {
          if ((failure as Error).message !== 'request_updated' || !valid() || attempt === 2) throw failure as Error;
        }
      }
    });
  }

  private static async run(scope: string, key: string, commit: () => Promise<void>): Promise<void> {
    const address = JSON.stringify([scope, key]);
    const write = EditorWrites.wait(scope, key).then(commit);
    // Only the queue advances after a failure. The writer receives the original rejection.
    const tail: Promise<void> = write.then((): void => undefined, (): void => undefined);
    EditorWrites.tails.set(address, tail);
    try {
      await write;
    } finally {
      if (EditorWrites.tails.get(address) === tail) EditorWrites.tails.delete(address);
    }
  }
}
