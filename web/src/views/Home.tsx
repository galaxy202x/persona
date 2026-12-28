// Overview: the morning glance before work (docs/web/web.md "Overview"). One sentence of what got done since yesterday and
// what today holds; on the left the day as a story (cross-direction owner decisions when any wait, since yesterday, to follow
// up, today by the clock), on the right the computers, the tokens, the knowledge base and Persona's own running, with the
// extensions' cards; Arrange moves and hides those (lib/overview-cards.ts). Everything is read from what the hub already
// sends (lib/morning.ts).
import { Suspense, useEffect, useMemo, useRef, useState } from "react";
import { formatDate, t } from "../i18n";
import { tRich } from "../i18n/rich";
import { isPending, machineErrorText } from "../lib/add-computer";
import { api } from "../lib/api";
import { classifyConnection } from "../lib/connection-failure";
import { scoped, useScope, useScopedInteractions, useScopedMachines } from "../lib/current-assistant";
import { loadFeed, loadToday, useFeed, type TodayBody } from "../lib/feed";
import { feedCacheScope, scopedKey } from "../lib/feed-cache";
import { homeKey } from "../lib/folded-rows";
import { agentKey } from "../lib/pins";
import * as projection from "./overview/overview-actions";
import { homeTasks } from "../lib/home-tasks";
import { useDirectionOutlineLab } from "../lib/labs";
import { lazyPage } from "../lib/lazy-page";
import { disconnectExpected } from "../lib/machine-connection-state";
import { stampedHeaders, useChosenManager, useShownManager } from "../lib/manager-choice";
import {
  agendaRows,
  briefConversations,
  DISMISSED_RECAP_FAILURES_KEY,
  dismissRecapFailure,
  followRows,
  isActiveRecapFailure,
  latestBrief,
  readDismissedRecapFailures,
  recapRows,
} from "../lib/morning";
import { href, onLinkClick } from "../lib/router";
import type { Task } from "../lib/routines";
import { useScrollMemory } from "../lib/scroll-memory";
import { useFullAgentSessions } from "../lib/sessions";
import { useStore, withTaskRows } from "../lib/store";
import { useOverviewActions } from "./overview/use-overview-actions";
import { makeSessionLookup } from "../lib/todos";
import type { Machine } from "../lib/types";
import { usePublicUIPlacements } from "../lib/ui-placements-client";
import { NARROW, useMedia } from "../lib/viewport";
import { IconButton, Loading } from "../ui/atoms";
import { Icon } from "../ui/icons";
import { scrollBehavior } from "../ui/stream/motion";
import { OverviewArrangeButton } from "./extensions/ExtensionPlaces";
import { OVERVIEW_HEADER_CLASS, OverviewHeadlineAtom } from "./overview-atoms";
import { projectOverviewHeader } from "./overview-header-placements";
import { OverviewBody, type OverviewSections } from "./OverviewBody";
// Keep the existing routines chunk in its original position in the first-screen preload map.
import { Computers, Knowledge, PersonaRunning, Tokens } from "./overview/MorningSystem";
import { Today, Yesterday } from "./overview/MorningStory";
import { AttentionCard } from "./overview/attention/AttentionCard.lazy";

// With its Labs switch on, the direction question outline (#38708) replaces the follow-up list and the Top-N digest.
const OverviewOutline = lazyPage(() => import("../pages/direction-outline/OverviewOutline").then((m) => m.default));
// Without the outline lab, Overview keeps the follow-up list and the Top-N digest it had before the outline.
const FollowUps = lazyPage(() => import("./overview/MorningStory").then((m) => m.FollowUps));
const OverviewDigest = lazyPage(() => import("./overview/digest/OverviewDigest").then((m) => m.OverviewDigest));
const SupervisorProgress = lazyPage(() => import("./overview/SupervisorProgress").then((m) => m.default));

const OverviewRequests = lazyPage(() => import("./overview/OverviewRequests").then((m) => m.default));
const OverviewNeedsYouDecisions = lazyPage(() => import("./OverviewNeedsYouDecisions").then((m) => m.default));
const DecisionRevalidationGroup = lazyPage(() => import("./OverviewNeedsYouDecisions").then((m) => m.DecisionRevalidationGroup));

function greeting(now: Date) {
  const h = now.getHours();
  return h < 5 ? t("home.greeting_late") : h < 11 ? t("home.greeting_morning") : h < 13 ? t("home.greeting_noon") : h < 18 ? t("home.greeting_afternoon") : t("home.greeting_evening");
}

/** The assistant's routines (GET /assistant/tasks), read when Overview opens or the assistant changes, and every five minutes after. */
function useRoutines(manager: string, headerManager: string | undefined): Task[] | null {
  const [state, setState] = useState<{ manager: string; tasks: Task[] | null }>({ manager, tasks: null });
  useEffect(() => {
    let alive = true;
    const read = () => void api<{ tasks: Task[] }>("/assistant/tasks", { headers: stampedHeaders(headerManager) }).then(
      (r) => { if (alive) setState({ manager, tasks: r.tasks ?? [] }); },
      () => { if (alive) setState((cur) => (cur.manager === manager ? { manager, tasks: cur.tasks ?? [] } : { manager, tasks: [] })); },
    );
    read();
    const every = setInterval(read, 5 * 60_000);
    return () => {
      alive = false;
      clearInterval(every);
    };
  }, [manager, headerManager]);
  return state.manager === manager ? state.tasks : null;
}

export function Home({ onToggleSidebar }: { onToggleSidebar: () => void }) {
  const overview = useOverviewActions(projection)!;
  const { now: nowMs, sessions, todos, cards, dialogs, current, quiet, recheck, count: needs, loading, error } = overview;
  const now = new Date(nowMs);
  const machines = useScopedMachines();
  const taskScope = useScope("installed");
  const shown = useShownManager();
  const chosen = useChosenManager();
  const completeTaskSessions = useFullAgentSessions(taskScope.several);
  const taskSessions = taskScope.several ? scoped(completeTaskSessions.sessions, taskScope) : sessions;
  const interactions = useScopedInteractions();
  const taskRows = useStore((s) => s.taskRows);
  const routines = useRoutines(shown, chosen ?? undefined);
  const main = useStore((s) => s.assistant?.main);
  const directionOutlineOn = useDirectionOutlineLab();

  // the briefing routines' chats hold this morning's brief; the main chat holds today's card (made on the first ask)
  const briefChats = useMemo(() => briefConversations(routines ?? []), [routines]);
  const briefKey = briefChats.join("\n");
  useEffect(() => {
    for (const c of briefKey ? briefKey.split("\n") : []) void loadFeed(c);
  }, [briefKey]);
  useEffect(() => {
    if (main) void loadToday(main);
  }, [main]);
  const feeds = useFeed((s) => s.feeds);
  const brief = latestBrief(briefChats.map((c) => feeds[c]), now.getTime());
  const todayDate = now.toLocaleDateString("sv");
  const today = (main ? feeds[main] : undefined)?.findLast((it) => it.kind === "today" && (it.body as TodayBody | undefined)?.date === todayDate)?.body as TodayBody | undefined;

  // Leave the morning's follow-up places for other work, even when a decision is also due today.
  const tasks = useMemo(() => {
    const handled = new Set([...current, ...quiet, ...recheck].map((todo) => todo.id));
    const waiting = new Set([...dialogs.map(agentKey), ...cards.flatMap((ix) => [homeKey(ix), agentKey(ix)])]);
    const pending = new Set(cards.map((ix) => ix.id));
    const lookup = withTaskRows(makeSessionLookup(taskSessions), taskRows);
    return homeTasks(todos, lookup, Number.MAX_SAFE_INTEGER).rows.filter(({ todo }) =>
      !handled.has(todo.id) && !todo.view?.asks?.some((a) => a.interaction && pending.has(a.interaction)) &&
      !todo.agents?.some((a) => !a.released_at && waiting.has(agentKey(a))));
  }, [todos, taskSessions, taskRows, cards, dialogs, current, quiet, recheck]);
  const dismissBaseKey = scopedKey(feedCacheScope(), "overview.dismissed_recap_failures") ?? DISMISSED_RECAP_FAILURES_KEY;
  const dismissStorageKey = chosen ? `${dismissBaseKey}:${chosen}` : dismissBaseKey;
  const [dismissedState, setDismissedState] = useState<{ key: string; map: Record<string, number> }>(() => ({
    key: dismissStorageKey,
    map: readDismissedRecapFailures(nowMs, dismissStorageKey),
  }));
  const dismissed = useMemo(
    () => (dismissedState.key === dismissStorageKey ? dismissedState.map : readDismissedRecapFailures(Date.now(), dismissStorageKey)),
    [dismissedState, dismissStorageKey],
  );
  useEffect(() => {
    setDismissedState((cur) => (cur.key === dismissStorageKey ? cur : { key: dismissStorageKey, map: readDismissedRecapFailures(Date.now(), dismissStorageKey) }));
  }, [dismissStorageKey]);
  const dismissedSet = useMemo(() => new Set(Object.keys(dismissed)), [dismissed]);
  const handleDismiss = (key: string) => setDismissedState((cur) => {
    const base = cur.key === dismissStorageKey ? cur.map : readDismissedRecapFailures(Date.now(), dismissStorageKey);
    return { key: dismissStorageKey, map: dismissRecapFailure(base, key, Date.now(), dismissStorageKey) };
  });

  const recap = useMemo(() => recapRows(brief, today, routines ?? [], dismissedSet), [brief, today, routines, dismissedSet]);
  const follow = useMemo(() => followRows(tasks, now), [tasks, todayDate]); // eslint-disable-line react-hooks/exhaustive-deps -- by the day
  const agenda = agendaRows(today, todos, routines ?? [], now);

  const scroller = useRef<HTMLDivElement>(null);
  useScrollMemory(scroller, "/overview");
  const { target, link } = useStoryJumps(scroller, directionOutlineOn);
  const [arranging, setArranging] = useState(false);
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW);
  const overviewHeaderPlacement = useMemo(
    () => projectOverviewHeader(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );

  const done = recap.filter((r) => r.ok).length;
  // switched-off, later-recovered, or dismissed failures stay in the list as history, not ones to see to now
  const failed = recap.filter(isActiveRecapFailure).length;
  const meetings = agenda.filter((r) => r.kind === "meeting").length;
  const pressing = failed > 0 || needs > 0 || follow.rows.some((r) => !r.waitHeld && (r.due === "today" || r.due === "overdue"));
  // the page's light takes the colour of what matters most this morning: something to see to, else all calm
  const glow = pressing ? "var(--attention)" : "var(--green)";

  const sections: OverviewSections = {
    computers: machines.length > 0 && <Computers machines={machines} offlineText={offlineLine} />,
    tokens: <Tokens />,
    knowledge: <Knowledge />,
    persona: <PersonaRunning routines={routines} now={now} />,
  };

  return (
    <div className="flex h-full flex-col" style={{ background: `radial-gradient(1000px 360px at 8% -10%, color-mix(in srgb, ${glow} 12%, transparent), transparent 72%)` }}>
      <header className={OVERVIEW_HEADER_CLASS}>
        {/* keeps the sidebar reachable on narrow Overview screens */}
        <IconButton icon="sidebar" label={t("home.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
        <span className="flex-1" />
        <a
          data-overview-notifications-link
          data-ui-protected="true"
          href={href({ name: "inbox", view: "history" })}
          onClick={(e) => onLinkClick(e, { name: "inbox", view: "history" })}
          className="inline-flex h-8 items-center gap-1.5 rounded-control bg-field px-2.5 text-label font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink"
        >
          <Icon name="bell" size={14} stroke={2.1} className="shrink-0" />
          <span>{t("notifications.entry_link")}</span>
        </a>
        <OverviewArrangeButton on={arranging} onClick={() => setArranging((on) => !on)} />
      </header>
      <div ref={scroller} className="min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto flex max-w-6xl flex-col px-5 pt-2 pb-16 sm:px-10">
          <Headline link={link} greeting={greeting(now)} date={now} done={done} meetings={meetings} follow={follow.rows.length} failed={failed} needs={needs} loading={loading || error} />
          {recheck.length > 0 && (
            <div className="mb-5">
              <Suspense fallback={<Loading />}>
                <DecisionRevalidationGroup todos={recheck} interactions={interactions} />
              </Suspense>
            </div>
          )}
          {directionOutlineOn && (
            <div data-overview-outline className="pb-10">
              <Suspense fallback={null}><OverviewOutline /></Suspense>
            </div>
          )}
          <div className="grid gap-x-10 gap-y-10 lg:grid-cols-5">
            <div className="flex min-w-0 flex-col gap-10 lg:col-span-3">
              {/* with the outline on it is drawn for Follow all too: with nothing waiting it still leads to every to-do */}
              {(needs > 0 || loading || error || (directionOutlineOn && overviewHeaderPlacement.showFollowAll)) && (
                <div {...target("needs")}>
                  <Suspense fallback={<Loading />}>
                    <OverviewRequests overview={overview} showFollowAll={overviewHeaderPlacement.showFollowAll} outline={directionOutlineOn}>
                      {current.length > 0 && <OverviewNeedsYouDecisions todos={current} interactions={interactions} />}
                    </OverviewRequests>
                  </Suspense>
                </div>
              )}
              {quiet.length > 0 && (
                <Suspense fallback={<Loading />}>
                  <OverviewNeedsYouDecisions quiet todos={quiet} interactions={interactions} />
                </Suspense>
              )}
              <div {...target("yesterday")}><Yesterday rows={recap} fromBrief={Boolean(brief)} now={now} onDismiss={handleDismiss} /></div>
              {!directionOutlineOn && (
                <div {...target("follow")}>
                  <Suspense fallback={<Loading />}>
                    <FollowUps rows={follow.rows} moreOverdue={follow.moreOverdue} showFollowAll={overviewHeaderPlacement.showFollowAll} />
                  </Suspense>
                </div>
              )}
              <div {...target("today")}><Today rows={agenda} now={now} /></div>
            </div>
            <div className="@container flex min-w-0 flex-col gap-10 lg:col-span-2 lg:border-l lg:border-line lg:pl-10">
              <OverviewBody editing={arranging} onDone={() => setArranging(false)} sections={sections} />
            </div>
          </div>
          <Suspense fallback={null}><SupervisorProgress /></Suspense>
          {!directionOutlineOn && <Suspense fallback={null}><OverviewDigest /></Suspense>}
          <Suspense fallback={null}>
            <AttentionCard />
          </Suspense>
        </div>
      </div>
    </div>
  );
}

type StorySection = "needs" | "yesterday" | "follow" | "today";

// Keep the targets outside Suspense so a jump also reaches a section that is still loading.
function useStoryJumps(scroller: React.RefObject<HTMLDivElement | null>, outline: boolean) {
  const [highlight, setHighlight] = useState<StorySection>();
  const timer = useRef<number>(undefined);
  useEffect(() => () => window.clearTimeout(timer.current), []);

  const target = (name: StorySection) => ({
    id: `overview-${name}`,
    tabIndex: -1,
    className: "scroll-mt-4 rounded-card outline-offset-4" + (highlight === name ? " outline-2 outline-accent/50" : ""),
  });

  // Inline links wrap like the original sentence, even halfway through a translated phrase.
  function link(name: StorySection, label: React.ReactNode, className = "") {
    const todos = name === "follow" && outline;
    const hash = `#overview-${name}`;
    return (
      <a
        href={todos ? href({ name: "todos" }) : href({ name: "home" }) + hash}
        className={`hover:underline focus-visible:underline ${className}`}
        onKeyDown={(e) => {
          if (e.key !== " ") return;
          e.preventDefault();
          if (!e.repeat) e.currentTarget.click();
        }}
        onClick={(e) => {
          const section = scroller.current?.querySelector<HTMLElement>(hash);
          if (todos || (!section && name === "follow")) return onLinkClick(e, { name: "todos" });
          if (!section || e.metaKey || e.ctrlKey || e.shiftKey) return;
          e.preventDefault();
          section.focus({ preventScroll: true });
          section.scrollIntoView({ block: "start", behavior: scrollBehavior() });
          window.clearTimeout(timer.current);
          setHighlight(name);
          timer.current = window.setTimeout(() => setHighlight(undefined), 1500);
        }}
      >
        {label}
      </a>
    );
  }
  return { target, link };
}

/** The page's sentence: what got done since yesterday, today's meetings and what to follow up (the numbers in their
 *  colours), or a calm start; with current requests first and failed work below. */
function Headline({ link, greeting, date, done, meetings, follow, failed, needs, loading }: {
  link: ReturnType<typeof useStoryJumps>["link"];
  greeting: string; date: Date; done: number; meetings: number; follow: number; failed: number; needs: number; loading: boolean;
}) {
  const n = (count: number, tone: string) => <span className={tone}>{count}</span>;
  const parts = [
    needs > 0 && link("needs",
      <span className="text-status-needs-ink">
        <span aria-hidden className="mr-1.5 inline-block size-1.5 rounded-full bg-status-needs align-middle" />
        {t("overview-morning.needs", { count: needs })}
      </span>
    ),
    done > 0 && link("yesterday", tRich("overview-morning.head_done", { count: done, n: n(done, "text-green") })),
    meetings > 0 && link("today", tRich("overview-morning.head_meetings", { count: meetings, n: n(meetings, "text-accent") })),
    follow > 0 && link("follow", tRich("overview-morning.head_follow", { count: follow, n: n(follow, "text-attention") })),
  ].filter((x) => x !== false);
  return (
    <OverviewHeadlineAtom
      eyebrow={<>{greeting} · {formatDate(date, { month: "long", day: "numeric", weekday: "long" })}</>}
      headline={
        parts.length
          ? parts.map((p, i) => <span key={i}>{i > 0 && t("overview-morning.head_separator")}{p}</span>)
          : loading
            ? t("lib-state-labels.needs_you")
            : t("overview-morning.head_quiet")
      }
      footnote={
        failed > 0 ? link("yesterday",
          <>
            <Icon name="x" size={13} stroke={2.6} className="text-red" />{t("overview-morning.failed", { count: failed })}
          </>,
          "mt-3 inline-flex items-center gap-1.5 text-meta text-ink-2",
        ) : undefined
      }
    />
  );
}

/** An offline computer's line (#4038): waiting to be confirmed, the hub's error_code in our words, a planned restart,
 *  then the plain reason from the error text (#3633); else the raw error or "Offline". */
export function offlineLine(m: Machine): string {
  if (isPending(m)) return t("machines.never_connected");
  const coded = machineErrorText(m.error_code);
  if (coded) return coded;
  if (disconnectExpected(m)) return t("machines.waiting_node");
  return classifyConnection(m)?.title ?? (m.error || t("home.offline"));
}
