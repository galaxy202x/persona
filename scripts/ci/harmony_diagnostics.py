"""Stream Hvigor output and reject invalid ArkUI monitor dependencies on a successful build."""

import re
import signal
import subprocess
import sys


INVALID_MONITOR = b"The '@Monitor' decorator needs to monitor the state variables that exist."
COLOR = re.compile(rb"\x1b\[[0-?]*[ -/]*[@-~]")


def forward(stream):
    pending = b""
    invalid = 0
    while chunk := stream.read1(65536):
        sys.stdout.buffer.write(chunk)
        sys.stdout.buffer.flush()
        # Only the diagnostic copy waits for a line boundary. Keep progress output and colors intact.
        lines, _, pending = (pending + chunk.replace(b"\r", b"\n")).rpartition(b"\n")
        invalid += COLOR.sub(b"", lines).count(INVALID_MONITOR)
    return invalid + COLOR.sub(b"", pending).count(INVALID_MONITOR)


def main():
    # scripts/ci/run.py cancels the process group via killpg, so build receives SIGTERM directly.
    # Catch (never SIG_IGN, which execve would inherit) so this wrapper stays alive to drain and reap build.
    cancelled = False
    build = None

    def _on_term(_signum, _frame):
        nonlocal cancelled
        if build is None:
            cancelled = True

    previous_term = signal.signal(signal.SIGTERM, _on_term)
    try:
        if cancelled:
            return 128 + int(signal.SIGTERM)
        try:
            build = subprocess.Popen(["hvigorw", *sys.argv[1:]], stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        except OSError as error:
            print(f"harmony-native: FAIL could not start hvigorw: {error}", file=sys.stderr)
            return 127
        with build:
            invalid = forward(build.stdout)
    finally:
        signal.signal(signal.SIGTERM, previous_term)
    if build.returncode:
        return build.returncode if build.returncode > 0 else 128 - build.returncode
    if invalid:
        print(f"harmony-native: FAIL {invalid} invalid @Monitor diagnostics", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
