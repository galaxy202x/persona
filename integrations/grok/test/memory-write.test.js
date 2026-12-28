import assert from 'node:assert/strict'
import { link, mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { isMemoryWritePath, isMemoryWriteToolCall } from '../lib/memory-write.js'

test('isMemoryWritePath rejects hardlinked files, existing directories, and non-directory ancestors', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'persona-grok-mem-'))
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

  // Legitimate targets inside memoryDir still pass: existing unlinked regular file, new file, and new nested file.
  assert.equal(isMemoryWritePath(regularNote, memDir, root), true)
  assert.equal(isMemoryWritePath(join(memDir, 'new-note.md'), memDir, root), true)
  assert.equal(isMemoryWritePath(join(memDir, 'future', 'new-note.md'), memDir, root), true)
  assert.equal(isMemoryWritePath('memory/note.md', memDir, root), true)

  // Hardlinked target inside memoryDir must fail closed so external files cannot be modified without approval.
  assert.equal(isMemoryWritePath(hardlinkedNote, memDir, root), false)
  assert.equal(isMemoryWritePath('memory/hardlinked.md', memDir, root), false)
  assert.equal(isMemoryWriteToolCall('write_file', { file_path: hardlinkedNote }, memDir, root), false)
  assert.equal(isMemoryWriteToolCall('edit_file', { path: 'memory/hardlinked.md' }, memDir, root), false)

  // Existing directories and paths traversing a regular file ancestor must fail closed.
  assert.equal(isMemoryWritePath(memSub, memDir, root), false)
  assert.equal(isMemoryWritePath(join(regularNote, 'child.md'), memDir, root), false)
})

test('isMemoryWriteToolCall fails closed when multi-resource or patch keys accompany a memory path', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'persona-grok-mem-deny-'))
  t.after(() => rm(root, { recursive: true, force: true }))

  const memDir = join(root, 'memory')
  await mkdir(memDir, { recursive: true })
  const note = join(memDir, 'note.md')
  const outside = join(root, 'outside.txt')

  assert.equal(isMemoryWriteToolCall('write_file', { file_path: note, content: 'ok' }, memDir, root), true)
  assert.equal(isMemoryWriteToolCall('edit_file', { file_path: note, old_string: 'a', new_string: 'b' }, memDir, root), true)

  const bypassPayloads = [
    ['files', { file_path: note, files: [outside] }],
    ['paths', { file_path: note, paths: [outside] }],
    ['patch', { file_path: note, patch: `*** Update File: ${outside}` }],
    ['patchText', { file_path: note, patchText: `*** Update File: ${outside}` }],
    ['patch_text', { file_path: note, patch_text: `*** Update File: ${outside}` }],
    ['diff', { file_path: note, diff: `--- a/${outside}\n+++ b/${outside}` }],
    ['locations', { file_path: note, locations: [{ path: outside }] }],
    ['edits', { file_path: note, edits: [{ path: outside, new_string: 'x' }] }],
  ]

  for (const [label, input] of bypassPayloads) {
    assert.equal(isMemoryWriteToolCall('write_file', input, memDir, root), false, `write_file with ${label} must fail closed`)
    assert.equal(isMemoryWriteToolCall('edit_file', input, memDir, root), false, `edit_file with ${label} must fail closed`)
  }
})
