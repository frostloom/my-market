// Package analytics 是共享分析事件信封 v1 的权威实现。
//
// 信封结构以 docs/contracts/async-envelope.schema.json 为准：event_id 是耐久
// Outbox 行的稳定 ID，business_id 与 idempotency_key 是业务锚点，broker 的
// message ID/offset 永远不能替代它们。这里只做"构造、校验与解码"，不写
// Kafka：生产者仍是各领域的 Outbox relay，行为事件由 Collector 写。
package analytics

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// Kind 是事件的运输无关分类。命令是持久执行意图，事实是已提交的不可变结果，
// 行为是采集到的用户动作，唤醒是"重查权威截止"的提示——都不按 broker 分类。
type Kind string

const (
	KindCommand  Kind = "command"
	KindFact     Kind = "fact"
	KindBehavior Kind = "behavior"
	KindWakeup   Kind = "wakeup"
)

// DomainOwner 是领域所有者。它决定谁有权定义 payload，也决定谁是事件的审计
// 责任方；一个事件只有一个所有者。
type DomainOwner string

const (
	OwnerAIBilling         DomainOwner = "ai/billing"
	OwnerCommerceTrade     DomainOwner = "commerce/trade"
	OwnerCommerceInventory DomainOwner = "commerce/inventory"
	OwnerCommerceMarketing DomainOwner = "commerce/marketing"
	OwnerCommerceReview    DomainOwner = "commerce/review"
	OwnerCommerceMessaging DomainOwner = "commerce/messaging"
)

// Context 是可省略的关联信息。
//
// 它只用于审计/观测关联，不是认证权威：subject_id 必须来自已验证的 issuer/sub，
// workspace_id 必须来自 Billing 关系，且这里不放 token、API key 或私聊原文。
type Context struct {
	SubjectID   string `json:"subject_id,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
	Traceparent string `json:"traceparent,omitempty"`
	RequestID   string `json:"request_id,omitempty"`
}

// Envelope 是共享分析事件信封 v1。
//
// 字段名、必填性与可空性必须与 docs/contracts/async-envelope.schema.json 一致。
type Envelope struct {
	EventID          string          `json:"event_id"`
	BusinessID       string          `json:"business_id"`
	IdempotencyKey   string          `json:"idempotency_key"`
	DomainOwner      DomainOwner     `json:"domain_owner"`
	Kind             Kind            `json:"kind"`
	Type             string          `json:"type"`
	Version          string          `json:"version"`
	OccurredAt       time.Time       `json:"occurred_at"`
	Producer         string          `json:"producer"`
	AggregateID      string          `json:"aggregate_id"`
	AggregateVersion string          `json:"aggregate_version"`
	Context          *Context        `json:"context,omitempty"`
	Payload          json.RawMessage `json:"payload"`
}

// Validate 校验信封的必填性和词表。
//
// 校验在构造处就做，而不是等消费者：一条缺 event_id 的消息进了 Kafka，每个
// 消费者都要各写一次同样的防御，而它永远无法被去重。
func (e Envelope) Validate() error {
	var problems []string
	for _, field := range []struct {
		name  string
		value string
	}{
		{"event_id", e.EventID},
		{"business_id", e.BusinessID},
		{"idempotency_key", e.IdempotencyKey},
		{"domain_owner", string(e.DomainOwner)},
		{"kind", string(e.Kind)},
		{"type", e.Type},
		{"version", e.Version},
		{"producer", e.Producer},
		{"aggregate_id", e.AggregateID},
		{"aggregate_version", e.AggregateVersion},
	} {
		if strings.TrimSpace(field.value) == "" {
			problems = append(problems, field.name+" must not be blank")
		}
	}
	if !validKind(e.Kind) {
		problems = append(problems, fmt.Sprintf("kind %q is not one of command/fact/behavior/wakeup", e.Kind))
	}
	if !validOwner(e.DomainOwner) {
		problems = append(problems, fmt.Sprintf("domain_owner %q is not a known domain", e.DomainOwner))
	}
	if e.OccurredAt.IsZero() {
		problems = append(problems, "occurred_at must not be zero")
	}
	if len(e.Payload) == 0 {
		problems = append(problems, "payload must not be empty")
	} else if !json.Valid(e.Payload) {
		problems = append(problems, "payload must be valid JSON")
	}
	if len(problems) > 0 {
		return fmt.Errorf("analytics envelope: %s", strings.Join(problems, "; "))
	}
	return nil
}

func validKind(k Kind) bool {
	switch k {
	case KindCommand, KindFact, KindBehavior, KindWakeup:
		return true
	default:
		return false
	}
}

func validOwner(o DomainOwner) bool {
	switch o {
	case OwnerAIBilling, OwnerCommerceTrade, OwnerCommerceInventory,
		OwnerCommerceMarketing, OwnerCommerceReview, OwnerCommerceMessaging:
		return true
	default:
		return false
	}
}

// ErrUnknownField 表示线上信封带了本版本不认识的字段。解码时它是一条明确的
// 拒绝，而不是被静默丢弃：一个多出来的字段可能正是新版本依赖的业务锚点。
var ErrUnknownField = errors.New("analytics envelope: unknown field")

// Decode 解码并校验一条线上信封。
//
// 未知字段是拒绝而不是忽略。同一个 decoder 也用在消费者入口：解码通过就意味着
// Validate 通过，业务代码不必再防御一次。
func Decode(raw []byte) (Envelope, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var envelope Envelope
	if err := decoder.Decode(&envelope); err != nil {
		if strings.Contains(err.Error(), "unknown field") {
			return Envelope{}, fmt.Errorf("%w: %v", ErrUnknownField, err)
		}
		return Envelope{}, fmt.Errorf("analytics envelope: %w", err)
	}
	// A second value after the envelope means the stream carried two messages
	// where one was expected; accepting it would silently drop the second.
	if _, err := decoder.Token(); err != io.EOF {
		return Envelope{}, fmt.Errorf("analytics envelope: trailing data after the envelope")
	}
	if err := envelope.Validate(); err != nil {
		return Envelope{}, err
	}
	return envelope, nil
}
