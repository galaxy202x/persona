import assert from 'node:assert/strict'
import { link, mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { isMemoryWritePath } from '../lib/memory-write.js'

test('isMemoryWritePath rejects hardlinked files, existing directories, and non-directory ancestors', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'persona-opencode-mem-'))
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
  assert.equal(isMemoryWritePath(regularNote, memDir, root), true)
  assert.equal(isMemoryWritePath(join(memDir, 'new-note.md'), memDir, root), true)
  assert.equal(isMemoryWritePath(join(memDir, 'future', 'new-note.md'), memDir, root), true)
  assert.equal(isMemoryWritePath('memory/note.md', memDir, root), true)

  // Hardlinked target inside memoryDir must fail closed so external files cannot be edited without approval.
  assert.equal(isMemoryWritePath(hardlinkedNote, memDir, root), false)
  assert.equal(isMemoryWritePath('memory/hardlinked.md', memDir, root), false)

  // Existing directories and paths traversing a regular file ancestor must fail closed.
  assert.equal(isMemoryWritePath(memSub, memDir, root), false)
  assert.equal(isMemoryWritePath(join(regularNote, 'child.md'), memDir, root), false)
})
