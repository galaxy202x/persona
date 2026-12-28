// The schedule form has no server revision token. Retain one comparison
// baseline per draft, including a parked draft, and merge every fresh read.
import { trimScheduleTag } from './ScheduleTags.ts';
import { validateCronExpression } from './CronSchedule.ts';

const RULE = ['repeat', 'at', 'time', 'weekdays', 'every_minutes', 'cron'];
const DELIVERY = ['push', 'session_id'];
const INDEPENDENT = ['title', 'prompt', 'enabled', 'tags', 'permission_mode'];

export interface ScheduleMerge {
  readonly baseline: Record<string, Object>;
  readonly adopt: string[];
  readonly conflicts: string[];
}

function same(field: string, left: Record<string, Object>, right: Record<string, Object>): boolean {
  const a = left[field], b = right[field];
  if (a === b) return true;
  if (field === 'at' && typeof a === 'string' && typeof b === 'string') return Date.parse(a) === Date.parse(b);
  if (field === 'cron' && typeof a === 'string' && typeof b === 'string') {
    const x = validateCronExpression(a), y = validateCronExpression(b);
    return x.valid && y.valid && x.normalized === y.normalized;
  }
  if ((field === 'title' || field === 'prompt') && typeof a === 'string' && typeof b === 'string') {
    return trimScheduleTag(a) === trimScheduleTag(b);
  }
  return Array.isArray(a) && Array.isArray(b) && JSON.stringify(a) === JSON.stringify(b);
}

export function mergeScheduleEdit(base: Record<string, Object>, local: Record<string, Object>,
  remote: Record<string, Object>): ScheduleMerge {
  const baseline: Record<string, Object> = {};
  const adopt: string[] = [], conflicts: string[] = [];
  const merge = (keys: string[]): void => {
    const entered = keys.some((key: string): boolean => !same(key, base, local));
    const changed = keys.some((key: string): boolean => !same(key, base, remote));
    const collision = entered && changed && keys.some((key: string): boolean => !same(key, local, remote));
    // Do not silently acknowledge a conflict on the next reconnect.
    if (collision) conflicts.push(keys[0]);
    for (const key of keys) {
      if (!entered && changed) adopt.push(key);
      const next = collision ? base : remote;
      if (next[key] !== undefined) baseline[key] = next[key];
    }
  };
  for (const key of INDEPENDENT) merge([key]);
  // Changing repeat invalidates fields of the previous mode. Within daily,
  // time and weekdays can still be merged independently.
  if (base['repeat'] !== local['repeat'] || base['repeat'] !== remote['repeat']) merge(RULE);
  else for (const key of RULE) merge([key]);
  // Choosing "asked" also clears a bound conversation.
  merge(DELIVERY);
  return { baseline, adopt, conflicts };
}

export function scheduleCreatePayload(fields: Record<string, Object>): Record<string, Object> {
  const body: Record<string, Object> = {};
  for (const field of Object.keys(fields)) {
    if (field === 'push' && fields['repeat'] === 'once' && fields['push'] === '') continue;
    if (field === 'tags' && !(fields['tags'] as string[]).length) continue;
    body[field] = fields[field];
  }
  return body;
}

export function scheduleEditPatch(base: Record<string, Object>, fields: Record<string, Object>): Record<string, Object> {
  const patch: Record<string, Object> = {};
  const changed = (key: string): void => {
    if (!same(key, fields, base)) patch[key] = fields[key];
  };
  for (const key of ['title', 'prompt', 'enabled', 'tags', 'push', 'repeat']) changed(key);
  if (fields['session_id'] === '' && base['session_id']) patch['session_id'] = '';
  const mode = fields['repeat'];
  if (mode === 'once') changed('at');
  if (mode === 'daily') { changed('time'); changed('weekdays'); }
  if (mode === 'interval') changed('every_minutes');
  if (mode === 'cron') changed('cron');
  // keepLegacyCronRule treats omitted cron as a request to keep the old rule.
  else if (base['repeat'] === 'cron') patch['cron'] = '';
  return patch;
}

// Compare only the intent that was submitted. Unedited server-owned fields
// may legitimately change between the last read and the receipt.
export function scheduleReceiptMatches(expected: Record<string, Object>, received: Record<string, Object>): boolean {
  return Object.keys(expected).every((key: string): boolean => same(key, expected, received));
}
