package store

import (
	"context"
	"time"

	"gorm.io/gorm/clause"
)

// KnowledgeDocument stores a runtime-authored platform knowledge document
// managed through the operations console. Static corpus files remain the
// baseline; approved runtime rows are merged into the knowledge subagent.
type KnowledgeDocument struct {
	ID             string `gorm:"size:16;primaryKey"`
	Title          string `gorm:"size:255;not null"`
	Version        string `gorm:"size:32;not null"`
	Status         string `gorm:"size:16;not null;default:'approved'"`
	ReviewedAt     string `gorm:"size:16;not null"`
	Scope          string `gorm:"size:255;not null"`
	AliasesJSON    string `gorm:"type:text"`
	SourcesJSON    string `gorm:"type:text"`
	ParagraphsJSON string `gorm:"type:text"`
	UpdatedBy      string `gorm:"size:64;not null;default:''"`
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func (KnowledgeDocument) TableName() string { return "knowledge_documents" }

type KnowledgeDocumentRecord struct {
	ID             string
	Title          string
	Version        string
	Status         string
	ReviewedAt     string
	Scope          string
	AliasesJSON    string
	SourcesJSON    string
	ParagraphsJSON string
	UpdatedBy      string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func (s *Store) ListKnowledgeDocuments(ctx context.Context) ([]KnowledgeDocumentRecord, error) {
	rows := make([]KnowledgeDocument, 0)
	if err := s.db.WithContext(ctx).Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]KnowledgeDocumentRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, knowledgeDocumentRecord(row))
	}
	return out, nil
}

func (s *Store) UpsertKnowledgeDocument(ctx context.Context, rec KnowledgeDocumentRecord) error {
	createdAt := rec.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now()
	}
	row := KnowledgeDocument{
		ID:             rec.ID,
		Title:          rec.Title,
		Version:        rec.Version,
		Status:         rec.Status,
		ReviewedAt:     rec.ReviewedAt,
		Scope:          rec.Scope,
		AliasesJSON:    rec.AliasesJSON,
		SourcesJSON:    rec.SourcesJSON,
		ParagraphsJSON: rec.ParagraphsJSON,
		UpdatedBy:      rec.UpdatedBy,
		CreatedAt:      createdAt,
	}
	return s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		DoUpdates: clause.AssignmentColumns([]string{"title", "version", "status", "reviewed_at", "scope", "aliases_json", "sources_json", "paragraphs_json", "updated_by", "updated_at"}),
	}).Create(&row).Error
}

func (s *Store) DeleteKnowledgeDocument(ctx context.Context, id string) error {
	return s.db.WithContext(ctx).Where("id = ?", id).Delete(&KnowledgeDocument{}).Error
}

func knowledgeDocumentRecord(row KnowledgeDocument) KnowledgeDocumentRecord {
	return KnowledgeDocumentRecord{
		ID: row.ID, Title: row.Title, Version: row.Version, Status: row.Status,
		ReviewedAt: row.ReviewedAt, Scope: row.Scope, AliasesJSON: row.AliasesJSON,
		SourcesJSON: row.SourcesJSON, ParagraphsJSON: row.ParagraphsJSON,
		UpdatedBy: row.UpdatedBy, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
}
