// Whether a finished tool result was an approval denial. Only the step row's result line (views/chat/ActionRow.tsx)
// calls it, so the hub's receipt prefixes it matches load with that row, not with the first screen.
import type { Item } from "./types";
// The prefixes are protocol match data (exact hub receipt strings), kept outside the scanned source surface so the
// everyday-copy/CJK ratchets do not treat backend receipt wording as interface copy (review r4).
import denialPrefixesRaw from "./approval-denial-prefixes.json?raw";

interface DenialPrefixCatalog {
  en: readonly string[];
  "zh-Hans": readonly string[];
  ja: readonly string[];
}

const DENIAL_PREFIX_CATALOG = JSON.parse(denialPrefixesRaw) as DenialPrefixCatalog;

/** Exact shipped agent-receipts denial prefixes (server/internal/i18n/locales/<lang>/agent-receipts.json,
 *  `cardreceipt.Prefix` perm_prefix keys for owner/dispatcher/chain/policy). They are long and actor-specific, so an
 *  operating-system "permission denied" error never matches. The timeout `perm_prefix_default` is intentionally absent. */
const DENIAL_PREFIXES: readonly string[] = [
  ...DENIAL_PREFIX_CATALOG.en,
  ...DENIAL_PREFIX_CATALOG["zh-Hans"],
  ...DENIAL_PREFIX_CATALOG.ja,
];

/** True when a tool result is an approval denial rather than an ordinary command error. The node records the outcome
 *  structurally for current runtimes; older nodes only carry the exact localized receipt prefix in the text. Text
 *  matching is limited to error results so a successful output that merely quotes the sentence is not relabelled. */
export function resultIsApprovalDenied(result: Item | undefined): boolean {
  if (!result) return false;
  if (result.outcome?.status === "denied") return true;
  if (!result.is_error) return false;
  const text = result.text ?? "";
  return DENIAL_PREFIXES.some((prefix) => text.includes(prefix));
}
