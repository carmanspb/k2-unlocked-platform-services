"""Arrange GitHub's categorized release notes using the shared Markdown template."""

import argparse
import re
from pathlib import Path


HEADING = re.compile(r"^#{2,6}\s+(.+?)\s*$")
CHANGELOG = "**Full Changelog**:"
PR_ENTRY = re.compile(
    r"^([*-] .+) by @\S+ in https://github\.com/[^/\s]+/[^/\s]+/pull/\d+$"
)


def render(template, generated, highlights=""):
    """Keep populated template sections and the generated comparison link."""
    headings = [
        match.group(1)
        for line in template.splitlines()
        if (match := HEADING.match(line))
    ]
    sections = {heading: [] for heading in headings}
    current = None
    changelog = None
    for line in generated.splitlines():
        if match := HEADING.match(line):
            current = match.group(1) if match.group(1) in sections else None
        elif line.startswith(CHANGELOG):
            changelog = line
            current = None
        elif current is not None:
            sections[current].append(PR_ENTRY.sub(r"\1", line))

    if not changelog:
        raise ValueError("GitHub did not generate a full changelog link")
    if highlights.strip():
        sections["Highlights"] = [highlights.strip()]

    parts = []
    for heading, lines in sections.items():
        content = "\n".join(lines).strip()
        if content:
            parts.append(f"## {heading}\n\n{content}")
    parts.extend(["---", changelog])
    return "\n\n".join(parts) + "\n"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("template", type=Path)
    parser.add_argument("generated", type=Path)
    parser.add_argument("--highlights", default="")
    args = parser.parse_args()
    print(render(args.template.read_text(), args.generated.read_text(), args.highlights), end="")


if __name__ == "__main__":
    main()
