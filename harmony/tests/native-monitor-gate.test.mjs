import assert from 'node:assert/strict';
import { spawn, spawnSync } from 'node:child_process';
import { mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

const shell = process.platform === 'darwin' ? '/bin/bash' : 'bash';
const gate = fileURLToPath(new URL('../../scripts/ci/harmony-native.sh', import.meta.url));
const source = readFileSync(gate, 'utf8');
const stages = source.indexOf('\ndiscover_deveco_toolchain\n');
const warning = "The '@Monitor' decorator needs to monitor the state variables that exist.";
const other = "The '@Monitor' decorator is used here.";
const commands = {
  debug: 'run_hvigor_product_build debug Debug',
  release: 'run_hvigor_product_build release Release',
  ohosTest: 'run_hvigor_ohostest_build',
  progress: 'run_in_dir_step "$CI_ROOT/harmony" Progress 4 hvigorw --no-daemon',
  timeout: 'run_in_dir_step "$CI_ROOT/harmony" Timeout 0.3 hvigorw --no-daemon'
};

// Use the real build stages and CI process-group wrapper; the source tree and compiler are disposable.
function fixture(t, stage, message, code = 0, stream = 'stdout') {
  assert.ok(stages > 0);
  const root = mkdtempSync(join(tmpdir(), 'harmony-monitor-'));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const folder = join(root, 'harmony');
  mkdirSync(folder);
  writeFileSync(join(root, 'hvigorw'), `#!/bin/sh
set -eu
case "$*" in
  *module=entry@ohosTest*) variant=ohosTest ;;
  *) variant=default ;;
esac
output="entry/build/default/outputs/$variant"
mkdir -p "$output"
printf 'fixture' > "$output/entry-$variant-unsigned.hap"
if [ "$STREAM" = progress ]; then
  printf 'waiting-for-input'
  read -r reply
  test "$reply" = proceed
fi
if [ "$STREAM" = stderr ]; then exec 1>&2; fi
printf '%s' "$MESSAGE"
if [ "$STREAM" = timeout ]; then exec sleep 8; fi
exit "$RESULT"
`, { mode: 0o755 });
  const program = [
    source.slice(0, stages),
    'test "$CI_ROOT" = "$PERSONA_CI_SOURCE_ROOT"',
    'test "$(command -v hvigorw)" = "$CI_ROOT/hvigorw"',
    commands[stage]
  ].join('\n');
  const args = ['-c', program, gate];
  const options = {
    cwd: root, timeout: 7000, encoding: 'utf8',
    env: {
      PATH: root + ':' + process.env.PATH, PERSONA_CI_SOURCE_ROOT: root,
      GITHUB_STEP_SUMMARY: join(root, 'summary'), PYTHONDONTWRITEBYTECODE: '1',
      STREAM: stream, MESSAGE: message, RESULT: String(code)
    }
  };
  return { args, options, summary: () => readFileSync(join(root, 'summary'), 'utf8') };
}

function run(t, ...settings) {
  const { args, options, summary } = fixture(t, ...settings);
  const result = spawnSync(shell, args, options);
  assert.ifError(result.error);
  return { code: result.status, text: result.stdout + result.stderr, summary: summary() };
}

for (const stage of ['debug', 'ohosTest', 'release']) {
  test('R03 native ' + stage + ' rejects an invalid @Monitor despite successful HAP assembly', t => {
    const diagnostic = stage === 'release' ? warning.replace('@Monitor', '\x1b[33m@Monitor\x1b[39m') : warning;
    const ending = stage === 'release' ? '' : '\nBUILD SUCCESSFUL\n';
    const message = 'ArkTS:WARN File: components/Page.ets:12:3\r\n ' + diagnostic + '\x1b[39m' + ending;
    const result = run(t, stage, message, 0, stage === 'debug' ? 'stdout' : 'stderr');
    assert.equal(result.code, 1, result.text);
    assert.ok(result.text.includes(message));
    assert.match(result.text, /FAIL .*invalid @Monitor/);
    assert.match(result.summary, /\*\*FAIL\*\*/);
  });
}

test('R03 native retains the compiler exit code in the presence of a monitor diagnostic', t => {
  const result = run(t, 'release', warning, 37, 'stderr');
  assert.equal(result.code, 37, result.text);
  assert.ok(result.text.includes(warning));
  assert.match(result.summary, /\*\*FAIL\*\*/);
});

test('R03 native unrelated diagnostics neither fail the stage nor disappear', t => {
  const result = run(t, 'debug', other);
  assert.equal(result.code, 0, result.text);
  assert.ok(result.text.includes(other));
  assert.match(result.summary, /\*\*PASS\*\*/);
});

test('R03 native the CI deadline still owns the compiler process group', t => {
  const result = run(t, 'timeout', '', 0, 'timeout');
  assert.equal(result.code, 124, result.text);
  assert.match(result.summary, /\*\*TIMEOUT\*\*/);
});

test('R03 native progress reaches the caller before a newline or process exit', async t => {
  const { args, options } = fixture(t, 'progress', '', 0, 'progress');
  const processUnderTest = spawn(shell, args, options);
  let output = '', replied = false;
  processUnderTest.stdout.on('data', chunk => {
    output += chunk;
    if (!replied && output.includes('waiting-for-input')) {
      replied = true;
      processUnderTest.stdin.end('proceed\n');
    }
  });
  const code = await new Promise((resolve, reject) => {
    processUnderTest.on('error', reject);
    processUnderTest.on('close', resolve);
  });
  assert.equal(code, 0, output);
  assert.equal(replied, true);
});
