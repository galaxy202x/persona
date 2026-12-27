#!/usr/bin/env python3
"""Read exact cumulative GHCR downloads from public GitHub package detail pages.

The documented Packages REST API does not expose download counts. Never use a
rounded list-page value, a release asset count, or zero on an HTTP/parser failure.
"""
import concurrent.futures
import datetime
import email.utils
import html.parser
import math
import re
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request

MAX_PAGE_BYTES = 4 * 1024 * 1024
MAX_ATTEMPTS = 6
MAX_WORKERS = 2
MIN_REQUEST_INTERVAL = 0.45
MAX_RETRY_AFTER = 120.0
MAX_REDIRECTS = 5
TRUSTED_REDIRECT_HOST = "github.com"
UNAVAILABLE_PREFIX = "GitHub package downloads unavailable for "


class NotPublic(ValueError):
    """Only an HTTP 404 on the anonymous package page; no other failure means the package is private."""


def _transport_error_class(error):
    if isinstance(error, urllib.error.URLError) and isinstance(error.reason, BaseException):
        return f"{type(error).__name__}/{type(error.reason).__name__}"
    return type(error).__name__


def _failure_reason(extension_id, error):
    message = str(error) or type(error).__name__
    prefix = UNAVAILABLE_PREFIX + extension_id
    if message.startswith(prefix):
        tail = message[len(prefix):]
        if not tail or tail[0] in (" ", ":"):
            rest = tail.strip()
            if rest.startswith("(") and rest.endswith(")"):
                rest = rest[1:-1].strip()
            elif rest.startswith(":"):
                rest = rest[1:].strip()
            if rest:
                return rest
    return message


class DownloadParser(html.parser.HTMLParser):
    def __init__(self):
        super().__init__(convert_charrefs=True)
        self.span = None
        self.after_label = False
        self.values = []

    def handle_starttag(self, tag, attrs):
        if tag == "span":
            self.span = []
        elif tag == "h3" and self.after_label:
            title = dict(attrs).get("title", "")
            # A bare attribute such as `<h3 title>` parses with value None; guard the type
            # before passing it to re.fullmatch, which would otherwise raise TypeError.
            if not isinstance(title, str) or not re.fullmatch(
                r"[0-9]+|[0-9]{1,3}(?:,[0-9]{3})+", title
            ):
                raise ValueError("GitHub total downloads is not an exact integer")
            self.values.append(int(title.replace(",", "")))
            self.after_label = False

    def handle_data(self, data):
        if self.span is not None:
            self.span.append(data)

    def handle_endtag(self, tag):
        if tag == "span" and self.span is not None:
            if "".join(self.span).strip() == "Total downloads":
                self.after_label = True
            self.span = None


def parse_downloads(text):
    parser = DownloadParser()
    parser.feed(text)
    parser.close()
    if len(parser.values) != 1:
        raise ValueError("GitHub package page must have exactly one Total downloads counter")
    return parser.values[0]


def package_url(extension_id):
    if (
        not isinstance(extension_id, str)
        or len(extension_id) > 32
        or not re.fullmatch(r"[a-z0-9]+(?:-[a-z0-9]+)*", extension_id)
    ):
        raise ValueError("unsafe extension id for downloads")
    return "https://github.com/nwverse/persona-extensions/pkgs/container/" + urllib.parse.quote(
        "persona-extensions/" + extension_id, safe="")


def parse_retry_after(value, now=None):
    if not isinstance(value, str) or not value:
        return None
    text = value.strip()
    if not text:
        return None
    try:
        seconds = float(text)
    except ValueError:
        try:
            dt = email.utils.parsedate_to_datetime(text)
        except (TypeError, ValueError, IndexError):
            return None
        if dt.tzinfo is None:
            dt = dt.replace(tzinfo=datetime.timezone.utc)
        ref = now if now is not None else datetime.datetime.now(datetime.timezone.utc)
        seconds = (dt - ref).total_seconds()
    # Reject NaN and +/-infinity: infinity would otherwise be clamped to the 120s cap and
    # cause a long, unbounded-looking sleep instead of falling back to the default backoff.
    if not math.isfinite(seconds):
        return None
    return min(MAX_RETRY_AFTER, max(1.0, seconds))


def retry_delay(error, attempt):
    if isinstance(error, urllib.error.HTTPError) and error.code == 429:
        header = error.headers.get("Retry-After") if error.headers else None
        parsed = parse_retry_after(header)
        if parsed is not None:
            return parsed
        return min(60.0, 15.0 * (2 ** attempt))
    return min(30.0, float(2 ** attempt))


class Pacer:
    """Coordinate request cadence and 429 cooldown across download worker threads."""

    def __init__(self, min_interval=MIN_REQUEST_INTERVAL, clock=time.monotonic, sleeper=time.sleep):
        self.min_interval = min_interval
        self.clock = clock
        self.sleeper = sleeper
        self.lock = threading.Lock()
        self.next_at = 0.0

    def wait(self):
        with self.lock:
            now = self.clock()
            target = max(now, self.next_at)
            delay = target - now
            self.next_at = target + self.min_interval
        if delay > 0:
            self.sleeper(delay)

    def backoff(self, delay):
        if delay <= 0:
            return
        with self.lock:
            deadline = self.clock() + delay
            if deadline > self.next_at:
                self.next_at = deadline


def _redirect_target_allowed(target):
    """Fail closed unless a redirect lands on the exact trusted HTTPS GitHub origin."""
    try:
        parsed = urllib.parse.urlsplit(target)
        decoded = urllib.parse.unquote(target)
        port = parsed.port
    except ValueError:
        return False
    if any(ord(char) < 0x20 or ord(char) == 0x7F for char in decoded):
        return False
    if parsed.scheme != "https":
        return False
    if parsed.username is not None or parsed.password is not None:
        return False
    if parsed.hostname != TRUSTED_REDIRECT_HOST:
        return False
    return port is None or port == 443


class RestrictedRedirectHandler(urllib.request.HTTPRedirectHandler):
    """Validate every redirect before urllib issues the next request (SSRF guard)."""

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        target = urllib.parse.urljoin(req.full_url, newurl)
        hops = getattr(req, "_downloads_redirect_hops", 0)
        if hops >= MAX_REDIRECTS:
            if fp is not None:
                fp.close()
            raise ValueError("GitHub package downloads redirect chain exceeds 5 hops")
        if not _redirect_target_allowed(target):
            if fp is not None:
                fp.close()
            raise ValueError("GitHub package downloads redirect target is not trusted")
        request = super().redirect_request(req, fp, code, msg, headers, target)
        request._downloads_redirect_hops = hops + 1
        return request


# Replace the default redirect handler in the global opener used by urllib.request.urlopen.
# The instance (not the class) makes build_opener skip the default HTTPRedirectHandler.
urllib.request.install_opener(
    urllib.request.build_opener(RestrictedRedirectHandler())
)


def _check_content_length(headers):
    """Reject missing-or-malformed declared lengths and anything past the page cap."""
    if headers is None:
        return
    declared_values = [
        value for key, value in headers.items() if key.lower() == "content-length"
    ]
    if len(declared_values) > 1:
        raise ValueError("GitHub package statistics response has an invalid Content-Length")
    if not declared_values:
        return
    declared = declared_values[0]
    if not isinstance(declared, str) or not re.fullmatch(r"[0-9]+", declared):
        raise ValueError("GitHub package statistics response has an invalid Content-Length")
    if int(declared) > MAX_PAGE_BYTES:
        raise ValueError("GitHub package statistics page exceeds size limit")


def read_downloads(extension_id, pacer=None, sleeper=time.sleep):
    url = package_url(extension_id)
    request = urllib.request.Request(url, headers={"User-Agent": "Persona-Extensions-Catalog/1.0"})
    for attempt in range(MAX_ATTEMPTS):
        if pacer is not None:
            pacer.wait()
        try:
            with urllib.request.urlopen(request, timeout=45) as response:
                final = urllib.parse.urlsplit(response.url)
                if response.status != 200 or final.scheme != "https" or final.netloc != "github.com":
                    raise ValueError("GitHub package statistics response identity mismatch")
                _check_content_length(getattr(response, "headers", None))
                data = response.read(MAX_PAGE_BYTES + 1)
                if len(data) > MAX_PAGE_BYTES:
                    raise ValueError("GitHub package statistics page exceeds size limit")
                try:
                    text = data.decode("utf-8")
                except UnicodeDecodeError:
                    raise ValueError(
                        "GitHub package statistics page is not valid UTF-8"
                    ) from None
                return parse_downloads(text)
        except urllib.error.HTTPError as error:
            try:
                if error.code == 404:
                    raise NotPublic(
                        f"{UNAVAILABLE_PREFIX}{extension_id} "
                        "(HTTP 404: package may be private or not yet public)"
                    ) from None
                if error.code not in (429, 500, 502, 503, 504) or attempt == MAX_ATTEMPTS - 1:
                    detail = f"HTTP {error.code}"
                    if error.code in (429, 500, 502, 503, 504) and attempt > 0:
                        detail = f"{detail} after {attempt + 1} attempts"
                    raise ValueError(f"{UNAVAILABLE_PREFIX}{extension_id} ({detail})") from None
                delay = retry_delay(error, attempt)
                print(
                    f"downloads: retrying {extension_id} after HTTP {error.code} in {delay:.1f}s "
                    f"(attempt {attempt + 1}/{MAX_ATTEMPTS})",
                    file=sys.stderr,
                )
                if pacer is not None and error.code == 429:
                    pacer.backoff(delay)
                else:
                    sleeper(delay)
            finally:
                # Release the error body/connection on every path, including retry and raise.
                error.close()
        except (urllib.error.URLError, TimeoutError, OSError) as error:
            error_class = _transport_error_class(error)
            if attempt == MAX_ATTEMPTS - 1:
                detail = f"transport error ({error_class})"
                if attempt > 0:
                    detail = f"{detail} after {attempt + 1} attempts"
                raise ValueError(f"{UNAVAILABLE_PREFIX}{extension_id}: {detail}") from None
            delay = retry_delay(None, attempt)
            print(
                f"downloads: retrying {extension_id} after transport error ({error_class}) in {delay:.1f}s "
                f"(attempt {attempt + 1}/{MAX_ATTEMPTS})",
                file=sys.stderr,
            )
            sleeper(delay)
    raise ValueError(UNAVAILABLE_PREFIX + extension_id)


def snapshot(extension_ids, reader=read_downloads, first_release_ids=()):
    """Exact counters for every id, plus the first releases whose package page is not public yet.

    Only `first_release_ids`, which the signed catalog has never listed, may be `not_public`. The same
    404 for a listed extension, and any other failure for any extension, stops the whole snapshot.
    """
    ids = sorted(extension_ids)
    if len(set(ids)) != len(ids):
        raise ValueError("duplicate extension ids in downloads snapshot")
    allowed_not_public = set(first_release_ids)
    if reader is read_downloads:
        pacer = Pacer(min_interval=MIN_REQUEST_INTERVAL)
        worker = lambda ext_id: read_downloads(ext_id, pacer=pacer)
    else:
        worker = reader

    def count(extension_id):
        try:
            value = worker(extension_id)
        except NotPublic:
            if extension_id not in allowed_not_public:
                raise
            return NotPublic
        if type(value) is not int or value < 0:
            raise ValueError("downloads must be nonnegative integers")
        return value

    results = {}
    failures = []
    with concurrent.futures.ThreadPoolExecutor(max_workers=MAX_WORKERS) as pool:
        futures = {extension_id: pool.submit(count, extension_id) for extension_id in ids}
        for extension_id in ids:
            try:
                results[extension_id] = futures[extension_id].result()
            except ValueError as error:
                failures.append((extension_id, error))
    if len(failures) == 1:
        raise failures[0][1]
    if failures:
        summary = "; ".join(
            f"{extension_id} ({_failure_reason(extension_id, error)})"
            for extension_id, error in failures
        )
        raise ValueError(f"{UNAVAILABLE_PREFIX}{len(failures)} extensions: {summary}") from None
    not_public = [extension_id for extension_id in ids if results[extension_id] is NotPublic]
    counts = {extension_id: value for extension_id, value in results.items() if value is not NotPublic}
    timestamp = datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="seconds").replace("+00:00", "Z")
    return {"downloads_updated_at": timestamp, "downloads": counts, "not_public": not_public}


def apply(body, metadata):
    entries = body["extensions"]
    counts = metadata["downloads"]
    if set(counts) != {entry["manifest"]["id"] for entry in entries}:
        raise ValueError("downloads snapshot does not cover the complete catalog")
    if any(type(value) is not int or value < 0 for value in counts.values()):
        raise ValueError("downloads must be nonnegative integers")
    for entry in entries:
        entry["downloads"] = counts[entry["manifest"]["id"]]
    entries.sort(key=lambda entry: (-entry["downloads"], entry["manifest"]["id"]))
    body["downloads_updated_at"] = metadata["downloads_updated_at"]
    return body
