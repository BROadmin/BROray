"""Render the published release history from CHANGELOG.md.

Update one version entry in CHANGELOG.md, run this script, and commit its outputs.
Use --github-notes VERSION for the body of the corresponding GitHub Release.
"""

import argparse
from hashlib import sha256
from html import escape
from pathlib import Path
import re


ROOT = Path(__file__).resolve().parents[1]
SITE = ROOT / "site" / "docs.brovibe.cloud"
PAGE = "broray/releases/index.html"
START = "<!-- BEGIN CHANGELOG -->"
END = "<!-- END CHANGELOG -->"
VERSION = re.compile(r"^## (BROray (\d+\.\d+\.\d+))$", re.M)
OLD_ANCHOR = re.compile(r'^<a id="[^"]+"></a>$', re.M)
INLINE = re.compile(r"\[([^\]]+)\]\((https://[^\s)]+)\)|\*\*([^*]+)\*\*|\x60([^\x60]+)\x60")
SECTIONS = ("Новое", "Улучшено", "Исправлено")
LATEST_LINKS = ("Чистая установка", "Обновление", "Файлы релиза")
COMPATIBILITY_ANCHORS = {
    "3.5.0": ("new", "changes", "features", "install-3-5-0", "requirements",
              "verification", "notes", "history-summary"),
    "3.2.0": ("v3-2-0-r12",),
    "3.1.1": ("history",),
}


def format_inline(line):
    parts = []
    position = 0
    for match in INLINE.finditer(line):
        parts.append(escape(line[position:match.start()]))
        label, url, bold, code = match.groups()
        if url:
            parts.append(f'<a href="{escape(url, quote=True)}">{escape(label)}</a>')
        elif bold is not None:
            parts.append(f"<strong>{escape(bold)}</strong>")
        else:
            parts.append(f"<code>{escape(code)}</code>")
        position = match.end()
    parts.append(escape(line[position:]))
    return "".join(parts)


def parse_history():
    source = (ROOT / "CHANGELOG.md").read_text(encoding="utf-8")
    headings = list(VERSION.finditer(source))
    versions = [tuple(map(int, heading[2].split("."))) for heading in headings]
    if not versions or versions != sorted(set(versions), reverse=True):
        raise ValueError("Versions must be unique and newest first")
    entries = {}
    for index, heading in enumerate(headings):
        end = headings[index + 1].start() if index + 1 < len(headings) else len(source)
        body = OLD_ANCHOR.sub("", source[heading.end():end]).strip()
        footer_links = re.findall(r"\[([^\]]+)\]\(https://[^)]+\)", body.split("\n\n")[-1])
        actions = tuple(label for label in footer_links if label in LATEST_LINKS)
        if actions != (LATEST_LINKS if index == 0 else ()):
            raise ValueError(f"{heading[2]}: installation, update and assets links belong only to the latest version")
        entries[heading[2]] = (heading[1], body)
    return entries


def render_entries(entries):
    html = []
    for version, (title, body) in entries.items():
        slug = version.replace(".", "-")
        html.append(f'<section id="release-{slug}" aria-labelledby="title-{slug}">')
        html.extend(f'<span id="{alias}" aria-hidden="true"></span>'
                    for alias in COMPATIBILITY_ANCHORS.get(version, ()))
        html.append(f'<h2 id="title-{slug}">{escape(title)}</h2>')
        sections = []
        has_links = False
        for block in body.split("\n\n"):
            if block.startswith("### "):
                title = block[4:]
                if title not in SECTIONS or title in sections:
                    raise ValueError(f"{version}: unexpected heading {title}")
                sections.append(title)
                html.append(f"<h3>{escape(title)}</h3>")
            elif block.startswith("- "):
                items = block.splitlines()
                if not all(item.startswith("- ") for item in items):
                    raise ValueError(f"{version}: write each change on one bullet line")
                html.append("<ul>")
                html.extend(f"<li>{format_inline(item[2:])}</li>" for item in items)
                html.append("</ul>")
            else:
                has_links = block.startswith("[")
                attributes = ""
                if block.startswith("**Важно.**") and version in {
                    "3.5.7", "3.5.6", "3.5.5", "3.5.4", "3.5.3"
                }:
                    attributes = f' id="limitations-{version.replace(".", "")}"'
                html.append(f"<p{attributes}>{format_inline(block)}</p>")
        if not sections or sections != sorted(sections, key=SECTIONS.index) or not has_links:
            raise ValueError(f"{version}: expected ordered sections and footer links")
        html.append("</section>")
    return "\n".join(html)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--check", action="store_true")
    mode.add_argument("--github-notes", metavar="VERSION")
    args = parser.parse_args()
    entries = parse_history()
    if args.github_notes:
        try:
            print(entries[args.github_notes][1])
        except KeyError:
            parser.error(f"unknown version {args.github_notes}")
        return
    page = SITE / PAGE
    manifest = SITE / "SHA256SUMS"
    current = page.read_bytes()
    text = current.decode("utf-8")
    before, marker, following = text.partition(START + "\n")
    _, closing, after = following.partition("\n" + END)
    if not marker or not closing or START in following or END in after:
        raise ValueError("expected one changelog region in the site template")
    rendered = (before + marker + render_entries(entries) + closing + after).encode("utf-8")
    checksum = re.compile(rf"^[0-9a-f]{{64}}  {re.escape(PAGE)}$", re.M)
    old_manifest = manifest.read_bytes()
    new_manifest, count = checksum.subn(
        f"{sha256(rendered).hexdigest()}  {PAGE}", old_manifest.decode("ascii")
    )
    if count != 1:
        raise ValueError("expected exactly one site checksum for the release history")
    if args.check:
        if current != rendered or old_manifest != new_manifest.encode("ascii"):
            raise SystemExit("Release history or checksum is out of date")
    else:
        page.write_bytes(rendered)
        manifest.write_bytes(new_manifest.encode("ascii"))


if __name__ == "__main__":
    main()
