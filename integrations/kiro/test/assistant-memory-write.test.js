import assert from 'node:assert/strict'
import { link, mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { isMemoryWrite } from '../lib/assistant.js'

test('isMemoryWrite rejects hardlinked files, existing directories, and non-directory ancestors', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'persona-kiro-mem-'))
  t.after(() => rm(root, { recursive: true, force: true }))

  const memDir = join(root, 'memory')
  const memSub = join(memDir, 'nested')
  const outside = join(root, 'outside')
  await Promise.all([mkdir(memSub, { recursive: true }), mkdir(outside, { recursive: true })])

  const regularNote = join(memDir, 'note.md')
  await writeFile(regularNote, 'ok')

  const outsideSecret = join(outside, 'secret.txt')
  await writeFile(outsideSecret, 'secret')
  const hardlinkedNote = join(memDir, 'hardlinked.md')
  await link(outsideSecret, hardlinkedNote)

  // Legitimate targets inside memoryDir still auto-approve.
  assert.equal(isMemoryWrite('edit', { file_path: regularNote }, memDir, root), true)
  assert.equal(isMemoryWrite('write', { path: join(memDir, 'new-note.md') }, memDir, root), true)
  assert.equal(isMemoryWrite('edit', { path: 'memory/note.md' }, memDir, root), true)
  assert.equal(isMemoryWrite('write', { file_path: join(memDir, 'future', 'new-note.md') }, memDir, root), true)

  // Hardlinked target inside memoryDir must fail closed so external files cannot be edited without approval.
  assert.equal(isMemoryWrite('edit', { file_path: hardlinkedNote }, memDir, root), false)
  assert.equal(isMemoryWrite('write', { path: 'memory/hardlinked.md' }, memDir, root), false)

  // Existing directories and paths traversing a regular file ancestor must fail closed.
  assert.equal(isMemoryWrite('write', { file_path: memSub }, memDir, root), false)
  assert.equal(isMemoryWrite('edit', { file_path: join(regularNote, 'child.md') }, memDir, root), false)
})
