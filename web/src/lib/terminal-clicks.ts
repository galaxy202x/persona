// Keys, clicks and links that a terminal and the page both want: for the terminal itself, which loads after the first screen.
import type { Platform } from "./shortcuts";
import type { RightClick, KeyLike } from "./terminal-conflicts";

/**
 * herdr takes the mouse (it asks for mouse reporting as soon as it starts) and has menus of its own under the right
 * button (pane, space), so the plain right click is its. Persona's menu is one chord away: Shift, which xterm also
 * keeps for itself (Shift + drag selects locally), as in the single-pane surface. Where herdr does not have the mouse
 * (not up yet, `mouse_capture = false`) nothing conflicts: Persona's menu on the plain click, the browser's with Shift.
 * A touch long press is the phone's text selection.
 */
export function rightClickRoute(e: { shiftKey: boolean }, herdrHasMouse: boolean, pointerType?: string): RightClick {
  if (pointerType === "touch") return "browser";
  if (herdrHasMouse) return e.shiftKey ? "menu" : "herdr";
  return e.shiftKey ? "browser" : "menu";
}

/**
 * Whether a click on a link xterm found in herdr's screen opens it. While herdr has the mouse a plain click is herdr's
 * (focusing a pane, selecting a word — a double click on a URL would otherwise open it twice), so a link takes ⌘ / Ctrl
 * as in other terminals; a finger has no modifier and herdr does not read a tap as anything but a click, so it opens.
 */
export function linkOpens(e: { metaKey: boolean; ctrlKey: boolean }, herdrHasMouse: boolean, pointerType?: string): boolean {
  return !herdrHasMouse || pointerType === "touch" || e.metaKey || e.ctrlKey;
}

/**
 * Ctrl+V off the Mac. xterm sends ^V for it and cancels the key, so the browser never pastes and a screenshot on the
 * clipboard never reaches the page (⌘V on a Mac and Ctrl+Shift+V do paste, with a `paste` event that carries the files).
 * The full surface takes the key to look at the clipboard first: files are uploaded, anything else is the ^V it has
 * always been — herdr's panes use it (quoted insert, vim's block mode), so a text paste is still Ctrl+Shift+V / the key bar.
 */
export function isCtrlV(e: KeyLike, platform: Platform): boolean {
  return platform === "other" && e.ctrlKey && !e.metaKey && !e.altKey && !e.shiftKey && e.key.toLowerCase() === "v";
}
