#!/usr/bin/env python3
"""Policy checks for monorepo extension publication, signing and CI coverage."""
import re
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
PUBLISH_WORKFLOW = ROOT / ".github/workflows/extensions-publish.yml"
EXTENSIONS_CI = ROOT / ".github/workflows/extensions-ci.yml"


def events(text):
    starts = list(re.finditer(r"^on:\s*$", text, re.MULTILINE))
    if len(starts) != 1:
        raise ValueError("one explicit on block is required")
    tail = text[starts[0].end():]
    end = re.search(r"^\S", tail, re.MULTILINE)
    block = tail[:end.start()] if end else tail
    return re.findall(r"^  ([a-z_]+):", block, re.MULTILINE)


def job(text, name):
    start = re.search(r"^  " + re.escape(name) + r":\s*$", text, re.MULTILINE)
    if not start:
        raise ValueError("missing job " + name)
    tail = text[start.end():]
    end = re.search(r"^  [a-z-]+:\s*$", tail, re.MULTILINE)
    return tail[:end.start()] if end else tail


class PublishPolicyTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = PUBLISH_WORKFLOW.read_text()

    def test_only_main_push_and_manual_dispatch_trigger_publication(self):
        self.assertEqual(events(self.text), ["push", "workflow_dispatch"])
        self.assertRegex(self.text, r"on:\n  push:\n    branches: \[main\]\n    paths:")
        for path in ("extensions/**", "pluginkit/**", "catalog/l10n.json", "scripts/extensions/**",
                     ".github/workflows/extensions-publish.yml"):
            self.assertIn(f"- '{path}'", self.text)
        for event in ("pull_request", "schedule", "release", "merge_group"):
            self.assertNotIn(f"\n  {event}:", self.text.split("permissions:", 1)[0])

    def test_manual_defaults_require_explicit_cutover_confirmation(self):
        self.assertRegex(
            self.text,
            r"phase:[\s\S]*?options: \[packages, catalog\][\s\S]*?default: packages")
        self.assertRegex(self.text, r"mode:[\s\S]*?options: \[versions, bootstrap\][\s\S]*?default: versions")
        self.assertRegex(self.text, r"confirm_cutover:[\s\S]*?default: false")
        gate = job(self.text, "gate")
        self.assertIn('GITHUB_REPOSITORY" != "nwverse/persona"', gate)
        self.assertIn('GITHUB_REPOSITORY_ID" != "1448423533"', gate)
        self.assertIn('GITHUB_REF" != "refs/heads/main"', gate)
        self.assertIn('GITHUB_EVENT_NAME" = "workflow_dispatch"', gate)
        self.assertIn('[ "$CONFIRM" != "true" ]', gate)
        # A main push is already reviewed and must not require a manual boolean.
        self.assertNotIn('GITHUB_EVENT_NAME" = "push"', gate)

    def test_gate_requires_current_main_tip_or_unchanged_extension_paths(self):
        gate = job(self.text, "gate")
        self.assertIn("GH_TOKEN: ${{ github.token }}", gate)
        self.assertIn("gh api repos/nwverse/persona/git/ref/heads/main --jq .object.sha", gate)
        self.assertIn("grep -Eq '^[0-9a-f]{40}$'", gate)
        # Fast path skips git checkout/diff when GITHUB_SHA already equals refs/heads/main.
        self.assertIn('id: main-tip', gate)
        self.assertIn('if [ "$GITHUB_SHA" = "$main_sha" ]; then', gate)
        self.assertIn('echo "exact_match=true" >> "$GITHUB_OUTPUT"', gate)
        self.assertIn('echo "exact_match=false" >> "$GITHUB_OUTPUT"', gate)
        self.assertEqual(gate.count("if: steps.main-tip.outputs.exact_match != 'true'"), 2)
        self.assertIn("uses: actions/checkout@v4", gate)
        self.assertIn("fetch-depth: 0", gate)
        self.assertIn("filter: blob:none", gate)
        self.assertIn("persist-credentials: false", gate)
        # Slow path fetches main_sha bloblessly, proves main ancestry, and fails closed on any extension path diff.
        freshness = gate.split("Verify extension publish paths match the current main tip", 1)[1]
        self.assertIn("MAIN_SHA: ${{ steps.main-tip.outputs.main_sha }}", freshness)
        self.assertIn('git fetch --no-tags --filter=blob:none origin "$MAIN_SHA"', freshness)
        self.assertIn('git merge-base --is-ancestor "$GITHUB_SHA" "$MAIN_SHA"', freshness)
        self.assertIn('git diff --name-only "$GITHUB_SHA" "$MAIN_SHA" --', freshness)
        for path in ("extensions", "pluginkit", "catalog/l10n.json", "scripts/extensions",
                     ".github/workflows/extensions-publish.yml"):
            self.assertIn(path, freshness)
        self.assertIn('if [ -n "$changed" ]; then', freshness)
        self.assertGreaterEqual(freshness.count("exit 1"), 2)

    def test_packages_job_runs_for_push_or_manual_packages_phase(self):
        packages = job(self.text, "packages")
        self.assertIn("needs: [gate]", packages)
        self.assertIn("github.event_name == 'push'", packages)
        self.assertIn("inputs.phase == 'packages'", packages)
        self.assertIn("packages: write", packages)
        self.assertIn("fetch-depth: 1", packages)
        self.assertIn("GHCR_TOKEN: ${{ secrets.EXTENSION_GHCR_TOKEN || github.token }}", packages)
        self.assertIn("GITHUB_ACTOR: ${{ github.actor }}", packages)
        self.assertIn("publish-oci.py push", packages)
        self.assertIn('MODE: ${{ inputs.mode || \'versions\' }}', packages)
        self.assertIn("overwrite: true", packages)
        self.assertIn("name: oci-package-plan", packages)

    def test_packages_job_display_name_matches_run_validation(self):
        packages = job(self.text, "packages")
        workflow_name = re.search(r"^    name:\s*(.+?)\s*$", packages, re.MULTILINE)
        self.assertIsNotNone(workflow_name)
        source = (ROOT / "scripts/extensions/publish-oci.py").read_text()
        expected_name = re.search(r'^PACKAGES_JOB_NAME = "([^"]+)"$', source, re.MULTILINE)
        self.assertIsNotNone(expected_name)
        self.assertEqual(workflow_name.group(1).strip("'\""), expected_name.group(1))

    def test_anonymous_accepts_current_push_or_a_prior_catalog_run(self):
        anonymous = job(self.text, "anonymous")
        self.assertIn("needs: [gate, packages]", anonymous)
        self.assertIn("!cancelled()", anonymous)
        self.assertIn("needs.gate.result == 'success'", anonymous)
        self.assertIn("github.event_name == 'push' && needs.packages.result == 'success'", anonymous)
        self.assertIn("inputs.phase == 'packages'", anonymous)
        self.assertIn("inputs.phase == 'catalog' &&", anonymous)
        self.assertIn("needs.packages.result == 'skipped'", anonymous)
        self.assertIn("run-id: ${{ steps.package-run.outputs.run_id }}", anonymous)
        self.assertIn("publish-oci.py validate-run", anonymous)
        self.assertIn("--run-id \"$RUN_ID\"", anonymous)
        self.assertIn("publish-oci.py catalog", anonymous)

    def test_shallow_checkout_and_base_catalog_support_monorepo_signing(self):
        anonymous = job(self.text, "anonymous")
        self.assertIn("fetch-depth: 1", anonymous)
        self.assertIn("source_commit equals GITHUB_SHA", anonymous)
        self.assertIn("curl -fsSL https://raw.githubusercontent.com/nwverse/persona-extensions/main/", anonymous)
        self.assertIn("--source-commit \"$GITHUB_SHA\"", anonymous)
        self.assertIn("--base-catalog persona-extensions.json", anonymous)
        self.assertIn("secrets.EXTENSION_MARKET_SIGNING_KEY", anonymous)
        self.assertIn("name: signed-oci-catalog", anonymous)

    def test_unchanged_catalog_skips_signing_and_mirroring(self):
        anonymous = job(self.text, "anonymous")
        self.assertIn('"catalog_update_required=$update_required" >> "$GITHUB_OUTPUT"', anonymous)
        self.assertIn('"$update_required" = "false"', anonymous)
        self.assertIn('"$REFRESH_METADATA" != "true"', anonymous)
        self.assertIn("cmp -s persona-extensions.json", anonymous)
        self.assertIn("if: steps.payload.outputs.path != ''", anonymous)
        self.assertIn("if: steps.payload.outputs.path == ''", anonymous)
        sign = anonymous.split("Sign raw payload", 1)[1].split("uses: actions/upload-artifact", 1)[0]
        self.assertIn("if: steps.payload.outputs.path != ''", sign)

    def test_push_mirrors_automatically_and_ruleset_rejection_has_a_branch_fallback(self):
        mirror = job(self.text, "anonymous").split("Mirror signed catalog", 1)[1]
        self.assertIn("steps.payload.outputs.path != ''", mirror)
        self.assertIn("github.event_name == 'push'", mirror)
        self.assertIn("inputs.mirror_to_distribution_repo == true", mirror)
        self.assertIn("secrets.EXTENSION_INDEX_DEPLOY_KEY", mirror)
        self.assertIn("""trap 'rm -f "$key_file"' EXIT""", mirror)
        self.assertIn('git push origin "HEAD:main"', mirror)
        self.assertIn("protected branch|repository rule|ruleset", mirror)
        self.assertIn('branch="catalog/sync-${GITHUB_SHA:0:10}-${GITHUB_RUN_ID}"', mirror)
        self.assertIn("git push origin \"$branch\"", mirror)
        self.assertIn("compare/main...${branch}?expand=1", mirror)
        # Non-ruleset failures must not be silently converted into a PR fallback.
        self.assertIn("non-ruleset reason", mirror)
        self.assertIn('exit "$push_status"', mirror)

    def test_mirror_verifies_distribution_catalog_matches_signed_predecessor(self):
        mirror = job(self.text, "anonymous").split("Mirror signed catalog", 1)[1]
        self.assertIn('if [ ! -f "$RUNNER_TEMP/dist-repo/persona-extensions.json" ]', mirror)
        self.assertIn(
            'if ! cmp -s "$GITHUB_WORKSPACE/persona-extensions.json" '
            '"$RUNNER_TEMP/dist-repo/persona-extensions.json"',
            mirror,
        )
        clone = mirror.index('git clone --depth 1 "ssh://git@github.com/nwverse/persona-extensions.git"')
        existence = mirror.index('if [ ! -f "$RUNNER_TEMP/dist-repo/persona-extensions.json" ]')
        comparison = mirror.index("cmp -s")
        copy = mirror.index('cp "$RUNNER_TEMP/signed/persona-extensions.json"')
        self.assertLess(clone, existence)
        self.assertLess(existence, comparison)
        self.assertLess(comparison, copy)
        guard = mirror[existence:copy]
        self.assertEqual(guard.count("exit 1"), 2)
        self.assertIn("refusing to overwrite a concurrent update", guard)


    def test_packages_job_fetches_prior_commit_and_reports_skipped_extensions(self):
        packages = job(self.text, "packages")
        self.assertIn(
            "Fetch last published source commit and deferred baselines for change detection",
            packages)
        self.assertIn('generation.get("deferred_extensions", {})', packages)
        self.assertIn('git fetch --no-tags --filter=blob:none origin "$sha"', packages)
        self.assertIn("publish-oci.py report", packages)
        # The packages summary is warn-only: a partial failure must still allow the catalog phase.
        self.assertNotIn("--fail", packages.split("publish-oci.py report", 1)[1].split("\n", 2)[0])

    def test_anonymous_job_recomputes_plan_and_fails_only_after_catalog_sync(self):
        anonymous = job(self.text, "anonymous")
        self.assertIn(
            "Fetch last published source commit and deferred baselines for plan recomputation",
            anonymous)
        self.assertIn('generation.get("deferred_extensions", {})', anonymous)
        mirror = anonymous.split("Mirror signed catalog", 1)[1]
        final_report = mirror.split("Fail after catalog sync if any extension was skipped", 1)[1]
        self.assertIn("publish-oci.py report --plan \"$PLAN_PATH\" --fail", final_report)
        self.assertIn("if: always()", final_report)


class ExtensionsCiWiringTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = EXTENSIONS_CI.read_text()

    def test_publish_workflow_changes_trigger_extensions_ci(self):
        self.assertIn("- '.github/workflows/extensions-publish.yml'", self.text)
        self.assertIn('".github/workflows/extensions-publish.yml"', self.text)

    def test_version_downgrade_guard_runs_against_pr_base(self):
        guards = job(self.text, "guards")
        self.assertIn("Reject extension version downgrades against the PR base", guards)
        self.assertIn("github.event.pull_request.base.sha", guards)
        self.assertIn('git fetch --no-tags --filter=blob:none origin "$BASE_SHA"', guards)
        self.assertIn("manifest.py check-bump \"$BASE_SHA\"", guards)

    def test_every_changed_extension_must_report_its_packaged_version(self):
        self.assertIn('python3 -I scripts/extensions/check-program-version.py "$EXT_ID"', job(self.text, "test-extension"))

    def test_publisher_catalog_and_policy_tests_run_in_guards(self):
        guards = job(self.text, "guards")
        for test in (
            "test-index.py",
            "test-sign-index.py",
            "test-publish-oci.py",
            "test-publication-regressions.py",
            "test-ci-policy.py",
            "test-ci-pkg.py",
            "test-oci.py",
            "test-catalog-l10n.py",
        ):
            with self.subTest(test=test):
                self.assertIn(f"python3 -I scripts/extensions/{test}", guards)


if __name__ == "__main__":
    unittest.main()
