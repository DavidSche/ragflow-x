#!/usr/bin/env python3
"""ragflow-x backup / restore standalone subproject (doc/develop/427 E4-T4).

Covers four restore domains in one manifest:
  1. ragflow-x database (SQLite online backup, or PostgreSQL custom dump)
  2. RAGFlow engine metadata (PostgreSQL/MySQL dump and/or engine data dir)
  3. object storage / files (directory archive)
  4. configuration and secrets (directory archive, manifests hash only)

The tool never prints credentials or secret file contents. It stores a
checksummed manifest plus SHA-256 for every artifact, critical table row
counts (including E2 lifecycle and E3 quality tables), audit-chain linkage,
and citation/retrieval digests so a restore can be verified before the service
is switched back to the restored copy.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import shutil
import sqlite3
import subprocess
import sys
import tarfile
import tempfile
import time
from datetime import datetime, timedelta, timezone
from pathlib import Path
from typing import Any, Dict, Iterable, List, Optional, Sequence, Tuple
from urllib.parse import urlparse

FORMAT_VERSION = 1
TOOL_NAME = "rgx-backup-restore"

# Include the E1 governance tables, E2 lifecycle tables and E3 quality tables
# in every backup/restore reconciliation. Missing table -> backup fails loudly.
CRITICAL_TABLES = [
    # baseline identity / retrieval assets / audit
    "rgx_tenant",
    "rgx_user",
    "rgx_project",
    "rgx_dataset_link",
    "rgx_logical_document",
    "rgx_document_version",
    "rgx_incremental_ledger",
    "rgx_document_ownership",
    "rgx_template_instance",
    "rgx_audit_log",
    "rgx_schema_version",
    # E1 governance
    "rgx_tenant_governance_default",
    "rgx_asset_governance_origin",
    # E2 lifecycle (migration 220)
    "rgx_asset_dependency",
    "rgx_knowledge_change_case",
    "rgx_change_impact_item",
    "rgx_retrieval_control",
    # E3 quality (migration 221)
    "rgx_answer_snapshot",
    "rgx_eval_case",
    "rgx_citation_reference",
    "rgx_answer_judge_protocol",
    "rgx_answer_judge_calibration",
    "rgx_tenant_eval_judge_policy",
    # E3 quality operations phase two (migration 222)
    "rgx_quality_sample_batch",
    "rgx_quality_sample_item",
    "rgx_weekly_quality_report",
    "rgx_answer_judge_run",
]

REQUIRED_COMPONENTS = ["ragflow_x_db", "engine_metadata", "objects", "config_secrets"]


class backup_error(RuntimeError):
    pass


def utcnow() -> datetime:
    return datetime.now(timezone.utc)


def iso(dt: datetime) -> str:
    return dt.astimezone(timezone.utc).isoformat(timespec="milliseconds").replace("+00:00", "Z")


def parse_db_time(value: Optional[str]) -> Optional[datetime]:
    if not value:
        return None
    text = str(value).strip()
    if not text:
        return None
    text = text.replace(" ", "T")
    if text.endswith("Z"):
        text = text[:-1] + "+00:00"
    # SQLite/Go timestamps may carry 7 fractional digits; Python 3.10 handles at most 6.
    m = re.match(r"^(.*\.)(\d+)(.*)$", text)
    if m:
        text = m.group(1) + m.group(2)[:6].ljust(6, "0") + m.group(3)
    try:
        dt = datetime.fromisoformat(text)
    except ValueError:
        return None
    if dt.tzinfo is None:
        dt = dt.replace(tzinfo=timezone.utc)
    return dt.astimezone(timezone.utc)


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as fh:
        for chunk in iter(lambda: fh.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def safe_rel(path: str) -> Path:
    p = Path(path)
    if p.is_absolute() or any(part == ".." for part in p.parts):
        raise backup_error(f"unsafe manifest path: {path}")
    return p


def redact_url(url: str) -> str:
    parsed = urlparse(url)
    scheme = parsed.scheme or "unknown"
    host = parsed.hostname or ""
    port = f":{parsed.port}" if parsed.port else ""
    db = parsed.path.lstrip("/")
    if scheme.startswith("sqlite"):
        return f"sqlite:{db}"
    return f"{scheme}://{host}{port}/{db}"


def command_env(extra: Optional[Dict[str, str]] = None) -> Dict[str, str]:
    env = os.environ.copy()
    if extra:
        env.update(extra)
    return env


def run_command(cmd: Sequence[str], *, env: Optional[Dict[str, str]] = None, input_bytes: Optional[bytes] = None) -> bytes:
    try:
        proc = subprocess.run(
            list(cmd),
            env=command_env(env),
            input=input_bytes,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            check=False,
        )
    except FileNotFoundError as exc:
        raise backup_error(f"required command not found: {cmd[0]}") from exc
    if proc.returncode != 0:
        err = proc.stderr.decode("utf-8", errors="replace").strip()
        # Avoid accidentally dumping a password-bearing URL into logs.
        raise backup_error(f"command failed ({cmd[0]}, exit {proc.returncode}): {err[:400]}")
    return proc.stdout


def dir_inventory(root: Path) -> Dict[str, Dict[str, Any]]:
    if not root.exists() or not root.is_dir():
        raise backup_error(f"component directory not found: {root}")
    inv: Dict[str, Dict[str, Any]] = {}
    for path in sorted(root.rglob("*")):
        if path.is_dir():
            continue
        rel = path.relative_to(root).as_posix()
        inv[rel] = {"size_bytes": path.stat().st_size, "sha256": sha256_file(path)}
    return inv


def write_tar(root: Path, dest: Path) -> None:
    if not root.exists() or not root.is_dir():
        raise backup_error(f"component directory not found: {root}")
    with tarfile.open(dest, "w:gz") as tar:
        for path in sorted(root.rglob("*")):
            rel = path.relative_to(root).as_posix()
            if path.is_dir():
                info = tarfile.TarInfo(rel)
                info.type = tarfile.DIRTYPE
                info.mode = 0o750
                tar.addfile(info)
            else:
                # Follow symlinks and archive regular bytes; restored trees are regular files.
                data = path.read_bytes()
                info = tarfile.TarInfo(rel)
                info.size = len(data)
                info.mode = 0o600 if (path.suffix in (".key", ".pem", ".env") or "secret" in rel.lower()) else 0o640
                info.mtime = int(path.stat().st_mtime)
                tar.addfile(info, _bytes_reader(data))


def _bytes_reader(data: bytes):
    import io

    return io.BytesIO(data)


def extract_tar_safe(archive: Path, dest: Path) -> None:
    dest.mkdir(parents=True, exist_ok=True)
    root = dest.resolve()
    with tarfile.open(archive, "r:gz") as tar:
        for member in tar.getmembers():
            rel = safe_rel(member.name)
            if member.issym() or member.islnk() or member.ischr() or member.isblk() or member.isfifo():
                raise backup_error(f"unsupported tar member type: {member.name}")
            target = (dest / rel).resolve()
            if target != root and root not in target.parents:
                raise backup_error(f"tar member escapes destination: {member.name}")
            if member.isdir():
                target.mkdir(parents=True, exist_ok=True)
                continue
            if not member.isfile():
                raise backup_error(f"unexpected tar member: {member.name}")
            target.parent.mkdir(parents=True, exist_ok=True)
            src = tar.extractfile(member)
            if src is None:
                raise backup_error(f"cannot extract tar member: {member.name}")
            with target.open("wb") as fh:
                shutil.copyfileobj(src, fh)
            mode = member.mode & 0o777
            if mode:
                try:
                    os.chmod(target, mode)
                except OSError:
                    pass


def sqlite_table_counts(conn: sqlite3.Connection, tables: Sequence[str]) -> Dict[str, int]:
    existing = {
        row[0]
        for row in conn.execute("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'")
    }
    counts: Dict[str, int] = {}
    for table in tables:
        if table not in existing:
            raise backup_error(f"required table missing from ragflow-x database: {table}")
        counts[table] = int(conn.execute(f'SELECT COUNT(*) FROM "{table}"').fetchone()[0])
    return counts


def sqlite_audit_chain(conn: sqlite3.Connection) -> Dict[str, Any]:
    existing = {
        row[0]
        for row in conn.execute("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'")
    }
    if "rgx_audit_log" not in existing:
        raise backup_error("required table missing from ragflow-x database: rgx_audit_log")
    rows = conn.execute(
        "SELECT tenant_id, seq, COALESCE(prev_hash,''), COALESCE(hash,'') "
        "FROM rgx_audit_log ORDER BY tenant_id, seq, id"
    ).fetchall()
    by_tenant: Dict[str, List[Tuple[int, str, str]]] = {}
    for tenant_id, seq, prev_hash, digest in rows:
        by_tenant.setdefault(str(tenant_id), []).append((int(seq), str(prev_hash), str(digest)))
    previous: Dict[str, Tuple[int, str]] = {}
    for tenant_id in sorted(by_tenant):
        last_hash = ""
        last_seq: Optional[int] = None
        for seq, prev_hash, digest in by_tenant[tenant_id]:
            if last_seq is not None and seq <= last_seq:
                return {"valid": False, "rows": len(rows), "tenants": len(by_tenant), "error": f"non-monotonic seq in tenant {tenant_id}"}
            if prev_hash != last_hash:
                return {"valid": False, "rows": len(rows), "tenants": len(by_tenant), "error": f"prev_hash mismatch at tenant {tenant_id} seq {seq}"}
            if not digest:
                return {"valid": False, "rows": len(rows), "tenants": len(by_tenant), "error": f"empty hash at tenant {tenant_id} seq {seq}"}
            last_seq = seq
            last_hash = digest
        previous[tenant_id] = (last_seq or 0, last_hash)
    return {"valid": True, "rows": len(rows), "tenants": len(by_tenant), "error": ""}


def sqlite_digest(conn: sqlite3.Connection, table: str, preferred_cols: Sequence[str]) -> str:
    existing = {
        row[0]
        for row in conn.execute("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'")
    }
    if table not in existing:
        raise backup_error(f"required table missing from ragflow-x database: {table}")
    actual = [row[1] for row in conn.execute(f'PRAGMA table_info("{table}")')]
    cols = [c for c in preferred_cols if c in actual]
    if not cols:
        raise backup_error(f"table {table} has none of the expected columns")
    sql = f'SELECT {", ".join(chr(34) + c + chr(34) for c in cols)} FROM "{table}" ORDER BY 1'
    rows = []
    for row in conn.execute(sql):
        rows.append([None if value is None else str(value) for value in row])
    payload = json.dumps(rows, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
    return hashlib.sha256(payload).hexdigest()


def sqlite_latest_commit(conn: sqlite3.Connection) -> Optional[str]:
    row = conn.execute("SELECT MAX(at) FROM rgx_audit_log").fetchone()
    dt = parse_db_time(row[0] if row else None)
    return iso(dt) if dt else None


def inspect_sqlite(path: Path) -> Dict[str, Any]:
    try:
        conn = sqlite3.connect(f"file:{path}?mode=ro", uri=True)
    except sqlite3.Error as exc:
        raise backup_error(f"cannot open sqlite file {path}: {exc}") from exc
    try:
        integrity = conn.execute("PRAGMA integrity_check").fetchall()
        if [row[0] for row in integrity] != ["ok"]:
            raise backup_error(f"sqlite integrity_check failed: {integrity[:3]}")
        fk = conn.execute("PRAGMA foreign_key_check").fetchall()
        if fk:
            raise backup_error(f"sqlite foreign_key_check reported {len(fk)} rows")
        counts = sqlite_table_counts(conn, CRITICAL_TABLES)
        version_rows = conn.execute("SELECT version FROM rgx_schema_version ORDER BY version").fetchall()
        versions = [int(row[0]) for row in version_rows]
        if not versions:
            raise backup_error("rgx_schema_version is empty")
        audit = sqlite_audit_chain(conn)
        citation = sqlite_digest(
            conn,
            "rgx_citation_reference",
            ["id", "tenant_id", "dataset_id", "document_id", "chunk_id", "revision", "content", "retrieved_at"],
        )
        retrieval = {
            "dataset_link": sqlite_digest(
                conn, "rgx_dataset_link", ["id", "tenant_id", "ragflow_dataset_id", "name", "review_status"]
            ),
            "logical_document": sqlite_digest(conn, "rgx_logical_document", ["id", "tenant_id"]),
            "document_version": sqlite_digest(conn, "rgx_document_version", ["id"]),
        }
        return {
            "schema_version": versions[-1],
            "schema_versions": versions,
            "critical_table_counts": counts,
            "audit_chain": audit,
            "citation_sha256": citation,
            "retrieval_sha256": retrieval,
            "latest_commit_at": sqlite_latest_commit(conn),
        }
    finally:
        conn.close()


def psql_query(url: str, sql: str) -> List[List[str]]:
    out = run_command(
        ["psql", url, "-X", "-v", "ON_ERROR_STOP=1", "-At", "-F", "\t", "-c", sql],
        env={"PGCONNECT_TIMEOUT": "15"},
    )
    text = out.decode("utf-8", errors="replace")
    rows: List[List[str]] = []
    for line in text.splitlines():
        if line == "":
            continue
        rows.append(line.split("\t"))
    return rows


def postgres_audit_chain(url: str) -> Dict[str, Any]:
    audit_rows = psql_query(
        url,
        'SELECT tenant_id, seq, COALESCE(prev_hash,\'\'), COALESCE(hash,\'\') FROM "rgx_audit_log" ORDER BY tenant_id, seq, id',
    )
    by_tenant: Dict[str, List[Tuple[int, str, str]]] = {}
    for row in audit_rows:
        if len(row) != 4:
            raise backup_error("unexpected audit_log row shape")
        by_tenant.setdefault(row[0], []).append((int(row[1]), row[2], row[3]))
    for tenant_id in sorted(by_tenant):
        last_hash = ""
        last_seq: Optional[int] = None
        for seq, prev_hash, digest in by_tenant[tenant_id]:
            if last_seq is not None and seq <= last_seq:
                return {"valid": False, "rows": len(audit_rows), "tenants": len(by_tenant), "error": f"non-monotonic seq in tenant {tenant_id}"}
            if prev_hash != last_hash or not digest:
                return {"valid": False, "rows": len(audit_rows), "tenants": len(by_tenant), "error": f"prev_hash mismatch at tenant {tenant_id} seq {seq}"}
            last_seq, last_hash = seq, digest
    return {"valid": True, "rows": len(audit_rows), "tenants": len(by_tenant), "error": ""}


def postgres_digests(url: str) -> Dict[str, Any]:
    def digest(table: str, cols: Sequence[str]) -> str:
        sql = f'SELECT {", ".join(cols)} FROM "{table}" ORDER BY 1'
        rows = psql_query(url, sql)
        payload = json.dumps(rows, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
        return hashlib.sha256(payload).hexdigest()

    return {
        "citation_sha256": digest(
            "rgx_citation_reference",
            ["id", "tenant_id", "dataset_id", "document_id", "chunk_id", "revision", "content", "retrieved_at"],
        ),
        "retrieval_sha256": {
            "dataset_link": digest(
                "rgx_dataset_link", ["id", "tenant_id", "ragflow_dataset_id", "name", "review_status"]
            ),
            "logical_document": digest("rgx_logical_document", ["id", "tenant_id"]),
            "document_version": digest("rgx_document_version", ["id"]),
        },
    }


def postgres_latest_commit_at(url: str) -> Optional[str]:
    latest_rows = psql_query(url, 'SELECT MAX(at)::text FROM "rgx_audit_log"')
    latest = parse_db_time(latest_rows[0][0] if latest_rows and latest_rows[0] and latest_rows[0][0] != "" else None)
    return iso(latest) if latest else None


def postgres_role_can_bypass_rls(url: str) -> bool:
    rows = psql_query(url, "SELECT (rolsuper OR rolbypassrls)::text FROM pg_roles WHERE rolname = current_user")
    return bool(rows and rows[0] and rows[0][0] == "true")


def inspect_postgres(url: str, dump_path: Path) -> Dict[str, Any]:
    if shutil.which("pg_dump") is None or shutil.which("psql") is None:
        raise backup_error("pg_dump and psql are required for PostgreSQL backup")
    if not postgres_role_can_bypass_rls(url):
        raise backup_error(
            "PostgreSQL backup requires a role with BYPASSRLS or superuser (ragflow-x tables force row-level security)"
        )
    # Preserve ownership and grants in the dump: restoring into a fresh database as a
    # superuser must leave the application role able to read/write its own tables.
    run_command(
        [
            "pg_dump",
            "--format=custom",
            "--file",
            str(dump_path),
            url,
        ],
        env={"PGCONNECT_TIMEOUT": "15"},
    )
    if dump_path.stat().st_size == 0:
        raise backup_error("pg_dump produced an empty artifact")
    counts: Dict[str, int] = {}
    for table in CRITICAL_TABLES:
        rows = psql_query(url, f'SELECT COUNT(*) FROM "{table}"')
        if not rows or len(rows[0]) != 1:
            raise backup_error(f"count query failed for table {table}")
        counts[table] = int(rows[0][0])
    version_rows = psql_query(url, 'SELECT version FROM "rgx_schema_version" ORDER BY version')
    versions = [int(row[0]) for row in version_rows]
    if not versions:
        raise backup_error("rgx_schema_version is empty")
    audit_chain = postgres_audit_chain(url)
    digests = postgres_digests(url)
    return {
        "schema_version": versions[-1],
        "schema_versions": versions,
        "critical_table_counts": counts,
        "audit_chain": audit_chain,
        **digests,
        "latest_commit_at": postgres_latest_commit_at(url),
    }


def backup_sqlite(source: Path, dest: Path) -> Dict[str, Any]:
    if not source.exists() or not source.is_file():
        raise backup_error(f"sqlite source database not found: {source}")
    dest.parent.mkdir(parents=True, exist_ok=True)
    src = sqlite3.connect(str(source), timeout=30)
    try:
        dst = sqlite3.connect(str(dest))
        try:
            src.backup(dst)
            dst.execute("PRAGMA wal_checkpoint(TRUNCATE)")
        finally:
            dst.close()
    except sqlite3.Error as exc:
        raise backup_error(f"sqlite online backup failed: {exc}") from exc
    finally:
        src.close()
    return inspect_sqlite(dest)


def backup_postgres(url: str, dest: Path) -> Dict[str, Any]:
    dest.parent.mkdir(parents=True, exist_ok=True)
    return inspect_postgres(url, dest)


def backup_engine_db(url: str, work_dir: Path) -> Tuple[Dict[str, Any], Dict[str, Any]]:
    scheme = urlparse(url).scheme.lower()
    dest_dir = work_dir / "engine"
    dest_dir.mkdir(parents=True, exist_ok=True)
    if scheme in ("postgres", "postgresql"):
        dest = dest_dir / "engine-metadata.pgdump"
        run_command(
            ["pg_dump", "--format=custom", "--file", str(dest), url],
            env={"PGCONNECT_TIMEOUT": "15"},
        )
        artifact = {"component": "engine_metadata", "kind": "engine_db_postgres", "path": dest.relative_to(work_dir).as_posix()}
        return artifact, {"source": redact_url(url)}
    if scheme in ("mysql", "mariadb"):
        parsed = urlparse(url)
        if not parsed.hostname or not parsed.path.lstrip("/"):
            raise backup_error("invalid mysql engine URL")
        dest = dest_dir / "engine-metadata.sql"
        user = parsed.username or ""
        password = parsed.password or ""
        db = parsed.path.lstrip("/")
        cmd = [
            "mysqldump",
            "--single-transaction",
            "--quick",
            "--routines",
            "--triggers",
            "--host",
            parsed.hostname,
            "--port",
            str(parsed.port or 3306),
            "--user",
            user,
            db,
        ]
        out = run_command(cmd, env={"MYSQL_PWD": password})
        dest.write_bytes(out)
        if dest.stat().st_size == 0:
            raise backup_error("mysqldump produced an empty artifact")
        artifact = {"component": "engine_metadata", "kind": "engine_db_mysql", "path": dest.relative_to(work_dir).as_posix()}
        return artifact, {"source": redact_url(url)}
    raise backup_error(f"unsupported engine database URL scheme: {scheme or 'empty'}")


def parse_mysql_url(url: str) -> Tuple[List[str], Dict[str, str], str]:
    parsed = urlparse(url)
    if not parsed.hostname or not parsed.path.lstrip("/"):
        raise backup_error("invalid mysql URL")
    args = [
        "--host",
        parsed.hostname,
        "--port",
        str(parsed.port or 3306),
        "--user",
        parsed.username or "",
        parsed.path.lstrip("/"),
    ]
    return args, {"MYSQL_PWD": parsed.password or ""}, parsed.path.lstrip("/")


def copy_artifact(src: Path, dest: Path, force: bool) -> None:
    if dest.exists():
        if not force:
            raise backup_error(f"restore destination already exists (use --force): {dest}")
        if dest.is_dir():
            shutil.rmtree(dest)
        else:
            dest.unlink()
    dest.parent.mkdir(parents=True, exist_ok=True)
    shutil.copy2(src, dest)


def prepare_destination(dest: Path, force: bool) -> None:
    if dest.exists():
        if not force:
            raise backup_error(f"restore destination already exists (use --force): {dest}")
        if dest.is_dir():
            shutil.rmtree(dest)
        elif dest.is_file():
            dest.unlink()


def artifacts_for(manifest: Dict[str, Any], component: str, kind: Optional[str] = None) -> List[Dict[str, Any]]:
    return [
        art
        for art in manifest.get("artifacts", [])
        if art.get("component") == component and (kind is None or art.get("kind") == kind)
    ]


def artifact_path(backup_dir: Path, art: Dict[str, Any]) -> Path:
    return backup_dir / safe_rel(art.get("path", ""))


def verify_manifest(backup_dir: Path) -> Tuple[Dict[str, Any], List[Dict[str, Any]]]:
    manifest_path = backup_dir / "manifest.json"
    sha_path = backup_dir / "manifest.sha256"
    if not manifest_path.is_file() or not sha_path.is_file():
        raise backup_error(f"backup manifest missing in {backup_dir}")
    expected_line = sha_path.read_text(encoding="utf-8").strip()
    actual = sha256_file(manifest_path)
    if not expected_line.startswith(actual + " "):
        raise backup_error("manifest.sha256 does not match manifest.json")
    try:
        manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
    except json.JSONDecodeError as exc:
        raise backup_error(f"manifest.json is not valid JSON: {exc}") from exc
    if manifest.get("format_version") != FORMAT_VERSION or manifest.get("tool") != TOOL_NAME:
        raise backup_error("unsupported backup manifest format")
    artifacts = manifest.get("artifacts", [])
    if not isinstance(artifacts, list) or not artifacts:
        raise backup_error("manifest has no artifacts")
    for art in artifacts:
        path = artifact_path(backup_dir, art)
        if not path.is_file():
            raise backup_error(f"artifact missing: {art.get('path')}")
        if path.stat().st_size != art.get("size_bytes"):
            raise backup_error(f"artifact size mismatch: {art.get('path')}")
        if sha256_file(path) != art.get("sha256"):
            raise backup_error(f"artifact sha256 mismatch: {art.get('path')}")
    components = {art.get("component") for art in artifacts}
    for required in REQUIRED_COMPONENTS:
        if required not in components:
            raise backup_error(f"backup manifest is missing required component: {required}")

    # Verify directory inventories stored in the manifest.
    for component, files in manifest.get("inventories", {}).items():
        if not artifacts_for(manifest, component, "dir_tar_gz"):
            raise backup_error(f"inventory for unknown directory component: {component}")
        if not isinstance(files, dict):
            raise backup_error(f"invalid inventory for component {component}")

    # Verify ragflow-x database contents by its artifact kind.
    db_art = artifacts_for(manifest, "ragflow_x_db")[0]
    if db_art["kind"] == "sqlite":
        db_path = artifact_path(backup_dir, db_art)
        observed = inspect_sqlite(db_path)
        for key in ("schema_version", "critical_table_counts", "audit_chain", "citation_sha256", "retrieval_sha256"):
            if observed[key] != manifest.get(key):
                raise backup_error(f"sqlite restore verification mismatch on {key}")
    elif db_art["kind"] == "pg_dump":
        # A custom-format dump can be structurally verified without a live target.
        if shutil.which("pg_restore") is not None:
            out = run_command(["pg_restore", "--list", str(artifact_path(backup_dir, db_art))])
            if b"Table" not in out and b"TABLE" not in out:
                raise backup_error("pg_dump archive contains no table entries")
    else:
        raise backup_error(f"unsupported ragflow_x_db artifact kind: {db_art['kind']}")
    if not manifest.get("audit_chain", {}).get("valid"):
        raise backup_error("manifest audit chain is not valid")
    return manifest, artifacts


def verify_component_inventory(component_dir: Path, expected: Dict[str, Any]) -> None:
    observed = dir_inventory(component_dir)
    if set(observed.keys()) != set(expected.keys()):
        raise backup_error(f"{component_dir} file list does not match manifest inventory")
    for rel, meta in expected.items():
        got = observed[rel]
        if got["size_bytes"] != meta["size_bytes"] or got["sha256"] != meta["sha256"]:
            raise backup_error(f"{component_dir}/{rel} checksum does not match manifest")


def verify_sqlite_commit_consistency(backup_dir: Path, manifest: Dict[str, Any]) -> None:
    db_art = artifacts_for(manifest, "ragflow_x_db")[0]
    if db_art["kind"] != "sqlite":
        return
    observed = inspect_sqlite(artifact_path(backup_dir, db_art))
    if observed["audit_chain"] != manifest["audit_chain"]:
        raise backup_error("audit chain verification mismatch")


def decide_sqlite_source(args: argparse.Namespace) -> Tuple[str, Optional[str]]:
    if args.sqlite and args.db_url:
        raise backup_error("specify only one of --sqlite or --db-url")
    if args.sqlite:
        return "sqlite", args.sqlite
    if args.db_url:
        scheme = urlparse(args.db_url).scheme.lower()
        if scheme in ("postgres", "postgresql"):
            return "postgres", args.db_url
        if scheme in ("mysql", "mariadb"):
            return "mysql", args.db_url
        raise backup_error(f"unsupported --db-url scheme: {scheme or 'empty'}")
    raise backup_error("one of --sqlite or --db-url is required")


def cmd_backup(args: argparse.Namespace) -> int:
    started = time.monotonic()
    started_at = utcnow()
    source_kind, source = decide_sqlite_source(args)
    if source_kind == "mysql":
        raise backup_error("ragflow-x MySQL database backup is not supported by this tool; use PostgreSQL or SQLite")
    if not args.engine_dir and not args.engine_db_url:
        raise backup_error("at least one of --engine-dir or --engine-db-url is required")
    if not args.objects_dir:
        raise backup_error("--objects-dir is required")
    if not args.config_dir:
        raise backup_error("--config-dir is required")

    out_root = Path(args.output).expanduser()
    out_root.mkdir(parents=True, exist_ok=True)
    stamp = started_at.strftime("%Y%m%dT%H%M%SZ")
    label = re.sub(r"[^A-Za-z0-9._-]+", "-", args.label).strip("-") or "backup"
    final_dir = out_root / f"{label}-{stamp}"
    suffix = 1
    while final_dir.exists():
        suffix += 1
        final_dir = out_root / f"{label}-{stamp}-{suffix}"
    work_dir = Path(tempfile.mkdtemp(prefix=".tmp-backup-", dir=str(out_root)))
    try:
        artifacts: List[Dict[str, Any]] = []
        inventories: Dict[str, Dict[str, Any]] = {}
        sources: Dict[str, Any] = {}

        db_rel = Path("database") / ("ragflow-x.sqlite3" if source_kind == "sqlite" else "ragflow-x.pgdump")
        db_path = work_dir / db_rel
        if source_kind == "sqlite":
            db_meta = backup_sqlite(Path(source).expanduser(), db_path)
            db_kind = "sqlite"
            sources["ragflow_x_db"] = {"kind": "sqlite", "path": str(Path(source).expanduser())}
        else:
            db_meta = backup_postgres(source, db_path)
            db_kind = "pg_dump"
            sources["ragflow_x_db"] = {"kind": "postgres", "source": redact_url(source)}
        artifacts.append(
            {
                "component": "ragflow_x_db",
                "kind": db_kind,
                "path": db_rel.as_posix(),
                "size_bytes": db_path.stat().st_size,
                "sha256": sha256_file(db_path),
            }
        )

        engine_descs: List[Dict[str, Any]] = []
        if args.engine_db_url:
            art, desc = backup_engine_db(args.engine_db_url, work_dir)
            art_path = work_dir / safe_rel(art["path"])
            artifacts.append({**art, "size_bytes": art_path.stat().st_size, "sha256": sha256_file(art_path)})
            engine_descs.append(desc)
        if args.engine_dir:
            root = Path(args.engine_dir).expanduser()
            rel = Path("engine") / "engine-data.tar.gz"
            dest = work_dir / rel
            dest.parent.mkdir(parents=True, exist_ok=True)
            write_tar(root, dest)
            inventories["engine_metadata"] = dir_inventory(root)
            artifacts.append(
                {
                    "component": "engine_metadata",
                    "kind": "dir_tar_gz",
                    "path": rel.as_posix(),
                    "size_bytes": dest.stat().st_size,
                    "sha256": sha256_file(dest),
                }
            )
            engine_descs.append({"kind": "dir", "path": str(root)})
        sources["engine_metadata"] = engine_descs

        for component, arg_value, filename, desc_kind in (
            ("objects", args.objects_dir, "objects-data.tar.gz", "objects_dir"),
            ("config_secrets", args.config_dir, "config-secrets.tar.gz", "config_dir"),
        ):
            root = Path(arg_value).expanduser()
            rel = Path(component) / filename
            dest = work_dir / rel
            dest.parent.mkdir(parents=True, exist_ok=True)
            write_tar(root, dest)
            if component == "config_secrets":
                try:
                    os.chmod(dest, 0o600)
                except OSError:
                    pass
            inventories[component] = dir_inventory(root)
            artifacts.append(
                {
                    "component": component,
                    "kind": "dir_tar_gz",
                    "path": rel.as_posix(),
                    "size_bytes": dest.stat().st_size,
                    "sha256": sha256_file(dest),
                    "contains_secrets": component == "config_secrets",
                }
            )
            sources[component] = [{"kind": desc_kind, "path": str(root)}]

        if not db_meta.get("audit_chain", {}).get("valid"):
            raise backup_error(f"ragflow-x audit chain invalid: {db_meta['audit_chain'].get('error')}")

        completed_at = utcnow()
        duration = round(time.monotonic() - started, 3)
        latest_dt = parse_db_time(db_meta.get("latest_commit_at"))
        rpo_seconds = round(max(0.0, (completed_at - latest_dt).total_seconds()), 3) if latest_dt else None
        manifest: Dict[str, Any] = {
            "format_version": FORMAT_VERSION,
            "tool": TOOL_NAME,
            "label": label,
            "created_at": iso(started_at),
            "completed_at": iso(completed_at),
            "duration_seconds": duration,
            "rpo_seconds_at_backup": rpo_seconds,
            "sources": sources,
            **db_meta,
            "artifacts": artifacts,
            "inventories": inventories,
        }
        manifest_path = work_dir / "manifest.json"
        manifest_path.write_text(json.dumps(manifest, ensure_ascii=False, indent=2, sort_keys=True) + "\n", encoding="utf-8")
        sha_line = f"{sha256_file(manifest_path)}  manifest.json\n"
        (work_dir / "manifest.sha256").write_text(sha_line, encoding="utf-8")
        os.replace(work_dir, final_dir)
    except Exception:
        shutil.rmtree(work_dir, ignore_errors=True)
        raise

    print(f"backup_dir={final_dir}")
    print(f"backup_duration_seconds={manifest['duration_seconds']}")
    print(f"rpo_seconds_at_backup={manifest['rpo_seconds_at_backup'] if manifest['rpo_seconds_at_backup'] is not None else ''}")
    print(f"schema_version={manifest['schema_version']}")
    print(f"audit_chain_valid={str(manifest['audit_chain']['valid']).lower()}")
    print(f"latest_commit_at={manifest['latest_commit_at'] or ''}")
    return 0


def cmd_verify(args: argparse.Namespace) -> int:
    backup_dir = Path(args.backup).expanduser()
    manifest, _ = verify_manifest(backup_dir)
    verify_sqlite_commit_consistency(backup_dir, manifest)
    print(f"verify=PASS backup={backup_dir}")
    print(f"schema_version={manifest['schema_version']}")
    print(f"audit_chain_valid={str(manifest['audit_chain']['valid']).lower()}")
    print(f"critical_tables={len(manifest['critical_table_counts'])}")
    return 0


def cmd_restore(args: argparse.Namespace) -> int:
    started = time.monotonic()
    started_at = utcnow()
    backup_dir = Path(args.backup).expanduser()
    manifest, _artifacts = verify_manifest(backup_dir)
    target_dir = Path(args.target).expanduser()
    target_dir.mkdir(parents=True, exist_ok=True)

    db_art = artifacts_for(manifest, "ragflow_x_db")[0]
    if args.sqlite:
        db_dest = Path(args.sqlite).expanduser()
    elif db_art["kind"] == "sqlite":
        db_dest = target_dir / "ragflow-x.sqlite3"
    else:
        db_dest = target_dir / "ragflow-x.pgdump"
    engine_dest = Path(args.engine_dir).expanduser() if args.engine_dir else target_dir / "engine"
    objects_dest = Path(args.objects_dir).expanduser() if args.objects_dir else target_dir / "objects"
    config_dest = Path(args.config_dir).expanduser() if args.config_dir else target_dir / "config"

    destinations = [db_dest, engine_dest, objects_dest, config_dest]
    for dest in destinations:
        prepare_destination(dest, args.force)

    copy_artifact(artifact_path(backup_dir, db_art), db_dest, force=True)
    restored_components: Dict[str, str] = {"ragflow_x_db": str(db_dest)}

    # Directory archives.
    for component, dest in (
        ("engine_metadata", engine_dest),
        ("objects", objects_dest),
        ("config_secrets", config_dest),
    ):
        dir_artifacts = artifacts_for(manifest, component, "dir_tar_gz")
        inventory = manifest.get("inventories", {}).get(component, {})
        if not dir_artifacts:
            # Engine metadata may be a database dump only; still materialize target dir.
            dest.mkdir(parents=True, exist_ok=True)
            continue
        arc = artifact_path(backup_dir, dir_artifacts[0])
        dest.mkdir(parents=True, exist_ok=True)
        extract_tar_safe(arc, dest)
        verify_component_inventory(dest, inventory)
        restored_components[component] = str(dest)

    # Restore engine metadata dump when requested explicitly.
    engine_dump_candidates = [
        art
        for art in artifacts_for(manifest, "engine_metadata")
        if art.get("kind") in ("engine_db_postgres", "engine_db_mysql")
    ]
    engine_dump_art = engine_dump_candidates[0] if engine_dump_candidates else None
    if engine_dump_art is not None:
        dump_src = artifact_path(backup_dir, engine_dump_art)
        dump_dest = Path(args.engine_dump_file).expanduser() if args.engine_dump_file else target_dir / Path(engine_dump_art["path"]).name
        copy_artifact(dump_src, dump_dest, force=True)
        restored_components["engine_metadata_dump"] = str(dump_dest)
        if args.restore_engine_db_url:
            scheme = urlparse(args.restore_engine_db_url).scheme.lower()
            if engine_dump_art["kind"] == "engine_db_postgres":
                run_command(["pg_restore", "--clean", "--if-exists", "--exit-on-error", "--dbname", args.restore_engine_db_url, str(dump_dest)])
            elif scheme in ("mysql", "mariadb"):
                cargs, cenv, _ = parse_mysql_url(args.restore_engine_db_url)
                run_command(["mysql", *cargs], env=cenv, input_bytes=dump_dest.read_bytes())
            else:
                raise backup_error("unsupported --restore-engine-db-url scheme")

    # Optional live ragflow-x DB restore.
    db_restored_live = False
    if db_art["kind"] == "pg_dump" and args.restore_db_url:
        if urlparse(args.restore_db_url).scheme.lower() not in ("postgres", "postgresql"):
            raise backup_error("--restore-db-url must be a PostgreSQL URL for a pg_dump restore")
        run_command(["pg_restore", "--clean", "--if-exists", "--exit-on-error", "--dbname", args.restore_db_url, str(db_dest)])
        observed = inspect_postgres_live_counts(args.restore_db_url, manifest)
        db_restored_live = True
    elif db_art["kind"] == "sqlite":
        observed = inspect_sqlite(db_dest)
        for key in ("schema_version", "critical_table_counts", "audit_chain", "citation_sha256", "retrieval_sha256"):
            if observed[key] != manifest.get(key):
                raise backup_error(f"restored sqlite verification mismatch on {key}")
        db_restored_live = True
    else:
        observed = {}

    rto_seconds = round(time.monotonic() - started, 3)
    report = {
        "format_version": FORMAT_VERSION,
        "tool": TOOL_NAME,
        "source_backup": str(backup_dir),
        "restored_at": iso(utcnow()),
        "duration_seconds": rto_seconds,
        "rto_seconds": rto_seconds,
        "db_live_verified": db_restored_live,
        "components": restored_components,
        "schema_version": manifest["schema_version"],
        "critical_table_counts": manifest["critical_table_counts"],
        "audit_chain_valid": manifest["audit_chain"]["valid"],
        "latest_commit_at": manifest["latest_commit_at"],
    }
    report_path = target_dir / "restore-report.json"
    if args.force and report_path.exists() and not report_path.is_dir():
        report_path.unlink()
    report_path.write_text(json.dumps(report, ensure_ascii=False, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    print(f"restore=PASS target={target_dir}")
    print(f"restore_duration_seconds={rto_seconds}")
    print(f"rto_seconds={rto_seconds}")
    print(f"db_live_verified={str(db_restored_live).lower()}")
    print(f"audit_chain_valid={str(manifest['audit_chain']['valid']).lower()}")
    print(f"restore_report={report_path}")
    return 0


def inspect_postgres_live_counts(url: str, manifest: Dict[str, Any]) -> Dict[str, Any]:
    expected_counts = manifest["critical_table_counts"]
    counts: Dict[str, int] = {}
    for table in expected_counts:
        rows = psql_query(url, f'SELECT COUNT(*) FROM "{table}"')
        if not rows or len(rows[0]) != 1:
            raise backup_error(f"restored PostgreSQL count query failed for table {table}")
        counts[table] = int(rows[0][0])
    if counts != expected_counts:
        raise backup_error("restored PostgreSQL critical table counts do not match manifest")
    version_rows = psql_query(url, 'SELECT version FROM "rgx_schema_version" ORDER BY version')
    versions = [int(row[0]) for row in version_rows]
    if versions != manifest.get("schema_versions"):
        raise backup_error(
            "restored PostgreSQL schema versions do not match manifest; restore the snapshot into an empty recreated database"
        )
    for table in CRITICAL_TABLES:
        if table in expected_counts:
            continue
        rows = psql_query(url, f"SELECT to_regclass('public.{table}') IS NOT NULL")
        if rows and rows[0] and rows[0][0] == "true":
            raise backup_error(
                f"target PostgreSQL database contains table {table} not present in the backup; restore the snapshot into an empty recreated database"
            )
    audit_chain = postgres_audit_chain(url)
    if audit_chain != manifest["audit_chain"]:
        raise backup_error("restored PostgreSQL audit chain does not match manifest")
    digests = postgres_digests(url)
    for key in ("citation_sha256", "retrieval_sha256"):
        if digests[key] != manifest.get(key):
            raise backup_error(f"restored PostgreSQL {key} does not match manifest")
    latest_commit_at = postgres_latest_commit_at(url)
    if latest_commit_at != manifest.get("latest_commit_at"):
        raise backup_error("restored PostgreSQL latest_commit_at does not match manifest")
    return {
        "critical_table_counts": counts,
        "schema_versions": versions,
        "audit_chain": audit_chain,
        **digests,
        "latest_commit_at": latest_commit_at,
    }


def cmd_prune(args: argparse.Namespace) -> int:
    root = Path(args.directory).expanduser()
    if not root.is_dir():
        raise backup_error(f"backup directory not found: {root}")
    cutoff = utcnow() - timedelta(days=args.retention_days)
    removed: List[str] = []
    kept = 0
    for child in sorted(root.iterdir()):
        if not child.is_dir() or child.name.startswith("."):
            continue
        manifest_path = child / "manifest.json"
        if not manifest_path.is_file():
            continue
        try:
            manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
            created = parse_db_time(manifest.get("created_at"))
        except Exception:
            continue
        if created is None:
            continue
        if created < cutoff:
            removed.append(child.name)
            if args.apply:
                shutil.rmtree(child)
        else:
            kept += 1
    mode = "removed" if args.apply else "would_remove"
    print(f"prune_dry_run={str(not args.apply).lower()}")
    print(f"prune_{mode}={len(removed)}")
    print(f"prune_kept={kept}")
    for name in removed:
        print(f"expired_backup={name}")
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="ragflow-x backup / restore standalone toolkit")
    sub = parser.add_subparsers(dest="command", required=True)

    p_backup = sub.add_parser("backup", help="create a checksummed multi-component backup")
    p_backup.add_argument("--output", required=True, help="backup root directory")
    p_backup.add_argument("--label", default="backup")
    p_backup.add_argument("--sqlite", help="path to ragflow-x SQLite database")
    p_backup.add_argument("--db-url", help="PostgreSQL ragflow-x database URL (or mysql/sqlite not supported here)")
    p_backup.add_argument("--engine-dir", help="RAGFlow engine metadata/files directory")
    p_backup.add_argument("--engine-db-url", help="RAGFlow engine metadata PostgreSQL/MySQL URL")
    p_backup.add_argument("--objects-dir", required=True, help="object storage / files directory")
    p_backup.add_argument("--config-dir", required=True, help="configuration and secrets directory")
    p_backup.set_defaults(func=cmd_backup)

    p_verify = sub.add_parser("verify", help="verify manifest, artifact hashes and restored DB invariants")
    p_verify.add_argument("--backup", required=True)
    p_verify.set_defaults(func=cmd_verify)

    p_restore = sub.add_parser("restore", help="verify then restore artifacts into an isolated target")
    p_restore.add_argument("--backup", required=True)
    p_restore.add_argument("--target", required=True)
    p_restore.add_argument("--sqlite", help="restored SQLite file path")
    p_restore.add_argument("--engine-dir", help="restored engine metadata directory")
    p_restore.add_argument("--objects-dir", help="restored objects directory")
    p_restore.add_argument("--config-dir", help="restored config/secrets directory")
    p_restore.add_argument("--engine-dump-file", help="restored engine metadata dump file")
    p_restore.add_argument("--engine-db-url", dest="restore_engine_db_url", help="target engine DB URL for live restore")
    p_restore.add_argument("--db-url", dest="restore_db_url", help="target PostgreSQL URL for live restore of a pg_dump")
    p_restore.add_argument("--force", action="store_true", help="replace existing restore destinations")
    p_restore.set_defaults(func=cmd_restore)

    p_prune = sub.add_parser("prune", help="list or remove expired backup directories by retention days")
    p_prune.add_argument("--directory", required=True)
    p_prune.add_argument("--retention-days", type=int, default=180)
    p_prune.add_argument("--apply", action="store_true")
    p_prune.set_defaults(func=cmd_prune)
    return parser


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        return int(args.func(args))
    except backup_error as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
