"""Check the standalone Agent Rules Kit from the root of its source tree."""

import re
from pathlib import Path
from urllib.parse import unquote, urlsplit

import tiktoken
from markdown_it import MarkdownIt

ROOT = Path.cwd()
ENTRY = ROOT / "AGENTS.md"
KIT = ROOT / ".agents"
INDEX = KIT / "rules/index.md"
LICENSE = ROOT / "LICENSE"
COPY = KIT / "LICENSE.agent-rules-kit"


def check_payload():
    for path in (ENTRY, KIT, LICENSE, *KIT.rglob("*")):
        assert not path.is_symlink(), f"symlink in kit: {path}"
    assert (
        LICENSE.is_file()
        and COPY.is_file()
        and LICENSE.read_bytes() == COPY.read_bytes()
    ), "missing or mismatched license"
    for name in ("o200k_base", "cl100k_base"):
        encoding = tiktoken.get_encoding(name)
        count = sum(
            len(encoding.encode_ordinary(path.read_text())) for path in (ENTRY, INDEX)
        )
        print(f"{name}: {count} tokens")
        assert count < 400, f"{name} entrypoints exceed the 399-token budget"


def parse_document(parser, path):
    # Parse links as Markdown so code spans, fences and reference links work.
    anchors = set()
    links = []
    tokens = parser.parse(path.read_text())
    for i, token in enumerate(tokens):
        if token.type != "inline":
            continue
        if tokens[i - 1].type == "heading_open":
            text = "".join(
                child.content
                for child in token.children
                if child.type in {"text", "code_inline"}
            )
            base = re.sub(r"[^\w -]", "", text.lower()).replace(" ", "-")
            slug = base
            suffix = 0
            while slug in anchors:
                suffix += 1
                slug = f"{base}-{suffix}"
            anchors.add(slug)
        for child in token.children:
            if child.type == "link_open":
                links.append((child.attrGet("href"), True))
            elif child.type == "image":
                links.append((child.attrGet("src"), False))
    return anchors, links


def check_links():
    parser = MarkdownIt("commonmark").enable("table")
    documents = {
        path: parse_document(parser, path) for path in (ENTRY, *KIT.rglob("*.md"))
    }
    required = {
        "targeted-loading",
        "safety-and-authorization",
        "temporary-workspace-and-retention",
    }
    missing = required - documents[ENTRY][0]
    assert not missing, f"missing AGENTS.md anchors: {sorted(missing)}"

    routes = set()
    for source, (_, links) in documents.items():
        for href, is_link in links:
            url = urlsplit(href)
            if url.scheme or url.netloc:
                continue
            target = (
                (source.parent / unquote(url.path)).resolve() if url.path else source
            )
            assert target == ENTRY or target.is_relative_to(KIT), (
                f"{source}: link outside kit: {href}"
            )
            assert target.exists(), f"{source}: missing target: {href}"
            if url.fragment and target in documents:
                assert unquote(url.fragment) in documents[target][0], (
                    f"{source}: missing anchor: {href}"
                )
            if source == INDEX and is_link:
                routes.add(target)

    expected = set(KIT.glob("rules/*.md")) | set(KIT.glob("skills/*/SKILL.md"))
    missing = expected - {INDEX} - routes
    assert not missing, f"missing routes in {INDEX}: {sorted(missing)}"
    print(f"Checked {len(documents)} Markdown files and {len(expected) - 1} routes")


if __name__ == "__main__":
    check_payload()
    check_links()
