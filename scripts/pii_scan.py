#!/usr/bin/env python3
"""Scan the repo (or given files) for personal data before release.

Patterns live OUTSIDE the repo's tracked files, because the list of
things to look for is itself personal data:

  .pii-patterns          (gitignored) one regex per line, # comments
  $PII_PATTERNS          (CI) the same content in an env var/secret

Every tracked file is scanned unless paths are given. Exit status 1 if
anything matches, so it can gate a release in CI or pre-commit. Matches
print as file:line:pattern-number and never echo the matched text, so
the scan output itself doesn't leak what it found.

Usage:
  scripts/pii_scan.py                 # all tracked files
  scripts/pii_scan.py path [path...]  # specific files (pre-commit)
  scripts/pii_scan.py --summary       # counts per file only
  scripts/pii_scan.py --release       # skip paths in .release-exclude
                                      # (private-only files that never ship)
"""
import fnmatch
import os
import re
import subprocess
import sys

ROOT = subprocess.run(["git", "rev-parse", "--show-toplevel"], capture_output=True, text=True).stdout.strip() or "."
SKIP_SUFFIXES = (".png", ".jpg", ".jpeg", ".gif", ".ico", ".woff", ".woff2", ".pdf", ".zip")


def load_patterns():
    raw = os.environ.get("PII_PATTERNS")
    if raw is None:
        path = os.path.join(ROOT, ".pii-patterns")
        if not os.path.exists(path):
            sys.stderr.write("pii-scan: no .pii-patterns file and no $PII_PATTERNS; nothing to check.\n"
                             "  Copy .pii-patterns.example to .pii-patterns and fill it in.\n")
            sys.exit(2)
        raw = open(path, encoding="utf-8").read()
    pats = []
    for line in raw.splitlines():
        line = line.strip()
        if line and not line.startswith("#"):
            pats.append(re.compile(line, re.IGNORECASE))
    return pats


def release_excludes():
    path = os.path.join(ROOT, ".release-exclude")
    if not os.path.exists(path):
        return []
    return [l.strip() for l in open(path, encoding="utf-8") if l.strip() and not l.startswith("#")]


def files(args, release):
    if args:
        return args
    out = subprocess.run(["git", "ls-files"], capture_output=True, text=True, cwd=ROOT).stdout.split("\n")
    excl = release_excludes() if release else []
    return [os.path.join(ROOT, f) for f in out if f and not any(fnmatch.fnmatch(f, g) for g in excl)]


def main():
    args = [a for a in sys.argv[1:] if not a.startswith("--")]
    summary = "--summary" in sys.argv
    release = "--release" in sys.argv
    pats = load_patterns()
    hits = {}
    for f in files(args, release):
        if f.endswith(SKIP_SUFFIXES) or os.path.basename(f) in (".pii-patterns", ".pii-patterns.example"):
            continue
        try:
            text = open(f, encoding="utf-8", errors="ignore").read()
        except (IsADirectoryError, FileNotFoundError):
            continue
        for n, line in enumerate(text.splitlines(), 1):
            for i, p in enumerate(pats, 1):
                if p.search(line):
                    hits.setdefault(os.path.relpath(f, ROOT), []).append((n, i))
    if not hits:
        print("pii-scan: clean")
        return 0
    total = sum(len(v) for v in hits.values())
    for f in sorted(hits, key=lambda k: -len(hits[k])):
        if summary:
            print(f"{len(hits[f]):5d}  {f}")
        else:
            for n, i in hits[f]:
                print(f"{f}:{n}: matches pattern #{i}")
    print(f"pii-scan: {total} match(es) in {len(hits)} file(s)", file=sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main())
