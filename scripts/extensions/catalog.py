#!/usr/bin/env python3
"""Signed catalog primitives. Signatures cover the UTF-8 payload, never reserialized JSON."""
import base64
import binascii
import datetime
import hashlib
import json
import pathlib
import re
import subprocess
import tempfile

import config_form

ROOT = pathlib.Path(__file__).resolve().parent.parent.parent
CATALOG = ROOT / "persona-extensions.json"
# Approved cleaned repository key; embedding a signature does not rotate this pin.
APPROVED_PUBLIC_KEY = "ed25519:+J+9FsfWHflg/wLLB3FYK32UGGNBUDPwSb64LtprtZ4="
APPROVED_KEY_ID = "3cce0f471911a1cf"
SPKI_PREFIX = bytes.fromhex("302a300506032b6570032100")
# Source and distribution identities are intentionally different: source commits and icon URLs
# belong to the monorepo, while the signed index, Releases and OCI namespace remain on the
# distribution repository so installed Hubs keep working.
SOURCE_REPOSITORY = "nwverse/persona"
SOURCE_REPOSITORY_ID = 1448423533
DISTRIBUTION_REPOSITORY = "nwverse/persona-extensions"
DISTRIBUTION_REPOSITORY_ID = 1449704212
# Names retained for reading historical catalogs and older callers.
FINAL_REPOSITORY = DISTRIBUTION_REPOSITORY
CLEANED_REPOSITORY_ID = DISTRIBUTION_REPOSITORY_ID
CATALOG_REPOSITORIES = (
    (SOURCE_REPOSITORY, SOURCE_REPOSITORY_ID),
    (DISTRIBUTION_REPOSITORY, DISTRIBUTION_REPOSITORY_ID),
)
BOOTSTRAP_ENTRY_COUNT = 14
# Generation provenance fields; deferred_extensions is optional and omitted when every extension
# published successfully so a healthy release payload stays byte-for-byte unchanged.
GENERATION_FIELDS = frozenset({
    "repository", "repository_id", "base_catalog_hash", "source_commit",
    "source_inventory_hash", "mode",
})
DEFERRED_EXTENSIONS_FIELD = "deferred_extensions"
# Baseline marker for an extension that has never been published (no prior catalog entry).
DEFERRED_INITIAL_BASELINE = ""
FULL_SHA_RE = re.compile(r"[0-9a-f]{40}")
VERSION_MOST = 96
PACKAGE_MOST = 200 * 1024 * 1024
# Signed catalogs are small; the bound keeps a hostile file from being read whole into memory.
MAX_CATALOG_BYTES = 16 * 1024 * 1024
RELEASE_MOST = 16
RELEASE_FIELDS = ("manifest", "packages", "l10n")
# A detached signature only carries algorithm, key id and the raw signature bytes.
SIGNATURE_FIELDS = frozenset({"alg", "key_id", "sig"})
# First published Hub that understands permissions.secrets (nwverse/persona#31596, v0.19.0-beta.2).
MANAGED_SECRETS_BUILD = 202612141557
# First published Hub with the x-speech-provider configuration root key and speech.provide permission
# (nwverse/persona#31168, v0.18.0-beta.5).
SPEECH_PROVIDER_BUILD = 202612131627
# A repository_providers host the built-in providers read, or one taken from a setting (config:<field>), is refused
# by every Hub built from main up to this one (nwverse/persona#38391). Raise it to the first published build that
# takes both once that build exists.
REPOSITORY_HOSTS_REFUSED_BUILD = 202612261246
RESERVED_REPOSITORY_HOSTS = {
    "github.com", "www.github.com", "api.github.com", "ssh.github.com", "gitlab.com", "altssh.gitlab.com"}
# Packaged manifest fields in the Hub immediately before nwverse/persona#14833.
LEGACY_MANIFEST_FIELDS = {
    "manifest_version", "id", "name", "version", "description", "publisher", "homepage",
    "engines", "runtime", "node", "activation_events", "contributes", "off_by_default",
    "depends", "exports", "extension_pack", "configuration", "secrets", "settings_check",
    "permissions", "tools", "auth", "host_integrations",
}
VERSION = re.compile(r"(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)(?:-(?:[A-Za-z0-9-]+)(?:\.[A-Za-z0-9-]+)*)?")


def valid_version(value):
    if not isinstance(value, str) or len(value) > VERSION_MOST or not VERSION.fullmatch(value):
        return False
    return "-" not in value or all(not p.isdigit() or p == "0" or not p.startswith("0")
                                   for p in value.split("-", 1)[1].split("."))


def version_key(version):
    """SemVer precedence for a version that has passed valid_version."""
    core, dash, prerelease = version.partition("-")
    identifiers = tuple((0, int(p)) if p.isdigit() else (1, p) for p in prerelease.split("."))
    return tuple(int(p) for p in core.split(".")), not dash, identifiers


def next_patch_version(version):
    """The next core patch after a published version.

    The repository manifest is the minimum desired version, so an automatic release never reuses a
    prerelease identifier: `1.2.3` (and `1.2.3-rc.1`) becomes `1.2.4`. Version ordering still comes
    from version_key/valid_version above, never from a second parser.
    """
    if not valid_version(version):
        raise ValueError(f"version {version!r} is not MAJOR.MINOR.PATCH")
    major, minor, patch = (int(part) for part in version.split("-", 1)[0].split("."))
    return f"{major}.{minor}.{patch + 1}"


def manifest_core(manifest):
    """Manifest content covered by source_inventory_hash, without the monotonic version field.

    The version is a minimum desired version: an automatic patch may publish a higher market version
    while the tracked manifest stays at its current value, so version differences alone are not a
    content change.
    """
    return {key: value for key, value in manifest.items() if key != "version"}


def metadata_changed(owned, previous):
    """Source-only entry fields (tags/icon/replaces) that update the catalog without a new archive."""
    return (owned.get("tags", []) != previous.get("tags", [])
            or owned.get("replaces", "") != previous.get("replaces", "")
            or owned.get("icon", "") != previous.get("icon", ""))


def resolve_release(owned, previous, tree_changed):
    """Deterministically resolve the target release for one source entry.

    `tree_changed` is None when git history is unavailable (caller degrades to manifest comparison),
    True/False for whether publishable files changed since the last published source commit.

    Returns `(kind, target_manifest)` where kind is one of "new", "manual", "patch" or "metadata",
    or None when the extension is unchanged and the catalog entry must be left as published.
    """
    source = owned["manifest"]
    source_version = source.get("version")
    if not valid_version(source_version):
        raise ValueError(f"version {source_version!r} is not MAJOR.MINOR.PATCH")
    if previous is None:
        return "new", dict(source)
    current = current_release(previous)
    published = current["manifest"]["version"]
    if not valid_version(published):
        raise ValueError(f"published version {published!r} is not MAJOR.MINOR.PATCH")
    if version_key(source_version) > version_key(published):
        # A manual minor/major (or any explicitly higher) version wins.
        return "manual", dict(source)
    core_changed = canonical_json(manifest_core(source)) != canonical_json(manifest_core(current["manifest"]))
    # The manifest file itself is excluded from tree_changed by the caller: its content is compared
    # above and tags/icon/replaces are source-only metadata handled separately.
    content_changed = core_changed or bool(tree_changed)
    forced_metadata = len(previous.get("releases", ())) > 1
    if not content_changed and not metadata_changed(owned, previous) and not forced_metadata:
        return None
    if content_changed:
        target_version = next_patch_version(published)
        return "patch", dict(source, version=target_version)
    # Tags/icon/replaces (or release-history pruning) reuse the immutable archive at its published version.
    return "metadata", dict(source, version=published)


def expected_catalog_inventory(inventory, prior, changed_ids):
    """The complete source-owned inventory a catalog must carry after deterministic resolution.

    `changed_ids` is None when git history is unavailable; an unchanged extension keeps its signed
    prior inventory (including an automatically bumped version not yet reflected in the source file).
    """
    result = []
    for owned in inventory:
        extension_id = owned["manifest"]["id"]
        previous = prior.get(extension_id)
        tree_changed = None if changed_ids is None else extension_id in changed_ids
        resolved = resolve_release(owned, previous, tree_changed)
        if resolved is None:
            if previous is None:
                raise ValueError(f"{extension_id}: resolved unchanged without a prior entry")
            result.append(entry_inventory(previous))
            continue
        _, target_manifest = resolved
        entry = dict(owned)
        entry["manifest"] = target_manifest
        result.append(entry_inventory(entry))
    return sorted(result, key=lambda item: item["manifest"]["id"])


def persona_floor(manifest):
    """Read the effective Hub build floor in the Hub's >=N / <N range syntax."""
    engines = manifest.get("engines", {})
    requirement = engines.get("persona", "") if isinstance(engines, dict) else None
    if requirement == "":
        return 0
    bounds = requirement.split() if isinstance(requirement, str) else []
    if not bounds:
        raise ValueError("engines.persona must use >=N and <N build bounds")
    floor, ceiling = 0, 1 << 63
    for bound in bounds:
        match = re.fullmatch(r"(>=|<)(\+?[0-9]+)", bound)
        number = int(match[2]) if match else 0
        if not 0 < number < 1 << 63:
            raise ValueError("engines.persona must use >=N and <N with positive build numbers")
        if match[1] == ">=":
            floor = max(floor, number)
        else:
            ceiling = min(ceiling, number)
    if max(1, floor) >= ceiling:
        raise ValueError("engines.persona range allows no Hub builds")
    return floor


def raises_floor(manifest, previous):
    floor = persona_floor(manifest)
    return previous is not None and floor > persona_floor(previous["manifest"])


def understates_secrets_floor(manifest):
    permissions = manifest.get("permissions")
    return (isinstance(permissions, dict) and "secrets" in permissions and
            persona_floor(manifest) < MANAGED_SECRETS_BUILD)


def understates_speech_provider_floor(manifest):
    configuration = manifest.get("configuration")
    permissions = manifest.get("permissions")
    uses_speech_provider = (
        isinstance(configuration, dict) and "x-speech-provider" in configuration
    ) or (
        isinstance(permissions, dict) and isinstance(permissions.get("hub"), list)
        and "speech.provide" in permissions["hub"]
    )
    return uses_speech_provider and persona_floor(manifest) < SPEECH_PROVIDER_BUILD


def check_repository_hosts_floor(manifest):
    """Refuse a manifest that Hubs without these repository hosts would be offered: they cannot read it at all."""
    contributes = manifest.get("contributes")
    items = contributes.get("repository_providers") if isinstance(contributes, dict) else None
    hosts = [host for item in items if isinstance(item, dict) for host in item.get("hosts") or []
             if isinstance(host, str)] if isinstance(items, list) else []
    newer = sorted(host for host in hosts if host in RESERVED_REPOSITORY_HOSTS or host.startswith("config:"))
    if newer and persona_floor(manifest) <= REPOSITORY_HOSTS_REFUSED_BUILD:
        raise ValueError(f"repository_providers hosts {', '.join(newer)} require engines.persona >= the first published "
                         f"Hub build that accepts them (later than {REPOSITORY_HOSTS_REFUSED_BUILD})")


def needs_fallback(manifest, previous):
    # Older Hubs parse the top-level manifest before looking at releases. A renamed extension
    # that claims compatibility with an unknown permission makes them reject the entire catalog.
    if understates_secrets_floor(manifest):
        raise ValueError(f"permissions.secrets requires engines.persona >= {MANAGED_SECRETS_BUILD}")
    if understates_speech_provider_floor(manifest):
        raise ValueError(f"x-speech-provider / speech.provide requires engines.persona >= {SPEECH_PROVIDER_BUILD}")
    check_repository_hosts_floor(manifest)
    return (raises_floor(manifest, previous)
            and not understates_secrets_floor(previous["manifest"])
            and not understates_speech_provider_floor(previous["manifest"]))


def check_manifest_schema(manifest, *, compatibility):
    if compatibility:
        unknown = manifest.keys() - LEGACY_MANIFEST_FIELDS
        if unknown:
            raise ValueError("top-level manifest has fields unknown before #14833: " + ", ".join(sorted(unknown)))
    try:
        config_form.check(manifest, allow_section=not compatibility)
    except (config_form.Refused, TypeError, AttributeError) as error:
        if compatibility:
            raise ValueError(f"top-level manifest must pass the pre-#14833 schema: {error}") from error
        raise ValueError(f"release manifest configuration is invalid: {error}") from error


def check_source_release(manifest, previous):
    if not valid_version(manifest.get("version")):
        raise ValueError(f"version {manifest.get('version')!r} is not MAJOR.MINOR.PATCH")
    fallback = needs_fallback(manifest, previous)
    if raises_floor(manifest, previous) and version_key(manifest["version"]) <= version_key(previous["manifest"]["version"]):
        raise ValueError("release version must be strictly newer than the top-level version")
    check_manifest_schema(manifest, compatibility=not fallback)


def payload_hash(payload):
    return "sha256:" + hashlib.sha256(payload).hexdigest()


def valid_extension_id(value):
    return isinstance(value, str) and len(value) <= 32 and re.fullmatch(r"[a-z0-9]+(?:-[a-z0-9]+)*", value) is not None


def source_entry(source):
    """Project author metadata into an inventory entry without changing runtime manifests."""
    manifest = dict(source)
    tags = manifest.pop("tags", [])
    has_predecessor = "replaces" in manifest
    predecessor = manifest.pop("replaces", None)
    entry = {"manifest": manifest, "tags": tags}
    if "icon" in manifest:
        icon = manifest.pop("icon")
        if not valid_icon_path(icon):
            raise ValueError("invalid extension icon path")
        entry["icon"] = icon
    if has_predecessor:
        if not valid_extension_id(predecessor) or predecessor == manifest.get("id"):
            raise ValueError("invalid extension replaces declaration")
        entry["replaces"] = predecessor
    return entry


def entry_inventory(entry):
    """The exact source-owned fields covered by generation provenance."""
    result = {"manifest": current_release(entry)["manifest"], "tags": entry.get("tags", [])}
    if "replaces" in entry:
        result["replaces"] = entry["replaces"]
    if "icon" in entry:
        result["icon"] = entry["icon"]
    return result


def current_release(entry):
    return entry["releases"][0] if "releases" in entry else entry


def release_fields(entry):
    return {key: entry[key] for key in RELEASE_FIELDS if key in entry}


def valid_icon_path(value):
    return isinstance(value, str) and len(value) <= 240 and re.fullmatch(
        r"assets/(?:[A-Za-z0-9_-][A-Za-z0-9._-]*/)*[A-Za-z0-9_-][A-Za-z0-9._-]*\.(?:png|svg)", value) is not None


def icon_url(extension_id, icon, commit, repository=SOURCE_REPOSITORY):
    if repository not in (SOURCE_REPOSITORY, DISTRIBUTION_REPOSITORY):
        raise ValueError("unknown icon source repository")
    if not valid_extension_id(extension_id) or not valid_icon_path(icon) or not re.fullmatch(r"[0-9a-f]{40}", commit):
        raise ValueError("unsafe immutable icon URL input")
    return f"https://raw.githubusercontent.com/{repository}/{commit}/extensions/{extension_id}/{icon}"


def known_repository_id(repository_id):
    return any(str(repository_id) == str(accepted) for _, accepted in CATALOG_REPOSITORIES)


def validate_downloads_timestamp(value):
    match = isinstance(value, str) and re.fullmatch(
            r"(?P<date_time>[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})"
            r"(?:\.[0-9]+)?"
            r"(?:Z|[+-](?:[01][0-9]|2[0-3]):[0-5][0-9])", value)
    if not match:
        raise ValueError("downloads_updated_at must be RFC 3339")
    try:
        datetime.datetime.strptime(match.group("date_time"), "%Y-%m-%dT%H:%M:%S")
    except ValueError:
        raise ValueError("downloads_updated_at must be RFC 3339") from None


def validate_entry_identities(entries):
    ids, predecessors = set(), set()
    for entry in entries:
        manifest = entry.get("manifest") if isinstance(entry, dict) else None
        extension_id = manifest.get("id") if isinstance(manifest, dict) else None
        if not valid_extension_id(extension_id) or extension_id in ids:
            raise ValueError("unsafe or duplicate extension id")
        ids.add(extension_id)
        if "replaces" in entry:
            predecessor = entry["replaces"]
            if not valid_extension_id(predecessor) or predecessor == extension_id:
                raise ValueError("invalid extension replaces declaration")
            if predecessor in predecessors:
                raise ValueError("ambiguous extension replaces declaration")
            predecessors.add(predecessor)
    if predecessors & ids:
        raise ValueError("replacement predecessor is still a current extension (cycle or duplicate identity)")
    return entries


def canonical_json(value):
    # Used for provenance comparisons. Signature verification always uses the raw payload.
    return json.dumps(value, ensure_ascii=False, sort_keys=True, separators=(",", ":"), allow_nan=False).encode("utf-8")


def inventory_hash(inventory):
    return payload_hash(canonical_json(inventory))


def validate_deferred_extensions(generation):
    """Strictly validate the optional deferred_extensions map in a signed generation.

    A deferred id maps to the earliest source commit at which its unpublished change was observed,
    or the empty initial marker when the extension has never been in the catalog. Bootstrap is the
    frozen migration and must never carry pending failures.
    """
    if DEFERRED_EXTENSIONS_FIELD not in generation:
        return {}
    value = generation[DEFERRED_EXTENSIONS_FIELD]
    if generation.get("mode") == "bootstrap":
        raise ValueError("bootstrap generation must not carry deferred_extensions")
    if not isinstance(value, dict):
        raise ValueError("deferred_extensions must be an object keyed by extension id")
    for extension_id, baseline in value.items():
        if not valid_extension_id(extension_id):
            raise ValueError("deferred_extensions key is not a valid extension id")
        if not isinstance(baseline, str) or (
            baseline != DEFERRED_INITIAL_BASELINE and not FULL_SHA_RE.fullmatch(baseline)
        ):
            raise ValueError("deferred_extensions baseline must be a full commit SHA or the initial marker")
    return value


def deferred_extensions(generation):
    """Return the validated deferred map of a generation, or an empty dict when absent."""
    if not isinstance(generation, dict):
        return {}
    value = generation.get(DEFERRED_EXTENSIONS_FIELD)
    return dict(value) if isinstance(value, dict) else {}


def deferred_baseline(prior_generation, extension_id, previous_entry):
    """Earliest baseline for an extension that failed this run.

    A baseline already recorded by the signed predecessor is inherited unchanged so consecutive
    partial publishes keep the original retry window. A newly failed, already published extension
    anchors at the predecessor's source_commit; a never-published one uses the initial marker.
    """
    prior = prior_generation.get(DEFERRED_EXTENSIONS_FIELD) if isinstance(prior_generation, dict) else None
    if isinstance(prior, dict) and extension_id in prior:
        return prior[extension_id]
    if previous_entry is None:
        return DEFERRED_INITIAL_BASELINE
    source_commit = prior_generation.get("source_commit") if isinstance(prior_generation, dict) else None
    if not isinstance(source_commit, str) or not FULL_SHA_RE.fullmatch(source_commit):
        raise ValueError("cannot derive a deferred baseline without the predecessor source_commit")
    return source_commit


def build_deferred_extensions(failed_ids, prior_entries, prior_generation):
    """Resolve the generation.deferred_extensions map for exactly this run's failed extensions."""
    result = {}
    for extension_id in sorted(set(failed_ids)):
        if not valid_extension_id(extension_id):
            raise ValueError("failed extension id is not valid")
        result[extension_id] = deferred_baseline(
            prior_generation, extension_id, prior_entries.get(extension_id))
    return result


def validate_generation(generation):
    allowed_fields = GENERATION_FIELDS | {DEFERRED_EXTENSIONS_FIELD}
    if (not isinstance(generation, dict)
            or not GENERATION_FIELDS <= set(generation)
            or not set(generation) <= allowed_fields):
        raise ValueError("new catalog requires signed generation provenance")
    repository_id = generation["repository_id"]
    # bool is a subclass of int; require the exact integer type so true cannot stand in for an id.
    if (type(repository_id) is not int or
            not any(generation["repository"] == repository and repository_id == accepted
                    for repository, accepted in CATALOG_REPOSITORIES)):
        raise ValueError("generation repository identity mismatch")
    if not isinstance(generation["source_commit"], str) or not FULL_SHA_RE.fullmatch(generation["source_commit"]):
        raise ValueError("generation source_commit must be a full SHA")
    for name in ("base_catalog_hash", "source_inventory_hash"):
        if not isinstance(generation[name], str) or not re.fullmatch(r"sha256:[0-9a-f]{64}", generation[name]):
            raise ValueError("invalid generation hash")
    if generation["mode"] not in ("bootstrap", "versions"):
        raise ValueError("invalid generation mode")
    validate_deferred_extensions(generation)
    return generation


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate JSON key: " + key)
        result[key] = value
    return result


def invalid_constant(value):
    raise ValueError("non-JSON numeric constant: " + value)


def loads(data):
    if not isinstance(data, (str, bytes, bytearray)):
        raise ValueError("catalog JSON must be text or bytes")
    try:
        return json.loads(data, object_pairs_hook=unique_object, parse_constant=invalid_constant)
    except RecursionError as error:
        raise ValueError("catalog JSON nesting exceeds limit") from error


def encode(value):
    return (json.dumps(value, ensure_ascii=False, indent=2, allow_nan=False) + "\n").encode("utf-8")


def public_raw(line):
    if not isinstance(line, str) or not line.startswith("ed25519:"):
        raise ValueError("not an Ed25519 public key")
    try:
        raw = base64.b64decode(line[8:], validate=True)
    except (binascii.Error, ValueError) as error:
        raise ValueError("Ed25519 public key is not valid base64") from error
    if len(raw) != 32:
        raise ValueError("public key must be 32 bytes")
    return raw


def key_id(raw):
    return hashlib.sha256(raw).hexdigest()[:16]


def openssl(*args):
    try:
        result = subprocess.run(
            ["openssl", *map(str, args)],
            stdin=subprocess.DEVNULL,
            capture_output=True,
            timeout=30,
        )
    except (OSError, subprocess.TimeoutExpired) as error:
        # Never surface process errors, diagnostics or key paths.
        raise ValueError("OpenSSL operation failed: " + str(args[0])) from error
    if result.returncode:
        # Never include OpenSSL diagnostics or key paths in logs.
        raise ValueError("OpenSSL operation failed: " + str(args[0]))
    return result.stdout


def verify_signature(payload, signature, public_key=None):
    raw = public_raw(public_key or APPROVED_PUBLIC_KEY)
    if not isinstance(signature, dict):
        raise ValueError("signature must be an object")
    if set(signature) - SIGNATURE_FIELDS:
        raise ValueError("signature contains unsupported fields")
    if signature.get("alg") != "ed25519":
        raise ValueError("signature algorithm must be ed25519")
    signature_key_id = signature.get("key_id")
    if not isinstance(signature_key_id, str) or not signature_key_id:
        raise ValueError("signature key_id must be a non-empty string")
    if signature_key_id != key_id(raw):
        raise ValueError("signature key does not match approved key")
    encoded_signature = signature.get("sig")
    if not isinstance(encoded_signature, str) or not encoded_signature:
        raise ValueError("signature sig must be a non-empty base64 string")
    try:
        sig = base64.b64decode(encoded_signature, validate=True)
    except (binascii.Error, ValueError) as error:
        raise ValueError("signature sig is not valid base64") from error
    if len(sig) != 64:
        raise ValueError("signature must be 64 bytes")
    with tempfile.TemporaryDirectory() as directory:
        d = pathlib.Path(directory)
        (d / "public.pem").write_bytes(b"-----BEGIN PUBLIC KEY-----\n" +
                                      base64.encodebytes(SPKI_PREFIX + raw) + b"-----END PUBLIC KEY-----\n")
        (d / "payload").write_bytes(payload)
        (d / "signature").write_bytes(sig)
        openssl("pkeyutl", "-verify", "-pubin", "-inkey", d / "public.pem", "-rawin",
                "-in", d / "payload", "-sigfile", d / "signature")


def require_nonnegative_integer(value, field):
    # type(...) is int, not isinstance: True/False are int subclasses and must not count.
    if type(value) is not int or value < 0:
        raise ValueError(f"{field} must be a nonnegative integer")


def validate_payload(payload):
    if (not isinstance(payload, dict)
            or type(payload.get("market_version")) is not int
            or payload.get("market_version") != 1):
        raise ValueError("unsupported catalog payload")
    entries = payload.get("extensions")
    if not isinstance(entries, list):
        raise ValueError("extensions must be an array")
    if "generation" in payload:
        validate_generation(payload["generation"])
    validate_entry_identities(entries)
    ranked = "downloads_updated_at" in payload
    if ranked:
        validate_downloads_timestamp(payload["downloads_updated_at"])
    for entry in entries:
        if "icon" in entry and not valid_icon_path(entry["icon"]):
            raise ValueError("invalid extension icon path")
        if "icon_url" in entry:
            value = entry["icon_url"]
            for repository, _ in CATALOG_REPOSITORIES:
                prefix = f"https://raw.githubusercontent.com/{repository}/"
                if not isinstance(value, str) or not value.startswith(prefix):
                    continue
                parts = value[len(prefix):].split("/", 3)
                if (len(parts) != 4 or parts[1] != "extensions" or
                        value != icon_url(entry["manifest"]["id"], entry.get("icon"), parts[0],
                                         repository=repository)):
                    raise ValueError("icon_url must match the extension icon at a full commit SHA")
                break
            else:
                raise ValueError("icon_url must be an immutable official HTTPS URL")
        if ranked or "downloads" in entry:
            require_nonnegative_integer(entry.get("downloads"), "downloads")
        if "downloads_7d" in entry:
            require_nonnegative_integer(entry["downloads_7d"], "downloads_7d")
        extension_id = entry["manifest"]["id"]
        try:
            validate_release(entry, extension_id, compatibility=True)
            if "releases" in entry:
                validate_releases(entry, extension_id)
        except ValueError as error:
            raise ValueError(f"{extension_id}: {error}") from error
    if ranked and entries != sorted(entries, key=lambda e: (-e["downloads"], e["manifest"]["id"])):
        raise ValueError("catalog must be sorted by downloads descending, then id")
    return payload


def validate_release(release, extension_id, *, compatibility):
    manifest = release.get("manifest")
    if not isinstance(manifest, dict) or manifest.get("id") != extension_id:
        raise ValueError("release manifest id must match the top-level extension id")
    for field in ("icon", "tags", "replaces"):
        if field in manifest:
            raise ValueError(f"packaged manifests must not contain {field}")
    if not valid_version(manifest.get("version")):
        raise ValueError("unsafe extension version")
    check_manifest_schema(manifest, compatibility=compatibility)
    packages = release.get("packages")
    if not isinstance(packages, list) or not packages:
        raise ValueError("release must have packages")
    platforms = set()
    for package in packages:
        if not isinstance(package, dict):
            raise ValueError("package must be an object")
        sha = package.get("sha256")
        if not isinstance(sha, str) or not re.fullmatch(r"[0-9a-f]{64}", sha):
            raise ValueError("archive SHA256 must be lowercase hex")
        size = package.get("size")
        if type(size) is not int or not 0 < size <= PACKAGE_MOST:
            raise ValueError("archive size must be positive and at most 200 MiB")
        platform = package_platform(package)
        if platform in platforms:
            raise ValueError("unsafe or duplicate package platform")
        platforms.add(platform)
        url = package.get("url")
        if not isinstance(url, str) or not url.strip():
            raise ValueError("package URL is missing")


def validate_releases(entry, extension_id):
    releases = entry["releases"]
    if not isinstance(releases, list) or not 1 <= len(releases) <= RELEASE_MOST:
        raise ValueError(f"releases must be an array of 1 to {RELEASE_MOST} entries")
    top = version_key(entry["manifest"]["version"])
    previous = None
    for release in releases:
        if not isinstance(release, dict) or release.keys() - RELEASE_FIELDS:
            raise ValueError("release fields must be manifest, packages and optional l10n")
        if "l10n" in release and not isinstance(release["l10n"], dict):
            raise ValueError("release l10n must be an object")
        validate_release(release, extension_id, compatibility=False)
        version = version_key(release["manifest"]["version"])
        if version <= top or (previous is not None and version >= previous):
            raise ValueError("release versions must descend strictly and be newer than the top-level version")
        # Historical signed catalogs are checked against the declared range. New sources also
        # have to meet the permission-specific minimum before publication.
        if not raises_floor(release["manifest"], entry):
            raise ValueError("release engines.persona floor must be higher than the top-level floor")
        previous = version


def package_platform(package):
    """The package's platform as the hub reads it: `platforms` lists GOOS-GOARCH values; absent means any.

    Publication makes one package per platform, so a list holds exactly one value. The singular `platform`
    is not a hub field: a hub would ignore it and install the package everywhere, so it is refused."""
    if "platform" in package:
        raise ValueError("unsafe or duplicate package platform: use the hub's platforms list")
    if "platforms" not in package:
        return "any"
    platforms = package["platforms"]
    if (not isinstance(platforms, list) or len(platforms) != 1 or not isinstance(platforms[0], str) or
            not re.fullmatch(r"(?:linux|darwin|windows)-(?:amd64|arm64)", platforms[0])):
        raise ValueError("unsafe or duplicate package platform")
    return platforms[0]


def envelope(payload, signatures):
    # Strict UTF-8 round trip preserves all signed bytes, including whitespace and trailing newline.
    text = payload.decode("utf-8")
    validate_payload(loads(text))
    return {"payload": text, "signatures": signatures}


def verified(path=CATALOG, public_key=None):
    # Read one byte past the cap so an oversized file is rejected without loading it whole.
    with pathlib.Path(path).open("rb") as handle:
        data = handle.read(MAX_CATALOG_BYTES + 1)
    if len(data) > MAX_CATALOG_BYTES:
        raise ValueError("catalog exceeds the maximum supported size")
    return verified_data(data, public_key)


def verified_data(data, public_key=None):
    if not isinstance(data, (bytes, str)):
        raise ValueError("catalog data must be UTF-8 text or bytes")
    wrapper = loads(data)
    if not isinstance(wrapper, dict) or set(wrapper) != {"payload", "signatures"}:
        raise ValueError("catalog must be a single signed envelope")
    if not isinstance(wrapper["payload"], str):
        raise ValueError("payload must be a raw UTF-8 JSON string")
    signatures = wrapper["signatures"]
    if not isinstance(signatures, list) or len(signatures) != 1:
        raise ValueError("exactly one approved signature is required")
    payload = wrapper["payload"].encode("utf-8")
    verify_signature(payload, signatures[0], public_key)
    result = validate_payload(loads(payload))
    if result.get("signing_key") != (public_key or APPROVED_PUBLIC_KEY):
        raise ValueError("payload signing_key differs from approved public key")
    return payload, result
