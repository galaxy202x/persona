import { useEffect, useState, useSyncExternalStore } from "react";
import { shownManager, useChosenManager, useKnownDefault } from "./manager-choice";
import { api, enc, credentialOwner, subscribeCredentialOwner } from "./api";

/** A conversation's knowledge-base project (#31854): the hub keeps one project per conversation (many conversations
 *  may share one), and what the conversation hands out without naming a project goes there. `project` is the slug, ""
 *  for none; `suggestions` come only while it has none, best first, from its title and tags. */
export interface ConversationProject {
  conversation_id: string;
  project: string;
  name?: string;
  suggestions?: { project: string; name: string }[];
}

export const path = (id: string) => `/assistant/conversations/${enc(id)}/project`;

// Only mounted headers listen. Do not cache a previous owner's or assistant's project across navigation.
type Binding = { owner: string; manager: string; view: ConversationProject };
export const listeners = new Set<(next: Binding) => void>();

export function loadConversationProject(id: string, signal?: AbortSignal): Promise<ConversationProject> {
  return api<ConversationProject>(path(id), signal ? { signal } : {});
}

export function useConversationProjectBinding(id: string | undefined, enabled: boolean) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const picked = useChosenManager();
  const fallback = useKnownDefault();
  const manager = picked || fallback || shownManager();
  const [binding, setBinding] = useState<Binding>();
  useEffect(() => {
    if (!enabled || !id) { setBinding(undefined); return; }
    const abort = new AbortController();
    const onSave = (next: Binding) => {
      if (next.owner !== owner || next.manager !== manager || next.view.conversation_id !== id) return;
      abort.abort();
      setBinding(next);
    };
    listeners.add(onSave);
    void loadConversationProject(id, abort.signal).then((view) => {
      if (!abort.signal.aborted && view.conversation_id === id) setBinding({ owner, manager, view });
    }).catch(() => undefined);
    return () => { abort.abort(); listeners.delete(onSave); };
  }, [enabled, id, manager, owner]);
  return enabled && binding && binding.owner === owner && binding.manager === manager && binding.view.conversation_id === id
    ? binding.view : undefined;
}
