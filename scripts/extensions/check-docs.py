#!/usr/bin/env python3
"""Check repository Markdown links and heading anchors without network access.

  python3 -I scripts/check-docs.py
"""
import html
import pathlib
import re
import subprocess
import sys
import urllib.parse

ROOT = pathlib.Path(__file__).resolve().parent.parent.parent
INLINE = re.compile(r'!?\[[^\]\n]*\]\(\s*(<[^>\n]*>|[^\s)]+)(?:\s+[^)]*)?\)')
DEFINITION = re.compile(r'^ {0,3}\[([^\]\n]+)\]:\s*(<[^>\n]*>|\S+)', re.MULTILINE)
REFERENCE = re.compile(r'!?\[([^\]\n]+)\]\[([^\]\n]*)\]')
CONTROL_CHARACTERS = re.compile(r'[\x00-\x1f\x7f]')


def prose(text):
    """Exclude fenced code while keeping line numbers stable."""
    lines, fence = [], None
    for line in text.splitlines(keepends=True):
        match = re.match(r'^ {0,3}(`{3,}|~{3,})', line)
        if fence is None and match:
            fence = match[1]
        elif fence is not None:
            if re.match(r'^ {0,3}' + re.escape(fence[0]) + '{' + str(len(fence)) + r',}\s*$', line):
                fence = None
        else:
            lines.append(line)
            continue
        lines.append('\n' if line.endswith('\n') else '')
    return ''.join(lines)


def anchors(text):
    found, counts = set(), {}
    for title in re.findall(r'^ {0,3}#{1,6}\s+(.+?)\s*#*\s*$', prose(text), re.MULTILINE):
        title = html.unescape(re.sub(r'<[^>]+>', '', title)).lower()
        slug = re.sub(r'[^\w\- ]', '', title).replace(' ', '-')
        count = counts.get(slug, 0)
        counts[slug] = count + 1
        found.add(slug if count == 0 else '%s-%s' % (slug, count))
    found.update(re.findall(r'\b(?:id|name)=["\']([^"\']+)["\']', prose(text)))
    return found


def check(root, paths):
    root = root.resolve()
    errors, total = [], 0
    anchors_cache = {}
    for source in paths:
        source = root / source
        try:
            source_text = source.read_text(encoding='utf-8')
        except (OSError, UnicodeDecodeError) as exc:
            errors.append('%s: cannot read Markdown source: %s' % (source.relative_to(root), exc))
            continue
        text = re.sub(r'(`+)(.*?)\1', lambda m: re.sub(r'[^\n]', ' ', m[0]),
                      prose(source_text), flags=re.DOTALL)
        definitions = {m[1].strip().lower(): m[2] for m in DEFINITION.finditer(text)}
        targets = [(m.start(), m[1]) for m in INLINE.finditer(text)]
        targets.extend((m.start(), m[2]) for m in DEFINITION.finditer(text))
        for match in REFERENCE.finditer(text):
            label = (match[2] or match[1]).strip().lower()
            if label not in definitions:
                errors.append('%s:%s: undefined reference [%s]' %
                              (source.relative_to(root), text.count('\n', 0, match.start()) + 1, label))
        for offset, target in targets:
            target = html.unescape(target.strip('<>'))
            location = '%s:%s' % (source.relative_to(root), text.count('\n', 0, offset) + 1)
            try:
                url = urllib.parse.urlsplit(target)
                # Accessing .port validates the host/port and raises ValueError for
                # malformed IPv6 literals or non-numeric/out-of-range ports.
                _ = url.port
            except ValueError as exc:
                errors.append('%s: invalid link URL: %s (%s)' % (location, target, exc))
                continue
            if url.scheme or url.netloc:
                continue
            total += 1
            path = urllib.parse.unquote(url.path)
            if CONTROL_CHARACTERS.search(target) or CONTROL_CHARACTERS.search(path):
                errors.append('%s: link target contains a control character: %s' % (location, target))
                continue
            if path:
                dest = (root / path.lstrip('/')) if path.startswith('/') else source.parent / path
            else:
                dest = source
            dest = dest.resolve()
            if not dest.is_relative_to(root):
                errors.append('%s: link leaves repository: %s' % (location, target))
            elif not dest.exists():
                errors.append('%s: missing target: %s' % (location, target))
            elif url.fragment and dest.suffix.lower() == '.md':
                if not dest.is_file():
                    errors.append('%s: target is not a regular Markdown file: %s' % (location, target))
                    continue
                if dest in anchors_cache:
                    headings = anchors_cache[dest]
                else:
                    try:
                        headings = anchors(dest.read_text(encoding='utf-8'))
                    except (OSError, UnicodeDecodeError) as exc:
                        errors.append('%s: cannot read Markdown target: %s (%s)' %
                                      (location, target, exc))
                        anchors_cache[dest] = None
                        continue
                    anchors_cache[dest] = headings
                if headings is not None and urllib.parse.unquote(url.fragment) not in headings:
                    errors.append('%s: missing heading: %s' % (location, target))
    return errors, total


def main():
    try:
        files = subprocess.check_output(
            ['git', '-C', str(ROOT), 'ls-files', '-z', '--cached', '--others', '--exclude-standard'],
            timeout=60,
        )
    except (OSError, subprocess.SubprocessError) as exc:
        print('docs: cannot list Markdown files through git: %s' % exc, file=sys.stderr)
        return 1
    paths = sorted({path for path in files.decode().split('\0') if path.endswith('.md')})
    errors, total = check(ROOT, paths)
    for error in errors:
        print(error, file=sys.stderr)
    print('docs: %s (%s Markdown files, %s local links)' % ('failed' if errors else 'ok', len(paths), total))
    return bool(errors)


if __name__ == '__main__':
    sys.exit(main())
