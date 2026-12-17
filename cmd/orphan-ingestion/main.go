// Command orphan-ingestion reports — and, only on an explicit word, removes — what the
// ingestion and compilation planes wrote for datasets whose link is already gone.
//
// doc/419 row 17 taught that a dataset delete is a cascade, and the 2026-12-17 pass
// found the second half of it: `DeleteDataset` and `ReconcileExternalResources` removed
// the link, the engine dataset and the governance plane while the ledger, the source
// snapshots, the source identities and the source event heads stayed. On 151 that was
// 1 450 / 381 / 890 / 666 rows over 182 vanished datasets, plus 944 closed change
// events, 74 artifact projections and one knowledge profile.
//
// Both removal paths cascade now, so no new ones appear. Existing rows are a decision,
// not housekeeping, which is why this tool reads before it writes:
//
//	go run ./cmd/orphan-ingestion                     # report only
//	go run ./cmd/orphan-ingestion --dataset-ids=a,b --yes
//	go run ./cmd/orphan-ingestion --dangling-identities --yes
//
// What is deliberately *not* in scope: `rgx_citation_reference` (what an answer cited)
// and `rgx_task` (what this machine was asked to parse). They answer questions about
// work that happened, and the dataset's disappearance does not make those answers
// false. An open change event is not removed either — the purge refuses the dataset,
// because an open event means the queue is still holding work for a container nobody
// can see.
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
	dangling := flag.Bool("dangling-identities", false, "also remove source identities whose logical document is gone")
	apply := flag.Bool("yes", false, "confirm removing the rows named by the report")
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

	groups, err := store.ListOrphanIngestionGroups(ctx, *tenantID)
	if err != nil {
		fatal(err)
	}
	identities, err := store.ListDanglingSourceIdentities(ctx, *tenantID)
	if err != nil {
		fatal(err)
	}

	var total repository.OrphanIngestionGroup
	openEvents := int64(0)
	for _, group := range groups {
		total.Ledger += group.Ledger
		total.Snapshots += group.Snapshots
		total.Identities += group.Identities
		total.EventHeads += group.EventHeads
		total.ClosedChangeEvents += group.ClosedChangeEvents
		total.ArtifactProjections += group.ArtifactProjections
		total.KnowledgeProfiles += group.KnowledgeProfiles
		openEvents += group.OpenChangeEvents
	}
	fmt.Println("datasets whose link is gone:", len(groups))
	fmt.Printf("  ledger rows:             %d\n", total.Ledger)
	fmt.Printf("  source snapshots:        %d\n", total.Snapshots)
	fmt.Printf("  source identities:       %d\n", total.Identities)
	fmt.Printf("  source event heads:      %d\n", total.EventHeads)
	fmt.Printf("  closed change events:    %d\n", total.ClosedChangeEvents)
	fmt.Printf("  artifact projections:    %d\n", total.ArtifactProjections)
	fmt.Printf("  knowledge profiles:      %d\n", total.KnowledgeProfiles)
	fmt.Printf("  removable total:          %d\n", total.Rows())
	if openEvents > 0 {
		fmt.Printf("  open change events:      %d (these datasets are refused by the purge; reconcile them first)\n", openEvents)
	}
	fmt.Printf("identities whose document is gone: %d\n", len(identities))

	sorted := append([]repository.OrphanIngestionGroup(nil), groups...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Rows() > sorted[j].Rows() })
	for _, group := range sorted {
		fmt.Printf("  %s  tenant=%s  ledger=%d snapshots=%d identities=%d heads=%d events=%d projections=%d profiles=%d",
			group.DatasetID, group.TenantID, group.Ledger, group.Snapshots, group.Identities,
			group.EventHeads, group.ClosedChangeEvents, group.ArtifactProjections, group.KnowledgeProfiles)
		if group.OpenChangeEvents > 0 {
			fmt.Printf(" open=%d", group.OpenChangeEvents)
		}
		fmt.Println()
	}
	for _, identity := range identities {
		fmt.Printf("  dangling identity %s  dataset=%s  key=%q  document=%s\n",
			identity.ID, identity.DatasetID, identity.SourceKey, identity.LogicalDocumentID)
	}

	if strings.TrimSpace(*datasetIDs) == "" && !*dangling {
		if *apply {
			fatal(fmt.Errorf("--yes needs --dataset-ids or --dangling-identities: the report is the list, nothing is deleted by pattern"))
		}
		fmt.Println("report only: pass --dataset-ids=<ids from above> --yes (and/or --dangling-identities --yes) to remove them")
		return
	}
	if !*apply {
		fatal(fmt.Errorf("refusing to delete without --yes"))
	}

	if strings.TrimSpace(*datasetIDs) != "" {
		// Only ids the report itself named are accepted, each with the tenant the report
		// gives it: a typo must be a no-op, not a cross-tenant delete.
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
		var cascaded repository.DatasetIngestionCascade
		var remainders repository.OrphanIngestionRemainders
		for _, target := range targets {
			removed, err := store.DeleteIngestionRowsByDataset(ctx, target.tenantID, target.datasetID)
			if err != nil {
				fatal(err)
			}
			// The audit classes go second: if the purge refuses (an open change event),
			// the ingestion rows are already gone and a rerun finishes the job.
			rest, err := store.PurgeOrphanIngestionRemainders(ctx, target.tenantID, target.datasetID)
			if err != nil {
				fatal(fmt.Errorf("%s: %d ledger rows removed, but: %w", target.datasetID, removed.Ledger, err))
			}
			cascaded.Ledger += removed.Ledger
			cascaded.Snapshots += removed.Snapshots
			cascaded.Identities += removed.Identities
			cascaded.EventHeads += removed.EventHeads
			remainders.ClosedChangeEvents += rest.ClosedChangeEvents
			remainders.ArtifactProjections += rest.ArtifactProjections
			remainders.KnowledgeProfiles += rest.KnowledgeProfiles
			fmt.Printf("removed %s: ledger=%d snapshots=%d identities=%d heads=%d events=%d projections=%d profiles=%d\n",
				target.datasetID, removed.Ledger, removed.Snapshots, removed.Identities, removed.EventHeads,
				rest.ClosedChangeEvents, rest.ArtifactProjections, rest.KnowledgeProfiles)
		}
		fmt.Printf("total removed: ledger=%d snapshots=%d identities=%d heads=%d events=%d projections=%d profiles=%d\n",
			cascaded.Ledger, cascaded.Snapshots, cascaded.Identities, cascaded.EventHeads,
			remainders.ClosedChangeEvents, remainders.ArtifactProjections, remainders.KnowledgeProfiles)
	}

	if *dangling {
		ids := make([]string, 0, len(identities))
		for _, identity := range identities {
			ids = append(ids, identity.ID)
		}
		removed, err := store.DeleteSourceIdentities(ctx, ids)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("removed dangling identities: %d\n", removed)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "orphan-ingestion:", err)
	os.Exit(1)
}
