import { common } from '@kit.AbilityKit';
import { preferences } from '@kit.ArkData';
import {
  DEFAULT_NATIVE_TEMPLATE_STATE,
  NATIVE_TEMPLATE_ENABLED_KEY,
  NATIVE_TEMPLATE_NAME_KEY,
  NATIVE_TEMPLATE_STORAGE_PREFS,
  type NativeTemplateItem,
  type NativeTemplateState,
  type PersonaTemplate,
  applyNativeTemplate,
  planNativeTemplate
} from '../core/NativeTemplates';

/**
 * Device-local persistence for HarmonyOS native Agent console templates (#40372, iOS #17129).
 * Stores the opt-in state in ArkData preferences on this device only; never writes to the Hub.
 */
@ObservedV2
export class NativeTemplateStore {
  @Trace enabled: boolean = false;
  @Trace templateName: string = '';
  @Trace pendingLink: string = '';
  @Trace revision: number = 0;
  private store: preferences.Preferences | undefined = undefined;
  private loadingPromise: Promise<void> | undefined = undefined;
  private appliedRevision: number = 0;

  get agentsConsole(): boolean { return this.enabled; }
  get plainMainChat(): boolean { return this.enabled; }
  get shortSettings(): boolean { return this.enabled; }

  state(): NativeTemplateState {
    return { enabled: this.enabled, templateName: this.templateName };
  }

  private applyLoadedStore(store: preferences.Preferences, startAppliedRevision: number): void {
    if (this.store) return;
    this.store = store;
    if (this.appliedRevision !== startAppliedRevision) {
      // User or link applied a template while async load was in flight; persist latest state.
      try {
        store.putSync(NATIVE_TEMPLATE_ENABLED_KEY, this.enabled);
        store.putSync(NATIVE_TEMPLATE_NAME_KEY, this.templateName);
        store.flush().catch(() => {});
      } catch (err) {
        console.warn('native_template:persist_failed', err instanceof Error ? err.name : 'error');
      }
      return;
    }
    const enabled = store.getSync(NATIVE_TEMPLATE_ENABLED_KEY, false) === true;
    const savedName = enabled ? String(store.getSync(NATIVE_TEMPLATE_NAME_KEY, '')) : '';
    this.enabled = enabled;
    this.templateName = savedName;
    this.revision++;
  }

  load(context: common.Context | undefined): void {
    if (this.store || !context || this.loadingPromise) return;
    const startAppliedRevision = this.appliedRevision;
    try {
      const store = preferences.getPreferencesSync(context, { name: NATIVE_TEMPLATE_STORAGE_PREFS });
      this.applyLoadedStore(store, startAppliedRevision);
    } catch (_) {
      if (this.appliedRevision === startAppliedRevision) {
        this.enabled = DEFAULT_NATIVE_TEMPLATE_STATE.enabled;
        this.templateName = DEFAULT_NATIVE_TEMPLATE_STATE.templateName;
      }
    }
  }

  async loadAsync(context: common.Context | undefined): Promise<void> {
    if (this.store || !context) return;
    if (this.loadingPromise) return this.loadingPromise;
    const startAppliedRevision = this.appliedRevision;
    const task = (async (): Promise<void> => {
      try {
        if (typeof preferences.getPreferences === 'function') {
          const store = await preferences.getPreferences(context, { name: NATIVE_TEMPLATE_STORAGE_PREFS });
          this.applyLoadedStore(store, startAppliedRevision);
        } else {
          this.load(context);
        }
      } catch (_) {
        if (this.appliedRevision === startAppliedRevision) {
          this.enabled = DEFAULT_NATIVE_TEMPLATE_STATE.enabled;
          this.templateName = DEFAULT_NATIVE_TEMPLATE_STATE.templateName;
        }
      }
    })();
    this.loadingPromise = task;
    try {
      await task;
    } finally {
      if (this.loadingPromise === task) this.loadingPromise = undefined;
    }
  }

  plan(template: PersonaTemplate): NativeTemplateItem[] {
    return planNativeTemplate(template, this.state());
  }

  apply(template: PersonaTemplate, resolvedTitle?: string): boolean {
    const outcome = applyNativeTemplate(template, this.state(), resolvedTitle);
    if (!outcome.applied) return false;
    this.enabled = outcome.state.enabled;
    this.templateName = outcome.state.templateName;
    this.appliedRevision++;
    this.revision++;
    const store = this.store;
    if (store) {
      try {
        store.putSync(NATIVE_TEMPLATE_ENABLED_KEY, this.enabled);
        store.putSync(NATIVE_TEMPLATE_NAME_KEY, this.templateName);
        store.flush().catch(() => {});
      } catch (_) { /* In-memory state stays applied for this launch. */ }
    }
    return true;
  }

  openPendingLink(parameter: string): void {
    const trimmed = parameter.trim();
    if (!trimmed) return;
    this.pendingLink = trimmed;
    this.revision++;
  }

  consumePendingLink(): string {
    const value = this.pendingLink;
    this.pendingLink = '';
    return value;
  }
}

export const nativeTemplateStore: NativeTemplateStore = new NativeTemplateStore();
