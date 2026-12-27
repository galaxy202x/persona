#!/usr/bin/env python3
"""Verify/sign the embedded catalog, or convert a verified detached signature without a private key."""
import argparse
import base64
import os
import pathlib
import sys
import tempfile

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import catalog
import index


def _read_bounded(path, limit=catalog.MAX_CATALOG_BYTES):
    """Read at most ``limit + 1`` bytes so an oversized input is rejected without loading it whole."""
    with pathlib.Path(path).open("rb") as handle:
        data = handle.read(limit + 1)
    if len(data) > limit:
        raise ValueError("input exceeds the maximum supported size")
    return data


def _write_verified_atomic(output, encoded):
    """Verify the encoded envelope in memory, then replace the output atomically.

    The target file keeps its previous contents until ``os.replace`` succeeds; any temporary file is
    removed on failure. The replaced file is re-read and verified as the final check.
    """
    catalog.verified_data(encoded)
    target = pathlib.Path(output)
    temporary_path = None
    try:
        with tempfile.NamedTemporaryFile(
            mode="wb",
            dir=target.parent,
            prefix=".sign-index-",
            suffix=".tmp",
            delete=False,
        ) as temporary:
            temporary_path = pathlib.Path(temporary.name)
            temporary.write(encoded)
            temporary.flush()
        os.replace(temporary_path, target)
    except BaseException:
        if temporary_path is not None:
            try:
                temporary_path.unlink()
            except OSError:
                pass
        raise
    catalog.verified(target)


def convert_legacy(source, signature, public_key, output):
    payload = _read_bounded(source, catalog.MAX_CATALOG_BYTES)
    key_line = _read_bounded(public_key, catalog.MAX_CATALOG_BYTES).decode("utf-8").strip()
    if key_line != catalog.APPROVED_PUBLIC_KEY:
        raise ValueError("legacy public key differs from approved key")
    signature_object = catalog.loads(_read_bounded(signature, catalog.MAX_CATALOG_BYTES))
    if not isinstance(signature_object, dict):
        raise ValueError("legacy signature must be a JSON object")
    catalog.verify_signature(payload, signature_object)
    payload_object = catalog.loads(payload)
    if not isinstance(payload_object, dict):
        raise ValueError("catalog payload must be a JSON object")
    body = catalog.validate_payload(payload_object)
    if body.get("signing_key") != key_line:
        raise ValueError("legacy payload signing_key differs from approved key")
    wrapper = catalog.envelope(payload, [signature_object])
    _write_verified_atomic(output, catalog.encode(wrapper))


def sign(payload_path, output, source_commit=None, base_catalog=None):
    payload = _read_bounded(payload_path, catalog.MAX_CATALOG_BYTES)
    payload_object = catalog.loads(payload)
    if not isinstance(payload_object, dict):
        raise ValueError("catalog payload must be a JSON object")
    body = catalog.validate_payload(payload_object)
    generation = catalog.validate_generation(body.get("generation"))
    if source_commit is not None:
        if generation["source_commit"] != index.full_sha(source_commit):
            raise ValueError("payload source differs from trusted signing checkout")
        index.check_source(generation, source_commit, body, base_catalog=base_catalog)
    if body.get("signing_key") != catalog.APPROVED_PUBLIC_KEY:
        raise ValueError("payload signing_key differs from approved key")
    with tempfile.TemporaryDirectory() as directory:
        pem = os.environ.get("EXTENSION_MARKET_SIGNING_KEY", "")
        if not pem.strip():
            raise ValueError("EXTENSION_MARKET_SIGNING_KEY is required; refusing unsigned publication")
        key_file = pathlib.Path(directory) / "key.pem"
        fd = os.open(key_file, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "w") as file:
            file.write(pem)
        der = catalog.openssl("pkey", "-in", key_file, "-pubout", "-outform", "DER")
        if der != catalog.SPKI_PREFIX + catalog.public_raw(catalog.APPROVED_PUBLIC_KEY):
            raise ValueError("private key does not match approved public key")
        # Sign the exact bytes that passed validation: stage them in a private file so a concurrent
        # replacement of payload_path cannot change what OpenSSL signs (TOCTOU).
        payload_file = pathlib.Path(directory) / "payload.bin"
        fd = os.open(payload_file, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "wb") as file:
            file.write(payload)
        sig = catalog.openssl("pkeyutl", "-sign", "-inkey", key_file, "-rawin", "-in", payload_file)
        signature = {"alg": "ed25519", "key_id": catalog.key_id(der[len(catalog.SPKI_PREFIX):]),
                     "sig": base64.b64encode(sig).decode("ascii")}
        catalog.verify_signature(payload, signature)
        _write_verified_atomic(output, catalog.encode(catalog.envelope(payload, [signature])))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    verify = commands.add_parser("verify")
    verify.add_argument("--catalog", default=catalog.CATALOG)
    convert = commands.add_parser("convert-legacy")
    convert.add_argument("--catalog", default=catalog.CATALOG)
    convert.add_argument("--signature", default=str(catalog.CATALOG) + ".sig")
    convert.add_argument("--public-key", default=catalog.ROOT / "market.pub")
    convert.add_argument("--output", default=catalog.CATALOG)
    signing = commands.add_parser("sign")
    signing.add_argument("--payload", required=True)
    signing.add_argument("--output", required=True)
    signing.add_argument("--source-commit", required=True, help="Trusted Actions checkout SHA, not artifact metadata")
    signing.add_argument("--base-catalog", help="Verified signed predecessor catalog; required for monorepo trees without a tracked index")
    args = parser.parse_args()
    if args.command == "verify":
        catalog.verified(args.catalog)
    elif args.command == "convert-legacy":
        convert_legacy(args.catalog, args.signature, args.public_key, args.output)
    else:
        sign(args.payload, args.output, args.source_commit, args.base_catalog)
    print("catalog: verified approved key " + catalog.APPROVED_KEY_ID)


if __name__ == "__main__":
    try:
        main()
    except (ValueError, OSError, TypeError, KeyError) as error:
        sys.exit("catalog: failed: " + str(error))
