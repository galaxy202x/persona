#!/usr/bin/env python3
"""Exact public download counters, signed ranking, and immutable icon projections."""
import copy
import pathlib
import sys
import unittest
from unittest import mock

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import catalog
import downloads


class DownloadTests(unittest.TestCase):
    def test_exact_detail_counter_not_version_or_rounded_summary(self):
        text = '<span>Version downloads</span><h3 title="9">9</h3>'
        text += '<span class="muted"> Total downloads </span>\n<h3 title="12,345">12.3K</h3>'
        self.assertEqual(downloads.parse_downloads(text), 12345)
        self.assertEqual(downloads.parse_downloads('<span>Total downloads</span><h3 title="0">0</h3>'), 0)

    def test_missing_ambiguous_or_rounded_counter_fails(self):
        for text in ('<h3 title="9">9</h3>', '<span>Total downloads</span><h3 title="1.2K">1.2K</h3>',
                     '<span>Total downloads</span><h3 title="-1">-1</h3>',
                     '<span>Total downloads</span><h3 title="1">1</h3>' * 2):
            with self.subTest(text=text), self.assertRaises(ValueError):
                downloads.parse_downloads(text)

    def test_snapshot_covers_all_ids_and_stops_on_failures(self):
        result = downloads.snapshot(["beta", "alpha"], reader=lambda name: {"alpha": 13, "beta": 8}[name])
        self.assertEqual(result["downloads"], {"alpha": 13, "beta": 8})
        catalog.validate_downloads_timestamp(result["downloads_updated_at"])
        def fail(_):
            raise ValueError("synthetic unavailable")
        with self.assertRaisesRegex(ValueError, "unavailable"):
            downloads.snapshot(["alpha", "beta"], reader=fail)
        for invalid in (-1, True, 1.5):
            with self.assertRaises(ValueError):
                downloads.snapshot(["alpha"], reader=lambda _: invalid)

    def test_only_a_first_release_may_be_not_public(self):
        def reader(name):
            if name == "fresh":
                raise downloads.NotPublic("synthetic 404")
            return 5
        result = downloads.snapshot(["fresh", "demo"], reader=reader, first_release_ids={"fresh"})
        self.assertEqual(result["downloads"], {"demo": 5})
        self.assertEqual(result["not_public"], ["fresh"])
        # The same 404 for an extension that is not a first release stops the snapshot.
        with self.assertRaises(downloads.NotPublic):
            downloads.snapshot(["fresh", "demo"], reader=reader, first_release_ids={"demo"})

        def unavailable(_):
            raise ValueError("synthetic unavailable")
        # A first release is skipped only for the 404, never for another failure.
        with self.assertRaisesRegex(ValueError, "unavailable"):
            downloads.snapshot(["fresh"], reader=unavailable, first_release_ids={"fresh"})

    def test_only_http_404_means_not_public(self):
        import urllib.error
        for code in (401, 403, 404, 410, 429, 500, 503):
            with self.subTest(code=code), \
                    mock.patch.object(downloads.urllib.request, "urlopen", side_effect=lambda *_a, **_k: (
                        _ for _ in ()).throw(urllib.error.HTTPError("https://github.com/", code, "synthetic", None, None))), \
                    self.assertRaises(ValueError) as caught:
                downloads.read_downloads("demo", sleeper=lambda _: None)
            self.assertEqual(isinstance(caught.exception, downloads.NotPublic), code == 404)
            self.assertIn(f"HTTP {code}", str(caught.exception))

    def test_http_failure_never_becomes_zero(self):
        import urllib.error
        with mock.patch.object(downloads.urllib.request, "urlopen", side_effect=urllib.error.HTTPError(
                "https://github.com/", 404, "synthetic", None, None)):
            with self.assertRaisesRegex(ValueError, "unavailable"):
                downloads.read_downloads("demo")

    def test_read_downloads_reports_safe_root_causes_for_http_and_transport_errors(self):
        import email.message
        import io
        import urllib.error

        secret = "ghp_synthetic_secret_header_value"

        def make_http_error(code):
            hdrs = email.message.Message()
            hdrs["Set-Cookie"] = "session=" + secret
            hdrs["X-Debug-Secret"] = secret
            return urllib.error.HTTPError(
                "https://github.com/?token=" + secret,
                code,
                "reason " + secret,
                hdrs,
                io.BytesIO(secret.encode()),
            )

        # HTTP 404: immediate NotPublic with private/not-yet-public hint, no retries, no secret leak.
        sleeps = []
        err404 = make_http_error(404)
        try:
            with mock.patch.object(downloads.urllib.request, "urlopen", side_effect=[err404]) as opened:
                with self.assertRaises(downloads.NotPublic) as caught:
                    downloads.read_downloads("demo", sleeper=sleeps.append)
        finally:
            err404.close()
        self.assertEqual(opened.call_count, 1)
        self.assertEqual(sleeps, [])
        self.assertEqual(
            str(caught.exception),
            "GitHub package downloads unavailable for demo (HTTP 404: package may be private or not yet public)",
        )
        self.assertNotIn(secret, str(caught.exception))

        # Non-retryable HTTP status (e.g. 403): immediate ValueError with status code, no secret leak.
        sleeps.clear()
        err403 = make_http_error(403)
        try:
            with mock.patch.object(downloads.urllib.request, "urlopen", side_effect=[err403]) as opened:
                with self.assertRaises(ValueError) as caught:
                    downloads.read_downloads("demo", sleeper=sleeps.append)
        finally:
            err403.close()
        self.assertNotIsInstance(caught.exception, downloads.NotPublic)
        self.assertEqual(opened.call_count, 1)
        self.assertEqual(sleeps, [])
        self.assertEqual(str(caught.exception), "GitHub package downloads unavailable for demo (HTTP 403)")
        self.assertNotIn(secret, str(caught.exception))

        # Retryable 5xx exhausted: includes status code and attempt count, no secret leak.
        for code in (429, 500, 503):
            with self.subTest(code=code):
                sleeps.clear()
                errs = [make_http_error(code) for _ in range(downloads.MAX_ATTEMPTS)]
                try:
                    with mock.patch.object(downloads.urllib.request, "urlopen", side_effect=errs) as opened:
                        with self.assertRaises(ValueError) as caught:
                            downloads.read_downloads("demo", sleeper=sleeps.append)
                finally:
                    for err in errs:
                        err.close()
                self.assertNotIsInstance(caught.exception, downloads.NotPublic)
                self.assertEqual(opened.call_count, downloads.MAX_ATTEMPTS)
                self.assertEqual(len(sleeps), downloads.MAX_ATTEMPTS - 1)
                self.assertEqual(
                    str(caught.exception),
                    f"GitHub package downloads unavailable for demo (HTTP {code} after {downloads.MAX_ATTEMPTS} attempts)",
                )
                self.assertNotIn(secret, str(caught.exception))

        # Transport errors exhausted: includes only safe exception class names, never arbitrary messages.
        transport_cases = (
            (lambda: TimeoutError("timed out " + secret), "TimeoutError"),
            (lambda: ConnectionResetError("reset " + secret), "ConnectionResetError"),
            (lambda: urllib.error.URLError(TimeoutError("nested " + secret)), "URLError/TimeoutError"),
            (lambda: urllib.error.URLError("opaque " + secret), "URLError"),
        )
        for factory, expected_class in transport_cases:
            with self.subTest(expected_class=expected_class):
                sleeps.clear()
                with mock.patch.object(
                    downloads.urllib.request,
                    "urlopen",
                    side_effect=[factory() for _ in range(downloads.MAX_ATTEMPTS)],
                ) as opened:
                    with self.assertRaises(ValueError) as caught:
                        downloads.read_downloads("demo", sleeper=sleeps.append)
                self.assertNotIsInstance(caught.exception, downloads.NotPublic)
                self.assertEqual(opened.call_count, downloads.MAX_ATTEMPTS)
                self.assertEqual(len(sleeps), downloads.MAX_ATTEMPTS - 1)
                self.assertEqual(
                    str(caught.exception),
                    f"GitHub package downloads unavailable for demo: "
                    f"transport error ({expected_class}) after {downloads.MAX_ATTEMPTS} attempts",
                )
                self.assertNotIn(secret, str(caught.exception))

    def test_snapshot_aggregates_multiple_failures_in_sorted_id_order_without_short_circuiting(self):
        import urllib.error

        seen = []

        def fake_urlopen(request, timeout=45):
            ext_id = request.full_url.rsplit("%2F", 1)[-1]
            seen.append(ext_id)
            if ext_id in ("feishu-doc-comments", "recording"):
                raise urllib.error.HTTPError(request.full_url, 404, "Not Found", None, None)
            if ext_id == "healthy":
                class FakeResponse:
                    status = 200
                    url = request.full_url

                    def __enter__(self):
                        return self

                    def __exit__(self, *args):
                        return False

                    def read(self, _limit):
                        return b'<span>Total downloads</span><h3 title="19">19</h3>'

                return FakeResponse()
            raise AssertionError("unexpected extension id: " + ext_id)

        with mock.patch.object(downloads.urllib.request, "urlopen", side_effect=fake_urlopen):
            with self.assertRaises(ValueError) as caught:
                downloads.snapshot(
                    ["recording", "healthy", "feishu-doc-comments"],
                    reader=lambda ext_id: downloads.read_downloads(ext_id, sleeper=lambda _: None),
                )
        self.assertEqual(sorted(seen), ["feishu-doc-comments", "healthy", "recording"])
        self.assertNotIsInstance(caught.exception, downloads.NotPublic)
        self.assertEqual(
            str(caught.exception),
            "GitHub package downloads unavailable for 2 extensions: "
            "feishu-doc-comments (HTTP 404: package may be private or not yet public); "
            "recording (HTTP 404: package may be private or not yet public)",
        )

    def test_snapshot_single_failure_preserves_original_error_and_multi_failure_skips_allowed_first_release(self):
        import urllib.error

        # Single listed failure alongside an allowed first-release 404 re-raises the single error verbatim.
        def single_fail_reader(ext_id):
            if ext_id == "fresh":
                raise downloads.NotPublic(
                    "GitHub package downloads unavailable for fresh "
                    "(HTTP 404: package may be private or not yet public)"
                )
            if ext_id == "listed-bad":
                raise downloads.NotPublic(
                    "GitHub package downloads unavailable for listed-bad "
                    "(HTTP 404: package may be private or not yet public)"
                )
            return 12

        with self.assertRaises(downloads.NotPublic) as single_caught:
            downloads.snapshot(
                ["listed-bad", "fresh", "ok"],
                reader=single_fail_reader,
                first_release_ids={"fresh"},
            )
        self.assertEqual(
            str(single_caught.exception),
            "GitHub package downloads unavailable for listed-bad "
            "(HTTP 404: package may be private or not yet public)",
        )

        # Multiple failures of mixed types: sorted by extension_id, excluding healthy and allowed first releases.
        def mixed_urlopen(request, timeout=45):
            ext_id = request.full_url.rsplit("%2F", 1)[-1]
            if ext_id in ("alpha", "fresh"):
                raise urllib.error.HTTPError(request.full_url, 404, "Not Found", None, None)
            if ext_id == "beta":
                raise urllib.error.HTTPError(request.full_url, 429, "Too Many Requests", None, None)
            if ext_id == "gamma":
                raise TimeoutError("timed out")
            class FakeResponse:
                status = 200
                url = request.full_url

                def __enter__(self):
                    return self

                def __exit__(self, *args):
                    return False

                def read(self, _limit):
                    return b'<span>Total downloads</span><h3 title="7">7</h3>'

            return FakeResponse()

        with mock.patch.object(downloads.urllib.request, "urlopen", side_effect=mixed_urlopen):
            with self.assertRaises(ValueError) as multi_caught:
                downloads.snapshot(
                    ["gamma", "ok", "fresh", "beta", "alpha"],
                    reader=lambda ext_id: downloads.read_downloads(ext_id, sleeper=lambda _: None),
                    first_release_ids={"fresh"},
                )
        self.assertEqual(
            str(multi_caught.exception),
            f"GitHub package downloads unavailable for 3 extensions: "
            f"alpha (HTTP 404: package may be private or not yet public); "
            f"beta (HTTP 429 after {downloads.MAX_ATTEMPTS} attempts); "
            f"gamma (transport error (TimeoutError) after {downloads.MAX_ATTEMPTS} attempts)",
        )

    def test_package_url_uses_canonical_path_and_rejects_unsafe_ids(self):
        self.assertEqual(
            downloads.package_url("agent-bypass-allow"),
            "https://github.com/nwverse/persona-extensions/pkgs/container/persona-extensions%2Fagent-bypass-allow",
        )
        for bad in ("../other", "UPPER", "has space", "a_b"):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                downloads.package_url(bad)

    def test_parse_retry_after_and_pacer_backoff(self):
        now = downloads.datetime.datetime(2026, 11, 24, 10, 0, 0, tzinfo=downloads.datetime.timezone.utc)
        self.assertEqual(downloads.parse_retry_after("7", now=now), 7.0)
        self.assertEqual(downloads.parse_retry_after("0.2", now=now), 1.0)
        self.assertEqual(downloads.parse_retry_after("999", now=now), downloads.MAX_RETRY_AFTER)
        self.assertEqual(downloads.parse_retry_after("Tue, 24 Nov 2026 10:00:12 GMT", now=now), 12.0)
        self.assertIsNone(downloads.parse_retry_after("not-a-delay", now=now))

        clock_now = [100.0]
        slept = []

        def fake_clock():
            return clock_now[0]

        def fake_sleep(delay):
            slept.append(delay)
            clock_now[0] += delay

        pacer = downloads.Pacer(min_interval=0.5, clock=fake_clock, sleeper=fake_sleep)
        pacer.wait()
        self.assertEqual(slept, [])
        pacer.backoff(10.0)
        pacer.wait()
        self.assertEqual(slept, [10.0])

    def test_429_honors_retry_after_and_fails_closed_after_max_attempts(self):
        import email.message
        import io
        import urllib.error

        def make_429(retry_after=None):
            hdrs = email.message.Message()
            if retry_after is not None:
                hdrs["Retry-After"] = retry_after
            return urllib.error.HTTPError("https://github.com/", 429, "Too Many Requests", hdrs, io.BytesIO(b""))

        class FakeResponse:
            status = 200
            url = "https://github.com/nwverse/persona-extensions/pkgs/container/persona-extensions%2Fdemo"

            def __enter__(self):
                return self

            def __exit__(self, *args):
                return False

            def read(self, _limit):
                return b'<span>Total downloads</span><h3 title="42">42</h3>'

        slept = []
        pacer = downloads.Pacer(min_interval=0.0, clock=lambda: 100.0, sleeper=slept.append)
        err1 = make_429("17")
        try:
            with mock.patch.object(downloads.urllib.request, "urlopen", side_effect=[err1, FakeResponse()]):
                count = downloads.read_downloads("demo", pacer=pacer, sleeper=slept.append)
        finally:
            err1.close()
        self.assertEqual(count, 42)
        self.assertGreaterEqual(pacer.next_at, 117.0)

        direct_sleeps = []
        errs = [make_429("3") for _ in range(downloads.MAX_ATTEMPTS)]
        try:
            with mock.patch.object(downloads.urllib.request, "urlopen", side_effect=errs):
                with self.assertRaisesRegex(ValueError, "unavailable"):
                    downloads.read_downloads("demo", sleeper=direct_sleeps.append)
        finally:
            for err in errs:
                err.close()
        self.assertEqual(len(direct_sleeps), downloads.MAX_ATTEMPTS - 1)
        self.assertTrue(all(d == 3.0 for d in direct_sleeps))

    def _github_response(self, body, headers=None):
        class FakeResponse:
            status = 200
            url = downloads.package_url("demo")

            def __init__(self):
                self.headers = headers
                self.body = body
                self.read_calls = 0
                self.closed = False

            def __enter__(self):
                return self

            def __exit__(self, *_args):
                self.closed = True
                return False

            def read(self, _limit):
                self.read_calls += 1
                return self.body

        return FakeResponse()

    def test_redirect_guard_blocks_untrusted_targets_before_next_request(self):
        import email.message
        import urllib.request

        handler = downloads.RestrictedRedirectHandler()
        base = downloads.package_url("demo")
        blocked_locations = (
            "https://example.invalid/other",
            "https://github.com.evil.example.invalid/",
            "http://github.com/nwverse/persona-extensions",
            "https://github.com:8443/nwverse/persona-extensions",
            "https://user:secret@github.com/nwverse/persona-extensions",
            "https://github.com@evil.example.invalid/",
            "https://@github.com/nwverse/persona-extensions",
            "https://github.com/\x00control",
            "https://github.com/%00control",
            "https://github.com/%0d%0aSet-Cookie:%20synthetic=1",
            "ftp://github.com/nwverse/persona-extensions",
        )
        for location in blocked_locations:
            with self.subTest(location=location):
                req = urllib.request.Request(base)
                response_fp = mock.Mock()
                with self.assertRaises(ValueError):
                    handler.redirect_request(
                        req, response_fp, 302, "Found", email.message.Message(), location
                    )
                # The next request must never be issued; the current response is closed.
                response_fp.close.assert_called_once_with()

    def test_redirect_guard_allows_same_origin_https_and_counts_hops(self):
        import email.message
        import urllib.parse
        import urllib.request

        handler = downloads.RestrictedRedirectHandler()
        base = downloads.package_url("demo")
        allowed_locations = (
            "/nwverse/persona-extensions/pkgs/container/persona-extensions%2Fdemo",
            "https://github.com/nwverse/persona-extensions/pkgs/container/persona-extensions%2Fdemo",
            "https://github.com:443/nwverse/persona-extensions/pkgs/container/persona-extensions%2Fdemo",
        )
        for location in allowed_locations:
            with self.subTest(location=location):
                req = urllib.request.Request(base)
                next_request = handler.redirect_request(
                    req, None, 302, "Found", email.message.Message(), location
                )
                target = urllib.parse.urlsplit(next_request.full_url)
                self.assertEqual(target.scheme, "https")
                self.assertEqual(target.hostname, "github.com")
                self.assertEqual(next_request._downloads_redirect_hops, 1)

    def test_redirect_guard_allows_five_hops_and_blocks_the_sixth_before_request(self):
        import email.message
        import urllib.request

        handler = downloads.RestrictedRedirectHandler()
        request = urllib.request.Request("https://github.com/start")
        for hop in range(downloads.MAX_REDIRECTS):
            next_request = handler.redirect_request(
                request,
                None,
                302,
                "Found",
                email.message.Message(),
                f"https://github.com/redirect/step-{hop + 1}",
            )
            self.assertEqual(next_request._downloads_redirect_hops, hop + 1)
            request = next_request

        response_fp = mock.Mock()
        with self.assertRaisesRegex(ValueError, "5 hops"):
            handler.redirect_request(
                request,
                response_fp,
                302,
                "Found",
                email.message.Message(),
                "https://github.com/redirect/step-six",
            )
        response_fp.close.assert_called_once_with()

    def test_global_urlopen_opener_installs_restricted_handler_without_default_redirect(self):
        import urllib.request

        handlers = downloads.urllib.request._opener.handlers
        self.assertEqual(
            sum(isinstance(handler, downloads.RestrictedRedirectHandler) for handler in handlers),
            1,
        )
        self.assertFalse(
            any(type(handler) is urllib.request.HTTPRedirectHandler for handler in handlers)
        )

    def test_bare_h3_title_attribute_raises_value_error_not_type_error(self):
        with self.assertRaisesRegex(ValueError, "exact integer"):
            downloads.parse_downloads(
                '<span>Total downloads</span><h3 title>12</h3>'
            )
        with self.assertRaisesRegex(ValueError, "exact integer"):
            downloads.parse_downloads(
                '<span>Total downloads</span><h3 title="">12</h3>'
            )

    def test_parse_retry_after_rejects_infinite_nan_and_non_strings(self):
        for bad_value in (
            "inf",
            "-inf",
            "Infinity",
            "-Infinity",
            "nan",
            "NaN",
            None,
            123,
            7.0,
            True,
            b"7",
            ["7"],
        ):
            with self.subTest(value=bad_value):
                self.assertIsNone(downloads.parse_retry_after(bad_value))
        self.assertEqual(downloads.parse_retry_after("9"), 9.0)

    def test_package_url_rejects_non_string_and_overlong_ids(self):
        for bad_id in (None, 123, True, b"demo", ["demo"], ("demo",)):
            with self.subTest(extension_id=bad_id):
                with self.assertRaises(ValueError):
                    downloads.package_url(bad_id)
        with self.assertRaises(ValueError):
            downloads.package_url("a" * 33)
        boundary_id = "a" * 32
        self.assertIn(boundary_id, downloads.package_url(boundary_id))

    def test_non_utf8_page_raises_a_clear_value_error(self):
        response = self._github_response(b"\xff\xfe\x00\x00not-utf8-bytes")
        with mock.patch.object(
            downloads.urllib.request, "urlopen", return_value=response
        ):
            with self.assertRaisesRegex(ValueError, "valid UTF-8"):
                downloads.read_downloads("demo", sleeper=lambda _: None)
        self.assertTrue(response.closed)

    def test_content_length_is_validated_before_reading_body(self):
        import email.message

        success_body = b'<span>Total downloads</span><h3 title="3">3</h3>'

        def headers_with(values):
            headers = email.message.Message()
            for value in values:
                headers.add_header("Content-Length", value)
            return headers

        for declared in ("not-an-integer", "-1", "1.5", "+3"):
            response = self._github_response(success_body, headers_with([declared]))
            with mock.patch.object(
                downloads.urllib.request, "urlopen", return_value=response
            ):
                with self.assertRaisesRegex(ValueError, "Content-Length"):
                    downloads.read_downloads("demo", sleeper=lambda _: None)
            self.assertEqual(response.read_calls, 0)

        oversized = self._github_response(
            success_body,
            headers_with([str(downloads.MAX_PAGE_BYTES + 1)]),
        )
        with mock.patch.object(
            downloads.urllib.request, "urlopen", return_value=oversized
        ):
            with self.assertRaisesRegex(ValueError, "size limit"):
                downloads.read_downloads("demo", sleeper=lambda _: None)
        self.assertEqual(oversized.read_calls, 0)

        duplicated = self._github_response(
            success_body, headers_with(["3", "3"])
        )
        with mock.patch.object(
            downloads.urllib.request, "urlopen", return_value=duplicated
        ):
            with self.assertRaisesRegex(ValueError, "Content-Length"):
                downloads.read_downloads("demo", sleeper=lambda _: None)

        valid = self._github_response(success_body, headers_with(["3"]))
        with mock.patch.object(
            downloads.urllib.request, "urlopen", return_value=valid
        ):
            self.assertEqual(
                downloads.read_downloads("demo", sleeper=lambda _: None), 3
            )
        self.assertEqual(valid.read_calls, 1)

    def test_http_error_body_is_closed_on_terminal_and_retry_paths(self):
        import email.message
        import io
        import urllib.error

        for code in (404, 403):
            error = urllib.error.HTTPError(
                downloads.package_url("demo"), code, "synthetic", None, io.BytesIO(b"")
            )
            with mock.patch.object(error, "close") as close_mock, \
                    mock.patch.object(
                        downloads.urllib.request, "urlopen", side_effect=[error]
                    ):
                with self.assertRaises(ValueError):
                    downloads.read_downloads("demo", sleeper=lambda _: None)
            close_mock.assert_called_once_with()

        retry_headers = email.message.Message()
        retry_headers["Retry-After"] = "0"
        retry_error = urllib.error.HTTPError(
            downloads.package_url("demo"),
            429,
            "Too Many Requests",
            retry_headers,
            io.BytesIO(b""),
        )
        success_body = b'<span>Total downloads</span><h3 title="42">42</h3>'
        success = self._github_response(success_body)
        with mock.patch.object(retry_error, "close") as close_mock, \
                mock.patch.object(
                    downloads.urllib.request,
                    "urlopen",
                    side_effect=[retry_error, success],
                ):
            count = downloads.read_downloads("demo", sleeper=lambda _: None)
        self.assertEqual(count, 42)
        close_mock.assert_called_once_with()

        exhausted = [
            urllib.error.HTTPError(
                downloads.package_url("demo"), 500, "synthetic", None, io.BytesIO(b"")
            )
            for _ in range(downloads.MAX_ATTEMPTS)
        ]
        with mock.patch.object(urllib.error.HTTPError, "close") as close_mock, \
                mock.patch.object(
                    downloads.urllib.request, "urlopen", side_effect=exhausted
                ):
            with self.assertRaises(ValueError):
                downloads.read_downloads("demo", sleeper=lambda _: None)
        self.assertEqual(close_mock.call_count, downloads.MAX_ATTEMPTS)

    def test_sorting_is_numeric_descending_with_deterministic_ties(self):
        body = {"extensions": [{"manifest": {"id": name}} for name in ["a", "c", "b"]]}
        downloads.apply(body, {"downloads_updated_at": "2026-01-02T03:04:05Z", "downloads": {"a": 9, "b": 100, "c": 100}})
        self.assertEqual([entry["manifest"]["id"] for entry in body["extensions"]], ["b", "c", "a"])
        with self.assertRaisesRegex(ValueError, "complete"):
            downloads.apply(body, {"downloads_updated_at": "2026-01-02T03:04:05Z", "downloads": {"a": 1}})

    def test_icon_source_field_is_not_a_runtime_unknown_field(self):
        source = {"id": "demo", "icon": "assets/icon.png", "tags": ["test"]}
        entry = catalog.source_entry(source)
        self.assertNotIn("icon", entry["manifest"])
        self.assertEqual(entry["icon"], "assets/icon.png")
        self.assertEqual(catalog.entry_inventory(entry)["icon"], "assets/icon.png")
        self.assertEqual(source["icon"], "assets/icon.png")
        self.assertEqual(catalog.icon_url("demo", entry["icon"], "1" * 40),
                         "https://raw.githubusercontent.com/nwverse/persona/" + "1" * 40 + "/extensions/demo/assets/icon.png")
        for path in ("../icon.png", "assets/../icon.png", "/icon.svg", "assets/icon.ico", "assets/a\\b.png"):
            with self.assertRaises(ValueError):
                catalog.source_entry(dict(source, icon=path))
        with self.assertRaises(ValueError):
            catalog.icon_url("demo", "assets/icon.png", "main")

    def test_rfc3339_rejects_invalid_and_naive_timestamps(self):
        valid_timestamps = [
            "2026-01-02T03:04:05Z",
            "2026-01-02T03:04:05+08:00",
            "2026-01-02T03:04:05-08:30",
            "2026-01-02T03:04:05+23:59",
            "2026-01-02T03:04:05.1+08:00",
        ]
        valid_timestamps.extend(f"2026-01-02T03:04:05.{fraction}Z" for fraction in
                                ("1", "12", "123", "1234", "12345", "123456", "1234567"))
        for timestamp in valid_timestamps:
            with self.subTest(timestamp=timestamp):
                catalog.validate_downloads_timestamp(timestamp)
        invalid_timestamps = (
            None,
            "2026-01-02",
            "2026-01-02T03:04:05",
            "2026-01-02T03:04:05.1",
            "2026-13-01T00:00:00Z",
            "2026-02-30T00:00:00Z",
            "2026-01-02T24:00:00Z",
            "2026-01-02T03:04:05.Z",
            "2026-01-02T03:04:05+24:00",
            "2026-01-02T03:04:05-24:00",
            "2026-01-02T03:04:05+00:60",
        )
        for timestamp in invalid_timestamps:
            with self.subTest(timestamp=timestamp), self.assertRaises(ValueError):
                catalog.validate_downloads_timestamp(timestamp)


from test_support import CatalogFixture


class PayloadTests(CatalogFixture, unittest.TestCase):
    def test_legacy_payload_remains_valid_without_metadata(self):
        catalog.verified(self.catalog_path)

    def test_signed_metadata_validated_and_tampering_fails(self):
        self.entry.update(icon="assets/icon.png", icon_url=catalog.icon_url("demo", "assets/icon.png", "1" * 40), downloads=123)
        self.body["downloads_updated_at"] = "2026-01-02T03:04:05Z"
        self.write_signed(self.body)
        self.assertEqual(catalog.verified(self.catalog_path)[1]["extensions"][0]["downloads"], 123)
        wrapper = catalog.loads(self.catalog_path.read_bytes())
        wrapper["payload"] = wrapper["payload"].replace('"downloads": 123', '"downloads": 999')
        self.catalog_path.write_bytes(catalog.encode(wrapper))
        with self.assertRaises(ValueError):
            catalog.verified(self.catalog_path)

    def test_ranked_payload_requires_integer_downloads_and_immutable_icon(self):
        self.body["downloads_updated_at"] = "2026-01-02T03:04:05Z"
        for value in (None, True, -1, 1.5):
            self.entry["downloads"] = value
            with self.assertRaisesRegex(ValueError, "downloads"):
                catalog.validate_payload(self.body)
        self.entry["downloads"] = 123
        self.entry["icon"] = "assets/icon.svg"
        for url in ("https://example.com/icon.svg", "http://example.com/icon.svg",
                    "https://raw.githubusercontent.com/nwverse/persona-extensions/main/extensions/demo/assets/icon.svg"):
            self.entry["icon_url"] = url
            with self.assertRaises(ValueError):
                catalog.validate_payload(self.body)

    def test_ranked_continuity_compares_inventory_in_id_order(self):
        import index
        low = copy.deepcopy(self.entry)
        low["manifest"]["id"] = "alpha"
        low["downloads"] = 1
        self.entry["downloads"] = 100
        self.body["extensions"] = [self.entry, low]
        inventory = [catalog.entry_inventory(low), catalog.entry_inventory(self.entry)]
        predecessor = catalog.encode(self.body)
        generation = {"source_commit": "1" * 40, "source_inventory_hash": catalog.inventory_hash(inventory),
                      "base_catalog_hash": catalog.payload_hash(predecessor), "mode": "versions"}
        with mock.patch.object(index, "git"), mock.patch.object(index, "tree_inventory", return_value=inventory), \
                mock.patch.object(index, "tree_catalog", return_value=(predecessor, [])):
            index.check_source(generation, "2" * 40, self.body)

    def test_ranked_payload_rejects_wrong_order(self):
        low = copy.deepcopy(self.entry)
        low["manifest"]["id"] = "alpha"
        low["downloads"] = 1
        self.entry["downloads"] = 100
        self.body.update(downloads_updated_at="2026-01-02T03:04:05Z", extensions=[low, self.entry])
        with self.assertRaisesRegex(ValueError, "sorted"):
            catalog.validate_payload(self.body)
        self.body["extensions"].reverse()
        catalog.validate_payload(self.body)


if __name__ == "__main__":
    unittest.main()
