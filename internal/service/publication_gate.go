package service

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// P1b: the staging queue and the publication gate (doc/306 §11.4, doc/360).
//
// Three facts are kept apart on purpose, because each one has a different owner:
//
//	status      what the lifecycle permits (active is the only online value)
//	stage       where the pipeline is stuck (parsing, needs_review, ...)
//	intent      what a caller asked for and the gate refused (blocked_reason)
//
// The `blocked` product word exists only because of the third. Projecting it from
// the stage alone would claim a refusal nobody recorded — the P1a signature took a
// hard-coded `false` for exactly that reason (doc/358 §10), and this file is what
// fills it in.

// publicationVerdict is the gate's answer for one revision. `Detail` is prose for
// the operator (which stage, which ACL row); `Reason` is the closed-set key the
// decision endpoint reads to decide whether a human may override.
type publicationVerdict struct {
	Blocked bool
	Reason  string
	Detail  string
}

// PublishQueueItem is one waiting revision. It embeds the version row so the panel
// does not have to join two payloads, and adds the three gate answers as explicit
// fields: a client that derived "can I press this" from `product_status` would be
// re-deriving the gate in TypeScript.
type PublishQueueItem struct {
	model.DocumentVersion
	DocumentName    string `json:"document_name"`
	Blocked         bool   `json:"blocked"`
	BlockedReason   string `json:"blocked_reason,omitempty"`
	BlockedDetail   string `json:"blocked_detail,omitempty"`
	PublishIntentID string `json:"publish_intent_id,omitempty"`
	PublishIntentBy string `json:"publish_intent_requested_by,omitempty"`
	// IntentKind is what the waiting intent asked for (`publish` / `rollback`). It is
	// empty when nothing is waiting, and the client renders no chip then — an "unknown"
	// chip would be a fourth kind the domain does not have.
	IntentKind string `json:"intent_kind,omitempty"`
	CanPublish bool   `json:"can_publish"`
	CanDecide  bool   `json:"can_decide"`
	// StageMoving is "a worker will advance this row on its own" (doc/383) — the one
	// reading a console needs in order to decide whether to keep re-reading the queue.
	// Computed here, from `model.DocumentStageIsMoving`, and never re-derived on the
	// client: the same rule already applies to `can_decide`, and for the same reason —
	// a console that re-derived it from `processing_stage` would keep working until the
	// day the pipeline grows a stage, and then it would poll a queue that cannot move
	// (or stop watching one that can).
	StageMoving      bool   `json:"stage_moving"`
	DecideRefusalMsg string `json:"decide_refusal,omitempty"`
	// Diff is the stored change summary (P1c). It is parsed here rather than left as
	// the raw column string so the panel cannot render a diff it has not validated:
	// a summary about another revision is dropped, and `unavailable` is the only
	// thing that reads as "no evidence" — never as "no changes".
	Diff *model.DocumentDiffSummary `json:"diff,omitempty"`
	// Gate is the structural half of the evaluation gate (doc/306 §8.4, P1c slice 2),
	// derived from the same summary. It is a *preview*: the approval path recomputes
	// both the diff and this report, because a re-parse can change the chunk counts
	// without changing the version id.
	Gate *model.DocumentGateReport `json:"gate,omitempty"`
	// GateWaits is the same report counted by who unblocks the skipped rows
	// (`dataset` / `build` / `pass`, closed set, zero counts omitted). It is here
	// rather than left to the caller because the filter that acts on it — "only show
	// me the rows I can unblock today" — runs on the server, where paging runs, and a
	// panel filtering its loaded page would answer the wrong question with a number
	// that adds up (doc/386).
	GateWaits []model.DocumentGateWaitCount `json:"gate_waits,omitempty"`
}

// PublishQueueTotals is the unfiltered denominator. `ready + blocked == total` is
// the invariant the panel's two counters rest on; `decisions` is a subset of
// `blocked` (the rows whose reason a human can actually settle), never a third
// bucket — adding it to `blocked` would double-count the same revision.
type PublishQueueTotals struct {
	Total     int `json:"total"`
	Ready     int `json:"ready"`
	Blocked   int `json:"blocked"`
	Decisions int `json:"decisions"`
}

// PublishQueue is the page plus the totals. Totals are computed before the filter
// is applied (the same rule the change-event queue follows): a counter that moves
// when you narrow a table is a counter of the table, not of the queue.
type PublishQueue struct {
	Items  []PublishQueueItem `json:"items"`
	Totals PublishQueueTotals `json:"totals"`
}

// PublishQueueFilter is the read-side filter. `Blocked` is a pointer so "not
// filtered" is distinguishable from `blocked=false`.
type PublishQueueFilter struct {
	Blocked *bool
	Stage   string
	Reason  string
	// WaitOn keeps the rows whose report has at least one skipped check waiting on
	// that blocker (doc/386). Empty is "no filter" — not `pass`, which no queue row
	// ever emits, so a caller that sent the wrong default would get an empty page
	// that reads as an empty queue.
	WaitOn string
}

// PublishQueueQuery is the shape of one queue read: what to keep (Filter) and how
// to order what is kept (Order). They are two fields and not one list because the
// order is applied *after* filtering and *before* paging — a filter changes which
// rows exist, an order only changes who comes first, and a caller that reordered
// the page it received would be sorting a window (doc/377).
//
// `Order` empty means "the default", which is `oldest_first`; an unknown value is
// refused rather than replaced, because answering a sorted-looking page in a
// different order is a silence a caller cannot detect.
type PublishQueueQuery struct {
	Filter PublishQueueFilter
	Order  string
}

// PublishOutcome is what a publish request returns. Exactly one member is set:
// `Published` when the revision went online, `Intent` when the gate recorded a
// refusal. A single struct instead of two endpoints because the caller's question
// is one question ("publish this revision"), and the 200/202 status already says
// which answer it got.
type PublishOutcome struct {
	Published *VersionPublishResult        `json:"published,omitempty"`
	Intent    *model.VersionPublishAttempt `json:"intent,omitempty"`
}

// PublishIntentDecisionInput is the decision on a blocked intent.
type PublishIntentDecisionInput struct {
	Decision string `json:"decision" binding:"required"`
	Reason   string `json:"reason" binding:"required"`
}

// PublishIntentDecision is the decision's answer: the closed intent, plus the
// publish result when the decision released it, plus the diff the approval acted
// on. The diff is echoed because the panel decides "can I approve" from it, and a
// second read of the version row would be a second answer that can move.
type PublishIntentDecision struct {
	Decision  string                      `json:"decision"`
	Intent    model.VersionPublishAttempt `json:"intent"`
	Published *VersionPublishResult       `json:"published,omitempty"`
	Diff      *model.DocumentDiffSummary  `json:"diff,omitempty"`
	// Gate is the structural report recomputed at approval time — the checks the
	// approver's decision was actually made against, not the preview the queue showed.
	Gate *model.DocumentGateReport `json:"gate,omitempty"`
}

const (
	PublishDecisionApprove = "approve"
	PublishDecisionReject  = "reject"
)

// PublishDecisions is the closed set the decision endpoint accepts.
func PublishDecisions() []string {
	return []string{PublishDecisionApprove, PublishDecisionReject}
}

// publicationEvidence is everything the gate needs that is not the revision itself,
// loaded once per dataset and then shared by every row of one queue listing.
//
// It exists because the gate grew two checks that need dataset-level facts (§8.4's
// 检索回归 and 敏感信息 rows, doc/384). Loading them per row would have been three
// queries per queue row; loading them per *dataset* is one, and the bundle makes it
// impossible to hand one row a fresh retrieval comparison and the next row a stale one.
//
// A nil field still means "not read in this pass" and every check that needs it answers
// `skipped`: a bundle built by a caller that has no trial runs is a truthful bundle,
// not a broken one.
type publicationEvidence struct {
	ACL         map[string]model.SourceACLProjection
	Sensitivity *model.DocumentGateSensitivityEvidence
	Retrieval   *model.DocumentGateRetrievalEvidence
}

// aclVerdict is the permission half of this bundle. `ACL == nil` means the projections
// were not loaded, and the gate reports `skipped` rather than a permission nobody
// checked.
func (e publicationEvidence) aclVerdict(version *model.DocumentVersion) *model.DocumentGateACLVerdict {
	if e.ACL == nil {
		return nil
	}
	return gateACLVerdict(version, e.ACL)
}

// gateEvidence folds the bundle into the model's evidence shape for one revision.
func (e publicationEvidence) gateEvidence(version *model.DocumentVersion, summary *model.DocumentDiffSummary) model.DocumentGateEvidence {
	evidence := model.DocumentGateEvidence{
		ACL:         e.aclVerdict(version),
		Sensitivity: e.Sensitivity,
		// The retrieval evidence is dataset-level except for one field: the revision it
		// is being compared against. The copy is shallow on the runs (they are read-only
		// values) and fresh for that field, so a queue of ten revisions asks ten
		// different questions of the same two runs.
		Retrieval: e.retrievalFor(version),
	}
	evidence.Diff = summary
	return evidence
}

// retrievalFor stamps the revision under judgement onto the dataset's two runs.
func (e publicationEvidence) retrievalFor(version *model.DocumentVersion) *model.DocumentGateRetrievalEvidence {
	if e.Retrieval == nil {
		return nil
	}
	stamped := *e.Retrieval
	stamped.RevisionCreatedAt = version.CreatedAt
	return &stamped
}

// publicationVerdictFor is the pure half of the gate: no IO, so the queue can
// evaluate a hundred revisions against one projection read, and a test can pin the
// rule without a database.
//
// Every rule is evaluated and the *hardest* reason is reported, in this order: ACL
// (cannot prove who may read) → the stage's own refusal (`failed`, not ready,
// needs_review) → the structural gate, which is only consulted once the stage says
// the revision is done → needs_review (a human is being asked, including the volume
// anomaly). The order matters because an approval may drop exactly one of them: if
// the function returned `needs_review` merely because that check came first,
// approving the review would publish a revision whose ACL could not be proven — the
// defect the `TestApprovingAReviewBlockRefusesWhenTheACLWentStale` case measured.
func publicationVerdictFor(version *model.DocumentVersion, evidence publicationEvidence) publicationVerdict {
	if acl := aclPublicationVerdict(version, evidence.ACL); acl.Blocked {
		return acl
	}
	gate := publicationGateReport(version, evidence)
	switch version.ProcessingStage {
	case "", model.DocumentStageReady:
		// An empty stage is a revision from a release before the column existed.
		// Accepting it is the only honest reading: we do not know that anything is
		// unfinished, and the publish transaction itself re-checks the engine and
		// (above) the ACL. Treating "unknown" as "not ready" would freeze every
		// historical revision behind work that no longer exists.
		//
		// The structural gate is evaluated here, and only for stages where the
		// pipeline claims the parse is done, because before that an empty chunk set
		// proves nothing: a revision at stage `parsing` has no chunks because they are
		// still being written, and §8.4's 解析完整性 is a statement about a *finished*
		// parse. The stage's own refusal is the right answer there (see the default
		// branch), and it is also the right answer at `failed` — same remedy, recorded
		// by the writer that knows the pipeline actually stopped.
		if check, ok := gate.Blocking(); ok {
			return publicationVerdict{
				Blocked: true, Reason: check.Reason,
				Detail: fmt.Sprintf("%s: %s", check.Key, check.Detail),
			}
		}
		// The advisory half of the gate lands here: an anomaly is not a refusal, it is
		// the §8.4 "提示人工确认" case, and `needs_review` is exactly "a human is being
		// asked" — the one reason an approval may release.
		if check, ok := gate.Advisory(); ok {
			return publicationVerdict{
				Blocked: true, Reason: model.PublishBlockedNeedsReview,
				Detail: fmt.Sprintf("%s: %s", check.Key, check.Detail),
			}
		}
		return publicationVerdict{}
	case model.DocumentStageNeedsReview:
		// A review request is the pipeline saying "the work is done and a human is
		// being asked", so the gate is consulted here too: at this stage an empty
		// parse is a real failure, not work in progress, and reporting `needs_review`
		// would keep offering an approve button that always answers 41194.
		if check, ok := gate.Blocking(); ok {
			return publicationVerdict{
				Blocked: true, Reason: check.Reason,
				Detail: fmt.Sprintf("%s: %s", check.Key, check.Detail),
			}
		}
		if check, ok := gate.Advisory(); ok {
			return publicationVerdict{
				Blocked: true, Reason: model.PublishBlockedNeedsReview,
				Detail: fmt.Sprintf("%s: %s", check.Key, check.Detail),
			}
		}
		return publicationVerdict{
			Blocked: true, Reason: model.PublishBlockedNeedsReview,
			Detail: "revision stage is needs_review: a decision is required before it can go online",
		}
	case model.DocumentStageFailed:
		return publicationVerdict{
			Blocked: true, Reason: model.PublishBlockedStageFailed,
			Detail: "revision stage is failed: retry the parse before publishing",
		}
	default:
		return publicationVerdict{
			Blocked: true, Reason: model.PublishBlockedStageNotReady,
			Detail: fmt.Sprintf("revision stage is %s: wait for the pipeline to finish", version.ProcessingStage),
		}
	}
}

// aclPublicationVerdict is the permission half. Only `inherit` needs a fresh
// projection to be provable: `public` carries evidence written at projection time,
// and `restricted` is the dataset-membership default that exists without a row at
// all. A projection that is not `active` under `inherit` means the last read of the
// source ACL failed, was unavailable, or is older than the binding's stale window —
// every one of those makes the answer "nobody can be proven to read this", and
// publishing now would ship a revision that is online but unanswerable.
func aclPublicationVerdict(version *model.DocumentVersion, projections map[string]model.SourceACLProjection) publicationVerdict {
	projection, ok := projections[version.RAGFlowDocumentID]
	if !ok || projection.Mode != model.ACLModeInherit || projection.ACLStatus == model.ACLStatusActive {
		return publicationVerdict{}
	}
	return publicationVerdict{
		Blocked: true, Reason: model.PublishBlockedACLNotReady,
		Detail: fmt.Sprintf(
			"inherited ACL projection for engine document %s is %s: refresh it before publishing",
			version.RAGFlowDocumentID, projection.ACLStatus,
		),
	}
}

// publicationGateReport parses the revision's stored diff and derives the gate from
// it plus the ACL verdict of the same pass. One derivation, two readers (the verdict
// and the payload): a panel that computed its own checks from the counts would
// eventually call a revision publishable that the backend refuses.
//
// A summary that is malformed or about a different revision is treated as absent
// (`skipped`), which matches `storedPublishQueueDiff`: one bad column must not blind
// the operator, and it must not invent a blocking check either.
//
// The ACL answer is passed in, not re-read: `projections == nil` means the caller
// did not load them, and the gate says so (`skipped`) instead of reporting a
// permission it never checked. The rule itself stays in `aclPublicationVerdict` —
// a second copy of it here would eventually disagree with the verdict that actually
// refuses the publish.
func publicationGateReport(version *model.DocumentVersion, bundle publicationEvidence) model.DocumentGateReport {
	summary, err := model.ParseDocumentDiffSummary(version.DiffSummaryJSON)
	if err != nil || !summary.DocumentDiffCoversVersion(version.ID) {
		return model.DocumentGateFromEvidence(bundle.gateEvidence(version, nil))
	}
	return model.DocumentGateFromEvidence(bundle.gateEvidence(version, summary))
}

// gateACLVerdict translates the publication verdict into the gate's permission row.
// Only `blocked_by_acl` is a permission answer; every other refusal is about the
// stage or the diff and is already carried by its own check. Reusing the verdict
// also means the gate reports the *same* sentence the endpoint refuses with.
func gateACLVerdict(version *model.DocumentVersion, projections map[string]model.SourceACLProjection) *model.DocumentGateACLVerdict {
	if projections == nil {
		return nil
	}
	verdict := aclPublicationVerdict(version, projections)
	return &model.DocumentGateACLVerdict{
		Read:    true,
		Blocked: verdict.Blocked,
		Detail:  verdict.Detail,
	}
}

// datasetACLProjections loads one dataset's projections keyed by engine document,
// with the principal arrays decoded so the verdict reads the same shape the
// retrieval path does.
func (s *Service) datasetACLProjections(ctx context.Context, tenantID, datasetID string) (map[string]model.SourceACLProjection, error) {
	rows, err := s.Store.ListSourceACLProjections(ctx, tenantID, datasetID)
	if err != nil {
		return nil, fmt.Errorf("load source acl projections: %w", err)
	}
	out := make(map[string]model.SourceACLProjection, len(rows))
	for _, row := range rows {
		out[row.RAGFlowDocumentID] = decodeACLPrincipals(row)
	}
	return out, nil
}

// publicationEvidence loads the dataset-level half of the gate in one place: the ACL
// projections, the dataset's classification, and the two most recent completed
// retrieval-only runs with their judged-case counts.
//
// One loader, because the three readers (the queue preview, the publish request, and
// the approval that re-runs the gate) must build the *same* evidence. A second copy of
// this wiring is how the approval would end up judging a revision against the queue's
// stale idea of which run came last.
//
// Two runs, not "as many as exist": §8.4 compares a rate with the rate before it, and
// the newest run is only evidence about this revision if it started after the revision
// was created — a rule the model applies, because it is the check's rule and not the
// loader's.
func (s *Service) publicationEvidence(ctx context.Context, tenantID, datasetID string) (publicationEvidence, error) {
	projections, err := s.datasetACLProjections(ctx, tenantID, datasetID)
	if err != nil {
		return publicationEvidence{}, err
	}
	evidence := publicationEvidence{ACL: projections}
	link, err := s.Store.GetDatasetLink(ctx, tenantID, datasetID)
	if err != nil {
		return publicationEvidence{}, fmt.Errorf("load dataset classification: %w", err)
	}
	if link != nil {
		// The rule is `normalizeSensitivity`, the same one answer delivery uses to decide
		// whether this dataset's citations are redacted. Reusing it is the point: a gate
		// with its own idea of "sensitive" would eventually publish content into a
		// dataset whose citations the answer path already hides.
		var level string
		var sensitive bool
		if strings.TrimSpace(link.Sensitivity) == "" {
			// An unclassified dataset is not treated as sensitive by the
			// publication gate: its sensitivity check is skipped with wait_on
			// dataset (empty never passes as public, but it also is not a
			// classification that triggers the person-approval advisory).
			level, sensitive = "", false
		} else {
			level, sensitive = normalizeSensitivity(link.Sensitivity)
		}
		evidence.Sensitivity = &model.DocumentGateSensitivityEvidence{Level: level, Sensitive: sensitive}
	}
	retrieval, err := s.gateRetrievalEvidence(ctx, tenantID, datasetID)
	if err != nil {
		return publicationEvidence{}, err
	}
	evidence.Retrieval = retrieval
	return evidence, nil
}

// gateRetrievalEvidence reduces the dataset's two newest completed runs to the numbers
// §8.4 compares. Both rates come from the run's own case rows: the denominator is the
// number of questions the run could actually judge (`hit_at_k` non-nil), which is why
// a run whose golden questions carry no expected citation produces no rate at all
// rather than a confident 0%.
//
// A run with nothing judgeable is skipped in favour of an older one that has a rate —
// but only for the *newer* side: the older side must be the immediately preceding run,
// or the comparison would quietly span an arbitrary number of revisions and call a
// three-revision drift a regression of the latest one.
func (s *Service) gateRetrievalEvidence(ctx context.Context, tenantID, datasetID string) (*model.DocumentGateRetrievalEvidence, error) {
	// Four rows to find two runs with a rate: a run whose golden questions name no
	// expected citation has none, and a table where the two newest runs are both
	// unjudgeable is a real state (an eval set that was edited), not an impossible one.
	runs, err := s.Store.CompletedDatasetTrialRuns(ctx, tenantID, datasetID, 4)
	if err != nil {
		return nil, fmt.Errorf("load dataset trial runs: %w", err)
	}
	evidence := &model.DocumentGateRetrievalEvidence{}
	for _, run := range runs {
		if evidence.Newer != nil && evidence.Older != nil {
			break
		}
		reduced, err := s.gateRetrievalRun(ctx, tenantID, run)
		if err != nil {
			return nil, err
		}
		if reduced == nil {
			// No judgeable case: skipping it keeps "not judgeable" out of the comparison
			// instead of entering it as a 0%, and the two runs that remain are still
			// consecutive in the completed-run order.
			continue
		}
		if evidence.Newer == nil {
			evidence.Newer = reduced
			continue
		}
		evidence.Older = reduced
	}
	return evidence, nil
}

// gateRetrievalRun is one run's contribution: a start time (the "did it exercise this
// revision" question) and a judged hit count. `Newer` stays nil when the run judged no
// case, and the model reads that as "there is no rate here" rather than as a zero.
func (s *Service) gateRetrievalRun(ctx context.Context, tenantID string, run model.TrialRun) (*model.DocumentGateRetrievalRun, error) {
	results, err := s.Store.ListTrialCaseResults(ctx, tenantID, run.ID)
	if err != nil {
		return nil, fmt.Errorf("load trial case results for run %s: %w", run.ID, err)
	}
	hits, judged := trialRunHitRate(results)
	if judged == 0 {
		return nil, nil
	}
	started := run.CreatedAt
	if run.StartedAt != nil {
		started = *run.StartedAt
	}
	return &model.DocumentGateRetrievalRun{
		ID: run.ID, Hits: hits, Cases: judged,
		StartedAt:   started,
		EvalSetHash: run.EvalSetHash,
	}, nil
}

// trialRunHitRate counts the judged cases and the ones that hit, mirroring
// `buildTrialSummary`: `hit_at_k` is 1/0 and nil means "not judgeable". It is a second
// reader of the same column rather than a call into the summary builder because the
// summary is a JSON projection built for a different question ("what does this run
// say"), and the gate needs only the two integers.
func trialRunHitRate(results []model.TrialCaseResult) (hits, judged int) {
	for _, row := range results {
		if row.HitAtK == nil {
			continue
		}
		judged++
		hits += *row.HitAtK
	}
	return hits, judged
}

// publicationVerdict is the IO half for a single revision (the publish path).
func (s *Service) publicationVerdict(ctx context.Context, tenantID, datasetID string, version *model.DocumentVersion) (publicationVerdict, error) {
	evidence, err := s.publicationEvidence(ctx, tenantID, datasetID)
	if err != nil {
		return publicationVerdict{}, err
	}
	return publicationVerdictFor(version, evidence), nil
}

// publicationOverrideVerdict is the gate re-run behind an approval. It drops
// exactly the reason the human is approving (`needs_review`) and keeps every other
// rule: the ACL may have gone stale while the row waited, and "a reviewer said yes"
// is not evidence that the revision's permissions can be proven. Dropping the
// approved reason through `PublishBlockedReasonOverridable` (rather than a second
// list of "things approval fixes") is what keeps the approve button and the reason
// set from disagreeing.
//
// Discharging `needs_review` is not a statement about the revision's content, so the
// function does not stop at the decision: it re-runs the whole verdict on the row as
// it is now (fresh ACL projection, fresh diff) and drops only the approved reason.
// The structural gate is part of that verdict at every stage where the pipeline says
// the parse is done — including `needs_review`, which is exactly the stage an
// approval is granted against (see `publicationVerdictFor`). That is why there is no
// second gate check here: a refusal the approval cannot overcome reaches this
// function as a non-overridable reason, and one it can overcome is, by definition,
// the one being approved.
func (s *Service) publicationOverrideVerdict(ctx context.Context, tenantID, datasetID string, version *model.DocumentVersion) (publicationVerdict, error) {
	verdict, err := s.publicationVerdict(ctx, tenantID, datasetID, version)
	if err != nil {
		return publicationVerdict{}, err
	}
	if model.PublishBlockedReasonOverridable(verdict.Reason) {
		return publicationVerdict{}, nil
	}
	return verdict, nil
}

// ListPublishQueue answers "what is waiting to publish in this dataset".
//
// Cost is proportional to the queue, not to the dataset's history: one query for
// the draft revisions, one for their logical document names, one for the open
// intents, and one bundle of dataset-level gate evidence (ACL projections,
// classification, the two newest retrieval runs) shared by every row. Paging happens in Go over the
// already-filtered queue because the dataset bounds the queue and the totals must
// be computed before the filter — a SQL LIMIT with the wrong offset would make the
// counters disagree with the rows on the same screen.
func (s *Service) ListPublishQueue(ctx context.Context, tenantID, datasetID string, query PublishQueueQuery, page, pageSize int, actorIDs ...string) (*PublishQueue, error) {
	// Not trimmed: the handler does not trim either, and `" newest_first"` is a caller
	// that built the query string wrong. Quietly accepting it would let that caller keep
	// the bug and see a screen that is right for the wrong reason.
	order := query.Order
	if order == "" {
		order = model.PublishQueueOrderOldestFirst
	}
	if !model.IsPublishQueueOrder(order) {
		return nil, httperr.BadRequest(40090, "unknown publish queue order: "+order)
	}
	dataset, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	if err := s.enforceBusinessDatasetIDDataScope(ctx, tenantID, knowledgeOpsActorID(actorIDs), dataset.ID); err != nil {
		return nil, err
	}
	versions, err := s.Store.ListDraftDocumentVersionsByDataset(ctx, tenantID, dataset.ID)
	if err != nil {
		return nil, err
	}
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 200 {
		pageSize = 20
	}
	queue := &PublishQueue{Items: []PublishQueueItem{}}
	if len(versions) == 0 {
		return queue, nil
	}
	documentIDs := make([]string, 0, len(versions))
	seenDocument := make(map[string]bool, len(versions))
	for _, version := range versions {
		if !seenDocument[version.LogicalDocumentID] {
			seenDocument[version.LogicalDocumentID] = true
			documentIDs = append(documentIDs, version.LogicalDocumentID)
		}
	}
	names, err := s.logicalDocumentNames(ctx, tenantID, documentIDs)
	if err != nil {
		return nil, err
	}
	intents, err := s.Store.ListOpenVersionPublishAttempts(ctx, tenantID, documentIDs)
	if err != nil {
		return nil, err
	}
	evidence, err := s.publicationEvidence(ctx, tenantID, dataset.ID)
	if err != nil {
		return nil, err
	}
	filtered := make([]PublishQueueItem, 0, len(versions))
	for index := range versions {
		version := versions[index]
		verdict := publicationVerdictFor(&version, evidence)
		intent, hasIntent := intents[version.LogicalDocumentID]
		item := PublishQueueItem{
			DocumentVersion: version,
			DocumentName:    names[version.LogicalDocumentID],
			Blocked:         verdict.Blocked,
			BlockedReason:   verdict.Reason,
			BlockedDetail:   verdict.Detail,
			CanPublish:      !verdict.Blocked,
			StageMoving:     model.DocumentStageIsMoving(version.ProcessingStage),
		}
		if hasIntent {
			item.PublishIntentID = intent.ID
			item.PublishIntentBy = intent.RequestedBy
			// M1/N-02: a `rollback` attempt waiting in this queue is not a first
			// publication, and the approver has to see that before saying yes — the two
			// take different paths through `publishDocumentVersion`, and approving the
			// wrong one silently publishes the old revision as if it were new.
			item.IntentKind = intent.IntentKind()
		}
		if intent.State == model.VersionPublishBlocked {
			item.CanDecide = model.PublishBlockedReasonOverridable(intent.BlockedReason)
			if !item.CanDecide {
				item.DecideRefusalMsg = "this refusal is settled by the work, not by an approval: " + intent.BlockedReason
			}
		}
		item.Diff = storedPublishQueueDiff(&item.DocumentVersion)
		if report := publicationGateReport(&item.DocumentVersion, evidence); len(report.Checks) > 0 {
			item.Gate = &report
			// Counted from the same report the row renders, in the same closed-set
			// order, so the filter and the twelve lines cannot disagree about who is
			// waiting on what.
			item.GateWaits = report.Waits()
		}
		item.ProductStatus = item.ProjectProductStatus(verdict.Blocked)
		item.ProductBlockedReason = ""
		if verdict.Blocked {
			item.ProductBlockedReason = verdict.Reason
		}
		// doc/376: the queue embeds the whole revision, so it would otherwise carry the
		// column with an empty status and a panel would print "not reported". The approver
		// is one of the two readers who ask "can I re-read the original" before saying yes,
		// and the answer is a stat, not a promise.
		item.ContentSnapshotStatus = s.documentSnapshotStatus(&item.DocumentVersion)

		queue.Totals.Total++
		if verdict.Blocked {
			queue.Totals.Blocked++
			if model.PublishBlockedReasonOverridable(verdict.Reason) || (hasIntent && item.CanDecide) {
				queue.Totals.Decisions++
			}
		} else {
			queue.Totals.Ready++
		}
		if !publishQueueMatches(item, query.Filter) {
			continue
		}
		filtered = append(filtered, item)
	}
	// The order belongs here, between "which rows" and "which window": sorting after
	// the slice would give each page its own private order, and the union of two pages
	// would then contain one row twice and miss another (doc/377).
	sortPublishQueueItems(filtered, order)
	start := (page - 1) * pageSize
	if start > len(filtered) {
		start = len(filtered)
	}
	end := start + pageSize
	if end > len(filtered) {
		end = len(filtered)
	}
	queue.Items = filtered[start:end]
	return queue, nil
}

// sortPublishQueueItems puts the filtered queue in the order the caller asked for.
//
// Every order ends with the same tie-break on `id`: `created_at` is a second, two
// uploads in one second are ordinary, and an order that is not total is an order
// whose page boundary depends on the sort implementation. `document_name`
// compares case-insensitively for the same reason a person does: byte order puts
// every capitalised name before every lower-case one, which reads as alphabetical
// only by accident.
//
// The `id` tie-break is a second declaration of an order the draft read already
// returns (`ListDraftDocumentVersionsByDataset`: `created_at ASC, id ASC`), so
// today no test can tell it apart from `return false` — the mutation is
// equivalent, and doc/377 §7 records it that way rather than manufacturing a
// fixture that pretends otherwise. It stays because the contract is this
// function's, not SQL's: `sort.SliceStable` is stable only while the input is
// already in the intended order, and that is a property of a query in another
// package that the queue's paging silently depends on.
func sortPublishQueueItems(items []PublishQueueItem, order string) {
	sort.SliceStable(items, func(i, j int) bool {
		left, right := &items[i], &items[j]
		switch order {
		case model.PublishQueueOrderNewestFirst:
			if !left.CreatedAt.Equal(right.CreatedAt) {
				return left.CreatedAt.After(right.CreatedAt)
			}
		case model.PublishQueueOrderDocumentName:
			leftName := strings.ToLower(left.DocumentName)
			rightName := strings.ToLower(right.DocumentName)
			if leftName != rightName {
				return leftName < rightName
			}
			if !left.CreatedAt.Equal(right.CreatedAt) {
				return left.CreatedAt.Before(right.CreatedAt)
			}
		default: // model.PublishQueueOrderOldestFirst
			if !left.CreatedAt.Equal(right.CreatedAt) {
				return left.CreatedAt.Before(right.CreatedAt)
			}
		}
		return left.ID < right.ID
	})
}

// storedPublishQueueDiff parses the revision's stored summary and drops anything
// that is not provably about that revision. A malformed column yields nil (the
// panel then shows "diff unavailable") instead of failing the queue read: one bad
// row must not blind the operator to the other ninety-nine.
func storedPublishQueueDiff(version *model.DocumentVersion) *model.DocumentDiffSummary {
	summary, err := model.ParseDocumentDiffSummary(version.DiffSummaryJSON)
	if err != nil || !summary.DocumentDiffCoversVersion(version.ID) {
		return nil
	}
	return summary
}

func publishQueueMatches(item PublishQueueItem, filter PublishQueueFilter) bool {
	if filter.Blocked != nil && item.Blocked != *filter.Blocked {
		return false
	}
	if filter.Stage != "" && item.ProcessingStage != filter.Stage {
		return false
	}
	if filter.Reason != "" && item.BlockedReason != filter.Reason {
		return false
	}
	// A row with no report waits on nothing: "not read" is not "measured and clean",
	// and the filter asks the first question, not the second.
	if filter.WaitOn != "" && (item.Gate == nil || !item.Gate.WaitsOn(filter.WaitOn)) {
		return false
	}
	return true
}

// logicalDocumentNames reads the names for a set of logical documents in one
// query. The queue needs a label, and a per-row lookup would make the panel's cost
// grow with the queue (the same N+1 the dataset projection already avoids).
func (s *Service) logicalDocumentNames(ctx context.Context, tenantID string, documentIDs []string) (map[string]string, error) {
	names := make(map[string]string, len(documentIDs))
	if len(documentIDs) == 0 {
		return names, nil
	}
	rows, err := s.Store.ListLogicalDocumentsByIDs(ctx, tenantID, documentIDs)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		names[row.ID] = row.Name
	}
	return names, nil
}

// RequestDocumentVersionPublish is the only publish entry point that can record a
// blocked intent. It is what `POST /logical-documents/:id/supersede` and
// `POST /logical-documents/:id/publish-intents` call, so there is exactly one
// place where "the gate refused" is decided and exactly one place that writes the
// intent row — the P1a review's rule against a second publish path.
func (s *Service) RequestDocumentVersionPublish(ctx context.Context, tenantID, userID, logicalDocumentID string, input SupersedeDocumentVersionInput) (*PublishOutcome, error) {
	return s.requestDocumentVersionPublish(ctx, tenantID, userID, logicalDocumentID, input, publishRequest{kind: model.VersionPublishKindPublish})
}

// publishRequest is what the caller asked for, as opposed to what the revision is.
//
// It travels with the request into the blocked-intent row so that whoever approves it
// later performs the same publish (see `VersionPublishKinds`): a rollback approved from
// the queue must rebind `effective_from` and clear `superseded_at`, exactly like a
// restore, or the library would end up saying "old revision online" while the engine
// still serves the new one. The citation fields travel with it for the same reason —
// they are the evidence the request was accepted on, and the approval has to be able to
// check that the evidence has not moved under it.
type publishRequest struct {
	kind                  string
	citations             int64
	citationsAcknowledged bool
}

// requestDocumentVersionPublish is the gate itself, parameterised by what was asked for.
// Every write path goes through here: an ordinary publish, a rollback from the revision
// timeline, and the approval that settles a blocked intent.
func (s *Service) requestDocumentVersionPublish(ctx context.Context, tenantID, userID, logicalDocumentID string, input SupersedeDocumentVersionInput, request publishRequest) (*PublishOutcome, error) {
	reason := strings.TrimSpace(input.Reason)
	if reason == "" || len(reason) > 512 {
		return nil, httperr.BadRequest(40090, "reason must contain 1 to 512 characters")
	}
	logical, err := s.GetLogicalDocument(ctx, tenantID, logicalDocumentID)
	if err != nil {
		return nil, err
	}
	datasetLink, err := s.Store.GetDatasetLink(ctx, tenantID, logical.DatasetID)
	if err != nil {
		return nil, err
	}
	if datasetLink == nil {
		return nil, httperr.NotFound("dataset not found")
	}
	open, err := s.Store.GetOpenVersionPublishAttempt(ctx, tenantID, logical.ID)
	if err != nil {
		return nil, err
	}
	if open != nil {
		if open.State == model.VersionPublishBlocked && open.NewVersionID == input.VersionID {
			// Idempotent: the same request repeated returns the same recorded intent
			// instead of a second row (the partial unique index would refuse it
			// anyway) and instead of a 409 that reads like "someone else is here".
			return &PublishOutcome{Intent: open}, nil
		}
		return nil, httperr.New(409, 40997, "a publish intent is already open for this document")
	}
	version, err := s.Store.GetDocumentVersion(ctx, tenantID, input.VersionID)
	if err != nil {
		return nil, err
	}
	if version == nil || version.LogicalDocumentID != logical.ID {
		return nil, httperr.NotFound("document version not found")
	}
	if version.Status != model.DocumentVersionDraft && version.Status != model.DocumentVersionSuperseded {
		return nil, httperr.New(409, 40995, "document version transition is not allowed")
	}
	// The diff is computed before the verdict so that a blocked intent already
	// carries the evidence its approver will read (doc/306 §8.3). An unreadable
	// engine is recorded inside the summary, not returned: the request itself must
	// survive a provider outage — losing the request would also lose the record that
	// someone asked.
	previous, err := s.documentDiffBaseline(ctx, tenantID, logical.ID, version.ID)
	if err != nil {
		return nil, err
	}
	if _, err := s.refreshDocumentDiff(ctx, datasetLink.RAGFlowDatasetID, previous, version, time.Now().UTC()); err != nil {
		return nil, err
	}
	verdict, err := s.publicationVerdict(ctx, tenantID, logical.DatasetID, version)
	if err != nil {
		return nil, err
	}
	if verdict.Blocked {
		return s.recordBlockedPublishIntent(ctx, tenantID, userID, logical, version, verdict, reason, request)
	}
	published, err := s.publishDocumentVersion(ctx, tenantID, userID, logicalDocumentID, input, request.kind, "")
	if err != nil {
		return nil, err
	}
	return &PublishOutcome{Published: published}, nil
}

// recordBlockedPublishIntent writes the intent row and the audit entry, then
// returns it. It deliberately does not touch the revision: a refusal that changed
// the revision's status would make "the operator asked" indistinguishable from
// "the revision moved", and the queue is a queue of requests, not of states.
func (s *Service) recordBlockedPublishIntent(
	ctx context.Context,
	tenantID, userID string,
	logical *model.LogicalDocument,
	version *model.DocumentVersion,
	verdict publicationVerdict,
	reason string,
	request publishRequest,
) (*PublishOutcome, error) {
	now := time.Now().UTC()
	attempt := &model.VersionPublishAttempt{
		ID: id.New(), TenantID: tenantID, LogicalDocumentID: logical.ID,
		NewVersionID: version.ID, State: model.VersionPublishBlocked,
		SourceStatus:  version.Status,
		BlockedReason: verdict.Reason, BlockedDetail: truncatePublishError(fmt.Errorf("%s", verdict.Detail)),
		RequestedBy: userID, CreatedAt: now, UpdatedAt: now,
		Kind: request.kind, Citations: request.citations, CitationsAcknowledged: request.citationsAcknowledged,
	}
	err := s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		if err := tx.CreateVersionPublishAttempt(ctx, attempt); err != nil {
			return err
		}
		return tx.CreateAudit(ctx, &model.AuditLog{
			ID: id.New(), TenantID: tenantID, ActorTenantID: tenantID, TargetTenantID: tenantID,
			UserID: userID, Action: publishKindAuditAction(request.kind) + ".blocked", Resource: "document-version",
			ResourceID: version.ID, At: now,
			DetailJSON: encodeAuditDetail(map[string]interface{}{
				"logical_document_id": logical.ID, "version": version.Version,
				"publish_attempt_id": attempt.ID, "blocked_reason": verdict.Reason,
				"blocked_detail": verdict.Detail, "reason": reason,
				"intent_kind": request.kind, "citations": request.citations,
			}),
			Result: "BLOCKED", AuthorizationDecision: "ALLOW", AuthorizationPolicyVersion: "explicit-rbac-v1",
		})
	})
	if err != nil {
		// Two callers may race for the same document; the partial unique index makes
		// the loser's insert fail, and the loser's honest answer is the winner's row.
		if existing, readErr := s.Store.GetOpenVersionPublishAttempt(ctx, tenantID, logical.ID); readErr == nil && existing != nil {
			return &PublishOutcome{Intent: existing}, nil
		}
		return nil, err
	}
	return &PublishOutcome{Intent: attempt}, nil
}

// DecidePublishIntent settles a blocked intent.
//
// Approve is allowed only when the recorded reason is one a human can settle
// (`needs_review`), and only after the gate is re-evaluated: the ACL may have gone
// stale while the row sat in the queue, and re-reading costs one query while
// publishing an unanswerable revision costs a retrieval incident.
func (s *Service) DecidePublishIntent(ctx context.Context, tenantID, userID, logicalDocumentID, intentID string, input PublishIntentDecisionInput) (*PublishIntentDecision, error) {
	decision := strings.ToLower(strings.TrimSpace(input.Decision))
	reason := strings.TrimSpace(input.Reason)
	if !isPublishDecision(decision) {
		return nil, httperr.BadRequest(40090, "decision must be approve or reject")
	}
	if reason == "" || len(reason) > 512 {
		return nil, httperr.BadRequest(40090, "reason must contain 1 to 512 characters")
	}
	logical, err := s.GetLogicalDocument(ctx, tenantID, logicalDocumentID)
	if err != nil {
		return nil, err
	}
	intent, err := s.Store.GetVersionPublishAttempt(ctx, tenantID, strings.TrimSpace(intentID))
	if err != nil {
		return nil, err
	}
	if intent == nil || intent.LogicalDocumentID != logical.ID {
		return nil, httperr.NotFound("publish intent not found")
	}
	if intent.State != model.VersionPublishBlocked {
		return nil, httperr.New(409, httperr.CodePublishIntentNotOpen, "this publish intent is not blocked; there is nothing to decide")
	}
	now := time.Now().UTC()
	kind := intent.IntentKind()
	if decision == PublishDecisionReject {
		if err := s.closePublishIntent(ctx, tenantID, userID, intent, model.VersionPublishFailed,
			"rejected by "+userID+": "+reason, publishKindAuditAction(kind)+".rejected", now); err != nil {
			return nil, err
		}
		intent.State = model.VersionPublishFailed
		intent.DecidedBy = userID
		intent.DecidedAt = &now
		return &PublishIntentDecision{Decision: decision, Intent: *intent}, nil
	}
	if !model.PublishBlockedReasonOverridable(intent.BlockedReason) {
		return nil, httperr.New(409, httperr.CodePublishIntentBlocked, "this refusal cannot be overridden by a decision: "+intent.BlockedReason)
	}
	version, err := s.Store.GetDocumentVersion(ctx, tenantID, intent.NewVersionID)
	if err != nil {
		return nil, err
	}
	if version == nil {
		return nil, httperr.NotFound("document version not found")
	}
	// Approval is the one place a human is asked to act on what changed, so it is
	// the one place a missing diff is fatal (doc/306 §8.3: the stored diff is the
	// approval's evidence). It is recomputed here rather than read back: see
	// approvalDocumentDiff for why a stored preview is not evidence.
	datasetLink, err := s.Store.GetDatasetLink(ctx, tenantID, logical.DatasetID)
	if err != nil {
		return nil, err
	}
	if datasetLink == nil {
		return nil, httperr.NotFound("dataset not found")
	}
	previous, err := s.documentDiffBaseline(ctx, tenantID, logical.ID, version.ID)
	if err != nil {
		return nil, err
	}
	diff, err := s.approvalDocumentDiff(ctx, datasetLink.RAGFlowDatasetID, previous, version, now)
	if err != nil {
		return nil, err
	}
	if !diff.DocumentDiffUsable(version.ID) {
		return nil, refuseApprovalWithoutDiff(diff)
	}
	verdict, err := s.publicationOverrideVerdict(ctx, tenantID, logical.DatasetID, version)
	if err != nil {
		return nil, err
	}
	if verdict.Blocked {
		return nil, httperr.New(409, httperr.CodePublishIntentBlocked, "the revision is still blocked: "+verdict.Reason)
	}
	// The gate the approver is handed must carry the same permission row the verdict
	// above already enforced, so its projections are read once more here rather than
	// reported as `skipped`: a decision response that says "ACL not checked" while the
	// endpoint enforced it would teach the reader to distrust both.
	evidence, err := s.publicationEvidence(ctx, tenantID, logical.DatasetID)
	if err != nil {
		return nil, err
	}
	gate := publicationGateReport(version, evidence)
	// A rollback waiting in the queue must still be safe to approve days later: the
	// citation reading it was accepted on is re-taken against *this* revision before the
	// old one goes offline, and a count that grew since then is a stale confirmation, not
	// a licence. Rejecting, publishing a first revision, and every other kind skip this —
	// only a rollback retires a revision people may already be quoting.
	if kind == model.VersionPublishKindRollback {
		// The revision going offline cannot have changed while this intent waited: an open
		// intent is the document's publish lock (the partial unique index allows one, and
		// every publish refuses while it exists). So this re-asks the requester's own
		// question, and "the count grew" means new answers started quoting a revision the
		// operator agreed to retire at a smaller number — a stale confirmation, refused with
		// 41201 so they re-read it instead of this path widening the waiver.
		active, err := s.Store.GetActiveDocumentVersion(ctx, tenantID, logical.ID)
		if err != nil {
			return nil, err
		}
		if active != nil {
			if err := s.rollbackCitationRefusal(ctx, tenantID, active, intent.Citations, intent.CitationsAcknowledged); err != nil {
				return nil, err
			}
		}
	}
	if err := s.closePublishIntent(ctx, tenantID, userID, intent, model.VersionPublishFailed,
		"approved by "+userID+": "+reason, publishKindAuditAction(kind)+".approved", now); err != nil {
		return nil, err
	}
	published, err := s.publishDocumentVersion(ctx, tenantID, userID, logical.ID, SupersedeDocumentVersionInput{
		VersionID: intent.NewVersionID,
		Reason:    "approved publish intent " + intent.ID + ": " + reason,
	}, kind, intent.ID)
	if err != nil {
		return nil, err
	}
	intent.State = model.VersionPublishFailed
	intent.DecidedBy = userID
	intent.DecidedAt = &now
	return &PublishIntentDecision{Decision: decision, Intent: *intent, Published: published, Diff: diff, Gate: &gate}, nil
}

// closePublishIntent clears the block and records the decision in one transaction.
// `blocked_reason` must be empty afterwards: the partial unique index reads it via
// `state`, and a closed intent must not keep a document's publish path blocked.
func (s *Service) closePublishIntent(
	ctx context.Context,
	tenantID, userID string,
	intent *model.VersionPublishAttempt,
	state, lastError, action string,
	now time.Time,
) error {
	intent.State = state
	intent.BlockedReason = ""
	intent.BlockedDetail = ""
	intent.LastError = truncatePublishError(fmt.Errorf("%s", lastError))
	intent.DecidedBy = userID
	intent.DecidedAt = &now
	intent.UpdatedAt = now
	return s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		if err := tx.UpdateVersionPublishAttempt(ctx, intent); err != nil {
			return err
		}
		return tx.CreateAudit(ctx, &model.AuditLog{
			ID: id.New(), TenantID: tenantID, ActorTenantID: tenantID, TargetTenantID: tenantID,
			UserID: userID, Action: action, Resource: "document-version",
			ResourceID: intent.NewVersionID, At: now,
			DetailJSON: encodeAuditDetail(map[string]interface{}{
				"logical_document_id": intent.LogicalDocumentID,
				"publish_attempt_id":  intent.ID, "decision": action, "reason": lastError,
			}),
			Result: "SUCCESS", AuthorizationDecision: "ALLOW", AuthorizationPolicyVersion: "explicit-rbac-v1",
		})
	})
}

func isPublishDecision(value string) bool {
	for _, candidate := range PublishDecisions() {
		if candidate == value {
			return true
		}
	}
	return false
}

// publishKindAuditAction maps a request kind onto its audit verb
// (`document_version.publish` / `.rollback` / `.restore`).
//
// One mapping, read by the publish path, the blocked-intent writer and the decision
// path, because the audit trail's whole value here is that "who asked for this and what
// did they ask for" stays one sentence. The derived verbs the reconciler and the
// approval add (`.reconciled`, `.approved`, `.blocked`, `.rejected`) are suffixes on
// this, not a second vocabulary.
func publishKindAuditAction(kind string) string {
	return "document_version." + kind
}

// rollbackCitationRefusal is the shared half of N-02's citation gate: it re-reads how
// many saved answers point at the revision about to go offline and refuses when the
// confirmation no longer covers that number.
//
// It is called twice on purpose — once by the timeline rollback that takes the operator's
// confirmation, once by the approval that settles a blocked rollback days later. The
// second call is what makes the confirmation a fact about the moment instead of a claim
// about a moment: citations accumulate while a request waits, and "I confirmed 3" must
// not authorise retiring a revision that 40 answers now quote.
func (s *Service) rollbackCitationRefusal(ctx context.Context, tenantID string, version *model.DocumentVersion, surveyed int64, acknowledged bool) error {
	citations, err := s.revisionCitationCount(ctx, tenantID, version)
	if err != nil {
		return err
	}
	if citedRevisionRemovalAcknowledged(citations, surveyed, acknowledged) {
		return nil
	}
	return httperr.New(409, httperr.CodeDocumentRollbackCitationsUnacknowledged, fmt.Sprintf(
		"revision %d is still cited by %d saved answers; re-read the count and confirm the rollback",
		version.Version, citations,
	))
}

// citedRevisionRemovalAcknowledged decides whether a confirmed rollback may proceed, as a
// pure function so the rule is testable without a database.
//
// The acknowledgement is about a *number the operator saw*, not about the revision: a
// count that has since grown means someone cited something the operator never agreed to
// take away, so the confirmation is stale and has to be asked again. A count that shrank
// is covered — the operator accepted more than what is there now. Treating `acknowledged`
// alone as the licence would make the checkbox a permanent waiver for that revision.
//
// Zero citations is the one case that needs no confirmation: the dialog had nothing to
// warn about, so demanding a checkbox nobody was shown would turn an honest API client's
// request into a 41201 with no action that could satisfy it.
func citedRevisionRemovalAcknowledged(citations, surveyed int64, acknowledged bool) bool {
	return citations == 0 || (acknowledged && citations <= surveyed)
}
