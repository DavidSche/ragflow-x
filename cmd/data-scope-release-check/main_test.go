package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/service"
)

func TestParseOptionsRequiresDSNAndNonExistingReceipt(t *testing.T) {
	var stdout, stderr bytes.Buffer
	t.Setenv("RGX_DATA_SCOPE_RELEASE_DSN", "")
	if _, err := parseOptions(nil, &stdout, &stderr); err == nil {
		t.Fatal("missing --dsn must be rejected")
	}
	t.Setenv("RGX_DATA_SCOPE_RELEASE_DSN", "postgres://example")
	opts, err := parseOptions(nil, &stdout, &stderr)
	if err != nil || opts.dsn != "postgres://example" {
		t.Fatalf("dsn env fallback = %+v, %v", opts, err)
	}
	receipt := filepath.Join(t.TempDir(), "receipt.json")
	if err := os.WriteFile(receipt, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := parseOptions([]string{"--receipt", receipt}, &stdout, &stderr); err == nil || !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Fatalf("existing receipt = %v, want overwrite refusal", err)
	}
	if _, err := parseOptions([]string{"--help"}, &stdout, &stderr); err != errHelp {
		t.Fatalf("--help = %v, want errHelp", err)
	}
}

func TestWriteReceiptIsExclusiveAndRecordsReport(t *testing.T) {
	deadline := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	report, err := service.EvaluateDataScopeReleaseAcceptance([]service.DataScopeReleaseTenantInput{
		{TenantID: "t1", Name: "Tenant One", Status: "active", Activated: false},
	}, service.DataScopeReleaseAcceptanceOptions{
		Now:                time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC),
		PreActivationOwner: "owner", PreActivationDeadline: &deadline,
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "release.json")
	if err := writeReceipt(path, report); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{receiptVersion, `"ok": false`, `"verdict": "blocked"`, `"tenant_id": "t1"`, `"pre_activation_deadline": "2026-12-30T00:00:00Z"`} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("receipt missing %q:\n%s", want, body)
		}
	}
	if err := writeReceipt(path, report); err == nil || !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Fatalf("second receipt write = %v, want overwrite refusal", err)
	}
}
