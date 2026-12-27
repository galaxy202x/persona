declare module "*/map.js" {
  type TurnStep = import("../turn-lifecycle.js").TurnStep;
  export function isCompletedGenericResult(step: object | null | undefined): boolean;
  export function completedReply(step: TurnStep): step is TurnStep & { content: string };
  export function isPlannerErrorStep(step: object | undefined): boolean;
  export function mapToolCall(name: string | undefined, args: unknown): { toolName: string };
  export function parseTranscriptBuffer(text: Buffer): { out: TurnStep[] };
  export function cleanUserText(value: unknown, opts?: { allowFusedTrailing?: boolean; legacyCompat?: boolean }): string;
  export function isCompactCommand(value: string): boolean;
  export function modelWork(step: TurnStep): unknown;
  export function readTranscriptAsync(brainDir: string, full?: boolean, opts?: { priority?: string; cold?: boolean; _parentCtrl?: unknown }): Promise<{ steps: readonly TurnStep[]; compact: boolean }>;
}

declare module "*/media-guard.js" {
  export function inspectImage(data: Buffer): { ok: boolean };
}

declare module "*/runtime-sdk/lib/compat.js" {
  export interface ContextBlock {
    start: number;
    openEnd: number;
    closeAt: number;
    end: number;
    attrs: string;
    name: string;
    closeName: string;
  }
  export function findLeadingContextBlocks(text: string): { blocks: ContextBlock[]; end: number };
  export function contextWrapped(text: string): boolean;
  export function stripViewErrors(text: string): string;
  export function findContextBlocks(text: string, strict?: boolean): ContextBlock[];
  export function hasContextKind(attrs: string, targets: readonly string[], firstOnly?: boolean): boolean;
}

declare module "*/background.js" {
  export const nonDaemonShell: unique symbol;
  export function backgroundNotice(content: unknown): string;
  export function extractBackground(steps: readonly object[], conversation: string, now?: number): { running: readonly unknown[] };
  export function toolName(raw: unknown): string;
  export function toolString(value: unknown): string;
}
