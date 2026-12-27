#!/usr/bin/env python3
"""Every official Go extension reports the version of the manifest it embeds.

An automatic patch release changes only that manifest, through the build overlay of package.sh. A program with a
version of its own then answers the handshake with the old one, and the hub refuses the package (#44029).

Each program is built for this machine only, with the manifest overlaid the way package.sh does it and with an SDK whose
Serve prints the program's version and exits. No extension code past that point runs: no hub, settings or network.

Usage: python3 -I scripts/extensions/check-program-version.py [<extension id>...]   (all of them without ids)
"""
import json
import os
import pathlib
import subprocess
import sys
import tempfile

HERE = pathlib.Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import manifest as manifests

ROOT = HERE.parent.parent
SDK = ROOT / "sdk/go/ext/ext.go"
SERVE = "func Serve(ctx context.Context, in io.Reader, out io.Writer, prog Program) error {\n"
VERSION = "99.0.1"


def programs(manifest):
    """The arguments of each program package.sh builds with Go: a command that is a platform map."""
    sides = [manifest.get("runtime") or {}, manifest.get("node") or {}]
    return [side.get("args") or [] for side in sides if isinstance(side.get("command"), dict)]


def reported(id, manifest, sdk, tmp):
    """What each program of the extension says its version is, or why it says nothing."""
    source = pathlib.Path(manifests.path(id)).resolve()
    overlaid = tmp / "persona-extension.json"
    overlaid.write_text(json.dumps(dict(manifest, version=VERSION), ensure_ascii=False), encoding="utf-8")
    overlay = tmp / "overlay.json"
    overlay.write_text(json.dumps({"Replace": {str(source): str(overlaid), str(SDK): str(sdk)}}), encoding="utf-8")
    binary = tmp / "program"
    build = subprocess.run(["go", "-C", source.parent, "build", "-buildvcs=false", "-ldflags=-s -w",
                            "-overlay", overlay, "-o", binary, "."],
                           env=dict(os.environ, CGO_ENABLED="0"), capture_output=True, text=True)
    if build.returncode:
        return ["does not build: " + build.stderr.strip()]
    env = {"PATH": os.environ["PATH"], "HOME": str(tmp), "TMPDIR": str(tmp),
           "PERSONA_EXTENSION_ID": id, "PERSONA_EXTENSION_DIR": str(source.parent),
           "PERSONA_EXTENSION_DATA": str(tmp), "PERSONA_EXTENSION_SOCKET": str(tmp / "s")}
    answers = []
    for args in programs(manifest):
        run = subprocess.run([binary, *args], env=env, cwd=tmp, stdin=subprocess.DEVNULL,
                             capture_output=True, text=True, timeout=30)
        answers.append(run.stdout if run.returncode == 0 else f"exit {run.returncode}: {run.stderr.strip()}")
    return answers


def main():
    text = SDK.read_text(encoding="utf-8")
    if text.count(SERVE) != 1:
        raise SystemExit(f"{SDK.relative_to(ROOT)}: Serve is not where this check looks for it")
    checked, failed = 0, 0
    with tempfile.TemporaryDirectory(prefix="pv-") as tmp:
        tmp = pathlib.Path(tmp).resolve()
        sdk = tmp / "ext.go"
        sdk.write_text(text.replace(SERVE, SERVE + "\tfmt.Print(prog.Version)\n\tos.Exit(0)\n"), encoding="utf-8")
        for id in sys.argv[1:] or manifests.ids():
            manifest = manifests.load(id)
            if not programs(manifest):
                continue
            checked += 1
            with tempfile.TemporaryDirectory(dir=tmp) as own:
                wrong = [a for a in reported(id, manifest, sdk, pathlib.Path(own)) if a != VERSION]
            for answer in wrong:
                print(f"{id}: packaged as {VERSION}, the program says {answer!r}. "
                      "Read ext.Program's Version from the embedded persona-extension.json.", file=sys.stderr)
            failed += bool(wrong)
    print(f"program versions: {checked} Go extensions checked, {failed} wrong")
    return failed > 0


if __name__ == "__main__":
    sys.exit(main())
