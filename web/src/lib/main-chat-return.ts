export type MainChatReturnPosition = "latest" | "restore";

export const KEY = "persona.main-chat-return-position";

export function mainChatReturnPosition(): MainChatReturnPosition {
  try {
    return localStorage.getItem(KEY) === "restore" ? "restore" : "latest";
  } catch {
    return "latest";
  }
}
