package service

// ScenarioID: SC-306-P1B (doc/383 — "may this row still change while I look at it")
//
// The console's queue is re-read on a timer, and the timer is the one thing on that
// screen that can be wrong without looking wrong: a queue that stops refreshing shows
// the same rows forever (the operator concludes nothing is happening), and a queue that
// never stops refreshing sends a request every few seconds against a page nobody is
// acting on. Neither half can be tested from the panel, because both look like a list.
//
// So the decision travels on the row. `stage_moving` is a *reading* — the same rule that
// makes `can_decide` a reading — computed on the server from
// `model.DocumentStageIsMoving`. These cases pin it end to end (stage column → queue
// row), including the answer that is easiest to get wrong: a revision with **no** stage,
// which must not be reported as moving, because "we do not know" would then cost a
// request every five seconds for as long as the page is open.

import (
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// stageQueue reads the queue of the three-revision fixture after stamping one stage per
// document, and returns `document name -> stage_moving`.
func stageQueue(t *testing.T, stages map[string]string) map[string]bool {
	t.Helper()
	svc, ctx, tenant, dataset, rows := stagedQueue(t)
	for _, row := range rows {
		stage, ok := stages[row.name]
		if !ok {
			continue
		}
		row.version.ProcessingStage = stage
		if err := svc.Store.UpdateDocumentVersion(ctx, row.version); err != nil {
			t.Fatalf("stage %s as %q: %v", row.name, stage, err)
		}
	}
	queue, err := svc.ListPublishQueue(ctx, tenant.ID, dataset.ID, PublishQueueQuery{}, 1, 50)
	if err != nil {
		t.Fatalf("read queue: %v", err)
	}
	moving := make(map[string]bool, len(queue.Items))
	for _, item := range queue.Items {
		moving[item.DocumentName] = item.StageMoving
	}
	return moving
}

func TestTheQueueSaysWhichRowsWillMoveByThemselves(t *testing.T) {
	moving := stageQueue(t, map[string]string{
		"Zebra": model.DocumentStageParsing,
		"apple": model.DocumentStageReady,
		"mango": model.DocumentStageNeedsReview,
	})

	if len(moving) != 3 {
		t.Fatalf("queue has %d row(s), want 3: %v", len(moving), moving)
	}
	if !moving["Zebra"] {
		t.Fatalf("a revision at `parsing` is advanced by a worker, but stage_moving says it is not")
	}
	// `ready` waits for a publish click and `needs_review` for a decision: both are
	// settled by a person, so polling them is a request loop with no possible answer.
	if moving["apple"] {
		t.Fatalf("a revision at `ready` moves only when a person acts, but stage_moving says it moves")
	}
	if moving["mango"] {
		t.Fatalf("a revision at `needs_review` moves only when a person acts, but stage_moving says it moves")
	}
}

func TestAQueueRowWithNoStageIsNotClaimedToBeMoving(t *testing.T) {
	// The fixture's three revisions all carry a stage; this one is added with none, the
	// shape a revision written by an older release has. It is a real queue row (it is a
	// draft), so the panel shows it — and it must not be watched.
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	logical, err := svc.CreateLogicalDocument(ctx, tenant.ID, "admin", LogicalDocumentInput{
		DatasetID: dataset.ID, Name: "legacy", SourceURI: "connector:legacy",
	})
	if err != nil {
		t.Fatalf("create logical document: %v", err)
	}
	from := time.Date(2026, 7, 4, 9, 0, 0, 0, time.UTC)
	version, _, err := svc.CreateDocumentVersion(ctx, tenant.ID, logical.ID, "admin", documentVersionInput(
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb1", from, nil,
	))
	if err != nil {
		t.Fatalf("create version: %v", err)
	}
	version.ProcessingStage = ""
	if err := svc.Store.UpdateDocumentVersion(ctx, version); err != nil {
		t.Fatalf("clear stage: %v", err)
	}

	queue, err := svc.ListPublishQueue(ctx, tenant.ID, dataset.ID, PublishQueueQuery{}, 1, 50)
	if err != nil {
		t.Fatalf("read queue: %v", err)
	}
	if len(queue.Items) != 1 {
		t.Fatalf("queue has %d row(s), want the one draft: %v", len(queue.Items), queue.Items)
	}
	if queue.Items[0].StageMoving {
		t.Fatalf("a revision with no stage must not be reported as moving: the pipeline never said it would advance it")
	}
	if queue.Items[0].ProcessingStage != "" {
		t.Fatalf("processor stage = %q, want empty", queue.Items[0].ProcessingStage)
	}
}
