import type { ExtensionPermission } from "../../lib/extensions";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

/** One line of what an extension may do, in the marketplace's consent and in the list of features moving there. */
export function PermissionRow({ p, tone }: { p: ExtensionPermission; tone?: "orange" }) {
  return (
    <div className="flex items-start gap-2.5 px-4 py-2.5">
      <Icon name={permissionIcon(p.key)} size={14} className={cx("mt-0.5 shrink-0", tone === "orange" ? "text-orange" : "text-ink-3")} />
      <div className="min-w-0">
        <div className="text-meta text-ink">{p.title}</div>
        {p.detail && <div className="mt-0.5 text-submeta leading-snug break-words text-ink-3">{p.detail}</div>}
      </div>
    </div>
  );
}

/** A permission line's icon: what it is about (its program on computers' lines like the hub's). */
function permissionIcon(key: string) {
  switch (key) {
    case "network":
    case "node_network":
      return "web";
    case "secrets":
    case "launcher_keys":
    case "node_secrets":
      return "key";
    case "hub_api":
      return "hub";
    case "runs_code":
    case "node_runs_code":
      return "terminal";
    case "node_files":
      return "folder";
    case "tools":
      return "download";
    default:
      return "info";
  }
}
