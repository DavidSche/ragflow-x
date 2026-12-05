package handler

// doc/386: `wait_on` is the fourth filter of the same read, and it is validated the
// same way the other three are. The question a console asks with it — "which of these
// rows can I unblock today" — is answered on the server because the queue is paged
// there; a page-local filter would report the work on one page as the work in the queue.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

func TestPublishQueueRefusesAnUnknownWaitOnAndCarriesTheSummary(t *testing.T) {
	fixture := newPublishIntentFixture(t)
	fixture.seedParsedText(t, "Retention is thirty days.")
	fixture.draftVersion(t, "4444444444444444444444444444444444444444444444444444444444444444", model.DocumentStageReady)
	base := "/api/v1/datasets/" + fixture.fixture.dataset + "/publish-queue"

	read := func(query string) service.PublishQueue {
		t.Helper()
		recorder := fixture.fixture.do(t, http.MethodGet, base+query, nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", query, recorder.Code, recorder.Body.String())
		}
		var body struct {
			Data service.PublishQueue `json:"data"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s: %v", query, err)
		}
		return body.Data
	}

	// Every word of the closed set is accepted, and the totals do not move with it — the
	// same denominator rule the other filters follow.
	queue := read("")
	if len(queue.Items) != 1 {
		t.Fatalf("queue = %+v, want one row", queue.Items)
	}
	// And the word reaches the filter the read uses. This has to be read on the filter and
	// not on a page: this fixture's row waits on all three words (the bundle skips three
	// build rows and the unclassified dataset adds a dataset row), so every value keeps it
	// and a handler that validated the parameter and then dropped it would look identical
	// over HTTP while quietly ignoring the screen.
	for _, waitOn := range model.DocumentGateWaits() {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Request = httptest.NewRequest(http.MethodGet, base+"?wait_on="+waitOn, nil)
		parsed, ok := publishQueueFilter(ctx)
		if !ok {
			t.Fatalf("wait_on=%s was refused", waitOn)
		}
		if parsed.WaitOn != waitOn {
			t.Fatalf("wait_on=%s reached the filter as %q", waitOn, parsed.WaitOn)
		}
	}
	// The row carries the summary the filter reads: the panel prints the same three
	// words, and a missing `gate_waits` would be a screen able to filter by a count it
	// cannot show.
	if len(queue.Items[0].GateWaits) == 0 {
		t.Fatalf("the row carries no gate_waits: %+v", queue.Items[0])
	}
	for _, wait := range queue.Items[0].GateWaits {
		if !model.IsDocumentGateWait(wait.WaitOn) || wait.Count <= 0 {
			t.Fatalf("gate_waits = %+v, want closed-set words with positive counts", queue.Items[0].GateWaits)
		}
	}

	// An unknown value is a 400 with the queue's own code, not an empty page: the operator
	// would read "nothing waiting on a release" out of a typo.
	for _, query := range []string{"?wait_on=release", "?wait_on=Dataset", "?wait_on=blocked"} {
		refused := fixture.fixture.do(t, http.MethodGet, base+query, nil)
		if refused.Code != http.StatusBadRequest {
			t.Fatalf("%s: status=%d body=%s", query, refused.Code, refused.Body.String())
		}
		var failure struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal(refused.Body.Bytes(), &failure); err != nil {
			t.Fatalf("decode failure for %s: %v", query, err)
		}
		if failure.Code != 40090 {
			t.Fatalf("%s: code = %d, want 40090", query, failure.Code)
		}
	}
}
