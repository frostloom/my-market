-- Runtime knowledge documents managed through the operations console.
-- The subagents process also runs GORM AutoMigrateKnowledgeDocuments at startup.
CREATE TABLE IF NOT EXISTS knowledge_documents (
  id VARCHAR(16) NOT NULL PRIMARY KEY,
  title VARCHAR(255) NOT NULL,
  version VARCHAR(32) NOT NULL,
  status VARCHAR(16) NOT NULL DEFAULT 'approved',
  reviewed_at VARCHAR(16) NOT NULL,
  scope VARCHAR(255) NOT NULL,
  aliases_json TEXT NULL,
  sources_json TEXT NULL,
  paragraphs_json TEXT NULL,
  updated_by VARCHAR(64) NOT NULL DEFAULT '',
  created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
