// Whether entering Main chat from the expanded sidebar or collapsed rail automatically opens Needs you. This
// browser keeps the tray collapsed unless the owner opts in under Settings › General › Appearance (#17061).

export const KEY = "persona.needsYouAutoOpen";

export function needsYouAutoOpen(): boolean {
  try {
    return localStorage.getItem(KEY) === "1";
  } catch {
    return false;
  }
}
