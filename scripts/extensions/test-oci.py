#!/usr/bin/env python3
"""OCI contract, idempotency, corruption and anonymous/auth boundary tests, without network."""
import copy
import email.message
import io
import json
import pathlib
import sys
import unittest
import urllib.error
import urllib.parse
from unittest import mock

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import oci


class FakeRegistry:
    def __init__(self):
        self.blobs, self.manifests, self.calls = {}, {}, []
        self.failure = None
        self.redirect = None

    def __call__(self, method, url, headers=None, data=None, limit=oci.MAX_BLOB):
        self.calls.append((method, url, headers or {}, data))
        parsed = urllib.parse.urlsplit(url)
        if parsed.path == "/token":
            return 200, {}, b'{"token":"synthetic-registry-session"}'
        if self.failure:
            return self.failure, {}, b""
        if "/blobs/uploads/" in parsed.path:
            if method == "POST":
                return 202, {"Location": "https://ghcr.io" + parsed.path + "synthetic?_state=synthetic"}, b""
            expected = dict(urllib.parse.parse_qsl(parsed.query))["digest"]
            if oci.digest(data) != expected:
                raise AssertionError("blob upload digest mismatch")
            self.blobs[expected] = data
            return 201, {"Docker-Content-Digest": expected}, b""
        if "/blobs/" in parsed.path:
            ref = parsed.path.split("/blobs/", 1)[1]
            if self.redirect and method == "GET":
                return 307, {"Location": self.redirect}, b""
            if ref not in self.blobs:
                return 404, {}, b""
            body = self.blobs[ref] if method == "GET" else b""
            return 200, {}, body
        if "/manifests/" in parsed.path:
            ref = parsed.path.split("/manifests/", 1)[1]
            if method == "PUT":
                self.manifests[ref] = data
                self.manifests[oci.digest(data)] = data
                return 201, {"Docker-Content-Digest": oci.digest(data)}, b""
            if ref not in self.manifests:
                return 404, {}, b""
            body = self.manifests[ref]
            return 200, {"Docker-Content-Digest": oci.digest(body)}, body
        raise AssertionError("unexpected fake request")

    def client(self, credential="synthetic", username="synthetic"):
        return oci.Registry(oci.repository("demo"), credential, username, transport=self)

    def preload(self, archive=b"synthetic archive", platform="any"):
        obj = oci.manifest("demo", "1.2.3", oci.digest(archive), len(archive), platform)
        data = oci.manifest_bytes(obj)
        self.blobs.update({oci.digest(archive): archive, oci.digest(oci.EMPTY_CONFIG): oci.EMPTY_CONFIG})
        self.manifests.update({oci.version_tag("1.2.3", platform): data, oci.digest(data): data})
        return obj, oci.digest(data)


class OCITests(unittest.TestCase):
    def setUp(self):
        self.server = FakeRegistry()
        self.client = self.server.client()

    def test_schema2_empty_config_single_layer_contract(self):
        obj = oci.manifest("demo", "1.2.3", oci.digest(b"archive"), 7)
        self.assertEqual(obj["schemaVersion"], 2)
        self.assertEqual(obj["artifactType"], "application/vnd.persona.extension.v1")
        self.assertEqual(obj["config"], {"mediaType": oci.CONFIG_TYPE, "digest": oci.digest(b"{}"), "size": 2})
        self.assertEqual(len(obj["layers"]), 1)
        self.assertEqual(obj["layers"][0]["mediaType"], "application/vnd.persona.extension.package.v1+gzip")
        self.assertEqual(obj["layers"][0]["annotations"]["org.opencontainers.image.title"], "demo-1.2.3.tar.gz")
        self.assertEqual(obj["annotations"]["org.opencontainers.image.source"], "https://github.com/nwverse/persona-extensions")

    def test_publish_and_rerun_do_not_write_existing_tag(self):
        first = self.client.push_once("demo", "1.2.3", b"archive")
        writes = sum(c[0] in ("PUT", "POST") for c in self.server.calls)
        second = self.client.push_once("demo", "1.2.3", b"archive")
        self.assertEqual(first, second)
        self.assertEqual(writes, sum(c[0] in ("PUT", "POST") for c in self.server.calls))
        self.assertNotEqual(first, oci.digest(b"archive"))

    def test_existing_tag_archive_conflict_hard_fails_without_writes(self):
        self.server.preload(b"original")
        with self.assertRaisesRegex(ValueError, "conflicts"):
            self.client.push_once("demo", "1.2.3", b"replacement")
        self.assertFalse(any(c[0] in ("PUT", "POST") for c in self.server.calls))

    def test_same_tag_source_annotation_conflict_fails(self):
        obj, _ = self.server.preload(b"original")
        obj["annotations"]["org.opencontainers.image.source"] = "https://example.com/other"
        self.server.manifests["1.2.3"] = oci.manifest_bytes(obj)
        with self.assertRaisesRegex(ValueError, "conflicts"):
            self.client.push_once("demo", "1.2.3", b"original")

    def test_unknown_auth_or_server_failure_is_not_absence(self):
        for status in (401, 403, 429, 500, 503):
            self.server.failure = status
            with self.assertRaises(ValueError):
                self.client.push_once("demo", "1.2.3", b"archive")
        self.assertFalse(any(c[0] in ("PUT", "POST") for c in self.server.calls))

    def test_transport_failure_is_not_absence(self):
        self.client.token = "synthetic"
        self.client.transport = mock.Mock(side_effect=ValueError("transport failed"))
        with self.assertRaisesRegex(ValueError, "transport"):
            self.client.push_once("demo", "1.2.3", b"archive")

    def test_anonymous_public_gate_checks_manifest_and_blob_digests(self):
        obj, ref = self.server.preload(b"archive")
        package = {"url": oci.package_url("demo", ref), "sha256": oci.digest(b"archive")[7:], "size": 7}
        anon = self.server.client(None, None)
        self.assertEqual(oci.verify_package(anon, "demo", "1.2.3", package), ref)
        token_request = self.server.calls[0]
        self.assertNotIn("Authorization", token_request[2])
        self.assertEqual(dict(urllib.parse.parse_qsl(urllib.parse.urlsplit(token_request[1]).query))["scope"],
                         "repository:nwverse/persona-extensions/demo:pull")
        self.server.blobs[obj["layers"][0]["digest"]] = b"corrupt"
        with self.assertRaisesRegex(ValueError, "checksum"):
            oci.verify_package(anon, "demo", "1.2.3", package)

    def test_private_package_fails_anonymous_gate(self):
        self.server.failure = 403
        anon = self.server.client(None, None)
        with self.assertRaisesRegex(ValueError, "403"):
            anon.read_manifest("sha256:" + "1" * 64)

    def test_anonymous_401_and_403_include_private_package_hint_only_when_anonymous(self):
        ref = "sha256:" + "1" * 64
        for status in (401, 403):
            with self.subTest(phase="request", anonymous=True, status=status):
                self.server.failure = status
                anon = self.server.client(None, None)
                with self.assertRaises(ValueError) as caught:
                    anon.read_manifest(ref)
                self.assertEqual(
                    str(caught.exception),
                    f"OCI GET failed (HTTP {status}: package may be private or not yet public)",
                )
            with self.subTest(phase="request", anonymous=False, status=status):
                self.server.failure = status
                authed = self.server.client("synthetic-secret", "synthetic-user")
                with self.assertRaises(ValueError) as caught:
                    authed.read_manifest(ref)
                self.assertEqual(str(caught.exception), f"OCI GET failed (HTTP {status})")
                self.assertNotIn("private", str(caught.exception))
            with self.subTest(phase="token", anonymous=True, status=status):
                anon = oci.Registry(
                    oci.repository("demo"),
                    transport=lambda method, url, headers=None, data=None, limit=oci.MAX_BLOB: (status, {}, b""),
                )
                with self.assertRaises(ValueError) as caught:
                    anon.read_manifest(ref)
                self.assertEqual(
                    str(caught.exception),
                    f"OCI token request failed (HTTP {status}: package may be private or not yet public)",
                )
            with self.subTest(phase="token", anonymous=False, status=status):
                authed = oci.Registry(
                    oci.repository("demo"),
                    credential="synthetic-secret",
                    username="synthetic-user",
                    transport=lambda method, url, headers=None, data=None, limit=oci.MAX_BLOB: (status, {}, b""),
                )
                with self.assertRaises(ValueError) as caught:
                    authed.read_manifest(ref)
                self.assertEqual(str(caught.exception), f"OCI token request failed (HTTP {status})")
                self.assertNotIn("private", str(caught.exception))
        # Non-auth errors in anonymous mode must not emit the private-package hint.
        self.server.failure = 500
        with self.assertRaises(ValueError) as caught:
            self.server.client(None, None).read_manifest(ref)
        self.assertEqual(str(caught.exception), "OCI GET failed (HTTP 500)")

    def test_fetch_anonymous_401_and_403_never_leak_headers_body_or_url(self):
        ref = "sha256:" + "1" * 64
        secret_body = b'{"errors":[{"message":"ghp_synthetic_secret_leak"}]}'
        secret_token = "synthetic-session-token-value"

        def make_http_error(code, url):
            headers = email.message.Message()
            headers["Www-Authenticate"] = 'Bearer realm="https://ghcr.io/token",error="secret_header_value"'
            headers["X-Debug-Secret"] = "header-secret-value"
            return urllib.error.HTTPError(url, code, "Forbidden", headers, io.BytesIO(secret_body))

        class FakeResponse:
            status = 200
            headers = {}

            def __init__(self, payload):
                self._payload = payload

            def __enter__(self):
                return self

            def __exit__(self, *args):
                return False

            def read(self, size=-1):
                return self._payload

        for phase in ("token", "manifest"):
            for code in (401, 403):
                with self.subTest(phase=phase, code=code):
                    def fake_open(opener_self, req, timeout=60):
                        if "/token?" in req.full_url:
                            if phase == "token":
                                raise make_http_error(code, req.full_url)
                            return FakeResponse(json.dumps({"token": secret_token}).encode())
                        raise make_http_error(code, req.full_url)

                    anon = oci.Registry(oci.repository("demo"), transport=oci.fetch)
                    with mock.patch.object(oci.urllib.request.OpenerDirector, "open", fake_open):
                        with self.assertRaises(ValueError) as caught:
                            anon.read_manifest(ref)
                    message = str(caught.exception)
                    self.assertIn(f"HTTP {code}: package may be private or not yet public", message)
                    for leaked in (
                        "ghp_synthetic_secret_leak",
                        secret_token,
                        "secret_header_value",
                        "header-secret-value",
                        "Www-Authenticate",
                        "X-Debug-Secret",
                        "https://ghcr.io",
                    ):
                        self.assertNotIn(leaked, message)

    def test_corrupted_manifest_digest_fails(self):
        _, ref = self.server.preload()
        self.server.manifests[ref] += b" "
        with self.assertRaisesRegex(ValueError, "manifest digest"):
            self.client.read_manifest(ref)

    def test_redirect_to_blob_storage_strips_credentials(self):
        obj, _ = self.server.preload()
        target = "https://pkg-containers.githubusercontent.com/synthetic"
        self.server.redirect = target
        layer = obj["layers"][0]
        calls = []
        def transport(method, url, headers=None, data=None, limit=oci.MAX_BLOB):
            if url == target:
                calls.append(headers)
                return 200, {}, b"synthetic archive"
            return self.server(method, url, headers, data, limit)
        self.client.transport = transport
        self.client.read_blob(layer["digest"], layer["size"])
        self.assertEqual(calls, [{}])

    def test_redirect_to_untrusted_storage_or_upload_fails(self):
        self.server.redirect = "https://example.com/collect"
        with self.assertRaisesRegex(ValueError, "untrusted"):
            self.client.read_blob(oci.digest(b"archive"), 7)
        self.client.token = "synthetic"
        self.client.transport = mock.Mock(side_effect=[(404, {}, b""), (202, {"Location": "https://example.com/upload"}, b"")])
        with self.assertRaisesRegex(ValueError, "untrusted"):
            self.client.upload_blob(b"archive")
        prefix = "/v2/" + self.client.path + "/blobs/"
        for location in ("/v2/other/repository/blobs/upload/7.session", prefix + "upload/", prefix + "upload/a/../../x",
                         prefix + "upload/session#fragment", "http://ghcr.io" + prefix + "upload/session",
                         "https://ghcr.io.example.com" + prefix + "upload/session", prefix + "uploadsession"):
            self.client.transport = mock.Mock(side_effect=[(404, {}, b""), (202, {"Location": location}, b"")])
            with self.subTest(location=location), self.assertRaisesRegex(ValueError, "untrusted"):
                self.client.upload_blob(b"archive")

    def test_ghcr_singular_upload_session_location(self):
        # GHCR answers POST /blobs/uploads/ with a relative /blobs/upload/<session> location (observed live).
        calls = []
        self.client.token = "synthetic"

        def transport(method, url, headers, data=None, limit=None):
            calls.append((method, url))
            if method == "HEAD":
                return 404, {}, b""
            if method == "POST":
                return 202, {"Location": "/v2/" + self.client.path + "/blobs/upload/7.0f1e2d3c-synthetic"}, b""
            return 201, {"Docker-Content-Digest": oci.digest(b"archive")}, b""
        self.client.transport = transport
        self.client.upload_blob(b"archive")
        put = [url for method, url in calls if method == "PUT"]
        self.assertEqual(len(put), 1)
        self.assertTrue(put[0].startswith("https://ghcr.io/v2/" + self.client.path + "/blobs/upload/7.0f1e2d3c-synthetic?"))
        self.assertIn("digest=sha256%3A", put[0])

    def test_registry_path_filename_and_digest_safety(self):
        for value in ("../demo", "demo/other", "Demo", "demo?x", "demo@x"):
            with self.assertRaises(ValueError):
                oci.repository(value)
        for url in ("oci:ghcr.io/other/demo@sha256:" + "1" * 64, "oci:ghcr.io/" + oci.repository("demo") + ":latest"):
            with self.assertRaises(ValueError):
                oci.parse_url(url, "demo")
        with self.assertRaises(ValueError):
            oci.filename("demo", "../../version")

    def test_explicit_platform_mapping_and_safe_titles(self):
        obj, ref = self.server.preload(b"archive", "darwin-arm64")
        package = {"url": oci.package_url("demo", ref), "sha256": oci.digest(b"archive")[7:], "size": 7, "platforms": ["darwin-arm64"]}
        self.assertEqual(oci.verify_package(self.server.client(None, None), "demo", "1.2.3", package), ref)
        self.assertEqual(obj["layers"][0]["annotations"]["org.opencontainers.image.title"], "demo-1.2.3__darwin-arm64.tar.gz")

    def test_missing_exception_has_default_message(self):
        self.assertEqual(str(oci.Missing()), "OCI resource not found")
        self.assertEqual(str(oci.Missing("custom detail")), "custom detail")

    def test_push_once_retries_transient_404_after_manifest_put(self):
        put_seen = False
        transient_404s_left = 3
        sleeps = []

        def transport(method, url, headers=None, data=None, limit=oci.MAX_BLOB):
            nonlocal put_seen, transient_404s_left
            if method == "PUT" and "/manifests/" in url:
                put_seen = True
                return self.server(method, url, headers, data, limit)
            if put_seen and method == "GET" and "/manifests/" in url and transient_404s_left > 0:
                transient_404s_left -= 1
                self.server.calls.append((method, url, headers or {}, data))
                return 404, {}, b""
            return self.server(method, url, headers, data, limit)

        client = oci.Registry(oci.repository("demo"), "synthetic", "synthetic",
                              transport=transport, sleeper=sleeps.append)
        ref = client.push_once("demo", "1.2.3", b"archive")
        self.assertEqual(ref, oci.digest(self.server.manifests["1.2.3"]))
        self.assertEqual(sleeps, list(oci.POST_PUT_READBACK_DELAYS[:3]))
        # Must not re-PUT the manifest during readback retries.
        manifest_puts = [c for c in self.server.calls if c[0] == "PUT" and "/manifests/" in c[1]]
        self.assertEqual(len(manifest_puts), 1)

    def test_push_once_fails_clearly_when_post_put_404_persists(self):
        put_seen = False
        sleeps = []

        def transport(method, url, headers=None, data=None, limit=oci.MAX_BLOB):
            nonlocal put_seen
            if method == "PUT" and "/manifests/" in url:
                put_seen = True
                return self.server(method, url, headers, data, limit)
            if put_seen and method == "GET" and "/manifests/" in url:
                self.server.calls.append((method, url, headers or {}, data))
                return 404, {}, b""
            return self.server(method, url, headers, data, limit)

        client = oci.Registry(oci.repository("demo"), "synthetic", "synthetic",
                              transport=transport, sleeper=sleeps.append)
        with self.assertRaisesRegex(ValueError, "published manifest not readable after upload"):
            client.push_once("demo", "1.2.3", b"archive")
        self.assertEqual(sleeps, list(oci.POST_PUT_READBACK_DELAYS))
        post_put_gets = [c for c in self.server.calls if c[0] == "GET" and "/manifests/" in c[1]]
        # Two pre-PUT existing() checks + 1 initial readback + len(delays) retries.
        self.assertEqual(len(post_put_gets), 2 + len(oci.POST_PUT_READBACK_DELAYS) + 1)

    def test_push_once_does_not_retry_non_404_error_after_manifest_put(self):
        put_seen = False
        sleeps = []

        def transport(method, url, headers=None, data=None, limit=oci.MAX_BLOB):
            nonlocal put_seen
            if method == "PUT" and "/manifests/" in url:
                put_seen = True
                return self.server(method, url, headers, data, limit)
            if put_seen and method == "GET" and "/manifests/" in url:
                self.server.calls.append((method, url, headers or {}, data))
                return 500, {}, b""
            return self.server(method, url, headers, data, limit)

        client = oci.Registry(oci.repository("demo"), "synthetic", "synthetic",
                              transport=transport, sleeper=sleeps.append)
        with self.assertRaisesRegex(ValueError, "HTTP 500"):
            client.push_once("demo", "1.2.3", b"archive")
        self.assertEqual(sleeps, [])

    def test_fetch_validates_content_length_strictly(self):
        class FakeResponse:
            status = 200

            def __init__(self, headers, payload=b"ok"):
                self.headers = headers
                self._payload = payload
                self.read_called = False

            def __enter__(self):
                return self

            def __exit__(self, *args):
                return False

            def read(self, size=-1):
                self.read_called = True
                return self._payload[:size] if size >= 0 else self._payload

        for bad in ("-1", "abc", "10, 10", "", "+10", " 10 ", "10\n"):
            with self.subTest(content_length=bad):
                resp = FakeResponse({"Content-Length": bad})
                with mock.patch.object(oci.urllib.request.OpenerDirector, "open", return_value=resp):
                    with self.assertRaisesRegex(ValueError, "invalid OCI Content-Length"):
                        oci.fetch("GET", "https://ghcr.io/v2/nwverse/persona-extensions/demo/manifests/1.2.3", limit=64)
                self.assertFalse(resp.read_called)

        duplicate_headers = email.message.Message()
        duplicate_headers.add_header("Content-Length", "2")
        duplicate_headers.add_header("Content-Length", "2")
        dup_resp = FakeResponse(duplicate_headers)
        with mock.patch.object(oci.urllib.request.OpenerDirector, "open", return_value=dup_resp):
            with self.assertRaisesRegex(ValueError, "invalid OCI Content-Length"):
                oci.fetch("GET", "https://ghcr.io/v2/nwverse/persona-extensions/demo/manifests/1.2.3", limit=64)
        self.assertFalse(dup_resp.read_called)

        over_resp = FakeResponse({"Content-Length": "65"})
        with mock.patch.object(oci.urllib.request.OpenerDirector, "open", return_value=over_resp):
            with self.assertRaisesRegex(ValueError, "exceeds size limit"):
                oci.fetch("GET", "https://ghcr.io/v2/nwverse/persona-extensions/demo/manifests/1.2.3", limit=64)
        self.assertFalse(over_resp.read_called)

        ok_resp = FakeResponse({"Content-Length": "2"}, b"ok")
        with mock.patch.object(oci.urllib.request.OpenerDirector, "open", return_value=ok_resp):
            status, _, body = oci.fetch("GET", "https://ghcr.io/v2/nwverse/persona-extensions/demo/manifests/1.2.3", limit=2)
        self.assertEqual((status, body), (200, b"ok"))

        head_resp = FakeResponse({"Content-Length": "999999"}, b"")
        with mock.patch.object(oci.urllib.request.OpenerDirector, "open", return_value=head_resp):
            status, _, body = oci.fetch("HEAD", "https://ghcr.io/v2/nwverse/persona-extensions/demo/blobs/sha256:" + "1" * 64, limit=1)
        self.assertEqual((status, body), (200, b""))

    def test_registry_init_validates_path_and_credentials(self):
        valid_path = oci.repository("demo")
        for bad_path in (None, 123, b"nwverse/persona-extensions/demo", ["nwverse/persona-extensions/demo"]):
            with self.subTest(path=bad_path), self.assertRaises(ValueError):
                oci.Registry(bad_path, transport=self.server)

        for bad_cred in ("", 123, False, "secret\r\nX-Injected: 1", "secret\n", "secret\x00", "secret\x7f"):
            with self.subTest(credential=bad_cred), self.assertRaises(ValueError):
                oci.Registry(valid_path, credential=bad_cred, username="synthetic", transport=self.server)

        for bad_user in (None, "", 123, "user:colon", "user\r\nX-Injected: 1", "user\n", "user\x00", "user\x7f"):
            with self.subTest(username=bad_user), self.assertRaises(ValueError):
                oci.Registry(valid_path, credential="synthetic", username=bad_user, transport=self.server)

    def test_authorize_rejects_non_object_and_injectable_tokens(self):
        for payload in (b"[]", b'"token"', b"123", b"null", b"true"):
            with self.subTest(payload=payload):
                client = oci.Registry(
                    oci.repository("demo"),
                    transport=lambda method, url, headers=None, data=None, limit=oci.MAX_BLOB: (200, {}, payload),
                )
                with self.assertRaisesRegex(ValueError, "JSON object"):
                    client.authorize()
                self.assertIsNone(client.token)

        for bad_token in (
            "tok\r\nX-Injected: yes",
            "tok\nnext",
            "tok with space",
            "tok\ttab",
            "tok\x00null",
            "tok\x7fdel",
            "tok\u00e9nonascii",
        ):
            with self.subTest(token=bad_token):
                body = json.dumps({"token": bad_token}).encode("utf-8")
                client = oci.Registry(
                    oci.repository("demo"),
                    transport=lambda method, url, headers=None, data=None, limit=oci.MAX_BLOB: (200, {}, body),
                )
                with self.assertRaisesRegex(ValueError, "invalid characters"):
                    client.authorize()
                self.assertIsNone(client.token)

    def test_blob_redirect_rejects_malformed_and_bypass_urls(self):
        expected_digest = oci.digest(b"archive")
        bad_targets = (
            "https://.githubusercontent.com/blob",
            "https://.blob.core.windows.net/blob",
            "https://alpha..githubusercontent.com/blob",
            "https://alpha..blob.core.windows.net/blob",
            "https://githubusercontent.com/blob",
            "https://blob.core.windows.net/blob",
            "https://-bad.githubusercontent.com/blob",
            "https://bad-.githubusercontent.com/blob",
            "https://bad_host.githubusercontent.com/blob",
            "https://pkg.githubusercontent.com./blob",
            "https://[unclosed-ipv6/blob",
            "https://pkg.githubusercontent.com:99999/blob",
            "https://pkg.githubusercontent.com:abc/blob",
            "https://pkg.githubusercontent.com:8443/blob",
            "https://pkg.githubusercontent.com/blob#frag",
            "https://pkg.githubusercontent.com/blob#",
            "https://@pkg.githubusercontent.com/blob",
            "https://user:@pkg.githubusercontent.com/blob",
            "https://user" + "@" + "pkg.githubusercontent.com/blob",
            "https://pkg.githubusercontent.com/blob\r\nX-Injected: 1",
            "https://pkg.githubusercontent.com/blob\x00",
            "https://pkg.githubusercontent.com/blob\x7f",
            "http://pkg.githubusercontent.com/blob",
        )
        for target in bad_targets:
            with self.subTest(target=target):
                self.server.redirect = target
                with self.assertRaisesRegex(ValueError, "untrusted OCI blob redirect"):
                    self.client.read_blob(expected_digest, 7)

        for good_target in (
            "https://pkg-containers.githubusercontent.com/synthetic",
            "https://pkg-containers.githubusercontent.com:443/synthetic",
            "https://storage.blob.core.windows.net/container/object",
        ):
            with self.subTest(good_target=good_target):
                self.server.redirect = good_target
                def transport(method, url, headers=None, data=None, limit=oci.MAX_BLOB):
                    if url == good_target:
                        return 200, {}, b"archive"
                    return self.server(method, url, headers, data, limit)
                self.client.transport = transport
                self.assertEqual(self.client.read_blob(expected_digest, 7), b"archive")

    def test_upload_blob_rejects_control_chars_malformed_ipv6_and_digest_query_bypasses(self):
        prefix = "/v2/" + self.client.path + "/blobs/upload/session"
        self.client.token = "synthetic"
        for bad_location in (
            prefix + "\r\nX-Injected: 1",
            prefix + "\n",
            prefix + "\x00",
            prefix + "\x7f",
            "https://[unclosed-ipv6" + prefix,
            prefix + "#",
        ):
            with self.subTest(bad_location=bad_location):
                self.client.transport = mock.Mock(side_effect=[
                    (404, {}, b""),
                    (202, {"Location": bad_location}, b""),
                ])
                with self.assertRaisesRegex(ValueError, "untrusted OCI upload location"):
                    self.client.upload_blob(b"archive")

        for dup_query in (
            prefix + "?digest=",
            prefix + "?digest",
            prefix + "?DIGEST=sha256:" + "1" * 64,
            prefix + "?_state=synthetic&Digest=extra",
        ):
            with self.subTest(dup_query=dup_query):
                self.client.transport = mock.Mock(side_effect=[
                    (404, {}, b""),
                    (202, {"Location": dup_query}, b""),
                ])
                with self.assertRaisesRegex(ValueError, "already has digest"):
                    self.client.upload_blob(b"archive")

    def test_strict_type_boundaries_for_read_blob_read_manifest_and_package_url(self):
        valid_digest = oci.digest(b"x")
        for bad_size in (True, False, 1.5, None, "1", 0, -1):
            with self.subTest(size=bad_size):
                with self.assertRaisesRegex(ValueError, "invalid blob descriptor"):
                    self.client.read_blob(valid_digest, bad_size)
        for bad_digest in (None, 123, b"sha256:" + b"1" * 64, ["sha256:" + "1" * 64]):
            with self.subTest(expected_digest=bad_digest):
                with self.assertRaisesRegex(ValueError, "invalid blob descriptor"):
                    self.client.read_blob(bad_digest, 1)

        for bad_ref in (None, 123, b"1.2.3", ["1.2.3"]):
            with self.subTest(ref=bad_ref):
                with self.assertRaisesRegex(ValueError, "unsafe manifest reference"):
                    self.client.read_manifest(bad_ref)

        for bad_id in (None, 123, b"demo"):
            with self.subTest(extension_id=bad_id):
                with self.assertRaisesRegex(ValueError, "unsafe extension registry path"):
                    oci.package_url(bad_id, valid_digest)
        for bad_digest in (None, 123, b"sha256:" + b"1" * 64):
            with self.subTest(manifest_digest=bad_digest):
                with self.assertRaisesRegex(ValueError, "invalid OCI manifest digest"):
                    oci.package_url("demo", bad_digest)

    def test_existing_and_verify_package_reject_json_bool_for_integer_size(self):
        archive = b"x"
        obj, _ = self.server.preload(archive)
        bool_obj = copy.deepcopy(obj)
        bool_obj["layers"][0]["size"] = True
        bool_bytes = oci.manifest_bytes(bool_obj)
        bool_ref = oci.digest(bool_bytes)
        self.server.manifests["1.2.3"] = bool_bytes
        self.server.manifests[bool_ref] = bool_bytes

        with self.assertRaisesRegex(ValueError, "conflicts"):
            self.client.existing(obj, "1.2.3")

        package = {
            "url": oci.package_url("demo", bool_ref),
            "sha256": oci.digest(archive)[7:],
            "size": 1,
        }
        anon = self.server.client(None, None)
        with self.assertRaisesRegex(ValueError, "does not match"):
            oci.verify_package(anon, "demo", "1.2.3", package)


if __name__ == "__main__":
    unittest.main()
