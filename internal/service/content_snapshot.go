package service

// doc/306 §7.3 lists `content_snapshot_path` ("原文快照位置") on the revision table,
// and until this file there was no writer: the column was created by a migration,
// documented as the place a revision's bytes live, and always empty. A column that
// nothing writes is worse than a missing feature, because a reader that finds it
// empty cannot tell "this revision is old" from "this release does not keep copies"
// from "the writer failed".
//
// What the snapshot is for: a revision is supposed to be reproducible after the
// engine has re-parsed, the strategy has moved on, or the source document was
// deleted upstream (doc/306 §7.3 "引擎文档已清理时：内容 revision 可以复用，但不得假设
// 引用可重放"). Without the original bytes, `content_hash` identifies a revision and
// nothing can produce its content again.
//
// Three properties are load-bearing and each has a test:
//
//  1. **The name is the hash.** A snapshot is stored at
//     `<DataDir>/document-snapshots/<tenant>/<hash[:2]>/<hash>`. Two revisions with
//     the same bytes therefore share one file (dedup is not an optimisation here,
//     it is a consequence), and a file whose content does not hash to its own name
//     is a lie on disk — so the write verifies by reading the bytes back once
//     before the rename that publishes them.
//
//  2. **The tenant and the hash are validated before either becomes a path
//     segment.** A content hash arrives from an HTTP body and a tenant id arrives
//     from a JWT; both are attacker-influenced, and `filepath.Join` with `..` walks
//     out of the snapshot root. `snapshotSegment` is the only place a path segment
//     is allowed to come from a string.
//
//  3. **A recorded path does not prove a file.** The read side stats the path and
//     reports `present` / `missing` / `not_recorded` — three different sentences.
//     Printing the column would let a revision claim a snapshot that was purged,
//     moved, or never written (doc/374 measured the same mistake with counts: "算了
//     是 0，没算也是 0").
//
// The bytes are written at *upload*, not at revision creation, because that is the
// only moment they exist in this process: the engine parses from a stream and the
// revision row is created by a later API call that carries only the hash. The two
// ends meet on the hash, which is why the identity has to be exact.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
)

// documentSnapshotDir is one directory inside App.DataDir. It is deliberately not
// configurable: a second switch for "where do copies live" would let two
// deployments disagree about where a revision's bytes are while both report
// `present`, and every reader here resolves the path against DataDir.
const documentSnapshotDir = "document-snapshots"

// snapshotSegment is the whitelist a value must match before it becomes one path
// component. It is intentionally narrower than what the id generator produces:
// underscores and hyphens are the only punctuation in tenant ids, and a SHA-256
// digest is hex. Anything else is refused rather than escaped — a sanitised path
// segment is a path segment whose meaning changed, and the caller then records a
// location that is not the location it meant.
var snapshotSegment = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// snapshotRoot is where this deployment keeps copies, or "" when it has nowhere
// to put them. An unset DataDir must not fall back to the process working
// directory: tenant documents would be written next to the binary, and the
// deployment would be keeping copies it never promised and cannot find again.
func (s *Service) snapshotRoot() string {
	root := strings.TrimSpace(s.DataDir)
	if root == "" {
		return ""
	}
	return filepath.Join(root, documentSnapshotDir)
}

// documentSnapshotRelPath is the only constructor of a snapshot location. It
// returns the path relative to DataDir (so the directory can move without
// rewriting rows) and `false` when either segment fails the whitelist.
//
// The separators are `/` on every platform on purpose: this string is stored in the
// database, and a row written on Windows must still resolve on a Linux deployment
// that restored the same dump (the same rule `content_snapshot_path` would have to
// follow if a human ever wrote it).
func documentSnapshotRelPath(tenantID, contentHash string) (string, bool) {
	hash := strings.ToLower(strings.TrimSpace(contentHash))
	if !snapshotSegment.MatchString(tenantID) || !snapshotSegment.MatchString(hash) {
		return "", false
	}
	return path.Join(documentSnapshotDir, tenantID, hash[:2], hash), true
}

// resolveDocumentSnapshotPath turns a stored location into an absolute path under
// DataDir, or "" when the stored value cannot be resolved. The clean-and-prefix
// check is the second half of the traversal guard: a row written by an older or a
// hostile writer must not be able to point the reader outside the snapshot root.
func (s *Service) resolveDocumentSnapshotPath(relPath string) string {
	relPath = strings.TrimSpace(relPath)
	if relPath == "" {
		return ""
	}
	root := s.snapshotRoot()
	if root == "" {
		return ""
	}
	abs := filepath.Join(s.DataDir, filepath.FromSlash(relPath))
	cleanRoot := filepath.Clean(s.DataDir) + string(os.PathSeparator)
	if !strings.HasPrefix(filepath.Clean(abs), cleanRoot) {
		return ""
	}
	return abs
}

// documentSnapshotStatus is the read-side verdict. `not_recorded` covers both a
// revision from before this release and a deployment with nowhere to keep copies —
// the reader's next move is the same for both ("do not expect to re-read the
// original from here"), and inventing a fourth word for "no DataDir" would put a
// deployment detail in front of a document approver.
func (s *Service) documentSnapshotStatus(version *model.DocumentVersion) string {
	if version == nil {
		return ""
	}
	if strings.TrimSpace(version.ContentSnapshotPath) == "" {
		return model.ContentSnapshotNotRecorded
	}
	abs := s.resolveDocumentSnapshotPath(version.ContentSnapshotPath)
	if abs == "" {
		return model.ContentSnapshotNotRecorded
	}
	info, err := os.Stat(abs)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return model.ContentSnapshotMissing
	}
	return model.ContentSnapshotPresent
}

// saveDocumentSnapshot writes the bytes under the hash that identifies them and
// returns the relative location. It is idempotent: the same bytes uploaded twice
// are one file.
//
// The upload is deliberately written *before* the "is this revision unchanged"
// decision, so re-uploading an unchanged document repairs a snapshot that a purge
// or a lost volume removed: the writer of a copy is answering "do I have these
// bytes", not "did this revision change".
func (s *Service) saveDocumentSnapshot(tenantID, contentHash string, upload documentUpload) (string, error) {
	rel, ok := documentSnapshotRelPath(tenantID, contentHash)
	if !ok {
		return "", fmt.Errorf("refusing to store a snapshot under an invalid identity")
	}
	root := s.snapshotRoot()
	if root == "" {
		return "", fmt.Errorf("no data directory is configured for document snapshots")
	}
	abs := filepath.Join(s.DataDir, filepath.FromSlash(rel))
	dir := filepath.Dir(abs)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if info, err := os.Stat(abs); err == nil && !info.IsDir() && (upload.size <= 0 || info.Size() == upload.size) {
		return rel, nil
	}
	tmp, err := os.CreateTemp(dir, ".snapshot-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		if err := tmp.Close(); err != nil {
			logger.Warn("failed to close a temporary snapshot", "error", err)
		}
		if err := os.Remove(tmpName); err != nil && !os.IsNotExist(err) {
			logger.Warn("failed to remove a temporary snapshot", "error", err)
		}
	}
	written, copyErr := copyDocumentUpload(tmp, upload)
	if copyErr != nil {
		cleanup()
		return "", copyErr
	}
	if closeErr := tmp.Close(); closeErr != nil {
		cleanup()
		return "", closeErr
	}
	if written == 0 {
		cleanup()
		return "", fmt.Errorf("refusing to store an empty snapshot")
	}
	// Read it back once. The file is named by its hash, so a copy that only
	// *looks* written (a truncated write, a full disk that reported success, a
	// filesystem that silently short-read) would be indistinguishable from a good
	// one for as long as nobody needed it — and the first person who needs it is
	// the one investigating a deleted source.
	actual, hashErr := sha256OfFile(tmpName)
	if hashErr != nil {
		cleanup()
		return "", hashErr
	}
	if actual != strings.ToLower(strings.TrimSpace(contentHash)) {
		cleanup()
		return "", fmt.Errorf("snapshot bytes do not hash to the revision identity")
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		cleanup()
		return "", err
	}
	if err := os.Rename(tmpName, abs); err != nil {
		cleanup()
		return "", err
	}
	return rel, nil
}

// copyDocumentUpload streams the upload into the destination and returns how many
// bytes it wrote. The file form exists because an HTTP upload can be 100 MiB: it
// is copied, never materialised.
func copyDocumentUpload(dst *os.File, upload documentUpload) (int64, error) {
	if upload.path == "" {
		written, err := dst.Write(upload.content)
		return int64(written), err
	}
	source, err := os.Open(upload.path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = source.Close() }()
	return io.Copy(dst, source)
}

func sha256OfFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// lookupDocumentSnapshotPath answers "is there a copy of these bytes here" for the
// revision writer. The record is a consequence of the file being there, never the
// other way round: recording a path that was never written would make the read
// side's `missing` the only thing that ever told the truth.
func (s *Service) lookupDocumentSnapshotPath(tenantID, contentHash string) string {
	rel, ok := documentSnapshotRelPath(tenantID, contentHash)
	if !ok {
		return ""
	}
	abs := s.resolveDocumentSnapshotPath(rel)
	if abs == "" {
		return ""
	}
	info, err := os.Stat(abs)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return ""
	}
	return rel
}

// purgeDocumentSnapshotIfUnreferenced drops the copy of these bytes once nothing in
// this tenant points at them any more.
//
// The two reference checks are the whole point: snapshots are shared by content
// hash, so "this row is gone" does not mean "these bytes can go". A *live* version
// row keeps the content of a revision even after the engine document was deleted
// (doc/363: retirement, restore and purge are three different facts) — live meaning a
// revision that is still a candidate or online, because a superseded or archived
// revision is history and nothing will ever read its bytes again; and a ledger
// row in any state except `deleted` still describes a source this tenant owns.
// Deleting on the first reference would break the other readers silently — the file
// is only noticed when someone opens an archived revision and finds nothing.
//
// Failures are logged and never returned: this runs inside a delete/purge path whose
// answer is about the engine document, and a copy that could not be removed is a
// cleanup debt, not a reason to tell the caller the source is still there.
func (s *Service) purgeDocumentSnapshotIfUnreferenced(ctx context.Context, tenantID, contentHash string) {
	rel, ok := documentSnapshotRelPath(tenantID, contentHash)
	if !ok {
		return
	}
	versions, err := s.Store.CountDocumentVersionsByContentHashInStatuses(ctx, tenantID,
		strings.ToLower(strings.TrimSpace(contentHash)), []string{
			model.DocumentVersionDraft, model.DocumentVersionPublishing, model.DocumentVersionActive,
		})
	if err != nil {
		logger.Warn("failed to count revisions before purging a snapshot", "tenant_id", tenantID, "error", err)
		return
	}
	if versions > 0 {
		return
	}
	ledgers, err := s.Store.CountLiveIncrementalLedgerByContentHash(ctx, tenantID, strings.ToLower(strings.TrimSpace(contentHash)))
	if err != nil {
		logger.Warn("failed to count live sources before purging a snapshot", "tenant_id", tenantID, "error", err)
		return
	}
	if ledgers > 0 {
		return
	}
	abs := s.resolveDocumentSnapshotPath(rel)
	if abs == "" {
		return
	}
	if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
		logger.Warn("failed to remove a document snapshot", "tenant_id", tenantID, "error", err)
	}
}
