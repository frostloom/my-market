#!/usr/bin/env python3
"""Hoist the blocks every atlas page repeats into one copy.

The atlas is a single HTML file holding twelve pages as base64 in a JSON
array. Each page is a complete standalone document, so each carries the same
runtime, the same fonts and the same chrome — 866 KiB of identical bytes
twelve times over, which base64 then inflates by a third.

This rewrites the file in place: a block whose bytes are identical in every
page moves to one table, and each page keeps an HTML comment naming it. The
outer loader puts the bytes back before handing a page to the iframe, so the
decoded page is byte-for-byte what it was. Nothing about a page's rendering
changes — this only stops the same bytes being stored twelve times.

    python3 tools/atlas-dedupe.py docs/architecture/my-market-final-atlas.html
    python3 tools/atlas-dedupe.py --check docs/architecture/my-market-final-atlas.html

`--check` exits non-zero if any block is still repeated, so a regenerated
atlas that quietly reintroduces the duplication fails instead of passing.
"""

import argparse
import base64
import hashlib
import json
import re
import sys
from pathlib import Path

COLLECTION = re.compile(
    rb'<script id="collection-data" type="application/json">([\s\S]*?)</script>')
BLOCK = re.compile(rb'<(script|style)([^>]*)>([\s\S]*?)</\1>')
PLACEHOLDER = "<!--archify-shared:{key}-->"
PLACEHOLDER_RE = re.compile(r"<!--archify-shared:(shared-[0-9a-f]{16})-->")


def _pages(data):
    return [(item["id"], base64.b64decode(item["html"])) for item in data]


def _shared_hashes(pages):
    """Block hashes stored, byte for byte, in more than one page.

    Two pages and twelve pages are the same problem — the bytes exist twice.
    Hoisting a block only some pages share costs nothing (the table is per
    file) and keeps the invariant simple: no block is stored twice.
    """
    counts = {}
    for _, raw in pages:
        seen = set()
        for match in BLOCK.finditer(raw):
            digest = hashlib.sha256(match.group(0)).hexdigest()
            if digest in seen:
                continue
            seen.add(digest)
            counts[digest] = counts.get(digest, 0) + 1
    return {digest for digest, count in counts.items() if count > 1}


def _encode(item, page_bytes):
    return dict(item, html=base64.b64encode(page_bytes).decode("ascii"))


def dedupe(path):
    """Return (new_bytes, removed_decoded_bytes) or (None, 0) if already shared."""
    raw = path.read_bytes()
    match = COLLECTION.search(raw)
    if match is None:
        raise SystemExit(f"{path}: no collection-data block")
    data = json.loads(match.group(1))
    if isinstance(data, dict) and "pages" in data:
        return None, 0  # already in the shared shape
    pages = _pages(data)
    shared = _shared_hashes(pages)
    if not shared:
        return None, 0

    keys = {digest: "shared-" + digest[:16] for digest in sorted(shared)}
    table, seen = [], set()
    for _, page in pages:
        for block in BLOCK.finditer(page):
            digest = hashlib.sha256(block.group(0)).hexdigest()
            if digest in shared and digest not in seen:
                seen.add(digest)
                table.append([keys[digest], block.group(0).decode("utf-8")])

    def swap(block):
        digest = hashlib.sha256(block.group(0)).hexdigest()
        if digest not in shared:
            return block.group(0)
        return PLACEHOLDER.format(key=keys[digest]).encode("utf-8")

    before = sum(len(page) for _, page in pages)
    rewritten = [(item, BLOCK.sub(swap, page)) for item, (_, page) in zip(data, pages)]
    payload = json.dumps(
        {"shared": table,
         "pages": [_encode(item, page) for item, page in rewritten]},
        ensure_ascii=False, separators=(",", ":")).encode("utf-8")
    payload = _inline_safe(payload)
    out = raw[:match.start(1)] + payload + raw[match.end(1):]
    after = sum(len(page) for _, page in rewritten)
    return out, before - after


def _inline_safe(payload):
    """Keep the JSON from closing the script element that carries it.

    The table lives inside `collection-data`, a `<script type="application/
    json">`. An HTML parser ends that element at the first `</script` in its
    text, whatever the JSON means, and `<!--` moves it into a state where the
    closing tag behaves differently. Both sequences are therefore written with
    JSON escapes that decode back to the original characters — `\\/` for `/`
    and `\\u003c` for `<` — so `JSON.parse` and `json.loads` return the bytes
    that were authored. Only the two risky sequences are touched; nothing else
    in the document is rewritten.
    """
    return (payload.replace(b"</script", b"<\\/script")
                   .replace(b"<!--", b"\\u003c!--"))


def hydrate(page_html, table):
    """Undo the placeholders; the result is the page as originally authored."""
    def restore(match):
        key = match.group(1)
        if key not in table:
            raise SystemExit(f"atlas: page names a shared block that is not in the table: {key}")
        return table[key]
    return PLACEHOLDER_RE.sub(restore, page_html)


def check(path):
    """Fail if the file still stores a block that more than one page repeats.

    The stored pages are the authority: a block that appears in two of them is
    stored twice, however it is named. Hydration is checked separately — every
    placeholder must resolve, or the page would render with a hole in it.
    """
    raw = path.read_bytes()
    match = COLLECTION.search(raw)
    if match is None:
        raise SystemExit(f"{path}: no collection-data block")
    data = json.loads(match.group(1))
    if not isinstance(data, dict) or "pages" not in data:
        raise SystemExit(f"{path}: pages are not deduplicated (collection-data is still a list)")
    table = dict(data["shared"])
    table_hashes = {hashlib.sha256(text.encode("utf-8")).hexdigest() for text in table.values()}
    counts = {}
    inlined = []
    for item in data["pages"]:
        page = base64.b64decode(item["html"]).decode("utf-8")
        for placeholder in PLACEHOLDER_RE.finditer(page):
            if placeholder.group(1) not in table:
                raise SystemExit(f"{path}: {item['id']} names a missing shared block")
        seen = set()
        for block in BLOCK.finditer(page.encode("utf-8")):
            digest = hashlib.sha256(block.group(0)).hexdigest()
            if digest in seen:
                continue
            seen.add(digest)
            counts[digest] = counts.get(digest, 0) + 1
            # The table already stores these bytes, so finding them written out
            # in a page is duplication even if this is the only such page.
            if digest in table_hashes:
                inlined.append(item["id"])
    repeated = sum(1 for count in counts.values() if count > 1)
    if repeated or inlined:
        raise SystemExit(
            f"{path}: {repeated} shared blocks are stored in more than one page"
            + (f"; {len(inlined)} are also written out in full ({', '.join(sorted(set(inlined)))})"
               if inlined else ""))


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--check", action="store_true")
    parser.add_argument("path", type=Path)
    args = parser.parse_args(argv)
    if args.check:
        check(args.path)
        print(f"{args.path}: deduplicated")
        return 0
    out, saved = dedupe(args.path)
    if out is None:
        print(f"{args.path}: already deduplicated")
        return 0
    args.path.write_bytes(out)
    print(f"{args.path}: {saved / 1048576:.2f} MiB of repeated decoded bytes hoisted "
          f"({args.path.stat().st_size / 1048576:.2f} MiB on disk)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
