import { createContext, type ComponentProps, type ReactNode } from "react";
import type { Components } from "react-markdown";
import type { PluggableList } from "unified";

export const MarkdownFileLinks = createContext<((ref: string) => void) | null>(null);

export type MarkdownImageProps = ComponentProps<"img"> & { node?: unknown };

/** Custom image renderer for previewed Markdown files; returning undefined falls back to ExternalImage. */
export const MarkdownFileImages = createContext<((props: MarkdownImageProps) => ReactNode | undefined) | null>(null);

/** Render options for the Markdown whose text matches `source`. */
export const MarkdownOverride = createContext<{ source: string; text: string; rehype: PluggableList; components: Components; key: string } | null>(null);

/** Source offset of a separately parsed part of a long document. */
export const MarkdownPartStart = createContext(0);
