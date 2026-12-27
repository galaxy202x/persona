#!/usr/bin/env bash
# Local opt-in formal verification lane for the Wave 3 D4 Web UX state machines, the Wave 5
# U7 chat timeline contract and the Wave U8 needs-you conservation contract (issue #40625).
#
# Runs the four bounded TLA+ models (ChatScrollU4, ApprovalWaitU2, ChatTimelineU7 and NeedsYouU8) through
# the shared spec/formal/harness/ four anti-vacuity gates, exports real TypeScript JSONL traces
# from web/src/lib/ux-formal-trace.test.ts for the two Wave 3 models and real Go JSONL traces from
# server/internal/assistant/feedwindow/formal_trace_test.go for ChatTimelineU7, refines each model's
# traces against its fresh TLC graph, and runs the unconditional tamper self-test. This lane is deliberately
# not wired into any hosted GitHub Actions workflow; it never installs Java and fails fast when
# JDK 17+/21 is absent.
# The EXIT/INT/TERM trap terminates tracked background children before removing the temporary
# work directory (Bash 3.2 compatible).
#
# Usage:
#   /bin/bash scripts/ci/verify_formal_ux.sh [--tamper-selftest|--no-tamper-selftest] [--skip-mutants]
#   TLA2TOOLS_JAR=/path/to/tla2tools.jar /bin/bash scripts/ci/verify_formal_ux.sh
#   TLA_JAR=/path/to/tla2tools.jar /bin/bash scripts/ci/verify_formal_ux.sh
#   SKIP_MUTANTS=1 /bin/bash scripts/ci/verify_formal_ux.sh
#
# Environment:
#   TLA2TOOLS_JAR   explicit pinned tla2tools.jar (wins over TLA_JAR)
#   TLA_JAR         fallback alias when TLA2TOOLS_JAR is unset
#   SKIP_MUTANTS=1  run Gates 1-3 and trace refinement, skipping the mutant matrix
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
HARNESS_DIR="$REPO_ROOT/spec/formal/harness"
SPEC_DIR="$REPO_ROOT/spec/formal/ux"

TAMPER_SELFTEST=1
while [ "$#" -gt 0 ]; do
  case "$1" in
    --tamper-selftest) TAMPER_SELFTEST=1 ;;
    --no-tamper-selftest) TAMPER_SELFTEST=0 ;;
    --skip-mutants) SKIP_MUTANTS=1 ;;
    -h|--help)
      sed -n '2,21p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *)
      printf 'unknown argument: %s\n' "$1" >&2
      exit 2
      ;;
  esac
  shift
done

# shellcheck source=../../spec/formal/harness/common.sh
. "$HARNESS_DIR/common.sh"

START_EPOCH="$(date +%s)"
FAILURES=()

say() { printf '\n== %s ==\n' "$*"; }
ok()  { printf '  PASS %s\n' "$*"; }
bad() { printf '  FAIL %s\n' "$*" >&2; FAILURES+=("$*"); }

# Track background child processes so the EXIT/INT/TERM trap terminates them and waits for them
# before harness_cleanup removes the temporary work directory. Bash 3.2 compatible.
BG_PIDS=()

track_bg_pid() {
  if [ "$#" -ge 1 ] && [ -n "$1" ]; then
    BG_PIDS+=("$1")
  fi
}

terminate_process_tree() {
  local root="$1" child children
  children="$(ps -eo pid=,ppid= 2>/dev/null | awk -v parent="$root" '$2 == parent {print $1}')" || children=""
  for child in $children; do
    terminate_process_tree "$child"
  done
  kill "$root" 2>/dev/null || true
}

reap_bg_children() {
  local pid
  for pid in ${BG_PIDS[@]+"${BG_PIDS[@]}"}; do
    if [ -n "$pid" ]; then
      terminate_process_tree "$pid"
    fi
  done
  for pid in ${BG_PIDS[@]+"${BG_PIDS[@]}"}; do
    if [ -n "$pid" ]; then
      wait "$pid" 2>/dev/null || true
    fi
  done
  BG_PIDS=()
}

ux_on_exit() {
  local rc="$?"
  trap - EXIT
  trap - INT
  trap - TERM
  reap_bg_children || true
  harness_cleanup || true
  exit "$rc"
}

# Install EXIT/INT/TERM traps that terminate tracked background children first, then remove TLC
# artifacts and temporary paths while preserving the exit status (130 for INT, 143 for TERM).
trap ux_on_exit EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

TMP_BASE="${TMPDIR:-/tmp}"
# Canonicalize a relative TMPDIR to an absolute path before creating the work directory.
case "$TMP_BASE" in
  /*) ;;
  *)
    if ! TMP_BASE="$(cd "$TMP_BASE" 2>/dev/null && pwd -P)"; then
      printf 'FAIL: TMPDIR is not an existing directory: %s\n' "${TMPDIR:-}" >&2
      exit 2
    fi
    ;;
esac
WORK="$(mktemp -d "$TMP_BASE/persona-formal-ux.XXXXXX")"
if ! WORK="$(cd "$WORK" 2>/dev/null && pwd -P)"; then
  printf 'FAIL: cannot canonicalize the temporary work directory\n' >&2
  exit 2
fi
# Register the work directory for cleanup before the unsafe-character check so a fail-closed exit
# also removes the temporary directory.
harness_register_cleanup_path "$WORK"
# Reject characters that cannot be quoted safely in JAVA_TOOL_OPTIONS.
case "$WORK" in
  *$'\n'*|*$'\r'*|*$'\t'*|*'"'*|*'\'*)
    printf 'FAIL: temporary work path contains unsafe characters for JAVA_TOOL_OPTIONS: %s\n' "$WORK" >&2
    exit 2
    ;;
esac
# Export the canonical absolute temporary directory so child processes that change working
# directory (such as `cd "$REPO_ROOT/server"` for Go tests) never inherit a relative TMPDIR.
export TMPDIR="$TMP_BASE"
BUILD="$WORK/build"
LOGD="$BUILD/logs"
TRACE_DIR="$BUILD/traces"
GO_TRACE_DIR="$TRACE_DIR/chat-timeline"
mkdir -p "$BUILD" "$LOGD" "$TRACE_DIR"

# Each concurrent TLC chain gets its own module copy, build dir and CDS archive so parallel
# TLC runs never share states/, *_TTrace_* artifacts or the class-data-sharing cache.
for mod in chat-scroll approval-wait chat-timeline needs-you; do
  cp -R "$SPEC_DIR/$mod" "$WORK/$mod-gates"
  harness_register_tlc_dir "$WORK/$mod-gates"
  if [ "${SKIP_MUTANTS:-0}" != "1" ]; then
    cp -R "$SPEC_DIR/$mod" "$WORK/$mod-mutants"
    harness_register_tlc_dir "$WORK/$mod-mutants"
  fi
done

say "D4 UX formal suite (issue #40625, local opt-in)"
printf '  bash: %s\n' "$BASH_VERSION"
require_java

if [ -z "${TLA2TOOLS_JAR:-}" ] && [ -n "${TLA_JAR:-}" ]; then
  TLA2TOOLS_JAR="$TLA_JAR"
  export TLA2TOOLS_JAR
fi
JAR_RC=0
ensure_tla2tools "$WORK/tla2tools.jar" >/dev/null || JAR_RC=$?
if [ "$JAR_RC" -ne 0 ]; then
  printf 'SUITE FAILED: cannot obtain a pinned tla2tools.jar\n' >&2
  exit 2
fi
JAR="${HARNESS_TLA2TOOLS_JAR:-}"
if [ -z "$JAR" ] || [ ! -f "$JAR" ]; then
  printf 'SUITE FAILED: ensure_tla2tools did not resolve a jar\n' >&2
  exit 2
fi
JAR_SHA="$(sha256_of "$JAR" || true)"
printf '  jar: %s\n  sha256: %s\n' "$JAR" "$JAR_SHA"

# Each background job runs in its own subshell and records its exit code to a file, so the
# parent can wait on all of them without set -e aborting on the first failure.
run_anti_vacuity_bg() {
  local tag="$1" moddir="$2" builddir="$3" gates="$4" log="$5" rcfile="$6"
  local rc=0
  local tmpdir="$WORK/tmp-$tag"
  if ! mkdir -p "$tmpdir"; then
    printf '1\n' >"$rcfile"
    return
  fi
  if ! tmpdir="$(cd "$tmpdir" 2>/dev/null && pwd -P)"; then
    printf '1\n' >"$rcfile"
    return
  fi
  # Each parallel chain gets a private java.io.tmpdir: TLC extracts its standard
  # modules (Integers.tla, TLC.tla, ...) there, and concurrent JVMs sharing one
  # temp directory race and fail with exit 150. macOS Java ignores TMPDIR, so
  # pass -Djava.io.tmpdir through JAVA_TOOL_OPTIONS as well; keep caller options
  # first and the private directory last so HotSpot last-wins keeps it, quoted
  # for paths containing spaces.
  local java_tool_options
  java_tool_options="${JAVA_TOOL_OPTIONS:+$JAVA_TOOL_OPTIONS }-Djava.io.tmpdir=\"$tmpdir\""
  PERSONA_FORMAL_TLC_CDS="$WORK/cds-$tag.jsa" TMPDIR="$tmpdir" \
    JAVA_TOOL_OPTIONS="$java_tool_options" \
    python3 -I -B "$HARNESS_DIR/anti_vacuity.py" \
      --module "$WORK/$moddir/module.json" \
      --jar "$JAR" \
      --build-dir "$BUILD/$builddir" \
      --gates "$gates" \
      --json "$BUILD/$builddir/anti-vacuity.json" >"$log" 2>&1 || rc=$?
  printf '%s\n' "$rc" >"$rcfile"
}

run_vitest_trace_bg() {
  local log="$1" rcfile="$2"
  local rc=0
  if [ -x "$REPO_ROOT/web/node_modules/.bin/vitest" ]; then
    ( cd "$REPO_ROOT/web" && PERSONA_UX_TRACE_DIR="$TRACE_DIR" ./node_modules/.bin/vitest run src/lib/ux-formal-trace.test.ts ) >"$log" 2>&1 || rc=$?
  else
    ( cd "$REPO_ROOT/web" && PERSONA_UX_TRACE_DIR="$TRACE_DIR" npx vitest run src/lib/ux-formal-trace.test.ts ) >"$log" 2>&1 || rc=$?
  fi
  printf '%s\n' "$rc" >"$rcfile"
}

run_go_chat_timeline_trace_bg() {
  local log="$1" rcfile="$2"
  local rc=0
  ( cd "$REPO_ROOT/server" && PERSONA_CHAT_TIMELINE_TRACE_DIR="$GO_TRACE_DIR" go test -count=1 -run '^TestFormalTraceChatTimelineU7$' ./internal/assistant/feedwindow ) >"$log" 2>&1 || rc=$?
  printf '%s\n' "$rc" >"$rcfile"
}

say "Anti-vacuity Gates 1-4 (four models) and real TypeScript trace export, in parallel"
run_anti_vacuity_bg chat-gates chat-scroll-gates chat-scroll-gates "1,2,3" "$LOGD/gates-chat-scroll.log" "$BUILD/gates-chat-scroll.rc" &
PID_CHAT_GATES=$!
track_bg_pid "$PID_CHAT_GATES"
run_anti_vacuity_bg appr-gates approval-wait-gates approval-wait-gates "1,2,3" "$LOGD/gates-approval-wait.log" "$BUILD/gates-approval-wait.rc" &
PID_APPR_GATES=$!
track_bg_pid "$PID_APPR_GATES"
run_anti_vacuity_bg tl-gates chat-timeline-gates chat-timeline-gates "1,2,3" "$LOGD/gates-chat-timeline.log" "$BUILD/gates-chat-timeline.rc" &
PID_TL_GATES=$!
track_bg_pid "$PID_TL_GATES"
run_anti_vacuity_bg ny-gates needs-you-gates needs-you-gates "1,2,3" "$LOGD/gates-needs-you.log" "$BUILD/gates-needs-you.rc" &
PID_NY_GATES=$!
track_bg_pid "$PID_NY_GATES"
PID_CHAT_MUTANTS=""
PID_APPR_MUTANTS=""
PID_TL_MUTANTS=""
PID_NY_MUTANTS=""
if [ "${SKIP_MUTANTS:-0}" != "1" ]; then
  run_anti_vacuity_bg chat-mutants chat-scroll-mutants chat-scroll-mutants "4" "$LOGD/mutants-chat-scroll.log" "$BUILD/mutants-chat-scroll.rc" &
  PID_CHAT_MUTANTS=$!
  track_bg_pid "$PID_CHAT_MUTANTS"
  run_anti_vacuity_bg appr-mutants approval-wait-mutants approval-wait-mutants "4" "$LOGD/mutants-approval-wait.log" "$BUILD/mutants-approval-wait.rc" &
  PID_APPR_MUTANTS=$!
  track_bg_pid "$PID_APPR_MUTANTS"
  run_anti_vacuity_bg tl-mutants chat-timeline-mutants chat-timeline-mutants "4" "$LOGD/mutants-chat-timeline.log" "$BUILD/mutants-chat-timeline.rc" &
  PID_TL_MUTANTS=$!
  track_bg_pid "$PID_TL_MUTANTS"
  run_anti_vacuity_bg ny-mutants needs-you-mutants needs-you-mutants "4" "$LOGD/mutants-needs-you.log" "$BUILD/mutants-needs-you.rc" &
  PID_NY_MUTANTS=$!
  track_bg_pid "$PID_NY_MUTANTS"
else
  printf '  SKIP_MUTANTS=1 set; skipping Gate 4 mutant matrix\n'
fi
run_vitest_trace_bg "$LOGD/vitest-trace.log" "$BUILD/vitest-trace.rc" &
PID_VT=$!
track_bg_pid "$PID_VT"
run_go_chat_timeline_trace_bg "$LOGD/go-chat-timeline-trace.log" "$BUILD/go-chat-timeline-trace.rc" &
PID_GO_TRACE=$!
track_bg_pid "$PID_GO_TRACE"
wait "$PID_CHAT_GATES" || true
wait "$PID_APPR_GATES" || true
wait "$PID_TL_GATES" || true
wait "$PID_NY_GATES" || true
if [ -n "$PID_CHAT_MUTANTS" ]; then
  wait "$PID_CHAT_MUTANTS" || true
fi
if [ -n "$PID_APPR_MUTANTS" ]; then
  wait "$PID_APPR_MUTANTS" || true
fi
if [ -n "$PID_TL_MUTANTS" ]; then
  wait "$PID_TL_MUTANTS" || true
fi
if [ -n "$PID_NY_MUTANTS" ]; then
  wait "$PID_NY_MUTANTS" || true
fi
wait "$PID_VT" || true
wait "$PID_GO_TRACE" || true

read_rc() {
  local file="$1"
  if [ -f "$file" ]; then
    cat "$file"
  else
    printf '1\n'
  fi
}

AV_CHAT_RC="$(read_rc "$BUILD/gates-chat-scroll.rc")"
AV_APPR_RC="$(read_rc "$BUILD/gates-approval-wait.rc")"
AV_TL_RC="$(read_rc "$BUILD/gates-chat-timeline.rc")"
AV_NY_RC="$(read_rc "$BUILD/gates-needs-you.rc")"
MUT_CHAT_RC=0
MUT_APPR_RC=0
MUT_TL_RC=0
MUT_NY_RC=0
if [ "${SKIP_MUTANTS:-0}" != "1" ]; then
  MUT_CHAT_RC="$(read_rc "$BUILD/mutants-chat-scroll.rc")"
  MUT_APPR_RC="$(read_rc "$BUILD/mutants-approval-wait.rc")"
  MUT_TL_RC="$(read_rc "$BUILD/mutants-chat-timeline.rc")"
  MUT_NY_RC="$(read_rc "$BUILD/mutants-needs-you.rc")"
fi
VT_RC="$(read_rc "$BUILD/vitest-trace.rc")"
GO_TRACE_RC="$(read_rc "$BUILD/go-chat-timeline-trace.rc")"

printf '\n-- ChatScrollU4 Gates 1-3 --\n'
cat "$LOGD/gates-chat-scroll.log"
if [ "${SKIP_MUTANTS:-0}" != "1" ]; then
  printf '\n-- ChatScrollU4 Gate 4 mutants --\n'
  cat "$LOGD/mutants-chat-scroll.log"
fi
printf '\n-- ApprovalWaitU2 Gates 1-3 --\n'
cat "$LOGD/gates-approval-wait.log"
if [ "${SKIP_MUTANTS:-0}" != "1" ]; then
  printf '\n-- ApprovalWaitU2 Gate 4 mutants --\n'
  cat "$LOGD/mutants-approval-wait.log"
fi
printf '\n-- ChatTimelineU7 Gates 1-3 --\n'
cat "$LOGD/gates-chat-timeline.log"
if [ "${SKIP_MUTANTS:-0}" != "1" ]; then
  printf '\n-- ChatTimelineU7 Gate 4 mutants --\n'
  cat "$LOGD/mutants-chat-timeline.log"
fi
printf '\n-- NeedsYouU8 Gates 1-3 --\n'
cat "$LOGD/gates-needs-you.log"
if [ "${SKIP_MUTANTS:-0}" != "1" ]; then
  printf '\n-- NeedsYouU8 Gate 4 mutants --\n'
  cat "$LOGD/mutants-needs-you.log"
fi

if [ "$AV_CHAT_RC" -eq 0 ] && [ "$MUT_CHAT_RC" -eq 0 ]; then
  ok "ChatScrollU4 anti-vacuity gates green"
else
  bad "ChatScrollU4 anti-vacuity gates failed (gates rc=$AV_CHAT_RC, mutants rc=$MUT_CHAT_RC)"
fi
if [ "$AV_APPR_RC" -eq 0 ] && [ "$MUT_APPR_RC" -eq 0 ]; then
  ok "ApprovalWaitU2 anti-vacuity gates green"
else
  bad "ApprovalWaitU2 anti-vacuity gates failed (gates rc=$AV_APPR_RC, mutants rc=$MUT_APPR_RC)"
fi
if [ "$AV_TL_RC" -eq 0 ] && [ "$MUT_TL_RC" -eq 0 ]; then
  ok "ChatTimelineU7 anti-vacuity gates green"
else
  bad "ChatTimelineU7 anti-vacuity gates failed (gates rc=$AV_TL_RC, mutants rc=$MUT_TL_RC)"
fi
if [ "$AV_NY_RC" -eq 0 ] && [ "$MUT_NY_RC" -eq 0 ]; then
  ok "NeedsYouU8 anti-vacuity gates green"
else
  bad "NeedsYouU8 anti-vacuity gates failed (gates rc=$AV_NY_RC, mutants rc=$MUT_NY_RC)"
fi

CHAT_TRACES=0
APPR_TRACES=0
if [ -d "$TRACE_DIR/chat-scroll" ]; then
  CHAT_TRACES="$(find "$TRACE_DIR/chat-scroll" -name '*.jsonl' | wc -l | tr -d ' ')"
fi
if [ -d "$TRACE_DIR/approval-wait" ]; then
  APPR_TRACES="$(find "$TRACE_DIR/approval-wait" -name '*.jsonl' | wc -l | tr -d ' ')"
fi
if [ "$VT_RC" -ne 0 ]; then
  bad "real TypeScript trace test failed (rc=$VT_RC, see $LOGD/vitest-trace.log)"
  tail -30 "$LOGD/vitest-trace.log" >&2 || true
elif [ "$CHAT_TRACES" -lt 1 ] || [ "$APPR_TRACES" -lt 1 ]; then
  bad "expected traces for both models, found chat-scroll=$CHAT_TRACES approval-wait=$APPR_TRACES"
else
  ok "exported $CHAT_TRACES chat-scroll and $APPR_TRACES approval-wait JSONL trace files"
fi
GO_TRACES=0
if [ "$GO_TRACE_RC" -eq 0 ] && [ -d "$GO_TRACE_DIR" ]; then
  GO_TRACES="$(find "$GO_TRACE_DIR" -name '*.jsonl' | wc -l | tr -d ' ')"
  if [ "$GO_TRACES" -ge 1 ]; then
    cp "$GO_TRACE_DIR"/*.jsonl "$WORK/chat-timeline-gates/traces/"
  fi
fi
if [ "$GO_TRACE_RC" -ne 0 ] || [ "$GO_TRACES" -lt 1 ]; then
  bad "real Go ChatTimelineU7 trace test failed (rc=$GO_TRACE_RC, traces=$GO_TRACES, see $LOGD/go-chat-timeline-trace.log)"
  tail -30 "$LOGD/go-chat-timeline-trace.log" >&2 || true
else
  ok "exported $GO_TRACES real Go ChatTimelineU7 JSONL trace files"
fi

validate_traces_bg() {
  local tag="$1" dot="$2" tdir="$3" log="$4" rcfile="$5"
  local json="$BUILD/trace-$tag.json"
  local rc=0
  if [ ! -s "$dot" ]; then
    printf 'missing graph.dot: %s\n' "$dot" >"$log"
    rc=1
  elif [ "$TAMPER_SELFTEST" = "1" ]; then
    python3 -I -B "$HARNESS_DIR/trace_validator.py" "$dot" \
      --trace-dir "$tdir" --tamper-selftest --json "$json" >"$log" 2>&1 || rc=$?
  else
    python3 -I -B "$HARNESS_DIR/trace_validator.py" "$dot" \
      --trace-dir "$tdir" --json "$json" >"$log" 2>&1 || rc=$?
  fi
  printf '%s\n' "$rc" >"$rcfile"
}

say "Trace refinement against fresh TLC graphs (three models, parallel)"
validate_traces_bg chat-scroll "$BUILD/chat-scroll-gates/graph.dot" "$TRACE_DIR/chat-scroll" \
  "$LOGD/trace-chat-scroll.log" "$BUILD/trace-chat-scroll.rc" &
PID_TR_CHAT=$!
track_bg_pid "$PID_TR_CHAT"
validate_traces_bg approval-wait "$BUILD/approval-wait-gates/graph.dot" "$TRACE_DIR/approval-wait" \
  "$LOGD/trace-approval-wait.log" "$BUILD/trace-approval-wait.rc" &
PID_TR_APPR=$!
track_bg_pid "$PID_TR_APPR"
validate_traces_bg chat-timeline "$BUILD/chat-timeline-gates/graph.dot" "$WORK/chat-timeline-gates/traces" \
  "$LOGD/trace-chat-timeline.log" "$BUILD/trace-chat-timeline.rc" &
PID_TR_TL=$!
track_bg_pid "$PID_TR_TL"
wait "$PID_TR_CHAT" || true
wait "$PID_TR_APPR" || true
wait "$PID_TR_TL" || true

TR_CHAT_RC="$(read_rc "$BUILD/trace-chat-scroll.rc")"
TR_APPR_RC="$(read_rc "$BUILD/trace-approval-wait.rc")"
TR_TL_RC="$(read_rc "$BUILD/trace-chat-timeline.rc")"
printf '\n-- ChatScrollU4 trace refinement --\n'
cat "$LOGD/trace-chat-scroll.log"
printf '\n-- ApprovalWaitU2 trace refinement --\n'
cat "$LOGD/trace-approval-wait.log"
printf '\n-- ChatTimelineU7 reference and server trace refinement --\n'
cat "$LOGD/trace-chat-timeline.log"

if [ "$TR_CHAT_RC" -eq 0 ]; then
  ok "ChatScrollU4 real TypeScript traces refine the graph and tamper is rejected"
else
  bad "ChatScrollU4 trace refinement or tamper self-test failed (rc=$TR_CHAT_RC)"
fi
if [ "$TR_APPR_RC" -eq 0 ]; then
  ok "ApprovalWaitU2 real TypeScript traces refine the graph and tamper is rejected"
else
  bad "ApprovalWaitU2 trace refinement or tamper self-test failed (rc=$TR_APPR_RC)"
fi
if [ "$TR_TL_RC" -eq 0 ]; then
  ok "ChatTimelineU7 reference and server traces refine the graph and tamper is rejected"
else
  bad "ChatTimelineU7 trace refinement or tamper self-test failed (rc=$TR_TL_RC)"
fi

say "Summary"
TOTAL_DT=$(( $(date +%s) - START_EPOCH ))
printf '  total %ss\n' "$TOTAL_DT"
if [ "${#FAILURES[@]}" -gt 0 ]; then
  printf '\nSUITE FAILED (%d gate(s)):\n' "${#FAILURES[@]}" >&2
  for f in "${FAILURES[@]}"; do
    printf '  - %s\n' "$f" >&2
  done
  exit 1
fi
printf '\nALL GATES GREEN\n'
