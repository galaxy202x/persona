import { useEffect, useId, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { DisclosureBody, DisclosureHeader } from "../../ui/DisclosureSection";
import { TabPanel, Tabs } from "../../ui/Tabs";

export type DetailTab = "overview" | "progress";

interface Sections {
  tab?: DetailTab;
  onTab: (tab: DetailTab) => void;
  progressCount: number;
  parent: boolean;
  decisionCount: number;
  decisionFormOpen: boolean;
  header: ReactNode;
  /** The at-a-glance card and its Story as-of / evidence summary. */
  glance: ReactNode;
  /** Optional live Task Story flow, using the same keyed Journey as the narrative. */
  storyDiagram?: ReactNode;
  /** Failures and pending questions, above every tab. */
  attention: ReactNode;
  stage: ReactNode;
  progress: ReactNode;
  /** Material Journey history; raw conversation rounds remain in progress. */
  storyHistory: ReactNode;
  wait: ReactNode;
  blockers: ReactNode;
  blocks: ReactNode;
  communication: ReactNode;
  sources: ReactNode;
  /** Criteria first, with their origin material folded inside the section. */
  brief: ReactNode;
  agents: ReactNode;
  externalRun: ReactNode;
  decisions: ReactNode;
  notes: ReactNode;
  images: ReactNode;
  quickAdd: ReactNode;
  relations: ReactNode;
  history: ReactNode;
  events: ReactNode;
  /** When it was made and last changed; the default layout's last line. */
  dates: ReactNode;
}

// Both layouts use the same controls and drafts. The Story keeps current facts, asks, criteria,
// folded decisions and material history in one order. Progress remains the raw-log level below it.
export function TaskDetailSections(s: Sections) {
  const idBase = useId();
  const [decisionsOpen, setDecisionsOpen] = useState(s.decisionFormOpen);
  useEffect(() => {
    if (s.decisionFormOpen) setDecisionsOpen(true);
  }, [s.decisionFormOpen]);
  const toggleExpanded = () => setDecisionsOpen((open) => !open);
  const decisions = s.decisions && <div data-task-story-prior-decisions>
    <DisclosureHeader open={decisionsOpen} onToggle={toggleExpanded}
      controls={`${idBase}-story-decisions`} testId="task-story-decisions-toggle"
      className="flex min-h-9 w-full min-w-0 items-center gap-2 text-meta font-medium text-ink pointer-coarse:min-h-11">
      {t("task-story.prior_decisions", { count: s.decisionCount })}
    </DisclosureHeader>
    <DisclosureBody open={decisionsOpen} id={`${idBase}-story-decisions`}>
      {s.decisions}
    </DisclosureBody>
  </div>;
  const story = (s.brief || s.decisions || s.storyHistory) && <div data-task-story-scene className="flex flex-col gap-3">
    {s.brief}
    {decisions}
    {s.storyHistory}
  </div>;
  if (!s.tab) return (
    <div className="tasks-core-detail-body">
      {s.header}{s.notes}{s.glance}{s.attention}{s.storyDiagram}{story}{s.progress}{s.wait}{s.blockers}{s.blocks}{s.communication}
      {s.sources}{s.agents}{s.externalRun}{s.images}
      {s.quickAdd}{s.relations}{s.history}{s.events}{s.dates}
    </div>
  );
  const work = (s.agents || s.sources || s.externalRun) && <>
    {s.agents}
    {s.sources}
    {s.externalRun}
  </>;
  return (
    <div className="tasks-core-detail-body task-detail-tabs">
      {s.header}
      {s.notes}
      {s.glance}
      {s.attention}
      {s.storyDiagram}
      {story}
      <Tabs<DetailTab> label={t("tasks-core.detail_tabs")} idBase={idBase} value={s.tab} onChange={s.onTab}
        items={[
          { id: "overview", label: t("tasks-core.tab_overview") },
          { id: "progress", label: t("tasks-core.tab_progress"), count: s.progressCount },
        ]}
      />
      <TabPanel idBase={idBase} id="overview" hidden={s.tab !== "overview"}>
        <div className="task-overview-hints">
          {s.blockers}
          {s.communication}
        </div>
        <div className="task-detail-columns">
          {s.relations}
          {work && <div className="task-overview-side">{work}</div>}
        </div>
        {s.blocks}
        {s.images}
      </TabPanel>
      <TabPanel idBase={idBase} id="progress" hidden={s.tab !== "progress"}>
        {s.stage}
        {s.wait}
        {s.progress}
        {s.events}
        {s.history}
        {!s.stage && !s.wait && !s.events && !s.history && <p className="task-progress-empty text-meta text-ink-3">{t("tasks-core.no_progress")}</p>}
      </TabPanel>
    </div>
  );
}
