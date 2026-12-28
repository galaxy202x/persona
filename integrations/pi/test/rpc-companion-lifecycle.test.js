import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { mkdtempSync, realpathSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { main } from '../rpc-companion.mjs'

const CLI_PATH = join(import.meta.dirname, '..', 'rpc-companion.mjs')

test('invoking rpc-companion.mjs through a symlink runs the CLI entrypoint', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'pi-rpc-symlink-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const linkPath = join(dir, 'persona-pi-companion')
  symlinkSync(CLI_PATH, linkPath)

  const stdout = execFileSync(process.execPath, [linkPath, '--help'], {
    encoding: 'utf8',
    timeout: 5000,
  })
  assert.match(stdout, /Usage: rpc-companion\.mjs/, 'symlinked invocation must execute main() and print help')
})

test('companion.stop() removes SIGINT and SIGTERM listeners registered by main()', async (t) => {
  const dir = realpathSync(mkdtempSync(join(tmpdir(), 'pi-rpc-signals-')))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const modelsFile = join(dir, 'models.json')
  writeFileSync(modelsFile, JSON.stringify({ providers: {} }), 'utf8')

  const sigintBefore = process.listenerCount('SIGINT')
  const sigtermBefore = process.listenerCount('SIGTERM')

  for (let i = 0; i < 3; i++) {
    const companion = await main([
      'node',
      'rpc-companion.mjs',
      '--data-dir', join(dir, `data-${i}`),
      '--socket', join(dir, `runtime-${i}.sock`),
      '--models-file', modelsFile,
    ])
    assert.equal(process.listenerCount('SIGINT'), sigintBefore + 1)
    assert.equal(process.listenerCount('SIGTERM'), sigtermBefore + 1)

    await companion.stop()
    assert.equal(process.listenerCount('SIGINT'), sigintBefore, `iteration ${i}: stop() must remove SIGINT listener`)
    assert.equal(process.listenerCount('SIGTERM'), sigtermBefore, `iteration ${i}: stop() must remove SIGTERM listener`)
  }
})
