"""Check the standalone Agent Rules Kit from the root of its source tree."""

import re
from pathlib import Path
from urllib.parse import unquote, urlsplit

import tiktoken

ROOT = Path.cwd()
ENTRY = ROOT / "AGENTS.md"
KIT = ROOT / ".agents"
INDEX = KIT / "rules/index.md"
LICENSE = ROOT / "LICENSE"

for path in (ENTRY, LICENSE, KIT, *KIT.rglob("*")):
    assert not path.is_symlink(), f"symlink in kit: {path}"
assert LICENSE.read_bytes() == (KIT / "LICENSE.agent-rules-kit").read_bytes(), "mismatched license"

documents = {path: path.read_text() for path in (ENTRY, *KIT.rglob("*.md"))}
for name in ("o200k_base", "cl100k_base"):
    encoding = tiktoken.get_encoding(name)
    count = sum(len(encoding.encode_ordinary(documents[path])) for path in (ENTRY, INDEX))
    print(f"{name}: {count} tokens")
    assert count < 400, f"{name} entrypoints exceed the 399-token budget"

required = {"Targeted loading", "Safety and authorization", "Temporary workspace and retention"}
missing = required - set(re.findall(r"^## (.+)$", documents[ENTRY], re.MULTILINE))
assert not missing, f"missing AGENTS.md headings: {sorted(missing)}"

routes = set()
links = re.compile(r"(!?)\[[^\]\n]*\](?:\(\s*|:\s+)(<[^>\n]+>|[^\s)]+)")
for source, text in documents.items():
    for image, href in links.findall(text):
        url = urlsplit(href.strip("<>"))
        if url.scheme or url.netloc or not url.path:
            continue
        target = (source.parent / unquote(url.path)).resolve()
        assert target == ENTRY or target.is_relative_to(KIT), f"{source}: link outside kit: {href}"
        assert target.is_file(), f"{source}: missing target: {href}"
        if source == INDEX and not image:
            routes.add(target)

expected = set(KIT.glob("rules/*.md")) | set(KIT.glob("skills/*/SKILL.md"))
missing = expected - {INDEX} - routes
assert not missing, f"missing routes in {INDEX}: {sorted(missing)}"
print(f"Checked {len(documents)} Markdown files and {len(expected) - 1} routes")
