import type { HealthSnapshotBacking } from '../platform/NativeHealthSync';
import type { LocalStore } from '../platform/LocalStore';

export class ClientHealthSnapshotStorage implements HealthSnapshotBacking {
  private readonly store: LocalStore;
  private readonly scope: string;
  private readonly epoch: number;
  private readonly current: () => boolean;
  constructor(store: LocalStore, scope: string, current: () => boolean) {
    this.store = store;
    this.scope = scope;
    this.current = current;
    this.epoch = store.revision('health:watch:types:' + scope);
  }
  private ownsKey(key: string): boolean {
    return key === 'health:watch:types:' + this.scope || key === 'health:snapshot:' + this.scope + ':summary' ||
      key.startsWith('health:watch:snapshot:' + this.scope + ':');
  }
  private accepts(key: string): boolean {
    return this.current() && this.store.accepts(key, this.epoch) && this.ownsKey(key);
  }
  async get(key: string): Promise<string> {
    if (!this.accepts(key)) return '';
    const value = await this.store.get(key);
    return this.accepts(key) ? value : '';
  }
  async put(key: string, value: string): Promise<void> {
    if (!this.accepts(key)) throw new Error('scope_retired');
    await this.store.put(key, value, this.epoch);
  }
  async remove(key: string): Promise<void> {
    if (this.accepts(key)) await this.store.remove(key, this.epoch);
  }
  async removeForCleanup(key: string): Promise<void> {
    // Account switching has already made current() false, but this key still names the exact
    // retired scope and epoch. Remove only that old row; never touch the replacement scope.
    if (this.ownsKey(key)) await this.store.remove(key, this.epoch);
  }
  async keysForCleanup(prefix: string): Promise<string[]> {
    // Allow prefix listing for the exact retired scope and epoch after current() turns false.
    if (!this.ownsKey(prefix) || !this.store.accepts(prefix, this.epoch)) return [];
    return await this.store.keys(prefix);
  }
}
