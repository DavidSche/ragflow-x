// Command orphan-documents reports — and, only on an explicit word, removes — the
// logical documents left behind by datasets that are already gone.
//
// doc/419 row 17: deleting a dataset used to remove the engine dataset and the link
// while every logical document of it stayed readable, so `GET /logical-documents/{id}`
// answered 200 with a `dataset_id` whose own read answered 404. On 151 (2026-12-16)
// that was 845 of 1 261 documents across 167 vanished datasets, all with zero
// revisions — shells, not history.
//
// The cascade now stops new ones (`DeleteLogicalDocumentsByDataset`, called from both
// removal paths: dataset.go and reconciliation.go). Existing rows are a decision, not
// housekeeping: run this with no arguments to read the numbers, then pass the exact
// dataset ids from that report together with --yes to remove them. Nothing is deleted
// by pattern, and the delete is the same repository method the cascade uses.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func main() {
	configPath := flag.String("config", "config/config.yaml", "application YAML config path")
	tenantID := flag.String("tenant", "", "limit to one tenant id (default: every tenant)")
	datasetIDs := flag.String("dataset-ids", "", "comma-separated dataset ids to clean up, taken from the report")
	apply := flag.Bool("yes", false, "confirm removing the named datasets' documents")
	flag.Parse()

	cfg, err := config.Load(*configPath)
	if err != nil {
		fatal(err)
	}
	gdb, err := db.Open(cfg.Database)
	if err != nil {
		fatal(err)
	}
	defer func() {
		if sqlDB, dbErr := gdb.DB(); dbErr == nil {
			_ = sqlDB.Close()
		}
	}()
	store := repository.NewStore(gdb)
	ctx := context.Background()

	groups, err := store.ListOrphanLogicalDocumentGroups(ctx, *tenantID)
	if err != nil {
		fatal(err)
	}
	versions, attempts, err := store.CountOrphanLogicalDocumentRevisions(ctx, *tenantID)
	if err != nil {
		fatal(err)
	}
	documents := int64(0)
	for _, group := range groups {
		documents += group.Documents
	}
	fmt.Printf("orphan logical documents: %d\n", documents)
	fmt.Printf("their revisions:          %d\n", versions)
	fmt.Printf("their publish attempts:   %d\n", attempts)
	fmt.Printf("datasets that are gone:   %d\n", len(groups))
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].Documents != groups[j].Documents {
			return groups[i].Documents > groups[j].Documents
		}
		return groups[i].DatasetID < groups[j].DatasetID
	})
	for _, group := range groups {
		fmt.Printf("  %s  tenant=%s  documents=%d\n", group.DatasetID, group.TenantID, group.Documents)
	}

	if strings.TrimSpace(*datasetIDs) == "" {
		if *apply {
			fatal(fmt.Errorf("--yes needs --dataset-ids: the report is the list, nothing is deleted by pattern"))
		}
		fmt.Println("report only: pass --dataset-ids=<ids from above> --yes to remove them")
		return
	}
	if !*apply {
		fatal(fmt.Errorf("refusing to delete without --yes"))
	}

	// Only ids the report itself named are accepted, each deleted with the tenant the
	// report gives it: a typo must be a no-op, not a cross-tenant delete.
	type tenantDataset struct{ tenantID, datasetID string }
	allowed := make(map[tenantDataset]struct{}, len(groups))
	for _, group := range groups {
		allowed[tenantDataset{group.TenantID, group.DatasetID}] = struct{}{}
	}
	var targets []tenantDataset
	for _, raw := range strings.Split(*datasetIDs, ",") {
		datasetID := strings.TrimSpace(raw)
		if datasetID == "" {
			continue
		}
		match, found := tenantDataset{}, false
		for candidate := range allowed {
			if candidate.datasetID == datasetID {
				match, found = candidate, true
				break
			}
		}
		if !found {
			fatal(fmt.Errorf("dataset %s is not in the orphan report; rerun without --dataset-ids to see the current list", datasetID))
		}
		targets = append(targets, match)
	}
	if len(targets) == 0 {
		fatal(fmt.Errorf("no dataset ids given"))
	}

	var totalDocuments, totalVersions, totalAttempts int64
	for _, target := range targets {
		removedDocuments, removedVersions, removedAttempts, err := store.DeleteLogicalDocumentsByDataset(ctx, target.tenantID, target.datasetID)
		if err != nil {
			fatal(err)
		}
		totalDocuments += removedDocuments
		totalVersions += removedVersions
		totalAttempts += removedAttempts
		fmt.Printf("removed %s: documents=%d versions=%d attempts=%d\n",
			target.datasetID, removedDocuments, removedVersions, removedAttempts)
	}
	fmt.Printf("total removed: documents=%d versions=%d attempts=%d\n", totalDocuments, totalVersions, totalAttempts)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "orphan-documents:", err)
	os.Exit(1)
}
