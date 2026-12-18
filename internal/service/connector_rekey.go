package service

import (
	"context"
	"fmt"
	"log/slog"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// Re-keying a connector's documents (doc/410 §4.3) in one place.
//
// A v2 binding names its documents `<table>__<pk>.md` under a key that carries the
// table (`postgresql:erp:public.orders:orders__id=7.md`); a v1 binding named them
// `<pk>.md` under a key that carried none. The two sets are different documents as far
// as the engine is concerned, so moving a binding from the first shape to the second
// retires one set and publishes another. That is one-way, and it is why the move needs
// a preview and an explicit confirmation instead of happening on upgrade (doc/410 §11.2).
//
// Two questions live here, and they are deliberately different:
//
//   - Does a *run* of this binding need an approval first? Only when its spec is v2 (it
//     already declares table-scoped keys) and documents still live under keys no current
//     table prefix covers. A v1 binding answers no: its documents are its own identity,
//     and gating every single-table run would be the breaking change §11.2 splits the
//     release in two to avoid.
//   - What would an identity upgrade *do*? For a v1 binding that is the same count under
//     the identity its normalized spec would have — the preview an operator reads before
//     deliberately moving a working binding.
//
// The trigger is a fact about the ledger, never a flag: documents still live under keys
// that the table-scoped identity does not cover. That answer is the same whether the
// spec changed under an operator (a migration) or by one (the v2 wizard), so there is no
// state to keep in sync and no backfill to guess (§4.3).

// ConnectorRekeySample is one document's identity before and after. Two keys, no
// content: the operator is confirming a rename, and showing what the documents say
// would suggest they are choosing which of them to keep.
type ConnectorRekeySample struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// ConnectorRekeyPreview answers "what would re-keying this binding do", whether or
// not an approval has already been recorded.
type ConnectorRekeyPreview struct {
	// NeedsRekey is true while documents still live under the old identity. It stays
	// true after confirmation and until the approved run has retired them: the
	// approval is permission, not an accomplishment.
	NeedsRekey bool `json:"needs_rekey"`
	// ApprovedAt is when an operator said yes (nil: nobody has been asked yet).
	ApprovedAt *time.Time `json:"approved_at,omitempty"`
	// Required is whether the *current* spec needs that approval before it may run.
	// It is false for a v1 binding even when NeedsRekey is true: a v1 run keeps its own
	// identity, and the numbers are the offer to upgrade, not a block.
	Required bool `json:"required"`
	// FromPrefix is the identity documents are under today
	// (`postgresql:rgx_src:`), ToPrefix where they are going for a single-table
	// binding. A multi-table binding has one prefix per table and leaves ToPrefix
	// empty rather than inventing a summary that no key ever equals.
	FromPrefix string   `json:"from_prefix"`
	ToPrefix   string   `json:"to_prefix,omitempty"`
	Tables     []string `json:"tables"`
	// WillTombstone is the number of documents this re-key would retire, and
	// WillPublish how many of them reappear under the new keys. Both are one per
	// live old key: a document that moved identity is retired once and published
	// once. WillPublish is therefore an upper bound on a source that lost rows
	// since its last run — a row that no longer exists is retired and not republished.
	WillTombstone int `json:"will_tombstone"`
	WillPublish   int `json:"will_publish"`
	// Attributed says whether the numbers are per-table. It is false for a
	// multi-table binding, whose old keys name no table and so cannot be split.
	Attributed bool `json:"attributed"`
	// EstimatedUnsearchableSeconds is how long the retirement window can last,
	// measured from the binding's own last successful run: between the old documents
	// going dark and the new ones being searchable the dataset answers from neither.
	// Zero means "no completed run to measure" (never "instantaneous").
	EstimatedUnsearchableSeconds int                    `json:"estimated_unsearchable_seconds"`
	Sample                       []ConnectorRekeySample `json:"sample,omitempty"`
}

// connectorRekeyPlan is the work a preview counts and an approved run performs.
type connectorRekeyPlan struct {
	FromPrefix string
	ToPrefix   string
	Tables     []string
	// Keys are provider keys (no `connector:<id>:` namespace), one per live old
	// document, newest revision only.
	Keys       []string
	Attributed bool
	// Orphans counts the keys that name a table this binding no longer scans: they are
	// retired without being republished, so they are not part of WillPublish.
	Orphans int
	// Normalize marks a plan built for a v1 spec: it describes the identity an upgrade
	// *would* give the binding, not the one it has. Nothing is gated and nothing is
	// retired on such a plan — a v1 binding's documents are already its own identity,
	// and retiring them before the spec says where they go would empty a dataset. Only
	// after the confirmation has written the v2 spec does a run act on it.
	Normalize bool
}

// ConnectorRekeyPreviewFor reports what a re-key of this binding involves.
func (s *Service) ConnectorRekeyPreviewFor(ctx context.Context, scopeAll bool, tenantIDs []string, id string) (*ConnectorRekeyPreview, error) {
	c, spec, cs, err := s.connectorRekeySubject(ctx, scopeAll, tenantIDs, id)
	if err != nil {
		return nil, err
	}
	preview := &ConnectorRekeyPreview{
		ApprovedAt: c.RekeyApprovedAt,
		FromPrefix: connectorLegacyPrefix(c.Provider, cs.Conn),
		Tables:     connectorTableNames(cs.plan(c.Provider)),
	}
	rp, err := s.connectorRekeyPlanFor(ctx, c, spec, cs)
	if err != nil {
		return nil, err
	}
	if rp == nil {
		return preview, nil
	}
	preview.NeedsRekey = true
	preview.Required = !rp.Normalize && c.RekeyApprovedAt == nil
	preview.ToPrefix = rp.ToPrefix
	preview.Tables = rp.Tables
	preview.Attributed = rp.Attributed
	preview.WillTombstone = len(rp.Keys)
	preview.WillPublish = len(rp.Keys) - rp.Orphans
	preview.Sample = connectorRekeySamples(rp)
	preview.EstimatedUnsearchableSeconds = s.connectorLastRunSeconds(ctx, c)
	return preview, nil
}

// ConfirmConnectorRekey records the approval and, for a v1 spec, normalizes it into
// the one-table v2 shape in the same write (doc/410 §4.3).
//
// It does not touch a single ledger row. Retiring the old documents belongs to the
// approved run, which does it under its own snapshot and with its own numbers, so the
// change an operator approved and the change that happened are the same event.
func (s *Service) ConfirmConnectorRekey(ctx context.Context, scopeAll bool, tenantIDs []string, id, actor string) (*ConnectorRekeyPreview, error) {
	c, spec, cs, err := s.connectorRekeySubject(ctx, scopeAll, tenantIDs, id)
	if err != nil {
		return nil, err
	}
	// Idempotent: a second click (or a retry after a lost response) must not need a
	// second decision, and must not rewrite a spec that is already normalized.
	if c.RekeyApprovedAt != nil {
		return s.ConnectorRekeyPreviewFor(ctx, scopeAll, tenantIDs, id)
	}
	rp, err := s.connectorRekeyPlanFor(ctx, c, spec, cs)
	if err != nil {
		return nil, err
	}
	if rp == nil {
		// Nothing is under the old identity: either the binding never published, or its
		// documents already moved (an operator saved it through the v2 wizard and ran).
		// Confirming would be approving a retirement of nothing.
		return nil, httperr.New(409, 40347, errConnectorRekeyNotNeeded)
	}
	specJSON := c.SpecJSON
	resetSchema := false
	if !cs.multiTable() {
		// A v1 spec keeps producing v1 keys, so approving without normalizing would
		// authorize a retirement whose replacement never appears — an empty dataset that
		// reports success. The two halves are written together (see SetConnectorRekey)
		// because neither is meaningful alone.
		v2 := connectorSpecV2FromFlat(spec)
		if v2 == nil {
			return nil, httperr.New(409, 40347, errConnectorRekeyNotNeeded)
		}
		if verr := s.verifyConnectorRekeySpec(c.Provider, v2); verr != nil {
			return nil, verr
		}
		specJSON = mustSpecJSON(v2)
		// The normalized spec defines a shape no scan has published through yet, so the
		// fingerprint in force describes the pre-table identity. Clearing it lets the run
		// record the shape it finds instead of refusing the very change this approval
		// authorized (doc/410 §4.6's drift guard has no third party to consult here — the
		// operator just read exactly these numbers).
		resetSchema = true
	}
	now := time.Now().UTC()
	changed, serr := s.Store.SetConnectorRekey(ctx, c.TenantID, c.ID, specJSON, &now, resetSchema)
	if serr != nil {
		return nil, serr
	}
	if !changed {
		return nil, httperr.New(404, 40330, errConnectorNotFound)
	}
	detail := strings.Join([]string{
		strings.TrimSpace(actor),
		fmt.Sprintf("%d document(s)", len(rp.Keys)),
		rp.FromPrefix + " -> " + connectorPlanPrefixSummary(rp),
	}, " ")
	s.recordConnectorAudit(ctx, c.TenantID, actor, "connector.rekey", c.ID, "SUCCESS", detail)
	// The schedule was paused while this approval was missing (ScheduleConnectorNext
	// refuses to arm), so the one action that unblocks a binding is also the one that
	// puts its interval back.
	if c.ScheduleKind != model.ConnectorScheduleManual && connectorSchedulingEnabled(c) {
		if _, aerr := s.ScheduleConnectorNext(ctx, c.TenantID, c.ID, ""); aerr != nil {
			// The approval is already durable; a re-arm failure is a scheduling problem,
			// not a reason to report the confirmation as failed.
			slog.Warn("connector schedule re-arm after rekey failed", "connector_id", c.ID, "error", aerr)
		}
	}
	return s.ConnectorRekeyPreviewFor(ctx, scopeAll, tenantIDs, id)
}

// connectorRekeySubject loads a binding and the two readings of its spec every entry
// point needs, so the three of them cannot disagree about which spec they looked at.
func (s *Service) connectorRekeySubject(ctx context.Context, scopeAll bool, tenantIDs []string, id string) (*model.Connector, map[string]any, connSpec, error) {
	c, err := s.Store.GetConnectorForScope(ctx, scopeAll, tenantIDs, id)
	if err != nil {
		return nil, nil, connSpec{}, err
	}
	if c == nil {
		return nil, nil, connSpec{}, httperr.New(404, 40330, errConnectorNotFound)
	}
	spec, err := parseConnectorSpec(c.SpecJSON)
	if err != nil {
		return nil, nil, connSpec{}, httperr.BadRequest(40333, errConnectorSpecInvalid+": "+err.Error())
	}
	cs, err := parseConnSpec(c.Provider, spec)
	if err != nil {
		return nil, nil, connSpec{}, err
	}
	return c, spec, cs, nil
}

// connectorRekeyPending reports whether a run of this binding must be refused until
// someone approves. It is the gate's single question, asked before a manual enqueue,
// before a schedule is armed, and at the top of a run.
func (s *Service) connectorRekeyPending(ctx context.Context, c *model.Connector) (bool, error) {
	if c == nil || c.RekeyApprovedAt != nil {
		return false, nil
	}
	spec, err := parseConnectorSpec(c.SpecJSON)
	if err != nil {
		return false, httperr.BadRequest(40333, errConnectorSpecInvalid+": "+err.Error())
	}
	cs, err := parseConnSpec(c.Provider, spec)
	if err != nil {
		return false, err
	}
	// A v1 spec needs no approval, ever: its documents are named after its own keys, so
	// running it changes no identity. Requiring a confirmation before every run of every
	// single-table binding is exactly the breaking change doc/410 §11.2 splits the
	// upgrade in two to avoid.
	if !cs.multiTable() {
		return false, nil
	}
	rp, err := s.connectorRekeyPlanFor(ctx, c, spec, cs)
	if err != nil {
		return false, err
	}
	return rp != nil, nil
}

// connectorRekeyPlanFor counts the live old-identity documents of one binding.
func (s *Service) connectorRekeyPlanFor(ctx context.Context, c *model.Connector, spec map[string]any, cs connSpec) (*connectorRekeyPlan, error) {
	rp := &connectorRekeyPlan{FromPrefix: connectorLegacyPrefix(c.Provider, cs.Conn)}
	plan := cs.plan(c.Provider)
	if !cs.multiTable() {
		if !isDatabaseProvider(c.Provider) {
			// Only a database source names its documents by table. A REST feed has no
			// table identity to move, so there is nothing to upgrade and no key that a
			// table prefix would fail to cover.
			return nil, nil
		}
		// The identity an upgrade would give this binding. Built by reading the same
		// normalized spec the confirmation would write, so the preview cannot promise
		// keys the confirmation does not produce.
		flat := connectorSpecV2FromFlat(spec)
		if flat == nil {
			return nil, nil
		}
		v2, err := parseConnSpec(c.Provider, flat)
		if err != nil {
			return nil, err
		}
		cs, plan, rp.Normalize = v2, v2.plan(c.Provider), true
	}
	prefixes := make([]string, 0, len(plan))
	for _, run := range plan {
		if run.Prefix != "" {
			prefixes = append(prefixes, run.Prefix)
		}
	}
	if len(prefixes) == 0 {
		return nil, nil
	}
	rp.Tables = connectorTableNames(plan)
	rows, err := s.Store.ListIncrementalLedger(ctx, c.TenantID, c.TargetDatasetID)
	if err != nil {
		return nil, err
	}
	// Newest revision per old key, then keep only keys whose newest revision is still a
	// document. The newest row is what TombstoneIncrementalSource retires, so counting
	// anything else would preview a number the run cannot reproduce.
	newest := make(map[string]model.IncrementalLedger)
	for _, row := range rows {
		key, legacy := connectorRekeyLegacyKey(c.ID, prefixes, row)
		if !legacy {
			continue
		}
		if prev, seen := newest[key]; seen && prev.Revision >= row.Revision {
			continue
		}
		newest[key] = row
	}
	rp.Keys = make([]string, 0, len(newest))
	for key, row := range newest {
		if !connectorLedgerLive(row.State) {
			continue
		}
		rp.Keys = append(rp.Keys, key)
	}
	if len(rp.Keys) == 0 {
		return nil, nil
	}
	// Stable order: the sample an operator reads must not shuffle between two previews
	// of the same state.
	sort.Strings(rp.Keys)
	// Attribution is a fact about the keys, not about how many tables are left. A key
	// that already carries a table scope names the table it came from; if that table is
	// not in the plan, the key is what a table this binding no longer scans left behind
	// (someone removed its row from `tables[]`), and the only honest thing to do with it
	// is retire it. Gluing it onto the one remaining table instead relabels another
	// table's rows as that table's — `public.orders:orders__id=1.md` would be published
	// as `public.customers:customers__orders__id=1.md`, a document no scan can ever
	// reproduce, under an identity that says it is a different table's row.
	legacy := connectorLegacyPrefix(c.Provider, cs.Conn)
	for _, key := range rp.Keys {
		if connectorKeyNamesTableScope(key, legacy) {
			rp.Orphans++
		}
	}
	rp.Attributed = len(plan) == 1 && rp.Orphans == 0
	if rp.Attributed {
		rp.ToPrefix = plan[0].Prefix
	}
	return rp, nil
}

// connectorKeyNamesTableScope reports whether a key already carries the table segment a
// v2 key has in front of its leaf (`postgresql:erp:public.orders:orders__id=1.md`), as
// opposed to a v1 key whose leaf follows the legacy prefix directly
// (`postgresql:erp:id=1.md`). Only those two shapes exist, so one colon decides it.
func connectorKeyNamesTableScope(key, legacyPrefix string) bool {
	if legacyPrefix == "" || !strings.HasPrefix(key, legacyPrefix) {
		return false
	}
	return strings.Contains(strings.TrimPrefix(key, legacyPrefix), ":")
}

// connectorRekeyLegacyKey returns the provider key of a ledger row that no current
// table prefix covers, and false for every row that is still where the binding now
// publishes (doc/410 §4.3: "documents still live under keys that no current table
// prefix covers").
//
// The test is coverage, not a version marker. A v1 row's key carries the table nowhere
// (`postgresql:erp:id=1.md`), so a table-scoped prefix cannot match it; a row of a table
// the binding no longer scans is equally uncovered and equally has to move; and a row
// already under one of the current prefixes matches and is left alone. Nothing here
// depends on a stored flag, which is why an upgraded kernel and an operator's wizard
// edit are the same case.
func connectorRekeyLegacyKey(connectorID string, prefixes []string, row model.IncrementalLedger) (string, bool) {
	namespace := "connector:" + connectorID + ":"
	if !strings.HasPrefix(row.SourceKey, namespace) {
		return "", false
	}
	key := strings.TrimPrefix(row.SourceKey, namespace)
	if key == "" {
		return "", false
	}
	for _, prefix := range prefixes {
		if strings.HasPrefix(key, prefix) {
			return "", false
		}
	}
	return key, true
}

// connectorLedgerLive reports whether a revision is a document readers can reach.
// `failed` is not one (the upload never landed, though an older live revision of the
// same key may exist — and that one is counted, because it is the newest live row the
// retirement has to reach) and neither is `replaced`/`tombstone`/`deleted`.
func connectorLedgerLive(state string) bool {
	switch state {
	case model.IncrementalStateActive, model.IncrementalStateParsing, model.IncrementalStateNeedsReview:
		return true
	default:
		return false
	}
}

// connectorLegacyPrefix is the identity a v1 binding published under: provider and
// database, with nothing about the table.
func connectorLegacyPrefix(provider string, spec map[string]any) string {
	database := specStringValue(spec, "database")
	if database == "" {
		// A REST binding has no table identity at all; its keys are its own and never
		// needed a segment. Reported empty rather than filled with a guess.
		return ""
	}
	return provider + ":" + database + ":"
}

func connectorTableNames(plan []connectorTableRun) []string {
	names := make([]string, 0, len(plan))
	for _, run := range plan {
		if run.Table != "" {
			names = append(names, run.Table)
		}
	}
	return names
}

func connectorRekeySamples(rp *connectorRekeyPlan) []ConnectorRekeySample {
	const limit = 5
	out := make([]ConnectorRekeySample, 0, limit)
	if len(rp.Tables) != 1 || !rp.Attributed {
		// No single scope to attribute a key to: a multi-table preview shows the counts
		// and the table list instead of naming keys it would have to guess a table for.
		return nil
	}
	scope := rp.Tables[0]
	for _, key := range rp.Keys {
		if len(out) >= limit {
			break
		}
		// The full new source key, not a fragment: the one reading of this pair an
		// operator can check against the ledger is "old key -> new key".
		out = append(out, ConnectorRekeySample{
			From: key,
			To:   rp.ToPrefix + scope + connectorTableSeparator + connectorKeyLeaf(key),
		})
	}
	return out
}

// connectorKeyLeaf is a provider key's last segment: the part a v2 key appends after
// the table scope. Database keys are colon-separated with no slashes, so `path.Base`
// would return the whole key — a sample built from it would read as an old key with a
// table glued in front of it, which is exactly the confusion the sample exists to avoid.
func connectorKeyLeaf(key string) string {
	if i := strings.LastIndex(key, ":"); i >= 0 {
		return key[i+1:]
	}
	return path.Base(key)
}

func connectorPlanPrefixSummary(rp *connectorRekeyPlan) string {
	if rp.ToPrefix != "" {
		return rp.ToPrefix
	}
	return "[" + strings.Join(rp.Tables, ",") + "]"
}

// connectorLastRunSeconds is the duration of the binding's last completed run: the
// retirement window's own estimate, because the re-keyed run scans exactly what the
// previous one scanned. Zero when nothing has completed.
func (s *Service) connectorLastRunSeconds(ctx context.Context, c *model.Connector) int {
	runs, _, err := s.Store.ListConnectorRunsForScope(ctx, false, []string{c.TenantID}, c.ID, 1, 10)
	if err != nil {
		return 0
	}
	for _, run := range runs {
		switch run.Status {
		case model.ConnectorRunStatusSucceeded, model.ConnectorRunStatusPartial:
			if run.DurationMS <= 0 {
				continue
			}
			return int((run.DurationMS + 999) / 1000)
		}
	}
	return 0
}

// connectorRekeyOutcome is the run detail's `rekey` block (doc/410 §4.3/§12.3). It is
// present only on the run that performed the migration: an absent block means "this run
// had no old identity to retire", which is a stronger statement than a null one, so the
// detail writer omits the key instead of writing nil.
type connectorRekeyOutcome struct {
	ApprovedAt time.Time `json:"approved_at"`
	FromPrefix string    `json:"from_prefix"`
	ToPrefix   string    `json:"to_prefix,omitempty"`
	// Tombstoned counts the old documents retired before the scan, Published the
	// documents the scan then put under the new keys.
	Tombstoned int `json:"tombstoned"`
	Published  int `json:"published"`
}

// retireConnectorLegacySources retires every old-identity document before the scan
// reads anything (doc/410 §4.3, decided 2026-12-10).
//
// Before, not after: the new keys are published by the scan that follows, so the window
// in which a document is missing entirely is bounded by one run. Doing it afterwards
// would have every re-keyed document exist twice for the length of a scan, and a search
// answering from both copies is a worse artifact than a gap the preview has already
// sized.
//
// This is the one retirement that does not go through the mass-removal guard. The guard
// exists for removals inferred from silence (a source that listed fine and returned
// nothing); this one was named doc by doc in a preview, counted, and approved, and the
// approval is the confirmation the guard would otherwise ask for.
func (s *Service) retireConnectorLegacySources(ctx context.Context, c *model.Connector, rp *connectorRekeyPlan, cursors *connectorCursors, stats *connectorRunStats) error {
	if rp == nil || len(rp.Keys) == 0 || rp.Normalize {
		// A Normalize plan describes an upgrade nobody made: the spec still says where its
		// own documents live, so retiring them would empty the dataset and republish into
		// the same keys.
		return nil
	}
	if c.RekeyApprovedAt == nil {
		// Unreachable from syncConnectorOnce (it gates first) but not from a future
		// caller: refusing here keeps "approved" a single condition rather than a promise
		// made in three places.
		return httperr.New(409, 40347, errConnectorRekeyRequired)
	}
	scanID := id.New()
	outcome := &connectorRekeyOutcome{
		ApprovedAt: c.RekeyApprovedAt.UTC(),
		FromPrefix: rp.FromPrefix,
		ToPrefix:   rp.ToPrefix,
	}
	var pending []repository.AppendChangeEventRequest
	for _, key := range rp.Keys {
		if cerr := ctx.Err(); cerr != nil {
			stats.Rekey = outcome
			return cerr
		}
		sourceKey := connectorSourceKey(c, key)
		tombstoned, terr := s.TombstoneIncrementalSource(ctx, c.TenantID, c.TargetDatasetID, sourceKey, "connector re-keyed")
		if terr != nil {
			// A failure here is a failure of this run: publishing the new keys while an old
			// document stays searchable would leave the dataset with two identities for one
			// row and no record of which is current.
			stats.Rekey = outcome
			return fmt.Errorf("connector re-key tombstone %s: %w", key, terr)
		}
		var ledgerRevision *int64
		if tombstoned != nil {
			revision := tombstoned.Revision
			ledgerRevision = &revision
		}
		event, eerr := s.connectorChangeEventForSource(ctx, c, scanID, sourceKey, model.ChangeOpDelete, cursors.getRevision(key), ledgerRevision, time.Now().UTC())
		if eerr != nil {
			stats.Rekey = outcome
			return fmt.Errorf("connector re-key event %s: %w", key, eerr)
		}
		pending = append(pending, event)
		cursors.remove(key)
		outcome.Tombstoned++
		// Flushed in pages like a scan: one transaction holding ten thousand events would
		// be a single commit the database has to hold in memory, and a failure halfway
		// through would report a number nobody can reconcile.
		if len(pending) >= connectorRekeyRetireBatch {
			if cerr := s.commitScanPage(ctx, c, cursors, &pending); cerr != nil {
				stats.Rekey = outcome
				return cerr
			}
		}
	}
	if len(pending) > 0 {
		if cerr := s.commitScanPage(ctx, c, cursors, &pending); cerr != nil {
			stats.Rekey = outcome
			return cerr
		}
	}
	stats.Rekey = outcome
	return nil
}

// connectorRekeyRetireBatch bounds how many retirements one commit carries.
const connectorRekeyRetireBatch = 200

// verifyConnectorRekeySpec proves the normalized spec is one the runtime can scan
// before it is written. The write is the approval, and an approval that authorizes a
// run which then fails validation would retire the old documents and publish nothing.
func (s *Service) verifyConnectorRekeySpec(provider string, raw map[string]any) error {
	cs, err := parseConnSpec(provider, raw)
	if err != nil {
		return err
	}
	plan := cs.plan(provider)
	if !cs.multiTable() || len(plan) != 1 || plan[0].Prefix == "" {
		return httperr.Internal(errConnectorRekeySpecInvalid)
	}
	p := s.connectorProviders().New(provider)
	if p == nil {
		return httperr.BadRequest(40333, errConnectorProviderUnsup)
	}
	if verr := p.ValidateSpec(plan[0].Spec); verr != nil {
		return httperr.BadRequest(40333, errConnectorSpecInvalid+": "+verr.Error())
	}
	connectorpkg.CloseProvider(p)
	return nil
}
