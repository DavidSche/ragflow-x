package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// seedSampleS3Connector stores an S3 connector pointed at a test object server,
// with the credential sealed the way production seals it.
func seedSampleS3Connector(t *testing.T, svc *Service, endpoint string) {
	t.Helper()
	credential, hasCred, _, err := svc.sealConnectorCredential(`{"access_key_id":"ak","access_secret":"sk"}`)
	if err != nil {
		t.Fatalf("seal credential: %v", err)
	}
	c := &model.Connector{
		ID:                 "conn-sample",
		TenantID:           "tenant-preview",
		Name:               "s3-sample",
		Provider:           model.ConnectorProviderS3,
		AdapterKind:        model.ConnectorAdapterNative,
		TargetDatasetID:    "ds-preview",
		SourceOwnershipKey: "sample:s3:tenant-preview",
		SpecJSON:           fmt.Sprintf(`{"endpoint":%q,"region":"us-east-1","bucket":"bucket","prefix":"docs"}`, endpoint),
		CredentialCrypted:  credential,
		HasCredential:      hasCred,
		CredentialVersion:  1,
		CursorJSON:         `{}`,
		ScheduleKind:       model.ConnectorScheduleManual,
		Enabled:            true,
		Status:             model.ConnectorStatusIdle,
	}
	if err := svc.Store.CreateConnector(context.Background(), c); err != nil {
		t.Fatalf("seed connector: %v", err)
	}
}

// TestSampleConnectorReturnsWhatARunWouldUpload pins the three answers the
// operator actually needs: the bytes of a readable object, an explicit omission
// for a binary one, and a per-item reason for one that cannot be read — with the
// rest of the sample still returned.
func TestSampleConnectorReturnsWhatARunWouldUpload(t *testing.T) {
	bodies := map[string]string{
		"docs/a.md":  "# 差旅报销制度\n市内交通凭发票据实报销。",
		"docs/b.bin": "\x00\x01binary",
		"docs/c.md":  "# 印章管理办法\n由综合部统一保管。",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/bucket":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult><IsTruncated>false</IsTruncated>`)
			for _, e := range []struct {
				key  string
				size int
			}{{"docs/a.md", 40}, {"docs/b.bin", 8}, {"docs/c.md", 30}, {"docs/d.md", 12}} {
				_, _ = fmt.Fprintf(w, `<Contents><Key>%s</Key><LastModified>2026-12-11T01:02:03.000Z</LastModified><ETag>"e-%s"</ETag><Size>%d</Size></Contents>`, e.key, e.key, e.size)
			}
			_, _ = fmt.Fprint(w, `</ListBucketResult>`)
		case strings.HasPrefix(r.URL.Path, "/bucket/docs/"):
			key := strings.TrimPrefix(r.URL.Path, "/bucket/")
			if key == "docs/d.md" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(bodies[key]))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	svc := newConnectorSyncTestService(t)
	seedSampleS3Connector(t, svc, srv.URL)

	out, err := svc.SampleConnector(context.Background(), false, []string{"tenant-preview"}, "conn-sample", 4)
	if err != nil {
		t.Fatalf("sample: %v", err)
	}
	if len(out.Items) != 4 {
		t.Fatalf("items = %d, want 4", len(out.Items))
	}
	// `read` counts downloads that succeeded, so the binary object counts: it was
	// read, it just has no excerpt (`omitted`). Only the failed download is `failed`.
	if out.Read != 3 || out.Failed != 1 {
		t.Fatalf("read/failed = %d/%d, want 3/1 (the binary one is read but omitted)", out.Read, out.Failed)
	}
	if got := out.Items[0]; got.Key != "docs/a.md" || !strings.Contains(got.Text, "差旅报销制度") || got.Truncated || got.Omitted != "" {
		t.Fatalf("first item = %+v, want the readable body of docs/a.md", got)
	}
	if got := out.Items[1]; got.Key != "docs/b.bin" || got.Omitted != connectorSampleOmittedBinary || got.Text != "" {
		t.Fatalf("second item = %+v, want an explicit binary omission", got)
	}
	if got := out.Items[3]; got.Key != "docs/d.md" || got.Error == "" || got.Text != "" {
		t.Fatalf("fourth item = %+v, want a per-item download error", got)
	}
	// The read is read-only: a sample must not enrol a document or move the cursor.
	if c, gerr := svc.Store.GetConnector(context.Background(), "tenant-preview", "conn-sample"); gerr != nil {
		t.Fatalf("get connector: %v", gerr)
	} else if c.CursorJSON != `{}` {
		t.Fatalf("cursor = %s, want it untouched", c.CursorJSON)
	}
}

// TestSampleConnectorTruncatesLongTextKeepsRuneBoundary checks the excerpt limit
// in runes, and that a cut never splits a multi-byte character.
func TestSampleConnectorTruncatesLongTextKeepsRuneBoundary(t *testing.T) {
	body := strings.Repeat("制度", connectorSampleMaxRunes)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bucket" {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>docs/long.md</Key><LastModified>2026-12-11T01:02:03.000Z</LastModified><ETag>"e1"</ETag><Size>%d</Size></Contents></ListBucketResult>`, len(body))
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	svc := newConnectorSyncTestService(t)
	seedSampleS3Connector(t, svc, srv.URL)

	out, err := svc.SampleConnector(context.Background(), false, []string{"tenant-preview"}, "conn-sample", 1)
	if err != nil {
		t.Fatalf("sample: %v", err)
	}
	if len(out.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(out.Items))
	}
	got := out.Items[0]
	if !got.Truncated {
		t.Fatalf("truncated = false, want true for a body of %d runes", len([]rune(body)))
	}
	if n := len([]rune(got.Text)); n != connectorSampleMaxRunes {
		t.Fatalf("excerpt = %d runes, want %d", n, connectorSampleMaxRunes)
	}
	if !strings.HasPrefix(body, got.Text) {
		t.Fatalf("excerpt is not a prefix of the body (a rune was split)")
	}
	if strings.ContainsRune(got.Text, '\uFFFD') {
		t.Fatalf("excerpt contains a replacement character")
	}
}

// TestSampleConnectorCapsLimit pins the ceiling: one request may not pull a
// bucket through the API.
func TestSampleConnectorCapsLimit(t *testing.T) {
	svc := newConnectorSyncTestService(t)
	seedSampleS3Connector(t, svc, "http://127.0.0.1:1")

	_, err := svc.SampleConnector(context.Background(), false, []string{"tenant-preview"}, "conn-sample", connectorSampleMaxItems+1)
	if err == nil {
		t.Fatal("expected a limit error")
	}
	he, ok := err.(*httperr.Error)
	if !ok || he.Code != 40337 {
		t.Fatalf("error = %#v, want 40337", err)
	}
}

// TestSampleConnectorReportsUnreachableSource keeps a dead source from reading
// as an empty one: no items and a reason is a 502, not a 200 with nothing in it.
func TestSampleConnectorReportsUnreachableSource(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, `<?xml version="1.0"?><Error><Code>AccessDenied</Code><Message>denied</Message></Error>`)
	}))
	defer srv.Close()

	svc := newConnectorSyncTestService(t)
	seedSampleS3Connector(t, svc, srv.URL)

	_, err := svc.SampleConnector(context.Background(), false, []string{"tenant-preview"}, "conn-sample", 0)
	if err == nil {
		t.Fatal("expected an unreachable error")
	}
	he, ok := err.(*httperr.Error)
	if !ok || he.Code != 40332 {
		t.Fatalf("error = %#v, want 40332", err)
	}
}
