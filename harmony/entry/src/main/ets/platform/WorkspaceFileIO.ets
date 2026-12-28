import { fileIo } from '@kit.CoreFileKit';

const WORKSPACE_IO_BLOCK: number = 256 * 1024;
const MAX_BACKUP_BYTES: number = 32 * 1024 * 1024;

function checkTransfer(current: () => boolean): void {
  if (!current()) throw new Error('request_updated');
}

// Provider exceptions can contain a path or an opaque native message. Only expose the
// localized operation to the view. Keep cancellation and our own size limit distinct.
function transferFailure(error: Error, operation: string): Error {
  if (error?.message === 'request_updated' || error?.message === 'transfer_limit') return error;
  return new Error(operation);
}

async function closeSafely(fd: number, primaryError: Error | undefined, tag: string): Promise<void> {
  if (!primaryError) {
    await fileIo.close(fd);
    return;
  }
  try {
    await fileIo.close(fd);
  } catch (closeError) {
    const msg = closeError instanceof Error ? closeError.message : 'failed';
    console.warn('cleanup:' + tag, msg);
  }
}

// Positive short transfers are valid for document providers. Bound both the buffer
// size and the number of provider calls if the provider makes only tiny progress.
class TransferProgress {
  offset: number = 0;
  private calls: number = 0;
  private block: number = WORKSPACE_IO_BLOCK;
  private readonly size: number;
  private readonly failure: string;

  constructor(size: number, failure: string) {
    this.size = size;
    this.failure = failure;
  }

  next(): number {
    if (++this.calls > 2048 + Math.ceil(this.size / 1024)) throw new Error(this.failure);
    return Math.min(this.size - this.offset, this.block);
  }

  advance(actual: number, requested: number): void {
    if (!Number.isSafeInteger(actual) || actual <= 0 || actual > requested) throw new Error(this.failure);
    this.offset += actual;
    this.block = Math.min(WORKSPACE_IO_BLOCK, actual * 2);
  }
}

/** The picker owns the public URI. Only private preview copies are ever unlinked. */
export class WorkspaceFileIO {
  private static readonly writes: Map<string, Promise<void>> = new Map();
  private static readonly staging: Set<string> = new Set();
  private static readonly previews: WeakMap<Object, string> = new WeakMap();

  static async read(uri: string, limit: number, current: () => boolean): Promise<ArrayBuffer> {
    checkTransfer(current);
    let primaryError: Error | undefined = undefined;
    try {
      const file = await fileIo.open(uri, fileIo.OpenMode.READ_ONLY);
      try {
        checkTransfer(current);
        const size = (await fileIo.stat(file.fd)).size;
        checkTransfer(current);
        if (!Number.isSafeInteger(size) || size <= 0 || size > limit) throw new Error('transfer_limit');
        const result = new ArrayBuffer(size);
        const progress = new TransferProgress(size, 'file_read_failed');
        while (progress.offset < size) {
          const offset = progress.offset, block = new ArrayBuffer(progress.next());
          const count = await fileIo.read(file.fd, block);
          checkTransfer(current);
          progress.advance(count, block.byteLength);
          new Uint8Array(result, offset, count).set(new Uint8Array(block, 0, count));
        }
        if ((await fileIo.stat(file.fd)).size !== size) throw new Error('file_read_failed');
        checkTransfer(current);
        return result;
      } catch (error) {
        primaryError = error as Error;
        throw primaryError;
      } finally {
        await closeSafely(file.fd, primaryError, 'workspace_read_close');
      }
    } catch (error) {
      throw transferFailure(primaryError || error as Error, 'file_read_failed');
    }
  }

  private static async readBackup(uri: string, size: number, current: () => boolean): Promise<ArrayBuffer> {
    const file = await fileIo.open(uri, fileIo.OpenMode.READ_ONLY);
    let primaryError: Error | undefined = undefined;
    try {
      checkTransfer(current);
      const snapshot = new ArrayBuffer(size);
      const progress = new TransferProgress(size, 'file_write_failed');
      while (progress.offset < size) {
        const offset = progress.offset, block = new ArrayBuffer(progress.next());
        const count = await fileIo.read(file.fd, block);
        checkTransfer(current);
        progress.advance(count, block.byteLength);
        new Uint8Array(snapshot, offset, count).set(new Uint8Array(block, 0, count));
      }
      checkTransfer(current);
      return snapshot;
    } catch (error) {
      primaryError = error as Error;
      throw primaryError;
    } finally {
      await closeSafely(file.fd, primaryError, 'workspace_backup_close');
    }
  }

  private static async restoreBackup(uri: string, backup: ArrayBuffer): Promise<void> {
    try {
      const output = await fileIo.open(uri, fileIo.OpenMode.READ_WRITE);
      let restoreError: Error | undefined = undefined;
      try {
        const progress = new TransferProgress(backup.byteLength, 'file_write_failed');
        while (progress.offset < backup.byteLength) {
          const size = progress.next();
          const block = backup.slice(progress.offset, progress.offset + size);
          const count = await fileIo.write(output.fd, block);
          progress.advance(count, size);
        }
        await fileIo.truncate(output.fd, backup.byteLength);
      } catch (error) {
        restoreError = error as Error;
        throw restoreError;
      } finally {
        await closeSafely(output.fd, restoreError, 'workspace_restore_close');
      }
    } catch (error) {
      const msg = error instanceof Error ? error.message : 'failed';
      console.warn('cleanup:workspace_restore_backup', msg);
    }
  }

  // Do not let cleanup from an old save race a new save to the same provider URI.
  static async write(uri: string, data: ArrayBuffer, current: () => boolean): Promise<void> {
    checkTransfer(current);
    const previous = WorkspaceFileIO.writes.get(uri) || Promise.resolve();
    const write = previous.then((): Promise<void> => WorkspaceFileIO.writeBlocks(uri, data, false, current));
    // Later operations wait for closure, while this caller receives the original failure.
    const closed = write.then((): void => {}, (): void => {});
    WorkspaceFileIO.writes.set(uri, closed);
    try { await write; }
    finally { if (WorkspaceFileIO.writes.get(uri) === closed) WorkspaceFileIO.writes.delete(uri); }
  }

  private static async writeBlocks(uri: string, data: ArrayBuffer, preview: boolean, current: () => boolean): Promise<void> {
    checkTransfer(current);
    const mode = preview ? fileIo.OpenMode.CREATE | fileIo.OpenMode.WRITE_ONLY | fileIo.OpenMode.TRUNC : fileIo.OpenMode.READ_WRITE;
    let primaryError: Error | undefined = undefined;
    let backup: ArrayBuffer | undefined = undefined;
    let needsRestore = false;
    try {
      let output = await fileIo.open(uri, mode);
      let outputOpen = true;
      let started = false;
      let priorSize = 0;
      try {
        checkTransfer(current);
        if (!preview) {
          // Inspect pre-existing contents before mutating so cancellation never wipes an existing file.
          priorSize = (await fileIo.stat(output.fd)).size;
          checkTransfer(current);
          if (!Number.isSafeInteger(priorSize) || priorSize < 0) {
            throw new Error('file_write_failed');
          }
          if (priorSize > MAX_BACKUP_BYTES) {
            throw new Error('transfer_limit');
          }
          if (priorSize > 0) {
            outputOpen = false;
            await closeSafely(output.fd, undefined, 'workspace_write_reopen_close');
            backup = await WorkspaceFileIO.readBackup(uri, priorSize, current);
            checkTransfer(current);
            output = await fileIo.open(uri, mode);
            outputOpen = true;
            checkTransfer(current);
          }
        }
        const progress = new TransferProgress(data.byteLength, 'file_write_failed');
        while (progress.offset < data.byteLength) {
          const size = progress.next();
          const block = data.slice(progress.offset, progress.offset + size);
          started = true;
          const count = await fileIo.write(output.fd, block);
          checkTransfer(current);
          progress.advance(count, size);
        }
        if (!preview) {
          checkTransfer(current);
          // Trim any trailing suffix only after every new byte has been written and ownership verified.
          started = true;
          await fileIo.truncate(output.fd, data.byteLength);
          checkTransfer(current);
        }
      } catch (error) {
        primaryError = error as Error;
        if (!preview && started) {
          if (backup) {
            needsRestore = true;
          } else if (priorSize === 0 && outputOpen) {
            try {
              await fileIo.truncate(output.fd, 0);
            } catch (truncError) {
              const msg = truncError instanceof Error ? truncError.message : 'failed';
              console.warn('cleanup:workspace_write_truncate', msg);
            }
          }
        }
        throw primaryError;
      } finally {
        if (outputOpen) await closeSafely(output.fd, primaryError, 'workspace_write_close');
        if (needsRestore && backup) {
          await WorkspaceFileIO.restoreBackup(uri, backup);
        }
      }
    } catch (error) {
      throw transferFailure(primaryError || error as Error, preview ? 'preview_unavailable' : 'file_write_failed');
    }
  }

  private static async preparePreviewFolder(directory: string, current: () => boolean): Promise<void> {
    try {
      try { await fileIo.stat(directory); }
      catch (_) {
        checkTransfer(current);
        await fileIo.mkdir(directory, true);
      }
      checkTransfer(current);
      const names = await fileIo.listFile(directory);
      const keep = names.filter((name: string) => /^[A-Za-z0-9_-]{16,80}(?:\.[A-Za-z0-9]{1,12})?$/.test(name));
      for (let i = 0; i < keep.length - 7; i++) {
        checkTransfer(current);
        const path = directory + '/' + keep[i];
        if (!WorkspaceFileIO.staging.has(path)) await fileIo.unlink(path);
      }
    } catch (error) {
      throw transferFailure(error as Error, 'preview_unavailable');
    }
  }

  static async preview(context: Object, directory: string, path: string, data: ArrayBuffer, current: () => boolean,
    supported: () => Promise<boolean>, open: () => Promise<void>, close: () => Promise<void>): Promise<void> {
    checkTransfer(current);
    await WorkspaceFileIO.preparePreviewFolder(directory, current);
    checkTransfer(current);
    WorkspaceFileIO.staging.add(path);
    let primaryError: Error | undefined = undefined;
    try {
      let keep = false;
      try {
        await WorkspaceFileIO.writeBlocks(path, data, true, current);
        checkTransfer(current);
        if (!await supported()) throw new Error('preview_unavailable');
        checkTransfer(current);
        WorkspaceFileIO.previews.set(context, path);
        await open();
        keep = current();
        // Closing the native preview acts on the context, not the filename.
        if (!keep && WorkspaceFileIO.previews.get(context) === path) {
          try {
            await close();
          } catch (closeErr) {
            primaryError = closeErr as Error;
          }
        }
      } catch (error) {
        primaryError = error as Error;
        throw primaryError;
      } finally {
        if (WorkspaceFileIO.previews.get(context) === path) WorkspaceFileIO.previews.delete(context);
        WorkspaceFileIO.staging.delete(path);
        if (!keep) {
          if (primaryError) {
            try {
              await fileIo.unlink(path);
            } catch (unlinkErr) {
              const msg = unlinkErr instanceof Error ? unlinkErr.message : 'failed';
              console.warn('cleanup:workspace_preview_unlink', msg);
            }
          } else {
            await fileIo.unlink(path);
          }
        }
      }
      if (primaryError) throw primaryError;
    } catch (error) {
      throw transferFailure(primaryError || error as Error, 'preview_unavailable');
    }
  }
}
