// A tool's base name and the questions an AskUserQuestion or ask_user asked, for the opened step (step-detail-kind.ts)
// and lib/tool-detail.ts. Their own file so that neither the first screen nor the step's row carries tool-detail.ts.

const s = (v: unknown) => (typeof v === "string" ? v.trim() : "");

/** The base name of a tool: an MCP tool's own name (mcp__persona__ask_user → ask_user). */
export function baseToolName(name: string): string {
  return name.startsWith("mcp__") ? (name.split("__").pop() ?? name) : name;
}

export interface ToolQuestion {
  question: string;
  header?: string;
  multiSelect: boolean;
  options: { label: string; description?: string }[];
}

/** The questions an AskUserQuestion / ask_user call asked (empty when its input has none). */
export function toolQuestions(input: Record<string, unknown> | undefined): ToolQuestion[] {
  const qs = Array.isArray(input?.questions) ? (input.questions as unknown[]) : [];
  return qs.flatMap((raw) => {
    const q = (raw ?? {}) as Record<string, unknown>;
    // kept untrimmed: the hub writes the answer with the raw strings (`- <question> → <answer>`), so matching needs them
    const question = typeof q.question === "string" ? q.question : "";
    if (!question.trim()) return [];
    const options = (Array.isArray(q.options) ? (q.options as unknown[]) : []).flatMap((o) => {
      const opt = (typeof o === "string" ? { label: o } : (o ?? {})) as Record<string, unknown>;
      const label = typeof opt.label === "string" ? opt.label : "";
      return label.trim() ? [{ label, description: s(opt.description) || undefined }] : [];
    });
    return [{ question, header: s(q.header) || undefined, multiSelect: q.multiSelect === true || q.multi_select === true, options }];
  });
}
