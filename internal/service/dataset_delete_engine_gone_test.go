package service

// Deleting a dataset whose engine copy is already gone.
//
// The engine refuses `DELETE /datasets` with an id it does not hold by answering HTTP 200 +
// envelope code 403 (`Permission denied`) — the same answer it gives for another tenant's
// id. Treating that as a failed delete makes the local shadow row permanent: every retry
// gets the same refusal, the freshness panel keeps listing a dataset nothing can list
// documents for, and the only way out is SQL. That is what 151 looked like after the
// deployment was repointed at the v1.1.0 engine (doc/409 T20): 33 of 44 datasets addressed
// the old engine and none of them could be deleted.
//
// The tolerance is narrow on purpose — only the two "this id is not in your tenant" answers
// (`ErrResourceGone`). An unreachable or refusing engine must still fail the call and leave
// the row alone, because then the local record is the only remaining pointer to a library
// that may well still exist.

import (
	"context"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// datasetDeleteFailingClient is the real client with the one method this file cares about
// redirected (agent_test.go has the DeleteAgent twin; the two stay apart so neither file's
// helper grows a method the other's subject does not need).
type datasetDeleteFailingClient struct {
	ragflow.Client
	err error
}

func (c *datasetDeleteFailingClient) DeleteDataset(context.Context, string) error { return c.err }

// linkExists reports whether a local dataset link is still there.
func linkExists(t *testing.T, f *dedupeFixture, datasetID string) bool {
	t.Helper()
	links, err := f.svc.Store.ListByTenant(context.Background(), f.conn.TenantID, repository.DatasetFilter{})
	if err != nil {
		t.Fatalf("list links: %v", err)
	}
	for _, link := range links {
		if link.ID == datasetID {
			return true
		}
	}
	return false
}

func TestDeleteDatasetDropsTheShadowWhenTheEngineAlreadyLostIt(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()
	f.scan(t)
	if len(openEventsFor(t, f, f.conn.TargetDatasetID)) == 0 {
		t.Fatal("fixture produced no open change event: nothing to prove")
	}

	f.svc.RAGFlow = &datasetDeleteFailingClient{
		Client: f.svc.RAGFlow,
		err:    &ragflow.Error{Type: ragflow.ErrorTypeBusiness, HTTPStatus: 200, Code: 403, Message: "Permission denied"},
	}

	outcome, err := f.svc.DeleteDataset(ctx, f.conn.TenantID, f.conn.TargetDatasetID)
	if err != nil {
		t.Fatalf("delete of a dataset the engine no longer holds must succeed locally, got %v", err)
	}
	if !outcome.EngineRefused || outcome.EngineMessage == "" {
		t.Fatalf("the outcome must record the engine's refusal verbatim for the audit: %+v", outcome)
	}
	if linkExists(t, f, f.conn.TargetDatasetID) {
		t.Fatal("the shadow row survived the delete: it can never be removed by retrying")
	}
	if open := openEventsFor(t, f, f.conn.TargetDatasetID); len(open) != 0 {
		t.Fatalf("left %d open event(s) behind, e.g. %s", len(open), open[0].ID)
	}
}

func TestDeleteDatasetKeepsTheShadowWhenTheEngineIsUnreachable(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()
	f.scan(t)

	f.svc.RAGFlow = &datasetDeleteFailingClient{
		Client: f.svc.RAGFlow,
		err:    &ragflow.Error{Type: ragflow.ErrorTypeTransport, HTTPStatus: 502, Message: "bad gateway"},
	}

	_, err := f.svc.DeleteDataset(ctx, f.conn.TenantID, f.conn.TargetDatasetID)
	if err == nil {
		t.Fatal("a broken engine must not be read as \"the dataset is gone\"")
	}
	if !linkExists(t, f, f.conn.TargetDatasetID) {
		t.Fatal("the local link was dropped on an engine outage: the only pointer to the library is gone")
	}
	if open := openEventsFor(t, f, f.conn.TargetDatasetID); len(open) == 0 {
		t.Fatal("an unfinished dataset must keep its events: nothing was actually deleted")
	}
	// The closed reasons stay a closed set: no event may end up `dismissed` on a failed path.
	events, listErr := f.svc.Store.ListChangeEvents(ctx, f.conn.TenantID, f.conn.TargetDatasetID,
		[]string{model.ChangeEventIgnored}, 100)
	if listErr != nil {
		t.Fatalf("list ignored events: %v", listErr)
	}
	if len(events) != 0 {
		t.Fatalf("a failed delete closed %d event(s): %s", len(events), events[0].ID)
	}
}
