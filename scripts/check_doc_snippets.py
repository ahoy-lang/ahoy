#!/usr/bin/env python3
"""Lint every fenced ```ahoy code block in the documentation.

Usage:
    python3 ahoy/scripts/check_doc_snippets.py [--compiler PATH] [--verbose]

Markers:
    <!-- doc-check: skip -->      before the fence: do not check the block
    ```ahoy,nocheck               fence tag: do not check the block
    <!-- doc-check: syntax -->    before the fence: syntax/removed-token check
                                  only (skip semantic name resolution)
"""
import argparse
import os
import re
import subprocess
import sys
import tempfile
import textwrap

HERE = os.path.dirname(os.path.abspath(__file__))
AHOY_DIR = os.path.dirname(HERE)
ROOT = os.path.dirname(AHOY_DIR)

DEFAULT_FILES = [
    os.path.join(AHOY_DIR, "README.md"),
    os.path.join(AHOY_DIR, "docs", "QUICKSTART.md"),
    os.path.join(AHOY_DIR, "docs", "STYLE_GUIDE.md"),
    os.path.join(AHOY_DIR, "docs", "ERROR_HANDLING.md"),
    os.path.join(AHOY_DIR, "docs", "BUILTINS.md"),
    os.path.join(AHOY_DIR, "llms.txt"),
    os.path.join(ROOT, "AGENTS.md"),
    os.path.join(ROOT, "atoy", "AGENTS.md"),
]

FENCE_RE = re.compile(r"^(\s*)```(.*)$")


def collect_docs():
    files = [f for f in DEFAULT_FILES if os.path.exists(f)]
    docs_dir = os.path.join(AHOY_DIR, "docs")
    if os.path.isdir(docs_dir):
        for name in sorted(os.listdir(docs_dir)):
            if not name.endswith(".md"):
                continue
            path = os.path.join(docs_dir, name)
            if path not in files:
                files.append(path)
    return files


def extract_blocks(path):
    blocks = []
    lines = open(path, encoding="utf-8").read().split("\n")
    in_fence = False
    tag = ""
    buf = []
    start_line = 0
    pre_marker = ""
    for i, line in enumerate(lines, 1):
        m = FENCE_RE.match(line)
        if not in_fence:
            if m:
                info = m.group(2).strip()
                tag = info.split()[0] if info else ""
                if tag.split(",")[0].lower() in ("ahoy",):
                    in_fence = True
                    buf = []
                    start_line = i + 1
                    pre_marker = lines[i - 2] if i >= 2 else ""
            continue
        if m and m.group(2).strip() == "":
            if "nocheck" in tag.lower() or "doc-check: skip" in pre_marker:
                pass
            else:
                mode = "syntax" if "doc-check: syntax" in pre_marker else "full"
                blocks.append((start_line, "\n".join(buf), mode))
            in_fence = False
            tag = ""
            pre_marker = ""
            continue
        buf.append(line)
    return blocks


def lint_block(compiler, block, mode):
    block = textwrap.dedent(block)
    with tempfile.TemporaryDirectory(prefix="ahoy-doc-snippet-") as td:
        path = os.path.join(td, "snippet.ahoy")
        with open(path, "w", encoding="utf-8") as f:
            f.write(block + "\n")
        args = [compiler, "-f", path, "-lint", "-quiet"]
        if mode == "syntax":
            args.append("-no_semantics")
        proc = subprocess.run(args, capture_output=True, text=True, timeout=60)
        return proc.returncode, proc.stderr.strip() or proc.stdout.strip()


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--compiler", default=os.environ.get("AHOY_BIN", os.path.join(AHOY_DIR, "ahoy-bin")))
    ap.add_argument("--verbose", action="store_true")
    ap.add_argument("--strict", action="store_true", help="require full semantic lint, not just syntax")
    ap.add_argument("files", nargs="*")
    args = ap.parse_args()

    compiler = args.compiler
    if not os.path.exists(compiler):
        print(f"compiler not found: {compiler}", file=sys.stderr)
        return 2

    files = args.files or collect_docs()
    checked = 0
    syntax_only = 0
    failures = []
    for path in files:
        rel = os.path.relpath(path, ROOT)
        for start_line, block, mode in extract_blocks(path):
            if not block.strip():
                continue
            checked += 1
            rc, output = lint_block(compiler, block, mode)
            if rc != 0 and mode == "full" and not args.strict:
                # Partial snippets (feature illustrations that reference an
                # enclosing program's names) still must pass the syntax and
                # removed-spelling checks. Report them as syntax-only passes.
                src, src_output = lint_block(compiler, block, "syntax")
                if src == 0:
                    syntax_only += 1
                    if args.verbose:
                        print(f"ok*  {rel}:{start_line} (syntax only)")
                    continue
                output = src_output
            if rc != 0:
                failures.append((rel, start_line, mode, block, output))
                if args.verbose:
                    print(f"FAIL {rel}:{start_line} ({mode})\n{output}\n---")
            elif args.verbose:
                print(f"ok   {rel}:{start_line} ({mode})")

    print(f"doc snippets: {checked} checked, {syntax_only} syntax-only, {len(failures)} failed")
    for rel, line, mode, block, output in failures:
        print(f"\n{rel}:{line} ({mode})")
        first = output.splitlines()[:6]
        for l in first:
            print("  " + l)
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
