package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/frostloom/my-market/pkg/a2a"
	corpus "github.com/frostloom/my-market/services/agent/internal/knowledge"
)

type answerCall struct {
	query   string
	hits    []corpus.Hit
	channel string
}

type fakeAnswerer struct {
	calls  []answerCall
	answer string
	err    error
}

func (f *fakeAnswerer) Answer(_ context.Context, query string, hits []corpus.Hit, channel string) (string, error) {
	f.calls = append(f.calls, answerCall{query: query, hits: hits, channel: channel})
	return f.answer, f.err
}

func testCorpus(t *testing.T) *corpus.Corpus {
	t.Helper()
	c, err := corpus.Load(os.DirFS("../../knowledge/platform"))
	if err != nil {
		t.Fatalf("load corpus: %v", err)
	}
	return c
}

func answerArtifact(t *testing.T, result a2a.SkillResult) a2a.Artifact {
	t.Helper()
	if result.State != a2a.TaskCompleted {
		t.Fatalf("result state = %q, want %q", result.State, a2a.TaskCompleted)
	}
	var found []a2a.Artifact
	for _, artifact := range result.Artifacts {
		if artifact.Name == AnswerArtifact {
			found = append(found, artifact)
		}
	}
	if len(found) != 1 {
		t.Fatalf("answer artifacts = %d, want 1: %+v", len(found), result.Artifacts)
	}
	return found[0]
}

func assertSchemaJSON(t *testing.T, got map[string]any, wantJSON string) {
	t.Helper()
	gotRaw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal got schema: %v", err)
	}
	var want map[string]any
	if err := json.Unmarshal([]byte(wantJSON), &want); err != nil {
		t.Fatalf("unmarshal want schema: %v", err)
	}
	wantRaw, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal want schema: %v", err)
	}
	if string(gotRaw) != string(wantRaw) {
		t.Fatalf("schema mismatch:\ngot  %s\nwant %s", gotRaw, wantRaw)
	}
}

func TestKnowledgeCardSchemaAndMetadata(t *testing.T) {
	baseURL := "http://127.0.0.1:9106/a2a/knowledge"
	svc := NewService(testCorpus(t), &fakeAnswerer{})
	card := svc.Card(baseURL)
	if err := a2a.ValidateCard(card); err != nil {
		t.Fatalf("card invalid: %v", err)
	}
	if AgentID != "knowledge" || card.ProtocolVersion != a2a.ProtocolVersion || card.ID != AgentID ||
		card.Name != "knowledge" || card.URL != baseURL {
		t.Fatalf("card = %+v", card)
	}
	if len(card.Skills) != 1 {
		t.Fatalf("skills = %+v", card.Skills)
	}
	skill := card.Skills[0]
	if SkillAnswer != "knowledge.answer" || skill.ID != SkillAnswer {
		t.Fatalf("skill id = %q", skill.ID)
	}
	if skill.DisplayName != "平台规则" || skill.RunningLabel != "正在核对平台规则" ||
		!skill.NeedsReasoning || skill.CancelPolicy != "cancellable" ||
		skill.ConfirmationLevel != 1 || skill.ReplacesLocalTool != "search_platform_knowledge" {
		t.Fatalf("skill metadata = %+v", skill)
	}
	if AnswerArtifact != "knowledge_answer" {
		t.Fatalf("AnswerArtifact = %q", AnswerArtifact)
	}
	assertSchemaJSON(t, skill.InputSchema, `{"type":"object","additionalProperties":false,"required":["query"],"properties":{"query":{"type":"string","minLength":1,"maxLength":256}}}`)
	assertSchemaJSON(t, skill.OutputSchema, `{"type":"object","additionalProperties":false,"required":["answer","matched","citations"],"properties":{"answer":{"type":"string"},"matched":{"type":"boolean"},"citations":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["document_id","chunk_id"],"properties":{"document_id":{"type":"string"},"chunk_id":{"type":"string"},"title":{"type":"string"}}}}}}`)
}

func TestKnowledgeHandleRejectsRawHistoryOrUnknownFields(t *testing.T) {
	svc := NewService(testCorpus(t), &fakeAnswerer{answer: "不应调用"})
	inputs := map[string]json.RawMessage{
		"raw history":   json.RawMessage(`{"query":"券","messages":[{"role":"user","content":"优惠券怎么用"}]}`),
		"unknown field": json.RawMessage(`{"query":"券","extra":true}`),
		"trailing json": json.RawMessage(`{"query":"券"}{"query":"券"}`),
		"empty query":   json.RawMessage(`{"query":""}`),
		"blank query":   json.RawMessage(`{"query":"   "}`),
		"long query":    json.RawMessage(`{"query":"` + strings.Repeat("中", 257) + `"}`),
		"wrong type":    json.RawMessage(`{"query":123}`),
		"not object":    json.RawMessage(`[]`),
		"invalid utf8":  json.RawMessage("{\"query\":\"" + string([]byte{0xff}) + "\"}"),
	}
	for name, input := range inputs {
		t.Run(name, func(t *testing.T) {
			if _, err := svc.Handle(context.Background(), a2a.SkillRequest{Input: input}); err == nil {
				t.Fatalf("accepted invalid input %s", input)
			}
		})
	}
}

func TestKnowledgeHandleStripsUnbackedCitationMarkers(t *testing.T) {
	c := testCorpus(t)
	search, err := c.Search("优惠券怎么用")
	if err != nil || len(search.Hits) == 0 {
		t.Fatalf("seed search: %+v %v", search, err)
	}
	validID := search.Hits[0].DocumentID
	fake := &fakeAnswerer{answer: "优惠券规则见 [" + validID + "] 与编造 [KB-999]，参考【KB-888】。"}
	svc := NewService(c, fake)
	res, err := svc.Handle(context.Background(), a2a.SkillRequest{
		Input:  json.RawMessage(`{"query":"优惠券怎么用"}`),
		Caller: a2a.CallerContext{Source: "admin"},
	})
	if err != nil {
		t.Fatalf("handle: %v", err)
	}
	var out struct {
		Answer string `json:"answer"`
	}
	if err := json.Unmarshal(answerArtifact(t, res).Data, &out); err != nil {
		t.Fatalf("decode artifact: %v", err)
	}
	want := "优惠券规则见 [" + validID + "] 与编造，参考。"
	if out.Answer != want {
		t.Fatalf("answer = %q, want %q", out.Answer, want)
	}

	fake.answer = "[KB-999]【KB-888】"
	if _, err := svc.Handle(context.Background(), a2a.SkillRequest{
		Input:  json.RawMessage(`{"query":"优惠券怎么用"}`),
		Caller: a2a.CallerContext{Source: "browser"},
	}); err == nil {
		t.Fatal("answer containing only fabricated citations was accepted")
	}
}

func TestKnowledgeHandleNoMatchSkipsAnswerer(t *testing.T) {
	fake := &fakeAnswerer{answer: "不应调用"}
	svc := NewService(testCorpus(t), fake)
	res, err := svc.Handle(context.Background(), a2a.SkillRequest{
		Input:  json.RawMessage(`{"query":"zzzznomatch"}`),
		Caller: a2a.CallerContext{Source: "browser"},
	})
	if err != nil {
		t.Fatalf("handle: %v", err)
	}
	artifact := answerArtifact(t, res)
	if artifact.MIMEType != "application/json" {
		t.Fatalf("artifact mime = %q", artifact.MIMEType)
	}
	if string(artifact.Data) != `{"answer":"未找到可核实的平台规则。","matched":false,"citations":[]}` {
		t.Fatalf("no-match artifact = %s", artifact.Data)
	}
	var out struct {
		Answer    string            `json:"answer"`
		Matched   bool              `json:"matched"`
		Citations []json.RawMessage `json:"citations"`
	}
	if err := json.Unmarshal(artifact.Data, &out); err != nil {
		t.Fatalf("decode artifact: %v", err)
	}
	if out.Answer != "未找到可核实的平台规则。" || out.Matched || out.Citations == nil || len(out.Citations) != 0 {
		t.Fatalf("no-match output = %+v", out)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("answerer calls = %d, want 0", len(fake.calls))
	}
}

func TestKnowledgeHandleReturnsAnswerAndOnlyHitCitations(t *testing.T) {
	c := testCorpus(t)
	query := "优惠券怎么用"
	search, err := c.Search(query)
	if err != nil || len(search.Hits) == 0 {
		t.Fatalf("seed search: %+v %v", search, err)
	}
	wantAnswer := "优惠券规则见 [KB-016]。"
	fake := &fakeAnswerer{answer: wantAnswer}
	svc := NewService(c, fake)
	card := svc.Card("http://127.0.0.1:9106/a2a/knowledge")

	res, err := svc.Handle(context.Background(), a2a.SkillRequest{
		Input:  json.RawMessage(`{"query":"优惠券怎么用"}`),
		Caller: a2a.CallerContext{Source: "browser"},
	})
	if err != nil {
		t.Fatalf("handle browser: %v", err)
	}
	artifact := answerArtifact(t, res)
	if err := a2a.ValidateObject(card.Skills[0].OutputSchema, artifact.Data); err != nil {
		t.Fatalf("artifact violates output schema: %v", err)
	}
	if len(fake.calls) != 1 {
		t.Fatalf("answerer calls = %d, want 1", len(fake.calls))
	}
	call := fake.calls[0]
	if call.query != query || call.channel != "browser" || !reflect.DeepEqual(call.hits, search.Hits) {
		t.Fatalf("answerer call = %+v, want query=%q channel=browser hits=%+v", call, query, search.Hits)
	}

	var out struct {
		Answer    string           `json:"answer"`
		Matched   bool             `json:"matched"`
		Citations []map[string]any `json:"citations"`
	}
	if err := json.Unmarshal(artifact.Data, &out); err != nil {
		t.Fatalf("decode artifact: %v", err)
	}
	if out.Answer != wantAnswer || !out.Matched {
		t.Fatalf("artifact output = %+v", out)
	}
	if len(out.Citations) != len(search.Hits) {
		t.Fatalf("citations = %d, want %d", len(out.Citations), len(search.Hits))
	}
	for i, citation := range out.Citations {
		hit := search.Hits[i]
		if citation["document_id"] != hit.DocumentID || citation["chunk_id"] != hit.ChunkID {
			t.Fatalf("citation %d = %+v, want document_id=%s chunk_id=%s", i, citation, hit.DocumentID, hit.ChunkID)
		}
		for key := range citation {
			switch key {
			case "document_id", "chunk_id":
			default:
				t.Fatalf("citation %d leaked field %q: %+v", i, key, citation)
			}
		}
	}

	res, err = svc.Handle(context.Background(), a2a.SkillRequest{
		Input:  json.RawMessage(`{"query":"优惠券怎么用"}`),
		Caller: a2a.CallerContext{Source: "agent_admin"},
	})
	if err != nil {
		t.Fatalf("handle admin: %v", err)
	}
	if len(fake.calls) != 2 || fake.calls[1].channel != "admin" {
		t.Fatalf("admin answerer call = %+v", fake.calls)
	}
	if len(res.Artifacts) != 1 || res.Artifacts[0].Name != AnswerArtifact {
		t.Fatalf("admin artifacts = %+v", res.Artifacts)
	}
}

func TestKnowledgeHandleAnswererFailure(t *testing.T) {
	c := testCorpus(t)
	answerErr := errors.New("answerer unavailable")
	for _, tc := range []struct {
		name       string
		answer     string
		err        error
		wantErr    bool
		wantErrMsg string
	}{
		{name: "error", err: answerErr, wantErr: true},
		{name: "empty", answer: "", wantErr: true, wantErrMsg: "知识回答为空"},
		{name: "blank", answer: "   ", wantErr: true, wantErrMsg: "知识回答为空"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewService(c, &fakeAnswerer{answer: tc.answer, err: tc.err})
			_, err := svc.Handle(context.Background(), a2a.SkillRequest{
				Input:  json.RawMessage(`{"query":"优惠券怎么用"}`),
				Caller: a2a.CallerContext{Source: "browser"},
			})
			if (err != nil) != tc.wantErr {
				t.Fatalf("error=%v, wantErr=%v", err, tc.wantErr)
			}
			if tc.err != nil && !errors.Is(err, tc.err) {
				t.Fatalf("error=%v, want %v", err, tc.err)
			}
			if tc.wantErrMsg != "" && err.Error() != tc.wantErrMsg {
				t.Fatalf("error=%q, want %q", err.Error(), tc.wantErrMsg)
			}
		})
	}
}
