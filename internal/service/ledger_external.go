package service

// Read-only reconciliation of engine documents that no incremental-ledger row references
// (`doc/421` package 2).
//
// The report deliberately writes nothing: no download, no rename, no disable, no delete,
// no ledger row. The three existing operator tools (`legacy-revisions`, `orphan-documents`,
// `orphan-ingestion`) all keep the same shape — report first, act only on an explicit id —
// and this one stops at the report because `doc/421` bans touching the database before
// the classification is reviewed.
//
// The questions the report has to answer are therefore properties of what is already on
// disk, not guesses from names:
//   - which dataset holds the documents, and how many ledger rows / legacy rows it has;
//   - which connector instances ever owned that dataset (including soft-deleted ones, whose
//     rows `ListConnectorsForDataset` hides);
//   - whether an outside document still has a source identity map (matched by the source
//     key's `connector:<id>:<base>` namespace and the document's base name after stripping
//     engine duplicate / legacy suffixes), and whether the matched connector is gone.
//
// The last distinction is what keeps the report honest: a document with a source identity
// under a deleted connector is residue of a binding disposal, while a document with no
// source identity at all cannot be attributed by the ledger and is reported separately for
// a human to decide about.

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

const (
	LedgerExternalIdentityDeletedConnector = "identity_deleted_connector"
	LedgerExternalIdentityLiveConnector    = "identity_live_connector"
	LedgerExternalIdentityMissingConnector = "identity_missing_connector"
	LedgerExternalNoSourceIdentity         = "no_source_identity"
)

// LedgerExternalReport is the whole read-only reading. Counts are deterministic for one
// snapshot: links, connectors, ledger rows and identities come from the database, engine
// documents from one listing per dataset.
type LedgerExternalReport struct {
	GeneratedAt time.Time
	TenantID    string
	Summary     LedgerExternalSummary
	Datasets    []LedgerExternalDataset
}

type LedgerExternalSummary struct {
	ScannedDatasets              int
	DatasetsWithOutside          int
	EngineDocuments              int
	LedgerRows                   int
	LegacyRows                   int
	OutsideDocuments             int
	IdentityMatched              int
	IdentityDeletedConnector     int
	IdentityLiveConnector        int
	IdentityMissingConnector     int
	NoSourceIdentity             int
	ConnectorsWithOutside        int
	DeletedConnectorsWithOutside int
}

type LedgerExternalDataset struct {
	DatasetID        string
	TenantID         string
	Name             string
	EngineDatasetID  string
	EngineDocuments  int
	LedgerRows       int
	LegacyRows       int
	LedgerStates     map[string]int
	OutsideDocuments int
	Connectors       []LedgerExternalConnector
	Documents        []LedgerExternalDocument
}

type LedgerExternalConnector struct {
	ID               string
	Name             string
	Provider         string
	Status           string
	Enabled          bool
	DeletedAt        *time.Time
	Missing          bool
	LedgerRows       int
	IdentityRows     int
	OutsideDocuments int
}

type LedgerExternalDocument struct {
	ID                   string
	Name                 string
	Size                 int64
	ChunkCount           int64
	ParseStatus          string
	Enabled              string
	CreateTime           int64
	UpdateTime           int64
	Classification       string
	IdentityIDs          []string
	LogicalDocumentIDs   []string
	ConnectorIDs         []string
	SameNameLedgerRows   int
	SameNameLedgerStates []string
}

// ListLedgerExternalDocuments answers "what is in the engine that the ledger does not
// describe" for one tenant, or for every tenant when tenantID is empty.
func (s *Service) ListLedgerExternalDocuments(ctx context.Context, tenantID string) (LedgerExternalReport, error) {
	report := LedgerExternalReport{GeneratedAt: time.Now().UTC(), TenantID: tenantID}
	links, err := s.Store.ListAllDatasetLinks(ctx, repository.DatasetFilter{TenantID: tenantID})
	if err != nil {
		return report, err
	}
	var failures []error
	for index := range links {
		link := links[index]
		if strings.TrimSpace(link.RAGFlowDatasetID) == "" {
			continue
		}
		report.Summary.ScannedDatasets++
		documents, err := s.RAGFlow.ListDocuments(ctx, link.RAGFlowDatasetID)
		if err != nil {
			failures = append(failures, fmt.Errorf("ledger external: list %s: %w", link.ID, err))
			continue
		}
		rows, err := s.Store.ListIncrementalLedger(ctx, link.TenantID, link.ID)
		if err != nil {
			failures = append(failures, fmt.Errorf("ledger external: read ledger of %s: %w", link.ID, err))
			continue
		}
		identities, err := s.listAllSourceIdentityMaps(ctx, link.TenantID, link.ID)
		if err != nil {
			failures = append(failures, fmt.Errorf("ledger external: read source identities of %s: %w", link.ID, err))
			continue
		}
		connectors, err := s.Store.ListConnectorsForDatasetIncludingDeleted(ctx, link.TenantID, link.ID)
		if err != nil {
			failures = append(failures, fmt.Errorf("ledger external: read connectors of %s: %w", link.ID, err))
			continue
		}
		reading := s.readLedgerExternalDataset(link, documents, rows, identities, connectors)
		if reading.OutsideDocuments == 0 {
			continue
		}
		report.Datasets = append(report.Datasets, reading)
	}
	sort.SliceStable(report.Datasets, func(i, j int) bool {
		if report.Datasets[i].Name != report.Datasets[j].Name {
			return report.Datasets[i].Name < report.Datasets[j].Name
		}
		return report.Datasets[i].DatasetID < report.Datasets[j].DatasetID
	})
	summarizeLedgerExternalReport(&report)
	return report, joinErrors(failures)
}

func (s *Service) listAllSourceIdentityMaps(ctx context.Context, tenantID, datasetID string) ([]model.SourceIdentityMap, error) {
	const pageSize = 200
	var out []model.SourceIdentityMap
	for page := 1; ; page++ {
		rows, total, err := s.Store.ListSourceIdentityMaps(ctx, tenantID, datasetID, repository.SourceIdentityFilter{}, page, pageSize)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
		if len(rows) == 0 || len(rows) < pageSize || int64(len(out)) >= total {
			break
		}
	}
	return out, nil
}

type ledgerExternalIdentity struct {
	row         model.SourceIdentityMap
	connectorID string
	baseStem    string
}

func (s *Service) readLedgerExternalDataset(
	link model.DatasetLink,
	documents []ragflow.Document,
	rows []model.IncrementalLedger,
	identities []model.SourceIdentityMap,
	connectors []model.Connector,
) LedgerExternalDataset {
	reading := LedgerExternalDataset{
		DatasetID: link.ID, TenantID: link.TenantID, Name: link.Name,
		EngineDatasetID: link.RAGFlowDatasetID,
		EngineDocuments: len(documents), LedgerRows: len(rows),
		LedgerStates: map[string]int{},
	}
	connExists := make(map[string]bool, len(connectors))
	connDeleted := make(map[string]bool, len(connectors))
	connIndex := make(map[string]int, len(connectors))
	for index := range connectors {
		c := connectors[index]
		var deletedAt *time.Time
		if c.DeletedAt.Valid {
			t := c.DeletedAt.Time
			deletedAt = &t
		}
		connExists[c.ID] = true
		connDeleted[c.ID] = deletedAt != nil
		connIndex[c.ID] = len(reading.Connectors)
		reading.Connectors = append(reading.Connectors, LedgerExternalConnector{
			ID: c.ID, Name: c.Name, Provider: c.Provider,
			Status: c.Status, Enabled: c.Enabled, DeletedAt: deletedAt,
		})
	}

	referencedDocumentIDs := make(map[string]struct{}, len(rows)*2)
	namesToLedgerCount := map[string]int{}
	namesToLedgerStates := map[string]map[string]struct{}{}
	for index := range rows {
		row := rows[index]
		if row.Legacy {
			reading.LegacyRows++
		}
		reading.LedgerStates[row.State]++
		if row.RAGFlowDocumentID != "" {
			referencedDocumentIDs[row.RAGFlowDocumentID] = struct{}{}
		}
		if row.PreviousDocumentID != "" {
			referencedDocumentIDs[row.PreviousDocumentID] = struct{}{}
		}
		if cid := ledgerExternalConnectorFromSourceKey(row.SourceKey); cid != "" {
			if index, ok := connIndex[cid]; ok {
				reading.Connectors[index].LedgerRows++
			}
		}
		stem := ledgerExternalBaseStem(row.Name)
		if stem == "" {
			continue
		}
		namesToLedgerCount[stem]++
		if namesToLedgerStates[stem] == nil {
			namesToLedgerStates[stem] = map[string]struct{}{}
		}
		namesToLedgerStates[stem][row.State] = struct{}{}
	}

	byBaseStem := map[string][]ledgerExternalIdentity{}
	for index := range identities {
		identity := identities[index]
		connectorID, baseKey := ledgerExternalSourceIdentityParts(identity.SourceKey)
		if cid := connectorID; cid != "" {
			if index, ok := connIndex[cid]; ok {
				reading.Connectors[index].IdentityRows++
			}
		}
		stem := ledgerExternalBaseStem(baseKey)
		if stem == "" {
			continue
		}
		byBaseStem[stem] = append(byBaseStem[stem], ledgerExternalIdentity{
			row: identity, connectorID: connectorID, baseStem: stem,
		})
	}

	for index := range documents {
		document := documents[index]
		if _, referenced := referencedDocumentIDs[document.ID]; referenced {
			continue
		}
		reading.OutsideDocuments++
		out := LedgerExternalDocument{
			ID: document.ID, Name: document.Name, Size: document.Size,
			ChunkCount: document.ChunkCount, ParseStatus: document.Status,
			Enabled:    string(document.Enabled),
			CreateTime: document.CreateTime, UpdateTime: document.UpdateTime,
		}
		stem := ledgerExternalBaseStem(document.Name)
		if states := namesToLedgerStates[stem]; len(states) > 0 {
			out.SameNameLedgerRows = namesToLedgerCount[stem]
			for state := range states {
				out.SameNameLedgerStates = append(out.SameNameLedgerStates, state)
			}
			sort.Strings(out.SameNameLedgerStates)
		}
		matches := byBaseStem[stem]
		seenIdentity := map[string]struct{}{}
		seenLogical := map[string]struct{}{}
		seenConnector := map[string]struct{}{}
		connectorDeleted := 0
		connectorLive := 0
		connectorMissing := 0
		for _, match := range matches {
			if _, seen := seenIdentity[match.row.ID]; !seen {
				seenIdentity[match.row.ID] = struct{}{}
				out.IdentityIDs = append(out.IdentityIDs, match.row.ID)
			}
			if match.row.LogicalDocumentID != "" {
				if _, seen := seenLogical[match.row.LogicalDocumentID]; !seen {
					seenLogical[match.row.LogicalDocumentID] = struct{}{}
					out.LogicalDocumentIDs = append(out.LogicalDocumentIDs, match.row.LogicalDocumentID)
				}
			}
			if match.connectorID == "" {
				continue
			}
			if _, seen := seenConnector[match.connectorID]; !seen {
				seenConnector[match.connectorID] = struct{}{}
				out.ConnectorIDs = append(out.ConnectorIDs, match.connectorID)
			}
			switch {
			case !connExists[match.connectorID]:
				connectorMissing++
			case connDeleted[match.connectorID]:
				connectorDeleted++
			default:
				connectorLive++
			}
		}
		switch {
		case len(out.IdentityIDs) == 0:
			out.Classification = LedgerExternalNoSourceIdentity
		case connectorLive > 0:
			out.Classification = LedgerExternalIdentityLiveConnector
		case connectorDeleted > 0:
			out.Classification = LedgerExternalIdentityDeletedConnector
		default:
			out.Classification = LedgerExternalIdentityMissingConnector
		}
		sort.Strings(out.IdentityIDs)
		sort.Strings(out.LogicalDocumentIDs)
		sort.Strings(out.ConnectorIDs)
		for _, cid := range out.ConnectorIDs {
			if index, ok := connIndex[cid]; ok {
				reading.Connectors[index].OutsideDocuments++
				continue
			}
			connIndex[cid] = len(reading.Connectors)
			connExists[cid] = false
			reading.Connectors = append(reading.Connectors, LedgerExternalConnector{
				ID: cid, Missing: true, OutsideDocuments: 1,
			})
		}
		reading.Documents = append(reading.Documents, out)
	}
	sort.SliceStable(reading.Connectors, func(i, j int) bool {
		return reading.Connectors[i].ID < reading.Connectors[j].ID
	})
	sort.SliceStable(reading.Documents, func(i, j int) bool {
		if reading.Documents[i].Name != reading.Documents[j].Name {
			return reading.Documents[i].Name < reading.Documents[j].Name
		}
		return reading.Documents[i].ID < reading.Documents[j].ID
	})
	return reading
}

func summarizeLedgerExternalReport(report *LedgerExternalReport) {
	for _, dataset := range report.Datasets {
		report.Summary.DatasetsWithOutside++
		report.Summary.EngineDocuments += dataset.EngineDocuments
		report.Summary.LedgerRows += dataset.LedgerRows
		report.Summary.LegacyRows += dataset.LegacyRows
		report.Summary.OutsideDocuments += dataset.OutsideDocuments
		for _, connector := range dataset.Connectors {
			if connector.OutsideDocuments == 0 {
				continue
			}
			report.Summary.ConnectorsWithOutside++
			if connector.DeletedAt != nil || connector.Missing {
				report.Summary.DeletedConnectorsWithOutside++
			}
		}
		for _, document := range dataset.Documents {
			switch document.Classification {
			case LedgerExternalIdentityDeletedConnector:
				report.Summary.IdentityMatched++
				report.Summary.IdentityDeletedConnector++
			case LedgerExternalIdentityLiveConnector:
				report.Summary.IdentityMatched++
				report.Summary.IdentityLiveConnector++
			case LedgerExternalIdentityMissingConnector:
				report.Summary.IdentityMatched++
				report.Summary.IdentityMissingConnector++
			case LedgerExternalNoSourceIdentity:
				report.Summary.NoSourceIdentity++
			}
		}
	}
}

var ledgerExternalSuffix = regexp.MustCompile(`(?i)\s*\((?:legacy(?:\s+\d+)?|\d+|src [0-9a-f]{1,64}(?:-[0-9a-f]{1,64})?)\)$`)

// ledgerExternalBaseStem strips the engine's duplicate suffix (`name(1).md`) and legacy
// archive suffix (`name (legacy).md` / `name (legacy 2).md`) so an outside document can be
// matched to the source identity whose base source key is `name.md`. It matches names only;
// it never changes one.
func ledgerExternalBaseStem(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for {
		trimmed := ledgerExternalSuffix.ReplaceAllString(stem, "")
		if trimmed == "" || trimmed == stem {
			break
		}
		stem = trimmed
	}
	return strings.ToLower(stem)
}

func ledgerExternalSourceIdentityParts(sourceKey string) (connectorID, baseKey string) {
	const prefix = "connector:"
	if !strings.HasPrefix(sourceKey, prefix) {
		return "", sourceKey
	}
	rest := strings.TrimPrefix(sourceKey, prefix)
	index := strings.Index(rest, ":")
	if index < 0 {
		return "", sourceKey
	}
	return rest[:index], rest[index+1:]
}

func ledgerExternalConnectorFromSourceKey(sourceKey string) string {
	connectorID, _ := ledgerExternalSourceIdentityParts(sourceKey)
	return connectorID
}
