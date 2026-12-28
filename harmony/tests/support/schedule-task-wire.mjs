import assert from 'node:assert/strict';

// Supply the contract of schedule.go's editTaskRoute to client tests. The
// URL selects a saved task and the complete committed row is the receipt.
export function commitSchedule(tasks, path, method, body, createdId = 'new') {
  const base = '/api/v1/assistant/tasks';
  const create = method === 'POST';
  const id = create ? createdId : decodeURIComponent(path.slice(base.length + 1));
  assert.equal(method, create ? 'POST' : 'PUT');
  assert.equal(path, create ? base : base + '/' + encodeURIComponent(id));
  assert.equal('id' in body, false);
  const index = tasks.findIndex(task => task.id === id);
  assert.equal(index === -1, create);
  const old = tasks[index];
  const task = { ...old, ...structuredClone(body), id, next_run: '2027-01-01T17:00:00Z' };
  if (old?.repeat === 'cron' && !('cron' in body)) {
    task.repeat = 'cron';
    task.cron = old.cron;
  }
  if (task.repeat !== 'cron') delete task.cron;
  if (task.repeat !== 'daily') { delete task.time; delete task.weekdays; }
  if (task.repeat !== 'interval') delete task.every_minutes;
  if (!task.push) delete task.push;
  if (!task.session_id) delete task.session_id;
  if (!task.permission_mode) delete task.permission_mode;
  if (create) tasks.push(task);
  else tasks[index] = task;
  return { task: structuredClone(task) };
}
