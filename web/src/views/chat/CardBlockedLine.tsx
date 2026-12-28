// Under a card this page can't answer (#7497): why, and the one way to answer it here where there is one (Live link,
// the ⋯ menu's action). Once linked, the session's new row can approve, the card answers and this line goes. Off the
// first screen and the idle tier: Interactions.tsx loads it (lazyPage) with the first card that is blocked, its strings
// (`chat-cardblocked`) in the rest of the catalog. Also houses the body and footer of a card to read (#41220) so its
// strings and layout stay off the first screen too.
import { Suspense, useState } from "react";
import { t } from "../../i18n";
import { cardToRead } from "../../lib/answer-target";
import { errorText } from "../../lib/api";
import { attachLive } from "../../lib/attach-live";
import { engineName } from "../../lib/engine-names";
import { sessionCan } from "../../lib/format";
import { lazyPage } from "../../lib/lazy-page";
import { getSession, useStore } from "../../lib/store";
import { supervisorHeld } from "../../lib/supervisor-held";
import type { Interaction } from "../../lib/types";
import { Button, Loading, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { CardFold, CardText } from "./CardDetails";

const PermissionBody = lazyPage(() => import("./PermissionCard").then((m) => m.PermissionBody));

interface ReadQuestionBlock {
  header?: string;
  question: string;
  options: { label: string; description?: string }[];
}

/** Splits either multiple structured questions or the flattened multi-question text orcahost sends for locked apps
 *  ("1. Q\n• Choice — desc\n\n2. Q2\n• Choice") into structured blocks so the web card lays them out cleanly. */
function readQuestions(questions: Interaction["questions"]): ReadQuestionBlock[] {
  const qs = questions ?? [];
  if (qs.length > 1) {
    return qs.map((q) => ({ header: q.header, question: q.question, options: q.options ?? [] }));
  }
  if (qs.length === 1 && !(qs[0].options?.length) && qs[0].question.includes("\n")) {
    const blocks = qs[0].question.split(/\n{2,}/).map((b) => b.trim()).filter(Boolean);
    const parsed = blocks.map((block) => {
      const lines = block.split("\n").map((l) => l.trim()).filter(Boolean);
      const options: { label: string; description?: string }[] = [];
      const qLines: string[] = [];
      for (const line of lines) {
        if (line.startsWith("• ")) {
          const rest = line.slice(2);
          const sep = rest.indexOf(" — ");
          options.push(sep >= 0 ? { label: rest.slice(0, sep), description: rest.slice(sep + 3) } : { label: rest });
        } else {
          qLines.push(line);
        }
      }
      return { question: qLines.join("\n"), options };
    });
    if (parsed.length > 1 || parsed.some((p) => p.options.length > 0)) return parsed;
  }
  return qs.map((q) => ({ header: q.header, question: q.question, options: q.options ?? [] }));
}

function ReadChoices({ options }: { options: { label: string; description?: string }[] }) {
  return (
    <ul className="flex min-w-0 list-disc flex-col gap-1 pl-4 text-meta leading-snug text-ink">
      {options.map((o) => (
        <li key={o.label} className="[overflow-wrap:anywhere]">
          <span className="font-medium text-ink">{o.label}</span>
          {o.description && <span className="text-ink-2"> — {o.description}</span>}
        </li>
      ))}
    </ul>
  );
}

/** Title for a multi-question card to read (#41220), kept in this lazy chunk with `chat-cardblocked`. */
export function CardToReadMultiTitle() {
  return <>{t("chat-cardblocked.questions_title")}</>;
}

/** Read-only body of a permission its supervisor holds, or a request only another app takes the answer to (#41220): plan markdown, tool permission details,
 *  multi-question structured blocks, or single-question choices. */
export function CardToReadBody({ ix, fallback }: { ix: Interaction; fallback?: string }) {
  if (ix.kind === "plan") {
    return (
      <CardText
        id={`${ix.id}:plan`}
        title={t("chat-interactions.plan_title")}
        text={ix.plan ?? ""}
        look="markdown"
        lines={6}
        className="rounded-control bg-inset px-3 py-2.5 shadow-hairline"
      />
    );
  }
  if (ix.kind === "permission") {
    // no plain-language explanation is requested for a card its supervisor decides
    return <Suspense fallback={<Loading />}><PermissionBody ix={ix} complex={supervisorHeld(ix) ? false : undefined} /></Suspense>;
  }
  if (ix.kind === "question") {
    const blocks = readQuestions(ix.questions);
    if (blocks.length > 1) {
      const multiList = (
        <div className="flex min-w-0 flex-col gap-3">
          {blocks.map((b, i) => (
            <div key={i} className="flex min-w-0 flex-col gap-1">
              {b.header && <span className="text-submeta font-medium text-ink-3">{b.header}</span>}
              <p className="text-meta font-medium leading-snug text-ink whitespace-pre-wrap [overflow-wrap:anywhere]">{b.question}</p>
              {b.options.length > 0 && <ReadChoices options={b.options} />}
            </div>
          ))}
        </div>
      );
      return (
        <div className="rounded-control bg-inset px-3 py-2.5 shadow-hairline">
          <CardFold id={`${ix.id}:questions`} title={t("chat-cardblocked.questions_title")} whole={multiList}>{multiList}</CardFold>
        </div>
      );
    }
    const single = blocks[0];
    if (single && single.options.length > 0) {
      const choices = <ReadChoices options={single.options} />;
      return <CardFold id={`${ix.id}:choices`} title={single.question} whole={choices}>{choices}</CardFold>;
    }
    return null;
  }
  return fallback ? <p className="text-meta leading-snug break-words whitespace-pre-wrap text-ink-2">{fallback}</p> : null;
}

/** Footer for a card only another app takes the answer to (#41220): one clear line on where to answer, and Stop where
 *  interrupting the turn still works from here. */
export function CardToReadFooter({ ix }: { ix: Interaction }) {
  const canStop = useStore((s) => s.conn !== "offline" && sessionCan(getSession(ix.machine_id, ix.session_id), "interrupt"));
  const [stopping, setStopping] = useState(false);
  const stop = () => {
    setStopping(true);
    void import("../../lib/interrupt-agent")
      .then(({ interruptAgent }) => interruptAgent(ix.machine_id, ix.session_id))
      .then(() => { toast(t("chat-chatview.interrupted")); })
      .catch((e) => { toast(t("chat-chatview.interrupt_failed", { error: errorText(e) }), "error"); })
      .finally(() => { setStopping(false); });
  };
  const readApp = cardToRead(ix);
  return (
    <>
      <p data-card-to-read={readApp} role="status" className="flex min-w-0 flex-1 basis-56 items-start gap-1.5 text-label leading-snug text-ink-2">
        <Icon name="monitor" size={13} stroke={2.2} className="mt-0.5 shrink-0 text-ink-3" />
        <span className="min-w-0 [overflow-wrap:anywhere]">{t("chat-cardblocked.answer_in_app", { app: engineName(readApp ?? "") })}</span>
      </p>
      {canStop && (
        <Button size="sm" className="touch-hit shrink-0" busy={stopping} disabled={stopping} onClick={stop}>
          {t("chat-cardblocked.stop")}
        </Button>
      )}
    </>
  );
}

export function CardBlockedLine({ ix, block }: { ix: Interaction; block: "attach" | "computer" }) {
  const [linking, setLinking] = useState(false);
  const link = async () => {
    setLinking(true);
    try {
      await attachLive(ix);
    } finally {
      setLinking(false);
    }
  };
  return (
    <div data-card-blocked={block} role="status" className="mt-1 flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1.5 px-1 text-xs text-attention">
      <p className="min-w-0 flex-1 basis-64 [overflow-wrap:anywhere]">{t(ix.terminal_only && ix.kind === "screen" ? "chat-cardblocked.hooks_review" : ix.question_source_unavailable ? "chat-cardblocked.source_unavailable" : block === "attach" ? "chat-cardblocked.attach" : "chat-cardblocked.computer")}</p>
      {block === "attach" && (
        <Button size="sm" icon="link" busy={linking} disabled={linking} onClick={() => void link()}>
          {t("chat-chatview.attach")}
        </Button>
      )}
    </div>
  );
}
