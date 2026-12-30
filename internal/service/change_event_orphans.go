package service

// The reconciliation report's first reader (doc/develop/345, doc/306 §1473).
//
// doc/340 S6 built the reconciler and pinned one rule in its header: **report, do not
// repair**. doc/344 then observed that a report with no reader is a log line, and left the
// gap open on purpose — the queue read answers "who is waiting", not "what disagrees". This
// file is that reader, and it is a read for one reason worth stating plainly: the repair for
// every finding below is a decision (re-publish, re-stage, delete the engine document, ask a
// person) whose inputs live in P1b's Intent, which this release does not have. An endpoint
// that offered "fix" would be a second writer competing with the Worker for the same rows,
// and the first thing it would hide is the defect that produced the orphan.
//
// Four decisions shape the payload:
//
//  1. **The screen runs the reconciler's derivation, it does not have its own queries.**
//     `GetTenantChangeEventOrphans` calls `ReconcileTenantChangeEvents` and formats the
//     result. Two implementations of "what counts as an orphan" would drift, and the drift
//     would be invisible: the log and the screen would each be internally consistent and
//     disagree with each other. It also means the expensive part (a ledger read per published
//     event, a head read per open event) is written once.
//  2. **Two kinds, two counts, never one number.** The two findings need different actions
//     and they are discovered by different queries; summing them would produce a headline
//     that answers "how bad is it" with a number nobody can act on. The `kind` filter narrows
//     `items` and **not** `totals` — the same rule as doc/344 §2.3, for the same reason.
//  3. **`checked` travels with `totals`, and both are honest about truncation.** "0 orphans"
//     over 0 scanned events is not health, it is a sweep that looked at nothing; and a paged
//     sweep cannot count what it did not read, so a truncated class's count is a **floor**
//     — which is why the response carries the per-class truncation flags instead of a single
//     boolean, and why the console prints 「至少 N 条」 rather than N.
//  4. **There is no write, and no `can_...` field.** A requeue button here would be a lie for
//     the `published_without_active_revision` kind (requeue only accepts `failed`), and for
//     the `open_without_head` kind it would silently compete with the Worker's lease. The
//     panel therefore links to the dataset queue and says why nothing can be pressed.

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

const (
	// changeEventOrphanDefaultLimit matches the reconciler's own page size: the console is
	// looking at the same page of the same sweep, so a different number here would make the
	// screen and the log describe different amounts of the table.
	changeEventOrphanDefaultLimit = 200
	changeEventOrphanListingLimit = 200
)

// ChangeEventOrphanTotals is two numbers, one per kind. Deliberately not a sum.
type ChangeEventOrphanTotals struct {
	PublishedWithoutRevision int `json:"published_without_active_revision"`
	OpenWithoutHead          int `json:"open_without_head"`
}

// ChangeEventReconcileCounts is the denominator: what the sweep actually looked at.
// Without it, `totals` is a numerator with no context, and "0" cannot be told apart from
// "nothing was examined".
type ChangeEventReconcileCounts struct {
	ScannedPublished int `json:"scanned_published"`
	ScannedOpen      int `json:"scanned_open"`
	// DeadLetters is counted, not listed, by the reconciler: a dead letter is not an orphan
	// (it holds its slot on purpose, S43) but it is the one class of row that needs a person.
	// It repeats here so an operator can check that the sweep and the queue panel are looking
	// at the same rows.
	DeadLetters int `json:"dead_letters"`
}

// TenantChangeEventOrphan is one finding plus the two readings the console needs and the
// reconciler does not: the dataset's name (or the fact that it is gone) and how long the row
// has been claiming a state nothing corroborates.
type TenantChangeEventOrphan struct {
	ChangeEventOrphan
	DatasetName    string `json:"dataset_name"`
	DatasetDeleted bool   `json:"dataset_deleted"`
	// AgeSeconds is server-computed from `observed_at` for the reason doc/344 §2.6 gives:
	// a browser with a wrong clock would turn a month-old contradiction into a fresh one.
	AgeSeconds *int64 `json:"age_seconds"`
}

// TenantChangeEventOrphanListing is the payload of `GET /api/v1/change-events/orphans`.
type TenantChangeEventOrphanListing struct {
	// Kind is the applied filter, echoed back; `""` means both kinds were asked for.
	Kind    string                     `json:"kind"`
	Totals  ChangeEventOrphanTotals    `json:"totals"`
	Checked ChangeEventReconcileCounts `json:"checked"`
	Items   []TenantChangeEventOrphan  `json:"items"`
	// One flag per kind: a single boolean cannot say which class ran out, and the two
	// classes' counts are floors in different sentences.
	PublishedTruncated bool `json:"published_truncated"`
	OpenTruncated      bool `json:"open_truncated"`
}

// changeEventOrphanKindsForFilter mirrors changeEventStatusesForFilter: empty means both,
// anything else must be one of the closed set. An unknown kind is a 400 rather than an empty
// list — a misspelled filter that reads as "nothing is wrong" is the most reassuring wrong
// answer this surface could give.
func changeEventOrphanKindsForFilter(kind string) ([]string, error) {
	if kind == "" {
		return ChangeEventOrphanKinds(), nil
	}
	for _, known := range ChangeEventOrphanKinds() {
		if known == kind {
			return []string{kind}, nil
		}
	}
	return nil, httperr.BadRequest(40025, fmt.Sprintf(
		"invalid kind %q: want one of %v, or empty for both", kind, ChangeEventOrphanKinds()))
}

// GetTenantChangeEventOrphans is `GET /api/v1/change-events/orphans`.
//
// Read-only and tenant-scoped with no dataset resolver, exactly like the workspace queue
// read (doc/344 §2.5): the tenant is the scope and every finding carries it.
func (s *Service) GetTenantChangeEventOrphans(
	ctx context.Context, tenantID, kind string, limit int, actorIDs ...string,
) (*TenantChangeEventOrphanListing, error) {
	kinds, err := changeEventOrphanKindsForFilter(kind)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = changeEventOrphanDefaultLimit
	}
	if limit > changeEventOrphanListingLimit {
		limit = changeEventOrphanListingLimit
	}
	var datasetIDs []string
	actorID := knowledgeOpsActorID(actorIDs)
	if actorID != "" && !s.KnowledgeOpsScopeAll(ctx, actorID) {
		visible, restricted, err := s.visibleBusinessDatasetIDs(ctx, tenantID, actorID)
		if err != nil {
			return nil, err
		}
		if restricted {
			datasetIDs = visible
		}
	}

	// One derivation, two consumers. Whatever this returns is what the sweep's log would say
	// about this tenant right now — including the page limit, which is why the truncation
	// flags travel with the counts instead of being derived again here.
	report, err := s.reconcileTenantChangeEvents(ctx, tenantID, limit, datasetIDs)
	if err != nil {
		return nil, err
	}

	listing := &TenantChangeEventOrphanListing{
		Kind: kind,
		Checked: ChangeEventReconcileCounts{
			ScannedPublished: report.ScannedPublished,
			ScannedOpen:      report.ScannedOpen,
			DeadLetters:      report.DeadLetters,
		},
		Items:              make([]TenantChangeEventOrphan, 0, len(report.Orphans)),
		PublishedTruncated: report.TruncatedPublished,
		OpenTruncated:      report.TruncatedOpen,
	}
	wanted := make(map[string]bool, len(kinds))
	for _, one := range kinds {
		wanted[one] = true
	}
	// Totals count everything the sweep found, before the `kind` filter: the headline is
	// "what is wrong in this workspace", not "how many rows match the dropdown".
	for _, orphan := range report.Orphans {
		switch orphan.Kind {
		case ChangeOrphanPublishedWithoutRevision:
			listing.Totals.PublishedWithoutRevision++
		case ChangeOrphanOpenWithoutHead:
			listing.Totals.OpenWithoutHead++
		}
		if !wanted[orphan.Kind] {
			continue
		}
		listing.Items = append(listing.Items, TenantChangeEventOrphan{ChangeEventOrphan: orphan})
	}

	// Names in one read, the way the workspace queue read resolves them: the findings spread
	// over at most two classes but can span many datasets, and resolving one at a time would
	// make the cost of the screen grow with the number of things going wrong.
	ids := make([]string, 0, len(listing.Items))
	seen := make(map[string]bool, len(listing.Items))
	for _, item := range listing.Items {
		if item.DatasetID == "" || seen[item.DatasetID] {
			continue
		}
		seen[item.DatasetID] = true
		ids = append(ids, item.DatasetID)
	}
	links, err := s.Store.ListDatasetLinksByIDs(ctx, tenantID, ids)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(links))
	for _, link := range links {
		names[link.ID] = link.Name
	}

	now := time.Now().UTC()
	for i := range listing.Items {
		item := &listing.Items[i]
		if name, ok := names[item.DatasetID]; ok {
			item.DatasetName = name
		} else {
			// A finding whose dataset no longer exists is the worst kind of actionable: the
			// row contradicts the schema and there is nowhere to apply the repair. Saying so
			// beats printing an empty name, which reads as a naming bug (doc/344 §2.10).
			item.DatasetDeleted = true
		}
		seconds := int64(now.Sub(item.ObservedAt).Seconds())
		if seconds < 0 {
			seconds = 0
		}
		item.AgeSeconds = &seconds
	}

	// Worst first: the longest-stranded contradiction is the one that has been misleading a
	// reader for the longest. Kind stays grouped (published before open) because they are two
	// different sentences, and EventID is the stable last key so a refresh does not shuffle
	// rows that did not change (doc/344 §2.7).
	kindRank := func(kind string) int {
		for i, known := range ChangeEventOrphanKinds() {
			if known == kind {
				return i
			}
		}
		return len(ChangeEventOrphanKinds())
	}
	sort.SliceStable(listing.Items, func(i, j int) bool {
		a, b := listing.Items[i], listing.Items[j]
		if a.Kind != b.Kind {
			return kindRank(a.Kind) < kindRank(b.Kind)
		}
		if !a.ObservedAt.Equal(b.ObservedAt) {
			return a.ObservedAt.Before(b.ObservedAt)
		}
		return a.EventID < b.EventID
	})
	return listing, nil
}
