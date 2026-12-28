import { randomUUID } from 'node:crypto'
import { mkdir, readFile, readdir, rename, rm, writeFile } from 'node:fs/promises'
import { homedir } from 'node:os'
import { join, resolve } from 'node:path'

export const nativeID = /^[a-zA-Z0-9_-]{1,120}$/
export const personaID = /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/

export function stateHome(env) {
  const configured = env.KIRO_PERSONA_STATE?.trim()
  if (configured) return resolve(configured)
  return join(env.USERPROFILE || env.HOME || homedir(), '.persona', 'kiro-runtime')
}

// The permission mode last set on each native session (`modes.json`), so a companion restart does not reset it:
// a send that carries no mode keeps the session on it. Kept for every session, started here or discovered.
export function modeStore(home, log) {
  const file = join(home, 'modes.json')
  const modes = new Map()
  let writing = Promise.resolve()
  const write = () => {
    const text = JSON.stringify(Object.fromEntries(modes))
    writing = writing.then(async () => {
      await mkdir(home, { recursive: true, mode: 0o700 })
      const temporary = file + '.' + randomUUID() + '.tmp'
      try {
        await writeFile(temporary, text, { mode: 0o600 })
        await rename(temporary, file)
      } finally {
        await rm(temporary, { force: true })
      }
    }).catch(() => log('Could not save a Kiro session permission mode'))
    return writing
  }
  return {
    get: (raw) => modes.get(raw),
    saved: () => writing,
    async load() {
      try {
        const value = JSON.parse(await readFile(file, 'utf8'))
        if (value && typeof value === 'object' && !Array.isArray(value)) {
          modes.clear()
          for (const [key, mode] of Object.entries(value)) {
            if (typeof mode === 'string') modes.set(key, mode)
          }
        }
      } catch (error) {
        if (error.code !== 'ENOENT') log('Could not read the Kiro session permission modes')
      }
    },
    set(raw, mode) {
      if (!raw || typeof mode !== 'string' || modes.get(raw) === mode) return writing
      modes.set(raw, mode)
      return write()
    },
    remove(raw) {
      if (!raw || !modes.delete(raw)) return writing
      return write()
    },
  }
}

// Kiro owns transcript storage. This only binds Persona's start identity to the native ACP ID.
export function identities(home, log) {
  const dir = join(home, 'identities')
  const records = new Map()
  return {
    get: (raw) => records.get(raw),
    async load() {
      const files = await readdir(dir).catch((error) => {
        if (error.code === 'ENOENT') return []
        throw error
      })
      for (const file of files) {
        if (!file.endsWith('.json')) continue
        const raw = file.slice(0, -5)
        if (!nativeID.test(raw)) continue
        try {
          const value = JSON.parse(await readFile(join(dir, file), 'utf8'))
          if (value?.version === 1 && typeof value.id === 'string' && personaID.test(value.id)) {
            // Older records are `{version: 1, id}`; the assistant flag was added later and is optional.
            records.set(raw, { id: value.id, assistant: value.assistant === true, readonly: value.readonly === true })
          } else {
            log('Ignored an invalid Kiro session identity record')
          }
        } catch {
          log('Could not read a Kiro session identity record')
        }
      }
    },
    async save(raw, id, { assistant = false, readonly = false } = {}) {
      await mkdir(dir, { recursive: true, mode: 0o700 })
      const destination = join(dir, raw + '.json')
      const temporary = destination + '.' + randomUUID() + '.tmp'
      try {
        // Keeping version 1 means an older companion still reads the record; the assistant
        // flag is additive and only written when it is true.
        await writeFile(temporary, JSON.stringify({
          version: 1, id, ...(assistant ? { assistant: true } : {}), ...(readonly ? { readonly: true } : {}),
        }), {
          mode: 0o600, flag: 'wx',
        })
        await rename(temporary, destination)
      } finally {
        await rm(temporary, { force: true })
      }
      records.set(raw, { id, assistant: assistant === true, readonly: readonly === true })
    },
    async remove(raw) {
      if (typeof raw !== 'string' || !nativeID.test(raw)) return
      records.delete(raw)
      await rm(join(dir, raw + '.json'), { force: true })
    },
  }
}
