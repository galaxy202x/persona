"""What a go test command said at a commit, kept so the worktrees of one machine run it there once (#42752).

check_fast_compare.py reruns a failing test at the merge base to say whose failure it is. A commit never changes, so
the answer to the same command there is the same for every worktree. Each answer is one small file in base-results,
beside the heavy-build slots' directory:

- Only a clear answer is kept: every named test passed, or the same tests failed in two runs in a row. A timeout, an
  interruption, a build failure, a skip or a command that ran no test is not kept, and the next caller runs it.
- A failure that does not repeat at once is not kept, and a kept answer lasts MAX_AGE. So a test that is only
  sometimes red never stays red (or green) for a commit. CHECK_FAST_BASE_RESULTS=0 neither reads nor keeps answers.
- The name of the file is a digest of everything that can change the answer: the full commit, the module, the whole
  command, the Go version and build settings, and the environment variables tests read (context()). A difference in
  any of them is another file. The file holds the result lines only, not the test's output or the environment.
- One caller runs a command while the others wait on its lock (fcntl.flock), which the system frees when the holder
  dies. A caller inside a heavy-build slot does not wait, since the holder may be waiting for that slot.
- The newest MAX_ENTRIES are kept.
"""
from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import time

try:
    import fcntl
except ImportError:  # Windows: nothing is shared
    fcntl = None

VERSION = 2  # 2: the update switches, CI_BASE_SHA and the opt-in tests' variables joined the key
MAX_AGE = 24 * 60 * 60
MAX_ENTRIES = 500
LOCKS = 64
RESULT = re.compile(r"^--- (PASS|FAIL|SKIP): (\S+)", re.M)
SUMMARY = re.compile(r"^(?:--- |ok\b|FAIL\b|PASS\b).*$", re.M)
# A panic ends the test binary before the tests after it, so it answers for none of them.
UNCLEAR = re.compile(r"\[(?:build|setup) failed\]|no tests to run|^(?:panic|fatal error): ", re.M)
GO_SETTINGS = ("GOVERSION", "GOOS", "GOARCH", "GOFLAGS", "GOEXPERIMENT", "GOTOOLCHAIN", "GODEBUG", "GOFIPS140", "GOAMD64",
               "GOARM", "GOARM64", "CGO_ENABLED", "CC", "CXX", "CGO_CFLAGS", "CGO_CPPFLAGS", "CGO_CXXFLAGS", "CGO_LDFLAGS")
# Variables the server's tests or the go command read from their caller. A new PERSONA_ one counts without being listed,
# as does any with UPDATE in its name (counted()): such a switch makes a test write its golden file and pass. The ones a
# test only gives to a program it starts itself are not here: the caller's value does not reach that program.
PREFIXES = ("PERSONA_", "GO", "CGO_", "PG",
            # Tests that skip unless these are set: live runs, evaluations, browser checks, exports.
            "CCLIVE", "GATEWAYLIVE", "ROUNDLIVE", "KB_LARK_", "NOTIFY_EVAL_", "TIMELINE_EVAL_", "SKILL_IMPORT_QA",
            "TASK_WORKSPACE_QA", "TODO_REPOSITORY_QA", "WORKSPACE_BOARD_QA", "WORKSPACE_NAMING_QA", "TEST_DENO_", "W64_",
            "EVENTBUS_EXPORT_", "JOBRUNNER_", "LINKTRAY_", "WIRE_COUNTS_")
NAMES = ("PATH", "HOME", "TMPDIR", "SHELL", "USER", "TZ", "LANG", "LC_ALL", "CI", "CODEX_HOME", "CLAUDE_CONFIG_DIR",
         "XDG_CONFIG_HOME", "HERDR_SOCKET_PATH", "HERDR_SESSION", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy",
         "https_proxy", "no_proxy", "CI_BASE_SHA", "DOMAIN_LAYERS_MOVES", "UPGRADE_AUDIT_MIN_CLIENT", "AGY_TRACE_SEED",
         "RAPID_SEED", "HC_BIN", "HERDR_LIVE_WORKSPACE", "ORCA_LIVE_META", "PROJECT_TODO_VECTORS_OUT",
         "LINK_MAC_SERVICE_TEST", "NODE_MAC_SERVICE_TEST")
# Different in every worktree or call, and no Go test reads them from its environment.
IGNORED = ("PERSONA_HEAVY_SLOT", "PERSONA_PORT")


def outcome(code, output):
    """("pass" | "fail", the failing tests) when a -v run answers for every test it ran, else None."""
    if UNCLEAR.search(output):
        return None
    results = RESULT.findall(output)
    failed = sorted({name for kind, name in results if kind == "FAIL"})
    if not results or any(kind == "SKIP" for kind, _ in results):
        return None
    if code == 0 and not failed:
        return "pass", failed
    return ("fail", failed) if code == 1 and failed else None


def counted(name):
    """Whether a variable's value can change what a test says."""
    return (name.startswith(PREFIXES) or name in NAMES or "UPDATE" in name) and not name.startswith(IGNORED)


def context(env):
    """What else than the commit and the command decides the answer, or None when go cannot say."""
    try:
        # Outside any module: the commit fixes its own go.mod, and this checkout's must not decide the version.
        done = subprocess.run(["go", "env", "-json", *GO_SETTINGS], cwd=os.path.abspath(os.sep), env=env,
                              capture_output=True, text=True, timeout=60)
        settings = json.loads(done.stdout) if done.returncode == 0 else {}
    except (OSError, ValueError, subprocess.TimeoutExpired):
        return None
    if not isinstance(settings, dict) or not settings.get("GOVERSION"):
        return None
    variables = {name: value for name, value in env.items() if counted(name)}
    return {"go": settings, "env": variables}


class BaseResults:
    def __init__(self, directory, env=None, now=time.time):
        self.env = dict(os.environ if env is None else env)
        self.directory, self.now = directory and Path(directory), now
        self.context = None
        if self.directory and fcntl and self.env.get("CHECK_FAST_BASE_RESULTS") != "0":
            self.context = context(self.env)

    def path(self, commit, module, argv):
        """The file of this command's answer, or None when answers are not shared."""
        if self.context is None:
            return None
        key = json.dumps([VERSION, commit, module, list(argv), self.context], sort_keys=True)
        return self.directory / (hashlib.sha256(key.encode("utf-8", "surrogateescape")).hexdigest() + ".json")

    def find(self, commit, module, argv):
        """(exit code, result lines) kept for the command at the commit, or None."""
        path = self.path(commit, module, argv)
        try:
            entry = json.loads(path.read_text(encoding="utf-8")) if path else None
            if entry and entry["commit"] == commit and 0 <= self.now() - entry["at"] < MAX_AGE:
                code, output = entry["code"], entry["output"]
                return (code, output) if outcome(code, output) else None
        except (OSError, ValueError, KeyError, TypeError):
            pass
        return None

    def run(self, commit, module, argv, compute):
        """compute()'s (exit code, output), or the kept answer when another caller has it."""
        path = self.path(commit, module, argv)
        if path is None or self.env.get("PERSONA_HEAVY_SLOT_HELD"):
            return compute()
        try:
            self.directory.mkdir(mode=0o700, parents=True, exist_ok=True)
            lock = open(self.directory / ("%02d.lock" % (int(path.stem[:8], 16) % LOCKS)), "a")
        except OSError as error:
            print("base results: cannot use %s (%s); running without them" % (self.directory, error.strerror),
                  file=sys.stderr)
            return compute()
        with lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            found = self.find(commit, module, argv)
            if found:
                return found
            code, output = compute()
            answer = outcome(code, output)
            if answer and (answer[0] == "pass" or outcome(*compute()) == answer):
                self.keep(path, commit, argv, code, output)
            return code, output

    def keep(self, path, commit, argv, code, output):
        entry = {"commit": commit, "command": list(argv), "at": self.now(), "code": code,
                 "output": "\n".join(SUMMARY.findall(output)) + "\n"}
        try:
            with tempfile.NamedTemporaryFile("w", encoding="utf-8", dir=self.directory, suffix=".tmp", delete=False) as file:
                json.dump(entry, file)
            os.replace(file.name, path)
            entries = sorted(self.directory.glob("*.json"), key=lambda kept: kept.stat().st_mtime, reverse=True)
            for old in entries[MAX_ENTRIES:]:
                old.unlink(missing_ok=True)
        except OSError:
            pass  # another caller pruned a file first, or the disk is full: the answer is only not kept
