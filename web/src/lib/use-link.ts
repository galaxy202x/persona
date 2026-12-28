import { useSyncExternalStore } from "react";
import { BASE } from "./base";
import {
  conversationLookupEpoch,
  conversationMatchPath,
  linkHref,
  parseConversationScheme,
  resolveConversationMatch,
  subscribeConversationLookup,
} from "./link-more";
import { useStore } from "./store";

const noopSubscribe = () => () => {};
const zeroSnapshot = () => 0;

export type ResolvedLinkState = {
  href: string | undefined;
  pending: boolean;
  kind?: "conversation" | "agent";
};

/** Resolves a URL for an <a> element, reactively tracking cached session updates and exact-lookup misses for
 *  `conversation://` / `persona://conversation/` links without subscribing ordinary links to lookup notifications. */
export function useResolvedLink(url: string | undefined, manager?: string): ResolvedLinkState | undefined {
  const convRef = url ? parseConversationScheme(url) : null;
  useSyncExternalStore(
    convRef ? subscribeConversationLookup : noopSubscribe,
    convRef ? conversationLookupEpoch : zeroSnapshot,
    convRef ? conversationLookupEpoch : zeroSnapshot,
  );
  const resolved = useStore((s) => {
    if (!convRef) return null;
    const match = resolveConversationMatch(convRef, manager, s);
    const path = conversationMatchPath(convRef, match, manager, s);
    return {
      kind: match.target.kind,
      href: path ? `${BASE}${path}` : "",
    };
  });
  if (convRef) {
    const resolvedHref = resolved?.href || undefined;
    return {
      href: resolvedHref,
      pending: !resolvedHref,
      kind: resolved?.kind,
    };
  }
  const href = url ? linkHref(url, manager) : undefined;
  return href ? { href, pending: false } : undefined;
}
