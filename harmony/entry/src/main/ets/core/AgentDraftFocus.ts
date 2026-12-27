export interface AgentDraftFocusRect {
  readonly top: number;
  readonly height: number;
}

export interface AgentDraftFocusGeometry {
  readonly editor: AgentDraftFocusRect;
  readonly form: AgentDraftFocusRect;
  readonly content: AgentDraftFocusRect;
  readonly action: AgentDraftFocusRect;
  readonly current: number;
  readonly origin: number;
  readonly px2vp: (pixels: number) => number;
}

/** Keep the focused field visible without changing a larger editor's own caret position. */
export function agentDraftScrollTarget(geometry: AgentDraftFocusGeometry): number | undefined {
  const { editor, form, content, action, current, px2vp } = geometry;
  if (editor.height <= 0 || form.height <= 0 || content.height <= 0 || action.height <= 0) return undefined;
  const available = px2vp(action.top - form.top) - 8;
  if (available <= 8) return undefined;
  const fieldTop = px2vp(editor.top - content.top);
  const atTop = fieldTop - 8;
  const atBottom = fieldTop + px2vp(editor.height) - available;
  const origin = geometry.origin >= 0 ? geometry.origin : current;
  const firstOffset = Math.min(atTop, atBottom), lastOffset = Math.max(atTop, atBottom);
  const reveal = Math.min(Math.max(origin, firstOffset), lastOffset);
  const maxOffset = Math.max(0, px2vp(content.height - form.height));
  return Math.max(0, Math.min(reveal, maxOffset));
}

export interface AgentDraftFocusState {
  field: string;
  revision: number;
  layoutRequest: number;
  visible: boolean;
  panel: string;
  origin: number;
}

export interface AgentDraftFocusCallbacks {
  readState: () => AgentDraftFocusState;
  nextLayoutRequest: () => number;
  measure: (id: string) => AgentDraftFocusRect;
  px2vp: (pixels: number) => number;
  currentScroll: () => number;
  scrollTo: (offset: number) => void;
}

export function revealFocusedAgentDraft(
  callbacks: AgentDraftFocusCallbacks,
  schedule: (callback: () => void, delayMs: number) => unknown = setTimeout
): void {
  const initial = callbacks.readState();
  const field = initial.field, revision = initial.revision;
  if (!field || !initial.visible || initial.panel) return;
  const request = callbacks.nextLayoutRequest();
  schedule(() => {
    const currentState = callbacks.readState();
    if (currentState.layoutRequest !== request || currentState.field !== field || currentState.revision !== revision ||
      !currentState.visible || currentState.panel) return;
    try {
      const editor = callbacks.measure(field), form = callbacks.measure('agent.fields');
      const content = callbacks.measure('agent.fields.content'), action = callbacks.measure('agent.create');
      const current = callbacks.currentScroll();
      const target = agentDraftScrollTarget({
        editor, form, content, action,
        current, origin: currentState.origin, px2vp: callbacks.px2vp
      });
      if (target !== undefined && Math.abs(target - current) > callbacks.px2vp(1)) {
        callbacks.scrollTo(target);
      }
    } catch (_) { /* The sheet can disappear before the input method completes its layout. */ }
  }, 0);
}
