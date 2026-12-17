// Command legacy-revisions reports — and, only on an explicit word, records — the engine
// documents that existed before the ledger did (doc/develop/419 row 19).
//
// The failure it repairs: a dataset that predates the ledger can hold six documents for one
// source name (`name.md`, `name(1).md` … `name(5).md`) and one ledger row pointing at the
// newest. The name rule can only name documents the ledger has a row for, so the served
// revision never gets its canonical name — it is held by a document nothing in the product
// can move, and every pass refuses with the same sentence. On 151 (2026-12-17) that was 13
// sources in `删除练习-PG`, all 13 byte-identical to the revision the ledger already
// recorded.
//
// Adoption is evidence, not resemblance: the document's downloaded bytes must hash to a
// `content_sha256` this source already has. A name that looks like a duplicate only chooses
// which source to ask.
//
//	go run ./cmd/legacy-revisions                          # report only
//	go run ./cmd/legacy-revisions --dataset-ids=<id> --yes  # record them
//
// What it deliberately does not do: delete, disable or re-parse the engine documents. They
// become archived ledger rows (`replaced`, `legacy`) under the name `<source> (legacy).ext`,
// and their chunks keep answering exactly as they did.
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
	"github.com/ragflow-x/ragflow-x/internal/pkg/jwt"
	"github.com/ragflow-x/ragflow-x/internal/provider"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

func main() {
	configPath := flag.String("config", "config/config.yaml", "application YAML config path")
	tenantID := flag.String("tenant", "", "limit to one tenant id (default: every tenant)")
	datasetIDs := flag.String("dataset-ids", "", "comma-separated dataset ids to adopt into, taken from the report")
	apply := flag.Bool("yes", false, "confirm recording the revisions named by the report")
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
	client, err := provider.NewRAGFlow(cfg.RAGFlow)
	if err != nil {
		fatal(err)
	}
	svc := service.New(repository.NewStore(gdb), client,
		jwt.NewManager(cfg.App.JWTSecret, cfg.App.JWTExpireHours), cfg.App.DataDir)
	ctx := context.Background()

	var ids []string
	if strings.TrimSpace(*datasetIDs) != "" {
		for _, raw := range strings.Split(*datasetIDs, ",") {
			if datasetID := strings.TrimSpace(raw); datasetID != "" {
				ids = append(ids, datasetID)
			}
		}
	}
	if !*apply {
		// The report is gathered with the same evidence the write uses — download and
		// hash included — so "would adopt" is a reading, not an opinion.
		rows, err := svc.AdoptLegacyRevisions(ctx, *tenantID, ids, false)
		printReport(rows, false)
		if err != nil {
			fatal(err)
		}
		fmt.Println("report only: pass --dataset-ids=<ids from above> --yes to record them")
		return
	}
	if len(ids) == 0 {
		// A write needs a named target: "--yes" on the whole workspace would adopt into
		// every dataset at once, and the report is what a person read before deciding.
		fatal(fmt.Errorf("--yes needs --dataset-ids: the report is the list, nothing is adopted by pattern"))
	}
	rows, err := svc.AdoptLegacyRevisions(ctx, *tenantID, ids, true)
	printReport(rows, true)
	if err != nil {
		fatal(err)
	}
}

func printReport(rows []service.LegacyRevisionAdoption, applied bool) {
	counts := map[string]int{}
	for _, row := range rows {
		counts[row.Verdict]++
	}
	ordered := append([]service.LegacyRevisionAdoption(nil), rows...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].DatasetID != ordered[j].DatasetID {
			return ordered[i].DatasetID < ordered[j].DatasetID
		}
		if ordered[i].SourceKey != ordered[j].SourceKey {
			return ordered[i].SourceKey < ordered[j].SourceKey
		}
		return ordered[i].EngineName < ordered[j].EngineName
	})
	for _, row := range ordered {
		fmt.Printf("%-13s dataset=%s source=%q document=%s rev=%d of_rev=%d size=%d\n    engine name: %s\n    sha256: %s\n",
			row.Verdict, row.DatasetID, row.SourceKey, row.EngineDocumentID,
			row.Revision, row.MatchedRevision, row.EngineSize, row.EngineName, row.ContentSHA256)
		if row.Reason != "" {
			fmt.Printf("    reason: %s\n", row.Reason)
		}
	}
	fmt.Printf("candidates: adopted=%d would_adopt=%d no_evidence=%d applied=%t\n",
		counts["adopted"], counts["would-adopt"], counts["no-evidence"], applied)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "legacy-revisions:", err)
	os.Exit(1)
}
