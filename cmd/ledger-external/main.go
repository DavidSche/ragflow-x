// Command ledger-external reports engine documents that no incremental-ledger row
// references (`doc/421` package 2).
//
// On 151 (2026-12-18) that reading was 62 outside documents across six datasets. They
// are not automatically residue to delete: some belong to soft-deleted connectors whose
// source identity maps still own the base name, at least one is a live connector's
// probe document with no ledger row, and some have no source identity at all. The
// report puts each document into those buckets so a human can decide where cleanup
// would even belong.
//
// This command only reads. It does not download, rename, disable, delete, or write a
// ledger row — `doc/421` forbids touching the database before the classification is
// reviewed. There is deliberately no --yes flag.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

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
	report, err := svc.ListLedgerExternalDocuments(context.Background(), *tenantID)
	printReport(report, *tenantID)
	if err != nil {
		fatal(err)
	}
}

func printReport(report service.LedgerExternalReport, tenantID string) {
	summary := report.Summary
	tenant := tenantID
	if tenant == "" {
		tenant = "all"
	}
	fmt.Printf("ledger-external (read-only): %s\n", report.GeneratedAt.Format(time.RFC3339))
	fmt.Printf("tenant:                    %s\n", tenant)
	fmt.Printf("datasets scanned:          %d\n", summary.ScannedDatasets)
	fmt.Printf("datasets with outside:     %d\n", summary.DatasetsWithOutside)
	fmt.Printf("engine documents (scanned datasets): %d\n", summary.EngineDocuments)
	fmt.Printf("ledger rows:               %d (legacy=%d)\n", summary.LedgerRows, summary.LegacyRows)
	fmt.Printf("outside documents:         %d\n", summary.OutsideDocuments)
	fmt.Printf("  identity + deleted connector: %d\n", summary.IdentityDeletedConnector)
	fmt.Printf("  identity + live connector:    %d\n", summary.IdentityLiveConnector)
	fmt.Printf("  identity + missing connector: %d\n", summary.IdentityMissingConnector)
	fmt.Printf("  no source identity:           %d  (needs human decision; nothing is changed)\n", summary.NoSourceIdentity)
	fmt.Printf("connectors with outside:   %d (deleted/missing=%d)\n", summary.ConnectorsWithOutside, summary.DeletedConnectorsWithOutside)
	for _, dataset := range report.Datasets {
		fmt.Printf("\ndataset %s  tenant=%s  name=%q  engine=%s\n",
			dataset.DatasetID, dataset.TenantID, dataset.Name, dataset.EngineDatasetID)
		fmt.Printf("  engine_documents=%d ledger_rows=%d legacy_rows=%d outside=%d states=%s\n",
			dataset.EngineDocuments, dataset.LedgerRows, dataset.LegacyRows,
			dataset.OutsideDocuments, formatStates(dataset.LedgerStates))
		for _, connector := range dataset.Connectors {
			deleted := "no"
			if connector.Missing {
				deleted = "missing-row"
			} else if connector.DeletedAt != nil {
				deleted = connector.DeletedAt.UTC().Format(time.RFC3339)
			}
			name := connector.Name
			if name == "" {
				name = "(missing)"
			}
			fmt.Printf("  connector %s  name=%q  provider=%s  status=%s  enabled=%t  deleted=%s  ledger_rows=%d  identities=%d  outside=%d\n",
				connector.ID, name, connector.Provider, connector.Status, connector.Enabled,
				deleted, connector.LedgerRows, connector.IdentityRows, connector.OutsideDocuments)
		}
		for _, document := range dataset.Documents {
			fmt.Printf("  outside %s  name=%q  size=%d  chunks=%d  parse=%s  enabled=%s  create=%d  classification=%s\n",
				document.ID, document.Name, document.Size, document.ChunkCount,
				document.ParseStatus, document.Enabled, document.CreateTime, document.Classification)
			fmt.Printf("    identities=%s  logical_documents=%s  connectors=%s  same_name_ledger_rows=%d states=%s\n",
				joinOrNone(document.IdentityIDs), joinOrNone(document.LogicalDocumentIDs),
				joinOrNone(document.ConnectorIDs), document.SameNameLedgerRows,
				strings.Join(document.SameNameLedgerStates, ","))
		}
	}
}

func formatStates(states map[string]int) string {
	keys := make([]string, 0, len(states))
	for state := range states {
		keys = append(keys, state)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, state := range keys {
		parts = append(parts, fmt.Sprintf("%s:%d", state, states[state]))
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, ",")
}

func joinOrNone(values []string) string {
	if len(values) == 0 {
		return "-"
	}
	return strings.Join(values, ",")
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "ledger-external:", err)
	os.Exit(1)
}
