#!/usr/bin/env python3
"""Stdlib unit tests for backup-restore/rgx_backup.py (run in the E4 drill)."""

from __future__ import annotations

import json
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
TOOL = ROOT / "rgx_backup.py"
sys.path.insert(0, str(ROOT))
import rgx_backup  # noqa: E402


class BackupRestoreTests(unittest.TestCase):
    def setUp(self) -> None:
        self.work = Path(tempfile.mkdtemp(prefix="rgx-backup-test-"))
        self.db = self.work / "source.db"
        self._make_db(self.db)
        self.engine = self.work / "engine"
        self.objects = self.work / "objects"
        self.config = self.work / "config"
        for d in (self.engine, self.objects, self.config):
            d.mkdir(parents=True)
        (self.engine / "metadata.json").write_text('{"engine":"ragflow","version":"1.0.0"}', encoding="utf-8")
        (self.objects / "doc.txt").write_text("attendance policy requires approval\n", encoding="utf-8")
        (self.config / "config.yaml").write_text("database:\n  driver: sqlite\n", encoding="utf-8")
        (self.config / "secret.env").write_text("API_TOKEN=not-a-real-secret\n", encoding="utf-8")

    def tearDown(self) -> None:
        shutil.rmtree(self.work, ignore_errors=True)

    def _make_db(self, path: Path) -> None:
        conn = sqlite3.connect(path)
        try:
            cur = conn.cursor()
            cur.execute("CREATE TABLE rgx_schema_version (version INTEGER PRIMARY KEY, applied_at TEXT)")
            cur.execute("INSERT INTO rgx_schema_version(version, applied_at) VALUES (221, '2026-12-20 08:00:00')")
            cur.execute(
                "CREATE TABLE rgx_audit_log (id INTEGER PRIMARY KEY AUTOINCREMENT, tenant_id TEXT, seq INTEGER, "
                "prev_hash TEXT, hash TEXT, at TEXT)"
            )
            cur.execute("INSERT INTO rgx_audit_log(tenant_id, seq, prev_hash, hash, at) VALUES ('t1', 1, '', 'h1', '2026-12-20 08:00:01')")
            cur.execute("INSERT INTO rgx_audit_log(tenant_id, seq, prev_hash, hash, at) VALUES ('t1', 2, 'h1', 'h2', '2026-12-20 08:00:02')")
            cur.execute("CREATE TABLE rgx_dataset_link (id TEXT PRIMARY KEY, tenant_id TEXT, ragflow_dataset_id TEXT, name TEXT, review_status TEXT)")
            cur.execute("INSERT INTO rgx_dataset_link VALUES ('d1', 't1', 'r1', 'Policy Dataset', 'none')")
            cur.execute("CREATE TABLE rgx_logical_document (id TEXT PRIMARY KEY, tenant_id TEXT)")
            cur.execute("INSERT INTO rgx_logical_document VALUES ('ld1', 't1')")
            cur.execute("CREATE TABLE rgx_document_version (id TEXT PRIMARY KEY)")
            cur.execute("INSERT INTO rgx_document_version VALUES ('dv1')")
            cur.execute(
                "CREATE TABLE rgx_citation_reference (id TEXT PRIMARY KEY, tenant_id TEXT, dataset_id TEXT, document_id TEXT, "
                "chunk_id TEXT, revision INTEGER, content TEXT, retrieved_at TEXT)"
            )
            cur.execute("INSERT INTO rgx_citation_reference VALUES ('c1', 't1', 'd1', 'doc1', 'chunk1', 1, 'citation text', '2026-12-20 08:00:03')")
            for table in rgx_backup.CRITICAL_TABLES:
                exists = cur.execute("SELECT name FROM sqlite_master WHERE type='table' AND name=?", (table,)).fetchone()
                if not exists:
                    cur.execute(f'CREATE TABLE "{table}" (id TEXT PRIMARY KEY)')
            conn.commit()
        finally:
            conn.close()

    def _backup(self, out: Path) -> Path:
        proc = subprocess.run(
            [
                sys.executable,
                str(TOOL),
                "backup",
                "--output",
                str(out),
                "--label",
                "unit",
                "--sqlite",
                str(self.db),
                "--engine-dir",
                str(self.engine),
                "--objects-dir",
                str(self.objects),
                "--config-dir",
                str(self.config),
            ],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            check=False,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        dirs = [p for p in out.iterdir() if p.is_dir() and not p.name.startswith(".")]
        self.assertEqual(len(dirs), 1)
        return dirs[0]

    def _run(self, *args: str) -> subprocess.CompletedProcess:
        return subprocess.run([sys.executable, str(TOOL), *args], stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, check=False)

    def test_roundtrip_restores_all_components_and_rejects_post_backup_drift(self) -> None:
        backup = self._backup(self.work / "backups")
        manifest = json.loads((backup / "manifest.json").read_text(encoding="utf-8"))
        self.assertEqual(manifest["format_version"], 1)
        self.assertEqual(manifest["schema_version"], 221)
        self.assertTrue(manifest["audit_chain"]["valid"])
        self.assertEqual(len(manifest["critical_table_counts"]), len(rgx_backup.CRITICAL_TABLES))
        for table in (
            "rgx_quality_sample_batch",
            "rgx_quality_sample_item",
            "rgx_weekly_quality_report",
            "rgx_answer_judge_run",
        ):
            self.assertIn(table, rgx_backup.CRITICAL_TABLES)
            self.assertIn(table, manifest["critical_table_counts"])
        self.assertEqual({a["component"] for a in manifest["artifacts"]}, set(rgx_backup.REQUIRED_COMPONENTS))
        self.assertTrue(all("sha256" in a for a in manifest["artifacts"]))
        self.assertNotIn("not-a-real-secret", json.dumps(manifest))

        verify = self._run("verify", "--backup", str(backup))
        self.assertEqual(verify.returncode, 0, verify.stderr)
        self.assertIn("verify=PASS", verify.stdout)

        # Mutate the source after taking the backup.
        conn = sqlite3.connect(self.db)
        conn.execute("INSERT INTO rgx_dataset_link VALUES ('d2', 't1', 'r2', 'Drift Dataset', 'none')")
        conn.execute("INSERT INTO rgx_citation_reference VALUES ('c2', 't1', 'd1', 'doc1', 'chunk2', 2, 'drift', '2026-12-20 09:00:00')")
        conn.commit()
        conn.close()

        target = self.work / "restored"
        restore = self._run(
            "restore",
            "--backup",
            str(backup),
            "--target",
            str(target),
            "--sqlite",
            str(target / "db" / "restored.sqlite3"),
            "--engine-dir",
            str(target / "engine"),
            "--objects-dir",
            str(target / "objects"),
            "--config-dir",
            str(target / "config"),
        )
        self.assertEqual(restore.returncode, 0, restore.stderr)
        self.assertIn("restore=PASS", restore.stdout)
        report = json.loads((target / "restore-report.json").read_text(encoding="utf-8"))
        self.assertTrue(report["db_live_verified"])
        self.assertTrue(report["audit_chain_valid"])
        self.assertGreaterEqual(report["rto_seconds"], 0)

        restored_db = sqlite3.connect(target / "db" / "restored.sqlite3")
        names = [row[0] for row in restored_db.execute("SELECT name FROM rgx_dataset_link ORDER BY id")]
        citations = [row[0] for row in restored_db.execute("SELECT id FROM rgx_citation_reference ORDER BY id")]
        restored_db.close()
        self.assertEqual(names, ["Policy Dataset"])
        self.assertEqual(citations, ["c1"])
        self.assertEqual((target / "engine" / "metadata.json").read_text(encoding="utf-8"), '{"engine":"ragflow","version":"1.0.0"}')
        self.assertEqual((target / "objects" / "doc.txt").read_text(encoding="utf-8"), "attendance policy requires approval\n")
        self.assertEqual((target / "config" / "secret.env").read_text(encoding="utf-8"), "API_TOKEN=not-a-real-secret\n")

        # Refuses to clobber existing restore destinations without --force.
        again = self._run("restore", "--backup", str(backup), "--target", str(target), "--sqlite", str(target / "db" / "restored.sqlite3"))
        self.assertNotEqual(again.returncode, 0)
        self.assertIn("already exists", again.stderr)

    def test_tampered_artifact_and_manifest_fail_verification(self) -> None:
        backup = self._backup(self.work / "backups")
        db_art = next(a for a in json.loads((backup / "manifest.json").read_text(encoding="utf-8"))["artifacts"] if a["component"] == "ragflow_x_db")
        artifact = backup / db_art["path"]
        original = artifact.read_bytes()
        artifact.write_bytes(original + b"tamper")
        bad = self._run("verify", "--backup", str(backup))
        self.assertNotEqual(bad.returncode, 0)
        self.assertIn("size mismatch", bad.stderr)
        artifact.write_bytes(original)

        manifest = backup / "manifest.json"
        manifest.write_text(manifest.read_text(encoding="utf-8") + "\n", encoding="utf-8")
        bad_manifest = self._run("verify", "--backup", str(backup))
        self.assertNotEqual(bad_manifest.returncode, 0)
        self.assertIn("manifest.sha256", bad_manifest.stderr)

    def test_backup_fails_when_required_table_missing(self) -> None:
        conn = sqlite3.connect(self.db)
        conn.execute("DROP TABLE rgx_answer_judge_protocol")
        conn.commit()
        conn.close()
        proc = self._run(
            "backup",
            "--output",
            str(self.work / "backups"),
            "--sqlite",
            str(self.db),
            "--engine-dir",
            str(self.engine),
            "--objects-dir",
            str(self.objects),
            "--config-dir",
            str(self.config),
        )
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("rgx_answer_judge_protocol", proc.stderr)

    def test_audit_chain_break_detected(self) -> None:
        conn = sqlite3.connect(self.db)
        conn.execute("UPDATE rgx_audit_log SET prev_hash='broken' WHERE seq=2")
        conn.commit()
        conn.close()
        proc = self._run(
            "backup",
            "--output",
            str(self.work / "backups"),
            "--sqlite",
            str(self.db),
            "--engine-dir",
            str(self.engine),
            "--objects-dir",
            str(self.objects),
            "--config-dir",
            str(self.config),
        )
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("prev_hash mismatch", proc.stderr)

    def test_prune_dry_run_and_apply(self) -> None:
        backup = self._backup(self.work / "backups")
        manifest_path = backup / "manifest.json"
        manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
        manifest["created_at"] = "2020-01-01T00:00:00.000Z"
        manifest_path.write_text(json.dumps(manifest), encoding="utf-8")
        # Re-seal the manifest checksum so prune can read the aged manifest.
        import hashlib

        (backup / "manifest.sha256").write_text(f"{hashlib.sha256(manifest_path.read_bytes()).hexdigest()}  manifest.json\n", encoding="utf-8")
        dry = self._run("prune", "--directory", str(self.work / "backups"), "--retention-days", "30")
        self.assertEqual(dry.returncode, 0, dry.stderr)
        self.assertIn("prune_would_remove=1", dry.stdout)
        self.assertTrue(backup.exists())
        applied = self._run("prune", "--directory", str(self.work / "backups"), "--retention-days", "30", "--apply")
        self.assertEqual(applied.returncode, 0, applied.stderr)
        self.assertIn("prune_removed=1", applied.stdout)
        self.assertFalse(backup.exists())


if __name__ == "__main__":
    unittest.main(verbosity=2)
