// Markdown images on a third-party host stay unloaded until the reader taps them (#8162): opening a conversation must
// not send the reader's address to a host the message names. The hub's own images load inline as before. Only the
// consent gate for an off-hub image is lazy: same-origin and relative attachments draw immediately.
import { lazy, Suspense, useContext, type ComponentProps } from "react";
import { isOwnImageURL } from "../lib/link-more";
import { MarkdownFileImages } from "./markdown-context";
import { SignedImg } from "./SignedImg";

const ExternalImageGate = lazy(() => import("./ExternalImageGate").then((m) => ({ default: m.ExternalImageGate })));

export function ExternalImage(props: ComponentProps<"img"> & { node?: unknown }) {
  const renderFileImage = useContext(MarkdownFileImages);
  if (renderFileImage) {
    const rendered = renderFileImage(props);
    if (rendered !== undefined) return rendered;
  }
  const { node: _node, src = "", alt = "", ...rest } = props;
  if (isOwnImageURL(src)) return <SignedImg src={src} alt={alt} {...rest} />;
  return <Suspense fallback={null}><ExternalImageGate src={src} alt={alt} {...rest} /></Suspense>;
}
