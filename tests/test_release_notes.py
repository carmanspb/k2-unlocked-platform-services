"""Tests for rendering generated GitHub release notes."""

import runpy
import unittest
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]
RENDER = runpy.run_path(
    str(ROOT / ".github/scripts/render-release-notes.py")
)["render"]
TEMPLATE = (ROOT / ".github/release-notes-template.md").read_text()
CHANGELOG = "**Full Changelog**: https://github.com/example/repo/compare/v0.1.0...v0.2.0"


class ReleaseNotesTests(unittest.TestCase):
    def test_template_order_and_headings(self):
        generated = f"""<!-- generated -->
## What's Changed
### 🐛 Bug Fixes
* Fixed startup by @owner in https://github.com/example/repo/pull/2
### ✨ New Features
* Added profiles by @owner in https://github.com/example/repo/pull/1

## New Contributors
* @owner made a first contribution

{CHANGELOG}
"""
        expected = f"""## Highlights

Startup now supports saved profiles.

## ✨ New Features

* Added profiles

## 🐛 Bug Fixes

* Fixed startup

---

{CHANGELOG}
"""
        self.assertEqual(
            RENDER(TEMPLATE, generated, "Startup now supports saved profiles."), expected
        )

    def test_removes_attribution_but_preserves_title_mentions(self):
        generated = (
            "### ⚡ Improvements\n"
            "* Improved notifications for @users by @automation[bot] "
            "in https://github.com/example/repo/pull/42\n"
            "* Kept a manually written entry\n\n"
            f"{CHANGELOG}"
        )
        notes = RENDER(TEMPLATE, generated)
        self.assertIn("* Improved notifications for @users\n", notes)
        self.assertIn("* Kept a manually written entry", notes)
        self.assertNotIn("automation[bot]", notes)
        self.assertNotIn("/pull/42", notes)
        self.assertIn(CHANGELOG, notes)

    def test_empty_categories_and_contributors_are_omitted(self):
        generated = f"## New Contributors\n* @owner\n\n{CHANGELOG}\n"
        self.assertEqual(RENDER(TEMPLATE, generated), f"---\n\n{CHANGELOG}\n")

    def test_breaking_changes_are_preserved(self):
        notes = f"### 🚨 Breaking Changes\n* Upgrade required\n\n{CHANGELOG}"
        self.assertIn("## 🚨 Breaking Changes\n\n* Upgrade required", RENDER(TEMPLATE, notes))

    def test_missing_changelog_fails(self):
        with self.assertRaisesRegex(ValueError, "full changelog"):
            RENDER(TEMPLATE, "## What's Changed\n")


if __name__ == "__main__":
    unittest.main()
