#!/usr/bin/env bash
# Local opt-in formal verification lane for the Wave U1 outbound preview
# full-content visibility contract (issue #40625).
#
# Runs the bounded OutboundPreviewU1 TLA+ model through the shared L1 harness
# (Gates 1-4: base TLC, graph + BFS-minimal probes, ablation, single-line
# mutants), runs the four unreachable safety probes with isolated metadirs,
# verifies source anchors, checks the deterministic fixture-model reference
# traces byte-for-byte and refines them against the fresh TLC graph with the
# shared harness trace validator and its unconditional tamper self-test. This lane is deliberately NOT wired into any hosted GitHub Actions
# workflow; it never installs Java and fails fast when JDK 17+ is absent.
#
# Usage:
#   /bin/bash scripts/ci/verify_formal_outboundpreview.sh [--tamper-selftest]
#   /bin/bash scripts/ci/verify_formal_outboundpreview.sh [--no-tamper-selftest]
#   /bin/bash scripts/ci/verify_formal_outboundpreview.sh [--skip-mutants]
#   TLA2TOOLS_JAR=/path/to/tla2tools.jar /bin/bash scripts/ci/verify_formal_outboundpreview.sh
#   TLA_JAR=/path/to/tla2tools.jar /bin/bash scripts/ci/verify_formal_outboundpreview.sh
#   SKIP_MUTANTS=1 /bin/bash scripts/ci/verify_formal_outboundpreview.sh
#
# Environment:
#   TLA2TOOLS_JAR  explicit pinned tla2tools.jar path; takes precedence over TLA_JAR
#   TLA_JAR        fallback explicit pinned tla2tools.jar path
#   SKIP_MUTANTS   set to 1 (or pass --skip-mutants) to skip Gate 4
#   TMPDIR, WORK   absolute work directory roots; spaces are allowed, unsafe characters are rejected
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
HERE="$REPO_ROOT/spec/formal/outboundpreview"
HARNESS_DIR="$REPO_ROOT/spec/formal/harness"

usage() {
  sed -n '2,27p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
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
# absolute physical path before mktemp or Java options use it. Spaces are kept.
outbound_canonical_dir() {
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

outbound_cleanup() {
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
trap outbound_cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

RAW_TMPDIR="${TMPDIR:-/tmp}"
RAW_WORK="${WORK:-$RAW_TMPDIR}"
if ! TMP_BASE="$(outbound_canonical_dir "$RAW_TMPDIR")"; then
  printf 'FAIL: TMPDIR=%s is not an existing safe absolute directory\n' "$RAW_TMPDIR" >&2
  exit 1
fi
if ! WORK_BASE="$(outbound_canonical_dir "$RAW_WORK")"; then
  printf 'FAIL: WORK=%s is not an existing safe absolute directory\n' "$RAW_WORK" >&2
  exit 1
fi
BUILD="$(mktemp -d "$WORK_BASE/persona-formal-outboundpreview.XXXXXX")"
if ! BUILD="$(outbound_canonical_dir "$BUILD")"; then
  printf 'FAIL: temporary work directory could not be canonicalized\n' >&2
  exit 1
fi
harness_register_cleanup_path "$BUILD"
MODULE_DIR="$BUILD/module"
BUILD_DIR="$BUILD/av"
LOGD="$BUILD/logs"
TLC_TMP="$BUILD/tlc-tmp"
mkdir -p "$MODULE_DIR" "$BUILD_DIR" "$LOGD" "$TLC_TMP"
if ! TLC_TMP="$(outbound_canonical_dir "$TLC_TMP")"; then
  printf 'FAIL: private TLC temp directory could not be canonicalized\n' >&2
  exit 1
fi
# Canonical absolute TMPDIR so child processes never inherit a relative path.
export TMPDIR="$TMP_BASE"
# Append after any caller JAVA_TOOL_OPTIONS so HotSpot last-wins applies and
# concurrent TLC JVMs share no private java.io.tmpdir; quote for spaces.
if [ -n "${JAVA_TOOL_OPTIONS:-}" ]; then
  JAVA_TOOL_OPTIONS="${JAVA_TOOL_OPTIONS} -Djava.io.tmpdir=\"$TLC_TMP\""
else
  JAVA_TOOL_OPTIONS="-Djava.io.tmpdir=\"$TLC_TMP\""
fi
export JAVA_TOOL_OPTIONS
harness_register_tlc_dir "$MODULE_DIR"
cp "$HERE/module.json" "$HERE/OutboundPreviewU1.tla" "$MODULE_DIR/"
cp -R "$HERE/cfg" "$HERE/traces" "$HERE/tools" "$MODULE_DIR/"

say "OutboundPreviewU1 formal suite (issue #40625, local opt-in)"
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
  for candidate in "$BUILD/tla2tools.jar" "/tmp/tla-tools/tla2tools.jar" \
      "${HOME:-}/.cache/persona-formal/tla2tools.jar"; do
    if [ -n "$candidate" ] && [ -f "$candidate" ]; then
      candidate_hash="$(sha256_of "$candidate" || true)"
      if [ "$candidate_hash" = "$HARNESS_TLA2TOOLS_SHA256" ]; then
        printf '%s\n' "$candidate"
        return 0
      fi
    fi
  done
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

export PERSONA_FORMAL_TLC_CDS="$BUILD/tlc-classes.jsa"
export PERSONA_FORMAL_HARNESS="$HARNESS_DIR"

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
say "Unreachable safety probes (four Safety* configs with isolated metadirs)"
SAFETY_RC=0
SAFETY_COUNT=0
mkdir -p "$BUILD/probe-states"
for cfg in "$MODULE_DIR"/cfg/probe_Safety*.cfg; do
  [ -f "$cfg" ] || continue
  SAFETY_COUNT=$((SAFETY_COUNT + 1))
  name="$(basename "$cfg" .cfg)"
  base="${name#probe_}"
  metadir="$BUILD/probe-states/$base"
  mkdir -p "$metadir"
  log="$LOGD/$name.log"
  set +e
  ( cd "$MODULE_DIR" && java -jar "$JAR" -metadir "$metadir" -cleanup -config "cfg/$name.cfg" OutboundPreviewU1.tla ) >"$log" 2>&1
  rc=$?
  set -e
  if [ "$rc" -ne 0 ]; then
    bad "safety probe $base exited $rc (expected 0)"
    SAFETY_RC=1
    cat "$log" >&2 || true
  elif grep -q 'Error:' "$log"; then
    bad "safety probe $base log contains Error:"
    SAFETY_RC=1
    cat "$log" >&2 || true
  elif grep -Eqi 'Invariant .* violated' "$log"; then
    bad "safety probe $base log reports an invariant violation"
    SAFETY_RC=1
    cat "$log" >&2 || true
  elif ! grep -q 'Model checking completed. No error has been found.' "$log"; then
    bad "safety probe $base log lacks the TLC success line"
    SAFETY_RC=1
    cat "$log" >&2 || true
  else
    ok "safety probe $base clean (exit 0, no Error or invariant violation)"
  fi
done
if [ "$SAFETY_COUNT" -ne 4 ]; then
  bad "expected 4 unreachable safety probe configs, found $SAFETY_COUNT"
elif [ "$SAFETY_RC" -eq 0 ]; then
  ok "all 4 unreachable safety probes finished clean with isolated metadirs"
fi

###############################################################################
say "Source anchor drift check (server and client declarations)"
AC_LOG="$LOGD/anchor-check.log"
set +e
python3 -I -B "$MODULE_DIR/tools/anchor_check.py" \
  --repo-root "$REPO_ROOT" --json "$BUILD/anchors.json" >"$AC_LOG" 2>&1
AC_RC=$?
set -e
cat "$AC_LOG"
if [ "$AC_RC" -eq 0 ]; then
  ok "all source anchors resolve on HEAD"
else
  bad "source anchor check failed (rc=$AC_RC)"
fi

###############################################################################
say "Deterministic fixture-model reference trace check and refinement"
EMIT_LOG="$LOGD/emit-traces.log"
set +e
python3 -I -B "$MODULE_DIR/tools/emit_traces.py" --trace-dir "$HERE/traces" --check >"$EMIT_LOG" 2>&1
EMIT_RC=$?
set -e
cat "$EMIT_LOG"
if [ "$EMIT_RC" -eq 0 ]; then
  ok "committed fixture-model reference traces match the deterministic emitter byte-for-byte"
else
  bad "fixture-model reference trace check failed (rc=$EMIT_RC)"
fi
if [ -s "$GRAPH_DOT" ]; then
  TV_LOG="$LOGD/trace-validate.log"
  set +e
  if [ "$TAMPER_SELFTEST" = "1" ]; then
    python3 -I -B "$HARNESS_DIR/trace_validator.py" "$GRAPH_DOT" \
      --trace-dir "$MODULE_DIR/traces" --tamper-selftest \
      --json "$BUILD/trace-report.json" >"$TV_LOG" 2>&1
  else
    python3 -I -B "$HARNESS_DIR/trace_validator.py" "$GRAPH_DOT" \
      --trace-dir "$MODULE_DIR/traces" \
      --json "$BUILD/trace-report.json" >"$TV_LOG" 2>&1
  fi
  TV_RC=$?
  set -e
  cat "$TV_LOG"
  if [ "$TV_RC" -ne 0 ]; then
    bad "fixture-model trace refinement/tamper check failed (rc=$TV_RC)"
  elif [ "$TAMPER_SELFTEST" = "1" ] && ! grep -q "every tamper check was rejected" "$TV_LOG"; then
    bad "trace tamper self-test did not report every tamper check rejected"
  else
    ok "fixture-model reference traces refine the graph"
  fi
else
  bad "graph DOT missing; cannot refine fixture-model traces"
fi

###############################################################################
say "Repository stays clean of TLC states and fail files"
LEFTOVER="$(find "$HERE" \( -name 'states' -o -name '*.fail' -o -name '*_TTrace_*' \) 2>/dev/null | head -20 || true)"
if [ -n "$LEFTOVER" ]; then
  bad "leftover formal artifacts inside repository: $LEFTOVER"
else
  ok "no leftover states/, *_TTrace_* or *.fail files inside the repository"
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
