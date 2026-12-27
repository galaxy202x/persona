#!/usr/bin/env bash
# Local opt-in formal verification lane for dispatchcontrol lease fencing,
# saved-plan and control gates, signal/initial/execute transitions, rework
# escalation caps, wait registration/wake boundaries, turn sampling, settled
# ownership, evidence attribution and policy rule bounds (issue #40625).
#
# Runs the bounded TLA+ DispatchControlU1 model through the shared L1 harness
# (Gates 1-4: base TLC, graph + BFS-minimal probes, ablation, single-line
# mutants), validates the committed real Go JSONL trace corpus and fresh
# regenerated traces (Gates 5-6) with the unconditional tamper self-test,
# requires byte-for-byte agreement, and runs the rapid property suite (Gate 7).
# This lane is deliberately NOT wired into any hosted GitHub Actions workflow;
# it never installs Java and fails fast when JDK 17+ is absent.
#
# Usage:
#   /bin/bash scripts/ci/verify_formal_dispatchcontrol.sh [--tamper-selftest]
#   /bin/bash scripts/ci/verify_formal_dispatchcontrol.sh [--no-tamper-selftest]
#   /bin/bash scripts/ci/verify_formal_dispatchcontrol.sh [--skip-mutants]
#   TLA2TOOLS_JAR=/path/to/tla2tools.jar /bin/bash scripts/ci/verify_formal_dispatchcontrol.sh
#   TLA_JAR=/path/to/tla2tools.jar /bin/bash scripts/ci/verify_formal_dispatchcontrol.sh
#   SKIP_MUTANTS=1 /bin/bash scripts/ci/verify_formal_dispatchcontrol.sh
#
# Environment:
#   TLA2TOOLS_JAR  explicit pinned tla2tools.jar path; takes precedence over TLA_JAR
#   TLA_JAR        fallback explicit pinned tla2tools.jar path
#   SKIP_MUTANTS   set to 1 (or pass --skip-mutants) to skip Gate 4
#   TMPDIR, WORK   absolute work directory roots; unsafe characters are rejected
#   PERSONA_DISPATCHCONTROL_TRACE_DIR is set by this script for fresh trace export.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
HERE="$REPO_ROOT/spec/formal/dispatchcontrol"
HARNESS_DIR="$REPO_ROOT/spec/formal/harness"

usage() {
  sed -n '2,28p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
}

TAMPER_SELFTEST=1
while [ "$#" -gt 0 ]; do
  case "$1" in
    --tamper-selftest) TAMPER_SELFTEST=1 ;;
    --no-tamper-selftest) TAMPER_SELFTEST=0 ;;
    --skip-mutants) SKIP_MUTANTS=1 ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      printf 'unknown argument: %s\n' "$1" >&2
      usage >&2
      exit 2
      ;;
  esac
  shift
done

if [ ! -d "$HARNESS_DIR" ] || [ ! -f "$HARNESS_DIR/common.sh" ]; then
  printf 'FAIL: shared formal harness not found at %s\n' "$HARNESS_DIR" >&2
  exit 1
fi

# shellcheck source=../../spec/formal/harness/common.sh
. "$HARNESS_DIR/common.sh"

START_EPOCH="$(date +%s)"
BUILD=""
FAILURES=0

say() { printf '\n== %s ==\n' "$*"; }
ok()  { printf '  PASS %s\n' "$*"; }
bad() {
  printf '  FAIL %s\n' "$*" >&2
  FAILURES=$((FAILURES + 1))
}

# Reject unsafe characters and canonicalize an existing directory to an
# absolute physical path before mktemp or Java options use it.
dispatchcontrol_canonical_dir() {
  raw="$1"
  if [ -z "$raw" ]; then
    return 1
  fi
  case "$raw" in
    *'\'*|*'"'*|*$'\n'*|*$'\r'*|*$'\t'*) return 1 ;;
  esac
  case "$raw" in
    /*) ;;
    *) raw="$PWD/$raw" ;;
  esac
  if [ ! -d "$raw" ]; then
    return 1
  fi
  ( cd "$raw" >/dev/null 2>&1 && pwd -P )
}

dispatchcontrol_cleanup() {
  cleanup_rc="$?"
  trap - EXIT
  trap - INT
  trap - TERM
  harness_cleanup || true
  if [ -n "${BUILD:-}" ] && [ -d "$BUILD" ]; then
    rm -rf "$BUILD" || true
  fi
  exit "$cleanup_rc"
}
trap dispatchcontrol_cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

RAW_TMPDIR="${TMPDIR:-/tmp}"
RAW_WORK="${WORK:-$RAW_TMPDIR}"
if ! TMP_BASE="$(dispatchcontrol_canonical_dir "$RAW_TMPDIR")"; then
  printf 'FAIL: TMPDIR=%s is not an existing safe absolute directory\n' "$RAW_TMPDIR" >&2
  exit 1
fi
if ! WORK_BASE="$(dispatchcontrol_canonical_dir "$RAW_WORK")"; then
  printf 'FAIL: WORK=%s is not an existing safe absolute directory\n' "$RAW_WORK" >&2
  exit 1
fi
BUILD="$(mktemp -d "$WORK_BASE/persona-formal-dispatchcontrol.XXXXXX")"
harness_register_cleanup_path "$BUILD"
MODULE_DIR="$BUILD/module"
BUILD_DIR="$BUILD/av"
LOGD="$BUILD/logs"
FRESH_TRACES="$BUILD/traces-fresh"
TLC_TMP="$BUILD/tlc-tmp"
mkdir -p "$MODULE_DIR" "$BUILD_DIR" "$LOGD" "$FRESH_TRACES" "$TLC_TMP"
if ! TLC_TMP="$(dispatchcontrol_canonical_dir "$TLC_TMP")"; then
  printf 'FAIL: private TLC temp directory could not be canonicalized\n' >&2
  exit 1
fi
# Append after any caller JAVA_TOOL_OPTIONS so HotSpot last-wins applies and
# concurrent TLC JVMs share no private java.io.tmpdir.
if [ -n "${JAVA_TOOL_OPTIONS:-}" ]; then
  JAVA_TOOL_OPTIONS="${JAVA_TOOL_OPTIONS} -Djava.io.tmpdir=\"$TLC_TMP\""
else
  JAVA_TOOL_OPTIONS="-Djava.io.tmpdir=\"$TLC_TMP\""
fi
export JAVA_TOOL_OPTIONS
harness_register_tlc_dir "$MODULE_DIR"
cp "$HERE/module.json" "$HERE/DispatchControlU1.tla" "$MODULE_DIR/"
cp -R "$HERE/cfg" "$HERE/traces" "$MODULE_DIR/"

say "DispatchControlU1 formal suite (issue #40625, local opt-in)"
printf '  bash: %s\n' "${BASH_VERSION:-unknown}"
printf '  work dir: %s\n' "$BUILD"
printf '  tlc tmpdir: %s\n' "$TLC_TMP"
require_java

resolve_jar() {
  explicit_tla="${TLA2TOOLS_JAR:-}"
  explicit_fallback="${TLA_JAR:-}"
  if [ -n "$explicit_tla" ]; then
    if ! ensure_tla2tools "$BUILD/tla2tools.jar" >/dev/null; then
      return 1
    fi
    printf '%s\n' "$HARNESS_TLA2TOOLS_JAR"
    return 0
  fi
  if [ -n "$explicit_fallback" ]; then
    if [ ! -f "$explicit_fallback" ]; then
      printf 'FAIL: TLA_JAR=%s does not exist\n' "$explicit_fallback" >&2
      return 1
    fi
    fallback_hash="$(sha256_of "$explicit_fallback" || true)"
    if [ "$fallback_hash" != "$HARNESS_TLA2TOOLS_SHA256" ]; then
      printf 'FAIL: TLA_JAR=%s sha256 %s does not match pinned tla2tools v%s (%s)\n' \
        "$explicit_fallback" "${fallback_hash:-missing}" "$HARNESS_TLA2TOOLS_VERSION" "$HARNESS_TLA2TOOLS_SHA256" >&2
      return 1
    fi
    printf '%s\n' "$explicit_fallback"
    return 0
  fi
  if ! ensure_tla2tools "$BUILD/tla2tools.jar" >/dev/null; then
    return 1
  fi
  printf '%s\n' "$HARNESS_TLA2TOOLS_JAR"
}

JAR="$(resolve_jar)" || JAR=""
if [ -z "$JAR" ] || [ ! -f "$JAR" ]; then
  bad "cannot resolve a pinned tla2tools v${HARNESS_TLA2TOOLS_VERSION} jar"
  printf '\nSUITE FAILED: tla2tools jar unavailable\n' >&2
  exit 1
fi
JAR_HASH="$(sha256_of "$JAR" || true)"
printf '  jar: %s\n  sha256: %s\n' "$JAR" "$JAR_HASH"
if [ "$JAR_HASH" != "$HARNESS_TLA2TOOLS_SHA256" ]; then
  bad "resolved jar sha256 $JAR_HASH does not match pinned $HARNESS_TLA2TOOLS_SHA256"
  printf '\nSUITE FAILED: jar checksum mismatch\n' >&2
  exit 1
fi

# Per-run code-data-sharing cache lives inside BUILD and never in the repo.
export PERSONA_FORMAL_TLC_CDS="$BUILD/tlc-classes.jsa"

###############################################################################
say "Gates 1-4: shared anti-vacuity harness (base runs, graph+probes, ablation, mutants)"
if [ "${SKIP_MUTANTS:-0}" = "1" ]; then
  GATES="1,2,3"
else
  GATES="1,2,3,4"
fi
AV_LOG="$LOGD/anti-vacuity.log"
set +e
python3 -I -B "$HARNESS_DIR/anti_vacuity.py" \
  --module "$MODULE_DIR/module.json" \
  --jar "$JAR" \
  --build-dir "$BUILD_DIR" \
  --gates "$GATES" \
  --json "$BUILD/anti-vacuity.json" >"$AV_LOG" 2>&1
AV_RC=$?
set -e
cat "$AV_LOG"
if [ "$AV_RC" -eq 0 ]; then
  if [ "${SKIP_MUTANTS:-0}" = "1" ]; then
    ok "Gates 1-3 green; Gate 4 mutant matrix skipped (SKIP_MUTANTS=1)"
  else
    ok "Gates 1-4 green (all single-line mutants killed exactly their target)"
  fi
else
  bad "anti-vacuity gates failed (rc=$AV_RC)"
fi
GRAPH_DOT="$BUILD_DIR/graph.dot"

###############################################################################
say "Gate 5: committed real Go JSONL trace corpus refines the graph"
COMMITTED_CORPUS="$MODULE_DIR/traces"
if [ -s "$GRAPH_DOT" ] && [ -d "$COMMITTED_CORPUS" ]; then
  TV_LOG="$LOGD/trace-validate-committed.log"
  set +e
  if [ "$TAMPER_SELFTEST" = "1" ]; then
    python3 -I -B "$HARNESS_DIR/trace_validator.py" "$GRAPH_DOT" \
      --trace-dir "$COMMITTED_CORPUS" --tamper-selftest \
      --json "$BUILD/trace-report-committed.json" >"$TV_LOG" 2>&1
  else
    python3 -I -B "$HARNESS_DIR/trace_validator.py" "$GRAPH_DOT" \
      --trace-dir "$COMMITTED_CORPUS" \
      --json "$BUILD/trace-report-committed.json" >"$TV_LOG" 2>&1
  fi
  TV_RC=$?
  set -e
  cat "$TV_LOG"
  if [ "$TV_RC" -ne 0 ]; then
    bad "committed trace corpus failed refinement/tamper check (rc=$TV_RC)"
  elif [ "$TAMPER_SELFTEST" = "1" ] && ! grep -q "every tamper check was rejected" "$TV_LOG"; then
    bad "committed trace tamper self-test did not report every tamper check rejected"
  else
    ok "committed real-code trace corpus refines the graph"
  fi
else
  bad "committed trace corpus or graph DOT missing"
fi

###############################################################################
say "Gate 6: fresh Go trace regeneration matches the committed corpus byte-for-byte"
if command -v go >/dev/null 2>&1; then
  GO_LOG="$LOGD/go-trace-dispatchcontrol.log"
  set +e
  ( cd "$REPO_ROOT/server" && PERSONA_DISPATCHCONTROL_TRACE_DIR="$FRESH_TRACES" \
      go test -count=1 ./internal/assistant/dispatch/dispatchcontrol \
      -run '^TestDispatchControlTraceExport$' ) >"$GO_LOG" 2>&1
  GO_RC=$?
  set -e
  cat "$GO_LOG"
  FRESH_COUNT="$(find "$FRESH_TRACES" -name '*.jsonl' | wc -l | tr -d ' ')"
  if [ "$GO_RC" -ne 0 ]; then
    bad "Go trace export test failed (see $GO_LOG)"
  elif [ "$FRESH_COUNT" -lt 44 ]; then
    bad "expected at least 44 regenerated trace files, found $FRESH_COUNT"
  elif ! diff -ru "$COMMITTED_CORPUS" "$FRESH_TRACES" >"$LOGD/trace-corpus-diff.log" 2>&1; then
    bad "committed trace corpus differs from fresh Go output (see trace-corpus-diff.log)"
    cat "$LOGD/trace-corpus-diff.log" >&2 || true
  else
    ok "regenerated $FRESH_COUNT real Go trace files match the committed corpus byte-for-byte"
    FV_LOG="$LOGD/trace-validate-fresh.log"
    set +e
    if [ "$TAMPER_SELFTEST" = "1" ]; then
      python3 -I -B "$HARNESS_DIR/trace_validator.py" "$GRAPH_DOT" \
        --trace-dir "$FRESH_TRACES" --tamper-selftest \
        --json "$BUILD/trace-report-fresh.json" >"$FV_LOG" 2>&1
    else
      python3 -I -B "$HARNESS_DIR/trace_validator.py" "$GRAPH_DOT" \
        --trace-dir "$FRESH_TRACES" \
        --json "$BUILD/trace-report-fresh.json" >"$FV_LOG" 2>&1
    fi
    FV_RC=$?
    set -e
    cat "$FV_LOG"
    if [ "$FV_RC" -ne 0 ]; then
      bad "fresh trace corpus failed refinement/tamper check (rc=$FV_RC)"
    elif [ "$TAMPER_SELFTEST" = "1" ] && ! grep -q "every tamper check was rejected" "$FV_LOG"; then
      bad "fresh trace tamper self-test did not report every tamper check rejected"
    else
      ok "freshly regenerated traces refine the graph"
    fi
  fi
else
  bad "go not found; cannot regenerate real dispatchcontrol traces"
fi

###############################################################################
say "Gate 7: rapid property suite"
if command -v go >/dev/null 2>&1; then
  RAPID_LOG="$LOGD/go-rapid-dispatchcontrol.log"
  set +e
  ( cd "$REPO_ROOT/server" && go test -count=1 ./internal/assistant/dispatch/dispatchcontrol \
      -run '^TestRapid' ) >"$RAPID_LOG" 2>&1
  RAPID_RC=$?
  set -e
  cat "$RAPID_LOG"
  if [ "$RAPID_RC" -ne 0 ]; then
    bad "rapid property suite failed (see $RAPID_LOG)"
  else
    ok "rapid property suite passed"
  fi
  SHORT_LOG="$LOGD/go-rapid-short-dispatchcontrol.log"
  set +e
  ( cd "$REPO_ROOT/server" && go test -count=1 -short ./internal/assistant/dispatch/dispatchcontrol \
      -run '^TestRapid' ) >"$SHORT_LOG" 2>&1
  SHORT_RC=$?
  set -e
  cat "$SHORT_LOG"
  if [ "$SHORT_RC" -ne 0 ]; then
    bad "rapid property suite (-short) failed (see $SHORT_LOG)"
  else
    ok "rapid property suite (-short) passed"
  fi
else
  bad "go not found; cannot run dispatchcontrol rapid suite"
fi

###############################################################################
say "Gate 8: repository stays clean of TLC states and rapid fail files"
LEFTOVER="$(find "$HERE" "$REPO_ROOT/server/internal/assistant/dispatch/dispatchcontrol" \( -name 'states' -o -name '*.fail' \) 2>/dev/null | head -20 || true)"
if [ -n "$LEFTOVER" ]; then
  bad "leftover formal artifacts inside repository: $LEFTOVER"
else
  ok "no leftover states/ or *.fail files inside the repository"
fi

###############################################################################
say "Summary"
TOTAL_DT=$(( $(date +%s) - START_EPOCH ))
printf '  total %ss\n' "$TOTAL_DT"
if [ "$FAILURES" -gt 0 ]; then
  printf '\nSUITE FAILED (%d gate(s))\n' "$FAILURES" >&2
  exit 1
fi
if [ "${SKIP_MUTANTS:-0}" = "1" ]; then
  printf '\nALL GATES GREEN (mutants skipped)\n'
else
  printf '\nALL GATES GREEN\n'
fi
