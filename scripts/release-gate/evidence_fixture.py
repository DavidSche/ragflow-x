#!/usr/bin/env python3
"""evidence_fixture.py — a release-gate report shaped like the real one, for selftests.

`report-verify.sh`, `tag-evidence.sh` and `tag-provenance.sh` all have to be tested on
reports that look like the thing `scripts/release-gate.sh` writes: every row required and
PASS, counts that agree with the row list, a `--tier all` version, `releasable: true`, a
clean tree, a fresh timestamp. One generator keeps those three selftests from drifting
apart — and keeps the fixtures honest: nothing here is a stub that only satisfies the
minimum, so `--min-checks`, the verdict/row agreement and the tier check are all really
exercised.

Usage
  evidence_fixture.py --out PATH --rev SHA --version vX.Y.Z [--tier all|static]
                      [--releasable true|false] [--rows 65] [--ci true|false]

Exit 0 on success, 2 on usage.
"""
import argparse
import json
from datetime import datetime, timezone


def main(argv):
    ap = argparse.ArgumentParser(add_help=True)
    ap.add_argument("--out", required=True)
    ap.add_argument("--rev", required=True)
    ap.add_argument("--version", required=True)
    ap.add_argument("--tier", default="all", choices=("all", "static", "build", "live"))
    ap.add_argument("--releasable", default="true", choices=("true", "false"))
    ap.add_argument("--rows", type=int, default=65)
    ap.add_argument("--ci", default="false", choices=("true", "false"))
    ap.add_argument("--dirty", default="false", choices=("true", "false"))
    args = ap.parse_args(argv)
    if args.rows < 1:
        ap.error("--rows must be at least 1")

    checks = [
        {
            "id": "s%02d.fixture" % i,
            "tier": args.tier,
            "required": True,
            "status": "PASS",
            "seconds": 0,
            "note": "fixture row %d" % i,
        }
        for i in range(1, args.rows + 1)
    ]
    doc = {
        "schema": "rgx.release-gate.v1",
        "verdict": "PASS",
        "tier": args.tier,
        "profile": "release",
        "version": args.version,
        "releasable": args.releasable == "true",
        "ci": args.ci == "true",
        "finished_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "git": {
            "rev": args.rev,
            "short": args.rev[:12],
            "branch": "main",
            "tag": None,
            "dirty": args.dirty == "true",
            "dirty_files": 0,
        },
        "required_total": len(checks),
        "required_passed": len(checks),
        "checks": checks,
        "exit_code": 0,
    }
    with open(args.out, "w", encoding="utf-8") as handle:
        json.dump(doc, handle)
    return 0


if __name__ == "__main__":
    raise SystemExit(main(__import__("sys").argv[1:]))
