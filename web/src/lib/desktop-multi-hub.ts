import { createElement, useEffect, useState, type ReactElement } from "react";
import type { Route } from "./router";

type Runtime = (typeof import("./desktop-multi-hub-runtime"))["DesktopMultiHubRuntime"];
let cached: Runtime | null = null;
export function DesktopMultiHubSignals({ route }: { route?: Route }): ReactElement | null {
  const [Component, setComponent] = useState<Runtime | null>(() => cached);
  useEffect(() => {
    const bridge = window.personaDesktop;
    if (!bridge?.setHubRoster && !bridge?.onSelectManager && !bridge?.syncKnownHubs) return;
    if (Component) return;
    let live = true;
    void import("./desktop-multi-hub-runtime").then(m => { cached = m.DesktopMultiHubRuntime; if (live) setComponent(() => m.DesktopMultiHubRuntime); }, () => {});
    return () => { live = false; };
  }, [Component]);
  return Component ? createElement(Component, { route }) : null;
}
