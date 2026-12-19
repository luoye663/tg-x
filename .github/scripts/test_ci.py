import os
import unittest
from unittest.mock import patch

import ci


class ChangesTest(unittest.TestCase):
    def test_selection(self):
        cases = [
            (["README.md", "docs/usage.md"], set()),
            (["web/src/main.tsx", "web/tests/admin.spec.ts"], {"integration"}),
            (["main.go", "docs/release.md"], {"backend", "integration"}),
            (["web/src/main.tsx", "internal/app/version.go"], {"backend", "integration"}),
            (["Dockerfile"], ci.FULL),
            (["web/package-lock.json"], ci.FULL),
            ([".github/workflows/ci.yml"], ci.FULL),
        ]
        for paths, expected in cases:
            with self.subTest(paths=paths):
                self.assertEqual(ci.select_jobs(paths), expected)

    @patch.dict(os.environ, GITHUB_EVENT_NAME="workflow_dispatch")
    def test_release_checks(self):
        self.assertEqual(ci.changed_jobs(), {"backend", "integration"})


class ReleaseTest(unittest.TestCase):
    run_info = dict(id=42, head_sha="abc", head_branch="main", event="push",
                    status="completed", conclusion="success")
    passed = [{"name": name, "conclusion": "success"}
              for name in ("checks", "backend", "integration")]

    @patch("ci.time.sleep")
    @patch("ci.api")
    def test_wait_for_full_ci(self, api, sleep):
        pending = dict(self.run_info, status="in_progress", conclusion=None)
        api.side_effect = [{"workflow_runs": [pending]}, self.run_info, {"jobs": self.passed}]
        self.assertTrue(ci.reusable("abc"))
        sleep.assert_called_once()

    @patch("ci.api")
    def test_incomplete_checks(self, api):
        for jobs in (self.passed[:1], [self.passed[0], self.passed[2],
                                      {"name": "backend", "conclusion": "skipped"}]):
            api.side_effect = [{"workflow_runs": [self.run_info]}, {"jobs": jobs}]
            self.assertFalse(ci.reusable("abc"))

    @patch("ci.api")
    def test_ineligible_run(self, api):
        for change in ({"conclusion": "failure"}, {"head_sha": "other"},
                       {"head_branch": "dev"}, {"event": "pull_request"}):
            api.return_value = {"workflow_runs": [dict(self.run_info, **change)]}
            self.assertFalse(ci.reusable("abc"))
        api.return_value = {"workflow_runs": []}
        self.assertFalse(ci.reusable("abc"))

    @patch.dict(os.environ, GITHUB_SHA="abc")
    @patch("ci.api", side_effect=TimeoutError())
    @patch("builtins.print")
    def test_api_failure(self, _print, _api):
        self.assertEqual(ci.outputs("reuse"), {"reuse": False})
