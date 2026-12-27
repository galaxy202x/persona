#!/usr/bin/env python3
"""Tests for scripts/hub_tools.py: the hub's install rules for an extension's mcp_tools (the id-derived prefix and the
hub's own tool families), the committed list of the hub's tool names, and scripts/manifest.py check refusing what a hub
would refuse. Run: python3 -I scripts/test-hub-tools.py."""
import importlib.util
import io
import json
import os
import pathlib
import shutil
import subprocess
import sys
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from unittest import mock

HERE = pathlib.Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import hub_tools  # noqa: E402

spec = importlib.util.spec_from_file_location('manifest', HERE / 'manifest.py')
manifest = importlib.util.module_from_spec(spec)
spec.loader.exec_module(manifest)


def tool(name):
    return {'id': name, 'description': 'A synthetic tool.', 'access': 'read', 'input_schema': {'type': 'object'}}


def with_tools(extension_id, *names):
    return {'id': extension_id, 'version': '0.1.0', 'contributes': {'mcp_tools': [tool(n) for n in names]}}


# The published persona 0.1.0's tools, which every current hub refused with HTTP 400.
PERSONA_010 = ('persona_get', 'persona_scan', 'persona_preview', 'persona_save', 'persona_proposals')
HUB = ['ask_user', 'kb_search', 'page', 'persona_settings', 'persona_tool_call', 'persona_tools_search',
       'personal_todo_list']


class RulesTests(unittest.TestCase):
    def test_family_and_prefix_are_the_hubs(self):
        # MCPToolFamily and MCPToolPrefix in nwverse/persona server/internal/extension/mcp_tools.go.
        for name, fam in (('kb_search', 'kb_'), ('ask_user_withdraw', 'ask_'), ('page', 'page_'),
                          ('persona_settings', 'persona_'), ('personacards_get', 'personacards_')):
            self.assertEqual(hub_tools.family(name), fam, name)
        for extension_id, want in (('example-notes', 'examplenotes_'), ('persona', 'persona_'),
                                   ('persona-cards', 'personacards_'), ('volc-video', 'volcvideo_')):
            self.assertEqual(hub_tools.prefix(extension_id), want, extension_id)

    def test_reserved_names_the_smallest_tool_of_each_family(self):
        self.assertEqual(hub_tools.reserved(HUB)['persona_'], 'persona_settings')
        self.assertEqual(hub_tools.reserved(HUB)['page_'], 'page')
        self.assertNotIn('personacards_', hub_tools.reserved(HUB))

    def test_persona_010_is_refused_as_the_hub_refused_it(self):
        bad = hub_tools.check_manifest('persona', with_tools('persona', *PERSONA_010), HUB)
        self.assertIn("the id 'persona' gives the tool prefix persona_, a family the hub reserves (persona_settings)",
                      bad[0])
        self.assertIn('the extension id must change', bad[0])
        clashes = bad[1:]
        self.assertEqual(len(clashes), len(PERSONA_010), bad)
        for name, line in zip(PERSONA_010, clashes):
            self.assertIn("%r starts like the hub's own tools (persona_settings)" % name, line)

    def test_the_renamed_extension_passes(self):
        names = ('personacards_get', 'personacards_scan', 'personacards_preview', 'personacards_save',
                 'personacards_proposals')
        self.assertEqual(hub_tools.check_manifest('persona-cards', with_tools('persona-cards', *names), HUB), [])

    def test_a_sibling_of_a_hub_tool_is_refused(self):
        # The hub's own example (TestMCPToolsManagerReservesHubFamilies): id ask declaring ask_more beside ask_user.
        bad = hub_tools.check_manifest('ask', with_tools('ask', 'ask_more'), HUB)
        self.assertTrue(any("'ask_more' starts like the hub's own tools (ask_user)" in b for b in bad), bad)
        bad = hub_tools.check_manifest('kb', with_tools('kb', 'kb_newthing'), HUB)
        self.assertTrue(any("'kb_newthing' starts like the hub's own tools (kb_search)" in b for b in bad), bad)

    def test_a_family_that_only_shares_letters_passes(self):
        # personal_ and persona_ are the hub's; personas_ or personacards_ are other families.
        self.assertEqual(hub_tools.check_manifest('personas', with_tools('personas', 'personas_get'), HUB), [])
        self.assertEqual(hub_tools.check_manifest('pagex', with_tools('pagex', 'pagex_open'), HUB), [])

    def test_the_prefix_rule(self):
        bad = hub_tools.check_manifest('notes', with_tools('notes', 'notes_', 'other_find', 'notesfind'), HUB)
        self.assertEqual(len(bad), 3, bad)
        for name in ('notes_', 'other_find', 'notesfind'):
            self.assertTrue(any("%r must start with the extension prefix notes_" % name in b for b in bad), (name, bad))
        self.assertEqual(hub_tools.check_manifest('example-notes', with_tools('example-notes', 'examplenotes_find'), HUB), [])

    def test_no_tools_or_a_malformed_list_is_left_to_the_schema(self):
        for m in ({'id': 'x'}, {'contributes': {}}, {'contributes': {'mcp_tools': {}}}, {'contributes': []},
                  {'contributes': {'mcp_tools': [{'description': 'no id'}, 'x', None]}}):
            self.assertEqual(hub_tools.check_manifest('x', m, HUB), [], m)

    HEALTH_NAMES = ('health_devices_query', 'health_tell_list', 'health_tell_receive',
                    'health_workout_receipt', 'health_workout_report')

    def test_host_owner_may_declare_its_reserved_family(self):
        # The hub's own health_intake reserves health_; the claimed health extension owns the host-managed device
        # offers, so its manifest may declare the same names for older managers.
        tools = ['health_intake', 'health_strength']
        owners = {'health': list(self.HEALTH_NAMES)}
        self.assertEqual(
            hub_tools.check_manifest('health', with_tools('health', *self.HEALTH_NAMES), tools, owners), [])

    def test_host_owner_still_cannot_declare_an_unowned_family_member(self):
        owners = {'health': list(self.HEALTH_NAMES)}
        bad = hub_tools.check_manifest('health', with_tools('health', 'health_evil'), ['health_intake'], owners)
        self.assertEqual(len(bad), 1, bad)
        self.assertIn("'health_evil' starts like the hub's own tools (health_intake)", bad[0])
        # Ownership explains the prefix collision, so the generic "the id must change" line must not be raised.
        self.assertFalse(any('must change' in line for line in bad), bad)

    def test_host_owner_exemption_does_not_cross_extension_ids(self):
        owners = {'health': list(self.HEALTH_NAMES)}
        bad = hub_tools.check_manifest('ask', with_tools('ask', 'ask_more'), ['ask_user'], owners)
        self.assertTrue(any("'ask_more' starts like the hub's own tools (ask_user)" in b for b in bad), bad)

    def test_host_owner_still_must_obey_the_prefix_rule(self):
        owners = {'health': list(self.HEALTH_NAMES)}
        bad = hub_tools.check_manifest('health', with_tools('health', 'other_find'), ['health_intake'], owners)
        self.assertTrue(any("'other_find' must start with the extension prefix health_" in b for b in bad), bad)

    def test_without_owners_the_reserved_family_rule_is_unchanged(self):
        bad = hub_tools.check_manifest('health', with_tools('health', *self.HEALTH_NAMES), ['health_intake'])
        self.assertEqual(len(bad), 6, bad)
        self.assertIn('the extension id must change', bad[0])


class HostOwnersTests(unittest.TestCase):
    def write(self, data):
        d = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, d)
        p = d / 'hub-host-tools.json'
        p.write_text(json.dumps(data))
        return str(p)

    def test_the_committed_owner_list(self):
        owners = hub_tools.load_host_tools()
        self.assertEqual(owners['health'], ['health_devices_query', 'health_tell_list', 'health_tell_receive',
                                           'health_workout_receipt', 'health_workout_report'])
        with open(hub_tools.HOST_TOOLS_PATH, encoding='utf-8') as f:
            data = json.load(f)
        self.assertEqual(set(data), {'source', 'owners'})
        self.assertIn('healthhost', data['source'])

    def test_owner_file_is_validated(self):
        good = {'source': 'test offers', 'owners': {'health': ['health_a', 'health_b']}}
        self.assertEqual(hub_tools.load_host_tools(self.write(good)),
                         {'health': ['health_a', 'health_b']})
        bad_files = (
            dict(good, extra=1),
            {'source': 'x'},
            {'source': '', 'owners': {'health': ['health_a']}},
            {'source': 'x', 'owners': {}},
            {'source': 'x', 'owners': {'Health': ['health_a']}},
            {'source': 'x', 'owners': {'health': []}},
            {'source': 'x', 'owners': {'health': ['health_b', 'health_a']}},
            {'source': 'x', 'owners': {'health': ['health_a', 'health_a']}},
            {'source': 'x', 'owners': {'health': ['bad-name']}},
            {'source': 'x', 'owners': {'health': ['other_a']}},
            {'source': 'x', 'owners': {'health': 'health_a'}},
        )
        for bad in bad_files:
            with self.assertRaises(ValueError, msg=bad):
                hub_tools.load_host_tools(self.write(bad))


class ListTests(unittest.TestCase):
    def write(self, data):
        d = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, d)
        p = d / 'hub-tools.json'
        p.write_text(json.dumps(data))
        return str(p)

    def test_the_committed_list(self):
        tools = hub_tools.load()
        # Pin the premises the checks and their messages rely on.
        for name in ('persona_settings', 'persona_tool_call', 'persona_tools_search', 'ask_user', 'kb_search'):
            self.assertIn(name, tools)
        self.assertEqual(tools, sorted(set(tools)))
        with open(hub_tools.PATH, encoding='utf-8') as f:
            raw = f.read()
        data = json.loads(raw)
        self.assertEqual(raw, hub_tools.dumps(data['revision'], tools), 'write it with scripts/hub_tools.py update')
        self.assertEqual(data['source'], hub_tools.SOURCE)

    def test_a_bad_list_is_refused(self):
        good = {'source': hub_tools.SOURCE, 'revision': 'a' * 40, 'tools': ['a_b', 'c_d']}
        self.assertEqual(hub_tools.load(self.write(good)), ['a_b', 'c_d'])
        for bad in (dict(good, tools=['c_d', 'a_b']), dict(good, tools=['a_b', 'a_b']), dict(good, tools=[]),
                    dict(good, tools=['A_b']), dict(good, tools='a_b'), dict(good, revision='main'),
                    {'tools': ['a_b']}, dict(good, extra=1)):
            with self.assertRaises(ValueError, msg=bad):
                hub_tools.load(self.write(bad))

    def test_scan_reads_the_hubs_tool_files(self):
        d = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, d)
        top = d / hub_tools.PROMPTS_MCP
        for rel in ('assistant/kb_search.md', 'assistant/persona_settings.md', 'files/page.md', 'agents/ask_user.md'):
            (top / rel).parent.mkdir(parents=True, exist_ok=True)
            (top / rel).write_text('A tool.\n')
        (top / 'README.txt').write_text('not a tool')
        self.assertEqual(hub_tools.scan(str(d)), ['ask_user', 'kb_search', 'page', 'persona_settings'])
        (top / 'files' / 'kb_search.md').write_text('twice')
        with self.assertRaisesRegex(ValueError, 'defined twice'):
            hub_tools.scan(str(d))
        with self.assertRaisesRegex(ValueError, 'not a checkout'):
            hub_tools.scan(str(d / 'nowhere'))

    def test_update_writes_the_list_and_the_commit(self):
        d = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, d)
        top = d / hub_tools.PROMPTS_MCP / 'assistant'
        top.mkdir(parents=True)
        for name in ('persona_settings', 'kb_search'):
            (top / (name + '.md')).write_text('A tool.\n')
        env = {'PATH': os.environ.get('PATH', os.defpath), 'GIT_CONFIG_GLOBAL': os.devnull, 'GIT_CONFIG_NOSYSTEM': '1',
               'GIT_AUTHOR_NAME': 'Test', 'GIT_AUTHOR_EMAIL': 'test@example.com',
               'GIT_COMMITTER_NAME': 'Test', 'GIT_COMMITTER_EMAIL': 'test@example.com'}
        for args in (['init', '-q'], ['add', '.'], ['commit', '-q', '-m', 'tools']):
            subprocess.run(['git', '-C', str(d), *args], check=True, env=env, capture_output=True)
        head = subprocess.run(['git', '-C', str(d), 'rev-parse', 'HEAD'], check=True, env=env, capture_output=True,
                              text=True).stdout.strip()
        out = d / 'hub-tools.json'
        old = hub_tools.PATH
        hub_tools.PATH = str(out)
        self.addCleanup(setattr, hub_tools, 'PATH', old)
        with redirect_stdout(io.StringIO()) as stdout:
            hub_tools.update(str(d))
        self.assertIn('2 tools at %s' % head, stdout.getvalue())
        self.assertEqual(hub_tools.load(str(out)), ['kb_search', 'persona_settings'])
        self.assertEqual(json.loads(out.read_text())['revision'], head)


class RepositoryTests(unittest.TestCase):
    def make_ext(self, extension_id, m):
        d = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, d)
        ext = d / 'extensions' / extension_id
        ext.mkdir(parents=True)
        (ext / manifest.NEW).write_text(json.dumps(m))
        old = manifest.ROOT
        manifest.ROOT = str(d)
        self.addCleanup(setattr, manifest, 'ROOT', old)

    def test_every_extension_here_passes(self):
        tools, owners = hub_tools.load(), hub_tools.load_host_tools()
        for extension_id in manifest.ids():
            self.assertEqual(
                hub_tools.check_manifest(extension_id, manifest.load(extension_id), tools, owners), [], extension_id)

    def test_manifest_check_refuses_a_hub_family(self):
        # What #1807 merged: scripts/manifest.py check (run by scripts/ci.sh) now fails on it.
        self.make_ext('persona', with_tools('persona', *PERSONA_010))
        with redirect_stderr(io.StringIO()) as stderr:
            self.assertFalse(manifest.check())
        err = stderr.getvalue()
        for name in PERSONA_010:
            self.assertIn("extensions/persona: mcp_tools: %r starts like the hub's own tools (persona_settings)" % name,
                          err)

    def test_manifest_check_takes_a_tool_a_hub_takes(self):
        self.make_ext('persona-cards', with_tools('persona-cards', 'personacards_get'))
        with redirect_stderr(io.StringIO()) as stderr:
            self.assertTrue(manifest.check(), stderr.getvalue())

    def test_cli(self):
        r = subprocess.run([sys.executable, '-I', str(HERE / 'hub_tools.py'), 'check'], capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr)
        r = subprocess.run([sys.executable, '-I', str(HERE / 'hub_tools.py'), 'families'], capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn('persona_\tpersona_settings', r.stdout.splitlines())
        r = subprocess.run([sys.executable, '-I', str(HERE / 'hub_tools.py'), 'nonsense'], capture_output=True, text=True)
        self.assertEqual(r.returncode, 2)


class EntryTypeTests(unittest.TestCase):
    def test_family_and_prefix_reject_non_strings_and_empty(self):
        for bad in (None, 1, 1.5, b'kb_search', '', []):
            with self.assertRaises(ValueError, msg=bad):
                hub_tools.family(bad)
            with self.assertRaises(ValueError, msg=bad):
                hub_tools.prefix(bad)

    def test_check_manifest_defends_a_non_string_extension_id(self):
        for bad in (None, 7, '', b'health'):
            with self.assertRaises(ValueError, msg=bad):
                hub_tools.check_manifest(bad, with_tools('health', 'health_get'), HUB)

    def test_a_malformed_manifest_with_a_string_id_is_still_left_to_the_schema(self):
        for m in ({'contributes': {'mcp_tools': 'nope'}}, {'contributes': []}, None):
            self.assertEqual(hub_tools.check_manifest('health', m, HUB), [], m)

    def test_empty_tool_id_is_reported_and_later_items_are_checked(self):
        # Regression: an {"id": ""} entry appended the prefix diagnostic and then family("") raised, aborting the
        # whole-repo pass in manifest.py. The empty id is reported, the family check is skipped for it, and the
        # following entries are still inspected and reported.
        m = with_tools('notes', '', 'other_find', 'ask_more')
        bad = hub_tools.check_manifest('notes', m, HUB)
        self.assertTrue(bad, bad)
        joined = '\n'.join(bad)
        self.assertIn("'' must start with the extension prefix notes_", joined)
        self.assertIn("'other_find' must start with the extension prefix notes_", joined)
        self.assertTrue(any("'ask_more' starts like the hub's own tools (ask_user)" in line for line in bad), bad)
        self.assertFalse(any("'' starts like" in line for line in bad), bad)

    def test_family_still_rejects_an_empty_string_directly(self):
        # The check_manifest skip above must not loosen the family() entry contract.
        with self.assertRaises(ValueError):
            hub_tools.family('')


class StrictJsonTests(unittest.TestCase):
    REVISION = 'a' * 40

    def setUp(self):
        self.tmp = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp)

    def write_file(self, name, payload):
        path = self.tmp / name
        if isinstance(payload, bytes):
            path.write_bytes(payload)
        else:
            path.write_text(payload, encoding='utf-8')
        return str(path)

    def hub_payload(self, **overrides):
        data = {'source': hub_tools.SOURCE, 'revision': self.REVISION, 'tools': ['a_b']}
        data.update(overrides)
        return json.dumps(data)

    def owner_payload(self, **overrides):
        data = {'source': 'test offers', 'owners': {'health': ['health_a']}}
        data.update(overrides)
        return json.dumps(data)

    def test_load_rejects_duplicate_keys(self):
        text = ('{"source": "first", "revision": "%s", "tools": ["a_b"], "source": "second"}'
                % self.REVISION)
        with self.assertRaisesRegex(ValueError, 'duplicate JSON key'):
            hub_tools.load(self.write_file('hub-tools.json', text))

    def test_load_rejects_non_standard_constants(self):
        for constant in ('NaN', 'Infinity', '-Infinity'):
            text = '{"source": "s", "revision": "%s", "tools": [%s]}' % (self.REVISION, constant)
            with self.assertRaisesRegex(ValueError, 'constant'):
                hub_tools.load(self.write_file('hub-tools.json', text))

    def test_load_rejects_invalid_utf8(self):
        raw = b'{"source": "\xff\xfe", "revision": "%s", "tools": ["a_b"]}' % self.REVISION.encode()
        with self.assertRaisesRegex(ValueError, 'UTF-8'):
            hub_tools.load(self.write_file('hub-tools.json', raw))

    def test_load_requires_a_nonempty_string_source(self):
        good = {'source': hub_tools.SOURCE, 'revision': self.REVISION, 'tools': ['a_b']}
        for bad_source in ('', '   ', 42, None, ['x']):
            data = dict(good, source=bad_source)
            with self.assertRaises(ValueError, msg=bad_source):
                hub_tools.load(self.write_file('hub-tools.json', json.dumps(data)))
        # A source may carry surrounding whitespace; only a blank value is refused.
        data = dict(good, source='  copied from the hub  ')
        self.assertEqual(hub_tools.load(self.write_file('hub-tools.json', json.dumps(data))), ['a_b'])

    def test_load_host_tools_rejects_duplicate_keys(self):
        text = ('{"source": "first", "owners": {"health": ["health_a"]}, "owners": {}}')
        with self.assertRaisesRegex(ValueError, 'duplicate JSON key'):
            hub_tools.load_host_tools(self.write_file('hub-host-tools.json', text))

    def test_load_host_tools_rejects_non_standard_constants(self):
        for constant in ('NaN', 'Infinity', '-Infinity'):
            text = '{"source": "s", "owners": {"health": [%s]}}' % constant
            with self.assertRaisesRegex(ValueError, 'constant'):
                hub_tools.load_host_tools(self.write_file('hub-host-tools.json', text))

    def test_load_host_tools_rejects_invalid_utf8(self):
        raw = b'{"source": "\xff", "owners": {"health": ["health_a"]}}'
        with self.assertRaisesRegex(ValueError, 'UTF-8'):
            hub_tools.load_host_tools(self.write_file('hub-host-tools.json', raw))


class ScanBoundaryTests(unittest.TestCase):
    def setUp(self):
        self.root = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.root)
        self.tools_dir = self.root / hub_tools.PROMPTS_MCP / 'assistant'
        self.tools_dir.mkdir(parents=True)
        (self.tools_dir / 'kb_search.md').write_text('A tool.\n')

    def test_persona_must_be_a_nonempty_string(self):
        for bad in ('', None, 42, b'checkout'):
            with self.assertRaises(ValueError, msg=bad):
                hub_tools.scan(bad)

    def test_symlinked_tool_file_is_refused(self):
        outside = self.root / 'outside-tool.md'
        outside.write_text('not part of the checkout\n')
        os.symlink(outside, self.tools_dir / 'outside_tool.md')
        with self.assertRaisesRegex(ValueError, 'symlink'):
            hub_tools.scan(str(self.root))

    def test_symlinked_tool_directory_is_refused(self):
        foreign_dir = self.root / 'outside-tools' / 'agents'
        foreign_dir.mkdir(parents=True)
        (foreign_dir / 'foreign_tool.md').write_text('not part of the checkout\n')
        os.symlink(foreign_dir, self.root / hub_tools.PROMPTS_MCP / 'agents')
        with self.assertRaisesRegex(ValueError, 'symlink'):
            hub_tools.scan(str(self.root))

    def test_symlinked_mcp_directory_itself_is_refused(self):
        real_mcp = self.root / 'outside-mcp'
        (real_mcp / 'assistant').mkdir(parents=True)
        (real_mcp / 'assistant' / 'foreign_tool.md').write_text('outside\n')
        persona = self.root / 'checkout'
        (persona / 'server' / 'internal' / 'prompts').mkdir(parents=True)
        os.symlink(real_mcp, persona / hub_tools.PROMPTS_MCP)
        with self.assertRaisesRegex(ValueError, 'symlink'):
            hub_tools.scan(str(persona))


class UpdateBoundaryTests(unittest.TestCase):
    SHA = 'b' * 40

    def setUp(self):
        self.root = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.root)
        tools_dir = self.root / hub_tools.PROMPTS_MCP / 'assistant'
        tools_dir.mkdir(parents=True)
        for name in ('kb_search', 'persona_settings'):
            (tools_dir / (name + '.md')).write_text('A tool.\n')
        self.out = self.root / 'hub-tools.json'
        old_path = hub_tools.PATH
        hub_tools.PATH = str(self.out)
        self.addCleanup(setattr, hub_tools, 'PATH', old_path)

    def git_result(self, stdout=SHA + '\n', returncode=0, stderr=''):
        return subprocess.CompletedProcess(args=['git', 'rev-parse', 'HEAD'],
                                         returncode=returncode, stdout=stdout, stderr=stderr)

    def run_update(self):
        with redirect_stdout(io.StringIO()) as stdout:
            hub_tools.update(str(self.root))
        return stdout.getvalue()

    def test_git_timeout_is_a_value_error(self):
        expired = subprocess.TimeoutExpired(cmd=['git'], timeout=30)
        with mock.patch.object(hub_tools.subprocess, 'run', side_effect=expired):
            with self.assertRaises(ValueError):
                hub_tools.update(str(self.root))
        self.assertFalse(self.out.exists())

    def test_missing_git_is_a_value_error(self):
        missing = FileNotFoundError(2, 'No such file or directory', 'git')
        with mock.patch.object(hub_tools.subprocess, 'run', side_effect=missing):
            with self.assertRaises(ValueError):
                hub_tools.update(str(self.root))
        self.assertFalse(self.out.exists())

    def test_invalid_commit_sha_is_refused(self):
        for bad_sha in ('main', 'abc123', 'A' * 40, 'g' * 40, 'x' * 39):
            with mock.patch.object(hub_tools.subprocess, 'run',
                                    return_value=self.git_result(stdout=bad_sha + '\n')):
                with self.assertRaisesRegex(ValueError, 'commit'):
                    hub_tools.update(str(self.root))
            self.assertFalse(self.out.exists(), bad_sha)

    def test_git_nonzero_exit_is_still_a_value_error(self):
        result = self.git_result(stdout='', returncode=1, stderr='fatal: not a git repository')
        with mock.patch.object(hub_tools.subprocess, 'run', return_value=result):
            with self.assertRaises(ValueError):
                hub_tools.update(str(self.root))
        self.assertFalse(self.out.exists())

    def test_update_writes_atomically_and_leaves_no_temp_file(self):
        with mock.patch.object(hub_tools.subprocess, 'run', return_value=self.git_result()):
            output = self.run_update()
        self.assertIn('2 tools at %s' % self.SHA, output)
        raw = self.out.read_bytes()
        data = json.loads(raw.decode('utf-8'))
        self.assertEqual(data['revision'], self.SHA)
        self.assertEqual(data['tools'], ['kb_search', 'persona_settings'])
        self.assertEqual(hub_tools.load(str(self.out)), ['kb_search', 'persona_settings'])
        self.assertEqual(self.out.stat().st_mode & 0o777, 0o644)
        leftovers = [p.name for p in self.root.iterdir() if p.name.startswith('.hub-tools.')]
        self.assertEqual(leftovers, [])

    def test_replace_failure_keeps_the_previous_file_and_cleans_temp(self):
        previous = hub_tools.dumps('c' * 40, ['kb_search'])
        self.out.write_text(previous, encoding='utf-8')
        original = self.out.read_bytes()
        with mock.patch.object(hub_tools.subprocess, 'run', return_value=self.git_result()), \
                mock.patch.object(hub_tools.os, 'replace', side_effect=OSError('boom')):
            with self.assertRaises(OSError):
                hub_tools.update(str(self.root))
        self.assertEqual(self.out.read_bytes(), original)
        leftovers = [p.name for p in self.root.iterdir() if p.name.startswith('.hub-tools.')]
        self.assertEqual(leftovers, [])

    def test_update_without_fchmod_still_writes_atomically(self):
        # Windows has no os.fchmod; update() must take the chmod-by-path fallback instead of raising AttributeError.
        original_fchmod = getattr(os, 'fchmod', None)
        if original_fchmod is not None:
            del os.fchmod
        try:
            with mock.patch.object(hub_tools.subprocess, 'run', return_value=self.git_result()):
                output = self.run_update()
        finally:
            if original_fchmod is not None:
                os.fchmod = original_fchmod
        self.assertIn('2 tools at %s' % self.SHA, output)
        data = json.loads(self.out.read_text())
        self.assertEqual(data['revision'], self.SHA)
        self.assertEqual(data['tools'], ['kb_search', 'persona_settings'])
        leftovers = [p.name for p in self.root.iterdir() if p.name.startswith('.hub-tools.')]
        self.assertEqual(leftovers, [])


if __name__ == '__main__':
    unittest.main()
