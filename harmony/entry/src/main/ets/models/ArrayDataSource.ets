/**
 * Strongly-typed ArkUI `IDataSource` wrapper backed by a flat array for `LazyForEach`.
 *
 * Uses the ambient global `IDataSource` and `DataChangeListener` declarations from
 * ArkUI (`lazy_for_each.d.ts`) and strictly emits the classic listener API family
 * (`onDataReloaded`, `onDataAdd`, `onDataDelete`, `onDataChange`, `onDataMove`)
 * without mixing `onDatasetChange`, as required by the HarmonyOS SDK contract.
 */
export class ArrayDataSource<T> implements IDataSource {
  private items: T[] = [];
  private keys: string[] = [];
  private hasKeySnapshot: boolean = false;
  private listeners: DataChangeListener[] = [];

  constructor(initialItems: ReadonlyArray<T> = []) {
    this.items = initialItems.slice();
  }

  totalCount(): number {
    return this.items.length;
  }

  getData(index: number): T {
    return this.items[index];
  }

  itemsSnapshot(): T[] {
    return this.items.slice();
  }

  registerDataChangeListener(listener: DataChangeListener): void {
    if (!this.listeners.includes(listener)) {
      this.listeners.push(listener);
    }
  }

  unregisterDataChangeListener(listener: DataChangeListener): void {
    const idx = this.listeners.indexOf(listener);
    if (idx >= 0) {
      this.listeners.splice(idx, 1);
    }
  }

  /**
   * Replace backing items. When length, element references, and optional keys match the
   * previously stored snapshot and `forceNotify` is false, listeners are not notified.
   */
  replaceAll(
    next: ReadonlyArray<T>,
    keyOf?: (item: T, index: number) => string,
    forceNotify: boolean = false
  ): boolean {
    const nextKeys: string[] = [];
    if (keyOf) {
      for (let i = 0; i < next.length; i++) {
        nextKeys.push(keyOf(next[i], i));
      }
    }
    const sameLength = next.length === this.items.length;
    const keysComparable = !keyOf || (this.hasKeySnapshot && nextKeys.length === this.keys.length);
    let unchanged = sameLength && keysComparable && !forceNotify;
    if (unchanged) {
      for (let i = 0; i < next.length; i++) {
        if (next[i] !== this.items[i]) {
          unchanged = false;
          break;
        }
        if (keyOf && nextKeys[i] !== this.keys[i]) {
          unchanged = false;
          break;
        }
      }
    }
    if (unchanged) {
      return false;
    }
    this.items = next.slice();
    this.keys = keyOf ? nextKeys : [];
    this.hasKeySnapshot = !!keyOf;
    this.notifyDataReloaded();
    return true;
  }

  private invalidateKeySnapshot(): void {
    this.keys = [];
    this.hasKeySnapshot = false;
  }

  pushData(item: T): void {
    const index = this.items.length;
    this.items.push(item);
    this.invalidateKeySnapshot();
    this.notifyDataAdd(index);
  }

  addData(index: number, item: T): void {
    const clamped = Math.max(0, Math.min(this.items.length, index));
    this.items.splice(clamped, 0, item);
    this.invalidateKeySnapshot();
    this.notifyDataAdd(clamped);
  }

  updateData(index: number, item: T): boolean {
    if (index < 0 || index >= this.items.length) {
      return false;
    }
    if (this.items[index] === item) {
      return false;
    }
    this.items[index] = item;
    this.invalidateKeySnapshot();
    this.notifyDataChange(index);
    return true;
  }

  deleteData(index: number): T | undefined {
    if (index < 0 || index >= this.items.length) {
      return undefined;
    }
    const removed = this.items.splice(index, 1)[0];
    this.invalidateKeySnapshot();
    this.notifyDataDelete(index);
    return removed;
  }

  /**
   * Swap two items in place and emit `onDataMove(from, to)`, matching the HarmonyOS
   * `DataChangeListener.onDataMove` swap contract.
   */
  moveData(from: number, to: number): boolean {
    if (from < 0 || from >= this.items.length || to < 0 || to >= this.items.length || from === to) {
      return false;
    }
    const temp = this.items[from];
    this.items[from] = this.items[to];
    this.items[to] = temp;
    this.invalidateKeySnapshot();
    this.notifyDataMove(from, to);
    return true;
  }

  clear(): boolean {
    if (this.items.length === 0) {
      return false;
    }
    this.items = [];
    this.invalidateKeySnapshot();
    this.notifyDataReloaded();
    return true;
  }

  notifyDataReloaded(): void {
    const snapshot = this.listeners.slice();
    for (let i = 0; i < snapshot.length; i++) {
      snapshot[i].onDataReloaded();
    }
  }

  private notifyDataAdd(index: number): void {
    const snapshot = this.listeners.slice();
    for (let i = 0; i < snapshot.length; i++) {
      snapshot[i].onDataAdd(index);
    }
  }

  private notifyDataDelete(index: number): void {
    const snapshot = this.listeners.slice();
    for (let i = 0; i < snapshot.length; i++) {
      snapshot[i].onDataDelete(index);
    }
  }

  private notifyDataChange(index: number): void {
    const snapshot = this.listeners.slice();
    for (let i = 0; i < snapshot.length; i++) {
      snapshot[i].onDataChange(index);
    }
  }

  private notifyDataMove(from: number, to: number): void {
    const snapshot = this.listeners.slice();
    for (let i = 0; i < snapshot.length; i++) {
      snapshot[i].onDataMove(from, to);
    }
  }
}
