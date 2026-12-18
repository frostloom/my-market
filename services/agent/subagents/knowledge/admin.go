package knowledge

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	corpus "github.com/frostloom/my-market/services/agent/internal/knowledge"
	"github.com/frostloom/my-market/services/billing/store"
)

const controlTokenHeader = "X-Control-Token"

// DocumentStore is the persistence seam used by the runtime knowledge write
// API. Billing's store implements it.
type DocumentStore interface {
	ListKnowledgeDocuments(ctx context.Context) ([]store.KnowledgeDocumentRecord, error)
	UpsertKnowledgeDocument(ctx context.Context, rec store.KnowledgeDocumentRecord) error
	DeleteKnowledgeDocument(ctx context.Context, id string) error
}

type documentView struct {
	corpus.Document
	UpdatedBy string `json:"updated_by,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// RuntimeDocuments converts approved runtime rows into corpus documents.
func RuntimeDocuments(ctx context.Context, st DocumentStore) ([]corpus.Document, error) {
	if st == nil {
		return nil, nil
	}
	rows, err := st.ListKnowledgeDocuments(ctx)
	if err != nil {
		return nil, err
	}
	docs := make([]corpus.Document, 0, len(rows))
	for _, row := range rows {
		if row.Status != "approved" {
			continue
		}
		doc, err := documentFromRecord(row)
		if err != nil {
			return nil, fmt.Errorf("knowledge document %s: %w", row.ID, err)
		}
		docs = append(docs, doc)
	}
	return docs, nil
}

// RegisterAdmin exposes the control-token protected runtime knowledge API.
// Approved documents are merged into the knowledge subagent's next answer;
// malformed documents are rejected before they can corrupt retrieval.
func RegisterAdmin(mux *http.ServeMux, st DocumentStore, controlToken string) {
	if mux == nil || st == nil {
		return
	}
	mux.HandleFunc("/admin/knowledge", func(w http.ResponseWriter, r *http.Request) {
		if !validControlToken(r, controlToken) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		switch r.Method {
		case http.MethodGet:
			docs, err := listDocuments(r.Context(), st)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "list knowledge documents failed"})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"items": docs})
		case http.MethodPost:
			upsertDocument(w, r, st)
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		}
	})
	mux.HandleFunc("/admin/knowledge/", func(w http.ResponseWriter, r *http.Request) {
		if !validControlToken(r, controlToken) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		if r.Method != http.MethodDelete {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/admin/knowledge/")
		if !strings.HasPrefix(id, "KB-") || len(id) != 6 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid document id"})
			return
		}
		if err := st.DeleteKnowledgeDocument(r.Context(), id); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "delete knowledge document failed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
	})
}

func validControlToken(r *http.Request, expected string) bool {
	if expected == "" {
		return false
	}
	got := r.Header.Get(controlTokenHeader)
	return len(got) == len(expected) && subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

func listDocuments(ctx context.Context, st DocumentStore) ([]documentView, error) {
	rows, err := st.ListKnowledgeDocuments(ctx)
	if err != nil {
		return nil, err
	}
	views := make([]documentView, 0, len(rows))
	for _, row := range rows {
		doc, err := documentFromRecord(row)
		if err != nil {
			return nil, err
		}
		views = append(views, documentView{
			Document:  doc,
			UpdatedBy: row.UpdatedBy,
			UpdatedAt: row.UpdatedAt.UTC().Format(time.RFC3339),
		})
	}
	return views, nil
}

func upsertDocument(w http.ResponseWriter, r *http.Request, st DocumentStore) {
	var req struct {
		corpus.Document
		UpdatedBy string `json:"updated_by"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid document json"})
		return
	}
	doc := req.Document
	if strings.TrimSpace(doc.ID) == "" {
		existing, err := st.ListKnowledgeDocuments(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "load knowledge documents failed"})
			return
		}
		used := make(map[string]bool, len(existing))
		for _, row := range existing {
			used[row.ID] = true
		}
		next := ""
		for i := 1; i <= 999; i++ {
			candidate := fmt.Sprintf("KB-%03d", i)
			if !used[candidate] {
				next = candidate
				break
			}
		}
		if next == "" {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "knowledge corpus is full"})
			return
		}
		doc.ID = next
	}
	if doc.Version == "" {
		doc.Version = "1.0.0"
	}
	if doc.ReviewedAt == "" {
		doc.ReviewedAt = time.Now().UTC().Format("2006-01-02")
	}
	if doc.Status == "" {
		doc.Status = "approved"
	}
	if doc.Status != "approved" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "status must be approved"})
		return
	}
	if err := corpus.ValidateDocument(doc); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	aliases, _ := json.Marshal(doc.Aliases)
	sources, _ := json.Marshal(doc.Sources)
	paragraphs, _ := json.Marshal(doc.Paragraphs)
	updatedBy := strings.TrimSpace(req.UpdatedBy)
	if utf8.RuneCountInString(updatedBy) > 64 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "updated_by is too long"})
		return
	}
	if updatedBy == "" {
		updatedBy = "admin"
	}
	if err := st.UpsertKnowledgeDocument(r.Context(), store.KnowledgeDocumentRecord{
		ID: doc.ID, Title: doc.Title, Version: doc.Version, Status: doc.Status,
		ReviewedAt: doc.ReviewedAt, Scope: doc.Scope,
		AliasesJSON: string(aliases), SourcesJSON: string(sources),
		ParagraphsJSON: string(paragraphs), UpdatedBy: updatedBy,
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "save knowledge document failed"})
		return
	}
	writeJSON(w, http.StatusOK, documentView{Document: doc, UpdatedBy: updatedBy})
}

func documentFromRecord(row store.KnowledgeDocumentRecord) (corpus.Document, error) {
	doc := corpus.Document{
		ID: row.ID, Title: row.Title, Version: row.Version, Status: row.Status,
		ReviewedAt: row.ReviewedAt, Scope: row.Scope,
	}
	if row.AliasesJSON != "" {
		if err := json.Unmarshal([]byte(row.AliasesJSON), &doc.Aliases); err != nil {
			return doc, errors.New("invalid aliases")
		}
	}
	if row.SourcesJSON != "" {
		if err := json.Unmarshal([]byte(row.SourcesJSON), &doc.Sources); err != nil {
			return doc, errors.New("invalid sources")
		}
	}
	if row.ParagraphsJSON != "" {
		if err := json.Unmarshal([]byte(row.ParagraphsJSON), &doc.Paragraphs); err != nil {
			return doc, errors.New("invalid paragraphs")
		}
	}
	return doc, nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
