#!/usr/bin/env python3
"""Two-phase OCI publication: push packages, then anonymously verify a saved plan for signing.

The read-only audit reads the distribution repository. Publication commands require the monorepo
source identity; OCI and Release distribution remain on nwverse/persona-extensions.
"""
import argparse
import copy
import gzip
import hashlib
import io
import os
import posixpath
import pathlib
import re
import stat
import subprocess
import sys
import tarfile
import tempfile
from typing import NamedTuple

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import catalog
import catalog_l10n
import downloads
import icons
import index
import manifest as manifests
import oci

SOURCE_REPOSITORY = catalog.SOURCE_REPOSITORY
SOURCE_REPOSITORY_ID = catalog.SOURCE_REPOSITORY_ID
DISTRIBUTION_REPOSITORY = catalog.DISTRIBUTION_REPOSITORY
DISTRIBUTION_REPOSITORY_ID = catalog.DISTRIBUTION_REPOSITORY_ID
# Historical alias for the OCI/Release distribution identity.
FINAL_REPOSITORY = DISTRIBUTION_REPOSITORY
CLEANED_REPOSITORY_ID = DISTRIBUTION_REPOSITORY_ID
TRUSTED_BRANCHES = {"main"}
PUBLISH_WORKFLOW = ".github/workflows/extensions-publish.yml"
# The Actions REST jobs API returns the job's display name, not its YAML key.
PACKAGES_JOB_NAME = "Build and push OCI packages"


def gh(*args):
    try:
        result = subprocess.run(["gh", *map(str, args)], capture_output=True, timeout=180)
    except (OSError, subprocess.TimeoutExpired):
        # A missing binary or a timeout must fail closed without exposing the subprocess diagnostic.
        raise ValueError("GitHub read operation failed: " + str(args[0])) from None
    if result.returncode:
        raise ValueError("GitHub read operation failed: " + str(args[0]))
    return result.stdout


def identity(repository, repository_id, ref):
    # The source checkout is the monorepo. Name alone is insufficient: a fork or the former
    # distribution repository must never publish with this trusted provenance.
    if not isinstance(repository, str) or repository != SOURCE_REPOSITORY:
        raise ValueError("publication cutover requires the nwverse/persona monorepo identity")
    # bool is a subclass of int and must be rejected explicitly; only a real integer or a
    # pure decimal id string is accepted (GitHub emits both forms across CLI and API).
    if isinstance(repository_id, bool) or not isinstance(repository_id, (int, str)):
        raise ValueError("publication cutover requires the nwverse/persona monorepo identity")
    if isinstance(repository_id, str):
        # GitHub sends the CLI id as a decimal string; compare against the canonical digits so
        # whitespace, signs, leading zeros and non-numeric input never coerce into a match.
        if not re.fullmatch(r"[0-9]+", repository_id) or \
                repository_id != str(SOURCE_REPOSITORY_ID):
            raise ValueError("publication cutover requires the nwverse/persona monorepo identity")
    elif repository_id != SOURCE_REPOSITORY_ID:
        raise ValueError("publication cutover requires the nwverse/persona monorepo identity")
    # A tag named main has the same short name: only the full branch ref is trusted.
    if not isinstance(ref, str) or not ref.startswith("refs/heads/") or \
            ref[len("refs/heads/"):] not in TRUSTED_BRANCHES:
        raise ValueError("publication requires trusted main")


def cutover_gate(args):
    if not args.confirm_cutover:
        raise ValueError("explicit --confirm-cutover is required")
    # Check identity before credentials, downloads, builds or writes. API failures are not confirmation.
    identity(args.repository, args.repository_id, args.ref)
    remote = catalog.loads(gh("api", "repos/" + args.repository))
    identity(remote["full_name"], remote["id"], args.ref)
    if index.git("rev-parse", "HEAD").decode().strip() != index.full_sha(args.head_sha):
        raise ValueError("checkout differs from trusted Actions SHA")
    index.git("diff", "--exit-code", "HEAD", "--", "extensions", "catalog/l10n.json")
    inventory = source_inventory()
    if inventory != index.tree_inventory(args.head_sha):
        raise ValueError("checkout inventory differs from trusted source commit")


def archive_matches(data, package):
    if oci.digest(data) != "sha256:" + package["sha256"] or len(data) != package["size"]:
        raise ValueError("cleaned Release archive checksum or size mismatch")


def safe_path(path):
    return manifests.inside(path) and not any(ord(c) < 32 or ord(c) == 127 for c in path)


# Match source.go's compressed/unpacked regular-file, manifest.go's manifest, and source_runtime.go's bundle limits.
PACKAGE_MOST = catalog.PACKAGE_MOST
PACKAGE_FILES = 20000
MANIFEST_MOST = 256 * 1024
SOURCE_BUNDLE_MOST = 16 * 1024 * 1024
MAX_MEMBERS = 40000  # Also bound directories and metadata/header floods.
MAX_TAR_BYTES = PACKAGE_MOST + MAX_MEMBERS * 1024 + 10240


def _write_bytes_atomic(path, data):
    """Write data via a same-directory temporary file and atomic rename so crashes never truncate outputs."""
    target = pathlib.Path(path)
    temporary_path = None
    try:
        with tempfile.NamedTemporaryFile(
            mode="wb",
            dir=target.parent,
            prefix=f".{target.name}.",
            suffix=".tmp",
            delete=False,
        ) as temporary:
            temporary_path = pathlib.Path(temporary.name)
            temporary.write(data)
            temporary.flush()
            os.fsync(temporary.fileno())
        os.chmod(temporary_path, 0o644)
        os.replace(temporary_path, target)
        temporary_path = None
    finally:
        if temporary_path is not None:
            try:
                temporary_path.unlink()
            except OSError:
                pass


class ScanBudget:
    def __init__(self, stream):
        self.stream, self.left = stream, MAX_TAR_BYTES

    def read(self, size=-1):
        # A missing or negative size means "read until EOF" for an unbounded stream. Never pass that
        # sentinel to the underlying stream: cap every call to the remaining budget plus the one
        # byte used to detect overflow, so a caller cannot trigger an unbounded decompressed read.
        if size is None or size < 0:
            want = self.left + 1
        else:
            want = min(size, self.left + 1)
        data = self.stream.read(want)
        self.left -= len(data)
        if self.left < 0:
            raise ValueError("archive exceeds decompressed scan budget")
        return data


class BoundedTarInfo(tarfile.TarInfo):
    @classmethod
    def frombuf(cls, *args):
        member = super().frombuf(*args)
        # tarfile otherwise allocates PAX/GNU metadata before yielding a member.
        if member.type in (tarfile.XHDTYPE, tarfile.XGLTYPE, tarfile.GNUTYPE_LONGNAME,
                           tarfile.GNUTYPE_LONGLINK) and member.size > MANIFEST_MOST:
            raise ValueError("archive metadata exceeds scan budget")
        return member


def scan_archive(data, extension_id, capture=(), image_capture=(), bundle_capture=()):
    if not isinstance(data, (bytes, bytearray)):
        raise ValueError("archive input must be bytes")
    if len(data) > PACKAGE_MOST:
        raise ValueError("archive exceeds compressed byte limit")
    files, saved, names = {}, {}, set()
    count = total = members = 0
    try:
        with gzip.GzipFile(fileobj=io.BytesIO(data)) as compressed:
            budget = ScanBudget(compressed)
            with tarfile.open(fileobj=budget, mode="r|", tarinfo=BoundedTarInfo) as archive:
                for member in archive:
                    members += 1
                    if members > MAX_MEMBERS:
                        raise ValueError("archive has too many members")
                    path = member.name.removeprefix("./")
                    if member.isdir():
                        path = path.removesuffix("/")
                    if not safe_path(path) or not (path == extension_id or path.startswith(extension_id + "/")):
                        raise ValueError("archive has an unsafe path or wrong package root")
                    if path in names:
                        raise ValueError("archive has duplicate paths")
                    names.add(path)
                    if member.isdir():
                        if member.size != 0:
                            raise ValueError("archive directory is not empty")
                    elif member.type in (tarfile.REGTYPE, tarfile.AREGTYPE) and member.sparse is None:
                        count += 1
                        total += member.size
                        if count > PACKAGE_FILES:
                            raise ValueError("archive has more than 20000 files")
                        if member.size < 0 or total > PACKAGE_MOST:
                            raise ValueError("archive exceeds unpacked byte limit")
                        rel = path[len(extension_id) + 1:]
                        if not rel:
                            raise ValueError("archive root is not a directory")
                        files[rel] = (member.mode, member.size)
                        if rel in ("persona-extension.json", "persona-plugin.json") and member.size > MANIFEST_MOST:
                            raise ValueError("archive manifest exceeds 256 KiB")
                        # Keep bounded JSON/referenced text, explicit icon bytes and Deno source bundles,
                        # never runtime binaries or arbitrary archive contents.
                        if ((rel.endswith(".json") and member.size <= MANIFEST_MOST) or
                                (rel in capture and member.size <= MANIFEST_MOST) or
                                (rel in image_capture and member.size <= icons.MAX_BYTES) or
                                (rel in bundle_capture and member.size <= SOURCE_BUNDLE_MOST)):
                            extracted = archive.extractfile(member)
                            if extracted is None:
                                raise ValueError("archive member could not be extracted")
                            # Read at most the declared size plus one byte and require exactly the
                            # declared length: a short read means truncation, a long one a mismatch.
                            raw = extracted.read(member.size + 1)
                            if len(raw) != member.size:
                                raise ValueError("archive member size mismatch or truncated data")
                            saved[rel] = raw
                    else:
                        raise ValueError("archive member is not an ordinary file or directory")
                    # Streaming tarfile still caches TarInfo objects on older Python versions.
                    archive.members.clear()
            # Drain padding/trailing gzip bytes under the same budget and verify gzip integrity.
            while budget.read(64 * 1024):
                pass
    except (tarfile.TarError, EOFError, OSError, RecursionError) as error:
        raise ValueError("invalid or truncated archive") from error
    if "persona-extension.json" not in saved:
        raise ValueError("archive has no regular extension manifest")
    # No file may be used as a parent directory, even if header order masks it.
    for path in names:
        parent = posixpath.dirname(path)
        while parent and parent != extension_id:
            if parent[len(extension_id) + 1:] in files:
                raise ValueError("archive file is used as a directory")
            parent = posixpath.dirname(parent)
    return catalog.loads(saved["persona-extension.json"]), files, saved


def archive_manifest(data, extension_id):
    return scan_archive(data, extension_id)[0]


def normalized_runtime(manifest):
    """Runtime comparison view that omits the rebuilt Deno bundle digest.

    An automatic version override inlines the new version into the source bundle, so its digest is a
    build output rather than the tracked reference-bundle digest. check_archive still verifies the
    shipped bytes against the archive manifest's own digest; only equality with the catalog manifest
    relaxes this one derived field.
    """
    runtime = manifest.get("runtime") if isinstance(manifest, dict) else None
    if not isinstance(runtime, dict):
        return runtime
    source = runtime.get("source")
    if not isinstance(source, dict) or "sha256" not in source:
        return runtime
    normalized = dict(runtime)
    normalized["source"] = {key: value for key, value in source.items() if key != "sha256"}
    return normalized


def normalized_manifest(manifest):
    if not isinstance(manifest, dict) or not isinstance(manifest.get("runtime"), dict):
        return manifest
    result = dict(manifest)
    result["runtime"] = normalized_runtime(manifest)
    return result


def _assistant_entries(manifest):
    contributes = manifest.get("contributes") if isinstance(manifest, dict) else None
    if contributes is None:
        return []
    if not isinstance(contributes, dict):
        raise ValueError("archive contributes must be a JSON object")
    assistants = contributes.get("assistant")
    if assistants is None:
        return []
    if not isinstance(assistants, list) or any(not isinstance(item, dict) for item in assistants):
        raise ValueError("archive contributes.assistant must be an array of objects")
    return assistants


def check_archive(data, expected, strict=False, platform="any"):
    actual, files, saved = scan_archive(data, expected["id"])
    if not isinstance(actual, dict):
        raise ValueError("archive extension manifest must be a JSON object")
    if "persona-plugin.json" in files:
        if "persona-plugin.json" not in saved:
            raise ValueError("archive legacy manifest exceeds JSON limit")
        legacy = catalog.loads(saved["persona-plugin.json"])
        if not isinstance(legacy, dict) or catalog.canonical_json(legacy) != catalog.canonical_json(actual):
            raise ValueError("archive legacy manifest differs from persona-extension.json")
    gates = {a["gate"] for m in (actual, expected) for a in _assistant_entries(m)
             if isinstance(a.get("gate"), str) and a["gate"]}
    if any(path in files and path not in saved for path in gates):
        # Gates contain JSON but have no required suffix. A bounded second pass also handles gates
        # appearing before the manifest, without retaining every small binary/text file in memory.
        _, _, saved = scan_archive(data, expected["id"], capture=gates)
    if actual.get("id") != expected["id"] or actual.get("version") != expected["version"]:
        raise ValueError("archive extension identity differs from catalog")
    if strict and normalized_manifest(actual) != normalized_manifest(expected):
        raise ValueError("new-version archive manifest differs from source")
    expected_runtime = expected.get("runtime")
    actual_runtime = actual.get("runtime")
    if expected_runtime is not None and not isinstance(expected_runtime, dict):
        raise ValueError("archive runtime must be a JSON object")
    if actual_runtime is not None and not isinstance(actual_runtime, dict):
        raise ValueError("archive runtime must be a JSON object")
    commands = (expected_runtime or {}).get("command", {})
    if not isinstance(commands, (dict, str)):
        raise ValueError("archive runtime command is not a string or platform map")
    if (actual_runtime or {}).get("command", {}) != commands:
        raise ValueError("archive runtime platform mapping differs from catalog")
    if normalized_runtime(actual) != normalized_runtime(expected):
        raise ValueError("archive source runtime differs from catalog")
    oci.version_tag(expected["version"], platform)
    if isinstance(commands, dict) and commands and platform != "any" and platform not in commands:
        raise ValueError("archive runtime does not declare package platform")

    def required(path, executable=False):
        if not safe_path(path) or path not in files:
            raise ValueError("archive is missing a regular " + ("platform binary" if executable else "referenced file"))
        if executable and files[path][0] & 0o111 == 0:
            raise ValueError("archive platform binary is not executable")

    if isinstance(commands, str):
        selected = [commands]
    else:
        selected = commands.values() if platform == "any" else ([commands[platform]] if commands else [])
    for path in selected:
        required(path, True)
    if isinstance(commands, dict) and not files.keys().isdisjoint(set(commands.values()) - set(selected)):
        raise ValueError("archive holds another platform's program")
    # Node programs are shipped to other computers: hub checks all declared node commands.
    for m in (actual, expected):
        node = m.get("node")
        if node is None:
            continue
        if not isinstance(node, dict):
            raise ValueError("archive node runtime must be a JSON object")
        node_commands = node.get("command", {})
        if isinstance(node_commands, str):
            required(node_commands, True)
        elif isinstance(node_commands, dict):
            for path in node_commands.values():
                required(path, True)
        else:
            raise ValueError("archive node command must be a string or platform map")
    # So are a skill's programs (contributes.skills[].programs, nwverse/persona#16265): the hub hands each computer
    # that runs the skill its own platform's build, so every declared build is in every package.
    for m in (actual, expected):
        contributes = m.get("contributes") or {}
        if not isinstance(contributes, dict):
            raise ValueError("archive contributes must be a JSON object")
        skills = contributes.get("skills", [])
        if not isinstance(skills, list):
            raise ValueError("archive contributes.skills must be an array")
        for skill in skills:
            if not isinstance(skill, dict):
                raise ValueError("archive skill entry must be an object")
            programs = skill.get("programs") or {}
            if not isinstance(programs, dict) or not all(isinstance(c, dict) for c in programs.values()):
                raise ValueError("archive skill programs are not platform maps")
            for builds in programs.values():
                for path in builds.values():
                    required(path, True)
    runtime = actual_runtime or {}
    if runtime.get("mode") == "deno":
        source = runtime.get("source")
        if (not isinstance(source, dict)
                or not isinstance(source.get("sha256"), str)
                or not re.fullmatch(r"[0-9a-f]{64}", source["sha256"])
                or not isinstance(source.get("entry"), str) or not source["entry"]
                or not isinstance(source.get("bundle"), str) or not source["bundle"]):
            raise ValueError("source runtime is incomplete")
        required(source["bundle"])
        _, _, source_data = scan_archive(data, expected["id"], bundle_capture={source["bundle"]})
        bundle_bytes = source_data.get(source["bundle"])
        if bundle_bytes is None:
            raise ValueError("source runtime bundle exceeds size limit or is missing")
        if not bundle_bytes or hashlib.sha256(bundle_bytes).hexdigest() != source["sha256"]:
            raise ValueError("source runtime bundle digest mismatch")
    for m in (actual, expected):
        for _, path, kind in manifests.referenced(m):
            if not safe_path(path):
                raise ValueError("archive reference has an unsafe path")
            required(path + "/SKILL.md" if kind == "skill" else path)
        for assistant in _assistant_entries(m):
            if not assistant.get("gate"):
                continue
            gate_path = assistant["gate"]
            if not isinstance(gate_path, str) or gate_path not in saved:
                raise ValueError("archive gate is missing or exceeds JSON limit")
            gate = catalog.loads(saved[gate_path])
            if not isinstance(gate, dict):
                raise ValueError("archive gate must be a JSON object")
            script = gate.get("script")
            if not safe_path(script):
                raise ValueError("archive gate script has an unsafe path")
            assistant_skills = assistant.get("skills", [])
            if not isinstance(assistant_skills, list) or any(not isinstance(s, str) for s in assistant_skills):
                raise ValueError("archive assistant skills must be a list of paths")
            matching = [skill for skill in assistant_skills
                        if script.startswith(posixpath.basename(skill) + "/")]
            if len(matching) != 1:
                raise ValueError("archive gate script is not in a unique declared skill")
            required(posixpath.join(posixpath.dirname(matching[0]), script))
    actual_normalized = normalized_manifest(actual)
    expected_normalized = normalized_manifest(expected)
    return sorted(k for k in actual_normalized.keys() | expected_normalized.keys()
                  if actual_normalized.get(k) != expected_normalized.get(k))


def check_entry_archive(data, entry, strict=False, platform="any", *, compare_source_icon=True):
    m = entry["manifest"]
    result = check_archive(data, m, strict, platform)
    icon = entry.get("icon")
    if icon:
        if not catalog.valid_icon_path(icon):
            raise ValueError("archive icon path is unsafe")
        _, _, saved = scan_archive(data, m["id"], image_capture={icon})
        if icon not in saved:
            raise ValueError("archive is missing its icon or icon exceeds size limit")
        icons.validate_image(saved[icon], icon)
        if compare_source_icon:
            # The URL and package must show exactly the reviewed source image.
            expected = (catalog.ROOT / "extensions" / m["id"] / icon).read_bytes()
            if saved[icon] != expected:
                raise ValueError("archive icon differs from trusted source")
    return result


def cleaned_archive(repository, entry, package, destination):
    m = entry["manifest"]
    platform = catalog.package_platform(package)
    expected_name = oci.filename(m["id"], m["version"], platform)
    expected_tag = m["id"] + "-v" + m["version"]
    if package["url"] != f"release:{expected_tag}/{expected_name}":
        raise ValueError("bootstrap requires the frozen cleaned Release reference")
    remote = catalog.loads(gh("api", f"repos/{repository}/releases/tags/{expected_tag}"))
    assets = [a for a in remote["assets"] if a["name"] == expected_name]
    if len(assets) != 1 or assets[0].get("digest") != "sha256:" + package["sha256"] or assets[0]["size"] != package["size"]:
        raise ValueError("cleaned Release asset metadata differs from frozen signed catalog")
    # One fresh empty directory per downloaded archive; gh only downloads, nothing is executed here.
    directory = pathlib.Path(tempfile.mkdtemp(prefix=m["id"] + "-", dir=destination))
    gh("release", "download", expected_tag, "--repo", repository, "--pattern", expected_name, "--dir", directory)
    data = (directory / expected_name).read_bytes()
    archive_matches(data, package)
    # Cleaned historical archives can have scrubbed descriptive fields. The approved frozen signature
    # pins their exact bytes; never rebuild or rewrite them to make descriptive metadata match.
    differences = check_archive(data, m, platform=platform)
    return data, {"release_id": remote["id"], "tag": remote["tag_name"], "asset_id": assets[0]["id"],
                  "filename": expected_name, "sha256": package["sha256"], "size": len(data),
                  "runtime_platforms": sorted(m.get("runtime", {}).get("command", {})),
                  "manifest_field_differences": differences}


def audit(args):
    repository = args.repository
    if repository == SOURCE_REPOSITORY:
        repository = getattr(args, "distribution_repository", DISTRIBUTION_REPOSITORY)
    remote = catalog.loads(gh("api", "repos/" + repository))
    if remote["full_name"] != DISTRIBUTION_REPOSITORY or remote["id"] != DISTRIBUTION_REPOSITORY_ID:
        raise ValueError("audit source is not the approved distribution repository")
    _, body = catalog.verified(args.catalog)
    destination = pathlib.Path(args.output)
    destination.mkdir(parents=True, exist_ok=False)
    release_lines = gh("api", "--paginate", f"repos/{repository}/releases?per_page=100", "--jq",
                       '.[] | {id, tag_name, assets: [.assets[] | {id, name, size, digest}]}')
    releases = [catalog.loads(line) for line in release_lines.splitlines()]
    results = []
    for entry in body["extensions"]:
        for package in entry["packages"]:
            _, receipt = cleaned_archive(repository, entry, package, destination)
            receipt["id"] = entry["manifest"]["id"]
            receipt["platform"] = catalog.package_platform(package)
            results.append(receipt)
            print(receipt["id"] + ": cleaned Release bytes verified")
    # Preserve all historic identities for an independent before/after comparison, not just counts.
    history = [{"id": r["id"], "tag": r["tag_name"], "assets": [
        {k: a.get(k) for k in ("id", "name", "size", "digest")} for a in r["assets"]]} for r in releases]
    result = {"repository_id": remote["id"], "releases": len(releases),
              "assets": sum(len(r["assets"]) for r in releases), "current_packages": results, "history": history}
    _write_bytes_atomic(destination / "audit.json", catalog.encode(result))
    print(f"audit: ok ({len(results)} verified packages; {result['releases']} Releases; {result['assets']} assets)")


def source_inventory():
    inventory = []
    for extension_id in manifests.ids():
        entry = {"manifest": manifests.packaged(extension_id), "tags": manifests.tags(extension_id)}
        predecessor = manifests.replaces(extension_id)
        if predecessor != "":
            entry["replaces"] = predecessor
        icon = manifests.icon(extension_id)
        if icon:
            entry["icon"] = icon
        inventory.append(entry)
    return catalog.validate_entry_identities(inventory)


def change_ids_for(body, head_sha):
    """Publishable ids changed since the signed catalog, honoring each extension's deferred baseline.

    Returns None when git history is unavailable or the head is not a trusted full SHA.
    """
    generation = body.get("generation") if isinstance(body.get("generation"), dict) else {}
    if not head_sha or not re.fullmatch(r"[0-9a-f]{40}", head_sha):
        return None
    return index.effective_changed_ids(generation, head_sha)


def resolve_plan(body, mode, head_sha=None):
    """Resolve the healthy entries for one publication run.

    Returns `(entries, failures)`. Bootstrap is the frozen global migration and keeps fail-closed
    semantics; versions mode isolates per-extension validation failures so one bad extension never
    blocks the others.
    """
    if mode == "bootstrap":
        # Do not derive already published versions from a new build or from the former repository.
        if len(body["extensions"]) != catalog.BOOTSTRAP_ENTRY_COUNT or any(
                "releases" in e or len(e["packages"]) != 1 or catalog.package_platform(e["packages"][0]) != "any"
                for e in body["extensions"]):
            raise ValueError("bootstrap expects the frozen 14 any-platform packages")
        return copy.deepcopy(body["extensions"]), []
    prior = {e["manifest"]["id"]: e for e in body["extensions"]}
    changed_ids = change_ids_for(body, head_sha)
    entries, failures = [], []
    for owned in source_inventory():
        extension_id = owned["manifest"]["id"]
        previous = prior.get(extension_id)
        tree_changed = None if changed_ids is None else extension_id in changed_ids
        try:
            resolved = catalog.resolve_release(owned, previous, tree_changed)
            if resolved is None:
                # Unchanged: validate the effective published manifest against the signed baseline,
                # keeping any automatic patch version not mirrored back into the tracked source file.
                effective = (
                    dict(owned["manifest"], version=catalog.current_release(previous)["manifest"]["version"])
                    if previous is not None else owned["manifest"]
                )
                catalog.check_source_release(effective, previous)
                continue
            kind, target_manifest = resolved
            catalog.check_source_release(target_manifest, previous)
        except (ValueError, TypeError, KeyError, OSError) as error:
            failures.append({"id": extension_id, "stage": "validate", "error": str(error)})
            continue
        entry = dict(copy.deepcopy(owned), manifest=target_manifest)
        if kind == "metadata":
            old = catalog.current_release(previous)
            entry["packages"] = copy.deepcopy(old["packages"])
            if "l10n" in old:
                entry["l10n"] = copy.deepcopy(old["l10n"])
        else:
            entry["packages"] = []
        entries.append(entry)
    if entries and any(not p["url"].startswith("oci:") for e in body["extensions"] for p in e["packages"]):
        raise ValueError("complete frozen Release bootstrap before publishing new versions")
    return entries, failures


def desired_entries(body, mode, head_sha=None):
    return resolve_plan(body, mode, head_sha)[0]


def package_descriptor(extension_id, ref, sha256, size, platform):
    package = {"url": oci.package_url(extension_id, ref), "sha256": sha256, "size": size}
    return package if platform == "any" else dict(package, platforms=[platform])


def reuse_version(registry, entry, platform="any"):
    m = entry["manifest"]
    try:
        ref, data = registry.read_manifest(oci.version_tag(m["version"], platform))
    except oci.Missing:
        return None
    body = catalog.loads(data)
    layers = body.get("layers", [])
    if len(layers) != 1:
        raise ValueError("existing version must have exactly one archive layer")
    layer = layers[0]
    expected = oci.manifest(m["id"], m["version"], layer["digest"], layer["size"], platform)
    if body != expected:
        raise ValueError("existing version tag metadata conflicts")
    registry.read_blob(expected["config"]["digest"], expected["config"]["size"])
    archive = registry.read_blob(layer["digest"], layer["size"])
    check_entry_archive(archive, entry, strict=True, platform=platform)
    return package_descriptor(m["id"], ref, layer["digest"].removeprefix("sha256:"), layer["size"], platform)


class BuiltPackage(NamedTuple):
    platform: str
    path: pathlib.Path
    digest: str
    size: int


def local_package_bytes(path):
    """Read one regular build output, bounded before allocating its contents."""
    try:
        before = path.lstat()
        if not stat.S_ISREG(before.st_mode):
            raise ValueError("package output must be a regular file")
        if before.st_size <= 0 or before.st_size > PACKAGE_MOST:
            raise ValueError("package output outside compressed byte limit")
        flags = os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0)
        with os.fdopen(os.open(path, flags), "rb") as handle:
            opened = os.fstat(handle.fileno())
            if not os.path.samestat(before, opened) or opened.st_size != before.st_size:
                raise ValueError("package output changed while opening")
            data = handle.read(opened.st_size)
            if len(data) != opened.st_size or handle.read(1):
                raise ValueError("package output changed while reading")
            return data
    except OSError:
        raise ValueError("could not read local package output") from None


def inspect_built_package(entry, platform):
    """Retain a compact receipt for each archive so only one needs to be resident."""
    m = entry["manifest"]
    path = catalog.ROOT / "dist" / oci.filename(m["id"], m["version"], platform)
    archive = local_package_bytes(path)
    check_entry_archive(archive, entry, strict=True, platform=platform)
    return BuiltPackage(platform, path, oci.digest(archive), len(archive))


def compatible_package_refs(registry, m, builds, previous):
    """Finish all read-only checks before attempting the first missing platform."""
    platforms = catalog.package_platforms(m) or ["any"]
    if [build.platform for build in builds] != platforms or len(builds) != len(previous):
        raise ValueError("incomplete rebuilt package set")
    for build, old in zip(builds, previous):
        if old is not None and (catalog.package_platform(old) != build.platform or
                                old["sha256"] != build.digest[7:] or old["size"] != build.size):
            raise ValueError("existing platform differs from rebuild, bump version before publishing")

    # A build can take minutes. A tag missing at the start may already
    # exist by now. Check every platform before writing one of its peers.
    refs = []
    for build, old in zip(builds, previous):
        obj = oci.manifest(m["id"], m["version"], build.digest, build.size, build.platform)
        tag = oci.version_tag(m["version"], build.platform)
        ref = registry.existing(obj, tag)
        if old is not None and (not ref or oci.package_url(m["id"], ref) != old["url"]):
            raise ValueError("existing platform changed during package build")
        refs.append(ref)
    return refs


def push_checked_package(registry, m, build):
    archive = local_package_bytes(build.path)
    if len(archive) != build.size or oci.digest(archive) != build.digest:
        raise ValueError("package output changed after verification")
    # Keep the registry's own pre-upload and pre-tag checks. The workflow
    # also serializes publishers because separate tags are not one transaction.
    return registry.push_once(m["id"], m["version"], archive, build.platform)


def publish_package_set(registry, m, builds, previous):
    refs = compatible_package_refs(registry, m, builds, previous)
    packages = []
    for build, ref in zip(builds, refs):
        if ref is None:
            ref = push_checked_package(registry, m, build)
        packages.append(package_descriptor(m["id"], ref, build.digest[7:], build.size, build.platform))
    return packages


def safe_failure_detail(error):
    # Subprocess diagnostics and registry responses must not leak credentials; callers record only
    # a bounded, generic message for external failures.
    if isinstance(error, subprocess.SubprocessError):
        return "external operation failed"
    detail = str(error) or type(error).__name__
    return detail[:500]


def package_settings_url(extension_id):
    return ("https://github.com/orgs/nwverse/packages/container/persona-extensions%2F" +
            extension_id + "/settings")


def first_release_ids(entries, body):
    """Planned ids the signed catalog has never listed, neither by id nor by the id they replace."""
    listed = {entry["manifest"]["id"] for entry in body["extensions"]}
    return {entry["manifest"]["id"] for entry in entries
            if entry["manifest"]["id"] not in listed and entry.get("replaces") not in listed}


def defer_not_public(plan, not_public, l10n_changed):
    """Move first releases whose package is still private from the plan's entries to its failures.

    They stay out of the catalog like any other failed first release, and the next publication run
    picks them up again.
    """
    plan["entries"] = [entry for entry in plan["entries"] if entry["manifest"]["id"] not in not_public]
    for extension_id in not_public:
        error = ("new package is not public yet, so it was left out of the catalog. Make it public at " +
                 package_settings_url(extension_id) + " (Danger Zone > Change visibility > Public), then run "
                 "Extensions Publish on main with phase=packages, mode=versions, confirm_cutover=true and "
                 "mirror_to_distribution_repo=true; the next extension push to main also retries it.")
        plan["failed_extensions"].append({"id": extension_id, "stage": "visibility", "error": error})
        print(f"{extension_id}: publication skipped (visibility): {error}", file=sys.stderr)
    # The same signal push() wrote and validate_plan recomputes, without the skipped packages.
    plan["catalog_update_required"] = bool(plan["entries"] or plan["removed_ids"] or l10n_changed)


def push(args):
    cutover_gate(args)
    token, username = os.environ.get("GHCR_TOKEN", ""), os.environ.get("GITHUB_ACTOR", "")
    if not token or not username:
        raise ValueError("GHCR_TOKEN and GITHUB_ACTOR are required")
    original, body = catalog.verified(args.catalog)
    entries, validation_failures = resolve_plan(body, args.mode, args.head_sha)
    output = pathlib.Path(args.output)
    output.mkdir(parents=True, exist_ok=False)
    removed = sorted({e["manifest"]["id"] for e in body["extensions"]} - set(manifests.ids())) if args.mode == "versions" else []
    # A catalog-l10n.json-only copy change has no version entries, but it still must regenerate and
    # re-sign the catalog; the same drift recomputation in validate_plan keeps the plan signal honest.
    l10n_changed = bool(catalog_l10n.catalog_diff_ids(catalog_l10n.load_registry(), body))
    failed_extensions = list(validation_failures)
    plan = {"repository_id": SOURCE_REPOSITORY_ID, "head_sha": args.head_sha, "mode": args.mode,
            "base_payload_sha256": oci.digest(original), "entries": [], "release_receipts": [],
            "removed_ids": removed, "failed_extensions": failed_extensions,
            "catalog_update_required": False}

    def save_plan():
        _write_bytes_atomic(output / "plan.json", catalog.encode(plan))

    if args.mode == "bootstrap":
        for entry in entries:
            m = entry["manifest"]
            registry = oci.Registry(oci.repository(m["id"]), token, username)
            packages = []
            for package in entry["packages"]:
                archive, receipt = cleaned_archive(
                    getattr(args, "distribution_repository", None) or args.repository,
                    entry, package, output)
                ref = registry.push_once(m["id"], m["version"], archive, catalog.package_platform(package))
                packages.append(dict(package, url=oci.package_url(m["id"], ref)))
                plan["release_receipts"].append(receipt)
            entry["packages"] = packages
            plan["entries"].append(entry)
            save_plan()
    else:
        for entry in entries:
            m = entry["manifest"]
            extension_id = m["id"]
            stage = "package"
            try:
                registry = oci.Registry(oci.repository(extension_id), token, username)
                if entry["packages"]:
                    # Catalog-only tags updates reuse all immutable package descriptors, including platform.
                    pass
                else:
                    stage = "verify"
                    platforms = catalog.package_platforms(m) or ["any"]
                    packages = [reuse_version(registry, entry, platform) for platform in platforms]
                    # Rebuild an incomplete set together and check all
                    # prior packages before filling any gaps.
                    if None in packages:
                        stage = "package"
                        env = {k: v for k, v in os.environ.items() if k not in (
                            "GHCR_TOKEN", "EXTENSION_GHCR_TOKEN", "GH_TOKEN", "GITHUB_TOKEN",
                            "EXTENSION_MARKET_SIGNING_KEY", "PERSONA_PACKAGE_DIST")}
                        env["PERSONA_PACKAGE_VERSION"] = m["version"]
                        try:
                            subprocess.run([str(catalog.ROOT / "scripts/extensions/package.sh"), extension_id],
                                           check=True, timeout=900, env=env)
                            builds = [inspect_built_package(entry, platform) for platform in platforms]
                        except (subprocess.SubprocessError, OSError, ValueError) as error:
                            raise ValueError("package build or archive verification failed: "
                                             + safe_failure_detail(error)) from None
                        stage = "push"
                        try:
                            packages = publish_package_set(registry, m, builds, packages)
                        except (ValueError, OSError) as error:
                            raise ValueError("OCI push failed: " + safe_failure_detail(error)) from None
                    entry["packages"] = packages
                plan["entries"].append(entry)
                # Save after every version; a failed run's partial plan is evidence, never a signable catalog.
                save_plan()
            except (ValueError, OSError, TypeError, KeyError, oci.Missing) as error:
                # Isolate this extension only: record structured failure and keep publishing the rest.
                failed_extensions.append({"id": extension_id, "stage": stage,
                                           "error": safe_failure_detail(error)})
                print(f"{extension_id}: publication skipped ({stage}): {safe_failure_detail(error)}", file=sys.stderr)
                save_plan()
    plan["catalog_update_required"] = bool(plan["entries"] or removed or l10n_changed)
    save_plan()
    settings = [{"package": oci.repository(e["manifest"]["id"]),
                 "settings_url": package_settings_url(e["manifest"]["id"])}
                for e in plan["entries"]]
    _write_bytes_atomic(output / "package-settings.json", catalog.encode(settings))
    if failed_extensions:
        print(f"packages: {len(plan['entries'])} published; {len(failed_extensions)} extension(s) skipped: "
              + ", ".join(item["id"] for item in failed_extensions), file=sys.stderr)
    else:
        print("packages: ok; visibility is a separate authorized human operation")


def validate_plan(plan, original, body, head_sha):
    if plan.get("repository_id") != SOURCE_REPOSITORY_ID or plan.get("head_sha") != head_sha:
        raise ValueError("plan source identity or checkout SHA mismatch")
    if plan.get("base_payload_sha256") != oci.digest(original):
        raise ValueError("catalog moved since packages were published; generate a new plan")
    if plan.get("mode") not in ("bootstrap", "versions"):
        raise ValueError("unknown publication plan mode")
    expected, resolution_failures = resolve_plan(body, plan["mode"], head_sha)
    expected_ids = {entry["manifest"]["id"] for entry in expected}
    expected_validate_ids = {item["id"] for item in resolution_failures}
    removed = sorted({e["manifest"]["id"] for e in body["extensions"]} - set(manifests.ids())) if plan["mode"] == "versions" else []
    if plan.get("removed_ids") != removed:
        raise ValueError("plan deletion inventory differs from trusted checkout")
    failed = plan.get("failed_extensions", [])
    if not isinstance(failed, list):
        raise ValueError("failed_extensions must be a list")
    source_ids = set(manifests.ids()) if plan["mode"] == "versions" else set()
    failed_ids, validate_ids = set(), set()
    allowed_stages = {"validate", "package", "verify", "push", "visibility"}
    for item in failed:
        if (not isinstance(item, dict) or set(item) != {"id", "stage", "error"} or
                not catalog.valid_extension_id(item["id"]) or item["stage"] not in allowed_stages or
                not isinstance(item["error"], str) or not item["error"]):
            raise ValueError("failed_extensions entries must be {id, stage, error}")
        if item["id"] in failed_ids:
            raise ValueError("failed_extensions contains a duplicate id")
        if plan["mode"] == "versions" and item["id"] not in source_ids:
            raise ValueError("failed_extensions references an extension absent from the trusted checkout")
        failed_ids.add(item["id"])
        if item["stage"] == "validate":
            validate_ids.add(item["id"])
    if validate_ids != expected_validate_ids:
        raise ValueError("plan validation failures differ from trusted checkout resolution")
    for item in failed:
        extension_id = item["id"]
        if extension_id in expected_ids:
            if item["stage"] == "validate":
                raise ValueError("validated entry cannot also be a package failure")
        elif extension_id in expected_validate_ids:
            if item["stage"] != "validate":
                raise ValueError("validation failure must keep the validate stage")
        else:
            raise ValueError("failed extension is neither resolved nor a validation failure")
    entries = plan.get("entries")
    if not isinstance(entries, list) or any(
        not isinstance(entry, dict) or not isinstance(entry.get("manifest"), dict)
        or not isinstance(entry.get("packages"), list)
        or any(not isinstance(pkg, dict) for pkg in entry["packages"])
        for entry in entries
    ):
        raise ValueError("plan entries must be a list of extension release objects")
    entry_ids = {entry["manifest"].get("id") for entry in entries}
    if failed_ids & entry_ids or failed_ids & set(removed):
        raise ValueError("an extension cannot both publish and be recorded as failed")
    if not {item["id"] for item in failed if item["stage"] == "visibility"} <= first_release_ids(expected, body):
        raise ValueError("only a first release can be skipped for package visibility")
    expected_healthy = [entry for entry in expected if entry["manifest"]["id"] not in failed_ids]
    # Recompute the registry drift exactly as push() did when it wrote catalog_update_required, so a
    # translation-only change cannot be routed through the unchanged-catalog no-op path.
    l10n_changed = bool(catalog_l10n.catalog_diff_ids(catalog_l10n.load_registry(), body))
    if plan.get("catalog_update_required") is not bool(expected_healthy or removed or l10n_changed):
        raise ValueError("plan catalog-update signal differs from trusted checkout")
    if len(entries) != len(expected_healthy):
        raise ValueError("plan is incomplete")
    for actual, wanted in zip(entries, expected_healthy):
        if (set(actual) != set(wanted) or catalog.canonical_json(catalog.entry_inventory(actual)) !=
                catalog.canonical_json(catalog.entry_inventory(wanted))):
            raise ValueError("plan manifest, tags or replaces differ from trusted checkout")
        if actual.get("l10n") != wanted.get("l10n"):
            raise ValueError("plan translations differ from the signed catalog")
        if plan["mode"] == "bootstrap":
            if len(actual["packages"]) != len(wanted["packages"]):
                raise ValueError("bootstrap package count changed")
            for a, w in zip(actual["packages"], wanted["packages"]):
                if {k: v for k, v in a.items() if k != "url"} != {k: v for k, v in w.items() if k != "url"}:
                    raise ValueError("bootstrap archive descriptor differs from frozen signature")
        elif wanted["packages"]:
            if actual["packages"] != wanted["packages"]:
                raise ValueError("tags-only update must retain immutable package descriptors")
        elif ([catalog.package_platform(p) for p in actual["packages"]] !=
              (catalog.package_platforms(wanted["manifest"]) or ["any"]) or
              any(p.keys() - {"platforms"} != {"url", "sha256", "size"} for p in actual["packages"])):
            raise ValueError("new versions must have exactly the packages their manifest calls for")
    return entries


def published_entry(current, previous):
    entry = copy.deepcopy(current)
    if catalog.needs_fallback(entry["manifest"], previous):
        release = catalog.release_fields(entry)
        for key in release:
            del entry[key]
        entry.update(copy.deepcopy(catalog.release_fields(previous)), releases=[release])
    return entry


def verify_entry_packages(entry, registry_factory, strict=False, *, compare_source_icon=True):
    extension_id = entry["manifest"]["id"]
    registry = registry_factory(oci.repository(extension_id))
    current = catalog.current_release(entry)
    for release in (entry, *entry.get("releases", ())):
        # A historical archive cannot be checked against an icon from today's source tree.
        archive_entry = catalog.release_fields(release)
        if release is current and "icon" in entry:
            archive_entry["icon"] = entry["icon"]
        for package in release["packages"]:
            if not package["url"].startswith("oci:"):
                raise ValueError("bootstrap must finish before verifying an OCI catalog")
            platform = catalog.package_platform(package)
            oci.verify_package(registry, extension_id, release["manifest"]["version"], package,
                               archive_validator=lambda data: check_entry_archive(
                                   data, archive_entry, strict and release is current, platform,
                                   compare_source_icon=compare_source_icon))


def verify_catalog_packages(entries, registry_factory, strict_for=None, verified_ids=(), deferred_ids=()):
    """Verify every extension's OCI packages anonymously, aggregating multi-extension failures."""
    deferred = set(deferred_ids)
    failures = []
    for entry in entries:
        extension_id = entry["manifest"]["id"]
        strict = bool(strict_for(entry)) if strict_for else False
        try:
            verify_entry_packages(entry, registry_factory, strict,
                                  compare_source_icon=extension_id not in deferred)
        except (ValueError, OSError, TypeError, KeyError, oci.Missing, RuntimeError) as error:
            failures.append((extension_id, error))
            continue
        if extension_id in verified_ids:
            print(extension_id + ": anonymous manifest/config/archive verified")
    if len(failures) == 1:
        raise failures[0][1]
    if failures:
        failures.sort(key=lambda item: item[0])
        summary = "; ".join(
            f"{extension_id} ({safe_failure_detail(error)})"
            for extension_id, error in failures
        )
        raise ValueError(
            f"anonymous OCI verification failed for {len(failures)} extensions: {summary}"
        ) from None


def unchanged_catalog(plan, catalog_path, head_sha, registry_factory=oci.Registry):
    """Revalidate a current signed catalog without inventing a new generation or signature."""
    envelope = pathlib.Path(catalog_path).read_bytes()
    original, body = catalog.verified(catalog_path)
    entries = validate_plan(plan, original, body, head_sha)
    if entries or plan["removed_ids"]:
        raise ValueError("unchanged catalog requires an empty version plan")
    verify_catalog_packages(body["extensions"], registry_factory)
    return envelope


def generate_payload(plan, catalog_path, head_sha, registry_factory=oci.Registry, metadata=None,
                     l10n_registry=None):
    original, body = catalog.verified(catalog_path)
    entries = validate_plan(plan, original, body, head_sha)
    inventory = source_inventory()
    present = {e["manifest"]["id"] for e in inventory}
    prior = {e["manifest"]["id"]: e for e in body["extensions"]}
    prior_generation = body.get("generation") if isinstance(body.get("generation"), dict) else {}
    merged = {extension_id: entry for extension_id, entry in prior.items()
              if plan["mode"] == "bootstrap" or extension_id in present}
    updated_ids = set()
    for entry in entries:
        extension_id = entry["manifest"]["id"]
        updated_ids.add(extension_id)
        merged[extension_id] = (published_entry(entry, prior.get(extension_id)) if plan["mode"] == "versions"
                                else copy.deepcopy(entry))
    body["extensions"] = [merged[k] for k in sorted(merged)]
    # Record only the extensions that failed this run, inheriting their earliest baseline so advancing
    # source_commit cannot drop the retry window. Healthy releases omit the field entirely.
    failed_ids = {item["id"] for item in plan.get("failed_extensions", [])}
    deferred = (catalog.build_deferred_extensions(failed_ids, prior, prior_generation)
                if plan["mode"] == "versions" else {})
    # Icons are tied to the trusted source SHA, never a mutable branch or tag.
    # Deferred extensions retain their previously signed archive and keep their signed icon_url
    # so a modified or removed icon in the failed commit neither breaks isolation nor creates a 404.
    for entry in body["extensions"]:
        extension_id = entry["manifest"]["id"]
        if "icon" in entry:
            previous = prior.get(extension_id)
            if extension_id in deferred and isinstance(previous, dict) and isinstance(previous.get("icon_url"), str):
                entry["icon_url"] = previous["icon_url"]
            else:
                entry["icon_url"] = catalog.icon_url(extension_id, entry["icon"], head_sha)
        else:
            entry.pop("icon_url", None)
    if metadata is not None:
        downloads.apply(body, metadata)
    elif "downloads_updated_at" in body:
        # Test/offline callers can retain a complete snapshot, but cannot invent
        # counts for newly introduced packages. Production always fetches afresh.
        if any("downloads" not in entry for entry in body["extensions"]):
            raise ValueError("new package requires a fresh downloads snapshot")
        body["extensions"].sort(key=lambda e: (-e["downloads"], e["manifest"]["id"]))
    generation = {"repository": SOURCE_REPOSITORY, "repository_id": SOURCE_REPOSITORY_ID,
                 "base_catalog_hash": oci.digest(original), "source_commit": head_sha,
                 "source_inventory_hash": catalog.inventory_hash(inventory), "mode": plan["mode"]}
    if deferred:
        generation[catalog.DEFERRED_EXTENSIONS_FIELD] = deferred
    body["generation"] = generation
    # Source-owned marketplace translations (catalog-l10n.json) embed into the current release slot;
    # the signed baseline compatibility release above is preserved verbatim by published_entry.
    if l10n_registry is not None:
        catalog_l10n.apply(body, l10n_registry)
    catalog.validate_payload(body)
    # Use anonymous clients for every release, including the signed compatibility packages.
    def is_strict(entry):
        extension_id = entry["manifest"]["id"]
        previous = prior.get(extension_id)
        current = catalog.current_release(entry)["manifest"]
        return plan["mode"] == "versions" and (
            previous is None or catalog.current_release(previous)["manifest"]["version"] != current["version"]
        )

    verify_catalog_packages(body["extensions"], registry_factory, strict_for=is_strict,
                            verified_ids=updated_ids, deferred_ids=deferred)
    return catalog.encode(body)


def catalog_phase(args, registry_factory=oci.Registry):
    cutover_gate(args)
    plan = catalog.loads(pathlib.Path(args.plan).read_bytes())
    output = pathlib.Path(args.output)
    output.mkdir(parents=True, exist_ok=False)

    def reuse_unchanged():
        # The signed catalog and its immutable generation already describe this source tree.
        # Revalidate every OCI payload anonymously, then reuse the exact verified envelope.
        _write_bytes_atomic(output / "catalog.json",
                            unchanged_catalog(plan, args.catalog, args.head_sha, registry_factory))
        _write_bytes_atomic(output / "payload.json", catalog.verified(args.catalog)[0])
        print("anonymous gate: ok; current signed catalog verified, no new signature needed")

    refresh_metadata = getattr(args, "refresh_metadata", False)
    if plan.get("catalog_update_required") is not True and not refresh_metadata:
        reuse_unchanged()
        return
    # The signed catalog alone decides which packages are already listed. If it cannot be read or
    # verified this stops here, before any package could be mistaken for a new one.
    _, current = catalog.verified(args.catalog)
    ids = ({e["manifest"]["id"] for e in current["extensions"]} if plan["mode"] == "bootstrap"
           else set(manifests.ids()))
    # Source-owned en/ja marketplace copy must cover every generated entry before any network work.
    l10n_registry = catalog_l10n.load_registry()
    catalog_l10n.check_present(l10n_registry, ids)
    tagged = ({e["manifest"]["id"] for e in current["extensions"] if e.get("tags")} if plan["mode"] == "bootstrap"
              else {eid for eid in ids if manifests.tags(eid)})
    catalog_l10n.check_tag_coverage(l10n_registry, tagged, ids - tagged)
    if plan["mode"] == "versions":
        # Count what this catalog will list: a first release that failed to publish has no public page.
        ids = ({e["manifest"]["id"] for e in current["extensions"]} & ids) | {
            e["manifest"]["id"] for e in plan["entries"]}
    # Fetch only public package counters, with no token. Signing fails closed if even one package is
    # missing or its exact counter cannot be parsed; only a first release that is still private is skipped.
    metadata = downloads.snapshot(ids, first_release_ids=first_release_ids(plan["entries"], current))
    if metadata["not_public"]:
        defer_not_public(plan, metadata["not_public"],
                         bool(catalog_l10n.catalog_diff_ids(l10n_registry, current)))
        # The signing check and the job summary read the plan file after this step.
        _write_bytes_atomic(args.plan, catalog.encode(plan))
        if not plan["catalog_update_required"] and not refresh_metadata:
            reuse_unchanged()
            return
    payload = generate_payload(plan, args.catalog, args.head_sha, registry_factory, metadata=metadata,
                               l10n_registry=l10n_registry)
    _write_bytes_atomic(output / "payload.json", payload)
    print("anonymous gate: ok; payload ready for independent secret signing step")


def validate_run(args):
    cutover_gate(args)
    if not re.fullmatch(r"[0-9]+", args.run_id):
        raise ValueError("invalid package run id")
    run = catalog.loads(gh("api", f"repos/{args.repository}/actions/runs/{args.run_id}"))
    if (run.get("repository", {}).get("id") != SOURCE_REPOSITORY_ID or run.get("head_sha") != args.head_sha or
            run.get("head_branch") not in TRUSTED_BRANCHES or run.get("path") != PUBLISH_WORKFLOW or
            run.get("event") not in ("push", "workflow_dispatch")):
        raise ValueError("package artifact must come from an approved trusted same-SHA publication run")
    # A push consumes its current run while anonymous/sign are still pending. Its overall conclusion
    # is necessarily unset, so the completed package job below is the available success evidence.
    # A prior manual run may have a later failed visibility gate, but its package job must succeed.
    jobs = catalog.loads(gh("api", f"repos/{args.repository}/actions/runs/{args.run_id}/jobs?per_page=100"))
    if jobs.get("total_count") != len(jobs.get("jobs", [])) or jobs["total_count"] > 100:
        raise ValueError("package run job inventory is incomplete")
    packages = [job for job in jobs["jobs"] if job.get("name") == PACKAGES_JOB_NAME]
    if len(packages) != 1 or packages[0].get("status") != "completed" or packages[0].get("conclusion") != "success":
        raise ValueError("package artifact requires a completed successful packages job")
    print("package run: approved provenance and successful packages job")


def report_failures(plan_path, fail=False):
    """Render structured per-extension failures for the Actions step summary.

    The packages job calls this without --fail so a partial failure still lets healthy extensions
    complete the two-phase catalog sync; the post-sync step passes --fail to alert after sync.
    """
    path = pathlib.Path(plan_path)
    if not path.is_file():
        print("no publication plan found; the packages job likely failed before writing one")
        return 0
    try:
        plan = catalog.loads(path.read_bytes())
    except (ValueError, OSError, TypeError, KeyError):
        print("publication plan is unreadable; inspect the packages job logs")
        return 0
    failures = plan.get("failed_extensions", []) if isinstance(plan, dict) else []
    if not isinstance(failures, list):
        failures = []
    lines = ["## Extension publication report", ""]
    if failures:
        lines.append(f"**{len(failures)} extension(s) skipped:**")
        lines.append("")
        lines.append("| Extension | Stage | Error |")
        lines.append("| --- | --- | --- |")
        def _one_line(value):
            return str(value).replace("\r", " ").replace("\n", " ")

        for item in failures:
            if not isinstance(item, dict):
                continue
            ext_id = _one_line(item.get("id", "?")).replace("|", "\\|")
            stage = _one_line(item.get("stage", "?")).replace("|", "\\|")
            error = _one_line(item.get("error", "")).replace("|", "\\|")
            lines.append(f"| {ext_id} | {stage} | {error} |")
        lines.append("")
        for item in failures:
            if isinstance(item, dict):
                ext_id = _one_line(item.get("id", "?"))
                stage = _one_line(item.get("stage", "?"))
                error = _one_line(item.get("error", ""))
                print(f"::{'error' if fail else 'warning'}::[{stage}] {ext_id}: {error}")
    else:
        lines.append("All planned extensions published successfully.")
    summary = "\n".join(lines) + "\n"
    print(summary)
    summary_path = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary_path:
        with open(summary_path, "a", encoding="utf-8") as stream:
            stream.write(summary)
    return 1 if fail and failures else 0


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=["audit", "push", "catalog", "validate-run", "gate", "report"])
    parser.add_argument("--repository", default=os.environ.get("GITHUB_REPOSITORY", SOURCE_REPOSITORY))
    parser.add_argument("--repository-id", default=os.environ.get("GITHUB_REPOSITORY_ID", ""))
    parser.add_argument("--distribution-repository", default=DISTRIBUTION_REPOSITORY,
                        help="Legacy Release/index repository used by audit and bootstrap")
    parser.add_argument("--ref", default=os.environ.get("GITHUB_REF", ""))
    parser.add_argument("--head-sha", default=os.environ.get("GITHUB_SHA", ""))
    parser.add_argument("--confirm-cutover", action="store_true")
    parser.add_argument("--catalog", default=catalog.CATALOG)
    parser.add_argument("--mode", choices=["bootstrap", "versions"], default="bootstrap")
    parser.add_argument("--output")
    parser.add_argument("--plan")
    parser.add_argument("--run-id")
    parser.add_argument("--fail", action="store_true", help="report command: exit non-zero when extensions failed")
    parser.add_argument("--refresh-metadata", action="store_true", help="Refresh signed downloads without changing immutable packages")
    args = parser.parse_args()
    if args.command in ("audit", "push", "catalog") and not args.output:
        parser.error("--output is required")
    if args.command != "audit" and args.command != "report" and not re.fullmatch(r"[0-9a-f]{40}", args.head_sha):
        parser.error("publication requires a full trusted checkout SHA")
    if args.command == "audit":
        audit(args)
    elif args.command == "push":
        push(args)
    elif args.command == "catalog":
        if not args.plan:
            parser.error("--plan is required")
        catalog_phase(args)
    elif args.command == "validate-run":
        validate_run(args)
    elif args.command == "report":
        if not args.plan:
            parser.error("--plan is required")
        sys.exit(report_failures(args.plan, args.fail))
    else:
        cutover_gate(args)
        print("cutover identity gate: ok")


if __name__ == "__main__":
    try:
        main()
    except (ValueError, OSError, TypeError, KeyError, oci.Missing, subprocess.SubprocessError) as error:
        # Subprocess diagnostics/registry responses must not leak credentials.
        if isinstance(error, subprocess.SubprocessError):
            detail = "external operation failed"
        else:
            detail = str(error) or type(error).__name__
        sys.exit("publisher: failed: " + detail)
