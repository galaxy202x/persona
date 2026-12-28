import type { TodoWorkspace, TodoWorkspaceItem } from './TodoWorkspace';
import { Wire } from './Wire';

class PlanPatch {
  due_at?: string | null;
  due_date?: string;
  remind_at?: string | null;
  priority?: string;
  project?: string;
}

function dayKey(value: number): string {
  const d=new Date(value);
  return d.getFullYear()+'-'+String(d.getMonth()+1).padStart(2,'0')+'-'+String(d.getDate()).padStart(2,'0');
}

export class PhoneTodoPlan {
  hasDue: boolean = false;
  allDay: boolean = true;
  due: number = 0;
  hasReminder: boolean = false;
  reminder: number = 0;
  priority: string = '';
  project: string = '';

  static from(todo: TodoWorkspaceItem, now: number = Date.now()): PhoneTodoPlan {
    const p=new PhoneTodoPlan(), tomorrow=new Date(now), hour=new Date(now);
    tomorrow.setDate(tomorrow.getDate()+1); tomorrow.setHours(18,0,0,0);
    hour.setHours(hour.getHours()+1,0,0,0);
    p.due=tomorrow.getTime();
    if (Number.isFinite(todo.due)) {
      p.hasDue=true; p.allDay=!todo.dueAt; const time=new Date(todo.due);
      if (p.allDay) time.setHours(18,0,0,0);
      p.due=time.getTime();
    }
    const reminder=Date.parse(Wire.text(todo.data(),'remind_at'));
    p.hasReminder=Number.isFinite(reminder); p.reminder=p.hasReminder ? reminder : hour.getTime();
    p.priority=todo.priority==='normal' ? '' : todo.priority; p.project=todo.project;
    return p;
  }

  copy(): PhoneTodoPlan {
    const p=new PhoneTodoPlan();
    p.hasDue=this.hasDue; p.allDay=this.allDay; p.due=this.due; p.hasReminder=this.hasReminder;
    p.reminder=this.reminder; p.priority=this.priority; p.project=this.project; return p;
  }

  changeFrom(saved: PhoneTodoPlan, fields: string[]): Record<string,Object> {
    const patch=new PlanPatch();
    if (fields.includes('due') && (this.hasDue!==saved.hasDue || this.hasDue &&
      (this.allDay!==saved.allDay || (this.allDay ? dayKey(this.due)!==dayKey(saved.due) : this.due!==saved.due)))) {
      if (!this.hasDue) patch.due_at=null;
      else if (this.allDay) patch.due_date=dayKey(this.due);
      else patch.due_at=new Date(this.due).toISOString();
    }
    if (fields.includes('remind') && (this.hasReminder!==saved.hasReminder || this.hasReminder && this.reminder!==saved.reminder))
      patch.remind_at=this.hasReminder ? new Date(this.reminder).toISOString() : null;
    if (fields.includes('priority') && this.priority!==saved.priority) patch.priority=this.priority;
    if (fields.includes('project') && this.project!==saved.project) patch.project=this.project;
    return Wire.parse(JSON.stringify(patch));
  }
}

export function todoDetailPatchAccepted(request: Record<string,Object>, row: Record<string,Object>): boolean {
  const fields=Object.keys(request).filter((key:string) => key!=='expected_version');
  return fields.length>0 && fields.every((key: string): boolean => {
    const want=Wire.text(request,key), actual=Wire.text(row,key);
    if (key==='due_at' && !want) return !actual && !Wire.text(row,'due_date');
    if (key==='due_date') return want===actual && !Wire.text(row,'due_at');
    if (key==='due_at' || key==='remind_at') return want ? Date.parse(want)===Date.parse(actual) : !actual;
    return want===actual || key==='priority' && (!want || want==='normal') && (!actual || actual==='normal');
  });
}

// Compare only the fields the user changed. A due date and a timed deadline
// represent the same choice, even when the two devices used different keys.
export function todoInlineChanges(base: TodoWorkspaceItem, latest: TodoWorkspaceItem,
  intent: Record<string, Object>): Record<string, Object> | undefined {
  const before=base.data(), live=latest.data(), patch: Record<string, Object>={};
  before['title']=base.title;
  live['title']=latest.title;
  for (const key of Object.keys(intent)) {
    const edit=Wire.payload([key],[intent[key]]);
    if (todoDetailPatchAccepted(edit,live) || todoDetailPatchAccepted(edit,before)) continue;
    const previous=(key==='due_date' || key==='due_at') ? (base.dueDate ? 'due_date' : 'due_at') : key;
    if (!todoDetailPatchAccepted(Wire.payload([previous],[before[previous]]),live)) return undefined;
    patch[key]=intent[key];
  }
  return patch;
}

@ObservedV2
export class PhoneTodoDetailEditor {
  @Trace title: string = '';
  @Trace plan: PhoneTodoPlan = new PhoneTodoPlan();
  @Trace unavailable: string[] = [];
  @Trace reviewFields: string[] = [];
  @Trace askVerdict: string = '';
  @Trace askSummary: string = '';
  @Trace askRecommend: string = '';
  private key: string = '';
  private revision: number = 0;
  private titleOrigin: TodoWorkspaceItem | undefined;
  private planOrigin: TodoWorkspaceItem | undefined;
  private titleTouched: boolean = false;
  private titleFocused: boolean = false;
  private titleInFlight: boolean = false;
  private pending: string[] = [];
  private running: Promise<void> | undefined;
  private timer: number = -1;

  reset(): void {
    this.revision++; clearTimeout(this.timer); this.timer=-1; this.running=undefined; this.pending=[];
    this.key=''; this.title=''; this.titleOrigin=undefined; this.titleTouched=false; this.titleFocused=false;
    this.titleInFlight=false;
    this.planOrigin=undefined; this.reviewFields=[];
    this.unavailable=[]; this.plan=new PhoneTodoPlan();
    this.askVerdict=''; this.askSummary=''; this.askRecommend='';
  }

  private editKey(workspace: TodoWorkspace): string {
    if (typeof workspace.inlineEditKey === 'function') return workspace.inlineEditKey();
    const row = workspace.selected;
    return JSON.stringify([row.manager, row.id]);
  }

  private editOrigin(workspace: TodoWorkspace): TodoWorkspaceItem {
    if (typeof workspace.inlineEditOrigin === 'function') return workspace.inlineEditOrigin();
    return workspace.selected;
  }

  private advancePlanOrigin(workspace: TodoWorkspace, origin: TodoWorkspaceItem, active: readonly string[]): TodoWorkspaceItem {
    if (typeof workspace.advanceInlinePlanOrigin === 'function') return workspace.advanceInlinePlanOrigin(origin, active);
    return this.editOrigin(workspace);
  }

  private matchesSelected(workspace: TodoWorkspace, expectedKey: string = this.key): boolean {
    return !!expectedKey && this.editKey(workspace) === expectedKey;
  }

  sync(workspace: TodoWorkspace): void {
    const row=workspace.selected, key=this.editKey(workspace);
    if (this.key!==key) { this.reset(); this.key=key; }
    this.askVerdict = row.askVerdict();
    this.askSummary = row.askSummary();
    this.askRecommend = row.askRecommend();
    const updateTitle=!this.titleFocused && !this.titleTouched && !this.pending.includes('title') && !this.running;
    const updatePlan=!this.pending.length && !this.running && !this.reviewFields.length;
    if (!updateTitle && !updatePlan) return;
    const origin=this.editOrigin(workspace);
    if (updateTitle) {
      this.title=row.title; this.titleOrigin=origin;
    }
    if (updatePlan) {
      this.plan=PhoneTodoPlan.from(row); this.planOrigin=origin;
    }
  }

  focus(workspace: TodoWorkspace): void {
    this.sync(workspace); this.titleFocused=true;
  }

  type(value: string): void { this.title=value; this.titleTouched=true; }

  commitTitle(workspace: TodoWorkspace): void {
    if (!this.matchesSelected(workspace)) { this.sync(workspace); return; }
    this.titleFocused=false;
    if (!this.titleTouched) { this.sync(workspace); return; }
    this.titleTouched=false;
    const value=this.title.trim(), current=workspace.selected.title;
    if (!value) {
      if (!this.titleInFlight) { this.title=current; this.titleOrigin=this.editOrigin(workspace); }
      return;
    }
    // Keep a revert back to A queued while a prior title edit B is still in flight;
    // otherwise B wins when it settles and the revert is dropped.
    if (!this.titleInFlight && (value===current || value===this.titleOrigin?.title)) {
      this.pending=this.pending.filter((field: string) => field!=='title');
      this.title=current; this.titleOrigin=this.editOrigin(workspace);
      return;
    }
    this.title=value; this.queue(workspace,'title',0);
  }

  change(workspace: TodoWorkspace, value: PhoneTodoPlan, field: string, origin?: TodoWorkspaceItem): void {
    if (!this.matchesSelected(workspace)) { this.sync(workspace); return; }
    if (!workspace.detailEditable() || this.unavailable.includes(field) || this.reviewFields.length) return;
    if (origin && !this.pending.length && !this.running) this.planOrigin=origin;
    this.plan=value;
    this.queue(workspace,field,field==='project' ? 0 : 400);
  }

  resolvePlan(workspace: TodoWorkspace, keep: boolean): void {
    if (!this.reviewFields.length || !this.matchesSelected(workspace) || this.running || !workspace.detailEditable()) return;
    const fields=this.reviewFields;
    this.reviewFields=[];
    if (!keep) { this.sync(workspace); workspace.error=''; return; }
    // Only an explicit choice may retry, still conditioned on the reviewed fields.
    for (const field of fields) this.queue(workspace,field,0);
  }

  private queue(workspace: TodoWorkspace, field: string, delay: number): void {
    if (!this.pending.includes(field)) this.pending=this.pending.concat([field]);
    const revision=this.revision;
    clearTimeout(this.timer); this.timer=setTimeout(() => {
      if (revision!==this.revision) return;
      this.flush(workspace).catch(() => {});
    },delay);
  }

  async finish(workspace: TodoWorkspace): Promise<void> {
    this.commitTitle(workspace);
    await this.flush(workspace);
  }

  async flush(workspace: TodoWorkspace): Promise<void> {
    const revision=this.revision;
    if (this.running) {
      while (this.running && revision===this.revision) {
        await this.running;
      }
      if (revision===this.revision && this.pending.length) await this.flush(workspace);
      return;
    }
    clearTimeout(this.timer); this.timer=-1;
    if (!this.pending.length) return;
    const targetKey=this.key;
    if (!this.matchesSelected(workspace, targetKey)) {
      this.sync(workspace);
      return;
    }
    const fields=this.pending, title=this.title.trim(), next=this.plan.copy();
    this.pending=[];
    const run=this.saveFields(workspace,fields,next,title,revision,targetKey); this.running=run;
    try { await run; } finally {
      if (this.running===run) {
        this.running=undefined;
        if (revision===this.revision) {
          if (!this.matchesSelected(workspace, targetKey)) this.sync(workspace);
          else if (this.pending.length) await this.flush(workspace);
          else this.sync(workspace);
        }
      }
    }
  }

  private async saveFields(workspace: TodoWorkspace, fields: string[], plan: PhoneTodoPlan, title: string, revision: number, targetKey: string): Promise<void> {
    // Independent PATCHes keep a renamed KB project from preventing a title or due-date save.
    for (const part of [['title'],['due','remind','priority'],['project']]) {
      if (revision!==this.revision || !this.matchesSelected(workspace, targetKey) || !workspace.detailEditable()) return;
      const active=part.filter((name: string) => fields.includes(name));
      if (!active.length) continue;
      const isTitle=active[0]==='title';
      const selected=isTitle ? this.titleOrigin : this.planOrigin;
      if (!selected) return;
      if (isTitle && (!title || title === selected.title)) continue;
      const body: Record<string, Object> = isTitle
        ? Wire.payload(['title'], [title])
        : plan.changeFrom(PhoneTodoPlan.from(selected), active);
      if (!Object.keys(body).length) continue;
      if (isTitle) this.titleInFlight=true;
      const submittedKeys: string[] = [];
      const shouldRetainTitle = isTitle
        ? (): boolean => revision === this.revision && this.title.trim() === title
        : undefined;
      let ok=false;
      try {
        ok=await workspace.updateInlineDetail(selected, body, submittedKeys, shouldRetainTitle);
      } finally {
        if (isTitle && revision===this.revision) this.titleInFlight=false;
      }
      if (revision!==this.revision || !this.matchesSelected(workspace, targetKey)) return;
      if (ok && isTitle) this.titleOrigin=this.editOrigin(workspace);
      if (ok && !isTitle) {
        if (typeof workspace.advanceInlinePlanOrigin !== 'function') {
          this.planOrigin=this.editOrigin(workspace);
        } else if (submittedKeys.length) {
          // Advance only fields actually submitted in the wire PATCH (post-todoInlineChanges),
          // so fields omitted or pruned as already matching remote never rebase planOrigin.
          const submitted: string[] = [];
          if (submittedKeys.includes('due_at') || submittedKeys.includes('due_date')) submitted.push('due');
          if (submittedKeys.includes('remind_at')) submitted.push('remind');
          if (submittedKeys.includes('priority')) submitted.push('priority');
          if (submittedKeys.includes('project')) submitted.push('project');
          if (submitted.length) this.planOrigin=this.advancePlanOrigin(workspace, selected, submitted);
        }
      }
      if (!ok && !isTitle && ['request_updated','failed','offline'].includes(workspace.error)) {
        // A newer pick can arrive during GET. Never drain it as an implicit
        // overwrite using the very baseline that caused the rejection.
        const held=active.concat(this.pending.filter((field:string) => field!=='title'));
        this.pending=this.pending.filter((field:string) => field==='title');
        const changed=this.plan.changeFrom(PhoneTodoPlan.from(selected),held);
        this.reviewFields=['due','remind','priority','project'].filter((field:string) => {
          if (field==='due') return Wire.has(changed,'due_at') || Wire.has(changed,'due_date');
          return Wire.has(changed,field==='remind' ? 'remind_at' : field);
        });
        this.planOrigin=this.editOrigin(workspace);
        return;
      }
      if (!ok && workspace.error==='todo_detail_unsupported') this.unavailable=this.unavailable.concat(active);
      if (!ok && (workspace.writeState==='pending' || workspace.writeState==='unknown' || workspace.error==='permission_denied')) return;
    }
  }
}
