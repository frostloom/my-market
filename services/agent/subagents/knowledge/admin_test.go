package knowledge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/a2a"
	corpus "github.com/frostloom/my-market/services/agent/internal/knowledge"
	"github.com/frostloom/my-market/services/billing/store"
)

type fakeDocumentStore struct {
	rows map[string]store.KnowledgeDocumentRecord
}

func (f *fakeDocumentStore) ListKnowledgeDocuments(context.Context) ([]store.KnowledgeDocumentRecord, error) {
	out := make([]store.KnowledgeDocumentRecord, 0, len(f.rows))
	for _, row := range f.rows {
		out = append(out, row)
	}
	return out, nil
}

func (f *fakeDocumentStore) UpsertKnowledgeDocument(_ context.Context, rec store.KnowledgeDocumentRecord) error {
	if f.rows == nil {
		f.rows = map[string]store.KnowledgeDocumentRecord{}
	}
	rec.CreatedAt = time.Now()
	rec.UpdatedAt = time.Now()
	f.rows[rec.ID] = rec
	return nil
}

func (f *fakeDocumentStore) DeleteKnowledgeDocument(_ context.Context, id string) error {
	delete(f.rows, id)
	return nil
}

func TestRuntimeKnowledgeAdminRequiresControlTokenAndUpsertsApprovedDocument(t *testing.T) {
	st := &fakeDocumentStore{}
	mux := http.NewServeMux()
	RegisterAdmin(mux, st, "secret-token")

	body := `{
		"title":"退款到账时效","version":"1.0.0","status":"approved","reviewed_at":"2026-12-18",
		"scope":"售后退款","aliases":["退款多久到账"],"sources":[{"path":"ops/knowledge/refund","symbol":"manual"}],
		"paragraphs":["退款审核通过后原路退回，通常 1 到 3 个工作日到账。"],"updated_by":"ops-1"
	}`
	unauth := httptest.NewRequest(http.MethodPost, "/admin/knowledge", strings.NewReader(body))
	unauth.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, unauth)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d, body=%s", rec.Code, rec.Body.String())
	}

	req := httptest.NewRequest(http.MethodPost, "/admin/knowledge", strings.NewReader(body))
	req.Header.Set("X-Control-Token", "secret-token")
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("upsert status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var saved map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if saved["id"] != "KB-001" || saved["title"] != "退款到账时效" {
		t.Fatalf("saved = %+v", saved)
	}

	// The runtime document is searchable by a fresh knowledge service when the
	// loader is wired, even though it is absent from the file corpus.
	svc := NewService(testCorpus(t), &fakeAnswerer{answer: "退款审核通过后 1-3 个工作日到账。"})
	svc.SetRuntimeDocuments(func(ctx context.Context) ([]corpus.Document, error) {
		return RuntimeDocuments(ctx, st)
	})
	res, err := svc.Handle(context.Background(), a2a.SkillRequest{
		Input:  json.RawMessage(`{"query":"退款多久到账"}`),
		Caller: a2a.CallerContext{Source: "browser"},
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	artifact := answerArtifact(t, res)
	if !strings.Contains(string(artifact.Data), `"matched":true`) || !strings.Contains(string(artifact.Data), "KB-001") {
		t.Fatalf("runtime document not retrieved: %s", artifact.Data)
	}

	del := httptest.NewRequest(http.MethodDelete, "/admin/knowledge/KB-001", nil)
	del.Header.Set("X-Control-Token", "secret-token")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, del)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if len(st.rows) != 0 {
		t.Fatalf("rows after delete = %d", len(st.rows))
	}
}

func TestRuntimeKnowledgeAdminRejectsInvalidDocuments(t *testing.T) {
	mux := http.NewServeMux()
	RegisterAdmin(mux, &fakeDocumentStore{}, "secret-token")
	for _, body := range []string{
		`{"title":"","paragraphs":["x"]}`,
		`{"title":"草稿","status":"draft","scope":"s","reviewed_at":"2026-12-18","aliases":[],"sources":[{"path":"a","symbol":"b"}],"paragraphs":["x"]}`,
		`{"title":"未知字段","unknown":true}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/admin/knowledge", strings.NewReader(body))
		req.Header.Set("X-Control-Token", "secret-token")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body=%s status=%d, want 400 (%s)", body, rec.Code, rec.Body.String())
		}
	}
}
