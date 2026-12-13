#!/usr/bin/env python3
"""evidence_bundle.py — one `refs/notes/release-gate` note, many tags.

A git note is keyed by the *object*, and a note slot holds one blob. Two release tags can
point at the same commit (re-cutting a tag after a publish failed, or one release shipped
under two names — doc/304 E188), so a note that holds "the report" would silently be
overwritten by the second tag and the first tag would lose its evidence. The note
therefore holds a bundle keyed by tag:

    {"schema": "rgx.release-gate.evidence.v1",
     "by_tag": {"v0.7.5": {"report": {...the gate's summary.json...}}}}

`report-verify.sh` keeps judging the *report*, unchanged; this module only moves it in and
out of the bundle. Used by `scripts/release/tag-push.sh` (put) and
`scripts/release-gate/tag-evidence.sh` (get).

Usage
  evidence_bundle.py put --file NOTE --tag vX.Y.Z --report SUMMARY.json [--replace-file]
  evidence_bundle.py get --file NOTE --tag vX.Y.Z [--out REPORT.json]
  evidence_bundle.py tags --file NOTE

Exit: 0 ok; 1 refused (one `NO:` line — the bundle cannot answer); 2 usage.
"""
import json
import os
import sys

SCHEMA = "rgx.release-gate.evidence.v1"


def usage(message):
    sys.stderr.write("evidence_bundle: %s\n" % message)
    sys.exit(2)


def load(path):
    """The bundle at path; an absent file is an empty bundle (a first note)."""
    try:
        with open(path, encoding="utf-8") as handle:
            doc = json.load(handle)
    except FileNotFoundError:
        return {"schema": SCHEMA, "by_tag": {}}
    except Exception as exc:
        sys.stdout.write("NO: %s is not a JSON bundle (%s)\n" % (path, exc))
        sys.exit(1)
    if not isinstance(doc, dict) or doc.get("schema") != SCHEMA:
        sys.stdout.write("NO: %s has schema %r, not %r — this note is not evidence\n"
                         % (path, doc.get("schema") if isinstance(doc, dict) else None, SCHEMA))
        sys.exit(1)
    if not isinstance(doc.get("by_tag"), dict):
        sys.stdout.write("NO: %s carries no by_tag map\n" % path)
        sys.exit(1)
    return doc


def main(argv):
    args = list(argv)
    if not args:
        usage("no subcommand")
    command = args.pop(0)
    opts = {}
    while args:
        key = args.pop(0)
        if key not in ("--file", "--tag", "--report", "--out"):
            usage("unknown option %s" % key)
        if not args:
            usage("%s needs a value" % key)
        opts[key] = args.pop(0)

    if "--file" not in opts:
        usage("--file is required")
    path = opts["--file"]
    tag = opts.get("--tag", "")
    if command in ("put", "get") and not tag:
        usage("%s needs --tag" % command)

    if command == "put":
        if "--report" not in opts:
            usage("put needs --report")
        try:
            with open(opts["--report"], encoding="utf-8") as handle:
                report = json.load(handle)
        except Exception as exc:
            sys.stdout.write("NO: cannot read %s as the report (%s)\n" % (opts["--report"], exc))
            return 1
        fresh = not os.path.exists(path) or os.path.getsize(path) == 0
        bundle = {"schema": SCHEMA, "by_tag": {}} if fresh else load(path)
        bundle["by_tag"][tag] = {"report": report}
        with open(path, "w", encoding="utf-8") as handle:
            json.dump(bundle, handle, indent=1, sort_keys=True)
            handle.write("\n")
        print("ok: %s now carries evidence for %s (%d tag(s))"
              % (path, tag, len(bundle["by_tag"])))
        return 0

    if command == "get":
        bundle = load(path)
        entry = bundle["by_tag"].get(tag)
        if not isinstance(entry, dict) or not isinstance(entry.get("report"), dict):
            others = ", ".join(sorted(bundle["by_tag"])) or "nothing"
            sys.stdout.write("NO: refs/notes/release-gate carries no evidence for %s "
                             "(it speaks for: %s)\n" % (tag, others))
            return 1
        if "--out" in opts:
            with open(opts["--out"], "w", encoding="utf-8") as handle:
                json.dump(entry["report"], handle, indent=1, sort_keys=True)
                handle.write("\n")
            return 0
        json.dump(entry["report"], sys.stdout, indent=1, sort_keys=True)
        sys.stdout.write("\n")
        return 0

    if command == "tags":
        bundle = load(path)
        for name in sorted(bundle["by_tag"]):
            print(name)
        return 0

    usage("unknown subcommand %s" % command)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
