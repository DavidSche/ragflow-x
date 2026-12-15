#!/usr/bin/env python3
"""ledger-digest — the predicate the ten ledger rows defer by (manual §11.3 P3).

The rows s13/s14/s15/s17/s18/s19/s21/s23/s24/s37 judge the evaluation ledgers
(`doc/develop/301`, `304`, `305`, `321`, `doc/specification/00`, the develop index) and the
annotation tools against documents in `doc/`, and `.gitignore` keeps almost all of `doc/`
out of the index. So the half of their input that changes most often is invisible to
`git diff <base>..HEAD`: a by-need rule written on git alone would defer them forever, and a
row that never runs is not evidence. This script fingerprints the document half directly.

Two subcommands:

  digest <spec>...
      Print `<items>\t<digest>` for the resolved file set. `<digest>` is `sha256:<hex>`
      over (path, bytes) of every file in sorted path order — the path is in the digest, so
      a rename is a change. `none` when the set resolves to nothing, which the gate reads as
      "cannot prove this input, so do not defer on it".

  witness <row> <digest> [--dir D] [--exclude PATH] [--allow-status ...]
      Print the `summary.json` of the newest earlier gate report in `D` (default `tmp`) in
      which <row> passed (or was REUSED) with exactly this digest, and exit 0. Exit 1 when
      there is none: a run with no witness is a run that must actually happen.

A spec is `f:<path>` (one file), `d:<dir>` (recursive) or `g:<glob>`. A spec that matches
nothing is not an error — it makes the set smaller, and a set this run cannot reproduce is
one the gate refuses to defer on.
"""

import glob as globmod
import hashlib
import json
import os
import sys

PASSING = ("PASS", "REUSED")


def fail(msg, code=2):
    sys.stderr.write("ledger-digest: %s\n" % msg)
    raise SystemExit(code)


def resolve(specs):
    """Expand f:/d:/g: specs into a sorted, de-duplicated list of repo-relative paths."""
    out = set()
    for spec in specs:
        kind, sep, arg = spec.partition(":")
        if not sep or not arg:
            fail("bad spec %r (expected f:<path>, d:<dir> or g:<glob>)" % spec)
        if kind == "f":
            if os.path.isfile(arg):
                out.add(arg)
        elif kind == "d":
            for root, dirs, files in os.walk(arg):
                dirs.sort()
                for name in files:
                    out.add(os.path.join(root, name))
        elif kind == "g":
            for path in globmod.glob(arg):
                if os.path.isfile(path):
                    out.add(path)
        else:
            fail("bad spec %r (expected f:<path>, d:<dir> or g:<glob>)" % spec)
    return sorted(p.replace(os.sep, "/") for p in out)


def digest_of(files):
    h = hashlib.sha256()
    for path in files:
        h.update(path.encode("utf-8") + b"\0")
        with open(path, "rb") as fh:
            for chunk in iter(lambda: fh.read(1 << 20), b""):
                h.update(chunk)
        h.update(b"\0")
    return h.hexdigest()


def cmd_digest(argv):
    files = resolve(argv)
    if not files:
        print("0\tnone")
        return 0
    print("%d\tsha256:%s" % (len(files), digest_of(files)))
    return 0


def report_paths(directory):
    """Only `D/summary.json` and `D/*/summary.json`: a gate report is one directory deep,
    and walking further would descend into the clones s22/s24 build under tmp/."""
    found = globmod.glob(os.path.join(directory, "summary.json"))
    found += globmod.glob(os.path.join(directory, "*", "summary.json"))
    ranked = []
    for path in found:
        try:
            ranked.append((os.path.getmtime(path), path))
        except OSError:
            continue
    ranked.sort(reverse=True)
    return [path for _, path in ranked]


def cmd_witness(argv):
    directory = "tmp"
    exclude = None
    allowed = PASSING
    positional = []
    i = 0
    while i < len(argv):
        arg = argv[i]
        if arg == "--dir":
            i += 1
            directory = argv[i]
        elif arg == "--exclude":
            i += 1
            exclude = argv[i]
        elif arg == "--allow-status":
            i += 1
            allowed = tuple(s.strip() for s in argv[i].split(",") if s.strip())
        else:
            positional.append(arg)
        i += 1
    if len(positional) != 2:
        fail("witness needs <row> <digest>")
    row, digest = positional
    exclude_abs = os.path.abspath(exclude) if exclude else None
    for path in report_paths(directory):
        if exclude_abs and os.path.abspath(path) == exclude_abs:
            continue
        try:
            with open(path, encoding="utf-8") as fh:
                doc = json.load(fh)
        except (OSError, ValueError):
            continue
        inputs = doc.get("ledger_inputs")
        if not isinstance(inputs, dict):
            continue
        entry = inputs.get(row)
        if not isinstance(entry, dict) or entry.get("digest") != digest:
            continue
        for check in doc.get("checks") or []:
            if check.get("id") == row and check.get("status") in allowed:
                print(path.replace(os.sep, "/"))
                return 0
    return 1


def main(argv):
    if not argv:
        fail("usage: ledger-digest.py digest <spec>... | witness <row> <digest> [--dir D]")
    command, rest = argv[0], argv[1:]
    if command == "digest":
        return cmd_digest(rest)
    if command == "witness":
        return cmd_witness(rest)
    if command == "--selftest":
        return selftest()
    fail("unknown subcommand %r (expected digest or witness, or --selftest)" % command)


# ---- selftest -----------------------------------------------------------
# Every case below is a way the predicate can lie *quietly*, which is the only direction
# that matters here: a wrong "unchanged" defers ten rows forever, a wrong "changed" costs
# them their seconds and nothing else.
def selftest():
    import contextlib
    import io
    import shutil
    import tempfile

    cases = []
    failures = []

    def record(name, got, want):
        cases.append(name)
        if got != want:
            failures.append("%s: wanted %r, got %r" % (name, want, got))
            print("FAIL  %s" % name)
        else:
            print("ok      %s" % name)

    def value(name, want, fn):
        try:
            record(name, fn(), want)
        except SystemExit as exc:
            record(name, exc.code, want)

    def run(name, want, fn, want_out=None):
        buf = io.StringIO()
        try:
            with contextlib.redirect_stdout(buf):
                fn()
            rc = 0
        except SystemExit as exc:
            rc = exc.code if isinstance(exc.code, int) else 1
        out = buf.getvalue()
        if want_out is not None:
            record(name, (rc, out.strip().split("\t")[0] if out.strip() else ""),
                   (want, want_out))
        else:
            record(name, rc, want)

    def digest(*specs):
        return cmd_digest(list(specs))

    def one(*specs):
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            cmd_digest(list(specs))
        return buf.getvalue().strip().split("\t")[1]

    def printed(*specs):
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            cmd_digest(list(specs))
        return buf.getvalue().strip()

    def witness_out(*args):
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            rc = cmd_witness(list(args))
        return (rc, buf.getvalue().strip())

    tmp = tempfile.mkdtemp(prefix="ledger-digest-")
    here = os.getcwd()
    try:
        os.chdir(tmp)
        os.makedirs("d/sub")
        with open("d/a.md", "w", encoding="utf-8") as fh:
            fh.write("alpha\n")
        with open("d/sub/b.md", "w", encoding="utf-8") as fh:
            fh.write("beta\n")
        first = one("d:d")

        # 1. A spec set resolves to what it names, and the digest is reproducible.
        run("d: counts the files it walks", 0, lambda: digest("d:d"), "2")
        value("the same bytes print the same digest", "2\tsha256:" + first[7:],
              lambda: printed("d:d"))
        # 2. A path is part of the fingerprint: a rename counts, and so does a swap of two
        #    files' contents (same bytes, different places).
        os.rename("d/a.md", "d/c.md")
        renamed = one("d:d")
        os.rename("d/c.md", "d/a.md")
        value("a rename is a change", True, lambda: renamed != first)
        a = open("d/a.md", "rb").read()
        b = open("d/sub/b.md", "rb").read()
        open("d/a.md", "wb").write(b)
        open("d/sub/b.md", "wb").write(a)
        value("swapping two files is a change", True, lambda: one("d:d") != first)
        open("d/a.md", "wb").write(a)
        open("d/sub/b.md", "wb").write(b)
        value("putting them back restores the digest", first, lambda: one("d:d"))
        # 3. mtime is not part of it: a restored file is unchanged however new it looks.
        os.utime("d/a.md", None)
        value("a touched mtime is not a change", first, lambda: one("d:d"))
        # 4. A byte is.
        with open("d/sub/b.md", "a", encoding="utf-8") as fh:
            fh.write("x")
        value("one added byte is a change", True, lambda: one("d:d") != first)
        with open("d/sub/b.md", "wb") as fh:
            fh.write(b)
        # 5. Nothing resolved is not a fingerprint: the gate must not defer on it.
        run("an empty set is 'none', not a digest", 0,
            lambda: digest("d:absent", "g:d/*.nope"), "0")
        value("an empty set prints none, not a digest of nothing", "0\tnone",
              lambda: printed("d:absent", "g:d/*.nope"))
        # 6. Two globs that together name the set equal the directory.
        value("globs that name the same files agree", first,
              lambda: one("g:d/*.md", "g:d/sub/*.md"))
        # 7. A spec the tool cannot read is a usage error, never an empty set.
        run("a spec with no kind is exit 2", 2, lambda: digest("d", "d:d"))

        # 8. The witness: the newest report that judged this exact fingerprint, and only that.
        os.makedirs("reports/old")
        os.makedirs("reports/new")

        def write_report(path, digest_value, status):
            doc = {"ledger_inputs": {"s37.develop-index": {"items": 2, "digest": digest_value}},
                   "checks": [{"id": "s37.develop-index", "status": status}]}
            with open(path, "w", encoding="utf-8") as fh:
                json.dump(doc, fh)

        write_report("reports/old/summary.json", first, "PASS")
        write_report("reports/new/summary.json", first, "FAIL")
        value("a PASS witness on this fingerprint is found",
              (0, "reports/old/summary.json"),
              lambda: witness_out("s37.develop-index", first, "--dir", "reports"))
        value("a different fingerprint has no witness", (1, ""),
              lambda: witness_out("s37.develop-index", "sha256:" + "0" * 64, "--dir", "reports"))
        value("a row the report did not fingerprint has no witness", (1, ""),
              lambda: witness_out("s13.assurance-gold", first, "--dir", "reports"))
        value("--exclude keeps a run from witnessing itself",
              (0, "reports/old/summary.json"),
              lambda: witness_out("s37.develop-index", first, "--dir", "reports",
                                  "--exclude", "reports/new/summary.json"))
        value("an absent report directory has no witness", (1, ""),
              lambda: witness_out("s37.develop-index", first, "--dir", "absent"))
        os.remove("reports/old/summary.json")
        value("a FAIL report is not a witness", (1, ""),
              lambda: witness_out("s37.develop-index", first, "--dir", "reports"))
        os.remove("reports/new/summary.json")
        value("an empty report directory has no witness", (1, ""),
              lambda: witness_out("s37.develop-index", first, "--dir", "reports"))
    finally:
        os.chdir(here)
        shutil.rmtree(tmp, ignore_errors=True)

    if failures:
        for line in failures:
            sys.stderr.write("ledger-digest selftest: %s\n" % line)
        print("selftest: %d case(s), %d FAILED" % (len(cases), len(failures)))
        return 1
    print("selftest: %d cases, all as expected" % len(cases))
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
