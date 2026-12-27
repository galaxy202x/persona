// A change that an older hub takes at its old address, sent once however often it is tried: for a decision's answer, which loads after the first screen.
import { api } from "./api";
import { isUUID, uuid } from "./format";
import { untilDelivered, OP_HEADER, type RetryClock } from "./ops";
import { isPreHandlerRouteAbsent } from "./task-twin";

/**
 * An op-id write that tries the canonical `/tasks` twin first and repeats the identical request once at the legacy
 * `/todos` path only on a strict pre-handler route absence (see task-twin.ts). The op id and headers are built once so
 * both attempts and every gap retry carry the same id; a handler refusal is never replayed. Used by ask-answer paths
 * whose hub receipt routing keys off the op id.
 */
export function apiOpTaskTwin<T>(
  taskPath: string,
  legacyPath: string,
  init: Parameters<typeof api>[1] & { opId?: string } = {},
  clock?: RetryClock,
): Promise<T> {
  const { opId = uuid(), ...rest } = init;
  return untilDelivered(() => {
    if (rest.isAuthContextCurrent && !rest.isAuthContextCurrent()) throw new DOMException("Retired operation", "AbortError");
    const headers = new Headers(rest.headers);
    if (isUUID(opId)) headers.set(OP_HEADER, opId);
    const call = (path: string) => api<T>(path, { ...rest, headers });
    return call(taskPath).catch((error: unknown) => {
      if (!isPreHandlerRouteAbsent(error)) throw error;
      return call(legacyPath);
    });
  }, clock);
}
