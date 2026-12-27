import { expect, test } from 'bun:test';
import { componentPage, PageBridge } from './page-bridge.ts';
import { createElement, View, Section, Button, callback } from './components.ts';
import { useLoadEffect, useState } from './hooks.ts';
import { mount, type Renderer, type Snapshot } from './renderer.ts';
import type { Hub } from './index.ts';
const hub = {notify() {}} as unknown as Hub;

test('more than 512 asynchronous finite loads do not consume a lifetime loop budget', async () => {
  let completed = 0;
  function Root() {
    const [n, set] = useState(0);
    useLoadEffect(async signal => {
      if (n === 520) return;
      await new Promise(resolve => setTimeout(resolve, 1));
      if (!signal.aborted) {completed++; set(n + 1);}
    }, [n]);
    return createElement(View, {key: 'root', title: String(n)});
  }
  const renderer = mount(createElement(Root, {key: 'page'}), {authorize: () => true, limits: {pendingEffects: 1}});
  try {
    expect((await renderer.settle(new AbortController().signal, 1000)).view.title).toBe('520');
    expect(completed).toBe(520); expect(renderer.suspended).toBe(false);
  } finally {renderer.dispose();}
}, 2000);

test('snapshot event guards finite self-invalidation before awaiting an asynchronous callback', async () => {
  function Root() {
    const [n, set] = useState(0);
    useLoadEffect(() => {if (n) set(n + 1);}, [n]);
    return createElement(View, {key: 'root', children: createElement(Section, {key: 'main', children:
      createElement(Button, {key: 'write', title: 'Write', action: callback(async (_values, {signal}) => {
        set(1);
        await new Promise<void>((resolve, reject) => {
          const timer = setTimeout(resolve, 50);
          signal.addEventListener('abort', () => {clearTimeout(timer); reject(new Error('canceled'));}, {once: true});
        });
      })})})});
  }
  const bridge = new PageBridge({hot: componentPage(() => createElement(Root, {key: 'hot'}), {snapshotTimeoutMs: 25})}, hub);
  try {
    const first = await bridge.call('mount', {session: 'loop', transport: 'snapshot', params: {contribution: 'hot'}}) as Snapshot;
    const started = performance.now();
    await expect(bridge.call('event', {session: 'loop', ticket: 'host', interaction: {generation: first.generation, version: first.version, eventId: 'once', key: 'write', actionId: (first.view.sections[0].items[0] as any).action.id, values: {}}})).rejects.toThrow(/work limit|timeout/);
    expect(performance.now() - started).toBeLessThan(100);
  } finally {bridge.close();}
});

test('recovery that synchronously suspends itself cannot return success', async () => {
  for (const transport of ['stream', 'snapshot']) {
    let renderer!: Renderer;
    const page = componentPage(() => createElement(View, {key: 'root', title: 'cached'}));
    const wrapped = {...page, createRenderer: (host: Parameters<typeof page.createRenderer>[0]) => {
      renderer = page.createRenderer({...host, onRender: snapshot => {host.onRender?.(snapshot); if (snapshot.version === 2) renderer.suspend();}});
      return renderer;
    }};
    const bridge = new PageBridge({hot: wrapped}, hub);
    try {
      await bridge.call('mount', {session: 'recover', transport, params: {contribution: 'hot'}});
      await bridge.call('suspend', {session: 'recover'});
      await expect(bridge.call('resume', {session: 'recover'})).rejects.toThrow('inactive page recovery');
      expect(renderer.suspended).toBe(true);
    } finally {bridge.close();}
  }
});

test('synchronous readiness flush rechecks abort and the visibility epoch after effects', async () => {
  for (const mode of ['abort', 'suspend', 'suspend-resume']) {
    let renderer!: Renderer, set!: (n: number) => void, once = false;
    const controller = new AbortController();
    function Root() {
      const [n, update] = useState(0); set = update;
      useLoadEffect(() => {
        if (n && !once) {
          once = true;
          if (mode === 'abort') controller.abort();
          else {renderer.suspend(); if (mode === 'suspend-resume') renderer.resume();}
        }
      }, [n]);
      return createElement(View, {key: 'root', title: String(n)});
    }
    const queue: (() => void)[] = [];
    renderer = mount(createElement(Root, {key: 'page'}), {authorize: () => true, schedule: task => queue.push(task)});
    try {
      set(1);
      await expect(renderer.settle(controller.signal, 25)).rejects.toThrow(mode === 'abort' ? 'canceled' : 'inactive');
      expect(renderer.suspended).toBe(mode !== 'suspend-resume');
      for (const task of queue) task();
      expect(renderer.suspended).toBe(mode !== 'suspend-resume');
      expect(renderer.takeErrors()).toEqual([]);
      if (mode === 'suspend-resume') expect(renderer.current().version).toBe(3);
    } finally {renderer.dispose();}
  }
});

test('synchronous suspend and resume inside effect or onRender publishes a live snapshot with working callbacks', async () => {
  for (const trigger of ['effect', 'onRender'] as const) {
    let renderer!: Renderer, set!: (n: number) => void, resumed = false, clicks = 0, effectRuns = 0;
    function Root() {
      const [n, update] = useState(0); set = update;
      useLoadEffect(() => {
        effectRuns++;
        if (trigger === 'effect' && n === 1 && !resumed) {
          resumed = true;
          renderer.suspend();
          renderer.resume();
        }
      }, [n]);
      return createElement(View, {key: 'root', title: String(n), children: createElement(Section, {key: 'main', children:
        createElement(Button, {key: 'click', title: 'Click', action: callback(() => { clicks++; return 'ok'; })})})});
    }
    renderer = mount(createElement(Root, {key: 'page'}), {
      authorize: () => true,
      onRender: snap => {
        if (trigger === 'onRender' && snap.version === 2 && !resumed) {
          resumed = true;
          renderer.suspend();
          renderer.resume();
        }
      },
    });
    try {
      set(1);
      await Promise.resolve();
      await Promise.resolve();
      expect(renderer.suspended).toBe(false);
      expect(renderer.disposed).toBe(false);
      expect(renderer.takeErrors()).toEqual([]);
      const snap = renderer.current();
      expect(snap.version).toBe(3);
      const actionId = (snap.view.sections[0].items[0] as {action: {id: string}}).action.id;
      await expect(renderer.event({generation: snap.generation, version: snap.version, eventId: 'after-resume', key: 'click', actionId, values: {}})).resolves.toBe('ok');
      expect(clicks).toBe(1);
      expect(effectRuns).toBe(trigger === 'effect' ? 3 : 2);
    } finally {renderer.dispose();}
  }
});

test('calling resume during reconciliation fails closed without clearing suspended state', () => {
  let renderer!: Renderer, error: unknown;
  function Bad({attempt}: {attempt: boolean}) {
    if (attempt) {
      renderer.suspend();
      try { renderer.resume(); } catch (e) { error = e; throw e; }
    }
    return createElement(View, {key: 'root'});
  }
  renderer = mount(createElement(Bad, {key: 'page', attempt: false}), {authorize: () => true});
  expect(() => renderer.render(createElement(Bad, {key: 'page', attempt: true}))).toThrow('renderer cannot resume');
  expect((error as Error).message).toBe('renderer cannot resume');
  expect(renderer.suspended).toBe(true);
  expect(renderer.disposed).toBe(true);
});

test('transient useLoadEffect failure clears when the effect retries and succeeds or unmounts', async () => {
  function Loader({step}: {step: number}) {
    const [text, setText] = useState('initial');
    useLoadEffect(async signal => {
      if (step === 1) throw new Error('transient');
      if (step === 2) {
        await Promise.resolve();
        if (!signal.aborted) setText('recovered');
      }
    }, [step]);
    return createElement(View, {key: 'root', title: text});
  }
  const renderer = mount(createElement(Loader, {key: 'page', step: 1}), {authorize: () => true});
  try {
    await Promise.resolve();
    await Promise.resolve();
    // Unrecovered failure still fails settle on re-render with unchanged deps.
    renderer.render(createElement(Loader, {key: 'page', step: 1}));
    await expect(renderer.settle(new AbortController().signal, 100)).rejects.toThrow('loading effect failed');
    renderer.resume();
    // Now trigger a fresh failure outside settle, then recover with step=2.
    await Promise.resolve();
    await Promise.resolve();
    renderer.render(createElement(Loader, {key: 'page', step: 2}));
    const settled = await renderer.settle(new AbortController().signal, 100);
    expect(settled.view.title).toBe('recovered');
    // Unmounting a component whose load effect failed also clears its stale failure.
    renderer.render(createElement(Loader, {key: 'page', step: 1}));
    await Promise.resolve();
    await Promise.resolve();
    renderer.render(createElement(View, {key: 'root', title: 'unmounted'}));
    expect((await renderer.settle(new AbortController().signal, 100)).view.title).toBe('unmounted');
  } finally {renderer.dispose();}
});

test('post-event onRender can synchronously dispatch the next event without hitting activeEvents lock', async () => {
  let renderer!: Renderer, clicks = 0, chained!: Promise<unknown>;
  const session = mount(
    createElement(View, {key: 'root', children: createElement(Section, {key: 'main', children:
      createElement(Button, {key: 'press', title: 'Press', action: callback(() => ++clicks)})})}),
    {
      authorize: () => true,
      onRender: snap => {
        if (snap.version === 2) {
          const actionId = (snap.view.sections[0].items[0] as {action: {id: string}}).action.id;
          chained = renderer.event({generation: snap.generation, version: snap.version, eventId: 'e2', key: 'press', actionId, values: {}});
        }
      },
    },
  );
  renderer = session;
  try {
    const first = session.current();
    const actionId = (first.view.sections[0].items[0] as {action: {id: string}}).action.id;
    await expect(session.event({generation: first.generation, version: first.version, eventId: 'e1', key: 'press', actionId, values: {}})).resolves.toBe(1);
    await expect(chained).resolves.toBe(2);
    expect(clicks).toBe(2);
  } finally {session.dispose();}
});
