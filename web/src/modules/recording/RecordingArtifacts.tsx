// Shared online-meeting artifacts on a recording's Knowledge detail (magic-share documents and in-meeting chat
// images, files, and links), reusing the meeting photos pattern: Core read endpoints
// `GET /api/v1/recordings/{id}/artifacts` and `GET …/artifacts/{n}` (for downloaded chat images), live refresh on
// `meeting_live` `artifacts` revisions, safe external links, collapsible text excerpts, and `ImageViewer` lightbox.
import { useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { api, enc } from "../../lib/api";
import { safeWebURL } from "../../lib/format";
import { type KBDetail, type MinutesReference, type RecordingArtifact } from "../../lib/kb";
import { messageManager } from "../../lib/manager-choice";
import { onHubEvent, useStore } from "../../lib/store";
import { cx } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { ImageViewer } from "../../views/chat/ImageViewer";
import { Card, SectionTitle, TonePill } from "../../views/knowledge/KBParts";
import { MEETING_PHOTOS_FEATURE } from "./meeting-thread";
import { RecordingBlobThumb, RecordingTextExcerpt, useRecordingImages } from "./RecordingPhotos";
import { countsAsMeeting, recordingArtifacts, recordingClock, type RecordingView } from "./recording-view";

type Auth = { token: string; tokenOwner: string; headers: Record<string, string> };

export interface ArtifactImages {
  url: (n: number) => string | false | undefined;
  want: (n: number) => void;
}

export interface MeetingArtifacts {
  list?: RecordingArtifact[];
  images: ArtifactImages;
}

/** Element anchor that inline artifact citations jump to. */
export function artifactAnchor(n: number): string {
  return `recording-artifact-${n}`;
}

/** Reads images of artifacts that have `has_image: true`, bounded to PARALLEL concurrent downloads. */
export function useArtifactImages(recording: string, list: RecordingArtifact[] | undefined, auth: Auth, current: () => boolean): ArtifactImages {
  const listed = useMemo(() => list?.filter((a) => a.has_image).map((a) => a.n), [list]);
  return useRecordingImages(recording, "artifacts", listed, auth, current);
}

/** Loads a meeting recording's shared artifacts (`GET /api/v1/recordings/{id}/artifacts`) and refreshes when
 *  `meeting_live` announces an `artifacts` update or when the recording's minutes version changes. Older hubs
 *  without the route silently return an empty list. */
export function useRecordingArtifacts(
  detail: KBDetail | null | undefined,
  auth: Auth,
  current: () => boolean,
  manager: string,
): MeetingArtifacts {
  const id = detail?.kind === "recordings" ? detail.id : "";
  const meeting = detail?.kind === "recordings" && countsAsMeeting(detail.meta);
  const hasMediaRoute = useStore((s) => s.features.includes(MEETING_PHOTOS_FEATURE));
  const shouldLoad = !!id && meeting && (
    hasMediaRoute ||
    detail?.meta?.device === "lark" ||
    (Array.isArray(detail?.minutes?.references) && detail.minutes.references.length > 0)
  );
  const minutesVersion = detail?.minutes?.version ?? 0;
  const [state, setState] = useState<{ id: string; list?: RecordingArtifact[] }>({ id });
  const request = useRef(auth);
  request.current = auth;
  const currentRef = useRef(current);
  currentRef.current = current;
  const shown = useRef(id);
  shown.current = id;
  const seqRef = useRef(0);
  const abortRef = useRef<AbortController | null>(null);
  const aliveRef = useRef(true);

  const load = useCallback(() => {
    if (!shouldLoad || !currentRef.current()) return;
    const target = id;
    const seq = ++seqRef.current;
    abortRef.current?.abort();
    const ac = new AbortController();
    abortRef.current = ac;
    api<unknown>(`/recordings/${enc(target)}/artifacts`, { ...request.current, dedupe: false, signal: ac.signal })
      .then((r) => {
        if (!aliveRef.current || ac.signal.aborted || seq !== seqRef.current || !currentRef.current() || shown.current !== target) return;
        setState({ id: target, list: recordingArtifacts(r) });
      })
      .catch(() => {
        if (!aliveRef.current || ac.signal.aborted || seq !== seqRef.current || !currentRef.current() || shown.current !== target) return;
        setState((prev) => (prev.id === target && prev.list !== undefined ? prev : { id: target, list: [] }));
      });
  }, [id, shouldLoad]);

  useEffect(() => {
    aliveRef.current = true;
    if (!shouldLoad) {
      seqRef.current++;
      abortRef.current?.abort();
      abortRef.current = null;
      setState({ id });
      return () => {
        aliveRef.current = false;
      };
    }
    load();
    const offHello = onHubEvent("hello", load);
    const offLive = onHubEvent("meeting_live", (msg) => {
      if (String(msg.recording_id ?? "").toLowerCase() !== id.toLowerCase() || messageManager(msg) !== manager) return;
      const changed = Array.isArray(msg.changed) ? msg.changed : [];
      if (changed.includes("artifacts")) load();
    });
    return () => {
      aliveRef.current = false;
      seqRef.current++;
      abortRef.current?.abort();
      abortRef.current = null;
      offHello();
      offLive();
    };
  }, [id, shouldLoad, minutesVersion, manager, load]);

  const list = state.id === id ? state.list : undefined;
  const images = useArtifactImages(id, list, auth, current);
  return useMemo(() => ({ list, images }), [list, images]);
}

function artifactIcon(kind: string): IconName {
  switch (kind) {
    case "image":
      return "image";
    case "file":
      return "file";
    case "link":
      return "web";
    default:
      return "read";
  }
}

function artifactSourceLabel(source: string): string {
  return source === "chat" ? t("recording.artifact_source_chat") : t("recording.artifact_source_magic_share");
}

function artifactDisplayTitle(a: Pick<RecordingArtifact, "n" | "title" | "url">): string {
  return a.title?.trim() || a.url?.trim() || t("recording.artifact_label", { n: a.n });
}

/** **Shared material**: documents, images, files, and links shared during the meeting, oldest first. */
export function RecordingArtifacts({ rec, artifacts, highlighted }: { rec: RecordingView; artifacts: MeetingArtifacts; highlighted: string }) {
  const heading = useId();
  const [open, setOpen] = useState<RecordingArtifact | null>(null);
  const list = artifacts.list ?? [];
  if (!list.length) return null;
  const openUrl = open ? artifacts.images.url(open.n) : undefined;
  return (
    <section aria-labelledby={heading} data-recording-artifacts>
      <SectionTitle title={<span id={heading}>{t("recording.artifacts_title")}</span>} count={list.length} />
      {rec.trimmedAt && <p className="mb-2 px-1 text-label leading-relaxed text-ink-3">{t("recording.artifacts_trimmed")}</p>}
      <Card>
        <ol className="divide-y divide-line">
          {list.map((a) => (
            <ArtifactRow
              key={a.n}
              artifact={a}
              rec={rec}
              images={artifacts.images}
              highlighted={highlighted === artifactAnchor(a.n)}
              onOpenImage={() => setOpen(a)}
            />
          ))}
        </ol>
      </Card>
      {open && openUrl && (
        <ImageViewer
          images={[{
            id: open.id,
            src: openUrl,
            mime: open.mime || "image/png",
            label: artifactDisplayTitle(open),
            name: `artifact-${open.n}.${open.mime === "image/png" ? "png" : "jpg"}`,
          }]}
          start={0}
          onClose={() => setOpen(null)}
        />
      )}
    </section>
  );
}

function ArtifactRow({ artifact: a, rec, images, highlighted, onOpenImage }: {
  artifact: RecordingArtifact;
  rec: RecordingView;
  images: ArtifactImages;
  highlighted: boolean;
  onOpenImage: () => void;
}) {
  const title = artifactDisplayTitle(a);
  const safeUrl = safeWebURL(a.url);
  const clock = recordingClock(rec.startedAt, a.at);
  const loaded = a.has_image && !!images.url(a.n);

  return (
    <li
      id={artifactAnchor(a.n)}
      tabIndex={-1}
      data-artifact={a.n}
      data-artifact-kind={a.kind}
      className={cx("flex items-start gap-3 px-4 py-3 outline-none transition-colors", highlighted && "bg-accent-tint")}
    >
      {a.has_image ? (
        <button
          type="button"
          disabled={!loaded}
          onClick={onOpenImage}
          aria-label={t("recording.artifact_open_image", { n: a.n })}
          className="shrink-0 rounded-control enabled:cursor-zoom-in"
        >
          <RecordingBlobThumb n={a.n} images={images} enabled={a.has_image} attr="artifact" className="size-16 rounded-control" />
        </button>
      ) : (
        <span aria-hidden className="flex size-10 shrink-0 items-center justify-center rounded-control bg-field text-ink-2 shadow-hairline">
          <Icon name={artifactIcon(a.kind)} size={16} />
        </span>
      )}
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          {safeUrl ? (
            <a
              href={safeUrl}
              target="_blank"
              rel="noopener noreferrer"
              className="inline-flex min-w-0 items-center gap-1 break-words text-meta font-medium text-accent-ink hover:underline"
            >
              <span className="min-w-0 break-words">{title}</span>
              <Icon name="arrowUpRight" size={12} className="shrink-0" />
            </a>
          ) : (
            <span className="break-words text-meta font-medium text-ink">{title}</span>
          )}
          <span className="text-submeta text-ink-3 tabular-nums">{clock}</span>
          {a.sharer && <span className="text-submeta text-ink-3">{a.sharer}</span>}
          <span className="text-submeta text-ink-3">{artifactSourceLabel(a.source)}</span>
          {a.cited && <TonePill tone="accent">{t("recording.photo_cited")}</TonePill>}
        </div>
        {a.caption && <p className="mt-1 text-meta leading-relaxed break-words text-ink select-text">{a.caption}</p>}
        {a.note && (
          <p className="mt-1 flex gap-1.5 text-label leading-relaxed text-ink-2">
            <Icon name="spark" size={12} className="mt-[3px] shrink-0 text-ink-3" />
            <span className="min-w-0 flex-1 break-words select-text">{a.note}</span>
          </p>
        )}
        {!a.content && !a.has_image && a.unreadable_reason && (
          <p data-artifact-unreadable className="mt-1 text-label leading-relaxed break-words text-ink-3">
            {t("recording.artifact_unreadable", { reason: a.unreadable_reason })}
          </p>
        )}
        {a.content && <RecordingTextExcerpt label={t("recording.artifact_content")} text={a.content} />}
      </div>
    </li>
  );
}

/** Inline citation badge placed next to a conclusion, bullet, decision, action, or open item that cites artifact `n`. */
export function ArtifactCite({ n, artifacts, references, onJump }: {
  n: number;
  artifacts?: MeetingArtifacts;
  references?: readonly MinutesReference[];
  onJump: (id: string) => void;
}) {
  const found = artifacts?.list?.find((a) => a.n === n);
  const ref = references?.find((r) => r.n === n);
  const label = found?.title?.trim() || ref?.title?.trim() || t("recording.artifact_label", { n });
  const kind = found?.kind || ref?.kind || "doc";
  const hasAnchor = !!found;
  const safeUrl = !hasAnchor ? safeWebURL(ref?.url) : "";
  const pill = "inline-flex max-w-[14rem] shrink-0 items-center gap-1 truncate rounded-control bg-field px-1.5 py-0.5 text-submeta";
  const content = (
    <>
      <Icon name={artifactIcon(kind)} size={11} className="shrink-0" />
      <span className="truncate">{label}</span>
    </>
  );
  if (hasAnchor) {
    return (
      <button type="button" data-minutes-artifact={n} aria-controls={artifactAnchor(n)} aria-label={t("recording.minutes_artifact_jump", { title: label })}
        onClick={() => onJump(artifactAnchor(n))} className={cx(pill, "text-accent-ink hover:bg-hover")}>
        {content}
      </button>
    );
  }
  if (safeUrl) {
    return (
      <a href={safeUrl} target="_blank" rel="noopener noreferrer" data-minutes-artifact={n} className={cx(pill, "text-accent-ink hover:underline")}>
        {content}
        <Icon name="arrowUpRight" size={10} className="shrink-0" />
      </a>
    );
  }
  return <span data-minutes-artifact={n} className={cx(pill, "text-ink-3")}>{content}</span>;
}

/** **Referenced material** list shown at the end of meeting minutes (both summary card and legacy layout). */
export function MinutesReferencesSection({ references, artifacts, onJump }: {
  references: readonly MinutesReference[];
  artifacts?: MeetingArtifacts;
  onJump?: (id: string) => void;
}) {
  const headingId = useId();
  if (!references.length) return null;
  const listed = new Set((artifacts?.list ?? []).map((a) => a.n));
  return (
    <div aria-labelledby={headingId} data-minutes-references className="px-4 py-3.5">
      <h4 id={headingId} className="mb-2 text-meta font-semibold text-ink">
        {t("recording.minutes_references")}
      </h4>
      <ul className="space-y-1.5">
        {references.map((ref) => {
          const title = ref.title?.trim() || ref.url?.trim() || t("recording.artifact_label", { n: ref.n });
          const safeUrl = safeWebURL(ref.url);
          const canJump = !!onJump && listed.has(ref.n);
          return (
            <li key={ref.n} data-minutes-reference={ref.n} className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5 text-meta leading-relaxed">
              <span className="shrink-0 font-mono text-submeta text-ink-3">[M{ref.n}]</span>
              {safeUrl ? (
                <a
                  href={safeUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex min-w-0 items-center gap-1 break-words text-accent-ink hover:underline"
                >
                  <span className="min-w-0 break-words">{title}</span>
                  <Icon name="arrowUpRight" size={12} className="shrink-0" />
                </a>
              ) : canJump ? (
                <button
                  type="button"
                  onClick={() => onJump(artifactAnchor(ref.n))}
                  className="min-w-0 break-words text-left text-accent-ink hover:underline"
                >
                  {title}
                </button>
              ) : (
                <span className="min-w-0 break-words text-ink">{title}</span>
              )}
              {ref.sharer && <span className="text-label text-ink-3">{ref.sharer}</span>}
              {ref.unreadable_reason && (
                <span className="text-label text-ink-3">
                  — {t("recording.artifact_unreadable", { reason: ref.unreadable_reason })}
                </span>
              )}
            </li>
          );
        })}
      </ul>
    </div>
  );
}
