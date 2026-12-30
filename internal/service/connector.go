package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/notify"
	"github.com/ragflow-x/ragflow-x/internal/obs"
	"github.com/ragflow-x/ragflow-x/internal/pkg/connectorid"
	"github.com/ragflow-x/ragflow-x/internal/pkg/crypto"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/requestid"
	"github.com/ragflow-x/ragflow-x/internal/pkg/strutil"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// Connector control-plane error codes (doc/225 §7.2, segment 40330–40349).
const (
	errConnectorNotFound          = "connector not found"
	errConnectorProviderUnsup     = "unsupported connector provider"
	errConnectorSpecInvalid       = "invalid connector spec"
	errConnectorScheduleInvalid   = "invalid connector schedule"
	errConnectorDisabled          = "connector is disabled"
	errConnectorUnreachable       = "connector source unreachable"
	errConnectorCredentialFailed  = "connector credential decryption failed"
	errConnectorActiveRun         = "connector already has an active run"
	errConnectorTargetNotWritable = "target dataset is not writable"
	errConnectorStillReferenced   = "connector still has an active run; disable it first"
	errConnectorPreviewLimit      = "connector preview limit exceeded"
	errConnectorDiscoveryUnsup    = "connector provider does not support table discovery"
	errConnectorSchemaDrift       = "connector schema changed; preview and re-accept the new shape before syncing again"
	errConnectorScanUnproven      = "connector scan evidence is not verifiable"
	errConnectorTableNotFound     = "connector source has no such table"
	errConnectorSuggestTooWide    = "connector table suggestion limit exceeded"
	// Table-mapping validation (doc/410 §7.4, §8.7). Static failures and probe
	// failures get separate codes because they ask the operator for different
	// things: fix the form, versus look at the data.
	errConnectorTableMapping = "connector table mapping is invalid"
	errConnectorTableProbe   = "connector table probe failed"
	errConnectorTableLimit   = "connector table count exceeds the limit"
	// One-way identity migration (doc/410 §4.3, code 40347). The three messages below
	// are one decision seen from three sides: a run is refused while documents still
	// live under keys no current table covers, a confirmation is refused when there is
	// nothing to move, and the retirement itself refuses to happen without one.
	//
	// "No current table covers" rather than "pre-table": a key that no configured table
	// covers is either a v1 key or the leavings of a table removed from `tables[]`, and
	// the operator's next move is the same for both — read the preview (P6 §12.5).
	errConnectorRekeyRequired    = "connector documents still live under keys that no table of this binding covers; preview and confirm the re-key before syncing"
	errConnectorRekeyNotNeeded   = "connector has no documents under keys that no table of this binding covers"
	errConnectorRekeySpecInvalid = "normalized re-key spec is not one table with a table-scoped key"
	// A run that read no table at all did not "succeed quietly": every configured
	// table was either gone from the source or left for a later run's budget, and
	// saying which is the entire content of the message (doc/410 §3.4, §5.6).
	errConnectorNothingRead = "connector run read no table"
)

// connectorDiscoveryTimeout bounds a discovery read. It is a constant rather than
// a setting because there is nothing to tune: information_schema on a schema with
// tens of thousands of columns still answers in seconds, and a slow answer is a
// network fact rather than a policy choice.
const connectorDiscoveryTimeout = 30 * time.Second

// connectorUploader is the governance ingestion actor recorded on document
// uploads performed by a scheduled connector run.
const connectorUploader = "system:connector"

// connectorActorSystem labels runs triggered by the scheduler rather than a
// human operator.
const connectorActorSystem = "system"

// ConnectorCreateInput is the validated connector control-plane payload.
type ConnectorCreateInput struct {
	Name                string
	Provider            string
	AdapterKind         string
	ExternalConnectorID string
	TargetDatasetID     string
	SpecJSON            string
	CredentialJSON      string // plaintext JSON of string KV values
	ScheduleKind        string
	ScheduleValue       int
	ScheduleTZOffsetMin int
	Sensitive           bool
	Enabled             *bool
	CreatedBy           string
}

// ConnectorUpdateInput overlays mutable fields on an existing connector.
type ConnectorUpdateInput struct {
	Name                string
	Provider            string
	AdapterKind         string
	ExternalConnectorID string
	TargetDatasetID     string
	SpecJSON            string
	CredentialJSON      string // empty => keep existing sealed credential
	ScheduleKind        string
	ScheduleValue       int
	ScheduleTZOffsetMin int
	ScheduleTZOffsetSet bool
	Sensitive           *bool
	Enabled             *bool
	// ActorID is the authenticated operator whose action this update records.
	// Empty means an internal/system call (approval execution passes the requester).
	ActorID string
}

// ConnectorTestInput drives a connectivity probe without persisting.
type ConnectorTestInput struct {
	Provider       string
	SpecJSON       string
	CredentialJSON string
}

// ConnectorSuggestInput drives the per-table default mapping suggestion
// (doc/410 §8.2). Like ConnectorTestInput it carries an unsaved
// provider/spec/credential triple: the wizard asks for a suggestion *before* a
// connector exists, and refusing that would force the operator to save a
// half-configured binding first.
type ConnectorSuggestInput struct {
	Provider       string
	SpecJSON       string
	CredentialJSON string
	Tables         []string
	Limit          int
}

// ConnectorDiscoverySummary is the schema-level context a suggestion list needs
// to be readable: how much of the source it covers, and whether anything was
// left out. `tables`/`views` count the whole schema even when the request named
// a subset — "9 张表" must mean the source has nine, not that nine were asked
// for — while `blocked` counts the returned rows only.
type ConnectorDiscoverySummary struct {
	Tables    int  `json:"tables"`
	Views     int  `json:"views"`
	Blocked   int  `json:"blocked"`
	Truncated bool `json:"truncated"`
}

// ConnectorSuggestResult is the payload of POST /connectors/tables/suggest.
type ConnectorSuggestResult struct {
	Tables     []connectorpkg.TableSuggestion `json:"tables"`
	Discovered ConnectorDiscoverySummary      `json:"discovered"`
}

// ConnectorHealth mirrors the enterprise-connection probe semantics
// (doc/225 §7.1a: reachable/auth_ok/err_msg).
type ConnectorHealth struct {
	Reachable bool      `json:"reachable"`
	AuthOK    bool      `json:"auth_ok"`
	ErrMsg    string    `json:"err_msg,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

// ConnectorPreviewEntry is one read-only diff row of a preview run.
type ConnectorPreviewEntry struct {
	Key      string `json:"key"`
	Kind     string `json:"kind"`
	Size     int64  `json:"size"`
	Revision string `json:"revision"`
	Change   string `json:"change"` // added | changed | deleted | unchanged | unsupported
}

// connectorPreviewChangeUnsupported marks an entry the run will not publish
// because the parser does not accept its format. It is its own change value
// rather than a skip, because `skipped` already means "unchanged" in this
// response and the two are different facts: one entry is up to date, the other
// cannot become a document at all.
const connectorPreviewChangeUnsupported = "unsupported"

// ConnectorPreview is the dry-run response; it never writes documents or the
// durable cursor (doc/225 §7.2: preview ≤50 entries).
type ConnectorPreview struct {
	Entries        []ConnectorPreviewEntry `json:"entries"`
	Added          int                     `json:"added"`
	Changed        int                     `json:"changed"`
	Deleted        int                     `json:"deleted"`
	Skipped        int                     `json:"skipped"`
	CursorReturned string                  `json:"next_cursor,omitempty"`
	// SchemaFingerprint is the shape the source has right now, and SchemaChanged
	// says it differs from the shape this binding is publishing through. A preview
	// is the only place a human looks at a structured source before it is read, so
	// it is also where a changed shape gets accepted (doc/409 T07).
	SchemaFingerprint string `json:"schema_fingerprint,omitempty"`
	SchemaChanged     bool   `json:"schema_changed"`
	// Tables reports what each table of a multi-table binding contributed to this
	// preview (doc/410 §4.7). A v1 binding has one entry, so a reader that shows the
	// list for every version shows nothing misleading on either.
	Tables []ConnectorPreviewTable `json:"tables,omitempty"`
	// Truncated says at least one table was not read to its end, so this preview
	// cannot say what the source no longer holds: `deleted` counts only what an
	// exhausted walk proved gone, exactly like the run's (doc/411 T10).
	Truncated bool `json:"truncated"`
}

// ConnectorPreviewTable is one table's slice of a preview: what it would add,
// change and retire, or why it could not be read at all.
type ConnectorPreviewTable struct {
	Table   string `json:"table"`
	Status  string `json:"status"`
	Added   int    `json:"added"`
	Changed int    `json:"changed"`
	Deleted int    `json:"deleted"`
	Error   string `json:"error,omitempty"`
	// Partial marks a table whose walk stopped before the end (a page cap, a token
	// that looped, a key that came twice): its `deleted` is 0 because nothing was
	// proven gone, not because the table is intact.
	Partial bool `json:"partial,omitempty"`
}

func (s *Service) connectorProviders() *connectorpkg.Registry {
	if s.connectorRegistry == nil {
		s.connectorRegistry = connectorpkg.NewRegistry()
	}
	return s.connectorRegistry
}

// SetConnectorConfig installs the runtime tunables (doc/225 §6.2). The
// concurrency semaphore is process-local; multi-replica deployments keep it
// small because each replica enforces its own share.
func (s *Service) SetConnectorConfig(cfg config.Connector) {
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = model.ConnectorDefaultMaxConcurrent
	}
	if cfg.RunTimeoutSec <= 0 {
		cfg.RunTimeoutSec = model.ConnectorDefaultRunTimeoutSec
	}
	if cfg.RetentionDays <= 0 {
		cfg.RetentionDays = model.ConnectorRetentionDefaultDays
	}
	if cfg.PreviewLimit <= 0 {
		cfg.PreviewLimit = 20
	}
	if cfg.PreviewLimit > 50 {
		cfg.PreviewLimit = 50
	}
	if cfg.MaxObjectMB <= 0 || cfg.MaxObjectMB > 25 {
		// Never exceed the document-upload ceiling enforced downstream (25 MiB).
		cfg.MaxObjectMB = 25
	}
	if cfg.MaxDocsPerRun <= 0 {
		// Zero means "not configured", like every other knob in this block: the
		// alternative — reading it as "publish nothing" — would turn an untouched
		// field into a binding that never syncs.
		cfg.MaxDocsPerRun = 50000
	}
	cfg.MaxParallelTables = connectorClampParallelTables(cfg.MaxParallelTables)
	s.connectorMu.Lock()
	defer s.connectorMu.Unlock()
	s.connectorConfig = cfg
	s.connectorSem = make(chan struct{}, cfg.MaxConcurrent)
}

// connectorSettings returns the effective config and the process-wide
// semaphore, initializing defaults on first use (tests construct Service
// directly without going through setup).
func (s *Service) connectorSettings() (config.Connector, chan struct{}) {
	s.connectorMu.Lock()
	defer s.connectorMu.Unlock()
	if s.connectorConfig.MaxConcurrent <= 0 {
		s.connectorConfig = config.Connector{
			MaxConcurrent:             model.ConnectorDefaultMaxConcurrent,
			RunTimeoutSec:             model.ConnectorDefaultRunTimeoutSec,
			RetentionDays:             model.ConnectorRetentionDefaultDays,
			SnapshotRetentionDays:     model.ConnectorSnapshotRetentionDefaultDays,
			SnapshotRetentionKeep:     model.ConnectorSnapshotRetentionDefaultKeep,
			PreviewLimit:              20,
			MaxObjectMB:               25,
			TableProbeTimeoutMs:       5000,
			TableProbeFullScanMaxRows: 50000,
			TableProbeSampleRows:      50000,
			MaxDocsPerRun:             50000,
			MaxParallelTables:         1,
		}
	}
	if s.connectorSem == nil {
		s.connectorSem = make(chan struct{}, s.connectorConfig.MaxConcurrent)
	}
	return s.connectorConfig, s.connectorSem
}

func parseConnectorSpec(raw string) (map[string]any, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return map[string]any{}, nil
	}
	m := map[string]any{}
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, err
	}
	return m, nil
}

func parseConnectorCred(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return map[string]string{}, nil
	}
	m := map[string]string{}
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, err
	}
	return m, nil
}

func parseConnectorCursor(raw string) map[string]string {
	m := map[string]string{}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return m
	}
	// tolerant: any parse failure resets to an empty cursor
	_ = json.Unmarshal([]byte(raw), &m)
	return m
}

func mustSpecJSON(v map[string]any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// normalizeConnectorAdapter defaults legacy/unspecified payloads to the native
// adapter so existing clients keep working unchanged.
func normalizeConnectorAdapter(kind string) string {
	kind = strings.TrimSpace(kind)
	if kind == "" {
		return model.ConnectorAdapterNative
	}
	return kind
}

// validateConnectorAdapter fails closed for adapters whose remote semantics
// cannot honour X's business loop yet (preview, manual incremental trigger,
// run status/cursor). Reserving the value keeps the schema forward-compatible
// without exposing a half-closed connector (doc/227 C2.3/D3).
func validateConnectorAdapter(kind, externalID string) error {
	switch kind {
	case model.ConnectorAdapterNative:
		if strings.TrimSpace(externalID) != "" {
			return httperr.BadRequest(40333, "external_connector_id is only valid for a ragflow-backed adapter")
		}
		return nil
	case model.ConnectorAdapterRAGFlow:
		return httperr.BadRequest(40333, "ragflow-backed connector adapter is not available in this release")
	default:
		return httperr.BadRequest(40333, "unsupported connector adapter")
	}
}

// connectorSourceOwnershipKey delegates to the shared canonical identity so
// the migration and runtime can never drift (doc/227 C2.3).
func connectorSourceOwnershipKey(tenantID, provider, datasetID string, spec map[string]any) string {
	return connectorid.OwnershipKey(tenantID, provider, datasetID, spec)
}

// connectorSourceTaken also compares legacy rows whose ownership key predates
// migration 156. Without this scan, deleting the canonical binding would let a
// duplicate legacy binding coexist with a newly created canonical binding.
func (s *Service) connectorSourceTaken(ctx context.Context, tenantID, datasetID, provider, key, excludeID string) (bool, error) {
	rows, err := s.Store.ListConnectorsForDataset(ctx, tenantID, datasetID)
	if err != nil {
		return false, err
	}
	for i := range rows {
		row := &rows[i]
		if row.ID == excludeID || row.Provider != provider {
			continue
		}
		if row.SourceOwnershipKey == key {
			return true, nil
		}
		var spec map[string]any
		if err := json.Unmarshal([]byte(row.SpecJSON), &spec); err != nil || spec == nil {
			continue
		}
		if connectorSourceOwnershipKey(tenantID, provider, datasetID, spec) == key {
			return true, nil
		}
	}
	return false, nil
}

// isConnectorOwnershipConflict maps the database unique constraint onto the
// documented immutable-identity error instead of leaking driver text. The
// normalized GORM duplicate-key error (PostgreSQL 23505, MySQL 1062) is the
// primary signal; the message fallback keeps drivers or versions that surface
// raw error text mapped instead of leaking driver text.
func isConnectorOwnershipConflict(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "uk_connector_ownership") ||
		strings.Contains(msg, "unique") ||
		strings.Contains(msg, "duplicate") ||
		strings.Contains(msg, "23505") ||
		strings.Contains(msg, "1062")
}

func validateConnectorSchedule(kind string, value int) error {
	switch kind {
	case model.ConnectorScheduleManual, model.ConnectorScheduleInterval, model.ConnectorScheduleDaily:
	case "":
		kind = model.ConnectorScheduleManual
	default:
		return fmt.Errorf("unsupported schedule kind %q", kind)
	}
	switch kind {
	case model.ConnectorScheduleInterval:
		if value < 5 {
			return fmt.Errorf("interval must be >= 5 minutes")
		}
	case model.ConnectorScheduleDaily:
		if value < 0 || value > 1439 {
			return fmt.Errorf("daily time (UTC minute-of-day) must be in 0..1439")
		}
	}
	return nil
}

// ListConnectors returns a page of connector bindings for the scope.
func (s *Service) ListConnectors(ctx context.Context, scopeAll bool, tenantIDs []string, status, datasetID string, page, pageSize int, actorIDs ...string) ([]model.Connector, int64, error) {
	actorID := knowledgeOpsActorID(actorIDs)
	datasetIDs, restricted, err := s.connectorDatasetScopeForActor(ctx, scopeAll, tenantIDs, actorID)
	if err != nil {
		return nil, 0, err
	}
	var list []model.Connector
	var total int64
	if restricted {
		list, total, err = s.Store.ListConnectorsForScope(ctx, scopeAll, tenantIDs, status, datasetID, page, pageSize, datasetIDs...)
	} else {
		list, total, err = s.Store.ListConnectorsForScope(ctx, scopeAll, tenantIDs, status, datasetID, page, pageSize)
	}
	if err == nil {
		obs.Get().SetConnectorActiveConnectors(total)
	}
	return list, total, err
}

// ListConnectorRuns returns a page of run history for the scope.
func (s *Service) ListConnectorRuns(ctx context.Context, scopeAll bool, tenantIDs []string, connectorID string, page, pageSize int, actorIDs ...string) ([]model.ConnectorRun, int64, error) {
	if actorID := knowledgeOpsActorID(actorIDs); actorID != "" {
		c, err := s.Store.GetConnectorForScope(ctx, scopeAll, tenantIDs, connectorID)
		if err != nil {
			return nil, 0, err
		}
		if c != nil {
			if err := s.enforceConnectorReadableByActor(ctx, c, actorID); err != nil {
				return nil, 0, err
			}
		}
	}
	return s.Store.ListConnectorRunsForScope(ctx, scopeAll, tenantIDs, connectorID, page, pageSize)
}

// GetConnectorRun returns one run row scoped to the caller's connectors.
func (s *Service) GetConnectorRun(ctx context.Context, scopeAll bool, tenantIDs []string, connectorID, runID string, actorIDs ...string) (*model.ConnectorRun, error) {
	run, err := s.Store.GetConnectorRunForScope(ctx, scopeAll, tenantIDs, connectorID, runID)
	if err != nil {
		return nil, httperr.NotFound("connector run not found")
	}
	if run == nil {
		return nil, httperr.NotFound("connector run not found")
	}
	if actorID := knowledgeOpsActorID(actorIDs); actorID != "" {
		c, cerr := s.Store.GetConnectorForScope(ctx, scopeAll, tenantIDs, connectorID)
		if cerr != nil {
			return nil, cerr
		}
		if c != nil {
			if err := s.enforceConnectorReadableByActor(ctx, c, actorID); err != nil {
				return nil, err
			}
		}
	}
	return run, nil
}

// GetConnectorForScope returns one connector with credentials sealed.
func (s *Service) GetConnectorForScope(ctx context.Context, scopeAll bool, tenantIDs []string, id string, actorIDs ...string) (*model.Connector, error) {
	c, err := s.Store.GetConnectorForScope(ctx, scopeAll, tenantIDs, id)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, httperr.New(404, 40330, errConnectorNotFound)
	}
	if err := s.enforceConnectorReadableByActor(ctx, c, actorIDs...); err != nil {
		return nil, err
	}
	return c, nil
}

// ConnectorProvidersMeta returns UI metadata for all registered providers.
func (s *Service) ConnectorProvidersMeta() []connectorpkg.Meta {
	r := s.connectorProviders()
	out := make([]connectorpkg.Meta, 0, len(r.Types()))
	for _, t := range r.Types() {
		m, _ := r.MetaFor(t)
		m.Type = t
		out = append(out, m)
	}
	return out
}

// TestConnector probes connectivity for the given provider/spec/credential.
func (s *Service) TestConnector(ctx context.Context, in ConnectorTestInput) error {
	p := s.connectorProviders().New(in.Provider)
	if p == nil {
		return httperr.BadRequest(40333, errConnectorProviderUnsup)
	}
	spec, err := parseConnectorSpec(in.SpecJSON)
	if err != nil {
		return httperr.BadRequest(40333, errConnectorSpecInvalid+": "+err.Error())
	}
	if verr := connectorSpecAccepted(p, in.Provider, spec); verr != nil {
		return verr
	}
	cred, err := parseConnectorCred(in.CredentialJSON)
	if err != nil {
		return httperr.BadRequest(40333, "invalid connector credential: "+err.Error())
	}
	if err := connectorTestAccepted(ctx, p, in.Provider, spec, cred); err != nil {
		return httperr.New(502, 40332, errConnectorUnreachable+": "+err.Error())
	}
	return nil
}

// TestConnectorByID probes a persisted connector with its sealed credential
// (doc/225 §7.2: POST /connectors/:id/test is read-only).
func (s *Service) TestConnectorByID(ctx context.Context, scopeAll bool, tenantIDs []string, id, actorID string) (*ConnectorHealth, error) {
	c, err := s.GetConnectorForScope(ctx, scopeAll, tenantIDs, id, actorID)
	if err != nil {
		return nil, err
	}
	health := &ConnectorHealth{CheckedAt: time.Now().UTC()}
	p := s.connectorProviders().New(c.Provider)
	if p == nil {
		return health, httperr.BadRequest(40333, errConnectorProviderUnsup)
	}
	// A provider may hold a pool for the length of one instance (the database
	// sources do), so every instance a request creates is closed by that request.
	defer connectorpkg.CloseProvider(p)
	spec, serr := parseConnectorSpec(c.SpecJSON)
	if serr != nil {
		return health, httperr.BadRequest(40333, errConnectorSpecInvalid+": "+serr.Error())
	}
	cred, cerr := s.connectorCredential(ctx, c)
	if cerr != nil {
		return health, cerr
	}
	if terr := connectorTestAccepted(ctx, p, c.Provider, spec, cred); terr != nil {
		health.ErrMsg = terr.Error()
		s.recordConnectorAudit(ctx, c.TenantID, actorID, "connector.test", c.ID, "FAILURE", health.ErrMsg)
		return health, httperr.New(502, 40332, errConnectorUnreachable+": "+terr.Error())
	}
	health.Reachable = true
	health.AuthOK = true
	s.recordConnectorAudit(ctx, c.TenantID, actorID, "connector.test", c.ID, "SUCCESS", "")
	return health, nil
}

// CreateConnector validates and persists a new connector binding (called after
// approval when the governance policy requires one).
func (s *Service) CreateConnector(ctx context.Context, tenantID string, in ConnectorCreateInput) (*model.Connector, error) {
	p, spec, err := s.validateNewConnectorSpec(in.Provider, in.SpecJSON)
	if err != nil {
		return nil, err
	}
	defer connectorpkg.CloseProvider(p)
	adapterKind := normalizeConnectorAdapter(in.AdapterKind)
	if err := validateConnectorAdapter(adapterKind, in.ExternalConnectorID); err != nil {
		return nil, err
	}
	schedule := in.ScheduleKind
	if schedule == "" {
		schedule = model.ConnectorScheduleManual
	}
	if err := validateConnectorSchedule(schedule, in.ScheduleValue); err != nil {
		return nil, httperr.BadRequest(40335, errConnectorScheduleInvalid+": "+err.Error())
	}
	if err := s.validateConnectorTarget(ctx, tenantID, in.TargetDatasetID); err != nil {
		return nil, err
	}
	credJSON, hasCred, credMap, err := s.sealConnectorCredential(in.CredentialJSON)
	if err != nil {
		return nil, err
	}
	sourceKey := connectorSourceOwnershipKey(tenantID, in.Provider, in.TargetDatasetID, spec)
	if taken, terr := s.connectorSourceTaken(ctx, tenantID, in.TargetDatasetID, in.Provider, sourceKey, ""); terr != nil {
		return nil, terr
	} else if taken {
		return nil, httperr.New(409, httperr.CodeConnectorSourceBound, "connector source is already bound to another connector in this tenant and dataset")
	}
	// A different ownership key is not the same as a different source: a v2
	// connector for [a, b] and a v1 connector for b are two keys over one table, and
	// letting both publish would put two documents under one row (doc/410 §4.4).
	if bound, berr := s.connectorTablesBound(ctx, tenantID, in.TargetDatasetID, in.Provider, spec, ""); berr != nil {
		return nil, berr
	} else if bound {
		return nil, httperr.New(409, 40346, errConnectorTableBound+": "+connectorTableBoundDetail(spec))
	}
	// Fail closed on a credential/spec combination the provider rejects.
	if hasCred || p.Type() != model.ConnectorProviderLocalFolder {
		if terr := connectorTestAccepted(ctx, p, in.Provider, spec, credMap); terr != nil {
			return nil, httperr.New(502, 40332, errConnectorUnreachable+": "+terr.Error())
		}
	}
	c := &model.Connector{
		ID:                  id.New(),
		TenantID:            tenantID,
		Name:                strings.TrimSpace(in.Name),
		Provider:            in.Provider,
		AdapterKind:         adapterKind,
		SourceOwnershipKey:  sourceKey,
		ExternalConnectorID: strings.TrimSpace(in.ExternalConnectorID),
		TargetDatasetID:     in.TargetDatasetID,
		SpecJSON:            mustSpecJSON(spec),
		CredentialCrypted:   credJSON,
		HasCredential:       hasCred,
		CredentialVersion:   0,
		CursorJSON:          "{}",
		ScheduleKind:        schedule,
		ScheduleValue:       in.ScheduleValue,
		ScheduleTZOffsetMin: in.ScheduleTZOffsetMin,
		Sensitive:           in.Sensitive,
		Enabled:             true,
		Status:              model.ConnectorStatusIdle,
		CreatedBy:           strings.TrimSpace(in.CreatedBy),
	}
	if c.CreatedBy == "" {
		c.CreatedBy = connectorActorSystem
	}
	if hasCred {
		c.CredentialVersion = 1
	}
	if in.Enabled != nil && !*in.Enabled {
		c.Enabled = false
		c.Status = model.ConnectorStatusDisabled
	}
	if c.Name == "" {
		return nil, httperr.BadRequest(40000, "connector name is required")
	}
	if err := s.Store.CreateConnector(ctx, c); err != nil {
		if isConnectorOwnershipConflict(err) {
			return nil, httperr.New(409, httperr.CodeConnectorSourceBound, "connector source is already bound to another connector in this tenant and dataset")
		}
		return nil, err
	}
	if _, serr := s.ScheduleConnectorNext(ctx, c.TenantID, c.ID, ""); serr != nil {
		slog.Warn("connector initial schedule failed", "connector_id", c.ID, "error", serr)
	}
	s.recordConnectorAudit(ctx, c.TenantID, c.CreatedBy, "connector.create", c.ID, "SUCCESS", "")
	return c, nil
}

func (s *Service) validateNewConnectorSpec(provider, specJSON string) (connectorpkg.Provider, map[string]any, error) {
	p := s.connectorProviders().New(provider)
	if p == nil {
		return nil, nil, httperr.BadRequest(40333, errConnectorProviderUnsup)
	}
	spec, err := parseConnectorSpec(specJSON)
	if err != nil {
		return nil, nil, httperr.BadRequest(40333, errConnectorSpecInvalid+": "+err.Error())
	}
	if verr := connectorSpecAccepted(p, provider, spec); verr != nil {
		return nil, nil, verr
	}
	return p, spec, nil
}

func (s *Service) sealConnectorCredential(raw string) (crypted string, has bool, plain map[string]string, err error) {
	if strings.TrimSpace(raw) == "" {
		return "", false, map[string]string{}, nil
	}
	plain, perr := parseConnectorCred(raw)
	if perr != nil {
		return "", false, nil, httperr.BadRequest(40333, "invalid connector credential: "+perr.Error())
	}
	sealed, cerr := crypto.Encrypt(s.EncryptKey, raw)
	if cerr != nil {
		return "", false, nil, httperr.Internal("connector credential seal failed")
	}
	return sealed, true, plain, nil
}

// validateConnectorTarget enforces target ownership: a connector may only feed
// a dataset in its own tenant (doc/225 §7.2: 40338 cross-tenant/archived).
func (s *Service) validateConnectorTarget(ctx context.Context, tenantID, datasetID string) error {
	if strings.TrimSpace(datasetID) == "" {
		return httperr.BadRequest(40000, "target_dataset_id is required")
	}
	d, err := s.Store.GetDatasetLink(ctx, tenantID, datasetID)
	if err != nil {
		return err
	}
	if d == nil || d.TenantID != tenantID {
		return httperr.BadRequest(40338, errConnectorTargetNotWritable)
	}
	return nil
}

// UpdateConnector overlays mutable fields and re-arms the schedule.
func (s *Service) UpdateConnector(ctx context.Context, scopeAll bool, tenantIDs []string, id string, in ConnectorUpdateInput) (*model.Connector, error) {
	c, err := s.Store.GetConnectorForScope(ctx, scopeAll, tenantIDs, id)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, httperr.New(404, 40330, errConnectorNotFound)
	}
	c.AdapterKind = normalizeConnectorAdapter(c.AdapterKind)
	if err := validateConnectorAdapter(c.AdapterKind, c.ExternalConnectorID); err != nil {
		return nil, err
	}
	if in.Provider != "" && in.Provider != c.Provider {
		return nil, httperr.BadRequest(40331, "connector provider is immutable")
	}
	if in.AdapterKind != "" && normalizeConnectorAdapter(in.AdapterKind) != normalizeConnectorAdapter(c.AdapterKind) {
		return nil, httperr.BadRequest(40331, "connector adapter is immutable")
	}
	if in.ExternalConnectorID != "" && in.ExternalConnectorID != c.ExternalConnectorID {
		return nil, httperr.BadRequest(40331, "external connector id is immutable")
	}
	if strings.TrimSpace(in.Name) != "" {
		c.Name = strings.TrimSpace(in.Name)
	}
	prevDatasetID := c.TargetDatasetID
	sourceChanged := false
	if in.TargetDatasetID != "" && in.TargetDatasetID != c.TargetDatasetID {
		if err := s.validateConnectorTarget(ctx, c.TenantID, in.TargetDatasetID); err != nil {
			return nil, err
		}
		c.TargetDatasetID = in.TargetDatasetID
		sourceChanged = true
	}
	p := s.connectorProviders().New(c.Provider)
	if p == nil {
		return nil, httperr.BadRequest(40333, errConnectorProviderUnsup)
	}
	defer connectorpkg.CloseProvider(p)
	spec, _ := parseConnectorSpec(c.SpecJSON)
	prevSpec, _ := parseConnSpec(c.Provider, spec)
	specChanged := false
	// shapeChanged says the request publishes a different set of tables. The stored
	// shape fingerprint covers that set, so a set change has to be re-derived and
	// re-stored in the same act — otherwise the next run answers this very edit with
	// "the source changed, preview the new shape", about a change we made ourselves.
	shapeChanged := false
	var shapeFingerprint string
	if in.SpecJSON != "" {
		next, perr := parseConnectorSpec(in.SpecJSON)
		if perr != nil {
			return nil, httperr.BadRequest(40333, errConnectorSpecInvalid+": "+perr.Error())
		}
		if verr := connectorSpecAccepted(p, c.Provider, next); verr != nil {
			return nil, verr
		}
		// `spec` is still the stored one here, which is what makes this a shrinking
		// check rather than a validating one. Refusing before any write is the point:
		// "refused" and "nothing changed" must mean the same thing, including the
		// credential and schedule edits this same request carries.
		if removals, rerr := s.connectorTableShrinkWithDocuments(ctx, c, spec, next, prevDatasetID); rerr != nil {
			return nil, rerr
		} else if len(removals) > 0 {
			return nil, httperr.New(409, 40349, errConnectorTableShrinkNeedsRetire+": "+connectorTableShrinkDetail(c.ID, removals))
		}
		if nextSpec, nerr := parseConnSpec(c.Provider, next); nerr == nil {
			shapeChanged = !connectorSameTableSet(prevSpec, nextSpec)
		}
		spec = next
		c.SpecJSON = mustSpecJSON(next)
		specChanged = true
		sourceChanged = true
	}
	if in.ScheduleKind != "" {
		if err := validateConnectorSchedule(in.ScheduleKind, in.ScheduleValue); err != nil {
			return nil, httperr.BadRequest(40335, errConnectorScheduleInvalid+": "+err.Error())
		}
		c.ScheduleKind = in.ScheduleKind
		c.ScheduleValue = in.ScheduleValue
		if in.ScheduleTZOffsetSet {
			c.ScheduleTZOffsetMin = in.ScheduleTZOffsetMin
		}
	}
	if in.Sensitive != nil {
		c.Sensitive = *in.Sensitive
	}
	if in.Enabled != nil {
		c.Enabled = *in.Enabled
		if *in.Enabled {
			if c.Status == model.ConnectorStatusDisabled {
				c.Status = model.ConnectorStatusIdle
			}
		} else {
			c.Status = model.ConnectorStatusDisabled
		}
	} else if !c.Enabled {
		c.Status = model.ConnectorStatusDisabled
	}
	credChanged := false
	cred, cerr := s.connectorCredential(ctx, c)
	if cerr != nil {
		return nil, cerr
	}
	if strings.TrimSpace(in.CredentialJSON) != "" {
		sealed, has, plain, serr := s.sealConnectorCredential(in.CredentialJSON)
		if serr != nil {
			return nil, serr
		}
		c.CredentialCrypted = sealed
		c.HasCredential = has
		c.CredentialVersion++
		if c.CredentialVersion < 1 {
			c.CredentialVersion = 1
		}
		cred = plain
		credChanged = true
	}
	// Changing credentials or the source spec forces a fresh connectivity probe
	// (doc/225 §7.2: credential rotation must be re-tested before saving).
	if credChanged || specChanged {
		if terr := connectorTestAccepted(ctx, p, c.Provider, spec, cred); terr != nil {
			return nil, httperr.New(502, 40332, errConnectorUnreachable+": "+terr.Error())
		}
	}
	// Derived before the write, for the same reason the shrink refusal is: an edit that
	// is refused (or fails here) must leave every column as it was, including the fold.
	if shapeChanged {
		cs, _ := parseConnSpec(c.Provider, spec)
		fingerprint, ferr := s.connectorShapeFingerprint(ctx, p, cs.plan(c.Provider), s.connectorPresentTables(ctx, p, cs, cred), cred)
		if ferr != nil {
			return nil, fmt.Errorf("connector schema fingerprint: %w", ferr)
		}
		shapeFingerprint = fingerprint
	}
	if sourceChanged {
		sourceKey := connectorSourceOwnershipKey(c.TenantID, c.Provider, c.TargetDatasetID, spec)
		if taken, terr := s.connectorSourceTaken(ctx, c.TenantID, c.TargetDatasetID, c.Provider, sourceKey, c.ID); terr != nil {
			return nil, terr
		} else if taken {
			return nil, httperr.New(409, httperr.CodeConnectorSourceBound, "connector source is already bound to another connector in this tenant and dataset")
		}
		if bound, berr := s.connectorTablesBound(ctx, c.TenantID, c.TargetDatasetID, c.Provider, spec, c.ID); berr != nil {
			return nil, berr
		} else if bound {
			return nil, httperr.New(409, 40346, errConnectorTableBound+": "+connectorTableBoundDetail(spec))
		}
		c.SourceOwnershipKey = sourceKey
	}
	ok, uerr := s.Store.UpdateConnector(ctx, c)
	if uerr != nil {
		if isConnectorOwnershipConflict(uerr) {
			return nil, httperr.New(409, httperr.CodeConnectorSourceBound, "connector source is already bound to another connector in this tenant and dataset")
		}
		return nil, uerr
	}
	if !ok {
		return nil, httperr.New(404, 40330, errConnectorNotFound)
	}
	if shapeChanged {
		// The fold is written second and its columns are a separate statement: the spec
		// is the decision, the fold is derived from it (`writeConnectorTableSet` does the
		// same for the adopt and retire endpoints). A failure between the two leaves the
		// binding asking to be previewed — safe, because the alternative is a run that
		// scans a table set nobody accepted.
		if _, serr := s.Store.SetConnectorSchema(ctx, c.TenantID, c.ID, shapeFingerprint, ""); serr != nil {
			return nil, fmt.Errorf("connector table set schema write: %w", serr)
		}
		c.SchemaFingerprint = shapeFingerprint
		c.SchemaPreviewFingerprint = ""
	}
	if c.Status == model.ConnectorStatusDisabled {
		s.cancelConnectorScheduledJobs(ctx, c.TenantID, c.ID)
	} else if _, serr := s.ScheduleConnectorNext(ctx, c.TenantID, c.ID, ""); serr != nil {
		slog.Warn("connector reschedule failed", "connector_id", c.ID, "error", serr)
	}
	action := "connector.update"
	if credChanged {
		action = "connector.credential_rotate"
	}
	s.recordConnectorAudit(ctx, c.TenantID, in.ActorID, action, c.ID, "SUCCESS", "")
	return c, nil
}

// DeleteConnectorOptions carries the one choice the delete confirmation asks for.
type DeleteConnectorOptions struct {
	// WithdrawDocuments retires the documents this binding published before the binding
	// goes away: each source's engine document is disabled and its ledger row enters the
	// observation window a scan's own removals use (doc/306 §8.6), so the material leaves
	// retrieval now and can be purged later. False keeps the documents online and only
	// drops the ledger rows, because those rows exist to bind source keys to documents and
	// the binding is what is being deleted.
	WithdrawDocuments bool
	// ActorID is the authenticated operator whose action this delete records.
	ActorID string
}

// DeleteConnector removes the binding; run history is retained (doc/225 F4).
func (s *Service) DeleteConnector(ctx context.Context, scopeAll bool, tenantIDs []string, id string, opts DeleteConnectorOptions) error {
	c, err := s.Store.GetConnectorForScope(ctx, scopeAll, tenantIDs, id)
	if err != nil {
		return err
	}
	if c == nil {
		return httperr.New(404, 40330, errConnectorNotFound)
	}
	if n, cerr := s.Store.ListActiveConnectorRuns(ctx, c.ID); cerr != nil {
		return cerr
	} else if n > 0 {
		return httperr.New(409, 40339, errConnectorStillReferenced)
	}
	// Dispose of the ledger before the binding row: the withdrawal needs the connector
	// (its namespace and its cursor), and a failure here must leave the connector in place
	// rather than half-deleted — a binding that is gone with its documents still online is
	// the state nobody can act on afterwards.
	if derr := s.disposeConnectorLedger(ctx, c, opts.WithdrawDocuments); derr != nil {
		return derr
	}
	if _, derr := s.Store.DeleteConnector(ctx, c.TenantID, id); derr != nil {
		return derr
	}
	s.cancelConnectorScheduledJobs(ctx, c.TenantID, c.ID)
	s.recordConnectorAudit(ctx, c.TenantID, opts.ActorID, "connector.delete", id, "SUCCESS", "")
	return nil
}

// connectorWithdrawBucket is the single "table" a whole-connector withdrawal is
// expressed as, so the retirement below reuses the table retirement's event-and-
// tombstone path instead of a second copy of it.
const connectorWithdrawBucket = "*"

// disposeConnectorLedger settles what happens to the sources this connector recorded.
//
// Two outcomes, one per answer in the delete dialog:
//
//   - keep the documents: the namespace is dropped whole. Every row under it names a
//     source key no connector can produce again, and a row whose binding is gone can
//     only show up in the dataset's freshness view as a source nobody at.
//   - withdraw them: each live source is tombstoned — engine document disabled, revision
//     retired, and a delete change event queued — which is the same disposal a scan's own
//     removal performs. Those rows stay: a tombstone carries the observation window and
//     the purge bookkeeping, and deleting it would leave the disabled documents with no
//     record that they may be cleaned up.
func (s *Service) disposeConnectorLedger(ctx context.Context, c *model.Connector, withdraw bool) error {
	if c.TargetDatasetID == "" {
		return nil
	}
	namespace := connectorSourceNamespace(c)
	if !withdraw {
		if _, err := s.Store.DeleteIncrementalLedgerBySourceKeyPrefix(ctx, c.TenantID, c.TargetDatasetID, namespace); err != nil {
			return httperr.Internal("incremental ledger cleanup failed")
		}
		return nil
	}
	rows, err := s.Store.ListIncrementalLedger(ctx, c.TenantID, c.TargetDatasetID)
	if err != nil {
		return httperr.Internal("incremental ledger lookup failed")
	}
	newest := make(map[string]model.IncrementalLedger, len(rows))
	for _, row := range rows {
		if prev, seen := newest[row.SourceKey]; seen && prev.Revision >= row.Revision {
			continue
		}
		newest[row.SourceKey] = row
	}
	keys := make([]string, 0, len(newest))
	for sourceKey, row := range newest {
		if !strings.HasPrefix(sourceKey, namespace) || !connectorLedgerLive(row.State) {
			continue
		}
		keys = append(keys, strings.TrimPrefix(sourceKey, namespace))
	}
	if len(keys) == 0 {
		return nil
	}
	sort.Strings(keys)
	live := map[string][]string{connectorWithdrawBucket: keys}
	dropping := map[string]struct{}{connectorWithdrawBucket: {}}
	// No mass-removal guard here on purpose: `withdraw_documents` is itself the
	// confirmation, ticked in the dialog that names the count's consequence, whereas a
	// scan's removals are answers nobody was asked for.
	if _, terr := s.retireConnectorTableSources(ctx, c, live, dropping, "connector deleted: documents withdrawn"); terr != nil {
		// 500 and not a business code: nothing about the request is wrong, the engine
		// refused to disable a document, and the retry the operator needs is the same
		// request again once the engine answers.
		return httperr.Internal("withdraw connector documents failed: " + terr.Error())
	}
	return nil
}

// SetConnectorEnabled toggles the disabled state and re-arms the schedule on
// enable. Disabling cancels queued scheduled runs so a disabled connector does
// not fire until re-enabled (doc/225 §7.2).
func (s *Service) SetConnectorEnabled(ctx context.Context, scopeAll bool, tenantIDs []string, id string, disabled bool, actorID string) error {
	c, err := s.Store.GetConnectorForScope(ctx, scopeAll, tenantIDs, id)
	if err != nil {
		return err
	}
	if c == nil {
		return httperr.New(404, 40330, errConnectorNotFound)
	}
	ok, uerr := s.Store.SetConnectorEnabled(ctx, c.TenantID, id, disabled)
	if uerr != nil {
		return uerr
	}
	if !ok {
		return httperr.New(404, 40330, errConnectorNotFound)
	}
	if disabled {
		s.cancelConnectorScheduledJobs(ctx, c.TenantID, id)
	} else if _, serr := s.ScheduleConnectorNext(ctx, c.TenantID, id, ""); serr != nil {
		slog.Warn("connector enable schedule failed", "connector_id", id, "error", serr)
	}
	action := "connector.disable"
	if !disabled {
		action = "connector.enable"
	}
	s.recordConnectorAudit(ctx, c.TenantID, actorID, action, id, "SUCCESS", "")
	return nil
}

// SetConnectorSchedule changes the period and re-arms the recurring job.
func (s *Service) SetConnectorSchedule(ctx context.Context, scopeAll bool, tenantIDs []string, id, kind string, value, tzOffset int, actorID string) (*model.Connector, error) {
	if err := validateConnectorSchedule(kind, value); err != nil {
		return nil, httperr.BadRequest(40335, errConnectorScheduleInvalid+": "+err.Error())
	}
	c, err := s.Store.GetConnectorForScope(ctx, scopeAll, tenantIDs, id)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, httperr.New(404, 40330, errConnectorNotFound)
	}
	c.ScheduleKind = kind
	c.ScheduleValue = value
	if kind == model.ConnectorScheduleManual {
		c.ScheduleValue = 0
	}
	c.ScheduleTZOffsetMin = tzOffset
	ok, uerr := s.Store.UpdateConnector(ctx, c)
	if uerr != nil {
		return nil, uerr
	}
	if !ok {
		return nil, httperr.New(404, 40330, errConnectorNotFound)
	}
	s.cancelConnectorScheduledJobs(ctx, c.TenantID, c.ID)
	if _, serr := s.ScheduleConnectorNext(ctx, c.TenantID, c.ID, ""); serr != nil {
		slog.Warn("connector schedule update failed", "connector_id", c.ID, "error", serr)
	}
	s.recordConnectorAudit(ctx, c.TenantID, actorID, "connector.schedule", c.ID, "SUCCESS", fmt.Sprintf(`{"kind":%q}`, kind))
	return c, nil
}

func (s *Service) cancelConnectorScheduledJobs(ctx context.Context, tenantID, connectorID string) {
	if s.Runner == nil {
		return
	}
	if _, err := s.Store.CancelQueuedJobsWithPayload(ctx, model.JobKindConnectorSync, tenantID, map[string]interface{}{
		"connector_id": connectorID,
		"trigger":      model.ConnectorRunTriggerScheduled,
	}); err != nil {
		slog.Warn("connector scheduled job cancel failed", "connector_id", connectorID, "error", err)
	}
}

// ListConnectorTables asks a structured source what it can be bound to
// (doc/409 T06). It reads the stored spec and credential — never a spec from the
// request body — so a discovery call cannot be used as a probe for credentials a
// caller does not already hold.
func (s *Service) ListConnectorTables(ctx context.Context, scopeAll bool, tenantIDs []string, id string) ([]connectorpkg.TableInfo, error) {
	c, err := s.GetConnectorForScope(ctx, scopeAll, tenantIDs, id)
	if err != nil {
		return nil, err
	}
	return s.connectorListTables(ctx, c)
}

// connectorListTables is the discovery read every table-facing endpoint shares
// (doc/409 T06). Kept separate from ListConnectorTables so a caller that already has
// the binding — the detail page's table view, the preflight check — does not look it
// up twice.
func (s *Service) connectorListTables(ctx context.Context, c *model.Connector) ([]connectorpkg.TableInfo, error) {
	p := s.connectorProviders().New(c.Provider)
	if p == nil {
		return nil, httperr.BadRequest(40333, errConnectorProviderUnsup)
	}
	defer connectorpkg.CloseProvider(p)
	spec, serr := parseConnectorSpec(c.SpecJSON)
	if serr != nil {
		return nil, httperr.BadRequest(40333, errConnectorSpecInvalid+": "+serr.Error())
	}
	cred, cerr := s.connectorCredential(ctx, c)
	if cerr != nil {
		return nil, cerr
	}
	// Discovery is one read of information_schema, not a scan: it is bounded by
	// the provider's own query timeout and must not inherit a run's 30 minutes.
	ctx, cancel := context.WithTimeout(ctx, connectorDiscoveryTimeout)
	defer cancel()
	tables, ok, terr := connectorpkg.ListTablesOf(ctx, p, spec, cred)
	if !ok {
		return nil, httperr.BadRequest(40333, errConnectorDiscoveryUnsup)
	}
	if terr != nil {
		return nil, httperr.New(502, 40332, errConnectorUnreachable+": "+terr.Error())
	}
	return tables, nil
}

// Suggestion size bounds. The default is what the wizard renders in one page of a
// schema; the cap is `dbMaxDiscoveredTables` (500) so "suggest everything this
// source has" can never ask for more than discovery can return — a limit above
// the discovery ceiling would silently promise coverage it cannot deliver.
const (
	connectorSuggestDefaultLimit = 100
	connectorSuggestMaxLimit     = 500
)

// SuggestConnectorTables derives a default mapping for every discovered table of
// an unsaved source (doc/410 §8.2).
//
// It is deliberately not a validate step: it reads the catalog and nothing else.
// The rules that need data — is this the identity column's uniqueness real, does
// this timestamp column contain dates — are the probe step's job (§7.2), and the
// suggestion marks the rows they would decide as `unverified` rather than
// answering for them.
func (s *Service) SuggestConnectorTables(ctx context.Context, in ConnectorSuggestInput) (*ConnectorSuggestResult, error) {
	p := s.connectorProviders().New(in.Provider)
	if p == nil {
		return nil, httperr.BadRequest(40333, errConnectorProviderUnsup)
	}
	defer connectorpkg.CloseProvider(p)
	// The limit is checked before the spec: it is the caller's own budget, so a
	// refused `limit` must not depend on (or be masked by) a spec mistake, and
	// must not cost a connection.
	limit := in.Limit
	if limit <= 0 {
		limit = connectorSuggestDefaultLimit
	}
	if limit > connectorSuggestMaxLimit {
		return nil, httperr.BadRequest(40341, errConnectorSuggestTooWide)
	}
	spec, err := parseConnectorSpec(in.SpecJSON)
	if err != nil {
		return nil, httperr.BadRequest(40333, errConnectorSpecInvalid+": "+err.Error())
	}
	// The connection half only: the wizard asks for suggestions before it has a
	// table, and requiring one here would answer 40333 to the question this
	// endpoint exists for.
	if err := connectorpkg.ValidateConnSpecOf(p, spec); err != nil {
		return nil, httperr.BadRequest(40333, errConnectorSpecInvalid+": "+err.Error())
	}
	cred, err := parseConnectorCred(in.CredentialJSON)
	if err != nil {
		return nil, httperr.BadRequest(40333, "invalid connector credential: "+err.Error())
	}
	ctx, cancel := context.WithTimeout(ctx, connectorDiscoveryTimeout)
	defer cancel()
	tables, ok, terr := connectorpkg.ListTablesOf(ctx, p, spec, cred)
	if !ok {
		return nil, httperr.BadRequest(40333, errConnectorDiscoveryUnsup)
	}
	if terr != nil {
		return nil, httperr.New(502, 40332, errConnectorUnreachable+": "+terr.Error())
	}
	return buildConnectorSuggestions(tables, in.Tables, limit)
}

// buildConnectorSuggestions is the pure half of the endpoint, so the selection
// rules (named subset, 40341, truncation, status tally) are testable without a
// source.
func buildConnectorSuggestions(tables []connectorpkg.TableInfo, wanted []string, limit int) (*ConnectorSuggestResult, error) {
	byName := make(map[string]bool, len(tables))
	for _, t := range tables {
		byName[t.Name] = true
	}
	pick := make(map[string]bool, len(wanted))
	for _, name := range wanted {
		if !byName[name] {
			return nil, httperr.BadRequest(40341, errConnectorTableNotFound+": "+name)
		}
		pick[name] = true
	}
	result := &ConnectorSuggestResult{}
	for _, t := range tables {
		if t.Kind == "view" {
			result.Discovered.Views++
			continue
		}
		result.Discovered.Tables++
	}
	selected := make([]connectorpkg.TableInfo, 0, len(tables))
	for _, t := range tables {
		if len(pick) == 0 || pick[t.Name] {
			selected = append(selected, t)
		}
	}
	if len(selected) > limit {
		selected = selected[:limit]
		result.Discovered.Truncated = true
	}
	result.Tables = connectorpkg.SuggestTables(selected)
	for _, suggestion := range result.Tables {
		if suggestion.Status == connectorpkg.SuggestionBlocked {
			result.Discovered.Blocked++
		}
	}
	return result, nil
}

// PreviewConnector dry-runs a connector and reports the diff without uploading
// documents or advancing the durable cursor (doc/225 §7.2).
//
// `limit` caps how many entries are *listed*; `full` decides how far the dry run
// reads. Without it the preview reads the first page only, which is enough to
// answer "what is new" and blind to "what is gone": a deletion only becomes
// provable at the end of a walk, and a one-page preview never gets there, so the
// operator saw `deleted: 0` for a source that had lost half its rows (doc/411 T10).
// `full` walks every table to its end, counts over the whole table, and still
// lists at most `limit` entries — the numbers are the answer, the list stays a
// sample.
func (s *Service) PreviewConnector(ctx context.Context, scopeAll bool, tenantIDs []string, id string, limit int, full bool) (*ConnectorPreview, error) {
	cfg, _ := s.connectorSettings()
	if limit <= 0 {
		limit = cfg.PreviewLimit
	}
	if limit > 50 {
		return nil, httperr.BadRequest(40337, errConnectorPreviewLimit)
	}
	c, err := s.GetConnectorForScope(ctx, scopeAll, tenantIDs, id)
	if err != nil {
		return nil, err
	}
	p := s.connectorProviders().New(c.Provider)
	if p == nil {
		return nil, httperr.BadRequest(40333, errConnectorProviderUnsup)
	}
	defer connectorpkg.CloseProvider(p)
	spec, serr := parseConnectorSpec(c.SpecJSON)
	if serr != nil {
		return nil, httperr.BadRequest(40333, errConnectorSpecInvalid+": "+serr.Error())
	}
	cred, cerr := s.connectorCredential(ctx, c)
	if cerr != nil {
		return nil, cerr
	}
	// A structured source that changed shape must be seen before it is published
	// through (doc/409 T07). The preview is where a human looks, so it is where the
	// new shape gets recorded as accepted; the next scan adopts it. Recording it
	// here rather than in the scan keeps the two facts separate: "a human looked"
	// and "a run published" are not the same event.
	//
	// A multi-table binding previews the same way a run scans (doc/410 §5.2): the
	// tables in spec order, each against its own cursor slice, the budget shared.
	// The fingerprint is the same fold the run compares, so what the human accepts
	// here is exactly what the next run will demand.
	cs, cerr := parseConnSpec(c.Provider, spec)
	if cerr != nil {
		return nil, cerr
	}
	plan := cs.plan(c.Provider)
	// One discovery read answers both questions the preview asks: which tables the
	// fold should read (absent ones fold as a marker) and which ones are worth
	// dry-running at all (doc/410 §4.9).
	present := s.connectorPresentTables(ctx, p, cs, cred)
	fingerprint := ""
	if cs.multiTable() {
		fp, serr := s.connectorShapeFingerprint(ctx, p, plan, present, cred)
		if serr != nil {
			return nil, httperr.New(502, 40332, errConnectorUnreachable+": "+serr.Error())
		}
		fingerprint = fp
	} else {
		fp, ferr := connectorpkg.SchemaFingerprintOf(ctx, p, plan[0].Spec, cred)
		if ferr != nil {
			return nil, httperr.New(502, 40332, errConnectorUnreachable+": "+ferr.Error())
		}
		fingerprint = fp
	}
	out := &ConnectorPreview{}
	if fingerprint != "" {
		out.SchemaFingerprint = fingerprint
		out.SchemaChanged = c.SchemaFingerprint != "" && fingerprint != c.SchemaFingerprint
		if out.SchemaChanged {
			if _, serr := s.Store.SetConnectorSchema(ctx, c.TenantID, c.ID, c.SchemaFingerprint, fingerprint); serr != nil {
				return nil, serr
			}
		}
	}
	cursor := parseConnectorCursor(c.CursorJSON)
	out.Entries = make([]ConnectorPreviewEntry, 0, limit)
	// `running` carries the per-table numbers into the totals, so a multi-table
	// preview adds up the same way the run's detail does.
	running := &connectorRunStats{}
	row := &connectorTableRunStats{}
	// `read` counts tables this preview actually managed to dry-run, and `firstErr`
	// keeps the first reason one could not. The 502 is decided after every table has
	// been tried, not at the first failure: the preview is the one act that clears a
	// refused run, so a broken first table must not stop it from being the place a
	// human sees the whole shape (doc/410 §4.8).
	read := 0
	var firstErr error
	budget := connectorPreviewRead{limit: limit, full: full}
	for _, run := range plan {
		if !full && len(out.Entries) >= limit {
			break
		}
		label := connectorPreviewTableName(c.Provider, cs, run)
		if present != nil {
			if _, found := present[run.Table]; !found {
				// A table the source no longer has is reported, not read: its columns are
				// unreadable, and this preview is where the operator accepts that it went
				// away. The next run freezes its documents (doc/410 §3.4).
				out.Tables = append(out.Tables, ConnectorPreviewTable{Table: label, Status: connectorTableMissing})
				read++
				row = &connectorTableRunStats{}
				continue
			}
		}
		partial, terr := s.previewConnectorTable(ctx, p, run, cred, cursor, budget, out, running, row)
		if terr != nil {
			if firstErr == nil {
				firstErr = terr
			}
			if label != "" {
				out.Tables = append(out.Tables, ConnectorPreviewTable{Table: label, Status: connectorTableFailed, Error: strutil.Truncate(terr.Error(), 300)})
			}
			// Reset the per-table row as well: without it the next table's preview
			// would be reported with this table's counts folded in.
			row = &connectorTableRunStats{}
			continue
		}
		read++
		if label != "" {
			out.Tables = append(out.Tables, ConnectorPreviewTable{Table: label, Status: connectorTableOK,
				Added: row.Added, Changed: row.Changed, Deleted: row.Deleted, Partial: partial})
		}
		if partial {
			// One table that could not be read to its end is enough to make the whole
			// preview unable to speak about deletions.
			out.Truncated = true
		}
		row = &connectorTableRunStats{}
	}
	if read == 0 && firstErr != nil {
		// Nothing could be read at all: the source itself is the story, not one table.
		return nil, httperr.New(502, 40332, errConnectorUnreachable+": "+firstErr.Error())
	}
	out.Added, out.Changed, out.Deleted, out.Skipped = running.Added, running.Changed, running.Deleted, running.Skipped
	return out, nil
}

// connectorPreviewRead is how far one table's dry run may walk.
type connectorPreviewRead struct {
	// limit caps the entries the preview *lists*. When full is set it does not cap
	// the counts: the numbers describe the table, the list is a sample of it.
	limit int
	// full asks the walk to exhaust the table, which is the only way `deleted` can
	// become a claim instead of a silence.
	full bool
}

// connectorPreviewFullMaxPages bounds a full preview so one request cannot walk a
// source forever. It is the same 200 pages a REST binding scans with by default:
// a preview that answered "deleted: 0" for a source the run itself gives up on
// would be a worse lie than an honest `truncated`.
const connectorPreviewFullMaxPages = 200

// previewConnectorTable dry-runs one table and folds what it saw into the preview.
// `cursor` is the whole binding's cursor; only this table's slice is allowed to
// produce deletions, for the same reason the run slices it (doc/410 §4.5).
//
// It reports whether the walk reached the end of the table. A partial walk counts
// what it saw and claims no deletion: the same rule the run follows, so a preview
// and a run disagreeing about "could not finish reading" cannot happen.
func (s *Service) previewConnectorTable(ctx context.Context, p connectorpkg.Provider, run connectorTableRun, cred map[string]string, cursor map[string]string, read connectorPreviewRead, out *ConnectorPreview, running *connectorRunStats, row *connectorTableRunStats) (bool, error) {
	// `local` is every key this walk saw, not every key it listed: a full preview
	// lists at most `limit` entries but must compare the whole table against the
	// cursor, or the untouched tail of the list would look deleted.
	local := make(map[string]struct{}, model.ConnectorMaxBatch)
	tokens := make(map[string]struct{}, 8)
	exhausted := false
	token := ""
	for page := 1; ; page++ {
		entries, next, err := p.List(ctx, run.Spec, cred, token)
		if err != nil {
			return false, err
		}
		// The last page's token is what an operator would see the run continue from;
		// a full walk that reached the end therefore reports no cursor at all.
		out.CursorReturned = next
		// An empty page is only the end of the walk when it comes without a next
		// token: a provider may withhold a whole page and still hand out the token
		// that moves past it (the run reads this the same way).
		if len(entries) == 0 {
			if next == "" {
				exhausted = true
				break
			}
			token = next
			continue
		}
		seenTwice := false
		for _, e := range entries {
			if _, dup := local[e.Key]; dup {
				// A key twice in one walk is the run's `duplicate key` abort: the set of
				// keys this preview saw is not the set that exists, so it may not claim
				// a deletion. Reported as partial rather than retried.
				seenTwice = true
				break
			}
			local[e.Key] = struct{}{}
			// `listed` is what decides whether the entry gets a row in `entries`; the
			// counts follow it while the preview is a page (limit included, as before)
			// and follow the whole table once it is full.
			listed := len(out.Entries) < read.limit
			change := "added"
			old, exists := cursor[e.Key]
			switch {
			case !connectorPublishableEntry(p.Type(), e.Key):
				// A file the parser cannot turn into a document (a logo, an archive) is
				// neither new nor changed knowledge: the run skips it, so the preview must
				// not fold it into `added`. It is still listed, because "this folder holds
				// four files and three documents" is the answer the operator came for.
				change = connectorPreviewChangeUnsupported
			case exists && old == e.Revision:
				change = "unchanged"
				if read.full || listed {
					running.Skipped++
					row.Skipped++
				}
			case exists:
				change = "changed"
				if read.full || listed {
					running.Changed++
					row.Changed++
				}
			default:
				if read.full || listed {
					running.Added++
					row.Added++
				}
			}
			if listed {
				out.Entries = append(out.Entries, ConnectorPreviewEntry{
					Key: e.Key, Kind: e.Kind, Size: e.Size, Revision: e.Revision, Change: change,
				})
			}
		}
		if seenTwice {
			break
		}
		if next == "" {
			exhausted = true
			break
		}
		if !read.full {
			// One page is the whole of a shallow preview: `next` says there is more,
			// which is exactly why this preview cannot count deletions.
			break
		}
		if page >= connectorPreviewFullMaxPages {
			break
		}
		if _, looped := tokens[next]; looped {
			break
		}
		tokens[next] = struct{}{}
		token = next
	}
	// Only report deletions when this table's scan was exhausted; otherwise the
	// unscanned tail would look deleted.
	if exhausted {
		for _, key := range cursorSliceOf(cursor, run.Prefix) {
			if _, ok := local[key]; ok {
				continue
			}
			if !connectorPublishableEntry(p.Type(), key) {
				// It never became a document, so its disappearance retires nothing.
				continue
			}
			running.Deleted++
			row.Deleted++
			if len(out.Entries) < read.limit {
				out.Entries = append(out.Entries, ConnectorPreviewEntry{Key: key, Change: "deleted"})
			}
		}
	}
	return !exhausted, nil
}

// EnqueueConnectorManualTrigger runs a connector sync immediately (via the
// durable job queue) on manual request. Returns false when a run is already
// queued so manual and scheduled runs cannot pile up (doc/225 F6).
func (s *Service) EnqueueConnectorManualTrigger(ctx context.Context, scopeAll bool, tenantIDs []string, id, actor string) (bool, error) {
	if s.Runner == nil {
		return false, httperr.Internal("async worker not initialized")
	}
	c, err := s.Store.GetConnectorForScope(ctx, scopeAll, tenantIDs, id)
	if err != nil {
		return false, err
	}
	if c == nil {
		return false, httperr.New(404, 40330, errConnectorNotFound)
	}
	if !connectorSchedulingEnabled(c) {
		return false, httperr.BadRequest(40334, errConnectorDisabled)
	}
	// doc/410 §4.3: a binding whose documents still live under the pre-table keys is
	// refused before any run is queued. Queuing it would produce a run that fails on
	// the first thing it does, and a red history row is a worse answer than a 409 that
	// names the preview the operator has to read.
	if pending, perr := s.connectorRekeyPending(ctx, c); perr != nil {
		return false, perr
	} else if pending {
		return false, httperr.New(409, 40347, errConnectorRekeyRequired)
	}
	if n, cerr := s.Store.ListActiveConnectorRuns(ctx, c.ID); cerr != nil {
		return false, cerr
	} else if n > 0 {
		return false, httperr.New(409, 40336, errConnectorActiveRun)
	}
	if n, cerr := s.Store.CountActiveJobsWithPayload(ctx, model.JobKindConnectorSync, c.TenantID, "", map[string]interface{}{"connector_id": c.ID}); cerr != nil {
		return false, cerr
	} else if n > 0 {
		return false, httperr.New(409, 40336, errConnectorActiveRun)
	}
	actor = strings.TrimSpace(actor)
	if actor == "" {
		actor = connectorActorSystem
	}
	payload, _ := json.Marshal(connectorSyncJobPayload{
		ConnectorID: c.ID, Trigger: model.ConnectorRunTriggerManual,
		UserID: actor, TraceID: connectorSyncTraceID(ctx),
	})
	queued, qerr := s.Runner.Enqueue(ctx, model.JobKindConnectorSync, "connector_sync:"+c.ID+":manual:"+time.Now().UTC().Format("20060102T150405Z"), c.TenantID, string(payload), time.Time{}, 0)
	return queued, qerr
}

// ScheduleConnectorNext arms (or re-arms) one recurring sync job for a
// non-manual connector. It never keeps two active sync jobs for the same
// connector, and a finishing worker excludes its own claim via excludeJobID so
// re-arming is not blocked (doc/225 §6.2).
func (s *Service) ScheduleConnectorNext(ctx context.Context, tenantID, connectorID, excludeJobID string) (bool, error) {
	if s.Runner == nil {
		return false, httperr.Internal("async worker not initialized")
	}
	c, err := s.Store.GetConnector(ctx, tenantID, connectorID)
	if err != nil {
		return false, err
	}
	if c == nil {
		return false, nil
	}
	if c.ScheduleKind == model.ConnectorScheduleManual || !connectorSchedulingEnabled(c) {
		return false, nil
	}
	// doc/410 §4.3: an unconfirmed re-key pauses the schedule instead of failing it.
	// Nothing is due while a human still has to read the preview, and a skipped run
	// per interval would be a red row that says "sync failed" about a state that is
	// waiting on purpose. Confirming the re-key arms the interval again.
	if pending, perr := s.connectorRekeyPending(ctx, c); perr != nil {
		return false, perr
	} else if pending {
		slog.Debug("connector schedule paused: re-key awaits confirmation", "connector_id", c.ID)
		return false, nil
	}
	active, err := s.Store.CountActiveJobsWithPayload(ctx, model.JobKindConnectorSync, c.TenantID, excludeJobID, map[string]interface{}{"connector_id": c.ID})
	if err != nil {
		return false, err
	}
	if active > 0 {
		return false, nil
	}
	next, err := s.Store.ConnectorScheduleRunAfter(ctx, c, time.Now().UTC())
	if err != nil {
		return false, err
	}
	payload, _ := json.Marshal(connectorSyncJobPayload{
		ConnectorID: c.ID, Trigger: model.ConnectorRunTriggerScheduled,
		UserID: connectorActorSystem, TraceID: newConnectorTraceID(),
	})
	key := "connector_sync:" + c.ID + ":" + next.UTC().Format("20060102T150405Z")
	return s.Runner.Enqueue(ctx, model.JobKindConnectorSync, key, c.TenantID, string(payload), next, 0)
}

// BootstrapConnectorSchedules re-arms recurring syncs after a restart: the
// durable queue holds pending jobs, but a connector whose next run was never
// enqueued (or whose job was lost) would otherwise stay idle forever.
func (s *Service) BootstrapConnectorSchedules(ctx context.Context) {
	if s.Runner == nil {
		return
	}
	rows, err := s.Store.ListSchedulableConnectors(ctx, time.Now().UTC())
	if err != nil {
		slog.Warn("connector schedule bootstrap list failed", "error", err)
		return
	}
	for i := range rows {
		c := &rows[i]
		if _, serr := s.ScheduleConnectorNext(ctx, c.TenantID, c.ID, ""); serr != nil {
			slog.Warn("connector schedule bootstrap failed", "connector_id", c.ID, "error", serr)
		}
	}
}

// ScheduleConnectorRetention arms the platform-wide daily run-history purge.
func (s *Service) ScheduleConnectorRetention(ctx context.Context, excludeID string) (bool, error) {
	if s.Runner == nil {
		return false, httperr.Internal("async worker not initialized")
	}
	active, err := s.Store.CountActiveJobsExcept(ctx, model.JobKindConnectorRetention, SystemTenantID, excludeID)
	if err != nil {
		return false, err
	}
	if active > 0 {
		return false, nil
	}
	now := time.Now().UTC()
	key := "connector_retention:" + now.Format("20060102")
	return s.Runner.Enqueue(ctx, model.JobKindConnectorRetention, key, SystemTenantID, "", now.Add(24*time.Hour), 0)
}

// connectorSkippedItem records why one provider object was skipped. Detail
// rows are bounded so a huge source cannot bloat run history.
type connectorSkippedItem struct {
	Key    string `json:"key"`
	Reason string `json:"reason"`
	Size   int64  `json:"size,omitempty"`
}

// connectorRunStats accumulates one sync's counters.
type connectorRunStats struct {
	Added   int
	Changed int
	Deleted int
	Skipped int
	Failed  int
	// Unchanged counts objects skipped by the cursor fast-path; they are
	// summarized rather than listed individually.
	Unchanged int
	// Failures carries bounded per-item error summaries (never credentials).
	Failures []string
	// Scan is the provider's own accounting for this run (pages, rows, round
	// trips, query time, time spent waiting on a rate limit). It is filled when
	// the run closes its provider instance, so a scan that stopped halfway still
	// reports how far it got.
	Scan connectorpkg.ScanStats
	// SnapshotStatus is what this run proved about its own coverage
	// (`complete`/`aborted`/`failed`). It is reported to the caller because the
	// difference between "nothing was removed" and "removals were refused" is the
	// difference between a quiet run and a source nobody has read fully (doc/306
	// §8.6), and only the snapshot knows which one happened.
	SnapshotStatus string
	// SkippedItems carries bounded skip reasons: an oversize object ("large") or a
	// file the parser cannot turn into a document ("unsupported").
	SkippedItems []connectorSkippedItem
	// Pipeline is doc/306 §75's four-way split of what happened to each object the
	// run attempted (see connectorPipelineStats). It is reported, not enforced: the
	// run's own status still answers "did the scan do its job".
	Pipeline connectorPipelineStats
	// Tables is the per-table accounting of a multi-table run (doc/410 §4.7). A v1
	// connector fills it with its single table, so the detail shape is the same
	// whatever version wrote it and a reader never has to branch.
	Tables []connectorTableRunStats
	// Budget is the upload budget this run was held to (doc/410 §5.6), so the detail
	// can say what number left the tail of a database unread.
	Budget int
	// ParallelTables is how many tables this run scanned at once (doc/410 §5.7). It
	// is reported because a wall clock without it cannot be read: a wide binding that
	// took four minutes on a serial deployment and one that took four minutes because
	// the source was slow look identical, and only one of them is a setting to change.
	ParallelTables int
	// Partial marks a run that finished with some tables healthy and some not
	// (doc/410 §4.8). The run's status becomes `partial` and the connector
	// `degraded`: one table losing its grant must not paint the database red.
	Partial bool
	// Rekey is the identity migration this run performed (doc/410 §4.3): the old
	// documents it retired and the new ones it published. Nil for every run that had
	// no old identity to retire.
	Rekey *connectorRekeyOutcome
}

const (
	connectorFailureDetailLimit = 20
	connectorSkippedDetailLimit = 50
	connectorSkippedKeyLimit    = 256
)

func (st *connectorRunStats) addFailure(msg string) {
	st.Failed++
	if len(st.Failures) < connectorFailureDetailLimit {
		st.Failures = append(st.Failures, msg)
	}
}

func (st *connectorRunStats) addSkip(key, reason string, size int64) {
	st.Skipped++
	if len(st.SkippedItems) >= connectorSkippedDetailLimit {
		return
	}
	if r := []rune(key); len(r) > connectorSkippedKeyLimit {
		key = string(r[:connectorSkippedKeyLimit]) + "…"
	}
	st.SkippedItems = append(st.SkippedItems, connectorSkippedItem{Key: key, Reason: reason, Size: size})
}

// connectorSchedulingEnabled is the single scheduling gate: operator intent
// (Enabled) and runtime health (Status) must both allow a run.
func connectorSchedulingEnabled(c *model.Connector) bool {
	return c != nil && c.Enabled && c.Status != model.ConnectorStatusDisabled
}

// connectorRuntime resolves provider, spec and decrypted credential.
func (s *Service) connectorRuntime(ctx context.Context, c *model.Connector) (connectorpkg.Provider, map[string]any, map[string]string, error) {
	p := s.connectorProviders().New(c.Provider)
	if p == nil {
		return nil, nil, nil, httperr.BadRequest(40333, errConnectorProviderUnsup)
	}
	spec, err := parseConnectorSpec(c.SpecJSON)
	if err != nil {
		return nil, nil, nil, httperr.BadRequest(40333, errConnectorSpecInvalid+": "+err.Error())
	}
	cred, err := s.connectorCredential(ctx, c)
	if err != nil {
		return nil, nil, nil, err
	}
	return p, spec, cred, nil
}

// syncConnectorOnce runs the scan -> diff -> apply -> commit pipeline for every
// table the binding reads (doc/225 §8). It is context-bounded by the caller's hard
// deadline; each table commits its own cursor after every page so an interrupted
// run keeps progress (F5), and deletions are only tombstoned after that table's
// scan reached its end.
//
// Since doc/340 S4 the per-page commit is CommitScanBatch: the page's change
// events and the cursor it advances past them land in one transaction, so a
// failed append costs a re-scan instead of a silently skipped change.
//
// The layering is the point of doc/410 §5.2: one provider instance per run (its
// pool is the run's pool), one discovery to learn which tables still exist, then
// one scanConnectorTable per table. A v1 connector has exactly one table and keeps
// the single-table behavior byte for byte; a v2 connector gets per-table cursors,
// per-table completeness proofs and per-table failure isolation, so a table whose
// grant was revoked cannot hide the forty-nine that updated.
func (s *Service) syncConnectorOnce(ctx context.Context, c *model.Connector) (*connectorRunStats, error) {
	p, spec, cred, err := s.connectorRuntime(ctx, c)
	if err != nil {
		return nil, err
	}
	stats := &connectorRunStats{}
	// A multi-table run scans every table on its own provider instance, so this one
	// only ever reads the tables and never accumulates a scan of its own.
	perTableInstances := false
	defer func() {
		// Read the accounting before closing the instance: Close drops the pool a
		// database provider measures against, and a closed provider answering
		// "zero pages" would make the detail line lie about a scan that happened.
		if !perTableInstances {
			stats.Scan = connectorpkg.ScanStatsOf(p)
		}
		connectorpkg.CloseProvider(p)
	}()
	cs, err := parseConnSpec(c.Provider, spec)
	if err != nil {
		return stats, err
	}
	perTableInstances = cs.multiTable()
	plan := cs.plan(c.Provider)
	// doc/410 §4.3: the re-key decision comes first, before any source read, because
	// it is a question about the ledger and the answer decides whether this run is
	// allowed to touch the dataset at all. It is computed here and passed to the
	// retirement below so one run answers it once.
	rekey, rerr := s.connectorRekeyPlanFor(ctx, c, spec, cs)
	if rerr != nil {
		return stats, rerr
	}
	// Only a v2 spec can have old documents to migrate: a v1 spec's documents are its
	// own identity, and gating its runs would stop every single-table binding
	// (doc/410 §11.2). A plan built for a v1 spec describes an upgrade nobody has made
	// yet, so it neither gates nor retires.
	if rekey != nil && !rekey.Normalize && c.RekeyApprovedAt == nil {
		return stats, httperr.New(409, 40347, errConnectorRekeyRequired)
	}
	// One discovery read answers both questions this run asks of the catalogue: whether
	// the fold the gate compares still describes a table (absent ones fold as a marker)
	// and which tables still exist to scan (absent ones freeze).
	present := s.connectorPresentTables(ctx, p, cs, cred)
	if serr := s.checkConnectorSchema(ctx, c, p, plan, cs.multiTable(), cred, present); serr != nil {
		return stats, serr
	}
	cursor := parseConnectorCursor(c.CursorJSON)
	cursors := newConnectorCursors(cursor, c.CursorJSON)
	// Before the scan, not after: the new keys are published by that very scan, so the
	// window where a document is missing entirely lasts one run (doc/410 §4.3).
	if rerr := s.retireConnectorLegacySources(ctx, c, rekey, cursors, stats); rerr != nil {
		return stats, rerr
	}
	// doc/410 §5.6: the tables a previous run could not finish go first, and this run
	// stops at a table boundary once its upload budget is spent. Both are read from the
	// previous run's detail, so the schedule needs no new column and no new state.
	budget := s.connectorRunBudget()
	stats.Budget = budget
	plan = connectorRunTableOrder(plan, s.connectorBacklogTables(ctx, c))
	// doc/410 §5.7: the loop below scans one table at a time by default and a few at
	// a time when the deployment says so. Every table still reaches its own verdict;
	// what the width changes is how long a wide binding takes, not what it concludes.
	if serr := s.scanConnectorTables(ctx, c, p, plan, present, cred, cursors, budget, perTableInstances, stats); serr != nil {
		return stats, serr
	}
	if cerr := ctx.Err(); cerr != nil {
		return stats, cerr
	}
	return stats, nil
}

// checkConnectorSchema compares the shape this binding publishes through against
// what the source has now (doc/409 T07). The first run records it; a later run that
// sees a different set of (column, type) pairs refuses — a `content_columns: "*"`
// table that grew a column changes every document it produces, and publishing that
// unattended is how a knowledge base fills with content nobody chose. The way back
// is one deliberate act: a preview, which records the new shape as seen.
//
// A v2 spec has one shape per table, and there is no column to keep them in this
// release (doc/410 §11), so the set is folded into the one scalar the binding
// already stores: any table changing refuses the whole run. That is fail-closed —
// stricter than per-table drift, never looser. A table the source no longer has is
// folded as a fixed marker rather than read, so a dropped table asks for one
// preview and then freezes its documents instead of erroring every run forever.
func (s *Service) checkConnectorSchema(ctx context.Context, c *model.Connector, p connectorpkg.Provider, plan []connectorTableRun, multi bool, cred map[string]string, present map[string]struct{}) error {
	fingerprint := ""
	if multi {
		fp, ferr := s.connectorShapeFingerprint(ctx, p, plan, present, cred)
		if ferr != nil {
			return fmt.Errorf("connector schema check failed: %w", ferr)
		}
		fingerprint = fp
	} else if len(plan) > 0 {
		fp, ferr := connectorpkg.SchemaFingerprintOf(ctx, p, plan[0].Spec, cred)
		if ferr != nil {
			return fmt.Errorf("connector schema check failed: %w", ferr)
		}
		fingerprint = fp
	}
	if fingerprint == "" {
		return nil
	}
	switch {
	case c.SchemaFingerprint == "":
		if _, serr := s.Store.SetConnectorSchema(ctx, c.TenantID, c.ID, fingerprint, ""); serr != nil {
			return serr
		}
		c.SchemaFingerprint = fingerprint
	case fingerprint != c.SchemaFingerprint:
		if c.SchemaPreviewFingerprint != fingerprint {
			return fmt.Errorf("%s: in effect %s, observed %s", errConnectorSchemaDrift, c.SchemaFingerprint, fingerprint)
		}
		if _, serr := s.Store.SetConnectorSchema(ctx, c.TenantID, c.ID, fingerprint, ""); serr != nil {
			return serr
		}
		c.SchemaFingerprint = fingerprint
	}
	return nil
}

// connectorPresentTables answers "which of the spec's tables does the source still
// have" from one discovery read, for the whole run (doc/410 §4.7). A discovery that
// fails returns nil, and nil means "unknown": the scan itself is the authority on
// whether the source reads, and a run must not be blockable by the query that
// exists only to improve its error messages. A v1 connector skips the read
// entirely, because its table's absence has always surfaced as a scan error and
// that behavior is not this release's to change.
func (s *Service) connectorPresentTables(ctx context.Context, p connectorpkg.Provider, cs connSpec, cred map[string]string) map[string]struct{} {
	if !cs.multiTable() {
		return nil
	}
	dctx, cancel := context.WithTimeout(ctx, connectorDiscoveryTimeout)
	defer cancel()
	tables, ok, err := connectorpkg.ListTablesOf(dctx, p, cs.Conn, cred)
	if !ok || err != nil {
		if err != nil {
			slog.Debug("connector discovery for presence failed", "error", err)
		}
		return nil
	}
	set := make(map[string]struct{}, len(tables))
	for _, t := range tables {
		set[t.Name] = struct{}{}
	}
	return set
}

// foldConnectorTableStats adds one table's accounting to the run's totals and
// fills the per-table row detail_json carries (doc/410 §4.7). The totals stay the
// single number the list page reads, so a v1 connector's run row is unchanged.
func foldConnectorTableStats(total, one *connectorRunStats, row *connectorTableRunStats) {
	total.Added += one.Added
	total.Changed += one.Changed
	total.Deleted += one.Deleted
	total.Skipped += one.Skipped
	total.Failed += one.Failed
	total.Unchanged += one.Unchanged
	total.SkippedItems = append(total.SkippedItems, one.SkippedItems...)
	total.Pipeline.Uploaded += one.Pipeline.Uploaded
	total.Pipeline.Parsing += one.Pipeline.Parsing
	total.Pipeline.Verified += one.Pipeline.Verified
	total.Pipeline.Failed += one.Pipeline.Failed
	total.Scan.Pages += one.Scan.Pages
	total.Scan.Rows += one.Scan.Rows
	total.Scan.Requests += one.Scan.Requests
	total.Scan.QueryMillis += one.Scan.QueryMillis
	total.Scan.ThrottleMillis += one.Scan.ThrottleMillis
	total.Scan.SoftDeleted += one.Scan.SoftDeleted
	for _, msg := range one.Failures {
		if len(total.Failures) < connectorFailureDetailLimit {
			total.Failures = append(total.Failures, msg)
		}
	}
	// One complete proof is not the run's story; the worst table's is. A run whose
	// third table could not prove its coverage did not retire documents safely,
	// whatever the other two proved.
	if one.SnapshotStatus != "" && (total.SnapshotStatus == "" || one.SnapshotStatus != model.SnapshotStatusComplete) {
		total.SnapshotStatus = one.SnapshotStatus
	}
	row.Added, row.Changed, row.Deleted = one.Added, one.Changed, one.Deleted
	row.Skipped, row.Failed = one.Skipped, one.Failed
	row.Rows, row.Pages = one.Scan.Rows, one.Scan.Pages
	row.SnapshotStatus = one.SnapshotStatus
	row.DeletionCandidates = one.Deleted
}

// scanConnectorTable is the single-table scan: one table's provider spec, one
// table's cursor slice, one snapshot, one deletion decision. `stats` is this
// table's own accounting; the caller folds it into the run's totals.
func (s *Service) scanConnectorTable(ctx context.Context, c *model.Connector, p connectorpkg.Provider, run connectorTableRun, cred map[string]string, cursors *connectorCursors, stats *connectorRunStats) error {
	spec := run.Spec
	prevKeys := cursors.sliceOf(run.Prefix)
	seen := make(map[string]struct{}, len(prevKeys))
	// doc/306 §8.6: every run that could retire a document opens a completeness
	// proof before it reads anything. What it promises to cover is derived from the
	// binding's spec, not from the run, so the promise cannot be retrofitted to the
	// result; what it actually covered is filled in as pages arrive.
	// doc/306 §11.3: the mapping is read once per run and folded into every revision.
	// A binding with no mapping behaves exactly as before (empty tag, unchanged
	// revisions), so adopting mappings cannot silently re-publish a dataset that
	// nobody configured. Indexing a nil map yields "", so the absence of rows is
	// handled by the same line rather than by a second branch.
	//
	// The tag is read once and used twice on purpose: it folds into the revision the
	// cursor remembers *and* into the revision identity the upload compares, so a
	// mapping edit has to be accepted by both halves or by neither. Reading it twice
	// would let a bump reach the cursor while the upload still answered "unchanged"
	// — the 2026-12-08 bug: a cursor revision that publishes nothing.
	objectName := connectorSnapshotScope(c, spec).Object
	mappingTag := s.connectorMappingTags(ctx, c)[objectName]

	var ev connectorScanEvidence
	ev.seen = seen
	snap := s.openConnectorSnapshot(ctx, c, spec, len(prevKeys))
	if snap != nil {
		// The early-return half: a run that errors or is cancelled still leaves a
		// snapshot row, and that row must say "aborted" rather than staying `running`
		// forever. The normal path finishes the snapshot below, before the deletion
		// gate reads it, so this defer only fires when something went wrong.
		defer func() {
			if snap.Status == model.SnapshotStatusRunning {
				s.finishConnectorSnapshot(ctx, c, snap, p, &ev)
			}
		}()
	}
	// scanID names this scan, so two scans that observed the same revision are
	// tellable apart and one scan's retried delivery is not mistaken for another's.
	scanID := id.New()
	var pending []repository.AppendChangeEventRequest
	token := ""
	lastCheck := time.Now()
	completed := false

	for {
		if snap != nil {
			// A token the run has already walked past is not a longer scan, it is the
			// same page twice, and a proof that counted it twice would claim rows the
			// source does not have.
			if token != "" {
				if _, looped := ev.tokens[token]; looped {
					ev.abort(model.SnapshotAbortTokenCycle)
				} else {
					if ev.tokens == nil {
						ev.tokens = make(map[string]struct{}, 8)
					}
					ev.tokens[token] = struct{}{}
				}
			}
			ev.pages++
		}
		entries, next, lerr := p.List(ctx, spec, cred, token)
		if lerr != nil {
			return fmt.Errorf("connector scan failed: %w", lerr)
		}
		// An empty page is only the end of the scan when it comes without a next
		// token. A provider may withhold a whole page (soft-deleted rows are
		// scanned and then kept out) and still hand out the token that moves past
		// it; treating that page as finished would let the deletion pass retire
		// every row the scan never reached.
		if len(entries) == 0 {
			if next == "" {
				completed = true
				break
			}
			token = next
			continue
		}
		if snap != nil {
			// A keyset scan never returns the same key twice; when it does, either the
			// provider repeated a page or the source's ordering is not stable, and in
			// both cases the set of keys this run saw is not the set that exists.
			for _, entry := range entries {
				if _, dup := ev.keys[entry.Key]; dup {
					ev.abort(model.SnapshotAbortDuplicateKey)
					break
				}
				if ev.keys == nil {
					ev.keys = map[string]struct{}{entry.Key: {}}
				} else {
					ev.keys[entry.Key] = struct{}{}
				}
			}
		}
		settings, _ := s.connectorSettings()
		maxObjectBytes := int64(settings.MaxObjectMB) << 20
		if snap != nil && ev.aborted() {
			// The proof is already broken, so the remaining pages cannot repair it:
			// the source repeated a page or handed out a key twice, and the set of
			// rows this run saw is not the set that exists. The run stops and says
			// so — the next page could still publish content under a snapshot that
			// can never allow a deletion, which reads as a clean run to everyone
			// downstream.
			return fmt.Errorf("%s: %s", errConnectorScanUnproven, ev.reason)
		}
		for _, entry := range entries {
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			if mappingTag != "" {
				entry.Revision = mappingRevision(entry.Revision, mappingTag)
			}
			oldRevision, exists := cursors.get(entry.Key)
			seen[entry.Key] = struct{}{}
			if exists && oldRevision == entry.Revision {
				stats.Skipped++
				stats.Unchanged++
				continue
			}
			if entry.Size > maxObjectBytes {
				// doc/225 §6.2: oversize objects are skipped(large), not failed;
				// remember the revision so the next run does not re-download it.
				// No event: nothing about the source changed from our point of view
				// that the ledger would be right to publish.
				stats.addSkip(entry.Key, "large", entry.Size)
				cursors.set(entry.Key, entry.Revision)
				continue
			}
			if !connectorPublishableEntry(c.Provider, entry.Key) {
				// A folder, bucket or collection holds more than documents: logos,
				// archives, exports. The upload gate refuses each of them, and one
				// refusal turns the whole run red (and re-downloads the same bytes every
				// run), which is how a perfectly healthy source gets reported as broken.
				// Skipped before the download, with the same shape as the oversize case:
				// the reason is recorded and the cursor moves past it.
				stats.addSkip(entry.Key, "unsupported", entry.Size)
				cursors.set(entry.Key, entry.Revision)
				continue
			}
			sourceKey := connectorSourceKey(c, entry.Key)
			// Read the ledger before uploading: it is the only place that knows a
			// revision is already in flight. Re-uploading it would be refused with
			// 409/40298 anyway, and counting that refusal as a failure is how a page
			// whose documents are still parsing would never advance its cursor.
			ledger, lerr := s.Store.GetIncrementalLedger(ctx, c.TenantID, c.TargetDatasetID, sourceKey)
			if lerr != nil {
				stats.addFailure(entry.Key + ": ledger: " + lerr.Error())
				stats.Pipeline.Failed++
				continue
			}
			if ledger != nil && ledger.State == model.IncrementalStateParsing {
				// In flight from an earlier attempt. The observation is recorded and
				// the cursor moves, but the bucket says plainly that this run did not
				// touch the engine: only the parse verdict is missing.
				//
				// No event is queued: whatever put this revision in flight already
				// owns the delivery, and a second delivery for a revision that is
				// already being parsed is how a document gets parsed twice. The
				// bucket, not an event, is where this run's contribution is recorded.
				stats.Pipeline.Parsing++
				cursors.set(entry.Key, entry.Revision)
				continue
			}
			content, derr := p.Download(ctx, spec, cred, entry.Key)
			if derr != nil {
				stats.addFailure(entry.Key + ": download: " + derr.Error())
				stats.Pipeline.Failed++
				continue
			}
			objectName := connectorObjectName(entry.Key, run.KeyScope)
			// doc/306 §0.5, the revert half of A→B→A: after a failed attempt the newest
			// ledger row is the failure, but the engine still serves the revision before
			// it. When the source comes back to exactly that revision there is nothing to
			// publish, and uploading anyway would mint a revision for content that is
			// already live. The question is asked *before* the upload for that reason,
			// and only when a failed attempt is what stands in the way: in the ordinary
			// changed case the upload itself leaves a `parsing` row behind and answers it
			// for free.
			if ledger != nil && (ledger.State == model.IncrementalStateFailed || ledger.State == model.IncrementalStateNeedsReview) {
				reverted, rerr := s.observationRevertsToActiveRevision(ctx, c, sourceKey, objectName, mappingTag, content)
				if rerr != nil {
					stats.addFailure(entry.Key + ": ledger: " + rerr.Error())
					stats.Pipeline.Failed++
					continue
				}
				if reverted {
					// The failed revision's event described a revision the source has
					// left; close it instead of letting it keep this source key's only
					// slot until its retry budget runs out.
					if cerr := s.closeOpenChangeEvent(ctx, c, sourceKey, model.ChangeStreamContent, model.ChangeIgnoredReverted); cerr != nil {
						stats.addFailure(entry.Key + ": event: " + cerr.Error())
						stats.Pipeline.Failed++
						continue
					}
					stats.Unchanged++
					stats.Pipeline.Verified++
					cursors.set(entry.Key, entry.Revision)
					continue
				}
			}
			if _, uerr := s.UploadDocumentWithMappedSourceKey(ctx, c.TenantID, c.TargetDatasetID, connectorUploader, objectName, sourceKey, mappingTag, content); uerr != nil {
				stats.addFailure(entry.Key + ": upload: " + uerr.Error())
				stats.Pipeline.Failed++
				continue
			}
			// The event decision is made from the row the upload left behind, because
			// that row is the only thing that knows whether this run published anything:
			// still `active` means UploadDocumentWithMappedSourceKey took its unchanged
			// branch (nothing to publish), `parsing` means a new revision was created. Asking
			// the content fingerprint instead would answer "have I seen these bytes", not
			// "does the source differ from what readers get" — the A→B→A mistake.
			accepted, lerr := s.Store.GetIncrementalLedger(ctx, c.TenantID, c.TargetDatasetID, sourceKey)
			if lerr != nil {
				stats.addFailure(entry.Key + ": ledger: " + lerr.Error())
				stats.Pipeline.Failed++
				continue
			}
			if accepted != nil && accepted.State == model.IncrementalStateActive {
				// Nothing was handed to the engine, so there is no change for a publisher
				// to hear about. What to do with an open event depends on what it says:
				// an event for *this* revision is the delivery that is already running
				// (S43's reuse — leave it, queue nothing), while an event for another
				// revision describes an attempt the source has since abandoned and is
				// closed as reverted.
				openEvent, oerr := s.openChangeEvent(ctx, c, sourceKey, model.ChangeStreamContent)
				if oerr != nil {
					stats.addFailure(entry.Key + ": event: " + oerr.Error())
					stats.Pipeline.Failed++
					continue
				}
				if openEvent != nil && !shouldSkipAsDuplicate(openEvent, model.ChangeOpUpsert, entry.Revision) {
					if _, ierr := s.Store.IgnoreOpenChangeEvent(ctx, c.TenantID, openEvent.ID, model.ChangeIgnoredReverted, time.Now().UTC()); ierr != nil {
						stats.addFailure(entry.Key + ": event: " + ierr.Error())
						stats.Pipeline.Failed++
						continue
					}
				}
				stats.Unchanged++
				stats.Pipeline.Verified++
				cursors.set(entry.Key, entry.Revision)
				continue
			}
			if exists {
				stats.Changed++
			} else {
				stats.Added++
			}
			s.recordConnectorPipelineStage(ctx, c, sourceKey, stats)
			// The upload left exactly one row behind, and that row is the revision this
			// event announces: naming it is what lets the Worker later check "is *this*
			// revision the live one" instead of "is some revision live" (doc/306 §5.3
			// rule 2). `accepted` was read back above for the publish/no-publish decision,
			// so the association costs nothing.
			ledgerRevision := accepted.Revision
			event, eerr := s.connectorChangeEventForSource(ctx, c, scanID, sourceKey, model.ChangeOpUpsert, entry.Revision, &ledgerRevision, time.Now().UTC())
			if eerr != nil {
				stats.addFailure(entry.Key + ": event: " + eerr.Error())
				stats.Pipeline.Failed++
				continue
			}
			pending = append(pending, event)
			cursors.set(entry.Key, entry.Revision)
		}
		// F5 + S4: the events this page observed and the checkpoint that moves past
		// them commit together. If the append fails, `cursor` stays at its old value
		// on disk and the next run re-scans this page: the deliveries are recognised
		// by their idempotency keys, so a re-scan queues the same events, not more.
		if cerr := s.commitScanPage(ctx, c, cursors, &pending); cerr != nil {
			return cerr
		}
		// doc/225 F8: re-check cancellation at least every batch and every 5s.
		if nowCheck := time.Now(); nowCheck.Sub(lastCheck) >= 5*time.Second {
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			lastCheck = nowCheck
		}
		if next == "" {
			completed = true
			break
		}
		token = next
	}

	if !completed {
		return ctx.Err()
	}
	if snap != nil {
		// A scan that reached EOF is complete for *its pages*, not for its scope: the
		// key set is what closes it. The verdict is computed and written here, before
		// the deletion gate reads it, so "may this run retire a document" is answered
		// by evidence that was already recorded rather than by a defer that runs after
		// the removals have happened.
		ev.eof = true
		s.finishConnectorSnapshot(ctx, c, snap, p, &ev)
	}

	// doc/306 §8.6: a complete scan is necessary but not sufficient. A source that was
	// re-pointed at an empty or half-permissioned directory lists fine and is complete,
	// and the deletions that follow would be a mass retirement caused by a
	// misconfiguration. Automatic runs can never confirm one, so they refuse and fail
	// the run loudly; a human who has read the numbers can apply the batch API with
	// `mass_removal_approved`.
	if snap != nil && !model.SnapshotAllowsDeletion(snap.Status) {
		// Zero deletions, deliberately. The reason is already on the snapshot row
		// (`complete_reason`/`error`), and the number of documents that *would* have
		// been retired is recorded next to it: an operator seeing "3 candidates, 0
		// applied" knows the scan was refused rather than that nothing changed.
		candidates := 0
		for _, k := range prevKeys {
			if _, ok := seen[k]; !ok {
				candidates++
			}
		}
		snap.DeletionCandidates = candidates
		stats.SnapshotStatus = snap.Status
		if candidates > 0 {
			slog.Warn("connector scan did not prove completeness; deletion candidates withheld",
				"connector_id", c.ID, "status", snap.Status, "reason", snap.CompleteReason, "candidates", candidates)
		}
		return nil
	}
	if err := s.guardConnectorRemovals(ctx, c, prevKeys, seen); err != nil {
		return err
	}

	// Deletions are authoritative only after a complete scan (F5): a cancelled
	// run must never tombstone the unscanned tail.
	for _, k := range prevKeys {
		if _, ok := seen[k]; ok {
			continue
		}
		sourceKey := connectorSourceKey(c, k)
		tombstoned, terr := s.TombstoneIncrementalSource(ctx, c.TenantID, c.TargetDatasetID, sourceKey, "connector source deleted")
		if terr != nil {
			stats.addFailure(k + ": tombstone: " + terr.Error())
			continue
		}
		// The removal is an event like any other: whoever publishes must learn that
		// the source is gone, not infer it from a cursor that stopped mentioning it.
		// Same reuse rule as the upserts: a delete that never finished keeps its slot
		// and this run attaches to it (S43) instead of queueing a second one.
		// A delete that had nothing to tombstone (the key was never uploaded) names no
		// revision, and the Worker reads nil as "unassociated" rather than guessing.
		var ledgerRevision *int64
		if tombstoned != nil {
			revision := tombstoned.Revision
			ledgerRevision = &revision
		}
		event, eerr := s.connectorChangeEventForSource(ctx, c, scanID, sourceKey, model.ChangeOpDelete, cursors.getRevision(k), ledgerRevision, time.Now().UTC())
		if eerr != nil {
			stats.addFailure(k + ": event: " + eerr.Error())
			continue
		}
		pending = append(pending, event)
		cursors.remove(k)
		stats.Deleted++
	}

	if serr := s.commitScanPage(ctx, c, cursors, &pending); serr != nil {
		return serr
	}
	if snap != nil {
		snap.DeletionCandidates = stats.Deleted
		stats.SnapshotStatus = snap.Status
	}
	return nil
}

// guardConnectorRemovals counts what this completed scan is about to retire and
// hands the two numbers to the same rule the batch endpoint uses (`guardIncrementalMassRemoval`),
// with `approved` fixed at false: an automatic run has nobody to ask, so a removal
// that needs a second confirmation is refused instead of being guessed at.
//
// Only keys that are live in the ledger today count. A cursor entry that never
// produced a document (an oversize skip, a failed upload) retires nothing, and
// counting it would make the guard fire on the ordinary case of a flaky source.
func (s *Service) guardConnectorRemovals(ctx context.Context, c *model.Connector, prevKeys []string, seen map[string]struct{}) error {
	var pending []string
	for _, key := range prevKeys {
		if _, ok := seen[key]; ok {
			continue
		}
		pending = append(pending, connectorSourceKey(c, key))
	}
	if len(pending) == 0 {
		return nil
	}
	rows, err := s.Store.ListIncrementalLedger(ctx, c.TenantID, c.TargetDatasetID)
	if err != nil {
		return err
	}
	live := 0
	liveKeys := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		if row.State == model.IncrementalStateActive || row.State == model.IncrementalStateNeedsReview {
			live++
			liveKeys[row.SourceKey] = struct{}{}
		}
	}
	candidates := 0
	for _, sourceKey := range pending {
		if _, ok := liveKeys[sourceKey]; ok {
			candidates++
		}
	}
	if err := guardIncrementalMassRemoval(candidates, live, false); err != nil {
		return fmt.Errorf("connector removals refused, nothing was tombstoned: %w", err)
	}
	return nil
}

// commitScanPage commits one page's events together with the checkpoint delta
// they justify, then empties the pending list. A failed commit leaves both writes
// uncommitted, which is the point: the caller returns the error and the next run
// starts again from the cursor that is still on disk.
//
// The `commit` lock spans "take the delta" and "write it", and that span is the
// whole fix (doc/410 §4.5): two tables that each read the key set and then each
// wrote a whole key set would undo each other, no matter which lock guarded the
// read. Holding it across the write makes each commit see every key any table has
// already committed, and the batch carries only the keys this page moved.
func (s *Service) commitScanPage(ctx context.Context, c *model.Connector, cursors *connectorCursors, pending *[]repository.AppendChangeEventRequest) error {
	cursors.commit.Lock()
	defer cursors.commit.Unlock()
	base, set, dropped := cursors.takeDelta()
	if len(*pending) == 0 && len(set) == 0 && len(dropped) == 0 {
		// A page that changed nothing has nothing to write: the whole-map write this
		// replaces used to rewrite the same keys here, which was both wasted and one
		// more chance to overwrite somebody else's keys.
		return nil
	}
	result, cerr := s.Store.CommitScanBatch(ctx, repository.ScanBatch{
		TenantID:       c.TenantID,
		ConnectorID:    c.ID,
		CursorBaseJSON: base,
		CursorSet:      set,
		CursorRemove:   dropped,
		Events:         *pending,
	})
	if cerr != nil {
		// The delta goes back into the map: the keys are still this run's intent, and
		// dropping them would leave the next run re-reading rows it already handled.
		cursors.restoreDelta(set, dropped)
		return fmt.Errorf("connector checkpoint commit failed: %w", cerr)
	}
	cursors.adoptCommit(result.CursorJSON, result.MergedCursor)
	*pending = (*pending)[:0]
	return nil
}

// recordConnectorPipelineStage buckets one accepted revision by what the ledger
// says about it now. Parse outcomes are the ledger's business, not the run's, so a
// document that was accepted and then failed to parse is counted in the pipeline
// (that is what an operator asked for) without turning the scan itself red: the
// scan did hand the bytes over, and freshness already carries the failure.
func (s *Service) recordConnectorPipelineStage(ctx context.Context, c *model.Connector, sourceKey string, stats *connectorRunStats) {
	ledger, err := s.Store.GetIncrementalLedger(ctx, c.TenantID, c.TargetDatasetID, sourceKey)
	if err != nil || ledger == nil {
		stats.Pipeline.Uploaded++
		return
	}
	switch ledger.State {
	case model.IncrementalStateActive:
		stats.Pipeline.Verified++
	case model.IncrementalStateFailed:
		stats.Pipeline.Failed++
	default:
		stats.Pipeline.Uploaded++
	}
}

func mustCursorJSON(cursor map[string]string) string {
	b, err := json.Marshal(cursor)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func connectorSourceNamespace(c *model.Connector) string {
	return "connector:" + c.ID + ":"
}

func connectorSourceKey(c *model.Connector, providerKey string) string {
	// Namespace ledger source keys per connector so two connectors writing to
	// the same dataset never collide on the (tenant,dataset,source_key) triple.
	return connectorSourceNamespace(c) + providerKey
}

// connectorCredential decrypts and parses a connector's sealed credential
// into the provider credential map (doc/225 §9 F1: fail closed on decrypt
// errors — never fall back to plaintext reads of the source).
func (s *Service) connectorCredential(ctx context.Context, c *model.Connector) (map[string]string, error) {
	_ = ctx
	if c.CredentialCrypted == "" {
		return map[string]string{}, nil
	}
	plain, err := crypto.Decrypt(s.EncryptKey, c.CredentialCrypted)
	if err != nil {
		slog.Error("connector credential decrypt failed", "connector_id", c.ID, "error", err)
		obs.Get().IncConnectorCredentialFailure()
		notify.Emit(ctx, notify.Event{
			ID: id.New(), Type: "connector.credential_failed", Title: "连接器凭据解密失败",
			Severity: "error", TenantID: c.TenantID, Resource: "connector", ResourceID: c.ID,
			ObjectType: "connector", Action: "connector.credential_failed",
			Detail: "credential decrypt failed", Fields: map[string]string{"provider": c.Provider},
		})
		return nil, httperr.New(500, 40340, errConnectorCredentialFailed)
	}
	return parseConnectorCred(plain)
}

const connectorTraceIDMaxLen = 64

// connectorTraceIDFromContext returns the request-scoped trace ID, trimmed and
// bounded to the audit/run column width. Empty means the caller had no trace.
func connectorTraceIDFromContext(ctx context.Context) string {
	traceID := strings.TrimSpace(requestid.FromContext(ctx))
	if traceID == "" {
		return ""
	}
	return strutil.Truncate(traceID, connectorTraceIDMaxLen)
}

func newConnectorTraceID() string {
	return uuid.NewString()
}

// connectorSyncTraceID prefers the triggering request's trace for manual runs
// and mints a fresh one when a caller (test or internal trigger) has none.
func connectorSyncTraceID(ctx context.Context) string {
	if traceID := connectorTraceIDFromContext(ctx); traceID != "" {
		return traceID
	}
	return newConnectorTraceID()
}

func (s *Service) recordConnectorAudit(ctx context.Context, tenantID, actorID, action, objectID, result, detail string) {
	actorID = strings.TrimSpace(actorID)
	if actorID == "" {
		actorID = connectorActorSystem
	}
	if result == "" {
		result = "SUCCESS"
	}
	entry := &model.AuditLog{
		ID:         id.New(),
		TenantID:   tenantID,
		UserID:     actorID,
		Action:     action,
		Resource:   "connector",
		ResourceID: objectID,
		DetailJSON: truncateAuditDetail(detail),
		Scope:      "workspace",
		Result:     result,
		TraceID:    connectorTraceIDFromContext(ctx),
		At:         time.Now().UTC(),
	}
	if err := s.RecordAudit(ctx, entry); err != nil {
		slog.Warn("connector audit write failed", "action", action, "object_id", objectID, "error", err)
	}
}

func truncateAuditDetail(detail string) string {
	// Rune-safe: audit details may carry CJK content; a raw byte cut would
	// emit invalid UTF-8 that PostgreSQL rejects on write.
	return strutil.Truncate(detail, 1800)
}

// runConnectorSync executes one run row end-to-end: acquire the process-wide
// semaphore, enforce the per-run deadline, persist terminal fields, refresh
// connector status and emit metrics/notifications. It never leaks credential
// material into run details.
func (s *Service) runConnectorSync(ctx context.Context, c *model.Connector, trigger, triggeredBy string) (*model.ConnectorRun, error) {
	cfg, sem := s.connectorSettings()
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	started := time.Now().UTC()
	triggeredBy = strings.TrimSpace(triggeredBy)
	if triggeredBy == "" {
		triggeredBy = connectorActorSystem
	}
	traceID := connectorTraceIDFromContext(ctx)
	run := &model.ConnectorRun{
		ID: id.New(), ConnectorID: c.ID, TenantID: c.TenantID,
		Trigger: trigger, TriggeredBy: triggeredBy,
		Status: model.ConnectorRunStatusRunning, StartedAt: &started,
		TraceID: traceID,
	}
	if err := s.Store.CreateConnectorRun(ctx, run); err != nil {
		return nil, err
	}

	runCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.RunTimeoutSec)*time.Second)
	stats, serr := s.syncConnectorOnce(runCtx, c)
	cancel()

	finished := time.Now().UTC()
	runStatus := model.ConnectorRunStatusSucceeded
	connectorStatus := model.ConnectorStatusIdle
	switch {
	case errors.Is(serr, context.DeadlineExceeded):
		// doc/225 §6.2: the hard deadline ends the run as failed(timeout), not
		// as a user cancellation.
		runStatus = model.ConnectorRunStatusFailed
		connectorStatus = model.ConnectorStatusDegraded
	case errors.Is(serr, context.Canceled):
		runStatus = model.ConnectorRunStatusCancelled
		connectorStatus = model.ConnectorStatusDegraded
	case serr == nil && stats != nil && stats.Partial:
		// doc/410 §4.8: some tables are healthy and some are not. Degraded, because
		// one table is not publishing; not failed, because the rest are.
		runStatus = model.ConnectorRunStatusPartial
		connectorStatus = model.ConnectorStatusDegraded
	case serr != nil || stats.Failed > 0:
		runStatus = model.ConnectorRunStatusFailed
		connectorStatus = model.ConnectorStatusDegraded
	}
	if !c.Enabled {
		connectorStatus = model.ConnectorStatusDisabled
	}
	if stats == nil {
		stats = &connectorRunStats{}
	}
	errSummary := ""
	switch {
	case errors.Is(serr, context.DeadlineExceeded):
		errSummary = "timeout: " + serr.Error()
	case serr != nil:
		errSummary = serr.Error()
	case len(stats.Failures) > 0:
		errSummary = strings.Join(stats.Failures, "; ")
	}
	if len(errSummary) > 500 {
		errSummary = strutil.Truncate(errSummary, 500)
	}
	detailJSON := connectorRunDetail(stats)

	outcome := repository.ConnectorRunOutcome{
		Status: runStatus, StartedAt: &started, FinishedAt: &finished,
		Added: stats.Added, Changed: stats.Changed, Deleted: stats.Deleted,
		Skipped: stats.Skipped, Failed: stats.Failed,
		DurationMS: finished.Sub(started).Milliseconds(), ErrorSummary: errSummary,
		DetailJSON: detailJSON, TraceID: traceID,
	}
	// The parent context may already be canceled (user stopped the run). Terminal
	// bookkeeping must still land, otherwise the run stays "running" forever and
	// blocks the next manual trigger with 409/40336.
	persistCtx, persistCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer persistCancel()
	if _, rerr := s.Store.SetConnectorRunResult(persistCtx, run.ID, outcome); rerr != nil {
		slog.Warn("connector run result persist failed", "run_id", run.ID, "error", rerr)
	}
	// Status/last-run bookkeeping happens in the same durable step as the
	// cursor commit, so a failed run still flips the connector to degraded.
	if _, cerr := s.Store.SetConnectorRunState(persistCtx, c.TenantID, c.ID, &finished, runStatus, connectorStatus); cerr != nil {
		slog.Warn("connector status persist failed", "connector_id", c.ID, "error", cerr)
	}
	// Every run — manual and scheduled alike — ends in one audit row naming the
	// actor that triggered it and its terminal status. The scheduled path was
	// previously silent, so an operator could not tell who/when a scheduled sync
	// ran from the audit trail alone.
	auditResult := "SUCCESS"
	switch runStatus {
	case model.ConnectorRunStatusFailed:
		auditResult = "FAILURE"
	case model.ConnectorRunStatusPartial:
		auditResult = "PARTIAL"
	case model.ConnectorRunStatusCancelled:
		auditResult = "CANCELLED"
	}
	auditDetail, _ := json.Marshal(map[string]string{
		"trigger": trigger, "run_id": run.ID, "status": runStatus,
	})
	s.recordConnectorAudit(persistCtx, c.TenantID, triggeredBy, "connector.sync", c.ID, auditResult, string(auditDetail))
	s.observeConnectorRun(c.Provider, trigger, runStatus, finished.Sub(started), stats)
	s.notifyConnectorRun(ctx, c, runStatus, errSummary, stats)
	return run, serr
}

func (s *Service) observeConnectorRun(provider, trigger, status string, dur time.Duration, stats *connectorRunStats) {
	o := obs.Get()
	o.RecordConnectorRun(provider, trigger, status, dur.Seconds())
	o.AddConnectorSyncItems("added", int64(stats.Added))
	o.AddConnectorSyncItems("changed", int64(stats.Changed))
	o.AddConnectorSyncItems("deleted", int64(stats.Deleted))
	o.AddConnectorSyncItems("skipped", int64(stats.Skipped))
	o.AddConnectorSyncItems("failed", int64(stats.Failed))
	o.RecordConnectorScan(provider, int64(stats.Scan.Pages), int64(stats.Scan.Rows), float64(stats.Scan.QueryMillis)/1000)
}

func (s *Service) notifyConnectorRun(ctx context.Context, c *model.Connector, runStatus, errSummary string, stats *connectorRunStats) {
	eventType := "connector.sync_succeeded"
	severity := "info"
	title := "连接器同步成功"
	switch runStatus {
	case model.ConnectorRunStatusPartial:
		// A partial run is a warning, not an error: the operator has something to
		// look at (one table's grant, one table's shape) but nothing is down.
		eventType = "connector.sync_partial"
		severity = "warning"
		title = "连接器部分表同步失败"
	case model.ConnectorRunStatusSucceeded:
	default:
		eventType = "connector.sync_failed"
		severity = "error"
		title = "连接器同步失败"
	}
	notify.Emit(ctx, notify.Event{
		ID: id.New(), Type: eventType, Title: title, Severity: severity,
		TenantID: c.TenantID, Resource: "connector", ResourceID: c.ID,
		ObjectType: "connector", Action: eventType,
		Detail: errSummary,
		Fields: map[string]string{
			"provider": c.Provider,
			"status":   runStatus,
			"added":    fmt.Sprintf("%d", stats.Added),
			"changed":  fmt.Sprintf("%d", stats.Changed),
			"deleted":  fmt.Sprintf("%d", stats.Deleted),
			"failed":   fmt.Sprintf("%d", stats.Failed),
		},
	})
}

// connectorSyncJobPayload is the durable rgx_job payload for connector_sync.
// trace_id is optional for jobs enqueued before trace propagation existed.
type connectorSyncJobPayload struct {
	ConnectorID string `json:"connector_id"`
	Trigger     string `json:"trigger"`
	UserID      string `json:"user_id"`
	TraceID     string `json:"trace_id,omitempty"`
}

// connectorSyncWorker is the JobKindConnectorSync consumer.
type connectorSyncWorker struct {
	svc *Service
}

// Kind implements Worker.
func (w *connectorSyncWorker) Kind() string { return model.JobKindConnectorSync }

// Run implements Worker: one bounded sync then self-schedules the next run.
func (w *connectorSyncWorker) Run(ctx context.Context, job *model.Job) error {
	var p connectorSyncJobPayload
	if err := json.Unmarshal([]byte(job.Payload), &p); err != nil {
		return fmt.Errorf("connector_sync payload is invalid: %w", err)
	}
	if p.ConnectorID == "" {
		return fmt.Errorf("connector_sync payload missing connector_id")
	}
	traceID := strings.TrimSpace(p.TraceID)
	if traceID == "" {
		traceID = newConnectorTraceID()
	}
	ctx = requestid.NewContext(ctx, strutil.Truncate(traceID, connectorTraceIDMaxLen))
	c, err := w.svc.Store.GetConnector(ctx, job.TenantID, p.ConnectorID)
	if err != nil {
		return err
	}
	if !connectorSchedulingEnabled(c) {
		return nil
	}
	trigger := p.Trigger
	if trigger == "" {
		trigger = model.ConnectorRunTriggerScheduled
	}
	_, serr := w.svc.runConnectorSync(ctx, c, trigger, p.UserID)
	retryable := connectorSyncRetryable(serr)
	if retryable && !connectorFinalAttempt(job) {
		// doc/225 §6.1: let the durable Job framework retry with its
		// exponential backoff. Do not arm the next periodic run yet, otherwise
		// the retry and the next schedule could overlap for the same connector.
		return serr
	}
	// Success, a permanent error, or the last retry: always keep the recurring
	// schedule alive so a failed run does not silently stop future syncs.
	if _, rerr := w.svc.ScheduleConnectorNext(ctx, c.TenantID, c.ID, job.ID); rerr != nil {
		slog.Warn("connector reschedule failed", "connector_id", c.ID, "error", rerr)
	}
	if retryable {
		return serr
	}
	return nil
}

// connectorSyncRetryable distinguishes transient whole-run failures (scan,
// cursor persistence, connectivity) from deterministic configuration errors.
// Context cancellation/timeout and invalid spec/credential failures are not
// retried: the next scheduled run or an operator action is the right recovery.
func connectorSyncRetryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var he *httperr.Error
	if errors.As(err, &he) && (he.Code == 40333 || he.Code == 40340) {
		return false
	}
	return true
}

// connectorFinalAttempt reports whether the currently claimed attempt is the
// last one allowed by the Job framework.
func connectorFinalAttempt(job *model.Job) bool {
	if job == nil {
		return true
	}
	maxRetry := job.MaxRetry
	if maxRetry <= 0 {
		maxRetry = 3
	}
	return job.Attempts+1 >= maxRetry
}

// connectorRetentionWorker is the JobKindConnectorRetention consumer (doc/225
// §6.2 F4): it prunes expired run history only and re-arms the daily cycle.
type connectorRetentionWorker struct {
	svc *Service
}

// Kind implements Worker.
func (w *connectorRetentionWorker) Kind() string { return model.JobKindConnectorRetention }

// Run implements Worker.
func (w *connectorRetentionWorker) Run(ctx context.Context, job *model.Job) error {
	cfg, _ := w.svc.connectorSettings()
	cutoff := time.Now().UTC().AddDate(0, 0, -cfg.RetentionDays)
	counts, err := w.svc.Store.DeleteExpiredConnectorRuns(ctx, cutoff)
	if err != nil {
		return err
	}
	var total int64
	for provider, rows := range counts {
		if rows <= 0 {
			continue
		}
		obs.Get().AddConnectorRunsPruned(provider, rows)
		total += rows
	}
	slog.Info("connector run retention purge", "deleted", total, "by_provider", counts, "cutoff", cutoff.Format(time.RFC3339))
	if _, rerr := w.svc.ScheduleConnectorRetention(ctx, job.ID); rerr != nil {
		return rerr
	}
	return nil
}

// SealConnectorApprovalPayload replaces a plaintext credential map with an
// AES-256-GCM sealed envelope before the payload is persisted in the approval
// table (doc/225 §9: credentials never land in plaintext).
func (s *Service) SealConnectorApprovalPayload(payload map[string]any) (map[string]any, error) {
	raw, ok := payload["credential"].(map[string]any)
	if !ok || len(raw) == 0 {
		return payload, nil
	}
	cred := map[string]string{}
	for k, v := range raw {
		if str, ok := v.(string); ok {
			cred[k] = str
		}
	}
	if len(cred) == 0 {
		return payload, nil
	}
	plain, err := json.Marshal(cred)
	if err != nil {
		return nil, err
	}
	sealed, err := crypto.Encrypt(s.EncryptKey, string(plain))
	if err != nil {
		return nil, httperr.Internal("failed to encrypt connector credential")
	}
	out := make(map[string]any, len(payload))
	for k, v := range payload {
		out[k] = v
	}
	delete(out, "credential")
	out["credential_sealed"] = sealed
	return out, nil
}

func (s *Service) openConnectorApprovalCredential(payload map[string]any) (map[string]any, error) {
	sealed, ok := payload["credential_sealed"].(string)
	if !ok || sealed == "" {
		return payload, nil
	}
	plain, err := crypto.Decrypt(s.EncryptKey, sealed)
	if err != nil {
		return nil, httperr.Internal("failed to decrypt connector approval credential")
	}
	var cred map[string]string
	if err := json.Unmarshal([]byte(plain), &cred); err != nil {
		return nil, httperr.Internal("invalid connector approval credential")
	}
	out := make(map[string]any, len(payload)+1)
	for k, v := range payload {
		out[k] = v
	}
	delete(out, "credential_sealed")
	anyCred := make(map[string]any, len(cred))
	for k, v := range cred {
		anyCred[k] = v
	}
	out["credential"] = anyCred
	return out, nil
}

// executeConnectorApproval performs the connector governance action decided by
// an approved approval row (doc/225 §7.1): approval authorizes the run without
// re-prompting.
func (s *Service) executeConnectorApproval(ctx context.Context, approval *model.Approval) (map[string]any, error) {
	payload, err := approvalPayload(approval)
	if err != nil {
		return nil, err
	}
	payload, err = s.openConnectorApprovalCredential(payload)
	if err != nil {
		return nil, err
	}
	switch approval.Action {
	case model.ApprovalActionCreate:
		in, ierr := connectorCreateInputFromPayload(payload)
		if ierr != nil {
			return nil, ierr
		}
		in.CreatedBy = approval.RequesterID
		c, cerr := s.CreateConnector(ctx, approval.TenantID, in)
		if cerr != nil {
			return nil, cerr
		}
		s.recordConnectorAudit(ctx, approval.TenantID, approval.RequesterID, "connector.create.approved", c.ID, "SUCCESS", "via approval "+approval.ID)
		return map[string]any{"connector_id": c.ID}, nil
	case model.ApprovalActionUpdate:
		in, ierr := connectorUpdateInputFromPayload(payload)
		if ierr != nil {
			return nil, ierr
		}
		in.ActorID = approval.RequesterID
		c, cerr := s.UpdateConnector(ctx, false, []string{approval.TenantID}, approval.ObjectID, in)
		if cerr != nil {
			return nil, cerr
		}
		s.recordConnectorAudit(ctx, approval.TenantID, approval.RequesterID, "connector.update.approved", c.ID, "SUCCESS", "via approval "+approval.ID)
		return map[string]any{"connector_id": c.ID}, nil
	case model.ApprovalActionDelete:
		if derr := s.DeleteConnector(ctx, false, []string{approval.TenantID}, approval.ObjectID,
			DeleteConnectorOptions{WithdrawDocuments: connectorWithdrawFromPayload(payload), ActorID: approval.RequesterID}); derr != nil {
			return nil, derr
		}
		s.recordConnectorAudit(ctx, approval.TenantID, approval.RequesterID, "connector.delete.approved", approval.ObjectID, "SUCCESS", "via approval "+approval.ID)
		return map[string]any{"connector_id": approval.ObjectID}, nil
	case model.ApprovalActionRotateCredential:
		in, ierr := connectorUpdateInputFromPayload(payload)
		if ierr != nil {
			return nil, ierr
		}
		in.ActorID = approval.RequesterID
		c, cerr := s.UpdateConnector(ctx, false, []string{approval.TenantID}, approval.ObjectID, in)
		if cerr != nil {
			return nil, cerr
		}
		s.recordConnectorAudit(ctx, approval.TenantID, approval.RequesterID, "connector.credential_rotate.approved", c.ID, "SUCCESS", "via approval "+approval.ID)
		return map[string]any{"connector_id": c.ID}, nil
	default:
		return nil, httperr.BadRequest(40060, "unsupported connector approval action")
	}
}

// validateConnectorApproval checks approval payload integrity before queueing.
func validateConnectorApproval(_ context.Context, svc *Service, approval *model.Approval) error {
	payload, err := approvalPayload(approval)
	if err != nil {
		return err
	}
	if approval.Action == model.ApprovalActionDelete {
		// Delete approvals carry no provider payload; the executor resolves the
		// object by approval.ObjectID.
		if strings.TrimSpace(approval.ObjectID) == "" {
			return httperr.BadRequest(40089, "connector id is required")
		}
		return nil
	}
	provider, _ := payload["provider"].(string)
	provider = strings.TrimSpace(provider)
	if approval.Action == model.ApprovalActionCreate {
		name, _ := payload["name"].(string)
		if strings.TrimSpace(name) == "" {
			return httperr.BadRequest(40089, "connector name is required")
		}
		if provider == "" {
			return httperr.BadRequest(40089, "connector provider is required")
		}
	}
	// Update / rotate approvals may be credential-only and omit the provider;
	// only reject an explicitly unsupported one.
	if provider != "" && svc.connectorProviders().New(provider) == nil {
		return httperr.BadRequest(40333, errConnectorProviderUnsup)
	}
	return nil
}

func connectorPayloadString(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return strings.TrimSpace(v)
}

// connectorWithdrawFromPayload reads the delete dialog's "also withdraw its documents"
// answer back out of a stored approval: the question was asked when the approval was
// filed, so the decision has to travel with it and not be re-guessed at execution time.
func connectorWithdrawFromPayload(m map[string]any) bool {
	v, _ := m["withdraw_documents"].(bool)
	return v
}

func connectorCreateInputFromPayload(payload map[string]any) (ConnectorCreateInput, error) {
	out := ConnectorCreateInput{
		Name:                connectorPayloadString(payload, "name"),
		Provider:            connectorPayloadString(payload, "provider"),
		AdapterKind:         connectorPayloadString(payload, "adapter_kind"),
		ExternalConnectorID: connectorPayloadString(payload, "external_connector_id"),
		TargetDatasetID:     connectorPayloadString(payload, "target_dataset_id"),
	}
	spec, _ := payload["spec"].(map[string]any)
	if spec != nil {
		out.SpecJSON = mustSpecJSON(spec)
	}
	cred, _ := payload["credential"].(map[string]any)
	if cred != nil {
		m := map[string]string{}
		for k, v := range cred {
			if s, ok := v.(string); ok {
				m[k] = s
			}
		}
		b, _ := json.Marshal(m)
		out.CredentialJSON = string(b)
	}
	if sch, ok := payload["schedule"].(string); ok {
		out.ScheduleKind = sch
	}
	if v, ok := payload["schedule_value"].(float64); ok {
		out.ScheduleValue = int(v)
	}
	if v, ok := payload["schedule_tz_offset_min"].(float64); ok {
		out.ScheduleTZOffsetMin = int(v)
	}
	if v, ok := payload["sensitive"].(bool); ok {
		out.Sensitive = v
	}
	if v, ok := payload["enabled"].(bool); ok {
		out.Enabled = &v
	}
	return out, nil
}

func connectorUpdateInputFromPayload(payload map[string]any) (ConnectorUpdateInput, error) {
	out := ConnectorUpdateInput{
		Name:                connectorPayloadString(payload, "name"),
		Provider:            connectorPayloadString(payload, "provider"),
		AdapterKind:         connectorPayloadString(payload, "adapter_kind"),
		ExternalConnectorID: connectorPayloadString(payload, "external_connector_id"),
		TargetDatasetID:     connectorPayloadString(payload, "target_dataset_id"),
	}
	spec, _ := payload["spec"].(map[string]any)
	if spec != nil {
		out.SpecJSON = mustSpecJSON(spec)
	}
	cred, _ := payload["credential"].(map[string]any)
	if cred != nil {
		m := map[string]string{}
		for k, v := range cred {
			if s, ok := v.(string); ok {
				m[k] = s
			}
		}
		b, _ := json.Marshal(m)
		out.CredentialJSON = string(b)
	}
	if sch, ok := payload["schedule"].(string); ok {
		out.ScheduleKind = sch
	}
	if v, ok := payload["schedule_value"].(float64); ok {
		out.ScheduleValue = int(v)
	}
	if v, ok := payload["schedule_tz_offset_min"].(float64); ok {
		out.ScheduleTZOffsetMin = int(v)
		out.ScheduleTZOffsetSet = true
	}
	if v, ok := payload["sensitive"].(bool); ok {
		out.Sensitive = &v
	}
	if v, ok := payload["enabled"].(bool); ok {
		out.Enabled = &v
	}
	return out, nil
}

// connectorScanEvidence is what one run learned about its own coverage, kept in
// memory for the length of the run and written to the snapshot exactly once
// (doc/306 §8.6). It is a value the runtime owns, not the provider: a provider that
// could declare its own evidence would be grading its own scan.
type connectorScanEvidence struct {
	pages  int
	seen   map[string]struct{}
	keys   map[string]struct{}
	tokens map[string]struct{}
	eof    bool
	reason string
}

func (e *connectorScanEvidence) abort(reason string) {
	if e.reason == "" {
		e.reason = reason
	}
}

func (e *connectorScanEvidence) aborted() bool { return e.reason != "" }

// openConnectorSnapshot records the promise a run is about to make. It never fails
// the run: an evidence row that could not be written is a reason to withhold
// deletions (the caller checks `snap != nil`), not a reason to stop publishing
// content that is otherwise sound.
func (s *Service) openConnectorSnapshot(ctx context.Context, c *model.Connector, spec map[string]any, cursorKeys int) *model.SourceSnapshot {
	scope := connectorSnapshotScope(c, spec)
	snap := &model.SourceSnapshot{
		ID:                id.New(),
		TenantID:          c.TenantID,
		BindingID:         c.ID,
		DatasetID:         c.TargetDatasetID,
		ObjectName:        scope.Object,
		Mode:              connectorpkg.SnapshotModeFor(cursorKeys),
		Status:            model.SnapshotStatusRunning,
		StartedAt:         time.Now().UTC(),
		ScopeHash:         connectorpkg.ScopeHash(scope),
		SnapshotIsolation: "read_only_transaction",
	}
	if raw, err := json.Marshal(scope); err == nil {
		snap.ExpectedScopeJSON = string(raw)
	}
	if err := s.Store.CreateSourceSnapshot(ctx, snap); err != nil {
		slog.Warn("connector snapshot open failed; deletions will be withheld", "connector_id", c.ID, "error", err)
		return nil
	}
	return snap
}

// finishConnectorSnapshot decides what the run proved and writes it down once.
func (s *Service) finishConnectorSnapshot(ctx context.Context, c *model.Connector, snap *model.SourceSnapshot, p connectorpkg.Provider, ev *connectorScanEvidence) {
	now := time.Now().UTC()
	snap.FinishedAt = &now
	snap.PagesScanned = ev.pages
	snap.EOF = ev.eof
	// `rows_scanned` and `distinct_pk_count` count the *published set*, not every row
	// the provider read: a withheld (soft-deleted) row has no document to compare, and
	// counting it here would make the two numbers disagree on every table that uses a
	// delete flag. What the provider actually read is in the run's `scan` block.
	snap.RowsScanned = int64(len(ev.seen))
	snap.DistinctPKCount = int64(len(ev.seen))

	switch {
	case ev.aborted():
		snap.Status = model.SnapshotStatusAborted
		snap.CompleteReason = ev.reason
	case !ev.eof:
		// The scan stopped without reaching the end of the source: a cancelled run, a
		// deadline, a page that never came. Nothing after the last page is known, so
		// nothing may be retired.
		snap.Status = model.SnapshotStatusAborted
		snap.CompleteReason = model.SnapshotAbortNotAtEOF
	default:
		tuples := connectorpkg.ScannedPrimaryKeysOf(p)
		distinct := uniqueScanKeys(tuples)
		switch {
		case len(tuples) == 0:
			// A source with no stable identity (a REST feed keyed by nothing, a
			// directory of files) cannot prove *which* rows existed — only that it
			// walked to the end and repeated nothing. That is the guarantee this
			// project already relies on for those providers, and it is written down
			// rather than dressed up as a key-set proof.
			snap.Status = model.SnapshotStatusComplete
			snap.CompleteReason = model.SnapshotCompletePagesOnly
		case len(distinct) != len(tuples):
			snap.Status = model.SnapshotStatusAborted
			snap.CompleteReason = model.SnapshotAbortDuplicateKey
		case int64(len(distinct)) != snap.DistinctPKCount:
			// The provider says it published N rows but can only name M primary keys,
			// or named a key twice. Either the key derivation is wrong or a page was
			// repeated; both make the set a claim the run cannot stand behind.
			snap.Status = model.SnapshotStatusAborted
			snap.CompleteReason = model.SnapshotAbortKeyCount
		default:
			snap.Status = model.SnapshotStatusComplete
			snap.CompleteReason = model.SnapshotCompleteKeySet
			snap.PrimaryKeySetHash = connectorpkg.PrimaryKeySetHash(snap.ScopeHash, tuples)
		}
	}
	snap.PageCount = ev.pages
	// One implicit shard, recorded rather than assumed: the keyset scan of a single
	// table is a single shard today, and writing it down is what lets a later
	// multi-shard provider be checked against the same structure instead of being
	// believed. A shard's coverage is `eof`, not its page count — a page count the
	// run chose cannot be the yardstick for the pages it read.
	shards := []map[string]any{{
		"id":             "all",
		"predicate":      "scope",
		"expected_pages": snap.PageCount,
		"actual_pages":   ev.pages,
		"eof":            ev.eof,
		"row_count":      snap.RowsScanned,
		"pk_hash":        snap.PrimaryKeySetHash,
	}}
	if raw, err := json.Marshal(shards); err == nil {
		snap.ShardsJSON = string(raw)
	}
	if cursor, err := json.Marshal(cursorKeysOnly(ev.seen)); err == nil {
		snap.CursorJSON = string(cursor)
	}
	if _, err := s.Store.FinishSourceSnapshot(ctx, snap); err != nil {
		slog.Warn("connector snapshot finish failed", "connector_id", c.ID, "snapshot_id", snap.ID, "status", snap.Status, "error", err)
	}
}

// connectorSnapshotScope derives the promise from the binding's spec. It reads only
// the keys that define *what* is covered — never a page size, a timeout or a
// checkpoint — because those change on every run and a promise that changes every
// run proves nothing.
func connectorSnapshotScope(c *model.Connector, spec map[string]any) connectorpkg.SnapshotScope {
	scope := connectorpkg.SnapshotScope{Provider: c.Provider, Target: c.TargetDatasetID}
	if object, ok := spec["table"].(string); ok && object != "" {
		scope.Object = object
	} else {
		scope.Object = "source"
	}
	scope.Filters = map[string]string{}
	for _, key := range []string{"where", "url", "items_path", "path", "prefix"} {
		if v, ok := spec[key].(string); ok && v != "" {
			scope.Filters[key] = v
		}
	}
	if len(scope.Filters) == 0 {
		scope.Filters = nil
	}
	return scope
}

func uniqueScanKeys(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

// cursorKeysOnly renders the keys the run walked, which is what a later "why was
// this document retired" question needs: the snapshot then shows both what the run
// promised to cover and the keys it actually reached.
func cursorKeysOnly(seen map[string]struct{}) []string {
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// SourceMappingInput is the control-plane payload for one object mapping
// (doc/306 §11.3). It carries no `schema_fingerprint` and no version: the
// fingerprint is read from the binding's own drift state, and versions are the
// store's business — a client that could set `mapping_version` would be able to
// force a re-publish of the whole dataset with a single field.
type SourceMappingInput struct {
	ObjectName       string   `json:"object_name"`
	PrimaryKey       []string `json:"primary_key"`
	WatermarkColumn  string   `json:"watermark_column"`
	TieBreaker       string   `json:"tie_breaker"`
	LookbackSeconds  int      `json:"lookback_seconds"`
	SoftDeleteColumn string   `json:"soft_delete_column"`
	ContentColumns   []string `json:"content_columns"`
	FilterJSON       string   `json:"filter_json"`
	KnowledgeModel   string   `json:"knowledge_model"`
	ModelConfigJSON  string   `json:"model_config_json"`
}

// ListConnectorMappings returns the mappings of one binding, newest numbering
// included: a client that cannot see `mapping_version` cannot tell a saved edit
// from a rejected one.
func (s *Service) ListConnectorMappings(ctx context.Context, scopeAll bool, tenantIDs []string, id string, actorIDs ...string) ([]model.SourceMapping, error) {
	c, err := s.GetConnectorForScope(ctx, scopeAll, tenantIDs, id, actorIDs...)
	if err != nil {
		return nil, err
	}
	return s.Store.ListSourceMappings(ctx, c.TenantID, c.ID)
}

// SaveConnectorMapping writes one object mapping.
//
// The refusals are the point of the endpoint: `knowledge_model` is a closed set of
// one, because a stored model no renderer understands would look configured and
// render as `row` anyway (doc/306 §11.3). `object_name` must be a table the binding
// actually points at — a mapping for another object is a table nobody scans, and
// accepting it would let an operator believe a table is mapped when it is not.
func (s *Service) SaveConnectorMapping(ctx context.Context, scopeAll bool, tenantIDs []string, id string, in SourceMappingInput) (*model.SourceMapping, bool, error) {
	c, err := s.GetConnectorForScope(ctx, scopeAll, tenantIDs, id)
	if err != nil {
		return nil, false, err
	}
	object := strings.TrimSpace(in.ObjectName)
	if object == "" {
		return nil, false, httperr.BadRequest(40328, "mapping object_name is required")
	}
	modelKind := strings.TrimSpace(in.KnowledgeModel)
	if modelKind == "" {
		modelKind = model.SourceKnowledgeModelRow
	}
	if modelKind != model.SourceKnowledgeModelRow {
		return nil, false, httperr.BadRequest(40328, "knowledge_model "+modelKind+" is not open in this release; only `row` is accepted")
	}
	spec, serr := parseConnectorSpec(c.SpecJSON)
	if serr != nil {
		return nil, false, httperr.BadRequest(40333, errConnectorSpecInvalid+": "+serr.Error())
	}
	if table, _ := spec["table"].(string); table != "" && table != object {
		return nil, false, httperr.BadRequest(40328, "mapping object_name "+object+" does not match the binding's table "+table)
	}
	if in.LookbackSeconds < 0 || in.LookbackSeconds > 86400 {
		return nil, false, httperr.BadRequest(40328, "lookback_seconds must be between 0 and 86400")
	}
	primaryKey := make([]string, 0, len(in.PrimaryKey))
	for _, pk := range in.PrimaryKey {
		if pk = strings.TrimSpace(pk); pk != "" {
			primaryKey = append(primaryKey, pk)
		}
	}
	fields := map[string]any{
		"primary_key":     primaryKey,
		"content_columns": in.ContentColumns,
	}
	fieldsJSON, _ := json.Marshal(fields)
	filterJSON := strings.TrimSpace(in.FilterJSON)
	if filterJSON != "" && !json.Valid([]byte(filterJSON)) {
		return nil, false, httperr.BadRequest(40328, "filter_json is not valid JSON")
	}
	mapping := &model.SourceMapping{
		TenantID:                c.TenantID,
		BindingID:               c.ID,
		ObjectName:              object,
		PrimaryKeyJSON:          string(fieldsJSON),
		WatermarkColumn:         strings.TrimSpace(in.WatermarkColumn),
		TieBreaker:              strings.TrimSpace(in.TieBreaker),
		LookbackSeconds:         in.LookbackSeconds,
		SoftDeleteColumn:        strings.TrimSpace(in.SoftDeleteColumn),
		FieldsJSON:              string(fieldsJSON),
		FilterJSON:              filterJSON,
		KnowledgeModel:          modelKind,
		ModelConfigJSON:         strings.TrimSpace(in.ModelConfigJSON),
		RendererVersion:         model.SourceRendererVersion,
		CanonicalizationVersion: model.SourceCanonicalizationVersion,
		SchemaFingerprint:       c.SchemaFingerprint,
		// `stable_identity` is a statement about the source, not a preference: it is
		// true only when a primary key was declared, because a mapping over a table
		// with no key can describe content but cannot promise a stable identity
		// (doc/306 §6.2.1 rule 12).
		StableIdentity: len(primaryKey) > 0,
	}
	created, bumped, err := s.Store.SaveSourceMapping(ctx, mapping)
	if err != nil {
		return nil, false, err
	}
	return mapping, created || bumped, nil
}

// connectorMappingTags returns the per-object revision tags of a binding. It is
// read once per run: a mapping edit during a scan applies to the next scan, not
// halfway through this one, because a revision that changes between pages would
// make the same table produce two identities in one pass.
func (s *Service) connectorMappingTags(ctx context.Context, c *model.Connector) map[string]string {
	rows, err := s.Store.ListSourceMappings(ctx, c.TenantID, c.ID)
	if err != nil {
		slog.Warn("connector mappings unavailable; revisions will not carry a mapping tag",
			"connector_id", c.ID, "error", err)
		return nil
	}
	if len(rows) == 0 {
		return nil
	}
	out := make(map[string]string, len(rows))
	for i := range rows {
		out[rows[i].ObjectName] = rows[i].RevisionTag()
	}
	return out
}

// mappingRevision folds a mapping tag into a source revision.
//
// Both halves have to survive: the source revision says "these bytes", the tag says
// "rendered by this version". The result must also fit the 128-character columns
// that store revisions (ledger, change event), so an over-long combination is
// hashed rather than truncated — truncation would make two different revisions
// share a prefix.
func mappingRevision(revision, tag string) string {
	if tag == "" {
		return revision
	}
	combined := revision + "|" + tag
	if len(combined) <= connectorMaxRevisionBytes {
		return combined
	}
	sum := sha256.Sum256([]byte(combined))
	return "rev:" + hex.EncodeToString(sum[:])[:32]
}

// connectorMaxRevisionBytes is the width every revision column declares
// (`rgx_incremental_ledger` source revisions and change-event fingerprints are
// 128). Keeping the fold under it is what stops a mapping edit from turning into a
// SQLSTATE 22001 on the first row of the next scan.
const connectorMaxRevisionBytes = 128
