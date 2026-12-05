package service

// doc/376: the writer for `content_snapshot_path` (doc/306 §7.3).
//
// The fixture sets `DataDir` to a temporary directory per test: `newAuthzSvc` leaves it
// empty, which is itself one of the cases below ("a deployment with nowhere to keep
// copies must not fall back to the working directory").

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func sha256HexOf(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// snapshotFixture is one tenant with a scratch DataDir.
func snapshotFixture(t *testing.T) (*Service, string, string) {
	t.Helper()
	svc, _, tenant, dataset := createIncrementalFixture(t)
	svc.DataDir = t.TempDir()
	return svc, tenant.ID, dataset.ID
}

func TestKeepingACopyStoresTheBytesUnderTheirOwnHash(t *testing.T) {
	svc, tenantID, _ := snapshotFixture(t)
	hash := sha256HexOf("the original bytes")

	rel, err := svc.saveDocumentSnapshot(tenantID, hash, uploadFromBytes([]byte("the original bytes")))
	if err != nil {
		t.Fatalf("save snapshot: %v", err)
	}
	// The location is the identity: <dir>/<tenant>/<hash[:2]>/<hash>, with `/`
	// separators so a database restored on another platform still resolves.
	if rel != "document-snapshots/"+tenantID+"/"+hash[:2]+"/"+hash {
		t.Fatalf("snapshot location is not derived from the hash: %q", rel)
	}
	abs := filepath.Join(svc.DataDir, filepath.FromSlash(rel))
	stored, err := os.ReadFile(abs)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	if string(stored) != "the original bytes" {
		t.Fatalf("snapshot content drift: %q", string(stored))
	}
	// Windows has no POSIX permission bits: the owner-only mode is asserted where the
	// platform can express it, and the file is still created inside a 0700 directory.
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(abs); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("snapshot must not be world readable: %v %v", info, err)
		}
	}
}

func TestTheSameBytesAreOneFile(t *testing.T) {
	svc, tenantID, _ := snapshotFixture(t)
	hash := sha256HexOf("shared")

	first, err := svc.saveDocumentSnapshot(tenantID, hash, uploadFromBytes([]byte("shared")))
	if err != nil {
		t.Fatalf("first save: %v", err)
	}
	second, err := svc.saveDocumentSnapshot(tenantID, hash, uploadFromBytes([]byte("shared")))
	if err != nil {
		t.Fatalf("second save: %v", err)
	}
	if first != second {
		t.Fatalf("the same bytes produced two locations: %q %q", first, second)
	}
	entries, err := os.ReadDir(filepath.Dir(filepath.Join(svc.DataDir, filepath.FromSlash(first))))
	if err != nil {
		t.Fatalf("list snapshot dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected one file for one hash, found %d", len(entries))
	}
}

func TestAnIdentityThatIsNotASafeSegmentNeverBecomesAPath(t *testing.T) {
	svc, tenantID, _ := snapshotFixture(t)
	hash := sha256HexOf("bytes")

	for _, testCase := range []struct{ name, tenant, hash string }{
		{"traversal in the tenant", "../" + tenantID, hash},
		{"separator in the tenant", tenantID + "/x", hash},
		{"traversal in the hash", tenantID, "../../etc/passwd"},
		{"hash that is not hex", tenantID, strings.Repeat("z", 64)},
		{"short hash", tenantID, "abc"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if _, err := svc.saveDocumentSnapshot(testCase.tenant, testCase.hash, uploadFromBytes([]byte("bytes"))); err == nil {
				t.Fatalf("an unsafe identity was accepted: tenant=%q hash=%q", testCase.tenant, testCase.hash)
			}
			// Nothing may be written outside the snapshot root — and here, nothing at all.
			outside := filepath.Join(svc.DataDir, "..", "etc")
			if _, err := os.Stat(outside); err == nil {
				t.Fatalf("snapshot escaped the data directory")
			}
		})
	}
}

func TestCopyThatDoesNotHashToItsNameIsRefusedAndLeavesNothing(t *testing.T) {
	svc, tenantID, _ := snapshotFixture(t)
	claimed := sha256HexOf("what the caller says")

	if _, err := svc.saveDocumentSnapshot(tenantID, claimed, uploadFromBytes([]byte("what the disk got"))); err == nil {
		t.Fatal("a copy whose bytes do not hash to its name must be refused")
	}
	// The temporary file must be gone: a half-written copy under a name nobody
	// verified is exactly the thing the read side would later report as `present`.
	walkErr := filepath.Walk(filepath.Join(svc.DataDir, documentSnapshotDir), func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil // the directory may not exist at all, which is also clean
		}
		if !info.IsDir() {
			t.Fatalf("a refused snapshot left a file behind: %s", path)
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walk snapshot root: %v", walkErr)
	}
}

func TestAnEmptyDocumentIsNotStored(t *testing.T) {
	svc, tenantID, _ := snapshotFixture(t)
	if _, err := svc.saveDocumentSnapshot(tenantID, sha256HexOf(""), uploadFromBytes(nil)); err == nil {
		t.Fatal("an empty body is not a document and must not be stored as one")
	}
}

func TestADeploymentWithNoDataDirKeepsNothing(t *testing.T) {
	svc, _, tenant, _ := createIncrementalFixture(t)
	svc.DataDir = ""
	if _, err := svc.saveDocumentSnapshot(tenant.ID, sha256HexOf("bytes"), uploadFromBytes([]byte("bytes"))); err == nil {
		t.Fatal("an unset DataDir must not fall back to the working directory")
	}
	if path := svc.lookupDocumentSnapshotPath(tenant.ID, sha256HexOf("bytes")); path != "" {
		t.Fatalf("a deployment with nowhere to write must record nothing: %q", path)
	}
}

func TestARevisionRecordsACopyOnlyWhenTheFileIsThere(t *testing.T) {
	svc, tenantID, _ := snapshotFixture(t)
	content := "policy v1"
	hash := sha256HexOf(content)

	if _, err := svc.saveDocumentSnapshot(tenantID, hash, uploadFromBytes([]byte(content))); err != nil {
		t.Fatalf("save snapshot: %v", err)
	}
	withCopy := createLogicalRevision(t, svc, tenantID, "policy.md", hash)
	if withCopy.ContentSnapshotPath == "" {
		t.Fatal("a revision whose bytes are on disk must record where they are")
	}
	if withCopy.ContentSnapshotStatus != model.ContentSnapshotPresent {
		t.Fatalf("expected present, got %q", withCopy.ContentSnapshotStatus)
	}

	// A revision registered for bytes this deployment never received records nothing:
	// the API accepts a hash from a client, and pretending to have a copy is the lie
	// the `missing`/`not_recorded` split exists to prevent.
	withoutCopy := createLogicalRevision(t, svc, tenantID, "other.md", sha256HexOf("never uploaded here"))
	if withoutCopy.ContentSnapshotPath != "" {
		t.Fatalf("a revision with no copy must not record a location: %q", withoutCopy.ContentSnapshotPath)
	}
	if withoutCopy.ContentSnapshotStatus != model.ContentSnapshotNotRecorded {
		t.Fatalf("expected not_recorded, got %q", withoutCopy.ContentSnapshotStatus)
	}
}

func TestARecordedPathWhoseFileIsGoneReadsAsMissing(t *testing.T) {
	svc, tenantID, _ := snapshotFixture(t)
	content := "policy v2"
	hash := sha256HexOf(content)
	if _, err := svc.saveDocumentSnapshot(tenantID, hash, uploadFromBytes([]byte(content))); err != nil {
		t.Fatalf("save snapshot: %v", err)
	}
	revision := createLogicalRevision(t, svc, tenantID, "policy.md", hash)

	abs := filepath.Join(svc.DataDir, filepath.FromSlash(revision.ContentSnapshotPath))
	if err := os.Remove(abs); err != nil {
		t.Fatalf("remove snapshot: %v", err)
	}
	versions, _, err := svc.ListDocumentVersions(t.Context(), tenantID, revision.LogicalDocumentID, 1, 50)
	if err != nil {
		t.Fatalf("list versions: %v", err)
	}
	if len(versions) != 1 {
		t.Fatalf("expected one revision, got %d", len(versions))
	}
	// The column still says where it was. Saying `present` because the string is
	// non-empty is the defect: the reader wants to know whether the bytes are there.
	if versions[0].ContentSnapshotStatus != model.ContentSnapshotMissing {
		t.Fatalf("expected missing after the file was removed, got %q", versions[0].ContentSnapshotStatus)
	}
}

func TestUploadingKeepsACopyAndReUploadingRepairsOne(t *testing.T) {
	svc, tenantID, datasetID := snapshotFixture(t)
	content := []byte("connector snapshot item")
	hash := sha256HexOf(string(content))

	if _, err := svc.UploadDocumentWithSourceKey(t.Context(), tenantID, datasetID, "admin", "policy.md", "connector:policy:1", content); err != nil {
		t.Fatalf("upload: %v", err)
	}
	rel, ok := documentSnapshotRelPath(tenantID, hash)
	if !ok {
		t.Fatal("derived path for the uploaded bytes is not resolvable")
	}
	abs := filepath.Join(svc.DataDir, filepath.FromSlash(rel))
	if _, err := os.Stat(abs); err != nil {
		t.Fatalf("upload did not keep a copy: %v", err)
	}

	// The copy is written before the "unchanged revision" decision, so an upload that
	// creates no new revision still repairs a copy that a purge or a lost volume took.
	if err := svc.SyncTaskProgress(t.Context(), tenantID); err != nil {
		t.Fatalf("sync parse progress: %v", err)
	}
	if err := os.Remove(abs); err != nil {
		t.Fatalf("remove snapshot: %v", err)
	}
	if _, err := svc.UploadDocumentWithSourceKey(t.Context(), tenantID, datasetID, "admin", "policy.md", "connector:policy:1", content); err != nil {
		t.Fatalf("re-upload: %v", err)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Fatalf("an unchanged re-upload must repair the missing copy: %v", err)
	}
}

func TestAPurgeKeepsTheCopyARevisionStillNeeds(t *testing.T) {
	svc, tenantID, datasetID := snapshotFixture(t)
	content := []byte("still cited")
	hash := sha256HexOf(string(content))
	if _, err := svc.UploadDocumentWithSourceKey(t.Context(), tenantID, datasetID, "admin", "policy.md", "connector:policy:1", content); err != nil {
		t.Fatalf("upload: %v", err)
	}
	// A revision row of this tenant points at the same bytes (snapshots are shared by
	// hash), so the ledger row going away must not take the file with it.
	createLogicalRevision(t, svc, tenantID, "policy.md", hash)

	rows := mustLedgerRows(t, svc, tenantID, datasetID)
	svc.markIncrementalLedgerDeleted(t.Context(), tenantID, datasetID, []string{rows[0].RAGFlowDocumentID})

	rel, _ := documentSnapshotRelPath(tenantID, hash)
	if _, err := os.Stat(filepath.Join(svc.DataDir, filepath.FromSlash(rel))); err != nil {
		t.Fatalf("a copy another revision still needs was removed: %v", err)
	}
}

func TestAPurgeRemovesTheCopyOnceNoLiveOwnerRemains(t *testing.T) {
	svc, tenantID, datasetID := snapshotFixture(t)
	content := []byte("gone for good")
	hash := sha256HexOf(string(content))
	if _, err := svc.UploadDocumentWithSourceKey(t.Context(), tenantID, datasetID, "admin", "policy.md", "connector:policy:1", content); err != nil {
		t.Fatalf("upload: %v", err)
	}
	rel, _ := documentSnapshotRelPath(tenantID, hash)
	abs := filepath.Join(svc.DataDir, filepath.FromSlash(rel))
	if _, err := os.Stat(abs); err != nil {
		t.Fatalf("upload did not keep a copy: %v", err)
	}

	rows := mustLedgerRows(t, svc, tenantID, datasetID)
	svc.markIncrementalLedgerDeleted(t.Context(), tenantID, datasetID, []string{rows[0].RAGFlowDocumentID})

	if _, err := os.Stat(abs); !os.IsNotExist(err) {
		t.Fatalf("a purged source kept its bytes on disk: %v", err)
	}
	// The tombstone is still there: removing the copy must not remove the record of
	// what was here (doc/363 — retirement, restore and purge are three facts).
	rows = mustLedgerRows(t, svc, tenantID, datasetID)
	if len(rows) != 1 || rows[0].State != model.IncrementalStateDeleted {
		t.Fatalf("the ledger row did not survive as a tombstone: %+v", rows)
	}
}

func TestASecondSourceWithTheSameBytesKeepsTheCopy(t *testing.T) {
	svc, tenantID, datasetID := snapshotFixture(t)
	content := []byte("two sources, one file")
	hash := sha256HexOf(string(content))
	for _, sourceKey := range []string{"connector:a:1", "connector:b:1"} {
		if _, err := svc.UploadDocumentWithSourceKey(t.Context(), tenantID, datasetID, "admin", sourceKey+".md", sourceKey, content); err != nil {
			t.Fatalf("upload %s: %v", sourceKey, err)
		}
	}
	rows := mustLedgerRows(t, svc, tenantID, datasetID)
	if len(rows) != 2 {
		t.Fatalf("expected two ledger rows, got %d", len(rows))
	}
	svc.markIncrementalLedgerDeleted(t.Context(), tenantID, datasetID, []string{rows[0].RAGFlowDocumentID})

	rel, _ := documentSnapshotRelPath(tenantID, hash)
	if _, err := os.Stat(filepath.Join(svc.DataDir, filepath.FromSlash(rel))); err != nil {
		t.Fatalf("the copy of a source that is still live was removed: %v", err)
	}
}

func TestTheQueueAnswersWhetherTheOriginalIsStillThere(t *testing.T) {
	// The approver's question before saying yes is "can anyone re-read what I am about to
	// publish". The queue embeds the revision, so without a computed status it would carry
	// the raw column — and an empty status on a row that has a recorded path is exactly the
	// ambiguity doc/376 exists to remove.
	svc, tenantID, datasetID := snapshotFixture(t)
	content := "queue v1"
	hash := sha256HexOf(content)
	if _, err := svc.saveDocumentSnapshot(tenantID, hash, uploadFromBytes([]byte(content))); err != nil {
		t.Fatalf("save snapshot: %v", err)
	}
	withCopy := createLogicalRevision(t, svc, tenantID, "policy.md", hash)
	withoutCopy := createLogicalRevision(t, svc, tenantID, "other.md", sha256HexOf("never here"))

	queue, err := svc.ListPublishQueue(t.Context(), tenantID, datasetID, PublishQueueFilter{}, 1, 50)
	if err != nil {
		t.Fatalf("list publish queue: %v", err)
	}
	states := map[string]string{}
	for _, item := range queue.Items {
		states[item.ID] = item.ContentSnapshotStatus
	}
	if states[withCopy.ID] != model.ContentSnapshotPresent {
		t.Fatalf("the row whose bytes are on disk reads %q", states[withCopy.ID])
	}
	if states[withoutCopy.ID] != model.ContentSnapshotNotRecorded {
		t.Fatalf("the row with no copy reads %q", states[withoutCopy.ID])
	}
}

func TestAStoredLocationThatEscapesTheRootIsNotTrusted(t *testing.T) {
	// The column is a string from the database, and the database is not the only writer
	// that ever touches it (a restore of an old dump, a hand-applied fix). Resolving it
	// with `filepath.Join` alone would stat whatever the row names, so the reader must
	// re-derive the location and refuse anything that cleans outside the root.
	svc, tenantID, _ := snapshotFixture(t)
	revision := createLogicalRevision(t, svc, tenantID, "escape.md", sha256HexOf("bytes"))
	raw, ok := svc.Store.(repository.RawDBProvider)
	if !ok {
		t.Fatal("this test needs the gorm-backed store")
	}
	// Raw SQL keeps the seeding explicit: the point is what the reader does with a
	// location it did not write.
	if _, err := raw.RawDB().Exec(
		`UPDATE rgx_document_version SET content_snapshot_path = ? WHERE id = ?`,
		"../../etc/passwd", revision.ID,
	); err != nil {
		t.Fatalf("store a hostile location: %v", err)
	}

	versions, _, err := svc.ListDocumentVersions(t.Context(), tenantID, revision.LogicalDocumentID, 1, 50)
	if err != nil {
		t.Fatalf("list versions: %v", err)
	}
	if len(versions) != 1 {
		t.Fatalf("expected one revision, got %d", len(versions))
	}
	// Not `missing`: `missing` would say "a copy was here and is gone", which is a claim
	// this row is not entitled to make about a path outside the snapshot root.
	if versions[0].ContentSnapshotStatus != model.ContentSnapshotNotRecorded {
		t.Fatalf("an unresolvable location read as %q", versions[0].ContentSnapshotStatus)
	}
	if resolved := svc.resolveDocumentSnapshotPath("../../etc/passwd"); resolved != "" {
		t.Fatalf("a location outside the snapshot root was resolved to %q", resolved)
	}
}

// createLogicalRevision registers one revision with the given content hash through the
// service, so `content_snapshot_path` is decided by the writer under test.
func createLogicalRevision(t *testing.T, svc *Service, tenantID, name, contentHash string) *model.DocumentVersion {
	t.Helper()
	logical, err := svc.CreateLogicalDocument(t.Context(), tenantID, "admin", LogicalDocumentInput{
		DatasetID: singleDatasetIDForTenant(t, svc, tenantID),
		Name:      name,
	})
	if err != nil {
		t.Fatalf("create logical document: %v", err)
	}
	version, created, err := svc.CreateDocumentVersion(t.Context(), tenantID, logical.ID, "admin", DocumentVersionInput{
		RAGFlowDocumentID: id.New(),
		ContentHash:       contentHash,
		EffectiveFrom:     time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("create document version: %v", err)
	}
	if !created {
		t.Fatal("expected a new revision")
	}
	return version
}

func singleDatasetIDForTenant(t *testing.T, svc *Service, tenantID string) string {
	t.Helper()
	datasets, err := svc.ListDatasets(t.Context(), tenantID, repository.DatasetFilter{})
	if err != nil {
		t.Fatalf("list datasets: %v", err)
	}
	if len(datasets) == 0 {
		t.Fatal("the fixture tenant has no dataset")
	}
	return datasets[0].ID
}

func mustLedgerRows(t *testing.T, svc *Service, tenantID, datasetID string) []model.IncrementalLedger {
	t.Helper()
	rows, err := svc.Store.ListIncrementalLedger(t.Context(), tenantID, datasetID)
	if err != nil {
		t.Fatalf("list ledger: %v", err)
	}
	return rows
}
