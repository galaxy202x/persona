import './client-model-host.mjs';
import { registerHooks } from 'node:module';
import { DatabaseSync } from 'node:sqlite';
import { resolveArkTSImport } from './arkts-import.mjs';

// Exercise production LocalStore and conditional writes on private SQLite databases.
registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/LocalStore.ets')) {
      if (specifier.startsWith('@kit.')) return { url: 'local-rdb:' + specifier, shortCircuit: true };
      if (specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('local-rdb:')) return { format: 'module', shortCircuit: true, source: `
      export const common = {};
      export const relationalStore = {
        SecurityLevel: { S3: 3 }, ConflictResolution: { ON_CONFLICT_REPLACE: 1 },
        getRdbStore: (_, cfg) => globalThis.testLocalDatabase(cfg.name)
      };
    ` };
    return next(url, context);
  }
});

const { LocalStore } = await import('../../entry/src/main/ets/platform/LocalStore.ets');

export function localStoreDatabase(t) {
  const dbs = new Map(), handles = [];
  globalThis.testLocalDatabase = name => {
    if (!dbs.has(name)) dbs.set(name, new DatabaseSync(':memory:'));
    const db = dbs.get(name);
    function querySql(sql, args = []) {
      const rows = db.prepare(sql).all(...args);
      let i = -1;
      return {
        goToFirstRow() { i = 0; return rows.length > 0; },
        goToNextRow() { return ++i < rows.length; },
        getString(k) { return Object.values(rows[i])[k]; },
        close() {}
      };
    }
    return {
      version: 1,
      executeSql: (sql, args = []) => db.prepare(sql).run(...args),
      insert: (_, row) => db.prepare('INSERT OR REPLACE INTO client_state(key,value) VALUES (?,?)').run(row.key, row.value),
      querySql, querySqlSync: querySql,
      beginTransaction: () => db.exec('BEGIN'),
      commit: () => db.exec('COMMIT'),
      rollBack: () => db.exec('ROLLBACK'),
      close() {}
    };
  };
  t.after(async () => {
    for (const handle of handles) await handle.close();
    for (const db of dbs.values()) db.close();
    delete globalThis.testLocalDatabase;
  });
  return async name => {
    const local = new LocalStore(name);
    handles.push(local);
    await local.open({});
    return local;
  };
}
