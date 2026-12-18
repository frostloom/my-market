package knowledge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/frostloom/my-market/pkg/a2a"
	corpus "github.com/frostloom/my-market/services/agent/internal/knowledge"
)

const (
	AgentID        = "knowledge"
	SkillAnswer    = "knowledge.answer"
	AnswerArtifact = "knowledge_answer"
)

const noMatchAnswer = "未找到可核实的平台规则。"

var answerCitationPattern = regexp.MustCompile(`\s*[\[【](KB-\d+)(?::\d+)?[\]】]`)

var inputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"query"},
	"properties": map[string]any{
		"query": map[string]any{
			"type":      "string",
			"minLength": 1,
			"maxLength": 256,
		},
	},
}

var outputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"answer", "matched", "citations"},
	"properties": map[string]any{
		"answer":  map[string]any{"type": "string"},
		"matched": map[string]any{"type": "boolean"},
		"citations": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"document_id", "chunk_id"},
				"properties": map[string]any{
					"document_id": map[string]any{"type": "string"},
					"chunk_id":    map[string]any{"type": "string"},
					"title":       map[string]any{"type": "string"},
				},
			},
		},
	},
}

// Answerer turns retrieved knowledge hits into an answer for the given channel.
type Answerer interface {
	Answer(ctx context.Context, query string, hits []corpus.Hit, channel string) (string, error)
}

// RuntimeDocumentLoader returns runtime-authored approved documents from the
// operations knowledge API. Returning an error degrades the skill explicitly.
type RuntimeDocumentLoader func(ctx context.Context) ([]corpus.Document, error)

type Service struct {
	corpus   *corpus.Corpus
	answerer Answerer

	mu           sync.Mutex
	runtime      RuntimeDocumentLoader
	runtimeKey   string
	mergedCorpus *corpus.Corpus
}

func NewService(c *corpus.Corpus, answerer Answerer) *Service {
	return &Service{corpus: c, answerer: answerer}
}

// SetRuntimeDocuments installs the runtime document provider. The merged
// corpus is cached by content digest and rebuilt when an admin write changes it.
func (s *Service) SetRuntimeDocuments(loader RuntimeDocumentLoader) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runtime = loader
	s.runtimeKey = ""
	s.mergedCorpus = nil
}

func (s *Service) activeCorpus(ctx context.Context) (*corpus.Corpus, error) {
	if s == nil || s.corpus == nil {
		return nil, errors.New("知识语料不可用")
	}
	s.mu.Lock()
	loader := s.runtime
	s.mu.Unlock()
	if loader == nil {
		return s.corpus, nil
	}
	docs, err := loader(ctx)
	if err != nil {
		return nil, fmt.Errorf("读取运行时知识文档失败: %w", err)
	}
	valid := make([]corpus.Document, 0, len(docs))
	for _, doc := range docs {
		if doc.Status == "approved" {
			valid = append(valid, doc)
		}
	}
	encoded, err := json.Marshal(valid)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(encoded)
	key := hex.EncodeToString(sum[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runtimeKey == key && s.mergedCorpus != nil {
		return s.mergedCorpus, nil
	}
	merged, err := corpus.Merge(s.corpus, valid)
	if err != nil {
		return nil, err
	}
	s.runtimeKey = key
	s.mergedCorpus = merged
	return merged, nil
}

func (s *Service) Card(baseURL string) a2a.AgentCard {
	return a2a.AgentCard{
		ProtocolVersion: a2a.ProtocolVersion,
		ID:              AgentID,
		Name:            AgentID,
		Description:     "依据已审核的平台规则资料回答平台业务规则问题",
		Version:         "1.0.0",
		URL:             baseURL,
		Skills: []a2a.Skill{{
			ID:                SkillAnswer,
			Name:              "answer",
			Description:       "根据已审核的平台规则资料回答问题，并返回命中的资料引用",
			DisplayName:       "平台规则",
			RunningLabel:      "正在核对平台规则",
			InputSchema:       inputSchema,
			OutputSchema:      outputSchema,
			NeedsReasoning:    true,
			CancelPolicy:      "cancellable",
			ConfirmationLevel: 1,
			ReplacesLocalTool: "search_platform_knowledge",
		}},
	}
}

type citation struct {
	DocumentID string `json:"document_id"`
	ChunkID    string `json:"chunk_id"`
}

type answerOutput struct {
	Answer    string     `json:"answer"`
	Matched   bool       `json:"matched"`
	Citations []citation `json:"citations"`
}

func (s *Service) Handle(ctx context.Context, req a2a.SkillRequest) (a2a.SkillResult, error) {
	query, err := decodeQuery(req.Input)
	if err != nil {
		return a2a.SkillResult{}, err
	}
	if s == nil || s.corpus == nil {
		return a2a.SkillResult{}, errors.New("知识语料不可用")
	}
	active, err := s.activeCorpus(ctx)
	if err != nil {
		return a2a.SkillResult{}, err
	}
	result, err := active.Search(query)
	if err != nil {
		return a2a.SkillResult{}, err
	}
	channel := "admin"
	if req.Caller.Source == "browser" {
		channel = "browser"
	}
	if len(result.Hits) == 0 {
		return artifactResult(answerOutput{
			Answer:    noMatchAnswer,
			Matched:   false,
			Citations: []citation{},
		})
	}
	if s.answerer == nil {
		return a2a.SkillResult{}, errors.New("知识回答器未配置")
	}
	answer, err := s.answerer.Answer(ctx, query, result.Hits, channel)
	if err != nil {
		return a2a.SkillResult{}, err
	}
	answer = sanitizeAnswerCitations(answer, result.Hits)
	if strings.TrimSpace(answer) == "" {
		return a2a.SkillResult{}, errors.New("知识回答为空")
	}
	citations := make([]citation, 0, len(result.Hits))
	for _, hit := range result.Hits {
		citations = append(citations, citation{
			DocumentID: hit.DocumentID,
			ChunkID:    hit.ChunkID,
		})
	}
	return artifactResult(answerOutput{
		Answer:    answer,
		Matched:   true,
		Citations: citations,
	})
}

func sanitizeAnswerCitations(answer string, hits []corpus.Hit) string {
	allowed := make(map[string]bool, len(hits))
	for _, hit := range hits {
		allowed[hit.DocumentID] = true
	}
	return answerCitationPattern.ReplaceAllStringFunc(answer, func(marker string) string {
		match := answerCitationPattern.FindStringSubmatch(marker)
		if len(match) == 2 && allowed[match[1]] {
			return marker
		}
		return ""
	})
}

func decodeQuery(raw json.RawMessage) (string, error) {
	if !utf8.Valid(raw) {
		return "", errors.New("query 必须为合法 UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var input struct {
		Query string `json:"query"`
	}
	if err := dec.Decode(&input); err != nil {
		return "", fmt.Errorf("invalid input: %w", err)
	}
	var trailing json.RawMessage
	if err := dec.Decode(&trailing); err != io.EOF {
		return "", errors.New("invalid input: trailing JSON")
	}
	query := input.Query
	if !utf8.ValidString(query) || strings.TrimSpace(query) == "" || utf8.RuneCountInString(query) > 256 {
		return "", errors.New("query 必须为1–256字符的平台业务问题")
	}
	return query, nil
}

func artifactResult(output answerOutput) (a2a.SkillResult, error) {
	data, err := json.Marshal(output)
	if err != nil {
		return a2a.SkillResult{}, fmt.Errorf("encode answer artifact: %w", err)
	}
	return a2a.SkillResult{
		State: a2a.TaskCompleted,
		Artifacts: []a2a.Artifact{{
			Name:     AnswerArtifact,
			MIMEType: "application/json",
			Data:     data,
		}},
	}, nil
}
