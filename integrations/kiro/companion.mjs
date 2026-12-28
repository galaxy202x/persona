#!/usr/bin/env node
// node companion.mjs [--kiro-bin <path>] [--personad-bin <path>] [--socket <path>] [--instance <id>] [--parent-stdin]
// The node starts it with --instance and --parent-stdin (server/internal/node/kirobridge.go).
import { parseArgs } from 'node:util'
import { createKiroRuntime } from './lib/runtime.js'

const { values } = parseArgs({ options: {
  socket: { type: 'string' }, 'kiro-bin': { type: 'string' }, 'personad-bin': { type: 'string' },
  instance: { type: 'string' }, 'parent-stdin': { type: 'boolean' },
} })
const runtime = createKiroRuntime({
  bin: values['kiro-bin'] ?? process.env.KIRO_BIN, personadBin: values['personad-bin'],
  socketPath: values.socket, instance: values.instance,
  log: (message) => process.stderr.write(`persona-kiro: ${message}\n`),
})
const alive = setInterval(() => {}, 60_000)
let stopping = false
const shutdown = (exitCode = 0) => {
  if (stopping) return
  stopping = true
  clearInterval(alive)
  let code = exitCode
  void Promise.resolve()
    .then(() => runtime.stop())
    .catch((err) => {
      console.error(`persona-kiro: ${err?.message || err}`)
      code = 1
    })
    .finally(() => {
      process.stdin.destroy()
      process.exit(code)
    })
}
for (const signal of ['SIGTERM', 'SIGINT']) process.once(signal, () => shutdown(0))
// Supervised by the node: exit when the node goes away and its end of stdin closes.
if (values['parent-stdin'] && !process.stdin.isTTY) {
  const onStdinClosed = () => shutdown(0)
  for (const event of ['end', 'close', 'error']) process.stdin.on(event, onStdinClosed)
  process.stdin.resume()
  if (process.stdin.readableEnded || process.stdin.destroyed) shutdown(0)
}
if (!stopping) {
  try {
    await runtime.start()
  } catch (error) {
    if (!stopping) {
      console.error(`persona-kiro: ${error?.message || error}`)
      shutdown(1)
    }
  }
}
