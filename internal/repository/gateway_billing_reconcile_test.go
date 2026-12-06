package repository

// doc/400 §5 + 审查：对账跑完之后，「请求维度」的那两个数字必须能从行上读回来。
//
// 这一条针对的是一类具体的漏：`gatewayBillingOutcome` 里算出了
// `QuotaExpectedRequests/QuotaActualRequests`，服务把它们填进了 `run` 结构体，
// 而 `FinishGatewayBillingReconcileRun` 的 `Updates` 里没有这两列——于是模型有字段、
// 服务有赋值、WARN 有数字，行上永远是 0。判据只能是「写进去再读回来」。

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/db/dbtest"
	"github.com/ragflow-x/ragflow-x/internal/model"
)

func newGatewayBillingStore(t *testing.T) Store {
	t.Helper()
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: dbtest.SQLiteDSN(t, "gateway-billing.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatal(err)
	}
	store := NewStore(gdb)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestFinishingAReconcileRunStoresBothDimensionsItMeasured(t *testing.T) {
	store := newGatewayBillingStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	run := &model.GatewayBillingReconcileRun{
		ID: "run-both-dimensions", TenantID: "t1", Day: "2026-12-06",
		Status: model.GatewayBillingReconcileRunning, StartedAt: now, CreatedAt: now,
	}
	created, err := store.CreateGatewayBillingReconcileRunIfAbsent(ctx, run)
	if err != nil || !created {
		t.Fatalf("create run: created=%v err=%v", created, err)
	}

	// Tokens agree (900 = 900) and requests do not (3 settled vs 1 counted): the case
	// a token-only reader calls "settled". Both pairs must survive the write.
	run.Status = model.GatewayBillingReconcileCompleted
	run.Checked = 4
	run.Findings = 1
	run.QuotaDriftBuckets = 1
	run.QuotaExpectedTokens = 900
	run.QuotaActualTokens = 900
	run.QuotaExpectedRequests = 3
	run.QuotaActualRequests = 1
	finished := now
	run.FinishedAt = &finished
	if err := store.FinishGatewayBillingReconcileRun(ctx, run); err != nil {
		t.Fatal(err)
	}

	read, err := store.GetGatewayBillingReconcileRunByDay(ctx, "t1", "2026-12-06")
	if err != nil {
		t.Fatal(err)
	}
	if read.QuotaExpectedTokens != 900 || read.QuotaActualTokens != 900 {
		t.Fatalf("token pair was not stored: %d/%d", read.QuotaExpectedTokens, read.QuotaActualTokens)
	}
	if read.QuotaExpectedRequests != 3 || read.QuotaActualRequests != 1 {
		t.Fatalf("request pair was not stored: settled=%d counted=%d (a run that measured the request dimension must say so)",
			read.QuotaExpectedRequests, read.QuotaActualRequests)
	}
	if read.Findings != 1 || read.QuotaDriftBuckets != 1 {
		t.Fatalf("drift counters were not stored: findings=%d buckets=%d", read.Findings, read.QuotaDriftBuckets)
	}
}
